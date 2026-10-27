package catalog

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const maxConfiguredCatalogBytes = 8 << 20

// ReadConfiguredFile reads a versioned file of curated replay candidates.
func ReadConfiguredFile(path string) ([]Entry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open configured catalog: %w", err)
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxConfiguredCatalogBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read configured catalog: %w", err)
	}

	if len(data) > maxConfiguredCatalogBytes {
		return nil, fmt.Errorf("configured catalog exceeds %d bytes", maxConfiguredCatalogBytes)
	}

	if !utf8.Valid(data) {
		return nil, fmt.Errorf("configured catalog must be valid UTF-8")
	}

	var doc struct {
		Version int     `json:"version"`
		Entries []Entry `json:"entries"`
	}
	if err = json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode configured catalog: %w", err)
	}

	if doc.Version != 1 || doc.Entries == nil {
		return nil, fmt.Errorf("unsupported configured catalog schema")
	}

	for i := range doc.Entries {
		if strings.TrimSpace(doc.Entries[i].Source) == "" || strings.TrimSpace(doc.Entries[i].Location) == "" {
			return nil, fmt.Errorf("configured catalog entry %d needs source and location", i)
		}
	}

	return doc.Entries, nil
}
