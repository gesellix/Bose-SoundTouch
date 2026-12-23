//go:build browsertest

package soundtouchweb

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

func TestPresetHoldSavesBeforeTouchEnd(t *testing.T) {
	bank := &presetHoldBank{}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	read := presetHoldRequest{method: http.MethodGet}
	write := presetHoldRequest{method: http.MethodPost, slot: "2", name: "New station"}

	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			if _, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
				Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true,
			}); err != nil {
				return err
			}
			_, err := chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true})
			return err
		}),
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(2))),
		chromedp.Evaluate[chromedp.Void](`window.changePlayback()`),
		locatePresetPointer(2, &point),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{
				Type:        input.DispatchTouchEventTypeTouchStart,
				TouchPoints: []*input.TouchPoint{{X: point.X, Y: point.Y}},
			})
			return err
		}),
		chromedp.Poll[chromedp.Void](`document.querySelector('.preset-hold-status').textContent === 'Preset 2 saved.'`),
		bank.checkCalls(read, read, write, read),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{
				Type: input.DispatchTouchEventTypeTouchEnd, TouchPoints: []*input.TouchPoint{},
			})
			return err
		}),
		chromedp.Sleep(350*time.Millisecond),
		chromedp.Poll[chromedp.Void](`window.plays.length === 0 && !document.querySelector('.preset-editor, .preset-confirm')`),
		bank.checkCalls(read, read, write, read),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetHoldReleaseBeforeAnimationEndsCancels(t *testing.T) {
	bank := &presetHoldBank{longTitle: true}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint

	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(3))),
		locatePresetPointer(3, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.WaitVisible(chromedp.CSS(presetHoldInProgress)),
		chromedp.Evaluate[chromedp.Void](`{
			const animation = document.querySelector('.preset-holding .preset-hold-fill').getAnimations()[0];
			animation.pause();
			animation.currentTime = 550;
		}`),
		// Elapsed time alone is now enough for the old timer, but the bar is incomplete.
		chromedp.Sleep(1150*time.Millisecond),
		bank.checkCalls(),
		presetPointer(&point, chromedp.MouseReleased),
		chromedp.Poll[chromedp.Void](`document.querySelector('.preset-hold-status').textContent.includes('Saving cancelled.') &&
			!document.querySelector('.preset-confirm') && window.plays.length === 0`, chromedp.WithPollingTimeout(2*time.Second)),
		bank.checkCalls(),
	); err != nil {
		t.Fatal(err)
	}
}

func TestPresetHoldReducedMotionStillCompletes(t *testing.T) {
	bank := &presetHoldBank{longTitle: true}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint
	read := presetHoldRequest{method: http.MethodGet}

	if err := chromedp.Do(ctx, navigateFixture(presetHoldPage(t, bank))); err != nil {
		t.Fatal(err)
	}
	if _, err := chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
	}); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(3))),
		// Record the full bar when its brief ready phase appears.
		chromedp.Evaluate[chromedp.Void](`{
			const slot = document.querySelector('.preset-slot[data-preset-slot="3"]');
			const observer = new MutationObserver(() => {
				if (!slot.classList.contains('preset-hold-ready')) return;
				const bar = slot.querySelector('.preset-hold-fill');
				window.presetHoldFull = new DOMMatrixReadOnly(getComputedStyle(bar).transform).a === 1;
				observer.disconnect();
			});
			observer.observe(slot, { attributes: true, attributeFilter: ['class'] });
		}`),
		locatePresetPointer(3, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.Poll[chromedp.Void](`(() => {
			const bar = document.querySelector('.preset-holding:not(.preset-hold-ready) .preset-hold-fill');
			return bar && new DOMMatrixReadOnly(getComputedStyle(bar).transform).a === 0;
		})()`),
		bank.checkCalls(),
		chromedp.Poll[chromedp.Void](`window.presetHoldFull === true`),
		chromedp.WaitVisible(chromedp.CSS(`.preset-confirm`)),
		bank.checkCalls(read),
		presetPointer(&point, chromedp.MouseReleased),
		chromedp.WaitVisible(chromedp.CSS(`.preset-confirm`)),
		bank.checkCalls(read),
	); err != nil {
		t.Fatal(err)
	}
}
