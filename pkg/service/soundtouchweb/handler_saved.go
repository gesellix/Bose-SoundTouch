package soundtouchweb

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/gesellix/bose-soundtouch/pkg/service/saved"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
	"github.com/go-chi/chi/v5"
)

// SavedPayload distinguishes an unwired library from an empty selection.
type SavedPayload struct {
	Available bool `json:"available"`
	saved.Snapshot
}

// HandleSaved reads explicit selections, without probing any speaker.
func (app *WebApp) HandleSaved(w http.ResponseWriter, _ *http.Request) {
	payload := SavedPayload{Available: app.Saved != nil, Snapshot: saved.Snapshot{
		Entries: []saved.Entry{}, LargeEntries: []saved.LargeEntry{},
		MaxFileBytes: saved.MaxFileBytes, WarnAtBytes: saved.WarnAtBytes,
	}}
	if app.Saved != nil {
		snapshot, err := app.Saved.List()
		if err != nil {
			log.Printf("Saved library read failed: %s", sanitizeLog(err.Error()))
			app.sendError(w, "Could not load the saved library. Your file has not been replaced.", http.StatusInternalServerError)

			return
		}

		payload.Snapshot = snapshot
	}

	app.sendSaved(w, payload)
}

// HandleAddSaved is idempotent by content identity. It never writes a preset.
func (app *WebApp) HandleAddSaved(w http.ResponseWriter, r *http.Request) {
	if !app.requireSaved(w) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	decoder := json.NewDecoder(r.Body)

	// A catalog row can carry fields that are outside the Saved format.
	var item *saved.Item
	if err := decoder.Decode(&item); err != nil || item == nil {
		app.sendError(w, "Provide one valid content item.", http.StatusBadRequest)
		return
	}

	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		app.sendError(w, "Provide exactly one content item.", http.StatusBadRequest)
		return
	}

	if err := saved.Validate(*item); err != nil {
		app.sendError(w, err.Error(), http.StatusBadRequest)
		return
	}

	entry, changed, err := app.Saved.Add(*item)
	if errors.Is(err, saved.ErrLibraryFull) {
		app.sendError(w, "Saved library full, remove some entries.", http.StatusConflict)

		return
	}

	if err != nil {
		log.Printf("Saved library save failed: %s", sanitizeLog(err.Error()))
		app.sendError(w, "Could not save the item. Refresh the library before retrying.", http.StatusInternalServerError)

		return
	}

	if changed {
		app.broadcastSavedChanged()
	}

	app.sendSaved(w, entry)
}

// HandleRemoveSaved deletes one stable ID; retrying a missing ID is harmless.
func (app *WebApp) HandleRemoveSaved(w http.ResponseWriter, r *http.Request) {
	if !app.requireSaved(w) {
		return
	}

	id := chi.URLParam(r, "savedID")
	if _, err := hex.DecodeString(id); len(id) != 64 || err != nil {
		app.sendError(w, "Invalid saved item ID.", http.StatusBadRequest)
		return
	}

	changed, err := app.Saved.Remove(id)
	if err != nil {
		log.Printf("Saved library removal failed: %s", sanitizeLog(err.Error()))
		app.sendError(w, "Could not remove the saved item. Refresh the library before retrying.", http.StatusInternalServerError)

		return
	}

	if changed {
		app.broadcastSavedChanged()
	}

	app.sendSaved(w, struct{}{})
}

func (app *WebApp) requireSaved(w http.ResponseWriter) bool {
	if app.Saved == nil {
		app.sendError(w, "Saved storage is not configured on this player.", http.StatusServiceUnavailable)
		return false
	}

	return true
}

func (app *WebApp) sendSaved(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")

	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: data}); err != nil {
		log.Printf("Saved response failed: %v", err)
	}
}

// This invalidation carries no library snapshot. The receiving browser reads
// the current file, so delayed delivery cannot roll it back to an older list.
// Store and registry locks have been released before browser I/O starts.
func (app *WebApp) broadcastSavedChanged() {
	for _, client := range app.globalWebSocketClients() {
		if err := app.withConnWrite(client, func(batch webSocketWriteBatch) error {
			return batch.writeJSON(client, webtypes.WebSocketMessage{Type: "saved_changed"})
		}); err != nil {
			app.removeGlobalWebSocketClient(client)
		}
	}
}
