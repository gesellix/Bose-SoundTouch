package soundtouchweb

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/gesellix/bose-soundtouch/pkg/service/catalog"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
)

// CatalogPayload is what the player receives from GET /api/control/catalog.
//
// Available says whether there is a catalog at all, rather than leaving the
// player to guess from an empty list: a standalone soundtouch-player has no
// learned datastore behind it, but may supply a configured file. An operator
// can also switch the learned catalog off.
type CatalogPayload struct {
	Available bool            `json:"available"`
	Entries   []catalog.Entry `json:"entries"`
}

// HandleCatalog returns curated candidates followed by the learned catalog.
func (app *WebApp) HandleCatalog(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	payload := CatalogPayload{Entries: []catalog.Entry{}}
	if app.CatalogEntries != nil {
		payload.Available = true

		if entries := app.CatalogEntries(); entries != nil {
			payload.Entries = entries
		}
	}

	if app.catalogFile != "" {
		configured, err := catalog.ReadConfiguredFile(app.catalogFile)
		if err != nil {
			log.Printf("Configured catalog read failed: %s", sanitizeLog(err.Error()))
			app.sendError(w, "The configured catalog could not be loaded.", http.StatusInternalServerError)

			return
		}

		payload.Available = true
		payload.Entries = mergeCatalogEntries(configured, payload.Entries)
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: payload}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

func mergeCatalogEntries(configured, learned []catalog.Entry) []catalog.Entry {
	size := len(configured) + len(learned)
	seen := make(map[string]bool, size)
	entries := make([]catalog.Entry, 0, size)

	for _, source := range [][]catalog.Entry{configured, learned} {
		for i := range source {
			entry := &source[i]

			key := entry.Identity()
			if seen[key] {
				continue
			}

			seen[key] = true

			entries = append(entries, *entry)
		}
	}

	return entries
}

// SetCatalogFile sets the configured file path before the player starts.
// Each request rereads the file, so edits take effect without restarting.
func (app *WebApp) SetCatalogFile(path string) {
	app.catalogFile = path
}
