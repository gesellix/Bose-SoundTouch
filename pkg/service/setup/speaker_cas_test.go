package setup

import (
	"crypto/x509"
	"strings"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/service/certmanager"
)

func testCA(t *testing.T, host string) (*certmanager.CertificateManager, *x509.Certificate) {
	t.Helper()

	cm := certmanager.NewCertificateManager(t.TempDir())
	cm.CommonName = host

	if err := cm.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	return cm, cm.CACert()
}

func TestMergeCAs(t *testing.T) {
	_, a := testCA(t, "a")
	_, b := testCA(t, "b")
	_, c := testCA(t, "c")
	isB := func(ca *x509.Certificate) bool { return ca.Equal(b) }

	merged, dropped := mergeCAs([]*x509.Certificate{a, b, a}, []*x509.Certificate{c, c}, isB)
	if len(merged) != 2 || !merged[0].Equal(a) || !merged[1].Equal(c) || dropped != 2 {
		t.Errorf("want a and c with 2 dropped, got %d CAs with %d dropped", len(merged), dropped)
	}

	// What is to be installed counts, even if it looks obsolete.
	merged, _ = mergeCAs([]*x509.Certificate{b}, []*x509.Certificate{b}, isB)
	if len(merged) != 1 {
		t.Errorf("want b once, got %d CAs", len(merged))
	}
}

func TestLabelledCAs_IgnoresAnUnclosedEntry(t *testing.T) {
	_, a := testCA(t, "a")
	_, b := testCA(t, "b")
	_, factory := testCA(t, "")

	bundle := string(encodeCA(factory)) + labelledEntry([]*x509.Certificate{a}) + string(encodeCA(factory))

	if got := labelledCAs(bundle); len(got) != 1 || !got[0].Equal(a) {
		t.Errorf("want a, got %d CAs", len(got))
	}

	if got := labelledCAs(bundle + CALabel + "\n" + string(encodeCA(b))); len(got) != 1 {
		t.Errorf("want only a, got %d CAs", len(got))
	}
}

// Reverting a speaker takes back what this instance did, not more.
func TestRevertCACert_KeepsOtherInstances(t *testing.T) {
	own, ownCA := testCA(t, "own")
	_, otherCA := testCA(t, "other")
	_, factory := testCA(t, "")

	revert := func(crypto *certmanager.CertificateManager) string {
		bundle := string(encodeCA(factory)) + labelledEntry([]*x509.Certificate{otherCA, ownCA})
		client := &mockSSH{
			runFunc: func(command string) (string, error) {
				if strings.HasPrefix(command, "cat ") {
					return bundle, nil
				}

				return "", nil
			},
			uploadContentFunc: func(content []byte, _ string) error {
				bundle = string(content)
				return nil
			},
		}

		NewManager("http://localhost:8000", nil, crypto).revertCACert(client, remountRootRW)

		return bundle
	}

	if got := labelledCAs(revert(own)); len(got) != 1 || !got[0].Equal(otherCA) {
		t.Errorf("want only the other instance's CA, got %d", len(got))
	}

	// Without knowing which CA is ours, the speaker goes back to factory state.
	if got := revert(nil); strings.TrimSpace(got) != strings.TrimSpace(string(encodeCA(factory))) {
		t.Errorf("want the factory bundle, got:\n%s", got)
	}
}
