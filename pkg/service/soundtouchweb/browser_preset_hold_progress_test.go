//go:build browsertest

package soundtouchweb

import (
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func TestPresetHoldReleaseBeforeAnimationEndsCancels(t *testing.T) {
	bank := &presetHoldBank{longTitle: true}
	ctx := newHeadlessChromeContext(t)
	var point presetPointerPoint

	if err := chromedp.Do(ctx,
		navigateFixture(presetHoldPage(t, bank)),
		chromedp.WaitVisible(chromedp.CSS(presetSlotSelector(3))),
		locatePresetPointer(3, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.WaitVisible(chromedp.CSS(`.preset-slot.preset-holding`)),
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
		locatePresetPointer(3, &point),
		presetPointer(&point, chromedp.MousePressed),
		chromedp.Poll[chromedp.Void](`(() => {
			const bar = document.querySelector('.preset-holding:not(.preset-hold-ready) .preset-hold-fill');
			return bar && new DOMMatrixReadOnly(getComputedStyle(bar).transform).a === 0;
		})()`),
		chromedp.Poll[chromedp.Void](`(() => {
			const bar = document.querySelector('.preset-hold-ready .preset-hold-fill');
			return bar && new DOMMatrixReadOnly(getComputedStyle(bar).transform).a === 1;
		})()`),
		bank.checkCalls(),
		presetPointer(&point, chromedp.MouseReleased),
		chromedp.WaitVisible(chromedp.CSS(`.preset-confirm`)),
		bank.checkCalls(presetHoldRequest{method: http.MethodGet}),
	); err != nil {
		t.Fatal(err)
	}
}
