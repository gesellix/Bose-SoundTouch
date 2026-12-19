package certmanager

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
)

// Fingerprint returns the SHA-256 fingerprint of a certificate in hex.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)

	return hex.EncodeToString(sum[:])
}

// ShortFingerprint is enough to tell the few CAs on a speaker apart.
func ShortFingerprint(cert *x509.Certificate) string {
	return Fingerprint(cert)[:8]
}

// DescribeCA says where an AfterTouch CA comes from, for people to decide
// whether it is still needed. Only CAs created after v0.143.0 name their host.
func DescribeCA(ca *x509.Certificate) string {
	host := "unknown host"
	if len(ca.Subject.OrganizationalUnit) > 0 {
		host = "host " + ca.Subject.OrganizationalUnit[0]
	}

	return fmt.Sprintf("%s, created %s, valid until %s, SHA-256 %s", host,
		ca.NotBefore.UTC().Format("2006-01-02"), ca.NotAfter.UTC().Format("2006-01-02"), ShortFingerprint(ca))
}
