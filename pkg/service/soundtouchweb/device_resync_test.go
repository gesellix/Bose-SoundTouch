package soundtouchweb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// infoSpeaker answers /info like a speaker. While block is non-nil, each /info
// waits on it, which stands in for a speaker that takes long to answer.
func infoSpeaker(t *testing.T, block <-chan struct{}, infoRequests *atomic.Int32) string {
	t.Helper()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/info" {
			http.NotFound(w, r)
			return
		}

		if infoRequests != nil {
			infoRequests.Add(1)
		}

		if block != nil {
			<-block
		}

		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<info deviceID="TESTDEVICE"><name>Test speaker</name><type>SoundTouch 10</type></info>`))
	}))
	server.Start()

	return strings.TrimPrefix(server.URL, "http://")
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// A device add or removal in the admin fires the devices-changed hook inside
// the HTTP handler. The re-sync must not hold the response while a speaker is
// slow or offline (each probe can take the full 10 s client timeout).
func TestRequestDeviceResyncReturnsBeforeSlowProbe(t *testing.T) {
	release := make(chan struct{})
	host := infoSpeaker(t, release, nil)

	app := NewWebApp()
	app.ExtraDeviceHosts = func() ([]string, error) { return []string{host}, nil }

	start := time.Now()
	done := app.RequestDeviceResync()

	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("RequestDeviceResync blocked for %v, want it to return at once", elapsed)
	}

	select {
	case <-done:
		t.Fatal("resync reported done while the probe was still blocked")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	waitClosed(t, done, "the resync pass")

	if _, ok := app.GetDevice(host); !ok {
		t.Fatalf("host %s was not registered by the background pass", host)
	}

	time.Sleep(50 * time.Millisecond) // let the registration's status goroutines finish
}

// A burst of changes while a pass runs costs one follow-up pass, not one per
// change, and every request is answered by a pass that started after it.
func TestRequestDeviceResyncCoalescesBurst(t *testing.T) {
	release := make(chan struct{})

	var infoRequests atomic.Int32

	host := infoSpeaker(t, release, &infoRequests)

	var hostReads atomic.Int32

	app := NewWebApp()
	app.ExtraDeviceHosts = func() ([]string, error) {
		hostReads.Add(1)
		return []string{host}, nil
	}

	first := app.RequestDeviceResync()

	// Wait until the first pass is inside its probe.
	deadline := time.Now().Add(2 * time.Second)
	for infoRequests.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	burst := make([]<-chan struct{}, 0, 20)
	for range 20 {
		burst = append(burst, app.RequestDeviceResync())
	}

	close(release)
	waitClosed(t, first, "the first pass")

	for i, ch := range burst {
		waitClosed(t, ch, "burst request "+string(rune('a'+i)))
	}

	// Each pass reads the host set twice (before probing and before pruning).
	if got := hostReads.Load(); got != 4 {
		t.Fatalf("host set read %d times, want 4 (two passes: the first and one coalesced follow-up)", got)
	}

	time.Sleep(50 * time.Millisecond)
}

// A device removed from the service while its probe runs is pruned by the
// same pass, instead of showing up in the player until the next change.
func TestSeedExtraDevicesPrunesHostRemovedDuringProbe(t *testing.T) {
	release := make(chan struct{})

	var infoRequests atomic.Int32

	host := infoSpeaker(t, release, &infoRequests)

	var removed atomic.Bool

	app := NewWebApp()
	app.ExtraDeviceHosts = func() ([]string, error) {
		if removed.Load() {
			return nil, nil
		}

		return []string{host}, nil
	}

	done := app.RequestDeviceResync()

	deadline := time.Now().Add(2 * time.Second)
	for infoRequests.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	removed.Store(true)
	close(release)
	waitClosed(t, done, "the resync pass")

	if _, ok := app.GetDevice(host); ok {
		t.Fatal("host removed during its probe is still registered after the pass")
	}

	time.Sleep(50 * time.Millisecond)
}

// Switching the player off while a pass is probing must leave the registry
// empty: RemoveAllDevices waits for the pass, and later passes are skipped.
func TestRemoveAllDevicesWinsOverPassInFlight(t *testing.T) {
	release := make(chan struct{})

	var infoRequests atomic.Int32

	host := infoSpeaker(t, release, &infoRequests)

	var allowed atomic.Bool
	allowed.Store(true)

	app := NewWebApp()
	app.SeedAllowed = allowed.Load
	app.ExtraDeviceHosts = func() ([]string, error) { return []string{host}, nil }

	done := app.RequestDeviceResync()

	deadline := time.Now().Add(2 * time.Second)
	for infoRequests.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// The player gets switched off while the probe is still running.
	allowed.Store(false)

	removedAll := make(chan struct{})
	go func() {
		app.RemoveAllDevices()
		close(removedAll)
	}()

	close(release)
	waitClosed(t, done, "the resync pass")
	waitClosed(t, removedAll, "RemoveAllDevices")

	waitClosed(t, app.RequestDeviceResync(), "a pass after switching off")

	if got := app.DeviceCount(); got != 0 {
		t.Fatalf("device count = %d after switching off, want 0", got)
	}

	time.Sleep(50 * time.Millisecond)
}
