package soundtouchweb

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/catalog"
)

func decodeCatalog(t *testing.T, w *httptest.ResponseRecorder) CatalogPayload {
	t.Helper()

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp struct {
		Success bool           `json:"success"`
		Data    CatalogPayload `json:"data"`
	}

	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !resp.Success {
		t.Fatalf("expected success, got %s", w.Body.String())
	}

	return resp.Data
}

func TestHandleCatalogReturnsTheEntries(t *testing.T) {
	app := NewWebApp()
	app.CatalogEntries = func() []catalog.Entry {
		return []catalog.Entry{{
			Source: "TUNEIN", Location: "s12345", Name: "WDR 2",
			Origin: catalog.OriginPreset, LastSeen: time.Now().UTC(),
		}}
	}

	w := httptest.NewRecorder()
	app.HandleCatalog(w, httptest.NewRequest("GET", "/api/control/catalog", nil))

	payload := decodeCatalog(t, w)
	if !payload.Available {
		t.Error("expected the catalog to be reported as available")
	}

	if len(payload.Entries) != 1 || payload.Entries[0].Name != "WDR 2" {
		t.Fatalf("unexpected entries: %+v", payload.Entries)
	}
}

// Standalone soundtouch-player has no datastore behind it. "No catalog here"
// has to be tellable apart from "nothing seen yet", or the player would offer
// a pick list it can never fill.
func TestHandleCatalogWithoutAServiceReportsUnavailable(t *testing.T) {
	app := NewWebApp()

	w := httptest.NewRecorder()
	app.HandleCatalog(w, httptest.NewRequest("GET", "/api/control/catalog", nil))

	payload := decodeCatalog(t, w)
	if payload.Available {
		t.Error("expected available=false with no catalog hook wired")
	}

	if payload.Entries == nil {
		t.Error("entries must serialise as [] rather than null")
	}
}

func TestConfiguredCatalogMergesCandidatesWithoutSavingThem(t *testing.T) {
	app := NewWebApp()
	path := filepath.Join(t.TempDir(), "catalog.json")
	app.SetCatalogFile(path)
	writeCatalogFile(t, path, `{"version":1,"entries":[
		{"source":"TUNEIN","location":"s2","name":"First curated station"},
		{"source":"TUNEIN","location":"s1","name":"Curated name"},
		{"source":"TUNEIN","location":"s1","name":"Later duplicate"}
	]}`)

	app.CatalogEntries = func() []catalog.Entry {
		return []catalog.Entry{
			{Source: "TUNEIN", SourceAccount: "TUNEIN", Location: "s1", Name: "Learned alias", ContainerArt: "learned-logo"},
			{Source: "TUNEIN", SourceAccount: "another-account", Location: "s1", Name: "Distinct account"},
			{Source: "LOCAL_INTERNET_RADIO", Location: "/station?data=variant", Name: "Other variant"},
		}
	}
	w := httptest.NewRecorder()
	app.HandleCatalog(w, httptest.NewRequest("GET", "/api/control/catalog", nil))

	data := decodeCatalog(t, w)
	if !data.Available || len(data.Entries) != 4 ||
		data.Entries[0].Name != "First curated station" || data.Entries[1].Name != "Curated name" ||
		data.Entries[1].ContainerArt != "" || data.Entries[2].Name != "Distinct account" {
		t.Fatalf("merge: %+v", data)
	}

	if app.Saved != nil || app.DeviceCount() != 0 {
		t.Fatal("catalog must not create a library or speaker")
	}
}

func TestConfiguredCatalogReloadDistinguishesReadErrorsFromEmpty(t *testing.T) {
	app := NewWebApp()
	path := filepath.Join(t.TempDir(), "catalog.json")
	app.SetCatalogFile(path)

	w := httptest.NewRecorder()
	app.HandleCatalog(w, httptest.NewRequest("GET", "/api/control/catalog", nil))

	if w.Code != http.StatusInternalServerError || w.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(w.Body.String(), `"success":false`) || strings.Contains(w.Body.String(), path) {
		t.Fatalf("error hidden: %d %s", w.Code, w.Body.String())
	}

	writeCatalogFile(t, path, `{"version":1,"entries":[]}`)

	w = httptest.NewRecorder()
	app.HandleCatalog(w, httptest.NewRequest("GET", "/api/control/catalog", nil))

	data := decodeCatalog(t, w)
	if !data.Available || data.Entries == nil || len(data.Entries) != 0 {
		t.Fatalf("empty configured catalog: %+v", data)
	}

	writeCatalogFile(t, path, `{"version":1,"entries":[{"source":"TUNEIN","location":"opaque","name":"New station"}]}`)

	w = httptest.NewRecorder()
	app.HandleCatalog(w, httptest.NewRequest("GET", "/api/control/catalog", nil))

	data = decodeCatalog(t, w)
	if !data.Available || len(data.Entries) != 1 || data.Entries[0].Name != "New station" {
		t.Fatalf("reload: %+v", data)
	}
}

func writeCatalogFile(t *testing.T, path, body string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
