// Package certmanager provides tools for managing Root CAs and generating SSL certificates.
package certmanager

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	serverCertValidity = 365 * 24 * time.Hour

	// serverCertRenewBefore is how long before its expiry the server
	// certificate is replaced. Speakers trust the CA, not the server
	// certificate, so a renewal needs no action on them.
	serverCertRenewBefore = 30 * 24 * time.Hour

	// serverCertBackdate makes a new server certificate valid for speakers
	// whose clock runs a bit behind, which matters once a certificate is
	// replaced while speakers are connected.
	serverCertBackdate = 24 * time.Hour
)

// CertificateManager handles CA and certificate generation.
type CertificateManager struct {
	CertsDir   string
	CommonName string // CN for generated server certs; defaults to "localhost" if empty

	mu      sync.Mutex                      // serialises changes to the certificate files
	domains []string                        // host names of the last EnsureServerCertificate
	serving atomic.Pointer[tls.Certificate] // what GetCertificate hands out
	now     func() time.Time                // replaced in tests
}

// NewCertificateManager creates a new CertificateManager.
func NewCertificateManager(certsDir string) *CertificateManager {
	return &CertificateManager{CertsDir: certsDir, now: time.Now}
}

// GetCACertPath returns the path to the CA certificate.
func (cm *CertificateManager) GetCACertPath() string {
	return filepath.Join(cm.CertsDir, "ca.crt")
}

// GetCAKeyPath returns the path to the CA private key.
func (cm *CertificateManager) GetCAKeyPath() string {
	return filepath.Join(cm.CertsDir, "ca.key")
}

// EnsureCA ensures that a CA certificate and key exist.
func (cm *CertificateManager) EnsureCA() error {
	certPath := cm.GetCACertPath()
	keyPath := cm.GetCAKeyPath()

	if _, err := os.Stat(certPath); err == nil {
		if _, err := os.Stat(keyPath); err == nil {
			return nil
		}
	}

	return cm.GenerateCA()
}

// GetServerCertPEMPath returns the path to the server certificate PEM.
func (cm *CertificateManager) GetServerCertPEMPath() string {
	return filepath.Join(cm.CertsDir, "server.crt")
}

// GetServerKeyPEMPath returns the path to the server private key PEM.
func (cm *CertificateManager) GetServerKeyPEMPath() string {
	return filepath.Join(cm.CertsDir, "server.key")
}

// GetServerTLSConfig returns a TLS config serving the server certificate.
// If the certificate doesn't exist or needs to be replaced, it generates one
// for the given domains.
//
// The config looks the certificate up for each handshake, so that a later
// EnsureServerCertificate takes effect without a restart. Certificates stays
// empty on purpose: crypto/tls prefers it over GetCertificate for clients that
// send no SNI, which is every client connecting to an IP address.
func (cm *CertificateManager) GetServerTLSConfig(domains []string) (*tls.Config, error) {
	if _, err := cm.EnsureServerCertificate(domains); err != nil {
		if cm.serving.Load() == nil {
			return nil, err
		}

		log.Printf("Warning: Failed to renew the server certificate, keeping the existing one: %v", err)
	}

	return &tls.Config{
		GetCertificate: cm.GetCertificate,
		MinVersion:     tls.VersionTLS12,
		CipherSuites: []uint16{
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
			tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
		},
	}, nil
}

// GetCertificate implements tls.Config.GetCertificate.
func (cm *CertificateManager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if cert := cm.serving.Load(); cert != nil {
		return cert, nil
	}

	return nil, errors.New("no server certificate available")
}

// ServingCertificate returns the server certificate currently handed out to
// clients, or nil while there is none yet.
func (cm *CertificateManager) ServingCertificate() *x509.Certificate {
	if cert := cm.serving.Load(); cert != nil {
		return cert.Leaf
	}

	return nil
}

// EnsureServerCertificate replaces the server certificate on disk when needed
// (see serverCertReplaceReason) and makes the result the one being served. It
// reports whether the certificate was replaced. If that fails, an existing
// certificate that still loads stays in use, and the error is returned.
func (cm *CertificateManager) EnsureServerCertificate(domains []string) (bool, error) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cm.domains = domains

	return cm.ensureServerCertificate(domains)
}

func (cm *CertificateManager) ensureServerCertificate(domains []string) (bool, error) {
	reason := cm.serverCertReplaceReason(domains)

	var replaceErr error

	if reason != "" {
		log.Printf("[TLS] Generating a new server certificate: %s", reason)

		replaceErr = cm.replaceServerCertificate(domains)
	}

	cert, err := tls.LoadX509KeyPair(cm.GetServerCertPEMPath(), cm.GetServerKeyPEMPath())
	if err != nil {
		return false, errors.Join(replaceErr, err)
	}

	cm.serving.Store(&cert)

	return reason != "" && replaceErr == nil, replaceErr
}

// serverCertReplaceReason says why the server certificate on disk has to be
// replaced, or returns "" if it can stay.
//
// A certificate AfterTouch didn't issue (an operator may have put their own in
// place) is only replaced when it doesn't cover the domains, never for its age.
func (cm *CertificateManager) serverCertReplaceReason(domains []string) string {
	leaf, err := readCertificate(cm.GetServerCertPEMPath())
	if err != nil {
		return "no usable certificate found"
	}

	covered := make(map[string]bool)
	for _, d := range leaf.DNSNames {
		covered[d] = true
	}

	for _, ip := range leaf.IPAddresses {
		covered[ip.String()] = true
	}

	for _, d := range domains {
		if !covered[d] {
			return "the current one doesn't cover all host names"
		}
	}

	ca, err := readCertificate(cm.GetCACertPath())
	if err != nil {
		return ""
	}

	signedByCA := leaf.CheckSignatureFrom(ca) == nil
	if !signedByCA && !hasOwnIssuerName(leaf) {
		return ""
	}

	if !signedByCA {
		return "the current one was signed by a previous CA"
	}

	if _, err := tls.LoadX509KeyPair(cm.GetServerCertPEMPath(), cm.GetServerKeyPEMPath()); err != nil {
		return "the current one doesn't load together with its key"
	}

	// Near the end of the CA's own life a new certificate wouldn't last any
	// longer than the current one, so replacing it would only repeat forever.
	if leaf.NotAfter.Sub(cm.now()) <= serverCertRenewBefore && ca.NotAfter.After(leaf.NotAfter) {
		return "the current one expires on " + leaf.NotAfter.UTC().Format("2006-01-02")
	}

	return ""
}

// hasOwnIssuerName reports whether the certificate names an AfterTouch CA as
// its issuer, under the current or the pre-rebranding name.
func hasOwnIssuerName(cert *x509.Certificate) bool {
	for _, org := range cert.Issuer.Organization {
		if org == "AfterTouch" || org == "SoundTouch Local Service" {
			return true
		}
	}

	return false
}

func (cm *CertificateManager) replaceServerCertificate(domains []string) error {
	certPEM, keyPEM, err := cm.GenerateCertificate(domains)
	if err != nil {
		return err
	}

	return cm.writePair(cm.GetServerCertPEMPath(), cm.GetServerKeyPEMPath(), certPEM, keyPEM)
}

// writePair writes a certificate and its key. Both are complete on disk before
// either takes the place of an old one, so a full or read-only disk leaves the
// old pair intact.
func (cm *CertificateManager) writePair(certPath, keyPath string, certPEM, keyPEM []byte) error {
	if err := os.MkdirAll(cm.CertsDir, 0755); err != nil {
		return err
	}

	certTmp := certPath + ".tmp"
	keyTmp := keyPath + ".tmp"

	defer func() {
		_ = os.Remove(certTmp)
		_ = os.Remove(keyTmp)
	}()

	if err := os.WriteFile(certTmp, certPEM, 0644); err != nil {
		return err
	}

	if err := os.WriteFile(keyTmp, keyPEM, 0600); err != nil {
		return err
	}

	if err := os.Rename(keyTmp, keyPath); err != nil {
		return err
	}

	return os.Rename(certTmp, certPath)
}

func readCertificate(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("no PEM data in %s", path)
	}

	return x509.ParseCertificate(block.Bytes)
}

// GenerateCA generates a new CA certificate and key.
func (cm *CertificateManager) GenerateCA() error {
	certPEM, keyPEM, err := cm.newCA()
	if err != nil {
		return err
	}

	return cm.writePair(cm.GetCACertPath(), cm.GetCAKeyPath(), certPEM, keyPEM)
}

func (cm *CertificateManager) newCA() (certPEM, keyPEM []byte, err error) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}

	notBefore := cm.now()
	notAfter := notBefore.Add(10 * 365 * 24 * time.Hour) // 10 years

	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}

	template := x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               cm.caName(notBefore, serialNumber),
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, err
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})

	return certPEM, keyPEM, nil
}

// caName is different for every CA, because a speaker can trust several at a
// time: the old and the new one during a replacement, or those of more than one
// AfterTouch. The unit names the host, to tell whose CA it is.
func (cm *CertificateManager) caName(created time.Time, serial *big.Int) pkix.Name {
	name := pkix.Name{
		Organization: []string{"AfterTouch"},
		CommonName:   fmt.Sprintf("AfterTouch Local Root CA %s %x", created.UTC().Format("2006-01-02"), serial.FillBytes(make([]byte, 16))[:3]),
	}

	if cm.CommonName != "" {
		name.OrganizationalUnit = []string{cm.CommonName}
	}

	return name
}

// GenerateCertificate generates a certificate for the given domains signed by the CA.
func (cm *CertificateManager) GenerateCertificate(domains []string) ([]byte, []byte, error) {
	if err := cm.EnsureCA(); err != nil {
		return nil, nil, err
	}

	caCertPEM, err := os.ReadFile(cm.GetCACertPath())
	if err != nil {
		return nil, nil, err
	}

	caKeyPEM, err := os.ReadFile(cm.GetCAKeyPath())
	if err != nil {
		return nil, nil, err
	}

	caBlock, _ := pem.Decode(caCertPEM)

	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}

	keyBlock, _ := pem.Decode(caKeyPEM)

	caKey, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}

	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}

	now := cm.now()
	notBefore := now.Add(-serverCertBackdate)

	// A certificate can't be trusted for longer than the CA that signed it.
	notAfter := now.Add(serverCertValidity)
	if notAfter.After(caCert.NotAfter) {
		notAfter = caCert.NotAfter
	}

	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}

	var (
		dnsNames    []string
		ipAddresses []net.IP
	)

	for _, domain := range domains {
		if ip := net.ParseIP(domain); ip != nil {
			ipAddresses = append(ipAddresses, ip)
		} else {
			dnsNames = append(dnsNames, domain)
		}
	}

	cn := cm.CommonName
	if cn == "" {
		cn = "localhost"
	}

	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"AfterTouch"},
			CommonName:   cn,
		},
		NotBefore:   notBefore,
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    dnsNames,
		IPAddresses: ipAddresses,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, caCert, &priv.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})

	return certPEM, keyPEM, nil
}
