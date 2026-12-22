// Package saved persists the installation's explicitly saved content,
// independently of the learned catalog and the speakers' six preset slots.
// One process must own each file and share one FileStore instance for that path.
// The mutex protects operations in that instance; it is not a cross-process lock.
package saved

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gesellix/bose-soundtouch/pkg/service/catalog"
)

const (
	// MaxFileBytes is the largest serialized library an Add can produce.
	MaxFileBytes = 1 << 20
	// WarnAtBytes indicates that the serialized library is nearing capacity.
	WarnAtBytes = MaxFileBytes * 4 / 5
	// WarnEntryBytes flags unusually large serialized entries without rejecting them.
	WarnEntryBytes = 4 << 10
	maxItemBytes   = 64 << 10
	// Read and removal remain available for older libraries above the add limit.
	maxReadBytes  = 16 << 20
	schemaVersion = 1
)

// ErrLibraryFull reports that adding an entry would exceed MaxFileBytes.
var ErrLibraryFull = errors.New("saved library full, remove some entries")

// Item is the stable storage and API representation of replay metadata.
// Its JSON keys match the corresponding catalog fields.
type Item struct {
	Source        string `json:"source"`
	SourceAccount string `json:"source_account,omitempty"`
	Location      string `json:"location"`
	Type          string `json:"type,omitempty"`
	Name          string `json:"name,omitempty"`
	ContainerArt  string `json:"container_art,omitempty"`
}

// Entry is one explicitly saved, replayable content item.
type Entry struct {
	ID          string    `json:"id"`
	ContentItem Item      `json:"content_item"`
	AddedAt     time.Time `json:"added_at"`
}

// LargeEntry describes an oversized entry without exposing replay locations.
type LargeEntry struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Bytes  int    `json:"bytes"`
}

// Snapshot is the library and its size information from a single read.
type Snapshot struct {
	Entries      []Entry      `json:"entries"`
	Count        int          `json:"count"`
	FileBytes    int          `json:"file_bytes"`
	MaxFileBytes int          `json:"max_file_bytes"`
	WarnAtBytes  int          `json:"warn_at_bytes"`
	LargeEntries []LargeEntry `json:"large_entries"`
}

type document struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

type diskDocument struct {
	Version int               `json:"version"`
	Entries []json.RawMessage `json:"entries"`
}

type storeContents struct {
	entries []Entry
	rows    []json.RawMessage
	size    int
}

// FileStore stores saved items in a versioned JSON file. It rereads the file on
// every operation so read errors never turn into an empty replacement store.
type FileStore struct {
	mu   sync.Mutex
	path string
}

// NewFileStore constructs a store; it does not read or create the file.
func NewFileStore(path string) *FileStore {
	return &FileStore{path: path}
}

// Validate checks that an item can be saved for replay. Provider locations are
// opaque: they need not be URLs. Preset eligibility does not govern Saved.
// Validation never normalizes the content that will be persisted.
func Validate(item Item) error {
	if !item.hasReplayFields() {
		return fmt.Errorf("saved items require a source and location")
	}

	switch strings.ToUpper(strings.TrimSpace(item.Source)) {
	case "STANDBY", "AUX", "AIRPLAY", "BLUETOOTH":
		return fmt.Errorf("this source cannot be saved for replay")
	}

	for _, value := range []string{item.Source, item.Location, item.SourceAccount, item.Type, item.Name, item.ContainerArt} {
		if !utf8.ValidString(value) {
			return fmt.Errorf("saved content must be valid UTF-8")
		}
	}

	data, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("encode saved content: %w", err)
	}

	if len(data) > maxItemBytes {
		return fmt.Errorf("saved content exceeds %d bytes", maxItemBytes)
	}

	return nil
}

func (item Item) hasReplayFields() bool {
	return strings.TrimSpace(item.Source) != "" && strings.TrimSpace(item.Location) != ""
}

func identity(item Item) string {
	return catalog.Identity(item.Source, item.SourceAccount, item.Location)
}

// The assigned ID is persisted and remains authoritative if identity rules change.
func itemID(item Item) string {
	sum := sha256.Sum256([]byte(identity(item)))
	return hex.EncodeToString(sum[:])
}

// List returns saved items and usage information, newest first. A missing file
// is an empty library. Invalid or unreadable persisted state returns an error.
func (s *FileStore) List() (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	contents, err := s.read()
	if err != nil {
		return Snapshot{}, err
	}

	snapshot := Snapshot{
		Entries: contents.entries, Count: len(contents.entries), FileBytes: contents.size,
		MaxFileBytes: MaxFileBytes, WarnAtBytes: WarnAtBytes, LargeEntries: []LargeEntry{},
	}
	for i, row := range contents.rows {
		if len(row) > WarnEntryBytes {
			entry := &contents.entries[i]
			snapshot.LargeEntries = append(snapshot.LargeEntries,
				LargeEntry{ID: entry.ID, Source: entry.ContentItem.Source, Bytes: len(row)})
		}
	}

	return snapshot, nil
}

// Add saves an item once. An existing identity returns its original metadata
// and timestamp without changing its position or writing the file.
// The second result reports whether the file changed.
func (s *FileStore) Add(item Item) (Entry, bool, error) {
	if err := Validate(item); err != nil {
		return Entry{}, false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	contents, err := s.read()
	if err != nil {
		return Entry{}, false, err
	}

	entries := contents.entries

	key := identity(item)
	for i := range entries {
		if identity(entries[i].ContentItem) == key {
			return entries[i], false, nil
		}
	}

	entry := Entry{ID: itemID(item), ContentItem: item, AddedAt: time.Now().UTC()}
	for i := range entries {
		if entries[i].ID == entry.ID {
			return Entry{}, false, fmt.Errorf("saved ID already assigned to different content")
		}
	}

	entries = append([]Entry{entry}, entries...)

	if err := s.write(entries); err != nil {
		return Entry{}, false, err
	}

	return entry, true, nil
}

// Remove deletes a saved entry by ID. Removing an absent ID is a no-op, including
// when the store does not yet exist. Read errors are always reported.
func (s *FileStore) Remove(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	contents, err := s.read()
	if err != nil {
		return false, err
	}

	for i := range contents.entries {
		if contents.entries[i].ID == id {
			rows := slices.Delete(contents.rows, i, i+1)
			err := s.writeRemaining(rows)

			return err == nil, err
		}
	}

	return false, nil
}

func (s *FileStore) read() (storeContents, error) {
	file, err := os.Open(s.path)
	if os.IsNotExist(err) {
		return storeContents{entries: []Entry{}}, nil
	}

	if err != nil {
		return storeContents{}, fmt.Errorf("open saved library: %w", err)
	}

	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxReadBytes+1))
	if err != nil {
		return storeContents{}, fmt.Errorf("read saved library: %w", err)
	}

	if len(data) > maxReadBytes {
		return storeContents{}, fmt.Errorf("saved library exceeds the %d-byte read limit", maxReadBytes)
	}

	if !utf8.Valid(data) {
		return storeContents{}, fmt.Errorf("saved library must be valid UTF-8")
	}

	var doc diskDocument
	if err = json.Unmarshal(data, &doc); err != nil {
		return storeContents{}, fmt.Errorf("decode saved library: %w", err)
	}

	if doc.Version != schemaVersion || doc.Entries == nil {
		return storeContents{}, fmt.Errorf("invalid saved library schema (version %d)", doc.Version)
	}

	entries, err := decodeEntries(doc.Entries)
	if err != nil {
		return storeContents{}, err
	}

	return storeContents{entries: entries, rows: doc.Entries, size: len(data)}, nil
}

func decodeEntries(rows []json.RawMessage) ([]Entry, error) {
	entries := make([]Entry, len(rows))
	seen := make(map[string]bool, len(rows))

	for i, row := range rows {
		entry := &entries[i]
		if err := json.Unmarshal(row, entry); err != nil {
			return nil, fmt.Errorf("decode saved entry %d: %w", i, err)
		}

		// Check the v1 shape, independently of admission rules and current
		// equivalence rules. Both old rows must remain removable by ID.
		if !entry.ContentItem.hasReplayFields() {
			return nil, fmt.Errorf("invalid saved content at entry %d", i)
		}

		_, err := hex.DecodeString(entry.ID)
		if len(entry.ID) != sha256.Size*2 || err != nil || entry.AddedAt.IsZero() {
			return nil, fmt.Errorf("invalid saved ID or timestamp at entry %d", i)
		}

		if seen[entry.ID] {
			return nil, fmt.Errorf("duplicate saved ID at entry %d", i)
		}

		seen[entry.ID] = true
	}

	return entries, nil
}

func (s *FileStore) write(entries []Entry) error {
	data, err := json.Marshal(document{Version: schemaVersion, Entries: entries})
	if err != nil {
		return fmt.Errorf("encode saved library: %w", err)
	}

	if len(data) > MaxFileBytes {
		return ErrLibraryFull
	}

	return s.replace(data)
}

func (s *FileStore) writeRemaining(rows []json.RawMessage) error {
	// Re-encoding untouched rows as typed entries could expand a readable
	// file beyond its read limit.
	var encoded bytes.Buffer

	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(diskDocument{Version: schemaVersion, Entries: rows}); err != nil {
		return fmt.Errorf("encode saved library: %w", err)
	}

	return s.replace(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
}

func (s *FileStore) replace(data []byte) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create saved library directory: %w", err)
	}

	file, err := os.CreateTemp(dir, ".saved-*")
	if err != nil {
		return fmt.Errorf("create saved library temporary file: %w", err)
	}

	defer func() { _ = os.Remove(file.Name()) }() // Best effort after a failed write or rename.

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write saved library: %w", err)
	}

	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync saved library: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close saved library: %w", err)
	}

	if err := os.Rename(file.Name(), s.path); err != nil {
		return fmt.Errorf("replace saved library: %w", err)
	}

	// The rename has committed. Directory sync is best effort because some
	// filesystems do not support it; do not report a committed write as failed.
	if parent, err := os.Open(dir); err == nil {
		_ = parent.Sync()
		_ = parent.Close()
	}

	return nil
}
