package certmanager

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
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

// replacedCAsPath lists all CAs this instance used before, to recognise them on
// speakers. It holds certificates only, no keys.
func (cm *CertificateManager) replacedCAsPath() string {
	return filepath.Join(cm.CertsDir, "ca-replaced.crt")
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

// ForgetPreviousCA ends the replacement. The CA is still among ReplacedCAs.
func (cm *CertificateManager) ForgetPreviousCA() error {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	return cm.archivePreviousCA()
}

func (cm *CertificateManager) archivePreviousCA() error {
	previous, err := os.ReadFile(cm.previousCACertPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	replaced, err := os.ReadFile(cm.replacedCAsPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tmp := cm.replacedCAsPath() + ".tmp"
	if err := os.WriteFile(tmp, append(replaced, previous...), 0644); err != nil {
		return err
	}

	if err := os.Rename(tmp, cm.replacedCAsPath()); err != nil {
		return err
	}

	return os.Remove(cm.previousCACertPath())
}

// ReplacedCAs returns the CAs this instance used before the current one. A
// speaker doesn't need them anymore.
func (cm *CertificateManager) ReplacedCAs() []*x509.Certificate {
	var replaced []*x509.Certificate

	current, next := cm.CACert(), cm.NextCACert()

	for _, path := range []string{cm.replacedCAsPath(), cm.previousCACertPath()} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		for _, cert := range ParseCertificates(data) {
			// A CA can come back into use, for example from a backup.
			if !cert.Equal(current) && !cert.Equal(next) {
				replaced = append(replaced, cert)
			}
		}
	}

	return replaced
}

// CAsInUse returns the current CA, and the prepared one if there is any.
func (cm *CertificateManager) CAsInUse() []*x509.Certificate {
	var inUse []*x509.Certificate

	for _, cert := range []*x509.Certificate{cm.CACert(), cm.NextCACert()} {
		if cert != nil {
			inUse = append(inUse, cert)
		}
	}

	return inUse
}

// ParseCertificates returns all certificates in PEM data, skipping anything else.
func ParseCertificates(data []byte) []*x509.Certificate {
	var certs []*x509.Certificate

	for {
		var block *pem.Block

		block, data = pem.Decode(data)
		if block == nil {
			return certs
		}

		if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
			certs = append(certs, cert)
		}
	}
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

	// The cleanup after an earlier replacement may still be pending. The new one
	// covers it, because it removes all replaced CAs.
	if err := cm.archivePreviousCA(); err != nil {
		return err
	}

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

		return errors.Join(fmt.Errorf("switch to the new CA: %w", err), restoreErr, os.Remove(cm.previousCACertPath()))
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
