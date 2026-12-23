// Package soundtouchweb contains HTTP handlers for the SoundTouch web UI.
package soundtouchweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/client"
	"github.com/gesellix/bose-soundtouch/pkg/models"
	bmxpkg "github.com/gesellix/bose-soundtouch/pkg/service/bmx"
	"github.com/gesellix/bose-soundtouch/pkg/service/catalog"
	"github.com/gesellix/bose-soundtouch/pkg/service/saved"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
	"github.com/gesellix/bose-soundtouch/pkg/service/stations"
	"github.com/gesellix/bose-soundtouch/pkg/stereopair"
	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
)

// SavedStore is the persistent, application-wide library used by the player.
// Mutations address individual entries so concurrent browsers do not replace
// one another's selections with stale whole-list snapshots.
type SavedStore interface {
	List() (saved.Snapshot, error)
	Add(saved.Item) (saved.Entry, bool, error)
	Remove(string) (bool, error)
}

// WebApp holds the application state and dependencies.
//
// The device registry (devices map + devicesMu) is encapsulated:
// callers go through GetDevice / DeviceSnapshot / AddDevice /
// TouchDevice / DeviceCount instead of touching the map directly.
// This prevents the concurrent-map-read/write panic that would
// otherwise be reachable any time an HTTP handler runs while
// discovery or the /api/discover endpoint is registering devices.
type WebApp struct {
	devicesMu sync.RWMutex
	devices   map[string]*webtypes.DeviceConnection
	// settingsLocks serializes multi-request settings operations by physical
	// device identity, including across registry connection generations.
	settingsLocksMu sync.Mutex
	settingsLocks   map[string]*sync.Mutex

	// Group and member moves share one batch lock per authoritative zone master.
	// Direct single-speaker writes only take the per-device volume operation
	// lock (see handleDirectVolumeWrite), not this one.
	zoneVolumeLocks sync.Map
	// Tests can advance events during the bounded readback convergence wait.
	volumeReadbackRetryWait func(time.Duration)

	Upgrader websocket.Upgrader
	// WSClients maps each registered browser WebSocket connection to its own
	// write-serialization lock (see withConnWrite). Gorilla permits only one
	// concurrent writer per connection; keying the lock per-connection means
	// a stalled client's write can never block a write to any OTHER
	// connection, unlike a single application-wide write lock would.
	WSClients map[*websocket.Conn]*sync.Mutex
	WSMutex   sync.RWMutex
	// DeviceWSClients mirrors WSClients but for HandleDeviceWebSocket's
	// per-device status connections (see withDeviceConnWrite). Keyed by the
	// webSocketWriter interface rather than *websocket.Conn so tests can
	// register a mock writer the same way production code registers a real
	// connection. awaitPriorGlobalWebSocketWrites barriers against both
	// pools uniformly.
	DeviceWSClients map[webSocketWriter]*sync.Mutex
	DeviceWSMutex   sync.RWMutex
	// discoveryPublishMu serializes discoveryStatus publications against
	// each other only (Store + client snapshot + fan-out stay ordered across
	// concurrent BroadcastDiscoveryStatus calls). It is deliberately NOT
	// shared with connection registration: a newly-registering connection
	// reads whatever discoveryStatus.Load() currently returns and is never
	// blocked by an in-flight publication. This is safe because Store()
	// always commits before a publication takes its client snapshot, so a
	// registration racing a publication sees either the prior or the new
	// value -- never something older than what was last actually stored.
	discoveryPublishMu sync.Mutex
	// webSocketWriteTimeout bounds each browser WebSocket write so one stalled
	// client cannot indefinitely block updates for healthy clients.
	webSocketWriteTimeout time.Duration

	// watchMu guards the browser WebSocket watcher count across both pools
	// (WSClients and DeviceWSClients) and the status poll it drives: the poll
	// runs only while watchers > 0 (issue 766). pollStop ends the running
	// poll; pollDone is closed once it has ended. Always taken after the
	// pool's own mutex, never before. See status_poll.go.
	watchMu  sync.Mutex
	watchers int
	pollStop chan struct{}
	pollDone chan struct{}
	// statusPollInterval and statusCacheTTL override the package defaults
	// of the same name when positive (tests).
	statusPollInterval time.Duration
	statusCacheTTL     time.Duration

	deviceBroadcastMu      sync.Mutex
	deviceBroadcastPending bool
	deviceBroadcastRunning bool

	Version    string
	Commit     string
	Date       string
	RepoURL    string
	ServiceURL string

	// InternalServiceURL is the base URL the player uses for its own
	// server-side calls back to the AfterTouch service (currently the TTS
	// proxy at /api/setup/tts/speak). The embedded build sets it to the
	// service's loopback HTTP listener so those self-calls never depend on TLS
	// or the service's self-signed CA. Standalone soundtouch-player leaves it
	// empty and falls back to ServiceURL.
	InternalServiceURL string

	// OnboardingURL identifies a separately mounted, confirmation-driven Wi-Fi
	// setup workflow. Embedded service builds set it only when that workflow is
	// actually mounted; standalone player builds leave it empty.
	OnboardingURL string

	// ServiceClient is used for server-side calls to the AfterTouch service
	// (currently the TTS proxy). When nil, serviceHTTPClient falls back to
	// http.DefaultClient. Set it via NewServiceHTTPClient to trust the
	// service's self-signed CA.
	ServiceClient *http.Client

	// ExtraDeviceHosts, when set, returns additional device host IPs to
	// register alongside mDNS/UPnP discovery. The embedded build in
	// soundtouch-service points it at the service datastore's known devices so
	// the UI shows manually-added speakers even when network discovery is
	// disabled. Standalone soundtouch-player leaves it nil.
	//
	// A non-nil error means the underlying read failed (e.g. a datastore
	// glitch), which callers must NOT treat the same as "zero hosts
	// persisted" -- doing so would make a transient read failure look like
	// every persisted device is already registered.
	ExtraDeviceHosts func() ([]string, error)

	// TriggerDiscovery, when set, runs an external discovery sweep instead of
	// this app's own mDNS/UPnP. The embedded build wires it to the host
	// service's discovery (the single source of truth, which updates the shared
	// datastore); DiscoverDevices then re-syncs from ExtraDeviceHosts. Standalone
	// soundtouch-player leaves it nil and runs its own sweep. remoteAddr is the
	// requesting client's address ("ip" or "ip:port"), a scan hint; the result reports
	// whether a sweep actually ran (false: one was already in progress).
	// onStarted is called once the sweep owns the host's discovery slot, so the
	// UI only shows "discovering" for a sweep that really runs.
	TriggerDiscovery func(ctx context.Context, remoteAddr string, onStarted func()) bool

	// CatalogEntries, when set, returns the service's catalog of preset and
	// source entries seen so far (issue 754), newest sighting first. The
	// embedded build wires it to the service datastore; standalone
	// soundtouch-player leaves it nil, but may supply a configured file.
	// With neither source the UI reports an unavailable catalog.
	CatalogEntries func() []catalog.Entry

	// catalogFile is an optional read-only curated source, wired at startup.
	catalogFile string

	// Saved is explicit household-owned state, separate from catalog
	// entries and physical preset slots. Composition supplies one owner per file.
	Saved SavedStore

	// StoredPresets, when set, returns the preset rows the service has stored
	// for a device, as stored (issue 697). The embedded build wires it to the
	// service datastore; standalone soundtouch-player leaves it nil, which the
	// player surfaces as "nothing to compare against".
	// account is the speaker's own margeAccountUUID when it reports one, so a
	// speaker with leftover directories from an earlier pairing is read under
	// the account it is actually being served; empty leaves the choice to the
	// service.
	StoredPresets func(deviceID, account string) ([]models.StoredPresetRow, error)

	// RepairStoredPresets, when set, deletes stored rows by position and
	// returns what is left. expected is the row count the caller was looking
	// at, so a repair computed against a stale view deletes nothing.
	//
	// This is the one editor write the speaker cannot carry: the rows are
	// AfterTouch's own, and several of them name no button a speaker could be
	// asked about.
	RepairStoredPresets func(deviceID, account string, drop []int, expected int) ([]models.StoredPresetRow, error)

	// SourcesElsewhere, when set, returns the sources other speakers of this
	// service have that the given device does not (issue 754). Identity only:
	// see models.SourceIdentity for why a configured source cannot be handed
	// outward as it is stored.
	SourcesElsewhere func(deviceID, account string) ([]models.SourceIdentity, error)

	// AddCanonicalSource, when set, gives a device one of the sources
	// AfterTouch defines itself (TuneIn, Radio Browser, Local Internet
	// Radio), reporting whether anything was added. It takes the definition
	// from the service's own defaults, never from the speaker that has it.
	AddCanonicalSource func(deviceID, account, sourceType string) (bool, error)

	// AdoptSpeakerPreset, when set, writes one slot of the stored list from
	// what the speaker reports, and returns the list as it now stands. The
	// per-slot alternative to the whole-list import (issue 697).
	AdoptSpeakerPreset func(deviceID, account string, preset models.ServicePreset) ([]models.StoredPresetRow, error)

	// RemoveDeviceHook, when set, removes a device from the backing store by
	// its device ID (MAC). The embedded build wires it to the service's
	// datastore removal so a removal from the player UI also clears the
	// persisted device; standalone soundtouch-player leaves it nil (no store, so
	// removal only prunes the in-memory registry).
	RemoveDeviceHook func(deviceID string) error

	// seedMu serializes seedExtraDevices runs so the bounded startup retry
	// loop (SeedExtraDevicesUntilReady) and a devices-changed-hook-triggered
	// SeedExtraDevices never probe the same still-offline host concurrently.
	// RemoveAllDevices takes it too, so a seed pass in flight can't re-add a
	// device after the player was switched off.
	seedMu sync.Mutex

	// SeedAllowed, when set, is checked under seedMu before every seed pass.
	// The embedded build wires it to the player_enabled setting (issue 762), so
	// a pass that was queued or retrying when the player got switched off
	// leaves the registry empty instead of restarting per-device work.
	SeedAllowed func() bool

	// deviceResync* coalesce RequestDeviceResync calls into at most one
	// running and one pending pass (see RequestDeviceResync).
	deviceResyncMu      sync.Mutex
	deviceResyncWaiters []chan struct{}
	deviceResyncRunning bool

	// StereoPairs coordinates persistent ST10 stereo-pair mutations across
	// both physical speakers. It is shared for the lifetime of WebApp so its
	// mutation lock covers concurrent CLI-like requests from every browser.
	StereoPairs StereoPairLifecycle

	// mediaServers caches the ContentDirectory of each DLNA server behind a
	// STORED_MUSIC account, keyed by bare UDN (see mediaServerForAccount). It
	// exists so the album-art lookup on a preset save costs one SOAP call
	// instead of also re-resolving the server every time.
	mediaServersMu sync.Mutex
	mediaServers   map[string]cachedMediaServer

	discoveryStatus atomic.Value // stores *webtypes.DiscoveryStatus

	// discoverTimeout overrides defaultDiscoverTimeout for UI-triggered
	// discovery (tests); zero means the default.
	discoverTimeout time.Duration
}

// serviceHTTPClient returns the client used for outbound calls to the
// AfterTouch service, falling back to http.DefaultClient when no CA-trusting
// client was configured.
func (app *WebApp) serviceHTTPClient() *http.Client {
	if app.ServiceClient != nil {
		return app.ServiceClient
	}

	return http.DefaultClient
}

// proxyServiceURL returns the base URL for the player's own server-side calls
// back to the AfterTouch service (the TTS proxy). It prefers the loopback
// InternalServiceURL (plain HTTP, no CA needed) and falls back to the public
// ServiceURL for the standalone build where no internal URL is set.
func (app *WebApp) proxyServiceURL() string {
	if app.InternalServiceURL != "" {
		return app.InternalServiceURL
	}

	return app.ServiceURL
}

// DeviceEntry pairs a device id with its connection and the LastSeen value
// captured by DeviceSnapshot under the registry lock.
type DeviceEntry struct {
	ID       string
	Device   *webtypes.DeviceConnection
	LastSeen time.Time
}

// NewWebApp creates a new WebApp instance for SPA mode
func NewWebApp() *WebApp {
	app := &WebApp{
		devices:         make(map[string]*webtypes.DeviceConnection),
		settingsLocks:   make(map[string]*sync.Mutex),
		WSClients:       make(map[*websocket.Conn]*sync.Mutex),
		DeviceWSClients: make(map[webSocketWriter]*sync.Mutex),
		Upgrader: websocket.Upgrader{
			CheckOrigin: checkWebSocketOrigin,
		},
	}
	cleanup, preflight, rename := playerStereoPairGenerationPersistence(app.stereoPairPersistenceClient)
	app.StereoPairs = stereopair.NewWithGenerationLifecyclePersistence(app.stereoPairClient, cleanup, preflight, rename)

	return app
}

// playerStereoPairGenerationPersistence wires generation-lifecycle hooks for
// contexts with no local datastore of their own (the standalone player, and
// the player component embedded in -service before SetStereoPairGenerationPersistence
// overrides it): cleanup and rename are no-ops, and preflight's read-only
// dangling-generation check is advisory.
//
// A speaker self-reports its own group create/rename/teardown to whatever
// Marge backend it's configured with -- that's the entire reason
// HandleMargeAddGroup/HandleMargeModifyGroup/HandleMargeDeleteGroup exist,
// they're only ever called by speakers, never by us. Proactively pushing the
// same update ourselves would duplicate that against a backend we generally
// can't authenticate to anyway (real Bose cloud, another AfterTouch/SoundCork
// instance, ...). The one part with a distinct purpose -- checking for a
// dangling stale generation before a new Create -- is still attempted, but
// its failure must not block Create: it's a best-effort safety net on top of
// the coordinator's own physical preflight, not the primary guard.
func playerStereoPairGenerationPersistence(
	persistenceClient func() *http.Client,
) (stereopair.GenerationCleanup, stereopair.GenerationPreflight, stereopair.GenerationRename) {
	cleanup := func(stereopair.GenerationRef) error {
		return nil
	}

	preflight := func(refs []stereopair.GenerationRef) error {
		if err := stereopair.EnsureMargeNoGroupGenerations(persistenceClient(), refs); err != nil {
			log.Printf("Stereo-pair external generation preflight inconclusive, proceeding: %v", err)
		}

		return nil
	}

	rename := func(stereopair.GenerationRef, string) error {
		return nil
	}

	return cleanup, preflight, rename
}

func (app *WebApp) stereoPairPersistenceClient() *http.Client {
	base := app.serviceHTTPClient()
	if base.Timeout >= stereopair.RequestTimeout {
		return base
	}

	configured := *base
	configured.Timeout = stereopair.RequestTimeout

	return &configured
}

// SetStereoPairGenerationPersistence overrides both exact post-teardown
// retirement and the read-only pre-create generation barrier.
func (app *WebApp) SetStereoPairGenerationPersistence(
	cleanup stereopair.GenerationCleanup,
	preflight stereopair.GenerationPreflight,
	rename stereopair.GenerationRename,
) {
	app.StereoPairs = stereopair.NewWithGenerationLifecyclePersistence(app.stereoPairClient, cleanup, preflight, rename)
}

// stereoPairClient uses a dedicated long-timeout client. Pair creation can
// legitimately span multiple 15-second speaker/Marge retry cycles, while the
// ordinary status clients intentionally use a shorter timeout.
func (app *WebApp) stereoPairClient(host string) (stereopair.Client, error) {
	if strings.TrimSpace(host) == "" {
		return nil, fmt.Errorf("speaker host is empty")
	}

	return client.NewClient(&client.Config{Host: host, Timeout: stereopair.RequestTimeout}), nil
}

// GetDevice returns the device for id and whether it exists.
func (app *WebApp) GetDevice(id string) (*webtypes.DeviceConnection, bool) {
	app.devicesMu.RLock()
	defer app.devicesMu.RUnlock()

	device, ok := app.devices[id]

	return device, ok
}

// DeviceSnapshot returns device entries taken under a single read lock.
// Callers can iterate the result without holding any registry lock.
// Devices added or removed after the call
// are not reflected. A pointer captured here stays valid even if the
// device is later removed (RemoveDevice only detaches it from the map
// and stops its goroutines), so iterating a stale snapshot is safe.
func (app *WebApp) DeviceSnapshot() []DeviceEntry {
	app.devicesMu.RLock()
	defer app.devicesMu.RUnlock()

	out := make([]DeviceEntry, 0, len(app.devices))
	for id, device := range app.devices {
		out = append(out, DeviceEntry{
			ID:       id,
			Device:   device,
			LastSeen: device.LastSeen,
		})
	}

	return out
}

// DeviceCount returns the number of registered devices at call time.
func (app *WebApp) DeviceCount() int {
	app.devicesMu.RLock()
	defer app.devicesMu.RUnlock()

	return len(app.devices)
}

// AddDevice atomically registers conn under id when id is not already
// known. If id existed, its LastSeen is bumped and AddDevice returns
// false (the caller should discard conn). Returns true if conn was
// inserted.
func (app *WebApp) AddDevice(id string, conn *webtypes.DeviceConnection) bool {
	app.devicesMu.Lock()
	defer app.devicesMu.Unlock()

	if existing, ok := app.devices[id]; ok {
		existing.LastSeen = time.Now()
		return false
	}

	app.devices[id] = conn

	return true
}

// TouchDevice bumps LastSeen for id if it exists; returns true if
// found. Use this as a fast-path check before doing the network work
// needed to construct a new DeviceConnection.
func (app *WebApp) TouchDevice(id string) bool {
	app.devicesMu.Lock()
	defer app.devicesMu.Unlock()

	existing, ok := app.devices[id]
	if !ok {
		return false
	}

	existing.LastSeen = time.Now()

	return true
}

// RemoveDevice removes the device registered under id and stops its
// background work (the WebSocket reconnect loop; the status poll skips it
// from then on) via conn.Close. It waits for an in-flight settings operation on the same
// physical device without holding the registry lock. Returns true if id was
// present. Close runs outside the registry lock because it performs network
// I/O (WebSocket disconnect).
func (app *WebApp) RemoveDevice(id string) bool {
	for {
		conn, ok := app.GetDevice(id)
		if !ok {
			return false
		}

		release := app.beginDeviceSettingsOperation(conn)
		app.devicesMu.Lock()

		current, exists := app.devices[id]
		switch {
		case !exists:
			app.devicesMu.Unlock()
			release()

			return false
		case current != conn:
			app.devicesMu.Unlock()
			release()

			continue
		}

		delete(app.devices, id)
		app.devicesMu.Unlock()
		conn.Close()
		release()

		return true
	}
}

// removeDeviceIfMatch removes id only when it still points at expected. It is
// used when an asynchronous probe must not delete a newer replacement that was
// registered under the same host.
func (app *WebApp) removeDeviceIfMatch(id string, expected *webtypes.DeviceConnection) bool {
	release := app.beginDeviceSettingsOperation(expected)
	defer release()

	app.devicesMu.Lock()

	current, ok := app.devices[id]
	if ok && current == expected {
		delete(app.devices, id)
	} else {
		ok = false
	}

	app.devicesMu.Unlock()

	if ok {
		expected.Close()
	}

	return ok
}

// removeDeviceIfMatchOrAbsent is the postcondition check for an explicit
// removal request. The embedded datastore hook can synchronously reseed the
// registry and remove expected before it returns; absence is therefore already
// success, while a different current connection remains protected.
func (app *WebApp) removeDeviceIfMatchOrAbsent(
	id string,
	expected *webtypes.DeviceConnection,
) bool {
	release := app.beginDeviceSettingsOperation(expected)
	defer release()

	app.devicesMu.Lock()

	current, ok := app.devices[id]
	if !ok {
		app.devicesMu.Unlock()

		return true
	}

	if current != expected {
		app.devicesMu.Unlock()

		return false
	}

	delete(app.devices, id)
	app.devicesMu.Unlock()
	expected.Close()

	return true
}

// HandleAPIDevices returns all devices as JSON
//
// The list answers from the status cache. Without a browser WebSocket open
// nothing polls the speakers (issue 766), so stale entries are refreshed
// first, bounded by statusRefreshWait.
func (app *WebApp) HandleAPIDevices(w http.ResponseWriter, _ *http.Request) {
	app.refreshStaleDeviceStatuses(app.DeviceSnapshot())

	w.Header().Set("Content-Type", "application/json")

	// Return all devices as JSON
	response := webtypes.APIResponse{
		Success: true,
		Data:    app.deviceViewSnapshot(),
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleDeviceNowPlaying refreshes ONLY /now_playing and returns the device in
// the same shape as HandleAPIDevice.
//
// It exists for the player's source-selection readback, which needs one
// question answered ("what is the speaker playing now?") and nothing else.
// Going through HandleAPIDevice for that costs a full UpdateDeviceStatus, six
// sequential speaker calls plus /getGroup on a stereo-capable model, against a
// device the readback may well be checking on precisely because it is slow.
//
// The refresh runs under FieldNowPlaying's generation, so it orders against
// push events and concurrent polls exactly like any other now-playing write,
// and it reports its outcome to the health tracker like any other HTTP round.
func (app *WebApp) HandleDeviceNowPlaying(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")
	if deviceID == "" {
		app.sendError(w, "Device ID required", http.StatusBadRequest)
		return
	}

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client != nil {
		generation := device.BeginFieldPoll(webtypes.FieldNowPlaying)
		pollGeneration := device.BeginHTTPPoll()

		nowPlaying, err := device.Client.GetNowPlaying()
		if err == nil {
			device.CompleteFieldPoll(webtypes.FieldNowPlaying, generation, func(status *webtypes.DeviceStatus) {
				status.NowPlaying = nowPlaying
				status.LastActivity = time.Now()
			})
		}

		device.CompleteHTTPPoll(pollGeneration, err == nil, time.Now(), nil)
	}

	view, visible := app.deviceViewForID(deviceID)
	if !visible {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: view}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// A logical pair exposes both bass observations. Refresh the hidden peer too,
// including unchanged values, so a control readback need not wait for an event
// that firmware may omit when that peer was already at the requested value.
func (app *WebApp) refreshPairBassPeer(deviceID string) {
	view, visible := app.deviceViewForID(deviceID)
	if !visible || view.StereoPair == nil {
		return
	}

	for _, target := range view.SettingsTargets {
		if target.ControlID == deviceID {
			continue
		}

		conn, exists := app.GetDevice(target.ControlID)
		if !exists || conn.Client == nil {
			continue
		}

		generation := conn.BeginFieldPoll(webtypes.FieldBass)
		bass, err := conn.Client.GetBass()

		current, stillRegistered := app.GetDevice(target.ControlID)
		if err == nil && stillRegistered && current == conn {
			conn.CompleteFieldPoll(webtypes.FieldBass, generation, func(status *webtypes.DeviceStatus) {
				status.Bass = bass
			})
		}
	}
}

// HandleAPIDevice returns a specific device as JSON
func (app *WebApp) HandleAPIDevice(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")
	if deviceID == "" {
		app.sendError(w, "Device ID required", http.StatusBadRequest)
		return
	}

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	// Update device status to get fresh power state
	app.UpdateDeviceStatus(deviceID, device)
	app.refreshPairBassPeer(deviceID)

	// Safety net: registration already starts the event subscription; this is a no-op while it runs
	if device.CurrentWebSocket() == nil {
		go app.ConnectDeviceWebSocket(deviceID, device)
	}

	// Route through the same stereo-pair projection as HandleAPIDevices and
	// the WebSocket frames. A hidden pair member is exactly as unaddressable
	// here as it is from the list -- otherwise it would be absent from
	// "devices" but still fully fetchable, unprojected, by its own id.
	view, visible := app.deviceViewForID(deviceID)
	if !visible {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	response := webtypes.APIResponse{
		Success: true,
		Data:    view,
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleDeleteDevice removes a device from the registry and, in the
// embedded build, from the service datastore. The registry is keyed by
// host/IP (the {id} URL param); the datastore is keyed by device ID
// (MAC), so we resolve one to the other via the connection's DeviceInfo
// before cascading. A device still live on the network is re-discovered
// on the next sweep — removal is "remove now", not a permanent ban.
func (app *WebApp) HandleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	host := chi.URLParam(r, "id")
	if host == "" {
		app.sendError(w, "Device ID required", http.StatusBadRequest)
		return
	}

	conn, exists := app.GetDevice(host)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	// Cascade to the backing store (embedded build only). Standalone
	// soundtouch-player has no datastore and leaves the hook nil, so removal
	// only prunes the in-memory registry below.
	if app.RemoveDeviceHook != nil {
		deviceID := ""
		if info := conn.Info(); info != nil {
			deviceID = info.DeviceID
		}

		if err := app.RemoveDeviceHook(deviceID); err != nil {
			log.Printf("Failed to remove device %s from store: %v", sanitizeLog(host), err)
			app.sendError(w, "Failed to remove device from store", http.StatusBadGateway)

			return
		}
	}

	if !app.removeDeviceIfMatchOrAbsent(host, conn) {
		app.sendError(w, "Device changed during removal", http.StatusConflict)

		return
	}

	app.BroadcastDeviceList()

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleAPIControl handles device control commands
func (app *WebApp) HandleAPIControl(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")
	action := chi.URLParam(r, "action")

	if deviceID == "" {
		app.sendError(w, "Device ID required", http.StatusBadRequest)
		return
	}

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	// Safety net: registration already starts the event subscription; this is a no-op while it runs
	if device.CurrentWebSocket() == nil {
		go app.ConnectDeviceWebSocket(deviceID, device)
	}

	w.Header().Set("Content-Type", "application/json")

	app.handleControlAction(w, r, action, device)
}

// handleControlAction processes different control actions
func (app *WebApp) handleControlAction(w http.ResponseWriter, r *http.Request, action string, device *webtypes.DeviceConnection) {
	switch action {
	case "play":
		if device.Client == nil {
			app.sendError(w, "Device client not available", http.StatusInternalServerError)
			return
		}

		err := device.Client.Play()
		app.sendControlResponse(w, err, "Started playback")
	case "pause":
		if device.Client == nil {
			app.sendError(w, "Device client not available", http.StatusInternalServerError)
			return
		}

		err := device.Client.Pause()
		app.sendControlResponse(w, err, "Paused playback")
	case "stop":
		if device.Client == nil {
			app.sendError(w, "Device client not available", http.StatusInternalServerError)
			return
		}

		err := device.Client.Stop()
		app.sendControlResponse(w, err, "Stopped playback")
	case "next":
		if device.Client == nil {
			app.sendError(w, "Device client not available", http.StatusInternalServerError)
			return
		}

		err := device.Client.NextTrack()
		app.sendControlResponse(w, err, "Next track")
	case "previous":
		if device.Client == nil {
			app.sendError(w, "Device client not available", http.StatusInternalServerError)
			return
		}

		err := device.Client.PrevTrack()
		app.sendControlResponse(w, err, "Previous track")
	case "volume":
		app.handleVolumeControl(w, r, device)
	case "mute":
		if device.Client == nil {
			app.sendError(w, "Device client not available", http.StatusInternalServerError)
			return
		}

		err := device.Client.SendKey(models.KeyMute)
		app.sendControlResponse(w, err, "Toggled mute")
	case "preset":
		app.handlePresetControl(w, r, device)
	case "storepreset":
		app.handleStorePreset(w, r, device)
	case "bass":
		app.handleBassControl(w, r, device)
	case "balance":
		app.handleBalanceControl(w, r, device)
	case "source":
		app.handleSourceControl(w, r, device)
	default:
		app.sendError(w, "Unknown action", http.StatusBadRequest)
	}
}

// handleVolumeControl processes volume control requests
func (app *WebApp) handleVolumeControl(w http.ResponseWriter, r *http.Request, device *webtypes.DeviceConnection) {
	if r.Method != http.MethodPost {
		app.sendError(w, "POST required for volume control", http.StatusMethodNotAllowed)
		return
	}

	var volumeReq webtypes.VolumeRequest
	if err := json.NewDecoder(r.Body).Decode(&volumeReq); err != nil {
		app.sendError(w, "Invalid volume data", http.StatusBadRequest)
		return
	}

	if volumeReq.Level < 0 || volumeReq.Level > 100 {
		app.sendError(w, "Volume must be between 0 and 100", http.StatusBadRequest)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	app.handleDirectVolumeWrite(w, device, volumeReq.Level)
}

// handleDirectVolumeWrite is the single-speaker volume route. It stays
// write-only, as before group volume gained readbacks: no topology gate, no
// readback, no device-list broadcast (the slider is a hot path, and events
// report the result). It does take the per-device volume operation lock, so
// it cannot land between a group or member move's write and its readback on
// the same speaker. It does not take the zone batch lock: a direct write can
// still fall between a zone move's baseline read and its write.
func (app *WebApp) handleDirectVolumeWrite(w http.ResponseWriter, device *webtypes.DeviceConnection, level int) {
	var err error

	device.WithVolumeOperation(func() {
		err = device.Client.SetVolume(level)
	})

	app.sendControlResponse(w, err, fmt.Sprintf("Volume set to %d", level))
}

// handlePresetControl processes preset control requests
func (app *WebApp) handlePresetControl(w http.ResponseWriter, r *http.Request, device *webtypes.DeviceConnection) {
	presetParam := r.URL.Query().Get("id")
	if presetParam == "" {
		app.sendError(w, "Preset ID required", http.StatusBadRequest)
		return
	}

	presetID, err := strconv.Atoi(presetParam)
	if err != nil {
		app.sendError(w, "Invalid preset ID", http.StatusBadRequest)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	err = device.Client.SelectPreset(presetID)
	app.sendControlResponse(w, err, fmt.Sprintf("Selected preset %d", presetID))
}

// handleStorePreset stores the currently playing content as a numbered preset.
func (app *WebApp) handleStorePreset(w http.ResponseWriter, r *http.Request, device *webtypes.DeviceConnection) {
	presetParam := r.URL.Query().Get("id")
	if presetParam == "" {
		app.sendError(w, "Preset ID required", http.StatusBadRequest)
		return
	}

	presetID, err := strconv.Atoi(presetParam)
	if err != nil {
		app.sendError(w, "Invalid preset ID", http.StatusBadRequest)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	err = device.Client.StoreCurrentAsPreset(presetID)
	app.sendControlResponse(w, err, fmt.Sprintf("Stored current as preset %d", presetID))
}

// HandleStorePresetContent stores an explicitly named ContentItem in a preset
// slot, without requiring that content to be playing first.
//
// The speaker's own /storePreset endpoint takes the ContentItem, so naming the
// content is enough — the same path `soundtouch-cli preset store` has always
// used. handleStorePreset above reaches for StoreCurrentAsPreset, which reads
// /now_playing instead, and that is the only reason saving something from a
// browser used to require playing it first (issue 700).
//
// Verified on hardware for the awkward case, a STORED_MUSIC folder: the
// speaker accepted a ContentItem carrying no type attribute at all, and
// recalling the preset played the folder from its first track. The speaker
// then PUT the new preset back to AfterTouch's marge endpoint on its own, so
// the datastore picks it up without this handler writing anything.
func (app *WebApp) HandleStorePresetContent(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	slot, err := strconv.Atoi(chi.URLParam(r, "slot"))
	if err != nil || slot < 1 || slot > 6 {
		app.sendError(w, "Preset slot must be between 1 and 6", http.StatusBadRequest)
		return
	}

	var req struct {
		Source        string `json:"source"`
		Type          string `json:"type"`
		Location      string `json:"location"`
		SourceAccount string `json:"sourceAccount"`
		ItemName      string `json:"itemName"`
		ContainerArt  string `json:"containerArt"`
	}

	if decErr := json.NewDecoder(r.Body).Decode(&req); decErr != nil {
		app.sendError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Source == "" {
		app.sendError(w, "source is required", http.StatusBadRequest)
		return
	}

	if req.Location == "" {
		app.sendError(w, "location is required", http.StatusBadRequest)
		return
	}

	// A preset that names a source this speaker does not have stores fine and
	// fails at play time, which is the failure the editor exists to prevent
	// (issue 754). Refuse before writing, and say what is missing.
	if missing := app.checkPresetSource(device, req.Source, req.SourceAccount); missing != "" {
		app.sendError(w, missing, http.StatusConflict)
		return
	}

	contentItem := &models.ContentItem{
		Source:       req.Source,
		Type:         req.Type,
		Location:     req.Location,
		ItemName:     req.ItemName,
		ContainerArt: req.ContainerArt,
		// A preset the speaker stores for itself is presetable by definition;
		// saying otherwise would have it refuse its own entry on recall.
		IsPresetable: true,
	}

	// Only pass SourceAccount when it's a real credential, not the placeholder
	// value speakers echo back (source name == source account, e.g. "TUNEIN").
	if req.SourceAccount != "" && req.SourceAccount != req.Source {
		contentItem.SourceAccount = req.SourceAccount
	}

	// A library item has no artwork by the time it reaches us: the speaker's
	// /navigate carries none, so a saved folder showed a generic tile even
	// though the same folder playing showed its cover. Ask the media server
	// for it, best effort (see storedMusicArtURL).
	if contentItem.ContainerArt == "" && req.Source == "STORED_MUSIC" {
		contentItem.ContainerArt = app.storedMusicArtURL(r.Context(), device, contentItem.SourceAccount, contentItem.Location)
	}

	// The older playback adapter location carries the service's address, so
	// the preset would stop playing when AfterTouch moves. Store the station
	// the way Play URL does, as a relative Orion location (issue 784).
	if contentItem.Source == models.OrionLocalInternetRadioSource && !models.IsOrionStationLocation(contentItem.Location) {
		if stream, ok := models.StationStreamURL(contentItem.Location); ok {
			contentItem.Location = bmxpkg.BuildOrionLocation(contentItem.ItemName, contentItem.ContainerArt, stream)
		}
	}

	logPlaybackRequest("store-preset", deviceID, contentItem.Source, contentItem.SourceAccount, contentItem.Location, contentItem.ItemName)

	release, valid := app.beginCheckedPresetWrite(w, r, device)
	if !valid {
		return
	}
	defer release()

	err = device.Client.StorePreset(slot, contentItem)
	app.sendControlResponse(w, err, fmt.Sprintf("Stored %s as preset %d", req.Source, slot))
}

// HandleRemovePreset empties a preset slot on the speaker (issue 754).
//
// It is the one editor action that destroys something, and the catalog is what
// makes it safe to offer: the entry stays on the pick list, so an emptied slot
// can be filled again with the same station rather than reconstructed from
// hand-edited XML.
//
// The write goes to the speaker, not to the datastore, for the same reason the
// store path does: the speaker then reports the change to AfterTouch itself,
// which is the path that already exists and the one the preset sharing hangs
// off (issue 495).
func (app *WebApp) HandleRemovePreset(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	slot, err := strconv.Atoi(chi.URLParam(r, "slot"))
	if err != nil || slot < 1 || slot > 6 {
		app.sendError(w, "Preset slot must be between 1 and 6", http.StatusBadRequest)
		return
	}

	log.Printf("[preset] clear device=%q slot=%d", sanitizeLog(deviceID), slot)

	release, valid := app.beginCheckedPresetWrite(w, r, device)
	if !valid {
		return
	}
	defer release()

	err = device.Client.RemovePreset(slot)
	app.sendControlResponse(w, err, fmt.Sprintf("Cleared preset %d", slot))
}

// handleBassControl processes bass control requests
func (app *WebApp) handleBassControl(w http.ResponseWriter, r *http.Request, device *webtypes.DeviceConnection) {
	if r.Method != http.MethodPost {
		app.sendError(w, "POST required for bass control", http.StatusMethodNotAllowed)
		return
	}

	var bassReq webtypes.BassRequest
	if err := json.NewDecoder(r.Body).Decode(&bassReq); err != nil {
		app.sendError(w, "Invalid bass data", http.StatusBadRequest)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	// The speaker's capabilities only narrow the fixed range. When they can't
	// be read, fall back to that range and write, as before they were checked;
	// the failure is not cached, so a later request tries again.
	capabilities, err := device.LoadBassCapabilities()
	switch {
	case errors.Is(err, webtypes.ErrBassCapabilitiesIdentityChanged):
		// An unreadable range is no reason to stop, but another speaker
		// answering at this address is.
		app.sendError(w, "A different speaker now answers at this address. Refresh before retrying.", http.StatusConflict)
		return
	case err != nil:
		log.Printf("[bass] device=%q: cannot read bass capabilities, using the fixed range: %v", sanitizeLog(device.Info().DeviceID), err)

		if bassReq.Level < -9 || bassReq.Level > 9 {
			app.sendError(w, "Bass must be between -9 and 9", http.StatusBadRequest)
			return
		}
	case !capabilities.IsBassSupported():
		app.sendError(w, "Bass control is unavailable on this speaker", http.StatusConflict)
		return
	case !capabilities.ValidateLevel(bassReq.Level):
		app.sendError(w, fmt.Sprintf("Bass must be between %d and %d", capabilities.BassMin, capabilities.BassMax), http.StatusBadRequest)
		return
	}

	err = device.Client.SetBass(bassReq.Level)
	app.sendControlResponse(w, err, fmt.Sprintf("Bass set to %d", bassReq.Level))
}

// balanceControlTimeout caps a balance read-then-write over the WebSocket.
// Generous because it covers two round trips, but bounded: /balance is the one
// endpoint known to block rather than refuse when a speaker is asleep.
const balanceControlTimeout = 12 * time.Second

// handleBalanceControl processes stereo-pair balance requests.
//
// Two things make this unlike the other audio controls:
//
//   - The write goes over the WEBSOCKET. POST /balance hangs rather than
//     refusing, and the app Bose ships on the speaker writes balance only over
//     the socket (GH-699).
//   - The valid range comes from the DEVICE (a SoundTouch 10 pair reports
//     -7..7), so the bound check uses the reading that precedes the write
//     instead of a constant.
//
// Either member of the pair accepts it. A speaker that is not paired reports
// the balance unavailable, which comes back as a 409 rather than a failure.
func (app *WebApp) handleBalanceControl(w http.ResponseWriter, r *http.Request, device *webtypes.DeviceConnection) {
	if r.Method != http.MethodPost {
		app.sendError(w, "POST required for balance control", http.StatusMethodNotAllowed)
		return
	}

	var balanceReq webtypes.BalanceRequest
	if err := json.NewDecoder(r.Body).Decode(&balanceReq); err != nil {
		app.sendError(w, "Invalid balance data", http.StatusBadRequest)
		return
	}

	wsClient := device.CurrentWebSocket()
	if wsClient == nil {
		app.sendError(w, "Balance needs a live WebSocket to the speaker, and none is connected", http.StatusServiceUnavailable)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), balanceControlTimeout)
	defer cancel()

	// Validate against the reading we already hold rather than fetching one
	// per write. The bounds are what validation needs, they do not change
	// while a pair exists, and the status copy is kept current by the
	// connect-time watch, by balanceUpdated and by groupUpdated.
	//
	// Reading first made every balance write two round trips where volume and
	// bass are one, and put the extra hit on /balance — the one endpoint that
	// blocks rather than refusing when a speaker is asleep. A stale cache
	// costs nothing here: the speaker rejects a write it cannot honour, and
	// that error is surfaced.
	current := device.Status().Balance

	if current == nil || !current.Available {
		fetched, err := wsClient.GetBalance(ctx)
		if err != nil {
			app.sendControlResponse(w, err, "")
			return
		}

		current = fetched
	}

	if !current.Available {
		app.sendError(w, "This speaker has no balance; it is not part of a stereo pair", http.StatusConflict)
		return
	}

	if validateErr := current.Validate(balanceReq.Level); validateErr != nil {
		app.sendError(w, validateErr.Error(), http.StatusBadRequest)
		return
	}

	updated, err := wsClient.SetBalanceWithBounds(ctx, balanceReq.Level, current)
	if err != nil {
		app.sendControlResponse(w, err, "")
		return
	}

	// The write echoes the whole balance document, so the status can be
	// refreshed from it directly. Re-reading over HTTP would risk the stale
	// value that endpoint briefly reports after a write.
	app.applyBalanceEvent(device, updated)
	app.sendControlResponse(w, nil, fmt.Sprintf("Balance set to %d", updated.Target))
}

// handleSourceControl processes source control requests. POST with an exact
// {source, account} JSON body is canonical. GET query parameters remain as a
// temporary compatibility surface and are explicitly marked deprecated.
func (app *WebApp) handleSourceControl(w http.ResponseWriter, r *http.Request, device *webtypes.DeviceConnection) {
	var sourceParam, accountParam string

	switch r.Method {
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()

		var sourceReq webtypes.SourceRequest
		if err := decoder.Decode(&sourceReq); err != nil {
			app.sendError(w, "Invalid source data", http.StatusBadRequest)
			return
		}

		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			app.sendError(w, "Invalid source data", http.StatusBadRequest)
			return
		}

		sourceParam = sourceReq.Source
		accountParam = sourceReq.Account
	case http.MethodGet:
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Warning", `299 - "GET source control is deprecated; use POST with a JSON body"`)

		sourceParam = r.URL.Query().Get("name")
		accountParam = r.URL.Query().Get("account")
	default:
		app.sendError(w, "POST required for source control", http.StatusMethodNotAllowed)
		return
	}

	if sourceParam == "" {
		app.sendError(w, "Source name required", http.StatusBadRequest)
		return
	}

	// Forward account verbatim as sourceAccount. Devices with multiple jacks
	// that share source="AUX" (e.g. ST-5 CD/Aux inputs) disambiguate them via
	// distinct sourceAccount values (AUX, AUX1, …).
	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	logPlaybackRequest("source-select", chi.URLParam(r, "id"), sourceParam, accountParam, "", "")

	err := device.Client.SelectSource(sourceParam, accountParam)
	app.sendControlResponse(w, err, fmt.Sprintf("Selected source %s", sourceParam))
}

// sendControlResponse sends a control command response
func (app *WebApp) sendControlResponse(w http.ResponseWriter, err error, successMessage string) {
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	response := webtypes.APIResponse{
		Success: true,
		Data:    map[string]string{"message": successMessage},
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// sendError sends an error response
func (app *WebApp) sendError(w http.ResponseWriter, message string, statusCode int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)

	response := webtypes.APIResponse{
		Success: false,
		Error:   message,
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode error response", http.StatusInternalServerError)
	}
}

// HandleDeviceKey handles sending key commands to devices
func (app *WebApp) HandleDeviceKey(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")
	key := chi.URLParam(r, "key")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	// Safety net: registration already starts the event subscription; this is a no-op while it runs
	if device.CurrentWebSocket() == nil {
		go app.ConnectDeviceWebSocket(deviceID, device)
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	err := device.Client.SendKey(key)
	app.sendControlResponse(w, err, fmt.Sprintf("Sent key command: %s", key))
}

// HandleDirectVolumeControl handles direct volume setting via URL parameter
func (app *WebApp) HandleDirectVolumeControl(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	volumeLevel, err := strconv.Atoi(chi.URLParam(r, "volume"))
	if err != nil || volumeLevel < 0 || volumeLevel > 100 {
		app.sendError(w, "Invalid volume level (0-100)", http.StatusBadRequest)
		return
	}

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	// Safety net: registration already starts the event subscription; this is a no-op while it runs
	if device.CurrentWebSocket() == nil {
		go app.ConnectDeviceWebSocket(deviceID, device)
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	app.handleDirectVolumeWrite(w, device, volumeLevel)
}

// HandleDevicePower handles power toggle commands for devices
func (app *WebApp) HandleDevicePower(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	// Safety net: registration already starts the event subscription; this is a no-op while it runs
	if device.CurrentWebSocket() == nil {
		go app.ConnectDeviceWebSocket(deviceID, device)
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	// Send POWER key command to toggle device power
	err := device.Client.SendKey("POWER")
	app.sendControlResponse(w, err, "Power toggle command sent")
}

// HandleDevicePowerStatus handles lightweight power status check
func (app *WebApp) HandleDevicePowerStatus(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	// Quick power status check by getting now playing
	nowPlaying, err := device.Client.GetNowPlaying()
	if err != nil {
		app.sendControlResponse(w, err, "Failed to get power status")
		return
	}

	isPoweredOn := nowPlaying != nil && nowPlaying.Source != "STANDBY"

	response := webtypes.APIResponse{
		Success: true,
		Data: map[string]interface{}{
			"deviceId":    deviceID,
			"isPoweredOn": isPoweredOn,
			"source":      nowPlaying.Source,
		},
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// BroadcastDeviceList sends updated device list to all connected WebSocket
// clients. Each client is written under only its own connection lock (see
// withConnWrite), so a stalled/backgrounded client can never block this
// call -- including when it runs synchronously from an HTTP handler such as
// HandleDeleteDevice -- from delivering to every other, healthy client.
func (app *WebApp) BroadcastDeviceList() {
	for _, client := range app.globalWebSocketClients() {
		if err := app.withConnWrite(client, func(batch webSocketWriteBatch) error {
			// Capture under this client's writer lock. If an older broadcast was
			// waiting behind a newer one, both now observe current state instead
			// of letting the delayed write regress topology for this browser.
			return batch.writeJSON(client, webtypes.WebSocketMessage{
				Type: "devices",
				Data: app.deviceViewSnapshot(),
			})
		}); err != nil {
			if !errors.Is(err, errConnUnregistered) {
				log.Printf("Failed to send device update to WebSocket client: %v", err)
			}

			app.removeGlobalWebSocketClient(client)
		}
	}
}

// QueueDeviceListBroadcast schedules one device projection without blocking a
// speaker's event read loop on browser I/O. At most one worker runs per app;
// events during a slow write are coalesced into one follow-up snapshot rather
// than expanding into an unbounded queue or set of goroutines.
func (app *WebApp) QueueDeviceListBroadcast() {
	app.deviceBroadcastMu.Lock()

	app.deviceBroadcastPending = true
	if app.deviceBroadcastRunning {
		app.deviceBroadcastMu.Unlock()

		return
	}

	app.deviceBroadcastRunning = true
	app.deviceBroadcastMu.Unlock()

	go app.runDeviceListBroadcasts()
}

func (app *WebApp) runDeviceListBroadcasts() {
	for {
		app.deviceBroadcastMu.Lock()
		if !app.deviceBroadcastPending {
			app.deviceBroadcastRunning = false
			app.deviceBroadcastMu.Unlock()

			return
		}

		app.deviceBroadcastPending = false
		app.deviceBroadcastMu.Unlock()

		app.BroadcastDeviceList()
	}
}

// RequestDeviceResync re-syncs the registry from ExtraDeviceHosts and
// broadcasts the device list, in the background. It returns at once, so an
// HTTP handler that changed the service's device set (a manual add, a
// removal, a discovery sweep) can answer without waiting for the probes of
// offline speakers, which take up to the client timeout each.
//
// Requests are coalesced: at most one pass runs, and every request made
// while it runs is served by exactly one follow-up pass. That follow-up
// starts after the request, so it reads the device set the caller just
// wrote; the last broadcast therefore always reflects the latest change, and
// a burst of changes costs at most two passes instead of a queue of them.
//
// The returned channel is closed once a pass that started after this call has
// finished (tests and callers that need the registry settled can wait on it).
func (app *WebApp) RequestDeviceResync() <-chan struct{} {
	done := make(chan struct{})

	app.deviceResyncMu.Lock()

	app.deviceResyncWaiters = append(app.deviceResyncWaiters, done)
	if app.deviceResyncRunning {
		app.deviceResyncMu.Unlock()

		return done
	}

	app.deviceResyncRunning = true
	app.deviceResyncMu.Unlock()

	go app.runDeviceResyncs()

	return done
}

func (app *WebApp) runDeviceResyncs() {
	for {
		app.deviceResyncMu.Lock()
		if len(app.deviceResyncWaiters) == 0 {
			app.deviceResyncRunning = false
			app.deviceResyncMu.Unlock()

			return
		}

		// Every waiter taken here asked before this pass starts, so this pass
		// serves all of them. Requests arriving from now on wait for the next.
		batch := app.deviceResyncWaiters
		app.deviceResyncWaiters = nil
		app.deviceResyncMu.Unlock()

		app.SeedExtraDevices()
		app.BroadcastDeviceList()

		for _, ch := range batch {
			close(ch)
		}
	}
}

// RemoveAllDevices empties the registry, stopping every device's background
// work. It holds seedMu, so it waits for a seed pass in flight instead of
// racing it; together with SeedAllowed this keeps the registry empty once the
// player is switched off.
func (app *WebApp) RemoveAllDevices() {
	app.seedMu.Lock()
	defer app.seedMu.Unlock()

	for _, entry := range app.DeviceSnapshot() {
		app.RemoveDevice(entry.ID)
	}
}

// BroadcastDiscoveryStatus sends discovery progress updates to all connected WebSocket clients
func (app *WebApp) BroadcastDiscoveryStatus(status string, deviceCount int) {
	discoveryStatus := &webtypes.DiscoveryStatus{
		Status:      status,
		DeviceCount: deviceCount,
	}

	switch status {
	case "starting":
		discoveryStatus.IsDiscovering = true
	case "completed", "failed":
		discoveryStatus.IsDiscovering = false
	}

	_ = app.withDiscoveryStatusWrite(discoveryStatus, func(
		_ webSocketWriteBatch,
		clients []*websocket.Conn,
	) error {
		message := webtypes.WebSocketMessage{
			Type: "discovery_status",
			Data: discoveryStatus,
		}

		for _, client := range clients {
			if err := app.withConnWrite(client, func(batch webSocketWriteBatch) error {
				return batch.writeJSON(client, message)
			}); err != nil {
				if !errors.Is(err, errConnUnregistered) {
					log.Printf("Failed to send discovery status to WebSocket client: %v", err)
				}

				app.removeGlobalWebSocketClient(client)
			}
		}

		return nil
	})
}

// HandleTuneInSearch handles TuneIn search requests, proxying directly to the bmx package.
func (app *WebApp) HandleTuneInSearch(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		app.sendError(w, "query parameter 'q' is required", http.StatusBadRequest)
		return
	}

	resp, err := stations.Search(stations.ProviderTuneIn, query)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: resp}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleTuneInSearchNext returns the next page of TuneIn search results using an opaque cursor.
func (app *WebApp) HandleTuneInSearchNext(w http.ResponseWriter, r *http.Request) {
	cursor := r.URL.Query().Get("cursor")
	if cursor == "" {
		app.sendError(w, "cursor parameter required", http.StatusBadRequest)
		return
	}

	resp, err := stations.SearchNext(stations.ProviderTuneIn, cursor)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: resp}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleTuneInNavigate handles TuneIn browse/navigate requests, proxying directly to the bmx package.
// Supported path suffixes (relative to /api/tunein/navigate):
//   - (empty)                             → top-level browse
//   - /{encodedURI}                       → browse the given TuneIn URI
//   - /sub/{n}/{encodedURI}               → single subsection
//   - /profiles/{encodedURI}              → artist/program profile
func (app *WebApp) HandleTuneInNavigate(w http.ResponseWriter, r *http.Request) {
	wildcard := chi.URLParam(r, "*")

	resp, err := stations.Navigate(stations.ProviderTuneIn, wildcard)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: resp}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// findIPByHwID returns the registry key (IP) for the device whose
// hardware ID matches hwID. Used by zone handlers to bridge between
// the speaker's hwID-keyed zone protocol and our IP-keyed registry.
// Returns "" when no match is found.
func (app *WebApp) findIPByHwID(hwID string) string {
	for _, entry := range app.DeviceSnapshot() {
		if info := entry.Device.Info(); info != nil && info.DeviceID == hwID {
			return entry.ID
		}
	}

	return ""
}

// zoneDeviceEntries keeps the registry entries of the zone's master and
// members, the ones whose cached status the zone view reports.
func zoneDeviceEntries(entries []DeviceEntry, zone *models.ZoneInfo) []DeviceEntry {
	if zone == nil {
		return nil
	}

	inZone := make([]DeviceEntry, 0, len(zone.Members)+1)

	for _, entry := range entries {
		if entry.Device == nil || entry.Device.DeviceInfo == nil {
			continue
		}

		if deviceID := entry.Device.DeviceInfo.DeviceID; deviceID != "" && zone.IsInZone(deviceID) {
			inZone = append(inZone, entry)
		}
	}

	return inZone
}

// HandleGetZone returns zone info for a device, enriched with member
// names and role flags (isMaster / isSlave / isStandalone) computed
// from the perspective of the queried device.
func (app *WebApp) HandleGetZone(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	zoneGeneration := device.BeginZoneRefresh()

	zone, err := device.Client.GetZone()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	currentHwID := ""
	if device.DeviceInfo != nil {
		currentHwID = device.DeviceInfo.DeviceID
	}

	if device.ApplyPolledZone(zoneGeneration, currentHwID, zone) {
		app.BroadcastDeviceList()
	}

	// Member names and connectivity below come from the status cache; bring
	// it up to date for a caller without a WebSocket (issue 766).
	app.refreshStaleDeviceStatuses(zoneDeviceEntries(app.DeviceSnapshot(), zone))

	masterIP := app.findIPByHwID(zone.Master)

	masterName := ""

	if conn, ok := app.GetDevice(masterIP); ok {
		if info := conn.Info(); info != nil {
			masterName = info.Name
		}
	}

	var masterMember *zoneMemberView

	members := make([]zoneMemberView, 0, len(zone.Members))

	projection, projected := projectZoneInfo(zone, captureDeviceProjectionEntries(app.DeviceSnapshot()))
	if projected {
		masterIP = projection.MasterControlID
		for index := range projection.Members {
			member := &projection.Members[index]
			if member.ControlID == projection.MasterControlID {
				master := *member
				masterMember = &master
				masterName = member.Name

				continue
			}

			members = append(members, *member)
		}
	} else {
		for _, m := range zone.Members {
			// SoundTouch masters may include themselves in /getZone. Keep the
			// detail endpoint role-based so the master is not removable.
			if strings.TrimSpace(m.DeviceID) == strings.TrimSpace(zone.Master) {
				continue
			}

			member := zoneMemberView{
				Kind:         "speaker",
				ControlID:    m.IP,
				IP:           m.IP,
				HardwareID:   m.DeviceID,
				DeviceIDs:    []string{m.DeviceID},
				Connectivity: "offline",
				PhysicalMembers: []zonePhysicalMemberView{{
					DeviceID:     m.DeviceID,
					IP:           m.IP,
					Connectivity: "offline",
				}},
			}
			if conn, ok := app.GetDevice(m.IP); ok {
				if conn.DeviceInfo != nil {
					member.Name = conn.DeviceInfo.Name
					member.Model = conn.DeviceInfo.Type
					member.Type = conn.DeviceInfo.Type
				}

				member.Connectivity = string(projectedConnectivity(conn.Status()))
				member.Available = member.Connectivity == "online"
				member.PhysicalMembers[0].Name = member.Name
				member.PhysicalMembers[0].Type = member.Type
				member.PhysicalMembers[0].Available = member.Available
				member.PhysicalMembers[0].Connectivity = member.Connectivity
			}

			members = append(members, member)
		}
	}

	isMaster := zone.Master == currentHwID && zoneHasMultipleDevices(zone)
	isSlave := zone.Master != currentHwID && zone.IsMember(currentHwID)

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{
		Success: true,
		Data: map[string]interface{}{
			"masterIp":     masterIP,
			"masterHwId":   zone.Master,
			"masterName":   masterName,
			"master":       masterMember,
			"members":      members,
			"isMaster":     isMaster,
			"isSlave":      isSlave,
			"isStandalone": !isMaster && !isSlave,
		},
	}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleZoneAdd adds a slave device to the zone where {id} is or
// becomes the master.
func (app *WebApp) HandleZoneAdd(w http.ResponseWriter, r *http.Request) {
	masterIP := chi.URLParam(r, "id")

	slaveIP := chi.URLParam(r, "slaveId")
	if masterIP == slaveIP {
		app.sendError(w, "A device cannot be added to its own zone", http.StatusBadRequest)
		return
	}

	masterConn, ok := app.GetDevice(masterIP)
	if !ok {
		app.sendError(w, "Master device not found", http.StatusNotFound)
		return
	}

	slaveConn, ok := app.GetDevice(slaveIP)
	if !ok {
		app.sendError(w, "Slave device not found", http.StatusNotFound)
		return
	}

	if masterConn.Client == nil || masterConn.DeviceInfo == nil || slaveConn.DeviceInfo == nil {
		app.sendError(w, "Device not ready", http.StatusInternalServerError)
		return
	}

	if masterConn.DeviceInfo.DeviceID == slaveConn.DeviceInfo.DeviceID {
		app.sendError(w, "A device cannot be added to its own zone", http.StatusBadRequest)
		return
	}

	nowPlaying, err := masterConn.Client.GetNowPlaying()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	sources, err := masterConn.Client.GetSources()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if !currentSourceAllowsMultiroom(nowPlaying, sources) {
		app.sendError(w, "Start a multiroom-capable source before grouping speakers", http.StatusConflict)
		return
	}

	masterHwID := masterConn.DeviceInfo.DeviceID
	slaveHwID := slaveConn.DeviceInfo.DeviceID

	zone, err := masterConn.Client.GetZone()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if !zoneControlMaster(zone, masterHwID) {
		app.sendError(w, "Device is not the current zone master", http.StatusConflict)
		return
	}

	var zoneReq *models.ZoneRequest
	if zone.IsStandalone() {
		zoneReq = models.NewZoneRequest(masterHwID)
	} else {
		zoneReq = zone.ToZoneRequest()
	}

	memberIP, err := deviceIPAddress(slaveIP, slaveConn)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusConflict)
		return
	}

	zoneReq.AddMember(slaveHwID, memberIP)

	w.Header().Set("Content-Type", "application/json")
	app.sendControlResponse(w, masterConn.Client.SetZone(zoneReq), "Device added to zone")
}

func currentSourceAllowsMultiroom(nowPlaying *models.NowPlaying, sources *models.Sources) bool {
	if nowPlaying == nil || sources == nil {
		return false
	}

	source := strings.TrimSpace(nowPlaying.Source)
	if source == "" || source == "STANDBY" || source == "INVALID_SOURCE" {
		return false
	}

	for i := range sources.SourceItem {
		item := &sources.SourceItem[i]
		if item.Source == source && item.MultiroomAllowed &&
			(nowPlaying.SourceAccount == "" || item.SourceAccount == nowPlaying.SourceAccount) {
			return true
		}
	}

	return false
}

func zoneControlMaster(zone *models.ZoneInfo, deviceID string) bool {
	if zone == nil || strings.TrimSpace(deviceID) == "" {
		return false
	}

	master := strings.TrimSpace(zone.Master)

	return master == strings.TrimSpace(deviceID) || (master == "" && len(zone.Members) == 0)
}

// HandleZoneRemove removes a slave from the zone.
func (app *WebApp) HandleZoneRemove(w http.ResponseWriter, r *http.Request) {
	masterIP := chi.URLParam(r, "id")
	slaveIP := chi.URLParam(r, "slaveId")

	masterConn, ok := app.GetDevice(masterIP)
	if !ok {
		app.sendError(w, "Master device not found", http.StatusNotFound)
		return
	}

	slaveConn, ok := app.GetDevice(slaveIP)
	if !ok {
		app.sendError(w, "Slave device not found", http.StatusNotFound)
		return
	}

	if masterConn.Client == nil || masterConn.DeviceInfo == nil || slaveConn.DeviceInfo == nil {
		app.sendError(w, "Device not ready", http.StatusInternalServerError)
		return
	}

	masterHwID := masterConn.DeviceInfo.DeviceID
	slaveHwID := slaveConn.DeviceInfo.DeviceID

	zone, err := masterConn.Client.GetZone()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if !zoneControlMaster(zone, masterHwID) || masterHwID == slaveHwID {
		app.sendError(w, "Device is not the current zone master", http.StatusConflict)
		return
	}

	if !zone.IsMember(slaveHwID) {
		app.sendError(w, "Device is not a current zone member", http.StatusConflict)
		return
	}

	// Remove a single member with the dedicated /removeZoneSlave endpoint.
	// Rebuilding the zone via /setZone with the remaining members does not
	// reliably drop a member when the zone has more than one: the speaker only
	// goes standalone when the resulting member set is empty, so removing one of
	// several members appeared to do nothing (#511). /removeZoneSlave targets the
	// specific member.
	memberIP, err := deviceIPAddress(slaveIP, slaveConn)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusConflict)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	app.sendControlResponse(w, masterConn.Client.RemoveZoneSlave(masterHwID, slaveHwID, memberIP), "Device removed from zone")
}

// HandleZoneDissolve dissolves the zone, making all devices standalone.
func (app *WebApp) HandleZoneDissolve(w http.ResponseWriter, r *http.Request) {
	masterIP := chi.URLParam(r, "id")

	masterConn, ok := app.GetDevice(masterIP)
	if !ok {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if masterConn.Client == nil || masterConn.DeviceInfo == nil {
		app.sendError(w, "Device not ready", http.StatusInternalServerError)
		return
	}

	zone, err := masterConn.Client.GetZone()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if !zoneControlMaster(zone, masterConn.DeviceInfo.DeviceID) {
		app.sendError(w, "Device is not the current zone master", http.StatusConflict)
		return
	}

	zoneReq := models.NewZoneRequest(masterConn.DeviceInfo.DeviceID)

	w.Header().Set("Content-Type", "application/json")
	app.sendControlResponse(w, masterConn.Client.SetZone(zoneReq), "Zone dissolved")
}

// HandleZoneLeave removes the calling device from its zone (slave
// perspective). The slave is identified by {id}; the master is
// located by walking the registry for the hwID the slave's zone
// names as Master, then SetZone is issued against that master.
func (app *WebApp) HandleZoneLeave(w http.ResponseWriter, r *http.Request) {
	slaveIP := chi.URLParam(r, "id")

	slaveConn, ok := app.GetDevice(slaveIP)
	if !ok {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if slaveConn.Client == nil || slaveConn.DeviceInfo == nil {
		app.sendError(w, "Device not ready", http.StatusInternalServerError)
		return
	}

	zone, err := slaveConn.Client.GetZone()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if zone == nil || strings.TrimSpace(zone.Master) == "" || zone.Master == slaveConn.DeviceInfo.DeviceID {
		app.sendError(w, "Device is not a current zone member", http.StatusConflict)
		return
	}

	masterIP := app.findIPByHwID(zone.Master)
	if masterIP == "" {
		app.sendError(w, "Zone master not found in device list", http.StatusNotFound)
		return
	}

	masterConn, ok := app.GetDevice(masterIP)
	if !ok || masterConn.Client == nil {
		app.sendError(w, "Master device not available", http.StatusInternalServerError)
		return
	}

	masterZone, err := masterConn.Client.GetZone()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if !zoneControlMaster(masterZone, zone.Master) || !masterZone.IsMember(slaveConn.DeviceInfo.DeviceID) {
		app.sendError(w, "Device is not a member of the current master zone", http.StatusConflict)
		return
	}

	// Drop this slave with the dedicated /removeZoneSlave endpoint sent to the
	// master. Rebuilding the zone via /setZone with the remaining members does
	// not drop a member from a multi-member zone (the master only goes standalone
	// when the resulting set is empty), so leaving a 3+ device zone did nothing
	// (#511). zone.Master is the master's hwID.
	memberIP, err := deviceIPAddress(slaveIP, slaveConn)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusConflict)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	app.sendControlResponse(w,
		masterConn.Client.RemoveZoneSlave(zone.Master, slaveConn.DeviceInfo.DeviceID, memberIP),
		"Left zone")
}

// HandleGetZoneCandidates returns every registered physical device, for the
// "add to zone" picker. Unlike HandleAPIDevices, this deliberately bypasses
// the stereo-pair projection (deviceViewSnapshot): Zone and Group are
// separate, unrelated groupings, and a device that's currently hidden as a
// stereo-pair member (see device_projection.go) must still be an
// independently addressable zone target, exactly as the backend
// HandleZoneAdd/HandleZoneRemove already treat it (both look devices up via
// the raw registry, unaffected by projection).
//
// Deliberately does not exclude the {id} device itself: which candidates to
// exclude (the page's own device, current zone members, ...) is a caller
// concern, not an inherent property of "what devices exist" -- excluding it
// here would make this endpoint silently unusable for any future caller
// that isn't Zone.js's current "add to my own zone" flow.
func (app *WebApp) HandleGetZoneCandidates(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	if _, exists := app.GetDevice(deviceID); !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	type zoneCandidate struct {
		Info *models.DeviceInfo `json:"info,omitempty"`
	}

	candidates := make(map[string]zoneCandidate)

	for _, entry := range app.DeviceSnapshot() {
		if entry.Device == nil {
			continue
		}

		info := entry.Device.Info()
		if info == nil {
			continue
		}

		candidates[entry.ID] = zoneCandidate{Info: info}
	}

	w.Header().Set("Content-Type", "application/json")

	response := webtypes.APIResponse{
		Success: true,
		Data:    candidates,
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleDeviceRecents returns recently played items for a device.
func (app *WebApp) HandleDeviceRecents(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	recents, err := device.Client.GetRecents()
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: recents}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// storedMusicTypeForReplay derives a STORED_MUSIC ContentItem type from the
// speaker-native location. Recents don't store the type, and the speaker
// rejects an empty-type STORED_MUSIC select with INVALID_SOURCE.
//
// An explicit kind suffix is honoured; everything else is a container.
// Measured on a SoundTouch 10 (FW 27.0.6) against two independent media
// servers, plus a third shape from the issue 702 report:
//
//	tracks      "1$0 TRACK", "5:audio5:part13:3171:5 TRACK"
//	containers  "1", "4:cont1:20:0:0:", "22$2935"
//
// Track locations reliably carry the suffix on every server seen; container
// locations never do, and the " DIR" suffix this function's first version
// assumed was not produced by any of them.
//
// The fallback therefore points at "dir", not "track" (issue 702). It used to
// be "track", which silently mis-typed every folder recent: replaying one
// selected a directory as a track, and the failure surfaced at play time
// rather than at write time. The remaining exposure is a server that emits
// track locations without the suffix, which would now be typed as a
// container; none of the three seen does. Keeping the real type instead of
// deriving it would remove the guess altogether, since /navigate reports the
// kind in the item's <type> element and nowSelectionUpdated carries
// type="dir" explicitly.
func storedMusicTypeForReplay(location string) string {
	if fields := strings.Fields(location); len(fields) >= 2 {
		return strings.ToLower(fields[len(fields)-1])
	}

	return "dir"
}

// HandleDevicePlay plays an arbitrary content item on a device. Generic
// counterpart to HandlePlayTuneIn — used by the Recents panel to replay
// items the speaker reports under /recents, regardless of their source.
func (app *WebApp) HandleDevicePlay(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	var req struct {
		Source        string `json:"source"`
		Type          string `json:"type"`
		Location      string `json:"location"`
		SourceAccount string `json:"sourceAccount"`
		ItemName      string `json:"itemName"`
		ContainerArt  string `json:"containerArt"`
		IsPresetable  bool   `json:"isPresetable"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		app.sendError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Location == "" {
		app.sendError(w, "location is required", http.StatusBadRequest)
		return
	}

	// Recents don't carry a contentItemType for STORED_MUSIC, and the speaker
	// rejects an empty-type STORED_MUSIC select with INVALID_SOURCE. The
	// speaker-native location ends with the item kind (e.g. "1$4$2 TRACK"), so
	// derive the type from it when the caller didn't supply one.
	ciType := req.Type
	if ciType == "" && req.Source == "STORED_MUSIC" {
		ciType = storedMusicTypeForReplay(req.Location)
	}

	contentItem := &models.ContentItem{
		Source:       req.Source,
		Type:         ciType,
		Location:     req.Location,
		ItemName:     req.ItemName,
		ContainerArt: req.ContainerArt,
		IsPresetable: req.IsPresetable,
	}
	// Only pass SourceAccount when it's a real credential, not the placeholder
	// value that speakers echo back (source name == source account, e.g. "TUNEIN").
	if req.SourceAccount != "" && req.SourceAccount != req.Source {
		contentItem.SourceAccount = req.SourceAccount
	}

	logPlaybackRequest("device-play", deviceID, contentItem.Source, contentItem.SourceAccount, contentItem.Location, contentItem.ItemName)

	if err := device.Client.SelectContentItem(contentItem); err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{
		Success: true,
		Data:    map[string]string{"message": "Playing " + req.ItemName},
	}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandlePlayURL plays a custom stream URL on a device. The stream is wrapped
// in the relative Orion location format ("/station?data=...") so the
// speaker's BMX module receives JSON instead of raw audio bytes. The speaker
// resolves the location against the Orion baseUrl from its BMX registry, so
// no service URL is needed here, and a preset saved from it (the ★ flow)
// keeps working when AfterTouch changes its address (issue 769).
func (app *WebApp) HandlePlayURL(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	// Older player pages also send "serviceUrl". It is no longer needed (the
	// location is relative) and is ignored, like any other unknown field.
	var req struct {
		URL      string `json:"url"`
		Name     string `json:"name"`
		ImageURL string `json:"imageUrl"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		app.sendError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.URL == "" {
		app.sendError(w, "url is required", http.StatusBadRequest)
		return
	}

	location := bmxpkg.BuildOrionLocation(req.Name, req.ImageURL, req.URL)

	contentItem := &models.ContentItem{
		Source:       "LOCAL_INTERNET_RADIO",
		Type:         "stationurl",
		Location:     location,
		ItemName:     req.Name,
		ContainerArt: req.ImageURL,
		IsPresetable: true,
	}

	logPlaybackRequest("play-url", deviceID, contentItem.Source, contentItem.SourceAccount, contentItem.Location, contentItem.ItemName)

	if err := device.Client.SelectContentItem(contentItem); err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{
		Success: true,
		Data: map[string]string{
			"message":  "Playing " + req.Name,
			"source":   contentItem.Source,
			"location": contentItem.Location,
			"itemName": contentItem.ItemName,
		},
	}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleAPIVersion returns the current version of the application.
func (app *WebApp) HandleAPIVersion(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	versionInfo := map[string]string{
		"version":     app.Version,
		"commit":      app.Commit,
		"date":        app.Date,
		"repo_url":    app.RepoURL,
		"release_url": app.RepoURL + "/releases/tag/" + app.Version,
		"commit_url":  app.RepoURL + "/commit/" + app.Commit,
		"service_url": app.ServiceURL,
	}
	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: versionInfo}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleHealth returns a minimal liveness response.
func (app *WebApp) HandleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": app.Version}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandleRadioBrowserSearch handles RadioBrowser search requests.
func (app *WebApp) HandleRadioBrowserSearch(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		app.sendError(w, "query parameter 'q' is required", http.StatusBadRequest)
		return
	}

	resp, err := stations.Search(stations.ProviderRadioBrowser, query)
	if err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: resp}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandlePlayRadioBrowser plays a RadioBrowser station on a specific device.
func (app *WebApp) HandlePlayRadioBrowser(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")
	if deviceID == "" {
		app.sendError(w, "Device ID required", http.StatusBadRequest)
		return
	}

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, "Device not found", http.StatusNotFound)
		return
	}

	var req struct {
		Location string `json:"location"`
		Name     string `json:"name"`
		// The speaker stores whatever art it is given at select time, and
		// presets/recents read it back from there. Dropping it here is why
		// saved radio stations used to show a placeholder.
		ContainerArt string `json:"containerArt"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		app.sendError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	ci := stations.ResolveContentItem(stations.PlayItem{
		Provider:     stations.ProviderRadioBrowser,
		Location:     req.Location,
		Name:         req.Name,
		ContainerArt: req.ContainerArt,
	})

	logPlaybackRequest("radiobrowser", deviceID, ci.Source, ci.SourceAccount, ci.Location, ci.ItemName)

	if err := device.Client.SelectContentItem(ci); err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: map[string]string{"message": "Playing " + req.Name}}); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

// HandlePlayTuneIn plays a TuneIn content item on a specific device via POST /select.
func (app *WebApp) HandlePlayTuneIn(w http.ResponseWriter, r *http.Request) {
	deviceID := chi.URLParam(r, "id")
	if deviceID == "" {
		app.sendError(w, "Device ID required", http.StatusBadRequest)
		return
	}

	device, exists := app.GetDevice(deviceID)
	if !exists {
		app.sendError(w, fmt.Sprintf("Device '%s' not found", deviceID), http.StatusNotFound)
		return
	}

	var req struct {
		Location     string `json:"location"`
		Name         string `json:"name"`
		Type         string `json:"type"`
		ContainerArt string `json:"containerArt"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		app.sendError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Location == "" {
		app.sendError(w, "location is required", http.StatusBadRequest)
		return
	}

	if device.Client == nil {
		app.sendError(w, "Device client not available", http.StatusInternalServerError)
		return
	}

	ci := stations.ResolveContentItem(stations.PlayItem{
		Provider:     stations.ProviderTuneIn,
		Location:     req.Location,
		Name:         req.Name,
		Type:         req.Type,
		ContainerArt: req.ContainerArt,
	})

	logPlaybackRequest("tunein", deviceID, ci.Source, ci.SourceAccount, ci.Location, ci.ItemName)

	if err := device.Client.SelectContentItem(ci); err != nil {
		app.sendError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if encErr := json.NewEncoder(w).Encode(webtypes.APIResponse{Success: true, Data: map[string]string{"message": "Playing " + req.Name}}); encErr != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}
