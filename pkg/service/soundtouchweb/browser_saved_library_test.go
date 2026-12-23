//go:build browsertest

package soundtouchweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/saved"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
	"github.com/go-chi/chi/v5"
)

const savedLibraryAppFixture = `
document.getElementById('fixture').id = 'app';
await import('/app/static/js/app.js');
`

func deviceLibraryTab(name string) string {
	return fmt.Sprintf(`//*[@role="tab" and normalize-space(.)=%q]`, name)
}

func addSavedLibrarySpeaker(t *testing.T, app *WebApp, id, name string, playing *models.NowPlaying) {
	t.Helper()
	device := webtypes.NewDeviceConnection(nil, &models.DeviceInfo{DeviceID: id, Name: name})
	device.SetStatus(&webtypes.DeviceStatus{
		NowPlaying:  playing,
		Volume:      &models.Volume{ActualVolume: 20},
		Presets:     &models.Presets{},
		Sources:     &models.Sources{SourceItem: []models.SourceItem{{Source: "TUNEIN", Status: models.SourceStatusReady}}},
		IsConnected: true,
	})
	if !app.AddDevice(id, device) {
		t.Fatalf("add speaker fixture %q", id)
	}
}

func TestSavedLibraryTabsAndSpeakerNavigation(t *testing.T) {
	app := NewWebApp()
	store := saved.NewFileStore(filepath.Join(t.TempDir(), "saved.json"))
	app.Saved = store
	addSavedLibrarySpeaker(t, app, "first", "Kitchen", &models.NowPlaying{
		Source: "TUNEIN", PlayStatus: "PLAY_STATE", StationName: "Kitchen radio",
		ContentItem: &models.ContentItem{Source: "TUNEIN", Location: "/station/kitchen", ItemName: "Kitchen radio"},
	})
	addSavedLibrarySpeaker(t, app, "second", "Study", &models.NowPlaying{Source: "STANDBY"})

	var adds, removes, otherSpeakerWrites atomic.Int32
	plays := make(chan models.ContentItem, 4)
	server := newPlayerFixtureServer(t, savedLibraryAppFixture, func(r chi.Router) {
		r.Get("/api/control/version", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":false}`))
		})
		r.Get("/api/control/ws", app.HandleWebSocket)
		r.Get("/api/control/saved", app.HandleSaved)
		r.Post("/api/control/saved", func(w http.ResponseWriter, req *http.Request) {
			adds.Add(1)
			app.HandleAddSaved(w, req)
		})
		r.Delete("/api/control/saved/{savedID}", func(w http.ResponseWriter, req *http.Request) {
			removes.Add(1)
			app.HandleRemoveSaved(w, req)
		})
		r.Get("/api/control/devices/{deviceID}/recents", func(w http.ResponseWriter, req *http.Request) {
			name := map[string]string{"first": "Kitchen history", "second": "Study history"}[chi.URLParam(req, "deviceID")]
			_, _ = fmt.Fprintf(w, `{"success":true,"data":{"Items":[{"ID":"history","ContentItem":{"Source":"TUNEIN","Location":%q,"ItemName":%q}}]}}`, name, name)
		})
		r.Post("/api/control/devices/second/play", func(w http.ResponseWriter, req *http.Request) {
			var item models.ContentItem
			if err := json.NewDecoder(req.Body).Decode(&item); err != nil {
				t.Errorf("decode play request: %v", err)
			}
			select {
			case plays <- item:
			default:
				t.Error("too many play requests")
			}
			app.sendError(w, "Speaker rejected fixture playback", http.StatusConflict)
		})
		r.HandleFunc("/api/control/devices/*", func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet || strings.Contains(req.URL.Path, "/action/") {
				otherSpeakerWrites.Add(1)
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{}}`))
		})
	})
	proxy := newOutageProxy(t, server.Listener.Addr().String())
	ctx := newHeadlessChromeContext(t)
	run := func(step string, actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(ctx, actions...); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	wait := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingTimeout(8*time.Second))
	}
	const tabState = `(() => {
		const tabs = Array.from(document.querySelectorAll('.device-detail [role=tab]'));
		const active = tabs.find(tab => tab.getAttribute('aria-selected') === 'true');
		return {
			names: tabs.map(tab => tab.textContent.trim()).join(','),
			selected: active?.textContent.trim(),
			focused: document.activeElement?.textContent.trim(),
			validPanels: tabs.every(tab => {
				const panel = document.getElementById(tab.getAttribute('aria-controls'));
				return panel?.getAttribute('role') === 'tabpanel' &&
					panel.getAttribute('aria-labelledby') === tab.id &&
					(panel.getClientRects().length > 0) === (tab === active);
			}),
		};
	})()`
	const kitchenCard = `button.device-card:has(.device-name[title="Kitchen"])`
	const studyCard = `button.device-card:has(.device-name[title="Study"])`
	run("open the speaker's default Presets panel",
		navigateFixture(proxy.url()+"/fixture"),
		chromedp.Click(chromedp.CSS(kitchenCard)),
		wait(`(state => state.names === 'Presets,Saved,Recents' && state.selected === 'Presets' && state.validPanels)(`+tabState+`)`),
		chromedp.Focus(deviceLibraryTab("Presets")),
		chromedp.KeyEvent(kb.ArrowRight),
		wait(`(state => state.focused === 'Saved' && state.selected === 'Presets')(`+tabState+`)`),
		chromedp.KeyEvent(kb.End),
		wait(`(state => state.focused === 'Recents' && state.selected === 'Presets')(`+tabState+`)`),
		chromedp.KeyEvent(kb.Home),
		wait(`(state => state.focused === 'Presets' && state.selected === 'Presets')(`+tabState+`)`),
		chromedp.KeyEvent(kb.ArrowLeft),
		wait(`(state => state.focused === 'Recents' && state.selected === 'Presets')(`+tabState+`)`),
		chromedp.KeyEvent(kb.Enter),
		wait(`(state => state.selected === 'Recents' && state.validPanels)(`+tabState+`)`),
	)
	run("save directly from the empty Saved tab",
		wait(`document.querySelector('.now-playing .save-to-library button')?.textContent.trim() === 'Save to library'`),
		chromedp.Focus(deviceLibraryTab("Recents")),
		chromedp.KeyEvent(kb.ArrowLeft),
		wait(`(state => state.focused === 'Saved' && state.selected === 'Recents')(`+tabState+`)`),
		chromedp.KeyEvent(" "),
		wait(`(state => state.selected === 'Saved' && state.validPanels)(`+tabState+`) &&
			document.querySelector('.saved-empty')?.textContent.trim() === 'No saved items yet.' &&
			document.querySelector('.saved-section .save-to-library button')?.textContent.trim() === 'Save what’s playing'`),
		chromedp.Click(chromedp.CSS(`.saved-section .save-to-library .btn-primary`)),
		chromedp.WaitVisible(chromedp.CSS(`.saved-play[aria-label="Play Kitchen radio"]`)),
		wait(`document.querySelector('.now-playing .save-to-library button')?.textContent.trim() === 'Saved to library' &&
			!document.querySelector('.saved-section .save-to-library') &&
			document.querySelector('.recents-section .save-to-library button')?.disabled === false`),
	)
	run("save one recent item without speaker writes",
		chromedp.Click(deviceLibraryTab("Recents")),
		chromedp.Click(chromedp.CSS(`.recents-section .save-to-library button`)),
		wait(`document.querySelector('.recents-section .save-to-library button')?.textContent.trim() === 'Saved to library'`),
		chromedp.Click(deviceLibraryTab("Saved")),
		wait(`(state => state.selected === 'Saved' && state.validPanels)(`+tabState+`)`),
		chromedp.WaitVisible(chromedp.CSS(`.saved-play[aria-label="Play Kitchen radio"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.saved-play[aria-label="Play Kitchen history"]`)),
	)
	if adds.Load() != 2 || len(plays) != 0 || otherSpeakerWrites.Load() != 0 {
		t.Fatalf("save requests=%d, play requests=%d, other speaker writes=%d", adds.Load(), len(plays), otherSpeakerWrites.Load())
	}
	run("keep Saved open across speakers and play on the selected speaker",
		chromedp.Click(chromedp.CSS(`.device-detail .back-btn`)),
		chromedp.Click(chromedp.CSS(studyCard)),
		wait(`(state => state.selected === 'Saved' && state.validPanels)(`+tabState+`) &&
			!document.querySelector('.now-playing .save-to-library')`),
		chromedp.Click(chromedp.CSS(`.saved-play[aria-label="Play Kitchen radio"]`)),
		wait(`document.querySelector('.discrete-command-status')?.textContent.trim() === 'Saved-item playback failed'`),
		chromedp.Click(chromedp.CSS(`.saved-remove[aria-label="Remove Kitchen history from saved library"]`)),
		wait(`!document.querySelector('.saved-play[aria-label="Play Kitchen history"]') &&
			!!document.querySelector('.saved-play[aria-label="Play Kitchen radio"]')`),
	)
	if len(plays) != 1 || removes.Load() != 1 || otherSpeakerWrites.Load() != 0 {
		t.Fatalf("play requests=%d, remove requests=%d, other speaker writes=%d", len(plays), removes.Load(), otherSpeakerWrites.Load())
	}
	if play := <-plays; play.Source != "TUNEIN" || play.Location != "/station/kitchen" {
		t.Fatalf("unexpected replay item: %+v", play)
	}

	if _, _, err := store.Add(saved.Item{Source: "TUNEIN", Location: "/station/external", Name: "External edit"}); err != nil {
		t.Fatal(err)
	}
	app.broadcastSavedChanged()
	run("refresh Saved after a WebSocket invalidation", chromedp.WaitVisible(chromedp.CSS(`.saved-play[aria-label="Play External edit"]`)))
	proxy.setUp(false)
	run("observe the connection loss", chromedp.WaitVisible(chromedp.CSS(`.connection-banner`)))
	if _, _, err := store.Add(saved.Item{Source: "TUNEIN", Location: "/station/offline", Name: "While disconnected"}); err != nil {
		t.Fatal(err)
	}
	proxy.setUp(true)
	run("refresh Saved on reconnect without leaving the selected tab",
		chromedp.WaitVisible(chromedp.CSS(`.saved-play[aria-label="Play While disconnected"]`)),
		wait(`document.querySelector('.page-title')?.textContent.trim() === 'Study' &&
			(state => state.selected === 'Saved' && state.validPanels)(`+tabState+`)`),
		chromedp.Click(deviceLibraryTab("Recents")),
		wait(`document.querySelector('.recent-name')?.textContent === 'Study history'`),
	)
}

func TestSavedLibraryReadFailureRetryAndFullListFilter(t *testing.T) {
	app := NewWebApp()
	addSavedLibrarySpeaker(t, app, "speaker", "Speaker", &models.NowPlaying{Source: "STANDBY"})
	entries := make([]saved.Entry, 1700)
	for i := range entries {
		entries[i] = saved.Entry{
			ID: fmt.Sprintf("%064x", i), AddedAt: time.Unix(int64(len(entries)-i), 0),
			ContentItem: saved.Item{Source: "TUNEIN", Location: fmt.Sprintf("/station/%d", i), Name: fmt.Sprintf("Station %04d", i+1)},
		}
	}
	// This entry's account is missing from the speaker's inventory, so finding it
	// also exercises the source hint shown alongside a saved item.
	entries[len(entries)-1].ContentItem = saved.Item{
		Source: "STORED_MUSIC", SourceAccount: "Other account", Location: "opaque", Name: "Last Station",
	}
	const (
		readFailure = iota
		unavailable
		ready
	)
	var phase atomic.Int32
	server := newPlayerFixtureServer(t, savedLibraryAppFixture, func(r chi.Router) {
		r.Get("/api/control/ws", app.HandleWebSocket)
		r.Get("/api/control/version", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":false}`))
		})
		r.Get("/api/control/devices/*", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":true,"data":{}}`))
		})
		r.Get("/api/control/saved", func(w http.ResponseWriter, req *http.Request) {
			switch phase.Load() {
			case readFailure:
				app.sendError(w, "Could not load the saved library.", http.StatusInternalServerError)
				return
			case unavailable:
				app.HandleSaved(w, req)
				return
			}
			app.sendSaved(w, SavedPayload{Available: true, Snapshot: saved.Snapshot{
				Entries: entries, Count: len(entries), MaxFileBytes: saved.MaxFileBytes,
				WarnAtBytes: saved.WarnAtBytes, LargeEntries: []saved.LargeEntry{},
			}})
		})
	})
	ctx := newHeadlessChromeContext(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch),
		navigateFixture(server.URL+"/fixture"),
		chromedp.Click(chromedp.CSS(`button.device-card`)),
		chromedp.Click(deviceLibraryTab("Saved")),
		chromedp.WaitVisible(chromedp.CSS(`.saved-error[role="alert"] button`)),
		chromedp.Poll[chromedp.Void](`!document.querySelector('.saved-empty')`),
	); err != nil {
		t.Fatalf("show failed Saved read: %v", err)
	}
	phase.Store(unavailable)
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.saved-error[role="alert"] button`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('.saved-note')?.textContent.includes('Saved storage is unavailable') &&
			!document.querySelector('.saved-error, .saved-empty')`),
	); err != nil {
		t.Fatalf("retry and distinguish unavailable storage: %v", err)
	}
	phase.Store(ready)
	app.broadcastSavedChanged()
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`.saved-more`)),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.saved-row').length > 0 &&
			!document.querySelector('.saved-play[aria-label="Play Last Station"]') &&
			document.documentElement.scrollWidth <= 390`),
		chromedp.SendKeys(chromedp.CSS(`.saved-filter[aria-label="Filter saved items"]`), "Last Station"),
		chromedp.WaitVisible(chromedp.CSS(`.saved-play[aria-label="Play Last Station"]`)),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.saved-row').length === 1 &&
			!!document.querySelector('.saved-row .saved-warning')`),
	); err != nil {
		t.Fatalf("filter the full saved library and show the missing source hint: %v", err)
	}
}

func TestSavedPlaybackRejectsReplacementSpeakerReadback(t *testing.T) {
	const fixture = `
import { h, render } from 'preact';
import { api } from '/app/static/js/api.js';
import { DeviceDetail } from '/app/static/js/app.js';
const item = { Source: 'TUNEIN', Location: '/station/saved', ItemName: 'Saved station' };
const initialStatus = {
    epoch: 1, revision: 1, nowPlayingRevision: 1, nowPlaying: { Source: 'STANDBY' },
    volume: { ActualVolume: 20 }, presets: { Preset: [] }, sources: { SourceItem: [] },
};
const playing = {
    ...initialStatus, revision: 2, nowPlayingRevision: 2, webSocketConnected: true,
    nowPlaying: { DeviceID: 'NEW', Source: item.Source, PlayStatus: 'PLAY_STATE', ContentItem: item },
};
window.appliedReadback = false;
const playChecked = api.playChecked;
api.playChecked = async (...args) => {
    const response = await playChecked(...args);
    window.writeAccepted = response.success;
    return response;
};
api.deviceNowPlaying = () => new Promise(resolve => {
    window.finishReadback = () => resolve({ success: true, data: {
        info: { device_id: 'OLD' }, status: playing,
    } });
});
function show(id, name, status = initialStatus) {
    render(h(DeviceDetail, {
        deviceId: 'speaker', devices: { speaker: { info: { device_id: id, name }, status } },
        saved: { available: true, has: () => true, entries: [{ id: 'saved-station', item }] },
        commandReadbackDelays: [20], onStatusReadback: () => { window.appliedReadback = true; },
    }), document.getElementById('fixture'));
}
window.showMixedStatus = () => show('OLD', 'Original', playing);
window.replaceTarget = () => show('NEW', 'Replacement', playing);
show('OLD', 'Original');
`
	const failed = `document.querySelector('.discrete-command-status')?.textContent.trim() === 'Saved-item playback failed'`
	for _, step := range []struct {
		name           string
		beforeReadback []chromedp.Action[chromedp.Void]
	}{
		{name: "status delta comes first", beforeReadback: []chromedp.Action[chromedp.Void]{
			chromedp.Evaluate[chromedp.Void](`window.showMixedStatus()`),
			chromedp.Poll[chromedp.Void](failed+` && document.querySelector('.saved-play').disabled`, chromedp.WithPollingTimeout(5*time.Second)),
			chromedp.Evaluate[chromedp.Void](`window.replaceTarget()`),
		}},
		{name: "readback reveals replacement first"},
	} {
		t.Run(step.name, func(t *testing.T) {
			var writes atomic.Int32

			server := newPlayerFixtureServer(t, fixture, func(r chi.Router) {
				registerDeviceDetailSideRoutes(r)
				r.Post("/api/control/devices/speaker/play", func(w http.ResponseWriter, _ *http.Request) {
					writes.Add(1)
					_, _ = w.Write([]byte(`{"success":true}`))
				})
			})
			ctx := newHeadlessChromeContext(t)
			if err := chromedp.Do(ctx,
				navigateFixture(server.URL+"/fixture"),
				chromedp.Click(deviceLibraryTab("Saved")),
				chromedp.Click(chromedp.CSS(`.saved-play[aria-label="Play Saved station"]`)),
				chromedp.Poll[chromedp.Void](`window.writeAccepted === true && typeof window.finishReadback === 'function' &&
					document.querySelector('.saved-play')?.getAttribute('aria-busy') === 'true'`),
			); err != nil {
				t.Fatalf("start Saved playback: %v", err)
			}

			if err := chromedp.Do(ctx, step.beforeReadback...); err != nil {
				t.Fatalf("replace the speaker before readback: %v", err)
			}

			if err := chromedp.Do(ctx,
				chromedp.Evaluate[chromedp.Void](`window.finishReadback()`),
				chromedp.Poll[chromedp.Void](failed+` && !window.appliedReadback && !document.querySelector('.saved-play').disabled`,
					chromedp.WithPollingTimeout(5*time.Second)),
			); err != nil {
				t.Fatalf("reject matching readback from the replacement speaker: %v", err)
			}

			if writes.Load() != 1 {
				t.Fatalf("playback writes=%d, want one", writes.Load())
			}
		})
	}
}
