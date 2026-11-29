package soundtouchweb

import (
	"log"
	"net/netip"
	"strings"
	"sync"

	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
)

// retireStaleAliases removes registry entries that claim the same DeviceID as
// conn, which was just registered under host, but no longer answer as that
// speaker. The registry is keyed by the address a speaker was reached at, so a
// DHCP lease change otherwise leaves the old address behind as a dead entry
// next to the new one (issue 726).
//
// Each other claimant is asked for /info again rather than judged by its
// cached connectivity: a speaker that moved a moment ago can still look Stale
// rather than Offline. An entry that answers with the same DeviceID is a live
// alias and is kept unless it is a discovered numeric address shadowing a
// manually configured hostname. A failed alias, or one answering as a different
// speaker, is retired even when it was manually configured.
//
// Retiring only drops the registry entry and stops its goroutines. It must not
// go through RemoveDeviceHook: the service datastore is keyed by DeviceID, so
// the hook would delete the very speaker that just reappeared.
func (app *WebApp) retireStaleAliases(host string, conn *webtypes.DeviceConnection) {
	info := conn.Info()
	if info == nil {
		return
	}

	deviceID := strings.TrimSpace(info.DeviceID)
	if deviceID == "" {
		return
	}

	var candidates []DeviceEntry

	for _, entry := range app.DeviceSnapshot() {
		if entry.ID == host || entry.Device == nil || entry.Device.Client == nil {
			continue
		}

		if other := entry.Device.Info(); other != nil && strings.TrimSpace(other.DeviceID) == deviceID {
			candidates = append(candidates, entry)
		}
	}

	if len(candidates) == 0 {
		return
	}

	// Probe concurrently: a dead address costs up to the client timeout.
	stale := make([]bool, len(candidates))

	var wg sync.WaitGroup

	for i, entry := range candidates {
		wg.Add(1)

		go func() {
			defer wg.Done()

			live, err := entry.Device.Client.GetDeviceInfo()

			stale[i] = err != nil || live == nil || strings.TrimSpace(live.DeviceID) != deviceID
			if !stale[i] {
				entry.Device.ResetHostnameFailures()
			}
		}()
	}

	wg.Wait()

	retired := false
	current := DeviceEntry{ID: host, Device: conn}

	for i, entry := range candidates {
		alias, survivor := entry, current
		if !stale[i] && prefersDeviceHostname(entry, current) {
			alias, survivor = current, entry
		}

		if app.retireDeviceAlias(alias, survivor, stale[i]) {
			log.Printf("Retired %s: device %s is available at %s",
				sanitizeLog(alias.ID), sanitizeLog(deviceID), sanitizeLog(survivor.ID))

			retired = true
		}
	}

	if retired {
		app.BroadcastDeviceList()
	}
}

// hostnameFailureThreshold is how many discovery sweeps in a row a manually
// configured hostname may fail to answer before a discovered numeric address
// of the same speaker is registered next to it (and then replaces it, see
// retireStaleAliases). A single failed .local lookup or /info timeout must not
// undo the user's choice.
const hostnameFailureThreshold = 3

// yieldsToConfiguredHostname reports whether candidate, a discovered address
// that answered /info but is not registered yet, must stay unregistered
// because a manually configured hostname already holds the same speaker.
//
// Deciding this before AddDevice keeps a sweep from registering the address
// only for retireStaleAliases to retire it again: without it every sweep built
// a client, broadcast the device list, logged a retirement and briefly showed
// two entries with one DeviceID.
//
// The hostname is asked for /info: its cached connectivity is only refreshed
// while a browser watches. A hostname that answers as another speaker is not
// a transient failure and does not hold the address back.
func (app *WebApp) yieldsToConfiguredHostname(candidate DeviceEntry) bool {
	info := candidate.Device.Info()
	if info == nil {
		return false
	}

	deviceID := strings.TrimSpace(info.DeviceID)
	if deviceID == "" {
		return false
	}

	yield := false
	moved := false

	defer func() {
		if moved {
			app.BroadcastDeviceList()
		}
	}()

	for _, entry := range app.DeviceSnapshot() {
		if entry.Device == nil || entry.Device.Client == nil || !prefersDeviceHostname(entry, candidate) {
			continue
		}

		if other := entry.Device.Info(); other == nil || strings.TrimSpace(other.DeviceID) != deviceID {
			continue
		}

		live, err := entry.Device.Client.GetDeviceInfo()

		switch {
		case err == nil && live != nil && strings.TrimSpace(live.DeviceID) == deviceID:
			entry.Device.ResetHostnameFailures()

			// The hostname entry's address dates from its registration. After a
			// DHCP change the discovered entry carries the new one, and stereo
			// pairing and zones name the speaker by it (deviceIPAddress).
			if entry.Device.UpdateIPAddress(info.IPAddress) {
				log.Printf("Device %s at %s now has address %s",
					sanitizeLog(deviceID), sanitizeLog(entry.ID), sanitizeLog(info.IPAddress))

				moved = true
			}

			yield = true
		case err == nil && live != nil:
			// The name now leads to another speaker; retireStaleAliases
			// retires it once candidate is registered.
		default:
			failures := entry.Device.RecordHostnameFailure()
			if failures < hostnameFailureThreshold {
				log.Printf("Keeping %s for device %s over discovered %s: no answer in %d of %d sweeps: %v",
					sanitizeLog(entry.ID), sanitizeLog(deviceID), sanitizeLog(candidate.ID),
					failures, hostnameFailureThreshold, err)

				yield = true
			}
		}
	}

	return yield
}

func (app *WebApp) promoteManualDevice(host, source string) {
	if source != "manual" {
		return
	}

	app.devicesMu.Lock()
	conn := app.devices[host]

	promoted := false
	if conn != nil {
		promoted = conn.RecordDiscoverySource(source)
	}
	app.devicesMu.Unlock()

	if conn == nil || conn.Client == nil || conn.Info() == nil {
		return
	}

	// The source is recorded before the probe below. Without the registry
	// check, a hostname that did not answer the one probe of its promotion
	// would leave the discovered address registered until a restart.
	if !promoted && !app.shadowsDiscoveredAlias(host, conn) {
		return
	}

	// The fast path reused a cached connection. Confirm that the hostname
	// still answers as this speaker before retiring a working IP alias.
	live, err := conn.Client.GetDeviceInfo()
	if err != nil || live == nil || strings.TrimSpace(live.DeviceID) != strings.TrimSpace(conn.Info().DeviceID) {
		return
	}

	app.retireStaleAliases(host, conn)
}

// shadowsDiscoveredAlias reports whether a discovered numeric address with
// conn's DeviceID is registered next to host, one that reconciliation would
// retire in favour of host. It only reads the registry.
func (app *WebApp) shadowsDiscoveredAlias(host string, conn *webtypes.DeviceConnection) bool {
	deviceID := strings.TrimSpace(conn.Info().DeviceID)
	if deviceID == "" {
		return false
	}

	self := DeviceEntry{ID: host, Device: conn}

	for _, entry := range app.DeviceSnapshot() {
		if entry.ID == host || entry.Device == nil || !prefersDeviceHostname(self, entry) {
			continue
		}

		if other := entry.Device.Info(); other != nil && strings.TrimSpace(other.DeviceID) == deviceID {
			return true
		}
	}

	return false
}

func prefersDeviceHostname(preferred, other DeviceEntry) bool {
	return preferred.Device.DiscoverySource() == "manual" &&
		other.Device.DiscoverySource() == "discovered" &&
		!isNumericDeviceHost(preferred.ID) && isNumericDeviceHost(other.ID)
}

func isNumericDeviceHost(host string) bool {
	_, err := netip.ParseAddr(strings.Trim(hostOnly(host), "[]"))

	return err == nil
}

// The alias must still be registered, so a replacement under the same key is
// never removed. A stale alias goes regardless of survivor: it no longer
// answers as this speaker, and survivor may itself have been retired earlier
// in the same loop. A live alias goes only while survivor is registered, so
// concurrent reconciliation cannot retire both addresses of one speaker.
// Recheck preference while holding devicesMu so a concurrent manual promotion
// cannot lose an explicitly configured numeric address.
func (app *WebApp) retireDeviceAlias(alias, survivor DeviceEntry, stale bool) bool {
	release := app.beginDeviceSettingsOperation(alias.Device)
	defer release()

	app.devicesMu.Lock()

	remove := app.devices[alias.ID] == alias.Device &&
		(stale || app.devices[survivor.ID] == survivor.Device && prefersDeviceHostname(survivor, alias))
	if remove {
		delete(app.devices, alias.ID)
	}
	app.devicesMu.Unlock()

	if remove {
		alias.Device.Close()
	}

	return remove
}
