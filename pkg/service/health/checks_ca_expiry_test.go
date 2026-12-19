package health

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"strings"
	"testing"
	"time"
)

// buildCA returns a CA cert with the given NotBefore / NotAfter.
// Self-signed; subject doesn't matter for these tests.
func buildCA(t *testing.T, notBefore, notAfter time.Time) *x509.Certificate {
	t.Helper()

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(2026),
		Subject:               pkix.Name{CommonName: "AfterTouch Local Root CA", Organization: []string{"AfterTouch Test"}},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	template.Issuer = template.Subject

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}

	cert, err := x509.ParseCertificate(derBytes)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}

	return cert
}

func TestCAExpiry_HealthyCertProducesNoFinding(t *testing.T) {
	now := time.Now()
	cert := buildCA(t, now.Add(-30*24*time.Hour), now.Add(2*365*24*time.Hour))

	got := runCACertExpiryCheck(func() *x509.Certificate { return cert }, now)
	if len(got) != 0 {
		t.Errorf("expected no findings for healthy cert, got %+v", got)
	}
}

func TestCAExpiry_InfoLevelInsideNinetyDays(t *testing.T) {
	now := time.Now()
	cert := buildCA(t, now.Add(-30*24*time.Hour), now.Add(60*24*time.Hour))

	got := runCACertExpiryCheck(func() *x509.Certificate { return cert }, now)
	if len(got) != 1 || got[0].Severity != SeverityInfo {
		t.Fatalf("expected one info finding, got %+v", got)
	}

	if !strings.Contains(got[0].Message, "60") {
		t.Errorf("expected day count in message, got %q", got[0].Message)
	}
}

func TestCAExpiry_WarningInsideThirtyDays(t *testing.T) {
	now := time.Now()
	cert := buildCA(t, now.Add(-30*24*time.Hour), now.Add(15*24*time.Hour))

	got := runCACertExpiryCheck(func() *x509.Certificate { return cert }, now)
	if len(got) != 1 || got[0].Severity != SeverityWarning {
		t.Fatalf("expected one warning, got %+v", got)
	}

	if !strings.Contains(got[0].Message, "15") {
		t.Errorf("expected day count in message, got %q", got[0].Message)
	}

	if fixes := got[0].QuickFixes; len(fixes) != 1 || fixes[0].ID != FixIDRotateCA {
		t.Errorf("expected the button to replace the CA, got %+v", fixes)
	}
}

func TestCAExpiry_ErrorWhenExpired(t *testing.T) {
	now := time.Now()
	cert := buildCA(t, now.Add(-365*24*time.Hour), now.Add(-2*24*time.Hour))

	got := runCACertExpiryCheck(func() *x509.Certificate { return cert }, now)
	if len(got) != 1 || got[0].Severity != SeverityError {
		t.Fatalf("expected one error, got %+v", got)
	}

	if !strings.Contains(got[0].Message, "expired") {
		t.Errorf("expected 'expired' in message, got %q", got[0].Message)
	}

	if !strings.Contains(got[0].Message, "2 day") {
		t.Errorf("expected day count in message, got %q", got[0].Message)
	}
}

func TestCAExpiry_NoCAGracefulInfo(t *testing.T) {
	got := runCACertExpiryCheck(func() *x509.Certificate { return nil }, time.Now())
	if len(got) != 1 || got[0].Severity != SeverityInfo {
		t.Fatalf("expected one info finding when CA missing, got %+v", got)
	}
}

func TestCAExpiry_NilLoaderSkipsEntirely(t *testing.T) {
	got := runCACertExpiryCheck(nil, time.Now())
	if len(got) != 0 {
		t.Errorf("expected no findings with nil loader, got %+v", got)
	}
}
