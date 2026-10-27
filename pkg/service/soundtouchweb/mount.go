package soundtouchweb

import (
	"context"
	"io/fs"
	"net/http"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/discovery"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// defaultDiscoverTimeout budgets the search phases of one UI-triggered
// discovery: the 10 s SSDP phase plus the service's subnet scan (up to 60 s)
// and the follow-up device re-sync. It is not a hard end-to-end limit: a device
// lookup already in flight when it expires may still finish afterwards, but no
// further device is handled and the UI is told "failed".
const defaultDiscoverTimeout = 90 * time.Second

// MountWeb registers the portable soundtouch-player surface on r: the embedded
// assets (/app/static/*), the control API (/api/control/*), and the SPA
// (/app/*). It is self-contained under /api/control and /app, registering
// nothing outside those subtrees (no /, no /health), so it can be mounted into
// another router (e.g. soundtouch-service) additively. The discovery service
// is reused by POST /api/control/discover for on-demand sweeps; pass the same
// instance used for startup discovery so settings (interface, timeout) stay
// consistent.
func (app *WebApp) MountWeb(r chi.Router, discoveryService *discovery.UnifiedDiscoveryService) {
	// Embedded assets, served under the /app subtree so nothing contends with a
	// host router's own /static (e.g. the Stockholm bridge's root catch-all).
	subFS, _ := fs.Sub(StaticFS, "static")
	r.Get("/app/static/*", http.StripPrefix("/app/static", http.FileServer(http.FS(subFS))).ServeHTTP)

	// Player / control API. Per #451 this is the post-merge canonical shape:
	// device-scoped actions nest under devices/{id}/, so every direct child of
	// /api/control is a literal namespace (version, ws, discover, devices,
	// providers) — no static-vs-param sibling, so routing never depends on
	// chi's static-over-param precedence.
	r.Route("/api/control", func(r chi.Router) {
		r.Get("/version", app.HandleAPIVersion)

		// What this service has seen stored or played, which is what the
		// preset editor picks from (issue 754). Service-wide, not
		// device-scoped: the whole point is that one speaker can be given
		// what another one had.
		r.Get("/catalog", app.HandleCatalog)

		r.Get("/favorites", app.HandleFavorites)
		r.Post("/favorites", app.HandleAddFavorite)
		r.Delete("/favorites/{favoriteID}", app.HandleRemoveFavorite)

		// App-wide event stream: device list, discovery status, per-device
		// status updates. The read/event half of the control surface (the
		// per-device socket lives at devices/{id}/ws).
		r.Get("/ws", app.HandleWebSocket)

		r.Post("/discover", func(w http.ResponseWriter, r *http.Request) {
			app.HandleAPIDiscover(w, r)

			// The client IP resolved by the host's client-IP middleware
			// (X-Forwarded-For only from a trusted proxy), else the socket peer.
			remoteAddr := middleware.GetClientIP(r.Context())
			if remoteAddr == "" {
				remoteAddr = r.RemoteAddr
			}

			// Trigger discovery
			//nolint:contextcheck // Context is created within goroutine
			go func() {
				timeout := app.discoverTimeout
				if timeout <= 0 {
					timeout = defaultDiscoverTimeout
				}

				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()

				// Busy: the active sweep owns the status; publish nothing.
				if !app.DiscoverDevicesFrom(ctx, discoveryService, remoteAddr) {
					return
				}

				if ctx.Err() != nil {
					app.BroadcastDiscoveryStatus("failed", app.DeviceCount())

					return
				}

				app.BroadcastDiscoveryStatus("completed", app.DeviceCount())
				app.BroadcastDeviceList()
			}()
		})

		// One /devices subrouter holds both the list and the /{id} subtree (the
		// issue #285 single-subrouter lesson). Under /{id} every child is a
		// literal action.
		r.Route("/devices", func(r chi.Router) {
			r.Get("/", app.HandleAPIDevices)

			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", app.HandleAPIDevice)
				r.Delete("/", app.HandleDeleteDevice)
				r.Route("/settings", func(r chi.Router) {
					r.Get("/", app.HandleGetDeviceSettings)
					r.Patch("/clock-display", app.HandleSetClockDisplay)
					r.Post("/clock-time", app.HandleSetClockTime)
					r.Patch("/system-timeout", app.HandleSetSystemTimeout)
					r.Patch("/language", app.HandleSetSystemLanguage)
					r.Patch("/sync", app.HandleSetRebroadcastLatencyMode)
					r.Post("/bluetooth/pair", app.HandleEnterBluetoothPairing)
					r.Delete("/bluetooth/pairings", app.HandleClearBluetoothPairings)
					r.Patch("/source-name", app.HandleSetSourceName)
				})
				r.Post("/key/{key}", app.HandleDeviceKey)
				r.Post("/volume/{volume}", app.HandleDirectVolumeControl)
				r.Post("/power", app.HandleDevicePower)
				r.Get("/power-status", app.HandleDevicePowerStatus)
				r.Get("/recents", app.HandleDeviceRecents)
				// Now-playing-only refresh. The player's source-selection
				// readback uses this instead of the full device fetch, which
				// would poll every field to answer one question.
				r.Get("/now-playing", app.HandleDeviceNowPlaying)
				r.Get("/presets", app.HandleDevicePresets)
				// Low-level "play this ContentItem" primitive (not a provider).
				r.Post("/play", app.HandleDevicePlay)
				// Low-level "store this ContentItem in a slot" primitive. The
				// /action/storepreset form stores whatever is playing instead.
				r.Post("/preset/{slot}", app.HandleStorePresetContent)
				// Empty a slot. Safe to offer because the catalog keeps the
				// entry: clearing a slot no longer loses the station.
				r.Delete("/preset/{slot}", app.HandleRemovePreset)

				// What AfterTouch stores for this speaker, and the repair for
				// when that disagrees with what the speaker reports. Separate
				// from preset/{slot} because it addresses the service's own
				// rows, several of which name no slot at all (issue 697).
				// What the other speakers have and this one does not. Not
				// under /library, which is about one kind of source only.
				// Registered as two literal paths rather than a subrouter:
				// a subrouter would move the GET to a trailing slash, and
				// that path is already published.
				r.Get("/sources-elsewhere", app.HandleSourcesElsewhere)
				r.Post("/sources-elsewhere/add", app.HandleAddSourceElsewhere)

				r.Route("/stored-presets", func(r chi.Router) {
					r.Get("/", app.HandleStoredPresets)
					r.Post("/repair", app.HandleRepairStoredPresets)
					// Settle one slot by taking what the speaker has, rather
					// than importing its whole list.
					r.Post("/adopt", app.HandleAdoptSpeakerPreset)
				})
				// Generic key / preset / source / bass actions. Source selection is
				// canonically POSTed as JSON; its GET form remains temporarily for
				// compatibility and marks every response as deprecated.
				r.Get("/action/{action}", app.HandleAPIControl)
				r.Post("/action/{action}", app.HandleAPIControl)
				r.Get("/ws", app.HandleDeviceWebSocket)

				r.Route("/library", func(r chi.Router) {
					r.Get("/servers", app.HandleDeviceLibraryServers)
					r.Post("/servers", app.HandleAddLibraryServer)
					// Ask the speaker to re-read its own account list, then
					// report what it has (issue 580).
					r.Post("/servers/refresh", app.HandleRefreshLibraryServers)
					r.Delete("/servers/{account}", app.HandleRemoveLibraryServer)
					r.Get("/browse", app.HandleLibraryBrowse)
					r.Post("/play", app.HandlePlayLibrary)
				})

				r.Route("/zone", func(r chi.Router) {
					r.Get("/", app.HandleGetZone)
					r.Get("/candidates", app.HandleGetZoneCandidates)
					r.Post("/volume/{volume}", app.HandleZoneVolume)
					r.Post("/member/{memberId}/volume/{volume}", app.HandleZoneMemberVolume)
					r.Post("/add/{slaveId}", app.HandleZoneAdd)
					r.Post("/remove/{slaveId}", app.HandleZoneRemove)
					r.Post("/dissolve", app.HandleZoneDissolve)
					r.Post("/leave", app.HandleZoneLeave)
				})

				r.Route("/stereo-pair", func(r chi.Router) {
					r.Get("/", app.HandleGetStereoPair)
					r.Post("/", app.HandleCreateStereoPair)
					r.Patch("/", app.HandleRenameStereoPair)
					r.Delete("/", app.HandleDissolveStereoPair)
				})

				// Play a result from a content provider on this device.
				// Browsable providers (tunein, radiobrowser) take a catalog item;
				// input providers (url, tts) take the raw input.
				r.Route("/providers", func(r chi.Router) {
					r.Post("/tunein/play", app.HandlePlayTuneIn)
					r.Post("/radiobrowser/play", app.HandlePlayRadioBrowser)
					r.Post("/url/play", app.HandlePlayURL)
					// Proxied to the AfterTouch service's /api/setup/tts/speak.
					r.Post("/tts/play", app.HandleAPISpeakText)
				})
			})
		})

		// Provider browse / search (global, not device-scoped). Only browsable
		// providers (a catalog you search/navigate) appear here; input
		// providers (url, tts) exist solely as a device play above.
		r.Route("/providers", func(r chi.Router) {
			r.Route("/tunein", func(r chi.Router) {
				r.Get("/search", app.HandleTuneInSearch)
				r.Get("/search/next", app.HandleTuneInSearchNext)
				r.Get("/navigate", app.HandleTuneInNavigate)
				r.Get("/navigate/*", app.HandleTuneInNavigate)
			})

			r.Route("/radiobrowser", func(r chi.Router) {
				r.Get("/search", app.HandleRadioBrowserSearch)
			})

			r.Route("/library", func(r chi.Router) {
				r.Get("/servers", app.HandleDiscoverLibraryServers)
			})
		})
	})

	// SPA — served under /app/*. The client navigates via component state
	// rather than the URL, so these entries only ensure deep links and
	// refreshes return index.html instead of 404. Per #451 this keeps the
	// whole web UI under one /app subtree, so folding -web into -service is an
	// additive mount.
	r.Get("/app", app.serveIndex)
	r.Get("/app/devices", app.serveIndex)
	r.Get("/app/device/*", app.serveIndex)
	r.Get("/app/tunein", app.serveIndex)
	r.Get("/app/radiobrowser", app.serveIndex)
	r.Get("/app/playurl", app.serveIndex)
	r.Get("/app/tts", app.serveIndex)
	r.Get("/app/library", app.serveIndex)
}

// Mount is the standalone soundtouch-player entry point: the portable web surface
// (see MountWeb) plus the standalone-only liveness endpoint and a / redirect
// into the app. soundtouch-service does not call this — it mounts MountWeb and
// keeps its own / (landing page) and /health.
func (app *WebApp) Mount(r chi.Router, discoveryService *discovery.UnifiedDiscoveryService) {
	app.MountWeb(r, discoveryService)

	// Health / liveness (standalone only).
	r.Get("/health", app.HandleHealth)

	// Standalone convenience: the bare root jumps into the app.
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app", http.StatusFound)
	})
}

func (app *WebApp) serveIndex(w http.ResponseWriter, _ *http.Request) {
	data, _ := StaticFS.ReadFile("static/index.html")

	w.Header().Set("Content-Type", "text/html")
	_, _ = w.Write(data)
}
