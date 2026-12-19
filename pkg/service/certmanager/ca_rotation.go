package certmanager

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

// Replacing the CA happens in steps, so that speakers can trust the old and
// the new one while the server certificate changes over:
//
//  1. PrepareNextCA creates the new CA next to the current one.
//  2. The caller installs it on the speakers, in addition to the current one.
//  3. ActivateNextCA makes it the current one and reissues the server certificate.
//  4. The caller removes the previous CA from the speakers, then calls
//     ForgetPreviousCA.
//
// The state is in the files only, so it survives a restart between the steps.

func (cm *CertificateManager) nextCACertPath() string {
	return filepath.Join(cm.CertsDir, "ca-next.crt")
}

func (cm *CertificateManager) nextCAKeyPath() string {
	return filepath.Join(cm.CertsDir, "ca-next.key")
}

// previousCACertPath has no key next to it: the previous CA signs nothing anymore.
func (cm *CertificateManager) previousCACertPath() string {
	return filepath.Join(cm.CertsDir, "ca-previous.crt")
}

// PrepareNextCA returns the PEM of the CA that is to replace the current one.
// It is created on the first call and kept until ActivateNextCA.
func (cm *CertificateManager) PrepareNextCA() ([]byte, error) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if _, err := tls.LoadX509KeyPair(cm.nextCACertPath(), cm.nextCAKeyPath()); err != nil {
		certPEM, keyPEM, err := cm.newCA()
		if err != nil {
			return nil, err
		}

		if err := cm.writePair(cm.nextCACertPath(), cm.nextCAKeyPath(), certPEM, keyPEM); err != nil {
			return nil, err
		}
	}

	return os.ReadFile(cm.nextCACertPath())
}

// NextCACert returns the prepared CA, or nil if there is none.
func (cm *CertificateManager) NextCACert() *x509.Certificate {
	return certificateOrNil(cm.nextCACertPath())
}

// CACert returns the current CA, or nil if it can't be read.
func (cm *CertificateManager) CACert() *x509.Certificate {
	return certificateOrNil(cm.GetCACertPath())
}

// PreviousCACert returns the CA that was replaced last and when, or nil once
// ForgetPreviousCA was called.
func (cm *CertificateManager) PreviousCACert() (*x509.Certificate, time.Time) {
	info, err := os.Stat(cm.previousCACertPath())
	if err != nil {
		return nil, time.Time{}
	}

	return certificateOrNil(cm.previousCACertPath()), info.ModTime()
}

// ForgetPreviousCA ends the replacement.
func (cm *CertificateManager) ForgetPreviousCA() error {
	return os.Remove(cm.previousCACertPath())
}

// ActivateNextCA makes the prepared CA the current one and serves a certificate
// signed by it. On failure, the current CA and server certificate stay in use.
func (cm *CertificateManager) ActivateNextCA() error {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	var files [4][]byte

	for i, path := range []string{cm.GetCACertPath(), cm.GetCAKeyPath(), cm.nextCACertPath(), cm.nextCAKeyPath()} {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		files[i] = data
	}

	oldCert, oldKey, newCert, newKey := files[0], files[1], files[2], files[3]

	if err := os.WriteFile(cm.previousCACertPath(), oldCert, 0644); err != nil {
		return err
	}

	err := cm.writePair(cm.GetCACertPath(), cm.GetCAKeyPath(), newCert, newKey)

	// Without domains HTTPS hasn't been set up yet. That will pick up the new CA.
	if err == nil && cm.domains != nil {
		_, err = cm.ensureServerCertificate(cm.domains)
	}

	if err != nil {
		restoreErr := cm.writePair(cm.GetCACertPath(), cm.GetCAKeyPath(), oldCert, oldKey)

		return errors.Join(fmt.Errorf("switch to the new CA: %w", err), restoreErr, cm.ForgetPreviousCA())
	}

	for _, path := range []string{cm.nextCACertPath(), cm.nextCAKeyPath()} {
		if err := os.Remove(path); err != nil {
			log.Printf("[TLS] Failed to remove %s: %v", path, err)
		}
	}

	return nil
}

func certificateOrNil(path string) *x509.Certificate {
	cert, err := readCertificate(path)
	if err != nil {
		return nil
	}

	return cert
}
