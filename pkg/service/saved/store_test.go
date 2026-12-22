package saved

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func station(location string) Item {
	return Item{
		Source: "TUNEIN", SourceAccount: "TUNEIN", Type: "stationurl",
		Location: location, Name: "Radio", ContainerArt: "https://example.test/art.png",
	}
}

func mustAdd(t *testing.T, store *FileStore, item Item) Entry {
	t.Helper()
	entry, changed, err := store.Add(item)
	if err != nil || !changed {
		t.Fatalf("add changed = %t, err = %v", changed, err)
	}
	return entry
}

func mustList(t *testing.T, store *FileStore) []Entry {
	t.Helper()
	snapshot, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Entries
}

func TestPersistenceOrderAndIndependentResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "saved.json")
	store := NewFileStore(path)
	if got := mustList(t, store); got == nil || len(got) != 0 {
		t.Fatalf("missing file = %#v, want []", got)
	}
	var saved []Entry
	for i := range 12 {
		item := station(fmt.Sprintf("s%d", i))
		saved = append(saved, mustAdd(t, store, item))
	}
	got := mustList(t, NewFileStore(path))
	if len(got) != len(saved) {
		t.Fatalf("got %d entries, want %d", len(got), len(saved))
	}
	for i := range got {
		if !reflect.DeepEqual(got[i], saved[len(saved)-1-i]) {
			t.Fatalf("entry %d changed after reopening: %+v", i, got[i])
		}
	}
	got[0].ContentItem.Name = "caller mutation"
	if next := mustList(t, store); next[0].ContentItem.Name == "caller mutation" {
		t.Fatal("List exposed mutable store state")
	}
	// Windows synthesizes POSIX mode bits from the read-only attribute; these
	// assertions describe Unix permissions, not Windows access-control lists.
	if runtime.GOOS != "windows" {
		for target, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("permissions for %s: info=%v, err=%v", target, info, err)
			}
		}
	}
	if changed, err := store.Remove(saved[5].ID); err != nil || !changed {
		t.Fatalf("remove changed = %t, err = %v", changed, err)
	}
	if len(mustList(t, NewFileStore(path))) != 11 {
		t.Fatal("removal did not persist")
	}
	if changed, err := store.Remove(saved[5].ID); err != nil || changed {
		t.Fatalf("repeated remove changed = %t, err = %v", changed, err)
	}
}

func TestNormalizedDuplicatesPreserveOriginalEntry(t *testing.T) {
	store := NewFileStore(filepath.Join(t.TempDir(), "saved.json"))
	item := station("http://192.0.2.10:8000/core02/svc-bmx-adapter-orion/prod/orion/station?data=one")
	item.Source = "LOCAL_INTERNET_RADIO"
	item.SourceAccount = item.Source
	first := mustAdd(t, store, item)
	other := mustAdd(t, store, station("another"))
	duplicate := item
	duplicate.Location = "/station?data=one"
	duplicate.SourceAccount = ""
	duplicate.Name = "changed name"
	duplicate.ContainerArt = ""
	assertDuplicate(t, store, duplicate, first)
	if got := mustList(t, store); !reflect.DeepEqual(got, []Entry{other, first}) {
		t.Fatalf("duplicate changed insertion order: %+v", got)
	}
	for _, variant := range []Item{
		{Source: item.Source, SourceAccount: "real-account", Location: duplicate.Location},
		{Source: item.Source, Location: "/station?data=two"},
		{Source: "RADIO_BROWSER", Location: duplicate.Location},
	} {
		if entry := mustAdd(t, store, variant); entry.ID == first.ID {
			t.Fatalf("distinct content collapsed into %s", first.ID)
		}
	}
	if len(mustList(t, store)) != 5 {
		t.Fatal("distinct accounts, locations or sources collapsed")
	}
}

func assertDuplicate(t *testing.T, store *FileStore, item Item, want Entry) {
	t.Helper()
	got, changed, err := store.Add(item)
	if err != nil || changed || !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate returned %+v, changed = %t, err = %v; want %+v and no change", got, changed, err, want)
	}
}

func TestAssignedIDSurvivesRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	store := NewFileStore(path)
	first := mustAdd(t, store, station("s1"))
	// A future identity implementation must not invalidate IDs already assigned.
	first.ID = strings.Repeat("a", 64)
	writeDocument(t, path, document{Version: 1, Entries: []Entry{first}})
	assertDuplicate(t, store, first.ContentItem, first)
	if changed, err := store.Remove(first.ID); err != nil || !changed || len(mustList(t, store)) != 0 {
		t.Fatalf("assigned ID cannot be removed: changed = %t, err = %v", changed, err)
	}
}

func TestSavedV1FileFormat(t *testing.T) {
	const stableJSON = `{"version":1,"entries":[{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","content_item":{"source":"TUNEIN","source_account":"account","location":"s1","type":"stationurl","name":"Radio","container_art":"https://example.test/art.png"},"added_at":"2026-01-02T03:04:05Z"}]}`
	entry := Entry{
		ID: strings.Repeat("a", 64), AddedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		ContentItem: Item{
			Source: "TUNEIN", SourceAccount: "account", Location: "s1", Type: "stationurl",
			Name: "Radio", ContainerArt: "https://example.test/art.png",
		},
	}
	path := filepath.Join(t.TempDir(), "saved.json")
	writeFixture(t, path, []byte(stableJSON))
	store := NewFileStore(path)
	if got := mustList(t, store); !reflect.DeepEqual(got, []Entry{entry}) {
		t.Fatalf("read v1 entries = %+v, want %+v", got, entry)
	}
	if err := store.write([]Entry{entry}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, []byte(stableJSON))
}

func TestSavedEntriesRemainAddressableAfterIdentityChange(t *testing.T) {
	const stream = "https://stream.example.test/live.mp3"
	orion := "/station?data=" + url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(`{"streamUrl":"`+stream+`"}`)))
	adapter := "http://192.0.2.10:8000/custom/v1/playback/" + base64.StdEncoding.EncodeToString([]byte(stream)) + "?name=Radio"
	first := Entry{
		ID: strings.Repeat("a", 64), AddedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		ContentItem: Item{Source: "LOCAL_INTERNET_RADIO", Location: orion, Name: "Orion"},
	}
	second := Entry{
		ID: strings.Repeat("b", 64), AddedAt: first.AddedAt.Add(-time.Hour),
		ContentItem: Item{Source: first.ContentItem.Source, Location: adapter, Name: "Adapter"},
	}
	// Before stream-based comparison (issue 784), these locations could be saved separately.
	entries := []Entry{first, second}
	fixture, err := json.MarshalIndent(document{Version: 1, Entries: entries}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "saved.json")
	writeFixture(t, path, fixture)
	store := NewFileStore(path)
	if got := mustList(t, store); !reflect.DeepEqual(got, entries) {
		t.Fatalf("saved entries changed after normalization: %+v", got)
	}
	assertDuplicate(t, store, second.ContentItem, first)
	assertFileContents(t, path, fixture)
	if changed, err := store.Remove(first.ID); err != nil || !changed {
		t.Fatalf("remove first ID changed = %t, err = %v", changed, err)
	}
	if got := mustList(t, store); !reflect.DeepEqual(got, []Entry{second}) {
		t.Fatalf("remove first ID left %+v, want %+v", got, second)
	}
	assertDuplicate(t, store, first.ContentItem, second)
	if changed, err := store.Remove(second.ID); err != nil || !changed || len(mustList(t, store)) != 0 {
		t.Fatalf("remove second ID changed = %t, err = %v", changed, err)
	}
}

func TestConcurrentAddsAndRemoves(t *testing.T) {
	store := NewFileStore(filepath.Join(t.TempDir(), "saved.json"))
	var initial []Entry
	for i := range 20 {
		initial = append(initial, mustAdd(t, store, station(fmt.Sprintf("initial-%d", i))))
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := store.Add(station(fmt.Sprintf("added-%d", i))); err != nil {
				t.Error(err)
			}
			if i < 10 {
				if _, err := store.Remove(initial[i].ID); err != nil {
					t.Error(err)
				}
			}
			if _, _, err := store.Add(station("shared-duplicate")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got := mustList(t, store)
	if len(got) != 51 {
		t.Fatalf("lost concurrent update: got %d, want 51", len(got))
	}
	seen := make(map[string]bool)
	for _, entry := range got {
		seen[entry.ContentItem.Location] = true
	}
	for i := range 40 {
		if !seen[fmt.Sprintf("added-%d", i)] {
			t.Fatalf("missing concurrent addition %d", i)
		}
	}
	for i := range 20 {
		if seen[fmt.Sprintf("initial-%d", i)] != (i >= 10) {
			t.Fatalf("incorrect concurrent removal %d", i)
		}
	}
}

func writeDocument(t *testing.T, path string, doc document) {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, path, data)
}

func writeFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertFileContents(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		if len(got) <= 1024 && len(want) <= 1024 {
			t.Fatalf("file = %s, want %s", got, want)
		}
		t.Fatalf("file contents differ: got %d bytes, want %d", len(got), len(want))
	}
}

func TestInvalidFilesNeverBecomeEmptyReplacements(t *testing.T) {
	entry := Entry{ID: itemID(station("s1")), ContentItem: station("s1"), AddedAt: time.Now().UTC()}
	other := entry
	other.ContentItem.Location = "s2"
	badID := entry
	badID.ID = "invalid"
	zeroTime := entry
	zeroTime.AddedAt = time.Time{}
	missingLocation := entry
	missingLocation.ContentItem.Location = ""
	for name, doc := range map[string]document{
		"unknown version":   {Version: 2, Entries: []Entry{}},
		"missing entries":   {Version: 1},
		"duplicate ID":      {Version: 1, Entries: []Entry{entry, other}},
		"invalid ID":        {Version: 1, Entries: []Entry{badID}},
		"missing timestamp": {Version: 1, Entries: []Entry{zeroTime}},
		"missing location":  {Version: 1, Entries: []Entry{missingLocation}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "saved.json")
			writeDocument(t, path, doc)
			assertInvalidFilePreserved(t, path)
		})
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"corrupt":                []byte(`{"version":1,"entries":[`),
		"invalid UTF-8":          []byte("{\"version\":1,\"entries\":[],\"unknown\":\"\xff\"}"),
		"incomplete second list": []byte(fmt.Sprintf(`{"version":1,"entries":[%s],"entries":[{"id":%q}]}`, encoded, entry.ID)),
		"empty":                  {},
		"oversized":              bytes.Repeat([]byte(" "), maxReadBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "saved.json")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			assertInvalidFilePreserved(t, path)
		})
	}
	t.Run("unreadable directory", func(t *testing.T) {
		store := NewFileStore(t.TempDir())
		if _, err := store.List(); err == nil {
			t.Fatal("directory read succeeded")
		}
		if _, _, err := store.Add(station("s1")); err == nil {
			t.Fatal("directory was replaced")
		}
	})
}

func assertInvalidFilePreserved(t *testing.T, path string) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store := NewFileStore(path)
	if _, err := store.List(); err == nil {
		t.Fatal("invalid file read succeeded")
	}
	if _, _, err := store.Add(station("new")); err == nil {
		t.Fatal("Add overwrote invalid file")
	}
	if _, err := store.Remove("absent"); err == nil {
		t.Fatal("Remove ignored invalid file")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("invalid file changed: %v", err)
	}
}

func TestValidateReplayAndBounds(t *testing.T) {
	for _, source := range []string{"TUNEIN", "RADIO_BROWSER", "LOCAL_INTERNET_RADIO", "SPOTIFY", "STORED_MUSIC", "LOCAL_MUSIC", "future-provider"} {
		if err := Validate(Item{Source: source, Location: "provider:opaque/item?variant=2"}); err != nil {
			t.Errorf("legitimate provider %s rejected: %v", source, err)
		}
	}
	for _, item := range []Item{
		{Source: "", Location: "s1"}, {Source: "TUNEIN", Location: " \t"},
		{Source: " standby ", Location: "x"}, {Source: "AUX", Location: "x"},
		{Source: "AirPlay", Location: "x"}, {Source: "BLUETOOTH", Location: "x"},
		{Source: "TUNEIN", Location: "x", Name: strings.Repeat("n", maxItemBytes)},
		{Source: "TUNEIN", Location: string([]byte{0xff})},
	} {
		if err := Validate(item); err == nil {
			t.Errorf("invalid item accepted: source=%q", item.Source)
		}
	}
}

func TestPersistedEntriesUseStructuralValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	oldSource := Item{Source: "AUX", Location: "legacy"}
	oversized := station("old-large")
	oversized.Name = strings.Repeat("n", maxItemBytes)
	items := []Item{oldSource, oversized}
	var entries []Entry
	for _, item := range items {
		entries = append(entries, Entry{ID: itemID(item), ContentItem: item, AddedAt: time.Now().UTC()})
	}
	writeDocument(t, path, document{Version: 1, Entries: entries})
	store := NewFileStore(path)
	if got := mustList(t, store); !reflect.DeepEqual(got, entries) {
		t.Fatalf("list returned %d old entries, want %d unchanged entries", len(got), len(entries))
	}
	for _, entry := range entries {
		if _, changed, err := store.Add(entry.ContentItem); err == nil || changed {
			t.Fatalf("old content was accepted on add: changed = %t, err = %v", changed, err)
		}
		if changed, err := store.Remove(entry.ID); err != nil || !changed {
			t.Fatalf("remove old content changed = %t, err = %v", changed, err)
		}
	}
	if got := mustList(t, store); len(got) != 0 {
		t.Fatalf("remaining old entries = %d, want 0", len(got))
	}
}

func TestFailedWritePreservesPreviousFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "saved.json")
	store := NewFileStore(path)
	first := mustAdd(t, store, station("s1"))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	// A privileged test runner may bypass directory permissions.
	if probe, err := os.CreateTemp(dir, "permission-probe-*"); err == nil {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		t.Skip("test runner bypasses directory write permissions")
	}
	if _, _, err := store.Add(station("s2")); err == nil {
		t.Fatal("write to unwritable directory succeeded")
	}
	if _, err := store.Remove(first.ID); err == nil {
		t.Fatal("removal from unwritable store succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("failed write changed previous file: %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != "saved.json" {
		t.Fatalf("failed write left temporary files: %v, %v", files, err)
	}
}

func TestFailedRenameCleansTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "saved.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	store := NewFileStore(path)
	if err := store.write([]Entry{}); err == nil {
		t.Fatal("rename over directory succeeded")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != "saved.json" {
		t.Fatalf("failed rename left temporary files: %v, %v", files, err)
	}
}

func testEntries(count int, item Item) []Entry {
	entries := make([]Entry, count)
	addedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := range entries {
		item.Location = fmt.Sprintf("station-%03d", i)
		entries[i] = Entry{ID: itemID(item), ContentItem: item, AddedAt: addedAt}
	}
	return entries
}

func TestFullStoreRejectsAddWithoutEviction(t *testing.T) {
	const limit = 1 << 20
	path := filepath.Join(t.TempDir(), "saved.json")
	store := NewFileStore(path)
	item := station("")
	item.Name = strings.Repeat("n", 60_000)
	entries := testEntries(18, item)
	last := &entries[len(entries)-1]
	last.ContentItem.Name = "n"
	encoded, err := json.Marshal(document{Version: 1, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	// The last name supplies the exact remaining byte count at the add limit.
	last.ContentItem.Name += strings.Repeat("n", limit-len(encoded))
	if err := store.write(entries); err != nil {
		t.Fatalf("write exactly %d bytes: %v", limit, err)
	}
	before, err := os.ReadFile(path)
	if err != nil || len(before) != limit {
		t.Fatalf("file = %d bytes, err = %v; want %d bytes", len(before), err, limit)
	}
	last.ContentItem.Name += "n"
	if err := store.write(entries); !errors.Is(err, ErrLibraryFull) {
		t.Fatalf("write one byte over limit = %v, want ErrLibraryFull", err)
	}
	if _, changed, err := store.Add(station("new")); !errors.Is(err, ErrLibraryFull) || changed {
		t.Fatalf("add to full store changed = %t, err = %v; want ErrLibraryFull", changed, err)
	}
	assertDuplicate(t, store, entries[0].ContentItem, entries[0])
	assertFileContents(t, path, before)
}

func TestSmallEntriesCanExceedTwoHundred(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	store := NewFileStore(path)
	writeDocument(t, path, document{Version: 1, Entries: testEntries(200, station(""))})
	added := mustAdd(t, store, station("new"))
	if got := mustList(t, store); len(got) != 201 || !reflect.DeepEqual(got[0], added) {
		t.Fatalf("list returned %d entries, want 201 with the new entry first", len(got))
	}
}

func TestRemovalWorksAboveAddLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	store := NewFileStore(path)
	item := station("")
	item.Name = strings.Repeat("n", 60_000)
	entries := testEntries(20, item)
	writeDocument(t, path, document{Version: 1, Entries: entries})
	if changed, err := store.Remove(entries[0].ID); err != nil || !changed {
		t.Fatalf("remove over-limit entry changed = %t, err = %v", changed, err)
	}
	snapshot, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.FileBytes <= MaxFileBytes || !reflect.DeepEqual(snapshot.Entries, entries[1:]) {
		t.Fatalf("remaining library = %d entries, %d bytes; want %d unchanged entries over the add limit", snapshot.Count, snapshot.FileBytes, len(entries)-1)
	}
	if _, changed, err := store.Add(station("new")); !errors.Is(err, ErrLibraryFull) || changed {
		t.Fatalf("add over limit changed = %t, err = %v; want ErrLibraryFull", changed, err)
	}
}

func TestRemoveDoesNotExpandAReadableLegacyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	removedID := strings.Repeat("a", 64)
	keptID := strings.Repeat("b", 64)
	// HTML-escaping this literal would make the remaining row alone exceed the
	// read bound. The on-disk fixture is well under that bound.
	location := strings.Repeat("&", maxReadBytes/6+1)
	fixture := fmt.Sprintf(`{"version":1,"entries":[{"id":%q,"content_item":{"source":"TUNEIN","location":"small"},"added_at":"2026-01-01T00:00:00Z"},{"id":%q,"content_item":{"source":"TUNEIN","location":%q},"added_at":"2026-01-01T00:00:00Z"}]}`,
		removedID, keptID, location)
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewFileStore(path)
	if changed, err := store.Remove(removedID); err != nil || !changed {
		t.Fatalf("remove from readable file changed = %t, err = %v", changed, err)
	}
	snapshot, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Count != 1 || snapshot.FileBytes >= len(fixture) || snapshot.Entries[0].ID != keptID ||
		snapshot.Entries[0].ContentItem.Location != location {
		t.Fatalf("removed row was not isolated: count = %d, bytes = %d", snapshot.Count, snapshot.FileBytes)
	}
}

func TestSizeDiagnosticsExcludeReplayLocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	store := NewFileStore(path)
	mustAdd(t, store, station("small"))
	large := mustAdd(t, store, station("https://stream.example.test/live?token="+strings.Repeat("x", 5_000)))
	snapshot, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Count != 2 || snapshot.FileBytes != int(info.Size()) || snapshot.MaxFileBytes != 1<<20 || snapshot.WarnAtBytes != (1<<20)*4/5 {
		t.Fatalf("unexpected size metadata: count = %d, file bytes = %d, add limit = %d, warning = %d", snapshot.Count, snapshot.FileBytes, snapshot.MaxFileBytes, snapshot.WarnAtBytes)
	}
	encodedEntry, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics, err := json.Marshal(snapshot.LargeEntries)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`[{"id":%q,"source":"TUNEIN","bytes":%d}]`, large.ID, len(encodedEntry))
	if string(diagnostics) != want {
		t.Fatalf("size diagnostics = %s, want %s", diagnostics, want)
	}
}
