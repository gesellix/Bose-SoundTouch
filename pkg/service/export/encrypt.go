// Package export provides encryption helpers for the diagnostic export feature.
package export

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"

	"filippo.io/age"
)

// diagnosticPublicKeyRaw is the maintainer's post-quantum age recipient
// (ML-KEM-768 + X25519 hybrid, "age1pq1..."), embedded at compile time.
// diagnostic-pq.pub is kept in sync with keys/public/diagnostic-pq.pub by
// scripts/setup-diagnostic-key.sh.
//
//go:embed diagnostic-pq.pub
var diagnosticPublicKeyRaw string

// diagnosticPublicKey returns the trimmed age recipient string.
func diagnosticPublicKey() string {
	return strings.TrimSpace(diagnosticPublicKeyRaw)
}

// EncryptDiagnostic encrypts plaintext to the embedded post-quantum age
// recipient and returns the age-encrypted bytes. The result can only be
// decrypted with the matching identity (keys/private/diagnostic-pq.txt).
func EncryptDiagnostic(plaintext []byte) ([]byte, error) {
	recipient, err := age.ParseHybridRecipient(diagnosticPublicKey())
	if err != nil {
		return nil, fmt.Errorf("parse recipient key: %w", err)
	}

	var buf bytes.Buffer

	w, err := age.Encrypt(&buf, recipient)
	if err != nil {
		return nil, fmt.Errorf("age encrypt: %w", err)
	}

	if _, err := w.Write(plaintext); err != nil {
		return nil, fmt.Errorf("write plaintext: %w", err)
	}

	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("close age writer: %w", err)
	}

	return buf.Bytes(), nil
}
