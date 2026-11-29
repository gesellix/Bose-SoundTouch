package soundtouchweb

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/client"
	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
)

func speakerHostname(t *testing.T, speaker *fakeSpeaker) string {
	t.Helper()
	_, port, err := net.SplitHostPort(speaker.host)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("localhost", port)
}

func TestConfiguredHostnameSurvivesDiscovery(t *testing.T) {
	for _, hostnameFirst := range []bool{true, false} {
		name := "IP first"
		if hostnameFirst {
			name = "hostname first"
		}
		t.Run(name, func(t *testing.T) {
			speaker := newFakeSpeaker(t, "DEVICEID01")
			hostname := speakerHostname(t, speaker)
			app := NewWebApp()
			cleanupRegistry(t, app)
			app.RemoveDeviceHook = func(string) error {
				t.Error("alias reconciliation must not delete the physical speaker from the datastore")
				return nil
			}
			var old *webtypes.DeviceConnection
			if !hostnameFirst {
				old = app.addDeviceByHost(context.Background(), speaker.host, 8090, "discovered")
			}
			preferred := app.addDeviceByHost(context.Background(), hostname, 8090, "manual")
			if preferred == nil {
				t.Fatal("manual hostname was not registered")
			}
			// Repeated discovery must not restore the numeric alias or replace
			// the connection used by controls and event subscriptions.
			for range 3 {
				app.AddDeviceByHost(speaker.host, 8090, "discovered")
				if got := app.DeviceCount(); got != 1 {
					t.Errorf("device count = %d, want one speaker", got)
				}
				if got, _ := app.GetDevice(hostname); got != preferred {
					t.Error("manual hostname connection was replaced")
				}
				if _, ok := app.GetDevice(speaker.host); ok {
					t.Error("discovered numeric alias is still registered")
				}
			}
			if old != nil {
				select {
				case <-old.Done():
				default:
					t.Error("retired numeric alias still has background work")
				}
			}
			views := app.deviceViewSnapshot()
			if len(views) != 1 || views[hostname].Info == nil {
				t.Errorf("player inventory must contain only %q: %v", hostname, views)
			}
		})
	}
}

func TestConfiguredHostnameDoesNotOverrideExplicitOrUnrelatedAddresses(t *testing.T) {
	for _, tc := range []struct {
		name, hostnameSource, ipSource, hostnameID, ipID string
	}{
		{"discovered hostname", "discovered", "discovered", "DEVICEID01", "DEVICEID01"},
		{"manual IP", "manual", "manual", "DEVICEID01", "DEVICEID01"},
		{"service store IP", "manual", "service-store", "DEVICEID01", "DEVICEID01"},
		{"different speakers", "manual", "discovered", "DEVICEID01", "DEVICEID02"},
		{"blank identity", "manual", "discovered", " ", " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			named := newFakeSpeaker(t, tc.hostnameID)
			numeric := newFakeSpeaker(t, tc.ipID)
			app := NewWebApp()
			cleanupRegistry(t, app)
			app.AddDeviceByHost(speakerHostname(t, named), 8090, tc.hostnameSource)
			app.AddDeviceByHost(numeric.host, 8090, tc.ipSource)
			if got := app.DeviceCount(); got != 2 {
				t.Fatalf("device count = %d, want both live addresses", got)
			}
		})
	}
}

func TestConfiguredHostnameCanBePromotedAfterDiscovery(t *testing.T) {
	speaker := newFakeSpeaker(t, "DEVICEID01")
	hostname := speakerHostname(t, speaker)
	app := NewWebApp()
	cleanupRegistry(t, app)
	preferred := app.addDeviceByHost(context.Background(), hostname, 8090, "discovered")
	app.AddDeviceByHost(speaker.host, 8090, "discovered")
	app.AddDeviceByHost(hostname, 8090, "manual")
	app.AddDeviceByHost(hostname, 8090, "discovered")
	app.AddDeviceByHost(speaker.host, 8090, "discovered")
	if got := app.DeviceCount(); got != 1 {
		t.Errorf("device count = %d after manual promotion, want 1", got)
	}
	if got, _ := app.GetDevice(hostname); got != preferred {
		t.Error("promotion must retain the live connection")
	}
}

func TestConfiguredHostnamePromotionDoesNotTrustCachedIdentity(t *testing.T) {
	for _, identity := range []string{"", "DEVICEID02"} {
		t.Run("new identity "+identity, func(t *testing.T) {
			named := newFakeSpeaker(t, "DEVICEID01")
			numeric := newFakeSpeaker(t, "DEVICEID01")
			hostname := speakerHostname(t, named)
			app := NewWebApp()
			cleanupRegistry(t, app)
			app.AddDeviceByHost(hostname, 8090, "discovered")
			working := app.addDeviceByHost(context.Background(), numeric.host, 8090, "discovered")
			named.deviceID.Store(identity)
			app.AddDeviceByHost(hostname, 8090, "manual")
			if got, _ := app.GetDevice(numeric.host); got != working {
				t.Fatal("stale hostname promotion removed the working connection")
			}
		})
	}
}

func TestConfiguredHostnameDoesNotRemovePromotedNumericAddress(t *testing.T) {
	speaker := newFakeSpeaker(t, "DEVICEID01")
	hostname := speakerHostname(t, speaker)
	app := NewWebApp()
	cleanupRegistry(t, app)
	app.AddDeviceByHost(speaker.host, 8090, "discovered")
	app.AddDeviceByHost(speaker.host, 8090, "manual")
	app.AddDeviceByHost(speaker.host, 8090, "discovered")
	app.AddDeviceByHost(hostname, 8090, "manual")
	if got := app.DeviceCount(); got != 2 {
		t.Fatalf("device count = %d, want both explicitly configured addresses", got)
	}
}

func TestConfiguredHostnameFallsBackWhenItStopsAnsweringAsSpeaker(t *testing.T) {
	for _, identity := range []string{"", "DEVICEID02"} {
		t.Run("new identity "+identity, func(t *testing.T) {
			named := newFakeSpeaker(t, "DEVICEID01")
			numeric := newFakeSpeaker(t, "DEVICEID01")
			hostname := speakerHostname(t, named)
			app := NewWebApp()
			cleanupRegistry(t, app)
			old := app.addDeviceByHost(context.Background(), hostname, 8090, "manual")
			named.deviceID.Store(identity)
			// A hostname that answers as another speaker is replaced at once;
			// one that does not answer only after several sweeps.
			sweeps := 1
			if identity == "" {
				sweeps = hostnameFailureThreshold
			}
			for range sweeps {
				app.AddDeviceByHost(numeric.host, 8090, "discovered")
			}
			if got := app.DeviceCount(); got != 1 {
				t.Errorf("device count = %d, want 1", got)
			}
			if _, ok := app.GetDevice(numeric.host); !ok {
				t.Error("working numeric address was suppressed by stale hostname")
			}
			select {
			case <-old.Done():
			default:
				t.Error("stale hostname was not retired")
			}
		})
	}
}

func TestConfiguredHostnameWinsConcurrentRegistration(t *testing.T) {
	speaker := newFakeSpeaker(t, "DEVICEID01")
	hostname := speakerHostname(t, speaker)
	app := NewWebApp()
	cleanupRegistry(t, app)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			app.AddDeviceByHost(hostname, 8090, "manual")
		}()
		go func() {
			defer wg.Done()
			<-start
			app.AddDeviceByHost(speaker.host, 8090, "discovered")
		}()
	}
	close(start)
	wg.Wait()
	if got := app.DeviceCount(); got != 1 {
		t.Errorf("device count = %d, want one preferred address", got)
	}
	if _, ok := app.GetDevice(hostname); !ok {
		t.Error("manual hostname lost concurrent reconciliation")
	}
}

// A discovered address of a speaker that is configured by a hostname must not
// be registered at all while the hostname answers. Registering it and retiring
// it again showed two entries with one DeviceID on every sweep.
func TestDiscoveredAliasOfConfiguredHostnameIsNotRegistered(t *testing.T) {
	named := newFakeSpeaker(t, "DEVICEID01")
	numeric := newFakeSpeaker(t, "DEVICEID01")
	hostname := speakerHostname(t, named)
	app := NewWebApp()
	cleanupRegistry(t, app)
	preferred := app.addDeviceByHost(context.Background(), hostname, 8090, "manual")
	if preferred == nil {
		t.Fatal("manual hostname was not registered")
	}

	var duplicate atomic.Bool
	hook := func() {
		if app.DeviceCount() > 1 {
			duplicate.Store(true)
		}
	}
	named.onInfo.Store(&hook)

	for range 3 {
		app.AddDeviceByHost(numeric.host, 8090, "discovered")
	}

	if duplicate.Load() {
		t.Error("discovered address was registered next to the configured hostname")
	}
	if got, _ := app.GetDevice(hostname); got != preferred || app.DeviceCount() != 1 {
		t.Errorf("registry = %v, want only %q", app.DeviceSnapshot(), hostname)
	}
}

// A configured hostname keeps its place over a discovered address until it
// failed hostnameFailureThreshold sweeps in a row.
func TestConfiguredHostnameToleratesFailedSweeps(t *testing.T) {
	named := newFakeSpeaker(t, "DEVICEID01")
	numeric := newFakeSpeaker(t, "DEVICEID01")
	hostname := speakerHostname(t, named)
	app := NewWebApp()
	cleanupRegistry(t, app)
	preferred := app.addDeviceByHost(context.Background(), hostname, 8090, "manual")
	if preferred == nil {
		t.Fatal("manual hostname was not registered")
	}

	sweep := func() { app.AddDeviceByHost(numeric.host, 8090, "discovered") }
	kept := func(when string) {
		t.Helper()
		if _, ok := app.GetDevice(numeric.host); ok {
			t.Fatalf("%s: discovered address registered next to the configured hostname", when)
		}
		if got, _ := app.GetDevice(hostname); got != preferred {
			t.Fatalf("%s: configured hostname was replaced", when)
		}
	}

	named.deviceID.Store("")
	for i := 1; i < hostnameFailureThreshold; i++ {
		sweep()
		kept(fmt.Sprintf("failed sweep %d", i))
	}

	// An answer starts the count again.
	named.deviceID.Store("DEVICEID01")
	sweep()
	kept("answering sweep")

	named.deviceID.Store("")
	for i := 1; i < hostnameFailureThreshold; i++ {
		sweep()
		kept(fmt.Sprintf("failed sweep %d after an answer", i))
	}

	sweep()
	if _, ok := app.GetDevice(numeric.host); !ok {
		t.Fatalf("discovered address was not registered after %d failed sweeps", hostnameFailureThreshold)
	}
	select {
	case <-preferred.Done():
	default:
		t.Error("hostname that stopped answering was not retired")
	}
}

// registerAlias puts a connection for speaker into the registry directly,
// bypassing the reconciliation addDeviceByHost would run.
func registerAlias(t *testing.T, app *WebApp, id string, speaker *fakeSpeaker, source string) DeviceEntry {
	t.Helper()
	conn := webtypes.NewDeviceConnection(
		client.NewClient(&client.Config{Host: speaker.host}),
		&models.DeviceInfo{DeviceID: "DEVICEID01"},
	)
	conn.RecordDiscoverySource(source)
	if !app.AddDevice(id, conn) {
		t.Fatalf("%s is already registered", id)
	}
	return DeviceEntry{ID: id, Device: conn}
}

// A stale alias is retired even when the address it was compared with is no
// longer registered, for example because it yielded to a configured hostname
// earlier in the same reconciliation.
func TestRetireDeviceAliasDoesNotNeedSurvivorForStaleAlias(t *testing.T) {
	app := NewWebApp()
	cleanupRegistry(t, app)
	dead := newFakeSpeaker(t, "")
	alias := registerAlias(t, app, dead.host, dead, "discovered")
	gone := DeviceEntry{
		ID:     "192.0.2.20",
		Device: webtypes.NewDeviceConnection(nil, &models.DeviceInfo{DeviceID: "DEVICEID01"}),
	}

	if !app.retireDeviceAlias(alias, gone, true) {
		t.Fatal("stale alias stayed registered because its survivor was gone")
	}
	if _, ok := app.GetDevice(alias.ID); ok {
		t.Error("stale alias is still registered")
	}
}

func TestRetireStaleAliasesRemovesDeadAddressNextToConfiguredHostname(t *testing.T) {
	// The candidates come from a map, so repeat to cover both orders.
	for i := range 10 {
		named := newFakeSpeaker(t, "DEVICEID01")
		dead := newFakeSpeaker(t, "DEVICEID01")
		numeric := newFakeSpeaker(t, "DEVICEID01")
		app := NewWebApp()
		cleanupRegistry(t, app)
		hostname := registerAlias(t, app, speakerHostname(t, named), named, "manual")
		old := registerAlias(t, app, dead.host, dead, "discovered")
		current := registerAlias(t, app, numeric.host, numeric, "discovered")
		dead.deviceID.Store("")

		app.retireStaleAliases(current.ID, current.Device)

		if _, ok := app.GetDevice(old.ID); ok {
			t.Fatalf("run %d: dead address survived reconciliation", i)
		}
		if _, ok := app.GetDevice(current.ID); ok {
			t.Fatalf("run %d: discovered address was kept next to the configured hostname", i)
		}
		if got, _ := app.GetDevice(hostname.ID); got != hostname.Device {
			t.Fatalf("run %d: configured hostname was retired", i)
		}
	}
}

// A promotion whose probe failed is tried again on the next sweep that lists
// the hostname; recording the manual source must not use the only attempt.
func TestConfiguredHostnamePromotionRetriesAfterFailedProbe(t *testing.T) {
	named := newFakeSpeaker(t, "DEVICEID01")
	numeric := newFakeSpeaker(t, "DEVICEID01")
	hostname := speakerHostname(t, named)
	app := NewWebApp()
	cleanupRegistry(t, app)
	preferred := app.addDeviceByHost(context.Background(), hostname, 8090, "discovered")
	app.AddDeviceByHost(numeric.host, 8090, "discovered")
	if got := app.DeviceCount(); got != 2 {
		t.Fatalf("device count = %d before promotion, want 2", got)
	}

	named.deviceID.Store("")
	app.AddDeviceByHost(hostname, 8090, "manual")
	if _, ok := app.GetDevice(numeric.host); !ok {
		t.Fatal("promotion retired the working address although the hostname did not answer")
	}

	named.deviceID.Store("DEVICEID01")
	app.AddDeviceByHost(hostname, 8090, "manual")
	if _, ok := app.GetDevice(numeric.host); ok {
		t.Error("discovered address stays registered after the hostname answered again")
	}
	if got, _ := app.GetDevice(hostname); got != preferred {
		t.Error("promotion must retain the hostname connection")
	}
}

// After a DHCP change the hostname entry must name the speaker by its new
// address: stereo pairing and zone membership send it to other speakers.
func TestConfiguredHostnameTakesAddressFromDiscoveredAlias(t *testing.T) {
	speaker := newFakeSpeaker(t, "DEVICEID01")
	speaker.ipAddress.Store("192.0.2.10")
	hostname := speakerHostname(t, speaker)
	app := NewWebApp()
	cleanupRegistry(t, app)
	preferred := app.addDeviceByHost(context.Background(), hostname, 8090, "manual")
	if preferred == nil {
		t.Fatal("manual hostname was not registered")
	}
	if got, err := deviceIPAddress(hostname, preferred); err != nil || got != "192.0.2.10" {
		t.Fatalf("address before the lease change = %q, %v", got, err)
	}

	speaker.ipAddress.Store("192.0.2.20")
	app.AddDeviceByHost(speaker.host, 8090, "discovered")

	if got, err := deviceIPAddress(hostname, preferred); err != nil || got != "192.0.2.20" {
		t.Errorf("address after the lease change = %q, %v, want 192.0.2.20", got, err)
	}
	if got, ok := app.deviceByStereoPairIPAddress("192.0.2.20"); !ok || got != preferred {
		t.Error("stereo pair lookup does not find the speaker by its new address")
	}
	if got := app.DeviceCount(); got != 1 {
		t.Errorf("device count = %d, want 1", got)
	}
}
