// Package webtypes contains type definitions for the SoundTouch web UI.
package webtypes

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/client"
	"github.com/gesellix/bose-soundtouch/pkg/models"
)

// SoundTouchClient defines the interface for SoundTouch client operations
type SoundTouchClient interface {
	Play() error
	Pause() error
	Stop() error
	NextTrack() error
	PrevTrack() error
	SetVolume(level int) error
	SetBass(level int) error
	SelectPreset(id int) error
	SelectSource(source, account string) error
	SendKey(key string) error
	GetDeviceInfo() (*models.DeviceInfo, error)
	GetNowPlaying() (*models.NowPlaying, error)
	GetVolume() (*models.Volume, error)
	GetPresets() (*models.Presets, error)
	GetSources() (*models.Sources, error)
	GetBass() (*models.Bass, error)
	NewWebSocketClient(config interface{}) *client.WebSocketClient
}

// DeviceConnection wraps a SoundTouch client with WebSocket connection.
//
// The Status field is stored behind atomic.Pointer so concurrent
// readers (HTTP handlers, WebSocket broadcasters) never observe a
// torn struct while a writer (UpdateDeviceStatus, WebSocket event
// handlers) is mid-update. Access status through Status / SetStatus
// / UpdateStatus rather than the private field; construct connections
// via NewDeviceConnection to guarantee the status is initialised.
type DeviceConnection struct {
	Client *client.Client
	// WebSocket is retained for source compatibility with callers that build
	// DeviceConnection values directly. Concurrent code must use
	// CurrentWebSocket and SetWebSocket.
	WebSocket *client.WebSocketClient
	// DeviceInfo is the immutable discovery snapshot. Use Info for player-facing
	// output so later nameUpdated events and address updates (UpdateIPAddress)
	// are reflected without racing readers.
	DeviceInfo *models.DeviceInfo
	LastSeen   time.Time

	discoverySource  atomic.Pointer[string]
	hostnameFailures atomic.Int32
	deviceName       atomic.Pointer[string]
	ipAddress        atomic.Pointer[string]
	status           atomic.Pointer[DeviceStatus]

	// epoch stamps every status this connection publishes. See nextStatusEpoch.
	epoch int64

	webSocketMu          sync.RWMutex
	webSocketLoopRunning atomic.Bool

	nameMu  sync.Mutex
	nameGen uint64

	healthMu sync.Mutex

	nextPollGeneration  uint64
	lastPollGeneration  uint64
	httpReachable       bool
	consecutiveFailures int
	speakerEventGen     uint64
	pollEventGen        map[uint64]uint64

	lastTransportGeneration uint64
	eventStreamConnected    bool
	lastDirectSuccess       time.Time
	// balanceRefresh coalesces concurrent balance reads: 0 idle, 1 running,
	// 2 running with another read already requested. A slider drag emits a
	// burst of balanceUpdated frames — four in the same second, measured —
	// and each one used to start its own HTTP read of an endpoint that
	// blocks on a sleeping speaker.
	balanceRefresh atomic.Int32

	// balanceUnavailableLogged remembers that this speaker's balance has
	// already been reported as unavailable, so that line is logged when the
	// state changes rather than on every read. A balance read runs on every
	// balanceUpdated frame and every status poll, so a speaker that reports
	// no usable balance produced one identical line per poll, per speaker,
	// which buried everything else in the log.
	balanceUnavailableLogged atomic.Bool

	// Bass capabilities are stable for this speaker connection. Failed loads
	// are not cached, so a temporary outage does not disable later requests.
	bassCapabilitiesMu         sync.Mutex
	bassCapabilities           *models.BassCapabilities
	bassCapabilitiesRefreshing atomic.Bool

	speakerConnectionKnown     bool
	speakerConnectionConnected bool
	speakerConnectionObserved  time.Time

	// sourcesFailuresMu guards consecutiveSourcesFailures, the count of
	// /sources reads that have failed in a row. See ApplySourcesRead.
	sourcesFailuresMu          sync.Mutex
	consecutiveSourcesFailures int

	// fieldGenMu guards fieldGen, the per-field generation ordering used by
	// BeginFieldPoll/CompleteFieldPoll/ApplyFieldEvent. Each StatusField gets
	// its own (issued, applied) pair so an event or a poll completion for
	// one field can never invalidate a different field's in-flight result --
	// see StatusField's doc comment.
	fieldGenMu sync.Mutex
	fieldGen   [numStatusFields]struct{ issued, applied uint64 }

	volumeFieldMu sync.Mutex
	// orderedFieldMu keeps generation admission and the status store ordered
	// against bass, balance and preset updates, SetStatus, and Close.
	orderedFieldMu    sync.Mutex
	volumeOperationMu sync.Mutex
	groupWriteMu      sync.Mutex
	zoneWriteMu       sync.RWMutex

	// groupMu orders polled /getGroup responses against real-time
	// groupUpdated events. groupGeneration is the highest generation
	// issued (by BeginGroupRefresh or ApplyGroupEvent);
	// groupAppliedGeneration is the highest generation whose result was
	// actually applied. Invalidation keys off completion order via
	// groupAppliedGeneration, not merely "a newer refresh has started" —
	// otherwise a later poll that starts but never applies (e.g. its own
	// GetGroup fails) would still discard an earlier poll's still-arriving
	// successful result.
	groupMu                sync.Mutex
	groupGeneration        uint64
	groupAppliedGeneration uint64
	groupConfirmed         bool

	// zoneMu orders master-authoritative /getZone responses. A routine poll
	// supersedes older reads only after it succeeds; an event refresh reserves
	// an immediate barrier so no pre-event response can cross it.
	zoneMu                sync.Mutex
	zoneGeneration        uint64
	zoneAppliedGeneration uint64
	// zoneConfirmedGeneration distinguishes an event barrier from a completed
	// authoritative read. BeginZoneEventRefresh advances the applied barrier
	// immediately, but volume writes must remain fenced until its readback wins.
	zoneConfirmedGeneration uint64
	zoneConfirmed           bool

	// statusRefreshMu guards the shared status refresh (issue 766): the one
	// round in flight that other callers join instead of starting their own,
	// when the last round ended, and which requests of that round failed, so
	// a failure is logged when it starts and when it ends rather than on
	// every round. See BeginSharedStatusRefresh.
	statusRefreshMu       sync.Mutex
	statusRefreshInFlight chan struct{}
	statusRefreshedAt     time.Time
	statusFailures        string

	// done is closed by Close when the device is removed from the
	// registry, signalling its background goroutines (a status refresh
	// about to start and the WebSocket reconnect loop) to exit. closeOnce
	// keeps Close idempotent.
	done      chan struct{}
	closeOnce sync.Once
}

// DeviceStatus represents the current device state
type DeviceStatus struct {
	NowPlaying             *models.NowPlaying       `json:"nowPlaying,omitempty"`
	Volume                 *models.Volume           `json:"volume,omitempty"`
	Presets                *models.Presets          `json:"presets,omitempty"`
	Sources                *models.Sources          `json:"sources,omitempty"`
	SourcesStale           bool                     `json:"sourcesStale,omitempty"`
	Bass                   *models.Bass             `json:"bass,omitempty"`
	BassCapabilities       *models.BassCapabilities `json:"bassCapabilities,omitempty"`
	Balance                *models.Balance          `json:"balance,omitempty"`
	Group                  *models.Group            `json:"group,omitempty"`
	Zone                   *models.ZoneInfo         `json:"zone,omitempty"`
	Connectivity           Connectivity             `json:"connectivity"`
	HTTPReachable          bool                     `json:"httpReachable"`
	WebSocketConnected     bool                     `json:"webSocketConnected"`
	SpeakerConnectionState *SpeakerConnectionState  `json:"speakerConnectionState,omitempty"`
	IsConnected            bool                     `json:"isConnected"`
	LastActivity           time.Time                `json:"lastActivity"`

	// Epoch identifies the DeviceConnection that produced this status.
	// Revision restarts at 0 for every new connection, so revisions from
	// different epochs are not comparable; a client must compare Epoch first.
	Epoch int64 `json:"epoch"`
	// Revision is a per-connection monotonic counter advanced by every
	// successful UpdateStatus. It lets the browser order a full `devices`
	// snapshot against a `status_update` delta -- without it the two frames
	// carry no sequence at all and a slow snapshot can clobber a newer delta.
	Revision uint64 `json:"revision"`
	// NowPlayingRevision is the FieldNowPlaying generation that last wrote
	// NowPlaying. Revision alone cannot answer "did now-playing actually
	// change?", because an unrelated field's merge advances it too; a source
	// selection waiting for authoritative confirmation needs exactly that
	// distinction.
	NowPlayingRevision uint64 `json:"nowPlayingRevision"`
	// BassRevision identifies accepted bass evidence, including unchanged values.
	BassRevision uint64 `json:"bassRevision"`
	// RecentsRevision invalidates the browser's on-demand /recents read without
	// fetching history during unrelated status polls or caching event payloads.
	RecentsRevision uint64 `json:"recentsRevision"`
}

// Connectivity is the player's aggregate view of HTTP and event-stream
// reachability. Speaker-reported connection state is retained as supporting
// evidence but cannot override a current direct-path success.
type Connectivity string

// Player connectivity states derived from direct and speaker-reported evidence.
const (
	ConnectivityOnline  Connectivity = "online"
	ConnectivityStale   Connectivity = "stale"
	ConnectivityOffline Connectivity = "offline"
)

const (
	offlineFailureThreshold = 2
	offlineGracePeriod      = 60 * time.Second
)

// staleSourcesFailureThreshold is how many /sources reads must fail in a row
// before the player stops offering the inventory. One failed read is not
// evidence the list is wrong, and marking it stale immediately would disable
// every source button on a single transient hiccup. Mirrors
// offlineFailureThreshold's reasoning for connectivity.
const staleSourcesFailureThreshold = 2

// SpeakerConnectionState is the network state reported by the speaker.
//
// Up is the speaker's own boolean for "the link is up". State is the
// transport-qualified name it ships alongside ("NETWORK_WIFI_CONNECTED"), kept
// for display only — it is not a value worth matching on, see
// ApplySpeakerConnectionEvent.
type SpeakerConnectionState struct {
	State  string `json:"state"`
	Up     bool   `json:"up"`
	Signal string `json:"signal,omitempty"`
}

// statusEpochClock hands out strictly increasing epochs, seeded from the wall
// clock so they keep increasing across a service restart too. A plain counter
// would restart at 0 on restart and a plain timestamp could collide for two
// connections created in the same millisecond; both would leave a browser
// unable to tell a newer connection's revision sequence from an older one.
var statusEpochClock atomic.Int64

func nextStatusEpoch() int64 {
	// Milliseconds, not nanoseconds: this value is compared in the browser,
	// where a nanosecond timestamp exceeds Number.MAX_SAFE_INTEGER and would
	// lose precision as a JSON number.
	now := time.Now().UnixMilli()

	for {
		previous := statusEpochClock.Load()

		next := now
		if next <= previous {
			next = previous + 1
		}

		if statusEpochClock.CompareAndSwap(previous, next) {
			return next
		}
	}
}

// StatusField identifies one independently-racing field of DeviceStatus for
// BeginFieldPoll/CompleteFieldPoll/ApplyFieldEvent's generation ordering.
// FieldConnectivity covers IsConnected, which is derived by a poll (from
// whether any of the other fields' fetches succeeded) but set directly by a
// real-time connectionStateUpdated event, so it races the same way the other
// fields do. Group has its own, pre-existing pair-aware ordering
// (groupMu/groupGeneration/groupAppliedGeneration below) and is not part of
// this set.
type StatusField int

// The StatusField values.
const (
	FieldNowPlaying StatusField = iota
	FieldVolume
	FieldPresets
	FieldSources
	FieldBass
	FieldBalance
	FieldConnectivity
	numStatusFields
)

// NewDeviceConnection creates a fully-initialised connection. The
// status starts with IsConnected=false and LastActivity set to now;
// real values arrive via UpdateStatus once the device responds.
func NewDeviceConnection(c *client.Client, info *models.DeviceInfo) *DeviceConnection {
	conn := &DeviceConnection{
		Client:     c,
		DeviceInfo: info,
		LastSeen:   time.Now(),
		done:       make(chan struct{}),
		epoch:      nextStatusEpoch(),
	}
	conn.status.Store(&DeviceStatus{
		Connectivity: ConnectivityOffline,
		IsConnected:  false,
		LastActivity: time.Now(),
		Epoch:        conn.epoch,
	})

	if info != nil {
		conn.storeDeviceName(info.Name)
	}

	return conn
}

func (c *DeviceConnection) storeDeviceName(name string) {
	c.deviceName.Store(&name)
}

// BeginNameRefresh starts a generation for an asynchronous /name request.
func (c *DeviceConnection) BeginNameRefresh() uint64 {
	c.nameMu.Lock()
	defer c.nameMu.Unlock()

	c.nameGen++

	return c.nameGen
}

// ApplyPolledName stores a /name result unless a newer poll or event won.
func (c *DeviceConnection) ApplyPolledName(generation uint64, name string) bool {
	c.nameMu.Lock()
	defer c.nameMu.Unlock()

	if generation != c.nameGen {
		return false
	}

	c.storeDeviceName(name)

	return true
}

// ApplyNameEvent stores a nameUpdated event and invalidates in-flight polls.
func (c *DeviceConnection) ApplyNameEvent(name string) {
	c.nameMu.Lock()
	defer c.nameMu.Unlock()

	c.nameGen++
	c.storeDeviceName(name)
}

// Info returns a read-only metadata snapshot with the latest device name and
// IP address.
func (c *DeviceConnection) Info() *models.DeviceInfo {
	if c.DeviceInfo == nil {
		return nil
	}

	name := c.deviceName.Load()
	renamed := name != nil && *name != c.DeviceInfo.Name

	address := c.ipAddress.Load()
	moved := address != nil && *address != c.DeviceInfo.IPAddress

	if !renamed && !moved {
		return c.DeviceInfo
	}

	info := *c.DeviceInfo
	if renamed {
		info.Name = *name
	}

	if moved {
		info.IPAddress = *address
	}

	return &info
}

// UpdateIPAddress records the numeric address the speaker answers at now, for
// a connection registered under a hostname whose DHCP lease changed. It
// reports whether the address changed.
func (c *DeviceConnection) UpdateIPAddress(address string) bool {
	if c.DeviceInfo == nil || address == "" {
		return false
	}

	previous := c.DeviceInfo.IPAddress
	if old := c.ipAddress.Swap(&address); old != nil {
		previous = *old
	}

	return previous != address
}

// Status returns a snapshot of the current device status. The returned
// pointer is read-only from the caller's perspective and must not be
// mutated. Use UpdateStatus or SetStatus to apply changes. Never returns
// nil for connections built via NewDeviceConnection.
func (c *DeviceConnection) Status() *DeviceStatus {
	return c.status.Load()
}

// Done returns a channel that is closed when the connection is removed
// from the registry. The WebSocket reconnect loop selects on it to stop
// instead of running for the life of the process, and a status refresh
// is not started for a closed connection.
func (c *DeviceConnection) Done() <-chan struct{} {
	return c.done
}

// Close signals the connection's background goroutines to stop and best-
// effort disconnects the WebSocket so a blocked reconnect loop wakes
// promptly. Idempotent; safe to call on a connection that never started
// any goroutine (e.g. a test connection with a nil Client).
func (c *DeviceConnection) Close() {
	c.closeOnce.Do(func() {
		c.orderedFieldMu.Lock()
		close(c.done)
		c.orderedFieldMu.Unlock()

		c.webSocketMu.Lock()
		ws := c.WebSocket
		c.WebSocket = nil
		c.webSocketMu.Unlock()

		if ws != nil {
			_ = ws.Close()
		}
	})
}

// CurrentWebSocket returns the current device event transport, if any.
func (c *DeviceConnection) CurrentWebSocket() *client.WebSocketClient {
	c.webSocketMu.RLock()
	defer c.webSocketMu.RUnlock()

	return c.WebSocket
}

// SetWebSocket publishes a device event transport unless the connection was
// already closed. A transport that loses that race is stopped immediately.
func (c *DeviceConnection) SetWebSocket(ws *client.WebSocketClient) bool {
	c.webSocketMu.Lock()
	select {
	case <-c.done:
		c.webSocketMu.Unlock()

		if ws != nil {
			_ = ws.Close()
		}

		return false
	default:
		c.WebSocket = ws
		c.webSocketMu.Unlock()

		return true
	}
}

// ClearWebSocket clears only the expected transport, preserving a replacement
// that may already have been published under the same device entry.
func (c *DeviceConnection) ClearWebSocket(expected *client.WebSocketClient) bool {
	c.webSocketMu.Lock()
	defer c.webSocketMu.Unlock()

	if c.WebSocket != expected {
		return false
	}

	c.WebSocket = nil

	return true
}

// TryStartWebSocketLoop claims the single event supervisor for this device.
func (c *DeviceConnection) TryStartWebSocketLoop() bool {
	return c.webSocketLoopRunning.CompareAndSwap(false, true)
}

// FinishWebSocketLoop releases event-supervisor ownership.
func (c *DeviceConnection) FinishWebSocketLoop() {
	c.webSocketLoopRunning.Store(false)
}

// SetStatus atomically replaces the entire status. Use sparingly —
// UpdateStatus is the preferred entry point because it preserves
// concurrent changes from other goroutines.
//
// Revision is derived from the currently stored status rather than trusted
// from the caller: a replacement that reset it to the caller's zero value
// would make every browser holding a higher revision reject this device's
// subsequent updates outright. Replacing the whole status also supersedes
// every field, so each StatusField generation is advanced past any poll
// still in flight.
func (c *DeviceConnection) SetStatus(s *DeviceStatus) {
	c.orderedFieldMu.Lock()
	defer c.orderedFieldMu.Unlock()

	nowPlayingGeneration := c.supersedeAllFields()

	for {
		old := c.status.Load()
		next := *s
		next.Epoch = c.epoch
		next.Revision = old.Revision + 1
		next.NowPlayingRevision = nowPlayingGeneration
		next.BassRevision = old.BassRevision

		if c.status.CompareAndSwap(old, &next) {
			return
		}
	}
}

// supersedeAllFields advances every StatusField generation past whatever is
// currently in flight and returns FieldNowPlaying's new generation.
func (c *DeviceConnection) supersedeAllFields() uint64 {
	c.fieldGenMu.Lock()
	defer c.fieldGenMu.Unlock()

	for field := range c.fieldGen {
		c.fieldGen[field].issued++
		c.fieldGen[field].applied = c.fieldGen[field].issued
	}

	return c.fieldGen[FieldNowPlaying].applied
}

// BeginFieldPoll reserves a generation for an asynchronous fetch of field,
// before any network I/O starts. Pass the returned value to CompleteFieldPoll
// once the fetch completes.
func (c *DeviceConnection) BeginFieldPoll(field StatusField) uint64 {
	c.fieldGenMu.Lock()
	defer c.fieldGenMu.Unlock()

	c.fieldGen[field].issued++

	return c.fieldGen[field].issued
}

// InvalidatePresetReads fences a checked write against pre-write reads even
// when the speaker does not send a presetsUpdated notification.
func (c *DeviceConnection) InvalidatePresetReads() {
	c.orderedFieldMu.Lock()
	defer c.orderedFieldMu.Unlock()

	c.fieldGenMu.Lock()
	defer c.fieldGenMu.Unlock()

	c.fieldGen[FieldPresets].issued++
	c.fieldGen[FieldPresets].applied = c.fieldGen[FieldPresets].issued
}

// CompleteFieldPoll applies mut only if generation is strictly newer than
// whatever last actually applied -- poll or event -- for field. A poll for
// one field losing this race never affects any other field: an unrelated
// field's event, or an unrelated field's poll completing first, cannot
// discard this field's fresh, successful data.
func (c *DeviceConnection) CompleteFieldPoll(field StatusField, generation uint64, mut func(*DeviceStatus)) bool {
	if field == FieldBass || field == FieldBalance || field == FieldPresets {
		c.orderedFieldMu.Lock()
		defer c.orderedFieldMu.Unlock()

		select {
		case <-c.Done():
			return false
		default:
		}
	}

	c.fieldGenMu.Lock()

	if generation <= c.fieldGen[field].applied {
		c.fieldGenMu.Unlock()

		return false
	}

	c.fieldGen[field].applied = generation
	c.fieldGenMu.Unlock()

	c.UpdateStatus(func(status *DeviceStatus) {
		mut(status)
		recordFieldRevision(status, field, generation)
	})

	return true
}

// ApplyFieldEvent always applies mut -- a real-time push event is
// authoritative evidence for field -- and invalidates any poll for field
// that began before it, without touching any other field's ordering.
func (c *DeviceConnection) ApplyFieldEvent(field StatusField, mut func(*DeviceStatus)) {
	if field == FieldBass || field == FieldBalance || field == FieldPresets {
		c.orderedFieldMu.Lock()
		defer c.orderedFieldMu.Unlock()

		select {
		case <-c.Done():
			return
		default:
		}
	}

	c.fieldGenMu.Lock()
	c.fieldGen[field].issued++
	generation := c.fieldGen[field].issued
	c.fieldGen[field].applied = generation
	c.fieldGenMu.Unlock()

	c.UpdateStatus(func(status *DeviceStatus) {
		mut(status)
		recordFieldRevision(status, field, generation)
	})
}

// recordFieldRevision publishes the generation that just wrote field, for the
// fields whose ordering a client needs to observe. Source and bass selections
// require fresh evidence for their own field; unrelated merges advance Revision.
func recordFieldRevision(status *DeviceStatus, field StatusField, generation uint64) {
	switch field {
	case FieldNowPlaying:
		status.NowPlayingRevision = generation
	case FieldBass:
		status.BassRevision = generation
	}
}

// ApplySourcesRead records the outcome of one /sources read.
//
// A successful read is merged under the field's generation ordering, so an
// older in-flight read cannot overwrite a newer one, and it always clears the
// stale marker: having just received an inventory from the speaker is the
// strongest evidence available that the list can be acted on.
//
// A failure is deliberately NOT fenced by generation. It carries no inventory
// to order, and gating it on the generation would let a single failed read
// discard a concurrent successful one, disabling every source button until the
// next fully successful poll. Instead failures are counted, and only
// staleSourcesFailureThreshold of them in a row marks the inventory unusable.
func (c *DeviceConnection) ApplySourcesRead(generation uint64, sources *models.Sources, err error) bool {
	c.sourcesFailuresMu.Lock()

	if err == nil {
		c.consecutiveSourcesFailures = 0
	} else {
		c.consecutiveSourcesFailures++
	}

	stale := c.consecutiveSourcesFailures >= staleSourcesFailureThreshold
	c.sourcesFailuresMu.Unlock()

	if err != nil {
		c.UpdateStatus(func(status *DeviceStatus) {
			status.SourcesStale = stale
		})

		return false
	}

	return c.CompleteFieldPoll(FieldSources, generation, func(status *DeviceStatus) {
		status.Sources = sources
		status.SourcesStale = stale
		status.LastActivity = time.Now()
	})
}

// WithVolumeOperation serializes each physical control target's volume write
// and reconciliation across direct, zone, and zone-member requests. It does not
// block status events or topology/registry updates during network I/O.
func (c *DeviceConnection) WithVolumeOperation(operation func()) {
	c.volumeOperationMu.Lock()
	defer c.volumeOperationMu.Unlock()

	operation()
}

// BeginVolumeRefresh reserves the existing per-field generation before an
// asynchronous /volume read. ApplyPolledVolume and ApplyVolumeEvent serialize
// the generation decision with the status merge so an older accepted readback
// cannot store after a newer event.
func (c *DeviceConnection) BeginVolumeRefresh() uint64 {
	return c.BeginFieldPoll(FieldVolume)
}

// ApplyPolledVolume stores an accepted /volume response without disturbing
// unrelated fields.
func (c *DeviceConnection) ApplyPolledVolume(generation uint64, volume *models.Volume) bool {
	return c.completeVolumePoll(generation, func(status *DeviceStatus) {
		status.Volume = volume
		status.LastActivity = time.Now()
	})
}

func (c *DeviceConnection) completeVolumePoll(generation uint64, mut func(*DeviceStatus)) bool {
	c.volumeFieldMu.Lock()
	defer c.volumeFieldMu.Unlock()

	return c.CompleteFieldPoll(FieldVolume, generation, mut)
}

// ApplyVolumeEvent stores authoritative volumeUpdated evidence and fences any
// older volume readback. The volume-only lock closes the reservation-to-store
// gap in the generic field helpers without broadening their concurrency model.
func (c *DeviceConnection) ApplyVolumeEvent(volume *models.Volume, activity time.Time) bool {
	c.volumeFieldMu.Lock()
	defer c.volumeFieldMu.Unlock()

	changed := false

	c.ApplyFieldEvent(FieldVolume, func(status *DeviceStatus) {
		changed = !reflect.DeepEqual(status.Volume, volume)
		status.Volume = volume
		status.LastActivity = activity
	})

	return changed
}

// WithGroupWriteFence guards only local admission and cache merges against
// group completion and event invalidation; callers must not perform I/O here.
func (c *DeviceConnection) WithGroupWriteFence(operation func()) {
	c.groupWriteMu.Lock()
	defer c.groupWriteMu.Unlock()

	operation()
}

// WithZoneWriteFence guards local admission and cache merges against zone
// completion and event barriers; callers must not perform I/O here.
func (c *DeviceConnection) WithZoneWriteFence(operation func()) {
	c.zoneWriteMu.RLock()
	defer c.zoneWriteMu.RUnlock()

	operation()
}

// GroupTopology identifies the last firmware group generation that actually
// completed. Merely starting a routine poll does not revoke confirmed state.
type GroupTopology struct {
	Group *models.Group

	generation uint64
	confirmed  bool
}

// SnapshotGroupTopology captures the last completed group observation.
func (c *DeviceConnection) SnapshotGroupTopology() (GroupTopology, bool) {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	return GroupTopology{
		Group:      c.Status().Group,
		generation: c.groupAppliedGeneration,
		confirmed:  c.groupConfirmed,
	}, c.groupConfirmed
}

// GroupTopologyCurrent reports whether a captured completed generation still
// owns the same firmware topology.
func (c *DeviceConnection) GroupTopologyCurrent(topology GroupTopology) bool {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	return topology.confirmed == c.groupConfirmed &&
		topology.generation == c.groupAppliedGeneration &&
		reflect.DeepEqual(topology.Group, c.Status().Group)
}

// ZoneTopology identifies one completed authoritative zone generation.
type ZoneTopology struct {
	Zone *models.ZoneInfo

	generation uint64
}

// SnapshotZoneTopology captures the last authoritative topology unless a
// zoneUpdated event has reserved a newer barrier whose readback is pending.
func (c *DeviceConnection) SnapshotZoneTopology() (ZoneTopology, bool) {
	c.zoneMu.Lock()
	defer c.zoneMu.Unlock()

	if !c.zoneConfirmed || c.zoneAppliedGeneration != c.zoneConfirmedGeneration {
		return ZoneTopology{}, false
	}

	return ZoneTopology{Zone: c.Status().Zone, generation: c.zoneAppliedGeneration}, true
}

// ZoneTopologyCurrent reports whether a captured zone generation remains
// authoritative and unchanged.
func (c *DeviceConnection) ZoneTopologyCurrent(topology ZoneTopology) bool {
	c.zoneMu.Lock()
	defer c.zoneMu.Unlock()

	return c.zoneConfirmed && c.zoneAppliedGeneration == c.zoneConfirmedGeneration &&
		topology.generation == c.zoneAppliedGeneration &&
		models.SameZone(topology.Zone, c.Status().Zone)
}

// UpdateStatus atomically applies mut to a copy of the current status
// and stores the result. If another goroutine updates the status while
// mut runs, UpdateStatus retries with the newer status — so concurrent
// writers cannot silently lose each other's changes.
//
// The copy mut receives is a shallow value copy of the previous status.
// Nested pointer fields (NowPlaying, Volume, Presets, Sources, Bass, BassCapabilities, Balance,
// Group, Zone)
// share their backing struct with the previous version: callers MUST
// REPLACE these pointers (s.Volume = &models.Volume{...}) rather than
// mutate through them (s.Volume.ActualVolume++ would race with any
// reader still holding the previous snapshot). Production callers
// receive these values fresh from the device API, so this is the
// natural shape.
//
// Every successful store advances Revision exactly once.
func (c *DeviceConnection) UpdateStatus(mut func(*DeviceStatus)) {
	for {
		old := c.status.Load()
		next := *old
		mut(&next)
		next.Epoch = c.epoch
		next.Revision = old.Revision + 1

		if c.status.CompareAndSwap(old, &next) {
			return
		}
	}
}

// BeginSharedStatusRefresh coordinates full status refreshes so a burst of
// callers (the watcher poll, several REST requests at once) costs the
// speaker one round, not one each.
//
// It returns a nil channel when the last round ended less than maxAge ago
// (maxAge <= 0 never counts as fresh): nothing to do. Otherwise it returns a
// channel that is closed when the round ends. lead reports whether the
// caller has to run that round itself and then call EndSharedStatusRefresh;
// when false, a round is already in flight and the caller only waits.
func (c *DeviceConnection) BeginSharedStatusRefresh(
	now time.Time,
	maxAge time.Duration,
) (done <-chan struct{}, lead bool) {
	c.statusRefreshMu.Lock()
	defer c.statusRefreshMu.Unlock()

	if c.statusRefreshInFlight != nil {
		return c.statusRefreshInFlight, false
	}

	if maxAge > 0 && !c.statusRefreshedAt.IsZero() && now.Sub(c.statusRefreshedAt) < maxAge {
		return nil, false
	}

	c.statusRefreshInFlight = make(chan struct{})

	return c.statusRefreshInFlight, true
}

// EndSharedStatusRefresh ends the round a lead BeginSharedStatusRefresh
// started and releases everyone waiting on it.
func (c *DeviceConnection) EndSharedStatusRefresh() {
	c.statusRefreshMu.Lock()
	defer c.statusRefreshMu.Unlock()

	if c.statusRefreshInFlight != nil {
		close(c.statusRefreshInFlight)
		c.statusRefreshInFlight = nil
	}
}

// MarkStatusRefreshed records that a full status round ended at, whether it
// went through BeginSharedStatusRefresh or not. A round that failed counts
// too: the cache is as fresh as the speaker lets it be, and treating it as
// stale would have every REST request retry an unreachable speaker.
func (c *DeviceConnection) MarkStatusRefreshed(at time.Time) {
	c.statusRefreshMu.Lock()
	defer c.statusRefreshMu.Unlock()

	if at.After(c.statusRefreshedAt) {
		c.statusRefreshedAt = at
	}
}

// StatusRefreshedAt returns when the last full status round ended, or the
// zero time before the first one.
func (c *DeviceConnection) StatusRefreshedAt() time.Time {
	c.statusRefreshMu.Lock()
	defer c.statusRefreshMu.Unlock()

	return c.statusRefreshedAt
}

// ObserveStatusFailures records which requests of a status round failed,
// as a canonical description ("" when none did), and reports whether that
// differs from the previous round. It lets the caller log a failure when it
// starts and when it clears, not on every round of a speaker that stays
// offline.
func (c *DeviceConnection) ObserveStatusFailures(failures string) bool {
	c.statusRefreshMu.Lock()
	defer c.statusRefreshMu.Unlock()

	if failures == c.statusFailures {
		return false
	}

	c.statusFailures = failures

	return true
}

// BeginHTTPPoll reserves an ordering generation for a status poll.
func (c *DeviceConnection) BeginHTTPPoll() uint64 {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	c.nextPollGeneration++
	if c.pollEventGen == nil {
		c.pollEventGen = make(map[uint64]uint64)
	}

	c.pollEventGen[c.nextPollGeneration] = c.speakerEventGen

	return c.nextPollGeneration
}

// ApplySpeakerEventAt applies event payload and records a live event stream.
func (c *DeviceConnection) ApplySpeakerEventAt(at time.Time, mut func(*DeviceStatus)) {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	c.speakerEventGen++
	c.markEventStreamActivityLocked(at)
	c.UpdateStatus(func(status *DeviceStatus) {
		if mut != nil {
			mut(status)
		}

		c.applyConnectivityLocked(status, at)
	})
}

// ApplySpeakerConnectionEvent stores speaker-reported diagnostic state. The
// event itself proves the event stream is live.
func (c *DeviceConnection) ApplySpeakerConnectionEvent(state SpeakerConnectionState, at time.Time) {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	c.speakerEventGen++
	c.markEventStreamActivityLocked(at)
	c.speakerConnectionObserved = at

	// Up is the only positive evidence accepted, matching
	// models.ConnectionStateUpdatedEvent.IsConnected — the two must agree,
	// because websocket.go feeds the same event to both.
	//
	// Matching on State used to be the only test here, and it fell to the
	// default branch for every real frame: speakers report
	// "NETWORK_WIFI_CONNECTED", never a bare "CONNECTED" (GH-701). State is
	// now consulted only to tell a confirmed disconnect apart from "we
	// cannot tell" — deliberately with no symmetric CONNECTED case, since
	// reaching it would mean the state string claims a link that up denies.
	switch upper := strings.ToUpper(strings.TrimSpace(state.State)); {
	case state.Up:
		c.speakerConnectionKnown = true
		c.speakerConnectionConnected = true
	case strings.HasSuffix(upper, string(models.ConnectionStateDisconnected)):
		c.speakerConnectionKnown = true
		c.speakerConnectionConnected = false
	default:
		c.speakerConnectionKnown = false
		c.speakerConnectionConnected = false
	}

	c.UpdateStatus(func(status *DeviceStatus) {
		reported := state
		status.SpeakerConnectionState = &reported
		status.LastActivity = at
		c.applyConnectivityLocked(status, at)
	})
}

// BeginBalanceRefresh reports whether the caller should perform a balance
// read. When one is already in flight it records that another is wanted and
// returns false, so a burst of events collapses into at most one extra read.
func (c *DeviceConnection) BeginBalanceRefresh() bool {
	for {
		switch current := c.balanceRefresh.Load(); current {
		case 0:
			if c.balanceRefresh.CompareAndSwap(0, 1) {
				return true
			}
		default:
			if c.balanceRefresh.CompareAndSwap(current, 2) {
				return false
			}
		}
	}
}

// EndBalanceRefresh closes a read and reports whether another was requested
// while it ran, in which case the caller should read once more.
func (c *DeviceConnection) EndBalanceRefresh() bool {
	for {
		switch current := c.balanceRefresh.Load(); current {
		case 2:
			if c.balanceRefresh.CompareAndSwap(2, 1) {
				return true
			}
		default:
			if c.balanceRefresh.CompareAndSwap(current, 0) {
				return false
			}
		}
	}
}

// MarkBalanceUnavailable records that this speaker reports no usable balance,
// and reports whether that is a change — i.e. whether it is worth logging.
func (c *DeviceConnection) MarkBalanceUnavailable() bool {
	return c.balanceUnavailableLogged.CompareAndSwap(false, true)
}

// MarkBalanceAvailable clears the marker, so a speaker that later stops
// reporting a usable balance is logged once more rather than silently.
func (c *DeviceConnection) MarkBalanceAvailable() {
	c.balanceUnavailableLogged.Store(false)
}

// ObserveEventStreamTransport applies an authoritative client transport
// transition. Its generation originates in WebSocketClient, so reordered
// callbacks cannot overwrite a newer transport state.
func (c *DeviceConnection) ObserveEventStreamTransport(
	generation uint64,
	connected bool,
	at time.Time,
) bool {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	if generation <= c.lastTransportGeneration {
		return false
	}

	c.lastTransportGeneration = generation

	c.eventStreamConnected = connected
	if connected {
		c.recordDirectSuccessLocked(at)
	}

	c.UpdateStatus(func(status *DeviceStatus) {
		c.applyConnectivityLocked(status, at)
	})

	return true
}

// ObserveEventStream records a transition when no transport generation is
// available, primarily for non-client callers and deterministic tests.
func (c *DeviceConnection) ObserveEventStream(connected bool, at time.Time) {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	c.eventStreamConnected = connected
	if connected {
		c.recordDirectSuccessLocked(at)
	}

	c.UpdateStatus(func(status *DeviceStatus) {
		c.applyConnectivityLocked(status, at)
	})
}

// MarkEventStreamActivity records an event handled by a field-specific path.
func (c *DeviceConnection) MarkEventStreamActivity(at time.Time) {
	c.ObserveEventStream(true, at)
}

// CompleteHTTPPoll records health and merges payload only if no newer poll or
// speaker event superseded it.
func (c *DeviceConnection) CompleteHTTPPoll(
	generation uint64,
	success bool,
	at time.Time,
	merge func(*DeviceStatus),
) bool {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	pollEventGeneration, knownGeneration := c.pollEventGen[generation]
	delete(c.pollEventGen, generation)

	if generation <= c.lastPollGeneration {
		return false
	}

	c.lastPollGeneration = generation
	for olderGeneration := range c.pollEventGen {
		if olderGeneration < generation {
			delete(c.pollEventGen, olderGeneration)
		}
	}

	if success {
		c.httpReachable = true
		c.consecutiveFailures = 0
		c.recordDirectSuccessLocked(at)
	} else {
		c.httpReachable = false
		c.consecutiveFailures++
	}

	c.UpdateStatus(func(status *DeviceStatus) {
		if merge != nil && knownGeneration && pollEventGeneration == c.speakerEventGen {
			merge(status)
		}

		c.applyConnectivityLocked(status, at)

		if success {
			status.LastActivity = at
		}
	})

	return true
}

func (c *DeviceConnection) markEventStreamActivityLocked(at time.Time) {
	c.eventStreamConnected = true
	c.recordDirectSuccessLocked(at)
}

func (c *DeviceConnection) recordDirectSuccessLocked(at time.Time) {
	if c.lastDirectSuccess.IsZero() || at.After(c.lastDirectSuccess) {
		c.lastDirectSuccess = at
	}
}

func (c *DeviceConnection) applyConnectivityLocked(status *DeviceStatus, at time.Time) {
	connectivity := c.connectivityLocked(at)
	status.Connectivity = connectivity
	status.HTTPReachable = c.httpReachable
	status.WebSocketConnected = c.eventStreamConnected
	status.IsConnected = connectivity != ConnectivityOffline
}

func (c *DeviceConnection) connectivityLocked(at time.Time) Connectivity {
	if c.httpReachable || c.eventStreamConnected {
		return ConnectivityOnline
	}

	if c.speakerConnectionKnown && c.speakerConnectionConnected &&
		withinConnectivityGrace(at, c.speakerConnectionObserved) {
		return ConnectivityStale
	}

	if !c.lastDirectSuccess.IsZero() &&
		(c.consecutiveFailures < offlineFailureThreshold ||
			withinConnectivityGrace(at, c.lastDirectSuccess)) {
		return ConnectivityStale
	}

	return ConnectivityOffline
}

func withinConnectivityGrace(at, success time.Time) bool {
	if success.IsZero() {
		return false
	}

	if at.Before(success) {
		return true
	}

	return at.Sub(success) < offlineGracePeriod
}

// MarkHTTPSuccess records a successful out-of-band request such as /info.
func (c *DeviceConnection) MarkHTTPSuccess(at time.Time) {
	generation := c.BeginHTTPPoll()
	c.CompleteHTTPPoll(generation, true, at, nil)
}

// BeginGroupRefresh starts a new generation for an asynchronous /getGroup
// request. Only the latest started request may later update Group.
func (c *DeviceConnection) BeginGroupRefresh() uint64 {
	c.groupWriteMu.Lock()
	defer c.groupWriteMu.Unlock()

	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	c.groupGeneration++

	return c.groupGeneration
}

// ApplyPolledGroup stores a /getGroup result only if no strictly newer
// result (poll or event) has already applied. Empty groups clear the
// current claim.
func (c *DeviceConnection) ApplyPolledGroup(generation uint64, group *models.Group) bool {
	c.groupWriteMu.Lock()
	defer c.groupWriteMu.Unlock()

	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	if generation <= c.groupAppliedGeneration {
		return false
	}

	c.groupAppliedGeneration = generation
	c.groupConfirmed = true

	return c.replaceGroup(normalizeGroup(group), time.Time{})
}

// GroupGeneration reports the generation of the most recently applied group
// result (poll or event). Callers use this to snapshot a baseline before
// starting an async /getGroup read they only want to apply if nothing else
// has changed group state in the meantime.
func (c *DeviceConnection) GroupGeneration() uint64 {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	return c.groupAppliedGeneration
}

// ApplyPolledGroupIfBaseline stores a /getGroup result only if the applied
// group generation is still exactly baseline, i.e. no poll or event has
// applied since the caller captured that baseline via GroupGeneration. Unlike
// ApplyPolledGroup, a caller here never minted its own generation up front,
// so it cannot rely on "strictly newer" to detect a stale read -- an
// unconditionally-incrementing generation would always look newer than a
// baseline captured earlier, even when the read itself raced a fresher
// event or poll to completion first.
func (c *DeviceConnection) ApplyPolledGroupIfBaseline(baseline uint64, group *models.Group) bool {
	c.groupWriteMu.Lock()
	defer c.groupWriteMu.Unlock()

	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	if c.groupAppliedGeneration != baseline {
		return false
	}

	c.groupGeneration++
	c.groupAppliedGeneration = c.groupGeneration
	c.groupConfirmed = true

	return c.replaceGroup(normalizeGroup(group), time.Time{})
}

// ApplyGroupEvent stores the newest groupUpdated event and invalidates all
// in-flight /getGroup requests, including ones that have not started yet.
// Empty teardown events clear the current claim.
func (c *DeviceConnection) ApplyGroupEvent(group *models.Group, activity time.Time) bool {
	c.groupWriteMu.Lock()
	defer c.groupWriteMu.Unlock()

	c.groupMu.Lock()
	defer c.groupMu.Unlock()

	c.groupGeneration++
	c.groupAppliedGeneration = c.groupGeneration
	c.groupConfirmed = true

	return c.replaceGroup(normalizeGroup(group), activity)
}

func (c *DeviceConnection) replaceGroup(group *models.Group, activity time.Time) bool {
	changed := !models.SameGroup(c.Status().Group, group)
	c.UpdateStatus(func(s *DeviceStatus) {
		s.Group = group
		if !activity.IsZero() {
			s.LastActivity = activity
		}
	})

	return changed
}

func normalizeGroup(group *models.Group) *models.Group {
	if group == nil || group.IsEmpty() {
		return nil
	}

	return group
}

// BeginZoneRefresh starts a routine asynchronous master /getZone request.
// Merely starting it does not invalidate an earlier successful response: this
// request may itself fail before producing authoritative topology.
func (c *DeviceConnection) BeginZoneRefresh() uint64 {
	c.zoneWriteMu.Lock()
	defer c.zoneWriteMu.Unlock()

	c.zoneMu.Lock()
	defer c.zoneMu.Unlock()

	c.zoneGeneration++

	return c.zoneGeneration
}

// BeginZoneEventRefresh reserves a generation for the authoritative read
// triggered by a zoneUpdated event. The event is an ordering barrier even if
// its follow-up HTTP request fails, so every pre-event response is invalidated
// before any asynchronous network I/O begins.
func (c *DeviceConnection) BeginZoneEventRefresh() uint64 {
	c.zoneWriteMu.Lock()
	defer c.zoneWriteMu.Unlock()

	c.zoneMu.Lock()
	defer c.zoneMu.Unlock()

	c.zoneGeneration++
	c.zoneAppliedGeneration = c.zoneGeneration

	return c.zoneGeneration
}

// ApplyPolledZone stores topology only when it was returned by the queried
// master and no newer result or event barrier superseded it. A standalone
// response from the queried master authoritatively clears the cache. A valid
// response that places the queried device under another master also clears
// that device's former-master claim without caching non-authoritative topology.
// Malformed and unrelated responses are ignored.
func (c *DeviceConnection) ApplyPolledZone(
	generation uint64,
	queriedDeviceID string,
	zone *models.ZoneInfo,
) bool {
	c.zoneWriteMu.Lock()
	defer c.zoneWriteMu.Unlock()

	c.zoneMu.Lock()
	defer c.zoneMu.Unlock()

	if generation < c.zoneAppliedGeneration || zone == nil {
		return false
	}

	master := strings.TrimSpace(zone.Master)

	queriedDeviceID = strings.TrimSpace(queriedDeviceID)
	if queriedDeviceID == "" ||
		(master == "" && len(zone.Members) != 0) {
		return false
	}

	if master != "" && master != queriedDeviceID {
		queriedDeviceIsMember := false

		for _, member := range zone.Members {
			if strings.TrimSpace(member.DeviceID) == queriedDeviceID {
				queriedDeviceIsMember = true

				break
			}
		}

		if !queriedDeviceIsMember {
			return false
		}

		c.zoneAppliedGeneration = generation
		c.zoneConfirmedGeneration = generation
		c.zoneConfirmed = true

		return c.replaceZone(nil)
	}

	c.zoneAppliedGeneration = generation
	c.zoneConfirmedGeneration = generation
	c.zoneConfirmed = true

	return c.replaceZone(normalizeZone(zone))
}

func (c *DeviceConnection) replaceZone(zone *models.ZoneInfo) bool {
	if models.SameZone(c.Status().Zone, zone) {
		return false
	}

	c.UpdateStatus(func(status *DeviceStatus) {
		status.Zone = zone
	})

	return true
}

func normalizeZone(zone *models.ZoneInfo) *models.ZoneInfo {
	if zone == nil {
		return nil
	}

	deviceIDs := make(map[string]struct{}, len(zone.Members)+1)
	if master := strings.TrimSpace(zone.Master); master != "" {
		deviceIDs[master] = struct{}{}
	}

	for _, member := range zone.Members {
		if deviceID := strings.TrimSpace(member.DeviceID); deviceID != "" {
			deviceIDs[deviceID] = struct{}{}
		}
	}

	if len(deviceIDs) < 2 {
		return nil
	}

	// Store members in a canonical order, so the cached zone, the projection
	// built from it and the frontend's topology fingerprint do not change when
	// the firmware lists the same members in a different order. Copy first:
	// the caller's response must not be reordered underneath it.
	normalized := *zone
	normalized.Members = slices.Clone(zone.Members)
	slices.SortStableFunc(normalized.Members, func(a, b models.Member) int {
		return strings.Compare(strings.TrimSpace(a.DeviceID), strings.TrimSpace(b.DeviceID))
	})

	return &normalized
}

// APIResponse is a standard JSON response wrapper
type APIResponse struct {
	Success bool        `json:"success"`
	Data    interface{} `json:"data,omitempty"`
	Error   string      `json:"error,omitempty"`
}

// VolumeRequest represents a volume control request
type VolumeRequest struct {
	Level int `json:"level"`
}

// BalanceRequest is a stereo-pair balance control request.
//
// Level is validated against the range the DEVICE reports, not a constant:
// a SoundTouch 10 pair reports -7..7, and the widely-copied ±50 assumption is
// wrong (GH-699).
type BalanceRequest struct {
	Level int `json:"level"`
}

// BassRequest represents a bass control request
type BassRequest struct {
	Level int `json:"level"`
}

// SourceRequest represents an exact source selection request.
type SourceRequest struct {
	Source  string `json:"source"`
	Account string `json:"account"`
}

// WebSocketMessage represents messages sent over WebSocket
type WebSocketMessage struct {
	Type     string      `json:"type"`
	DeviceID string      `json:"deviceId,omitempty"`
	Data     interface{} `json:"data,omitempty"`
}

// DiscoveryStatus represents the status of device discovery
type DiscoveryStatus struct {
	IsDiscovering bool   `json:"isDiscovering"`
	Status        string `json:"status,omitempty"`
	DeviceCount   int    `json:"deviceCount,omitempty"`
}
