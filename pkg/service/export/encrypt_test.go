package export

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"filippo.io/age"
)

// TestDiagnosticPublicKeyParseable ensures the embedded diagnostic-pq.pub is a
// valid post-quantum age recipient. Catches a truncated or corrupted embed
// before it reaches a user trying to send a report.
func TestDiagnosticPublicKeyParseable(t *testing.T) {
	key := diagnosticPublicKey()
	if key == "" {
		t.Fatal("embedded diagnostic-pq.pub is empty")
	}
	if _, err := age.ParseHybridRecipient(key); err != nil {
		t.Errorf("embedded diagnostic-pq.pub is not a valid age hybrid recipient: %v", err)
	}
}

// TestDiagnosticPublicKeyMatchesCommittedCopy guards against the embedded key
// drifting from keys/public/diagnostic-pq.pub, the copy users compare against.
func TestDiagnosticPublicKeyMatchesCommittedCopy(t *testing.T) {
	committed, err := os.ReadFile("../../../keys/public/diagnostic-pq.pub")
	if err != nil {
		t.Fatalf("read committed public key: %v", err)
	}
	if got, want := diagnosticPublicKey(), strings.TrimSpace(string(committed)); got != want {
		t.Error("pkg/service/export/diagnostic-pq.pub differs from keys/public/diagnostic-pq.pub")
	}
}

// TestEncryptDiagnosticIsPostQuantum checks that a report is wrapped with the
// hybrid ML-KEM-768 + X25519 stanza, not a classic X25519 or SSH one.
func TestEncryptDiagnosticIsPostQuantum(t *testing.T) {
	out, err := EncryptDiagnostic([]byte("report"))
	if err != nil {
		t.Fatalf("EncryptDiagnostic: %v", err)
	}
	header, _, _ := bytes.Cut(out, []byte("\n---"))
	if !bytes.Contains(header, []byte("\n-> mlkem768x25519 ")) {
		t.Errorf("age header has no mlkem768x25519 stanza:\n%s", header)
	}
	if bytes.Contains(header, []byte("\n-> ssh-")) || bytes.Contains(header, []byte("\n-> X25519 ")) {
		t.Errorf("age header still contains a non-post-quantum stanza:\n%s", header)
	}
}
