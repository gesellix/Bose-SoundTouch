package certmanager

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var testDomains = []string{"localhost", "192.0.2.10"}

func newTestManager(t *testing.T) (*CertificateManager, *time.Time) {
	t.Helper()

	now := time.Now()
	cm := NewCertificateManager(filepath.Join(t.TempDir(), "certs"))
	cm.now = func() time.Time { return now }

	return cm, &now
}

func ensure(t *testing.T, cm *CertificateManager, wantReplaced bool) *x509.Certificate {
	t.Helper()

	replaced, err := cm.EnsureServerCertificate(testDomains)
	if err != nil {
		t.Fatalf("EnsureServerCertificate: %v", err)
	}

	if replaced != wantReplaced {
		t.Fatalf("replaced = %v, want %v", replaced, wantReplaced)
	}

	return cm.ServingCertificate()
}

func TestServerCertificateIsRenewedBeforeExpiry(t *testing.T) {
	cm, now := newTestManager(t)
	first := ensure(t, cm, true)

	*now = first.NotAfter.Add(-31 * 24 * time.Hour)

	ensure(t, cm, false)

	*now = first.NotAfter.Add(-29 * 24 * time.Hour)
	second := ensure(t, cm, true)

	if !second.NotAfter.After(first.NotAfter) {
		t.Errorf("renewed certificate ends on %s, not after %s", second.NotAfter, first.NotAfter)
	}

	ca, err := readCertificate(cm.GetCACertPath())
	if err != nil {
		t.Fatal(err)
	}

	if err := second.CheckSignatureFrom(ca); err != nil {
		t.Errorf("renewed certificate isn't signed by the same CA: %v", err)
	}

	ensure(t, cm, false)
}

func TestExpiredServerCertificateIsReplaced(t *testing.T) {
	cm, now := newTestManager(t)
	first := ensure(t, cm, true)

	*now = first.NotAfter.Add(24 * time.Hour)

	ensure(t, cm, true)
}

// A running listener has to pick up the renewed certificate, also for clients
// that connect to an IP address and so send no SNI.
func TestRenewedCertificateIsServedWithoutRestart(t *testing.T) {
	cm, now := newTestManager(t)

	cfg, err := cm.GetServerTLSConfig(testDomains)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func(c net.Conn) {
				_ = c.(*tls.Conn).Handshake()
				_ = c.Close()
			}(conn)
		}
	}()

	servedSerial := func(serverName string) string {
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{ServerName: serverName, InsecureSkipVerify: true}) //nolint:gosec
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()

		return conn.ConnectionState().PeerCertificates[0].SerialNumber.String()
	}

	before := cm.ServingCertificate()
	*now = before.NotAfter.Add(-24 * time.Hour)
	after := ensure(t, cm, true)

	if before.SerialNumber.Cmp(after.SerialNumber) == 0 {
		t.Fatal("certificate wasn't replaced")
	}

	for _, name := range []string{"localhost", "127.0.0.1"} {
		if got := servedSerial(name); got != after.SerialNumber.String() {
			t.Errorf("%s: served the old certificate", name)
		}
	}
}

func TestServerCertificateEndsWithTheCA(t *testing.T) {
	cm, now := newTestManager(t)

	if err := cm.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	ca, err := readCertificate(cm.GetCACertPath())
	if err != nil {
		t.Fatal(err)
	}

	*now = ca.NotAfter.Add(-10 * 24 * time.Hour)

	leaf := ensure(t, cm, true)
	if !leaf.NotAfter.Equal(ca.NotAfter) {
		t.Errorf("leaf ends on %s, want the CA's %s", leaf.NotAfter, ca.NotAfter)
	}

	// Inside the renewal window, but a new one wouldn't last longer.
	ensure(t, cm, false)
}

// Removing the CA files is the documented way to get a new CA.
func TestServerCertificateFollowsANewCA(t *testing.T) {
	cm, _ := newTestManager(t)
	ensure(t, cm, true)

	for _, f := range []string{cm.GetCACertPath(), cm.GetCAKeyPath()} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}

	if err := cm.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	leaf := ensure(t, cm, true)

	ca, err := readCertificate(cm.GetCACertPath())
	if err != nil {
		t.Fatal(err)
	}

	if err := leaf.CheckSignatureFrom(ca); err != nil {
		t.Errorf("server certificate isn't signed by the new CA: %v", err)
	}
}

func TestOperatorProvidedCertificateIsNotRenewed(t *testing.T) {
	other, _ := newTestManager(t)
	cm, now := newTestManager(t)

	if err := cm.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	own := foreignLeaf(t, other)
	for from, to := range map[string]string{
		other.GetServerCertPEMPath(): cm.GetServerCertPEMPath(),
		other.GetServerKeyPEMPath():  cm.GetServerKeyPEMPath(),
	} {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(to, data, 0600); err != nil {
			t.Fatal(err)
		}
	}

	*now = own.NotAfter.Add(-24 * time.Hour)

	if got := ensure(t, cm, false); got.SerialNumber.Cmp(own.SerialNumber) != 0 {
		t.Error("the operator's certificate was replaced")
	}
}

func TestFailedRenewalKeepsServingTheOldCertificate(t *testing.T) {
	cm, now := newTestManager(t)
	first := ensure(t, cm, true)

	// A directory in the way of the temporary file makes the write fail, also for root.
	if err := os.MkdirAll(filepath.Join(cm.GetServerCertPEMPath()+".tmp", "x"), 0755); err != nil {
		t.Fatal(err)
	}

	*now = first.NotAfter.Add(-24 * time.Hour)

	replaced, err := cm.EnsureServerCertificate(testDomains)
	if err == nil || replaced {
		t.Fatalf("expected a failure, got replaced=%v err=%v", replaced, err)
	}

	if cm.ServingCertificate().SerialNumber.Cmp(first.SerialNumber) != 0 {
		t.Error("no longer serving the previous certificate")
	}

	if _, err := cm.GetServerTLSConfig(testDomains); err != nil {
		t.Errorf("a failed renewal must not disable HTTPS: %v", err)
	}
}

// foreignLeaf writes a self-signed certificate that doesn't name AfterTouch as
// its issuer to cm's server certificate files.
func foreignLeaf(t *testing.T, cm *CertificateManager) *x509.Certificate {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "Operator CA", Organization: []string{"Example"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(90 * 24 * time.Hour),
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("192.0.2.10")},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(cm.CertsDir, 0755); err != nil {
		t.Fatal(err)
	}

	write := func(path, blockType string, data []byte) {
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
	}

	write(cm.GetServerCertPEMPath(), "CERTIFICATE", der)
	write(cm.GetServerKeyPEMPath(), "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key))

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	return cert
}
