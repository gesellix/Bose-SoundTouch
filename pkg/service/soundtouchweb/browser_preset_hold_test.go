//go:build browsertest

package soundtouchweb

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/go-chi/chi/v5"
)

const presetHoldFixture = `
import { h, render } from 'preact';
import { Presets } from '/app/static/js/components/Presets.js';
const item = (location, name) => ({Source:'TUNEIN', Location:location, ItemName:name});
const initialPresets = {Preset:[
  {ID:1, ContentItem:item('s10001', 'Station A')},
  {ID:3, ContentItem:item('s10003', 'Station B')},
]};
const root = document.getElementById('fixture');
let deviceId = 'speaker', physicalId = 'SPEAKER', epoch = 1;
let nowPlaying = {Source:'TUNEIN', ContentItem:item('s10001', 'Station A')};
window.plays = [];
function showPresets() {
  render(h(Presets, {
    deviceId, physicalId,
    status: {epoch, revision: 1, nowPlaying, presets:initialPresets},
    onSelect: preset => window.plays.push(preset.ID),
  }), root);
}
window.changeDevice = () => { deviceId = 'other'; showPresets(); };
window.changePhysicalId = () => { physicalId = 'OTHER'; showPresets(); };
window.changeEpoch = () => { epoch++; showPresets(); };
window.changePlayback = () => {
  nowPlaying = {Source:'TUNEIN', ContentItem:item('s10002', 'New station')};
  showPresets();
};
showPresets();
`

const holdStationA = `{"ID":1,"ContentItem":{"Source":"TUNEIN","Location":"s10001","ItemName":"Station A"}}`
const holdStationB = `{"ID":3,"ContentItem":{"Source":"TUNEIN","Location":"s10003","ItemName":"Station B"}}`
const presetHoldInProgress = `.preset-slot.preset-holding:not(.preset-hold-ready)`

type presetHoldRequest struct {
	method, slot, name string
}

type presetHoldBank struct {
	mu        sync.Mutex
	calls     []presetHoldRequest
	drift     bool
	longTitle bool
	saved     string
	savedSlot string
	moved     bool
}

func (b *presetHoldBank) checkCalls(calls ...presetHoldRequest) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(_ context.Context, _ *chromedp.Target) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !slices.Equal(b.calls, calls) {
			return fmt.Errorf("preset requests = %v, want %v", b.calls, calls)
		}
		return nil
	})
}

func presetHoldPage(t *testing.T, bank *presetHoldBank) string {
	t.Helper()
	fixture, stationB := presetHoldFixture, holdStationB
	if bank.longTitle {
		const title = "Station B with an extra-long name that cannot fit on a single line of a preset tile"
		fixture = strings.ReplaceAll(fixture, "Station B", title)
		stationB = strings.ReplaceAll(stationB, "Station B", title)
	}

	server := newPlayerFixtureServer(t, fixture, func(r chi.Router) {
		checkTarget := func(w http.ResponseWriter, req *http.Request) bool {
			if chi.URLParam(req, "id") == "speaker" && req.Header.Get("X-AfterTouch-Preset-Target") == "SPEAKER" &&
				req.Header.Get("X-AfterTouch-Preset-Epoch") == "1" {
				return true
			}
			t.Errorf("%s %s did not identify the speaker and epoch", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusConflict)
			return false
		}
		r.Get("/api/control/catalog", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":true,"data":{"available":false,"entries":[]}}`))
		})
		r.Get("/api/control/devices/{id}/presets", func(w http.ResponseWriter, req *http.Request) {
			if !checkTarget(w, req) {
				return
			}
			if req.Header.Get("Cache-Control") != "no-cache" && req.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("fresh bank read used Cache-Control %q", req.Header.Get("Cache-Control"))
			}
			bank.mu.Lock()
			defer bank.mu.Unlock()
			bank.calls = append(bank.calls, presetHoldRequest{method: http.MethodGet})
			var entries []string
			if !bank.moved {
				entries = append(entries, holdStationA)
			}
			if bank.savedSlot != "3" {
				entries = append(entries, stationB)
			}
			switch {
			case bank.saved != "":
				entries = append(entries, bank.saved)
			case bank.drift && len(bank.calls) > 1:
				entries = append(entries, `{"ID":2,"ContentItem":{"Source":"TUNEIN","Location":"s10005","ItemName":"External station"}}`)
			}
			writePresetFixtureBank(w, entries...)
		})
		r.Post("/api/control/devices/{id}/preset/{slot}", func(w http.ResponseWriter, req *http.Request) {
			if !checkTarget(w, req) {
				return
			}
			slot := chi.URLParam(req, "slot")
			var content struct{ Source, Location, ItemName string }
			if err := json.NewDecoder(req.Body).Decode(&content); err != nil {
				t.Errorf("decode stored preset content: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			stationA := content.Location == "s10001" && content.ItemName == "Station A"
			newStation := content.Location == "s10002" && content.ItemName == "New station"
			if (slot != "2" && slot != "3") || content.Source != "TUNEIN" || (!stationA && !newStation) {
				t.Errorf("unexpected preset write to slot %s: %+v", slot, content)
				w.WriteHeader(http.StatusConflict)
				return
			}
			bank.mu.Lock()
			defer bank.mu.Unlock()
			bank.calls = append(bank.calls, presetHoldRequest{method: http.MethodPost, slot: slot, name: content.ItemName})
			bank.savedSlot = slot
			bank.moved = stationA
			bank.saved = fmt.Sprintf(`{"ID":%s,"ContentItem":{"Source":"TUNEIN","Location":%q,"ItemName":%q}}`, slot, content.Location, content.ItemName)
			_, _ = w.Write([]byte(`{"success":true}`))
		})
	})
	return server.URL + "/fixture"
}

func presetSlotSelector(slot int) string {
	return fmt.Sprintf(`.preset-slot[data-preset-slot="%d"]`, slot)
}

func openPresetEditor(slot int) chromedp.Action[chromedp.Void] {
	const picker = `select[aria-label="Preset to edit"]`
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx,
			chromedp.WaitVisible(chromedp.CSS(`.preset-edit-control[aria-label="Edit presets"]`)),
			chromedp.Evaluate[chromedp.Void](`{
				const button = document.querySelector('.preset-edit-control');
				if (button.getAttribute('aria-expanded') !== 'true') button.click();
			}`),
			chromedp.WaitVisible(chromedp.CSS(picker)),
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`{
				const select = document.querySelector(%q);
				select.value = %s;
				select.dispatchEvent(new Event('change', { bubbles: true }));
			}`, picker, strconv.Quote(strconv.Itoa(slot)))),
			chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.querySelector(%q).value === %q`, picker, strconv.Itoa(slot))),
		)
	})
}

type presetPointerPoint struct{ X, Y float64 }

func locatePresetPointer(slot int, point *presetPointerPoint) chromedp.Action[chromedp.Void] {
	return evalInto(fmt.Sprintf(`(() => {
		const r = document.querySelector(%q).getBoundingClientRect();
		return {X:r.x + 30, Y:r.y + r.height / 2};
	})()`, presetSlotSelector(slot)), point)
}

// CDP pointer input exercises pointer capture and browser-generated clicks.
func presetPointer(point *presetPointerPoint, typ input.DispatchMouseEventType) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedp.MouseEvent(typ, point.X, point.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)))
	})
}

func TestPresetGridTapAndKeyboardUseSharedEditor(t *testing.T) {
	bank := &presetHoldBank{}
	ctx := newHeadlessChromeContext(t)
	read := presetHoldRequest{method: http.MethodGet}
	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(1))),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.preset-slot').length === 6 &&
			document.querySelectorAll('.preset-edit-control').length === 1 &&
			!document.querySelector('.preset-edit-btn, .preset-save-btn')`),
		chromedp.Click(chromedp.CSS(presetSlotSelector(1))),
		chromedp.Poll[chromedp.Void](`window.plays.join(',') === '1'`),
		chromedp.Focus(chromedp.CSS(presetSlotSelector(3))),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll[chromedp.Void](`window.plays.join(',') === '1,3'`),
		chromedp.Click(chromedp.CSS(presetSlotSelector(2))),
		chromedp.WaitVisible(chromedp.CSS(`select[aria-label="Preset to edit"]`)),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('select[aria-label="Preset to edit"]').length === 1 &&
			document.querySelector('select[aria-label="Preset to edit"]').value === '2' &&
			!document.querySelector('.preset-save-current').disabled && window.plays.join(',') === '1,3'`),
		bank.checkCalls(),
		chromedp.Evaluate[chromedp.Void](`window.changePlayback()`),
		chromedp.Focus(chromedp.CSS(`.preset-save-current`)),
		chromedp.KeyEvent(kb.Enter),
		chromedp.WaitVisible(chromedp.CSS(`.preset-confirm`)),
		bank.checkCalls(read),
		chromedp.Focus(chromedp.CSS(`.preset-confirm`)),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll[chromedp.Void](`document.querySelector('.preset-hold-status').textContent === 'Preset 2 saved.'`),
		bank.checkCalls(read, read, presetHoldRequest{method: http.MethodPost, slot: "2", name: "New station"}, read),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetGridIgnoresLongPressWhileEditorIsOpen(t *testing.T) {
	bank := &presetHoldBank{}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(`.preset-hold-hint`)),
		chromedp.Click(chromedp.CSS(presetSlotSelector(2))),
		chromedp.WaitVisible(chromedp.CSS(`.preset-editor`)),
		chromedp.Poll[chromedp.Void](`!document.querySelector('.preset-hold-hint')`),
		locatePresetPointer(3, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.Sleep(600*time.Millisecond),
		chromedp.Poll[chromedp.Void](`!document.querySelector('.preset-holding, .preset-hold-ready')`),
		presetPointer(&point, chromedp.MouseReleased),
		chromedp.Poll[chromedp.Void](`window.plays.length === 0 &&
			document.querySelector('select[aria-label="Preset to edit"]').value === '2'`),
		bank.checkCalls(),
		chromedp.Click(chromedp.CSS(presetSlotSelector(1))),
		chromedp.Focus(chromedp.CSS(presetSlotSelector(3))),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll[chromedp.Void](`window.plays.join(',') === '1,3'`),
		chromedp.Click(chromedp.CSS(`.preset-edit-control`)),
		chromedp.WaitVisible(chromedp.CSS(`.preset-hold-hint`)),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetHoldAlreadySavedUsesTheGestureStatus(t *testing.T) {
	bank := &presetHoldBank{}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	statusVisible := func() chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](`document.querySelector('.preset-hold-status').textContent === 'Already saved in preset 1.' &&
			!document.querySelector('.preset-holding, .preset-hold-ready, .preset-outcome') &&
			window.plays.length === 0`, chromedp.WithPollingTimeout(4*time.Second))
	}
	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(1)+`[aria-pressed="true"]`)),
		locatePresetPointer(1, &point),
		presetPointer(&point, chromedp.MousePressed),
		statusVisible(),
		bank.checkCalls(),
		presetPointer(&point, chromedp.MouseReleased),
		statusVisible(),
		bank.checkCalls(),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetHoldPreviewsAndCommitsTheNamedActionWhilePressed(t *testing.T) {
	for _, tc := range []struct {
		name, preview, item, outcome string
		slot                         int
		change                       bool
	}{
		{name: "occupied", slot: 3, change: true, item: "New station", outcome: "Preset 3 saved.",
			preview: `text.includes('Replace preset 3') && text.includes('Station B') && text.includes('New station')`},
		{name: "move", slot: 2, item: "Station A", outcome: "Moved from preset 1 to 2.",
			preview: `text.includes('Move from preset 1 to 2') && text.includes('Station A')`},
		{name: "move and replace", slot: 3, item: "Station A", outcome: "Moved from preset 1 to 3.",
			preview: `text.includes('Move from preset 1 to 3') && text.includes('Station B') && text.includes('Station A')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bank := &presetHoldBank{}
			ctx := newHeadlessChromeContext(t)
			var point presetPointerPoint
			read := presetHoldRequest{method: http.MethodGet}
			calls := []presetHoldRequest{read, read, {method: http.MethodPost, slot: strconv.Itoa(tc.slot), name: tc.item}, read}
			outcomeVisible := func() chromedp.Action[chromedp.Void] {
				return chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.querySelector('.preset-hold-status').textContent === %q &&
					!document.querySelector('.preset-outcome, .preset-editor') && window.plays.length === 0`, tc.outcome))
			}
			if err := chromedp.Do(ctx,
				navigateFixture(presetHoldPage(t, bank)),
				chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(tc.slot))),
				chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`if (%t) window.changePlayback();`, tc.change)),
				locatePresetPointer(tc.slot, &point),
				presetPointer(&point, chromedp.MousePressed),
				chromedp.WaitVisible(chromedp.CSS(presetHoldInProgress)),
				chromedp.Poll[chromedp.Void](`(() => {
					const text = document.querySelector('.preset-hold-status').textContent;
					return window.plays.length === 0 && `+tc.preview+`;
				})()`),
				bank.checkCalls(),
				outcomeVisible(),
				bank.checkCalls(calls...),
				presetPointer(&point, chromedp.MouseReleased),
				outcomeVisible(),
				bank.checkCalls(calls...),
			); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPresetHoldSuccessExpiresWithoutShiftingLayout(t *testing.T) {
	bank := &presetHoldBank{}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	read := presetHoldRequest{method: http.MethodGet}

	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(`.presets-footer .preset-hold-hint`)),
		chromedp.Evaluate[chromedp.Void](`{
			const fixture = document.getElementById('fixture');
			fixture.style.width = '320px';
			fixture.insertAdjacentHTML('afterend', '<button type="button" id="next-control">Next</button>');
			const positions = () => ['.preset-edit-control', '#next-control']
				.map(selector => document.querySelector(selector).getBoundingClientRect().top);
			const baseline = positions();
			window.assertPresetFooterPosition = () => {
				if (positions().some((top, index) => top !== baseline[index])) {
					throw new Error('Preset feedback shifted a control');
				}
			};
		}`),
		locatePresetPointer(2, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.WaitVisible(chromedp.CSS(presetHoldInProgress)),
		chromedp.Evaluate[chromedp.Void](`window.assertPresetFooterPosition()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('.presets-footer .preset-hold-status[role="status"]').textContent === 'Moved from preset 1 to 2.' &&
			!document.querySelector('.preset-hold-hint, .preset-outcome')`, chromedp.WithPollingTimeout(4*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.assertPresetFooterPosition()`),
		presetPointer(&point, chromedp.MouseReleased),
		chromedp.Poll[chromedp.Void](`document.querySelector('.preset-hold-hint')?.textContent === 'Tap to play · hold to save current playback' &&
			document.querySelector('.preset-hold-status').textContent === ''`, chromedp.WithPollingTimeout(7*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.assertPresetFooterPosition()`),
		bank.checkCalls(read, read, presetHoldRequest{method: http.MethodPost, slot: "2", name: "Station A"}, read),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetHoldClippedReplacementRequiresConfirmation(t *testing.T) {
	bank := &presetHoldBank{longTitle: true}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	read := presetHoldRequest{method: http.MethodGet}
	confirmationVisible := func() chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](`document.querySelector('.preset-confirm')?.getClientRects().length > 0 &&
			document.querySelector('.preset-outcome').textContent.includes('single line of a preset tile') &&
			!document.querySelector('.preset-hold-hint') && window.plays.length === 0`)
	}

	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(3))),
		locatePresetPointer(3, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.WaitVisible(chromedp.CSS(presetHoldInProgress)),
		chromedp.Poll[chromedp.Void](`(() => {
			const name = document.querySelector('.preset-hold-name');
			const feedback = document.querySelector('.preset-hold-status');
			return name && name.scrollWidth > name.clientWidth &&
				feedback.textContent.includes('single line of a preset tile') &&
				feedback.title === feedback.textContent;
		})()`),
		bank.checkCalls(),
		confirmationVisible(),
		bank.checkCalls(read),
		presetPointer(&point, chromedp.MouseReleased),
		confirmationVisible(),
		bank.checkCalls(read),
		chromedp.Click(chromedp.CSS(`.preset-cancel`)),
		bank.checkCalls(read),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetHoldSavesOnlyAfterTwoFreshReads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		drift bool
	}{{name: "empty"}, {name: "changed after preflight", drift: true}} {
		t.Run(tc.name, func(t *testing.T) {
			bank := &presetHoldBank{drift: tc.drift}
			ctx := newHeadlessChromeContext(t)
			var point presetPointerPoint
			read := presetHoldRequest{method: http.MethodGet}
			store := presetHoldRequest{method: http.MethodPost, slot: "2", name: "New station"}
			saved := `document.querySelector('.preset-hold-status').textContent === 'Preset 2 saved.' &&
				!document.querySelector('.preset-confirm') && window.plays.length === 0`
			outcome := saved
			calls := []presetHoldRequest{read, read, store, read}
			if tc.drift {
				outcome = `document.querySelector('.preset-confirm')?.getClientRects().length > 0 &&
					document.querySelector('.preset-outcome').textContent.includes('External station') && window.plays.length === 0`
				calls = []presetHoldRequest{read, read}
			}
			if err := chromedp.Do(ctx,
				navigateFixture(presetHoldPage(t, bank)),
				chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(2))),
				chromedp.Evaluate[chromedp.Void](`window.changePlayback()`),
				locatePresetPointer(2, &point),
				presetPointer(&point, chromedp.MousePressed),
				chromedp.WaitVisible(chromedp.CSS(presetHoldInProgress)),
				bank.checkCalls(),
				chromedp.Poll[chromedp.Void](outcome),
				bank.checkCalls(calls...),
				presetPointer(&point, chromedp.MouseReleased),
				chromedp.Poll[chromedp.Void](outcome),
				bank.checkCalls(calls...),
			); err != nil {
				t.Fatal(err)
			}
			if tc.drift {
				if err := chromedp.Do(ctx,
					chromedp.Click(chromedp.CSS(`.preset-confirm`)),
					chromedp.Poll[chromedp.Void](saved),
					bank.checkCalls(read, read, read, store, read),
				); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestPresetHoldCancellationAndTargetFences(t *testing.T) {
	for _, tc := range []struct{ name, cancel string }{
		{"early release", ""},
		{"pointer cancel", `document.querySelector('.preset-holding').dispatchEvent(new PointerEvent('pointercancel', {bubbles:true, pointerId:1, isPrimary:true}))`},
		{"blur", `window.dispatchEvent(new Event('blur'))`},
		{"multitouch", `document.dispatchEvent(new PointerEvent('pointerdown', {bubbles:true, pointerId:22, pointerType:'touch', isPrimary:false}))`},
		{"device", `window.changeDevice()`},
		{"physical ID", `window.changePhysicalId()`},
		{"epoch", `window.changeEpoch()`},
		{"playback", `window.changePlayback()`},
		{"hidden panel", `document.getElementById('fixture').hidden = true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bank := &presetHoldBank{}
			ctx := newHeadlessChromeContext(t)
			var point presetPointerPoint
			if err := chromedp.Do(ctx,
				navigateFixture(presetHoldPage(t, bank)),
				chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(3))),
				locatePresetPointer(3, &point),
				presetPointer(&point, chromedp.MousePressed),
				chromedp.WaitVisible(chromedp.CSS(presetHoldInProgress)),
			); err != nil {
				t.Fatal(err)
			}
			if tc.cancel != "" {
				if err := chromedp.Do(ctx,
					chromedp.Evaluate[chromedp.Void](tc.cancel),
					chromedp.Poll[chromedp.Void](`!document.querySelector('.preset-holding, .preset-hold-ready')`),
				); err != nil {
					t.Fatal(err)
				}
			}
			if err := chromedp.Do(ctx,
				presetPointer(&point, chromedp.MouseReleased),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('fixture').hidden = false`),
				chromedp.Sleep(100*time.Millisecond),
				chromedp.Poll[chromedp.Void](`window.plays.length === 0 &&
					!document.querySelector('.preset-holding, .preset-hold-ready, .preset-confirm')`),
				bank.checkCalls(),
			); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPresetHoldTouchScrollCancelsWithoutPlaybackOrWrites(t *testing.T) {
	bank := &presetHoldBank{}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			if _, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}); err != nil {
				return err
			}
			_, err := chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true})
			return err
		}),
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(3))),
		chromedp.Poll[chromedp.Void](`(() => {
			const edit = document.querySelector('.preset-edit-control').getBoundingClientRect();
			const grid = document.querySelector('.preset-grid').getBoundingClientRect();
			return edit.top >= grid.bottom && edit.width >= 44 && edit.height >= 44 &&
				document.documentElement.scrollWidth <= 390;
		})()`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			for (const selector of ['.preset-grid', '.preset-slot-wrap', '.preset-slot .preset-name']) {
				if (getComputedStyle(document.querySelector(selector)).userSelect !== 'none') {
					throw new Error(selector + ' allows text selection');
				}
			}
			if (getComputedStyle(document.querySelector('.preset-hold-hint')).userSelect === 'none') {
				throw new Error('Preset help text cannot be selected');
			}
		})()`),
		chromedp.Evaluate[chromedp.Void](`document.body.style.minHeight = '2400px'`),
		locatePresetPointer(3, &point),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			for _, event := range []struct {
				typ input.DispatchTouchEventType
				dy  float64
			}{
				{input.DispatchTouchEventTypeTouchStart, 0},
				{input.DispatchTouchEventTypeTouchMove, -35},
				{input.DispatchTouchEventTypeTouchMove, -100},
				{input.DispatchTouchEventTypeTouchEnd, 0},
			} {
				var points []*input.TouchPoint
				if event.typ != input.DispatchTouchEventTypeTouchEnd {
					points = []*input.TouchPoint{{X: point.X, Y: point.Y + event.dy}}
				}
				if _, err := chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: event.typ, TouchPoints: points}); err != nil {
					return err
				}
			}
			return nil
		}),
		chromedp.Poll[chromedp.Void](`window.scrollY > 0 && window.plays.length === 0 &&
			!document.querySelector('.preset-holding, .preset-hold-ready, .preset-confirm')`),
		bank.checkCalls(),
	); err != nil {
		t.Fatal(err)
	}
}
