//go:build ignore

// decrypt-diagnostic.go — maintainer-side helper to decrypt a diagnostic report.
//
// The decrypted content is a .tar.gz archive containing:
//   - diagnostic.json   structured health/device summary
//   - datastore/...     raw XML files from the sender's datastore
//
// Usage:
//
//	# Decrypt to stdout and extract in one step:
//	go run scripts/decrypt-diagnostic.go aftertouch-diagnostic-<timestamp>.age | tar xz
//
//	# Or decrypt to a .tar.gz file first:
//	go run scripts/decrypt-diagnostic.go aftertouch-diagnostic-<timestamp>.age > report.tar.gz
//	tar xzf report.tar.gz
//
// Keys are read relative to the repo root:
//   - keys/private/diagnostic-pq.txt  post-quantum age identity, for reports
//     from releases that embed diagnostic-pq.pub
//   - keys/private/diagnostic         legacy SSH ed25519 key, for reports from
//     older releases that embedded the SSH public key
//
// Whichever of the two exists is loaded; age picks the one the report was
// encrypted to.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"filippo.io/age"
	"filippo.io/age/agessh"
)

const (
	pqKeyPath     = "keys/private/diagnostic-pq.txt"
	legacyKeyPath = "keys/private/diagnostic"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run scripts/decrypt-diagnostic.go <file.age>")
		os.Exit(1)
	}

	ids, err := loadIdentities()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	f, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "open %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	defer f.Close()

	r, err := age.Decrypt(f, ids...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "decrypt: %v\n", err)
		os.Exit(1)
	}

	if _, err := io.Copy(os.Stdout, r); err != nil {
		fmt.Fprintf(os.Stderr, "write: %v\n", err)
		os.Exit(1)
	}
}

// loadIdentities returns every diagnostic identity present on disk. A missing
// key file is skipped; an unreadable or unparseable one is an error.
func loadIdentities() ([]age.Identity, error) {
	var ids []age.Identity

	if f, err := os.Open(pqKeyPath); err == nil {
		pq, perr := age.ParseIdentities(f)
		f.Close()
		if perr != nil {
			return nil, fmt.Errorf("parse %s: %w", pqKeyPath, perr)
		}
		ids = append(ids, pq...)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", pqKeyPath, err)
	}

	if b, err := os.ReadFile(legacyKeyPath); err == nil {
		id, perr := agessh.ParseIdentity(b)
		if perr != nil {
			return nil, fmt.Errorf("parse %s: %w", legacyKeyPath, perr)
		}
		ids = append(ids, id)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", legacyKeyPath, err)
	}

	if len(ids) == 0 {
		return nil, fmt.Errorf("no diagnostic key found (looked for %s and %s)", pqKeyPath, legacyKeyPath)
	}

	return ids, nil
}
