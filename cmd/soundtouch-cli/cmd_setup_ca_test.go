package main

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/certmanager"
	"github.com/gesellix/bose-soundtouch/pkg/service/setup"
)

func newTestCA(t *testing.T, host string) *x509.Certificate {
	t.Helper()

	cm := certmanager.NewCertificateManager(t.TempDir())
	cm.CommonName = host

	if err := cm.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	return cm.CACert()
}

func TestSelectCAs(t *testing.T) {
	a, b := newTestCA(t, "a"), newTestCA(t, "b")
	cas := []*x509.Certificate{a, b}
	full := certmanager.Fingerprint(b)

	cases := []struct {
		name  string
		given []string
		want  int // -1 = error
	}{
		{"short", []string{certmanager.ShortFingerprint(b)}, 1},
		{"full, as openssl prints it", []string{strings.ToUpper(full[:2] + ":" + full[2:4] + ":" + full[4:])}, 1},
		{"both", []string{certmanager.ShortFingerprint(a), certmanager.ShortFingerprint(b)}, 2},
		{"all", []string{"all"}, 2},
		{"too short", []string{full[:4]}, -1},
		{"empty", []string{""}, -1},
		{"unknown", []string{"zzzzzzzz"}, -1},
		{"one of two unknown", []string{full, "zzzzzzzz"}, -1},
	}

	for _, tc := range cases {
		got, err := selectCAs(cas, tc.given)
		if (err != nil) != (tc.want < 0) || (err == nil && len(got) != tc.want) {
			t.Errorf("%s: got %d CAs, err %v", tc.name, len(got), err)
		}

		if tc.want == 1 && err == nil && !got[0].Equal(b) {
			t.Errorf("%s: selected the wrong CA", tc.name)
		}
	}
}

func TestFormatCAs(t *testing.T) {
	a, b := newTestCA(t, "my-pi"), newTestCA(t, "")

	got := formatCAs([]*x509.Certificate{a, b}, []*x509.Certificate{a}, "http://192.0.2.10:8000", time.Now())
	lines := strings.Split(strings.TrimSpace(got), "\n")

	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got:\n%s", got)
	}

	for _, want := range []string{"my-pi", a.NotBefore.UTC().Format("2006-01-02"), certmanager.ShortFingerprint(a), "in use by http://192.0.2.10:8000"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("%q is missing in: %s", want, lines[0])
		}
	}

	if !strings.Contains(lines[1], "unknown host") || strings.Contains(lines[1], "in use") {
		t.Errorf("unexpected line: %s", lines[1])
	}

	if got := formatCAs([]*x509.Certificate{a}, nil, "", a.NotAfter.Add(time.Hour)); !strings.Contains(got, "expired") {
		t.Errorf("expired CA isn't marked: %s", got)
	}
}

// bundleSSH only answers the probe that reads the CA bundle.
type bundleSSH struct{ bundle string }

func (s bundleSSH) Run(string) (string, error) {
	return "@SSH_OK@\n@FILE@/etc/pki/tls/certs/ca-bundle.crt@\n" +
		base64.StdEncoding.EncodeToString([]byte(s.bundle)) + "\n@END@\n", nil
}
func (bundleSSH) UploadContent([]byte, string) error { return nil }
func (bundleSSH) Connect() error                     { return nil }
func (bundleSSH) Close() error                       { return nil }

func TestSelectRevertedCAs(t *testing.T) {
	a, b := newTestCA(t, "host-a"), newTestCA(t, "host-b")

	run := func(fingerprints []string, cas ...*x509.Certificate) (*setup.Manager, error) {
		bundle := setup.CALabel + "\n"
		for _, ca := range cas {
			bundle += string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}))
		}

		bundle += setup.CALabel + "\n"

		m := setup.NewManager("", nil, nil)
		m.NewSSH = func(string) setup.SSHClient { return bundleSSH{bundle} }

		return m, selectRevertedCAs(m, "192.0.2.10", fingerprints)
	}

	if m, err := run(nil, a); err != nil || m.RevertCA != nil {
		t.Errorf("a single CA needs no choice, got %v", err)
	}

	// The message has to help with the choice.
	if _, err := run(nil, a, b); err == nil || !strings.Contains(err.Error(), "host-a") || !strings.Contains(err.Error(), certmanager.ShortFingerprint(b)) {
		t.Errorf("expected an error listing both CAs, got %v", err)
	}

	m, err := run([]string{certmanager.ShortFingerprint(b)}, a, b)
	if err != nil {
		t.Fatal(err)
	}

	if m.RevertCA(a) || !m.RevertCA(b) {
		t.Error("reverts the wrong CA")
	}
}
