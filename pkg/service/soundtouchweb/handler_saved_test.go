package soundtouchweb

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/saved"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
	"github.com/go-chi/chi/v5"
)

func savedRequest(t *testing.T, app *WebApp, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	app.MountWeb(router, nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(method, "/api/control"+path, strings.NewReader(body)))
	return response
}

func TestSavedAPIIsPersistentAndIndependentOfSpeakerAndCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	app := NewWebApp()
	app.Saved = saved.NewFileStore(path)
	body := `{"source":"TUNEIN","location":"s123","name":"Station","source_account":"TUNEIN","type":"stationurl","container_art":"https://example.test/cover.png","origin":"preset","first_seen":"2026-01-01T00:00:00Z"}`
	response := savedRequest(t, app, http.MethodPost, "/saved", body)
	if response.Code != http.StatusOK {
		t.Fatalf("add: %d %s", response.Code, response.Body.String())
	}
	var added struct {
		Data saved.Entry `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if len(added.Data.ID) != 64 || added.Data.ContentItem.Name != "Station" {
		t.Fatalf("bad entry: %+v", added.Data)
	}
	if strings.Contains(response.Body.String(), `"first_seen"`) || strings.Contains(response.Body.String(), `"origin"`) {
		t.Fatal("catalog metadata leaked into Saved")
	}
	for _, field := range []string{`"content_item"`, `"source_account":"TUNEIN"`, `"name":"Station"`,
		`"type":"stationurl"`, `"container_art":"https://example.test/cover.png"`} {
		if !strings.Contains(response.Body.String(), field) {
			t.Fatalf("missing wire field %s in %s", field, response.Body.String())
		}
	}
	// Another browser retries with altered display metadata after losing the reply.
	response = savedRequest(t, app, http.MethodPost, "/saved", strings.ReplaceAll(body, "Station", "Other name"))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "Other name") {
		t.Fatalf("duplicate overwrote metadata: %s", response.Body.String())
	}
	restarted := NewWebApp()
	restarted.Saved = saved.NewFileStore(path)
	response = savedRequest(t, restarted, http.MethodGet, "/saved", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Station") {
		t.Fatalf("restart read: %d %s", response.Code, response.Body.String())
	}
	if app.DeviceCount() != 0 || app.CatalogEntries != nil {
		t.Fatal("saved required a device or catalog")
	}
	for range 2 {
		response = savedRequest(t, restarted, http.MethodDelete, "/saved/"+added.Data.ID, "")
		if response.Code != http.StatusOK {
			t.Fatalf("delete retry: %d %s", response.Code, response.Body.String())
		}
	}
	snapshot, err := restarted.Saved.List()
	if err != nil || len(snapshot.Entries) != 0 {
		t.Fatalf("not removed: %+v %v", snapshot, err)
	}
}

func TestSavedAPIRejectsMalformedInputWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	app := NewWebApp()
	app.Saved = saved.NewFileStore(path)
	for _, body := range []string{
		`null`, `{}`, `{"source":"TUNEIN","path":"/tmp/elsewhere"}`,
		`{"source":"TUNEIN","location":123}`,
		`{"source":"TUNEIN","location":"s1"} {}`, `{"source":"STANDBY","location":"x"}`,
		`{"source":"TUNEIN","location":"` + strings.Repeat("x", 65536) + `"}`,
	} {
		response := savedRequest(t, app, http.MethodPost, "/saved", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("expected rejection, got%d %s", response.Code, response.Body.String())
		}
	}
	response := savedRequest(t, app, http.MethodDelete, "/saved/not-an-id", "")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("bad ID: %d", response.Code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid requests wrote state: %v", err)
	}
}

func TestSavedAPIUnavailableAndCorruptionAreNotEmptyLibrary(t *testing.T) {
	app := NewWebApp()
	response := savedRequest(t, app, http.MethodGet, "/saved", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"available":false`) {
		t.Fatalf("unwired: %s", response.Body.String())
	}
	response = savedRequest(t, app, http.MethodPost, "/saved", `{"source":"TUNEIN","location":"s1"}`)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired mutation: %d", response.Code)
	}
	path := filepath.Join(t.TempDir(), "saved.json")
	original := []byte(`{"version":999,"entries":[]}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	app.Saved = saved.NewFileStore(path)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		response = savedRequest(t, app, method, "/saved", `{"source":"TUNEIN","location":"s1"}`)
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"success":false`) {
			t.Fatalf("corrupt state reported as valid: %d %s", response.Code, response.Body.String())
		}
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != string(original) {
		t.Fatalf("corrupt file replaced: %s %v", unchanged, err)
	}
}

type failingSavedStore struct {
	err error
}

func (s failingSavedStore) List() (saved.Snapshot, error) {
	return saved.Snapshot{}, s.err
}

func (s failingSavedStore) Add(saved.Item) (saved.Entry, bool, error) {
	return saved.Entry{}, false, s.err
}

func (s failingSavedStore) Remove(string) (bool, error) {
	return false, s.err
}

func TestSavedBroadcastsOnlyForCommittedChanges(t *testing.T) {
	app := NewWebApp()
	store := saved.NewFileStore(filepath.Join(t.TempDir(), "saved.json"))
	app.Saved = store

	remote, client, cleanup := dialTestWebSocket(t, app)
	defer cleanup()
	app.WSMutex.Lock()
	app.WSClients[remote] = &sync.Mutex{}
	app.WSMutex.Unlock()

	body := `{"source":"TUNEIN","location":"stream","name":"Station"}`
	check := func(method, path, input string, want int) *httptest.ResponseRecorder {
		t.Helper()
		result := savedRequest(t, app, method, path, input)
		if result.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, result.Code, want, result.Body.String())
		}
		return result
	}
	first := check(http.MethodPost, "/saved", body, http.StatusOK)
	var added struct {
		Data saved.Entry `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	check(http.MethodPost, "/saved", body, http.StatusOK)
	check(http.MethodDelete, "/saved/"+strings.Repeat("a", 64), "", http.StatusOK)
	check(http.MethodPost, "/saved", `{}`, http.StatusBadRequest)
	app.Saved = failingSavedStore{err: saved.ErrLibraryFull}
	full := check(http.MethodPost, "/saved", body, http.StatusConflict)
	if !strings.Contains(full.Body.String(), "remove some entries") {
		t.Fatalf("full library did not explain recovery: %s", full.Body.String())
	}
	app.Saved = failingSavedStore{err: errors.New("write failed")}
	check(http.MethodDelete, "/saved/"+added.Data.ID, "", http.StatusInternalServerError)
	app.Saved = store
	check(http.MethodDelete, "/saved/"+added.Data.ID, "", http.StatusOK)

	// The sentinel follows every synchronous broadcast, without a timing-based
	// assertion about an empty socket.
	if err := app.withConnWrite(remote, func(batch webSocketWriteBatch) error {
		return batch.writeJSON(remote, webtypes.WebSocketMessage{Type: "test_done"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"saved_changed", "saved_changed", "test_done"} {
		var message webtypes.WebSocketMessage
		if err := client.ReadJSON(&message); err != nil {
			t.Fatal(err)
		}
		if message.Type != want {
			t.Fatalf("received %q, want %q", message.Type, want)
		}
	}
}

func TestSavedAPIStorageErrorsStayOnOneLogLine(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, logPrefix, message string
	}{
		{"read", http.MethodGet, "/saved", "Saved library read failed: ", "Could not load the saved library. Your file has not been replaced."},
		{"save", http.MethodPost, "/saved", "Saved library save failed: ", "Could not save the item. Refresh the library before retrying."},
		{"remove", http.MethodDelete, "/saved/" + strings.Repeat("a", 64), "Saved library removal failed: ", "Could not remove the saved item. Refresh the library before retrying."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := NewWebApp()
			app.Saved = failingSavedStore{err: errors.New("storage diagnostic\r\nFORGED_RECORD")}
			var response *httptest.ResponseRecorder
			out := captureLog(t, func() {
				response = savedRequest(t, app, tc.method, tc.path, `{"source":"TUNEIN","location":"s1"}`)
			})
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500: %s", response.Code, response.Body.String())
			}
			var payload webtypes.APIResponse
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Success || payload.Error != tc.message || payload.Data != nil {
				t.Fatalf("storage error did not return the generic failure: %s", response.Body.String())
			}
			if strings.Contains(response.Body.String(), "FORGED_RECORD") || strings.Contains(response.Body.String(), "storage diagnostic") {
				t.Fatalf("storage diagnostics reflected in response: %s", response.Body.String())
			}
			if want := tc.logPrefix + `storage diagnostic\r\nFORGED_RECORD` + "\n"; out != want {
				t.Fatalf("log = %q, want one physical line preserving diagnostics %q", out, want)
			}
		})
	}
}

func TestSavedAPIFileStoreErrorLogging(t *testing.T) {
	for _, tc := range []struct {
		name, directory, body string
		status                int
		wantEscapedPath       bool
	}{
		{"configured_path", "blocked\r\nPATH_MARKER", `{"source":"TUNEIN","location":"s1"}`, http.StatusInternalServerError, true},
		{"request_fields", "blocked", `{"source":"TUNEIN","location":"s1\r\nREQUEST_MARKER","name":"Name\r\nREQUEST_MARKER"}`, http.StatusInternalServerError, false},
		{"rejected_source", "blocked", `{"source":"AUX\r\n","location":"s1"}`, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantEscapedPath && runtime.GOOS == "windows" {
				t.Skip("Windows forbids CR/LF in path components; the fake-store log cases still run")
			}
			// A regular file used as the parent forces an error even when run as root.
			blocked := filepath.Join(t.TempDir(), tc.directory)
			if err := os.WriteFile(blocked, []byte("guard"), 0600); err != nil {
				t.Fatal(err)
			}
			app := NewWebApp()
			app.Saved = saved.NewFileStore(filepath.Join(blocked, "saved.json"))
			var response *httptest.ResponseRecorder
			out := captureLog(t, func() {
				response = savedRequest(t, app, http.MethodPost, "/saved", tc.body)
			})
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "PATH_MARKER") || strings.Contains(response.Body.String(), "REQUEST_MARKER") {
				t.Fatalf("storage diagnostics reflected in response: %s", response.Body.String())
			}
			if tc.status == http.StatusBadRequest {
				if out != "" {
					t.Fatalf("rejected input reached storage error logging: %q", out)
				}
				return
			}
			// Windows treats the blocked parent as a missing path, so Add can
			// reach directory creation before reporting the storage error.
			if !strings.HasPrefix(out, "Saved library save failed: open saved library: ") &&
				!strings.HasPrefix(out, "Saved library save failed: create saved library directory: ") {
				t.Fatalf("missing storage diagnostic: %q", out)
			}
			if !strings.HasSuffix(out, "\n") || strings.ContainsAny(strings.TrimSuffix(out, "\n"), "\r\n") {
				t.Fatalf("storage error escaped its physical log line: %q", out)
			}
			if strings.Contains(out, "REQUEST_MARKER") {
				t.Fatalf("FileStore reflected request content in its error: %q", out)
			}
			if tc.wantEscapedPath && !strings.Contains(out, `blocked\r\nPATH_MARKER`) {
				t.Fatalf("configured path diagnostic lost: %q", out)
			}
		})
	}
}
