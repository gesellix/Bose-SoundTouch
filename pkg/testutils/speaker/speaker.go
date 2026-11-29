// Package speaker is a stateful mock of a SoundTouch speaker for the .http
// integration suite (cmd/mock-speaker, run by `make test-http-client`).
//
// It covers only what the service needs to pair a speaker with an account
// (POST /api/setup/pair-account/{deviceId}) and what the speaker itself does
// right after that, as observed on an ST10 with firmware 27.0.6 (hardware
// session 2026-11-29, PR 843):
//
//  1. POST /setMargeAccount stores the new account and answers with /info.
//  2. Immediately afterwards, asynchronously, the speaker registers with the
//     new account (POST /streaming/account/{account}/device, carrying only
//     ID, name and MAC) and fetches GET /streaming/account/{account}/full.
//  3. It applies the presets that /full embeds for its own device: the last
//     list wins, so an empty list empties the speaker's buttons.
//
// The speaker's own GET /presets therefore shows whether the service handed
// it the right list. GET /mock/state is test-only: it reports the outcome of
// the last pairing sequence and can wait for one still in flight, since the
// sequence runs after /setMargeAccount has answered.
//
// The mock is meant to grow. Whenever a hardware session pins down how a
// speaker behaves, add that behaviour here together with an .http test, so
// the suite stays a high-level reference of speaker behaviour rather than of
// what the service hopes speakers do. Candidates observed so far (ST10, FW
// 27.0.6, 2026-11-29): storing content that another preset already holds
// moves it (the other slot empties, and the speaker DELETEs and PUTs the
// slots to Marge about a second later); every preset change is followed by
// a presetsUpdated event carrying the full list; a STORED_MUSIC preset
// stored with type="track" reads back unchanged. Keep each addition small
// and note the model, firmware and date it was observed on.
package speaker

import (
	"bytes"
	"context"
	_ "embed" // embeds the default preset fixture
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/constants"
)

// DefaultPresetsXML is the speaker's initial preset list unless Config.Presets
// says otherwise: two TuneIn stations, in the speaker's own /presets format.
//
//go:embed testdata/presets.xml
var DefaultPresetsXML []byte

// DefaultFirmware is the firmware version /info reports (ST10, 27.0.6).
const DefaultFirmware = "27.0.6.46330.5043500 epdbuild.trunk.hepdswbld04.2022-08-04T11:20:29"

// streamingContentType is what the speaker sends to and accepts from marge.
const streamingContentType = "application/vnd.bose.streaming-v1.2+xml"

// userAgent is the firmware's marge client.
const userAgent = "Bose_Lisa/27.0.6"

// waitTimeout bounds GET /mock/state?wait=1.
const waitTimeout = 10 * time.Second

// Config describes the speaker. DeviceID, MargeURL and IPAddress are required.
type Config struct {
	// DeviceID is the speaker's ID, which is also its MAC address.
	DeviceID string
	// Name is the speaker's name. Defaults to "SoundTouch 10".
	Name string
	// Type is the product type /info reports. Defaults to "SoundTouch 10".
	Type string
	// AccountID is the account the speaker starts paired with; empty means
	// unpaired.
	AccountID string
	// MargeURL is the base URL of the service the speaker talks to, as
	// configured on a migrated speaker (e.g. http://soundtouch-service:8000).
	MargeURL string
	// IPAddress is the address /info reports in networkInfo.
	IPAddress string
	// SerialNumber and ProductSerialNumber fill the /info components.
	SerialNumber        string
	ProductSerialNumber string
	// Presets is the initial preset list. Nil means DefaultPresetsXML.
	Presets []models.Preset
	// HTTPClient is used for the calls to MargeURL. Nil means a client with
	// a 10 second timeout.
	HTTPClient *http.Client
}

// PairingStatus is the outcome of one pairing sequence.
type PairingStatus struct {
	// Account is the account the speaker was paired with.
	Account string `json:"account"`
	// InProgress is true until the register-then-/full sequence finished.
	InProgress bool `json:"in_progress"`
	// RegisterStatus is the HTTP status of the registration POST.
	RegisterStatus int `json:"register_status"`
	// FullStatus is the HTTP status of the GET /full.
	FullStatus int `json:"full_status"`
	// DeviceListed reports whether /full listed this speaker.
	DeviceListed bool `json:"device_listed"`
	// PresetsApplied is the number of presets taken over from /full.
	PresetsApplied int `json:"presets_applied"`
	// Error describes why the sequence stopped early.
	Error string `json:"error,omitempty"`
}

// State is the body of GET /mock/state.
type State struct {
	DeviceID  string `json:"device_id"`
	AccountID string `json:"account_id"`
	Presets   int    `json:"presets"`
	// Pairings counts completed pairing sequences since start or reset.
	Pairings int            `json:"pairings"`
	Pairing  *PairingStatus `json:"pairing,omitempty"`
}

// Speaker is the mock. Create it with New and serve Handler().
type Speaker struct {
	cfg            Config
	initialPresets []models.Preset

	mu       sync.Mutex
	account  string
	presets  []models.Preset
	pairing  *PairingStatus
	pairings int
	// done is closed when the pairing sequence in flight finishes; nil
	// when none is running.
	done chan struct{}
}

// New validates cfg and returns a speaker in its initial state.
func New(cfg Config) (*Speaker, error) {
	if cfg.DeviceID == "" {
		return nil, errors.New("speaker: DeviceID is required")
	}

	if cfg.MargeURL == "" {
		return nil, errors.New("speaker: MargeURL is required")
	}

	if cfg.IPAddress == "" {
		return nil, errors.New("speaker: IPAddress is required")
	}

	if cfg.Name == "" {
		cfg.Name = "SoundTouch 10"
	}

	if cfg.Type == "" {
		cfg.Type = "SoundTouch 10"
	}

	cfg.MargeURL = strings.TrimRight(cfg.MargeURL, "/")

	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}

	initial := cfg.Presets
	if initial == nil {
		parsed, err := ParsePresets(DefaultPresetsXML)
		if err != nil {
			return nil, fmt.Errorf("speaker: default presets: %w", err)
		}

		initial = parsed
	}

	s := &Speaker{cfg: cfg, initialPresets: clonePresets(initial)}
	s.resetLocked()

	return s, nil
}

// ParsePresets reads a preset list in the speaker's /presets format.
func ParsePresets(data []byte) ([]models.Preset, error) {
	var ps models.Presets
	if err := xml.Unmarshal(data, &ps); err != nil {
		return nil, err
	}

	if ps.Preset == nil {
		return []models.Preset{}, nil
	}

	return ps.Preset, nil
}

// Handler returns the speaker's :8090 API plus the test-only /mock routes.
func (s *Speaker) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /info", s.handleInfo)
	mux.HandleFunc("GET /presets", s.handlePresets)
	mux.HandleFunc("GET /recents", serveXML(`<recents />`))
	mux.HandleFunc("GET /sources", s.handleSources)
	mux.HandleFunc("GET /supportedURLs", s.handleSupportedURLs)
	mux.HandleFunc("POST /setMargeAccount", s.handleSetMargeAccount)

	// Static answers for the status poll the embedded player starts once
	// the service knows the speaker; pairing does not use them.
	id := escapeText(s.cfg.DeviceID)
	mux.HandleFunc("GET /now_playing", serveXML(`<nowPlaying deviceID="`+id+`" source="STANDBY"><ContentItem source="STANDBY" isPresetable="false" /></nowPlaying>`))
	mux.HandleFunc("GET /name", serveXML(`<name>`+escapeText(s.cfg.Name)+`</name>`))
	mux.HandleFunc("GET /volume", serveXML(`<volume deviceID="`+id+`"><targetvolume>20</targetvolume><actualvolume>20</actualvolume><muteenabled>false</muteenabled></volume>`))
	mux.HandleFunc("GET /bass", serveXML(`<bass deviceID="`+id+`"><targetbass>0</targetbass><actualbass>0</actualbass></bass>`))
	mux.HandleFunc("GET /bassCapabilities", serveXML(`<bassCapabilities deviceID="`+id+`"><bassAvailable>true</bassAvailable><bassMin>-9</bassMin><bassMax>0</bassMax><bassDefault>0</bassDefault></bassCapabilities>`))
	mux.HandleFunc("GET /balance", serveXML(`<balance deviceID="`+id+`"><balanceAvailable>false</balanceAvailable><balanceMin>0</balanceMin><balanceMax>0</balanceMax><balanceDefault>0</balanceDefault><targetBalance>0</targetBalance><actualBalance>0</actualBalance></balance>`))
	mux.HandleFunc("GET /getZone", serveXML(`<zone />`))
	mux.HandleFunc("GET /getGroup", serveXML(`<group />`))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /mock/state", s.handleState)
	mux.HandleFunc("POST /mock/reset", s.handleReset)

	return logRequests(mux)
}

// Account returns the account the speaker is paired with.
func (s *Speaker) Account() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.account
}

// Presets returns a copy of the speaker's current preset list.
func (s *Speaker) Presets() []models.Preset {
	s.mu.Lock()
	defer s.mu.Unlock()

	return clonePresets(s.presets)
}

// State returns the speaker's state, waiting up to timeout for a pairing
// sequence in flight when timeout is positive.
func (s *Speaker) State(timeout time.Duration) State {
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()

	if done != nil && timeout > 0 {
		select {
		case <-done:
		case <-time.After(timeout):
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	st := State{
		DeviceID:  s.cfg.DeviceID,
		AccountID: s.account,
		Presets:   len(s.presets),
		Pairings:  s.pairings,
	}

	if s.pairing != nil {
		p := *s.pairing
		st.Pairing = &p
	}

	return st
}

// Reset restores the initial account and presets and forgets past pairings.
func (s *Speaker) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.resetLocked()
}

func (s *Speaker) resetLocked() {
	s.account = s.cfg.AccountID
	s.presets = clonePresets(s.initialPresets)
	s.pairing = nil
	s.pairings = 0
	// A sequence still in flight no longer records its outcome.
	s.done = nil
}

// infoXML is the subset of the speaker's /info the service reads.
type infoXML struct {
	XMLName          xml.Name           `xml:"info"`
	DeviceID         string             `xml:"deviceID,attr"`
	Name             string             `xml:"name"`
	Type             string             `xml:"type"`
	MargeAccountUUID string             `xml:"margeAccountUUID"`
	Components       []infoComponentXML `xml:"components>component"`
	MargeURL         string             `xml:"margeURL"`
	NetworkInfo      []networkInfoXML   `xml:"networkInfo"`
	ModuleType       string             `xml:"moduleType"`
	Variant          string             `xml:"variant"`
	VariantMode      string             `xml:"variantMode"`
	CountryCode      string             `xml:"countryCode"`
	RegionCode       string             `xml:"regionCode"`
}

type infoComponentXML struct {
	Category        string `xml:"componentCategory"`
	SoftwareVersion string `xml:"softwareVersion,omitempty"`
	SerialNumber    string `xml:"serialNumber,omitempty"`
}

type networkInfoXML struct {
	Type       string `xml:"type,attr"`
	MacAddress string `xml:"macAddress"`
	IPAddress  string `xml:"ipAddress"`
}

func (s *Speaker) infoBody() []byte {
	s.mu.Lock()
	account := s.account
	s.mu.Unlock()

	info := infoXML{
		DeviceID:         s.cfg.DeviceID,
		Name:             s.cfg.Name,
		Type:             s.cfg.Type,
		MargeAccountUUID: account,
		Components: []infoComponentXML{
			{Category: "SCM", SoftwareVersion: DefaultFirmware, SerialNumber: s.cfg.SerialNumber},
			{Category: "PackagedProduct", SoftwareVersion: DefaultFirmware, SerialNumber: s.cfg.ProductSerialNumber},
		},
		MargeURL: s.cfg.MargeURL,
		NetworkInfo: []networkInfoXML{
			{Type: "SCM", MacAddress: s.cfg.DeviceID, IPAddress: s.cfg.IPAddress},
			{Type: "SMSC", MacAddress: s.cfg.DeviceID, IPAddress: s.cfg.IPAddress},
		},
		ModuleType:  "sm2",
		Variant:     "rhino",
		VariantMode: "normal",
		CountryCode: "GB",
		RegionCode:  "GB",
	}

	return marshalXML(info)
}

func (s *Speaker) handleInfo(w http.ResponseWriter, _ *http.Request) {
	writeXML(w, s.infoBody())
}

func (s *Speaker) handlePresets(w http.ResponseWriter, _ *http.Request) {
	writeXML(w, marshalXML(models.Presets{Preset: s.Presets()}))
}

func (s *Speaker) handleSources(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer

	b.WriteString(`<sources deviceID="`)
	_ = xml.EscapeText(&b, []byte(s.cfg.DeviceID))
	b.WriteString(`">`)
	b.WriteString(`<sourceItem source="AUX" sourceAccount="AUX" status="READY" isLocal="true" multiroomallowed="true">AUX IN</sourceItem>`)
	b.WriteString(`<sourceItem source="TUNEIN" status="READY" isLocal="false" multiroomallowed="true" />`)
	b.WriteString(`<sourceItem source="LOCAL_INTERNET_RADIO" status="READY" isLocal="false" multiroomallowed="true" />`)
	b.WriteString(`</sources>`)

	serveXML(b.String())(w, r)
}

func (s *Speaker) handleSupportedURLs(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer

	b.WriteString(`<supportedURLs deviceID="`)
	_ = xml.EscapeText(&b, []byte(s.cfg.DeviceID))
	b.WriteString(`">`)

	for _, u := range []string{
		"/info", "/presets", "/recents", "/sources", "/supportedURLs", "/setMargeAccount",
		"/now_playing", "/name", "/volume", "/bass", "/bassCapabilities", "/balance", "/getZone", "/getGroup",
	} {
		b.WriteString(`<URL location="` + u + `" />`)
	}

	b.WriteString(`</supportedURLs>`)

	serveXML(b.String())(w, r)
}

// pairDeviceWithAccount is the body of POST /setMargeAccount.
type pairDeviceWithAccount struct {
	XMLName       xml.Name `xml:"PairDeviceWithAccount"`
	AccountID     string   `xml:"accountId"`
	UserAuthToken string   `xml:"userAuthToken"`
}

func (s *Speaker) handleSetMargeAccount(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	var req pairDeviceWithAccount
	if err := xml.Unmarshal(body, &req); err != nil || strings.TrimSpace(req.AccountID) == "" {
		http.Error(w, "expected <PairDeviceWithAccount> with an <accountId>", http.StatusBadRequest)
		return
	}

	account := strings.TrimSpace(req.AccountID)
	done := s.beginPairing(account)

	// Like the speaker: answer with /info, then start the sequence.
	writeXML(w, s.infoBody())

	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	ctx := context.WithoutCancel(r.Context())

	go s.runPairingSequence(ctx, account, done)
}

// beginPairing stores the new account and marks a pairing sequence as running.
func (s *Speaker) beginPairing(account string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.account = account
	s.pairing = &PairingStatus{Account: account, InProgress: true}
	s.done = make(chan struct{})

	return s.done
}

// runPairingSequence is what the speaker does right after setMargeAccount:
// register with the account, read its /full, apply the presets listed for
// this speaker.
func (s *Speaker) runPairingSequence(ctx context.Context, account string, done chan struct{}) {
	status := PairingStatus{Account: account}

	defer func() {
		s.mu.Lock()
		if s.done == done {
			s.pairing = &status
			s.pairings++
			s.done = nil
		}
		s.mu.Unlock()
		close(done)
	}()

	registerStatus, err := s.register(ctx, account)
	status.RegisterStatus = registerStatus

	if err != nil {
		status.Error = "register: " + err.Error()
		log.Printf("[Speaker Mock] %s", sanitizeLog(status.Error))

		return
	}

	fullStatus, full, err := s.fetchFull(ctx, account)
	status.FullStatus = fullStatus

	if err != nil {
		status.Error = "full: " + err.Error()
		log.Printf("[Speaker Mock] %s", sanitizeLog(status.Error))

		return
	}

	presets, listed := PresetsForDevice(full, s.cfg.DeviceID)
	status.DeviceListed = listed

	if !listed {
		// Not observed on hardware; the mock keeps its presets.
		log.Printf("[Speaker Mock] /full of %s does not list %s, presets unchanged", sanitizeLog(account), sanitizeLog(s.cfg.DeviceID))

		return
	}

	status.PresetsApplied = len(presets)

	s.mu.Lock()
	if s.done == done {
		s.presets = presets
	}
	s.mu.Unlock()

	log.Printf("[Speaker Mock] applied %d presets from /full of %s", len(presets), sanitizeLog(account))
}

// register sends the speaker's registration with the account. The body
// carries only ID, name and MAC, exactly as on hardware.
func (s *Speaker) register(ctx context.Context, account string) (int, error) {
	var b bytes.Buffer

	b.WriteString(`<?xml version="1.0" encoding="UTF-8" ?><device deviceid="`)
	_ = xml.EscapeText(&b, []byte(s.cfg.DeviceID))
	b.WriteString(`"><name>`)
	_ = xml.EscapeText(&b, []byte(s.cfg.Name))
	b.WriteString(`</name><macaddress>`)
	_ = xml.EscapeText(&b, []byte(s.cfg.DeviceID))
	b.WriteString(`</macaddress></device>`)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.accountURL(account, "/device"), &b)
	if err != nil {
		return 0, err
	}

	req.Header.Set("Content-Type", streamingContentType)
	req.Header.Set("Accept", streamingContentType)
	req.Header.Set("User-Agent", userAgent)

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return 0, err
	}

	defer func() { _ = resp.Body.Close() }()

	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)
	}

	return resp.StatusCode, nil
}

func (s *Speaker) fetchFull(ctx context.Context, account string) (int, *models.AccountFullResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.accountURL(account, "/full"), http.NoBody)
	if err != nil {
		return 0, nil, err
	}

	req.Header.Set("Accept", streamingContentType)
	req.Header.Set("User-Agent", userAgent)

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	var full models.AccountFullResponse
	if err := xml.NewDecoder(resp.Body).Decode(&full); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("decode: %w", err)
	}

	return resp.StatusCode, &full, nil
}

func (s *Speaker) accountURL(account, suffix string) string {
	return s.cfg.MargeURL + "/streaming/account/" + account + suffix
}

// PresetsForDevice returns the presets /full lists for deviceID, converted to
// the speaker's own format, and whether /full lists the device at all. A
// listed device without presets yields an empty list: that is what the
// speaker applies.
func PresetsForDevice(full *models.AccountFullResponse, deviceID string) ([]models.Preset, bool) {
	if full == nil {
		return nil, false
	}

	for i := range full.Devices {
		d := &full.Devices[i]
		if d.DeviceID != deviceID {
			continue
		}

		presets := make([]models.Preset, 0, len(d.Presets))

		for j := range d.Presets {
			if p, ok := presetFromFull(&d.Presets[j]); ok {
				presets = append(presets, p)
			}
		}

		return presets, true
	}

	return nil, false
}

// presetFromFull maps a /full preset to the speaker's /presets shape.
func presetFromFull(fp *models.FullResponsePreset) (models.Preset, bool) {
	id, err := strconv.Atoi(strings.TrimSpace(fp.ButtonNumber))
	if err != nil || id < 1 || id > 6 {
		return models.Preset{}, false
	}

	return models.Preset{
		ID:        id,
		CreatedOn: parseTimestamp(fp.CreatedOn),
		UpdatedOn: parseTimestamp(fp.UpdatedOn),
		ContentItem: &models.ContentItem{
			Source:        constants.GetProviderName(fp.Source.SourceProviderID),
			Type:          fp.ContentItemType,
			Location:      fp.Location,
			SourceAccount: fp.Source.Username,
			IsPresetable:  true,
			ItemName:      fp.Name,
			ContainerArt:  fp.ContainerArt,
		},
	}, true
}

// parseTimestamp accepts the epoch seconds the speaker uses and the ISO dates
// /full carries.
func parseTimestamp(v string) *int64 {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}

	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return &n
	}

	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000-07:00", "2006-01-02T15:04:05.000Z0700"} {
		if t, err := time.Parse(layout, v); err == nil {
			n := t.Unix()
			return &n
		}
	}

	return nil
}

func (s *Speaker) handleState(w http.ResponseWriter, r *http.Request) {
	var timeout time.Duration
	if r.URL.Query().Get("wait") != "" {
		timeout = waitTimeout
	}

	st := s.State(timeout)

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(st); err != nil {
		http.Error(w, "encode state", http.StatusInternalServerError)
	}
}

func (s *Speaker) handleReset(w http.ResponseWriter, _ *http.Request) {
	s.Reset()

	w.WriteHeader(http.StatusNoContent)
}

func clonePresets(in []models.Preset) []models.Preset {
	out := make([]models.Preset, len(in))

	for i := range in {
		out[i] = in[i]

		if in[i].ContentItem != nil {
			ci := *in[i].ContentItem
			out[i].ContentItem = &ci
		}
	}

	return out
}

func marshalXML(v any) []byte {
	data, err := xml.Marshal(v)
	if err != nil {
		// Only the fixed types above are marshalled; a failure is a bug.
		panic(fmt.Sprintf("speaker: marshal %T: %v", v, err))
	}

	return append([]byte(xml.Header), data...)
}

func serveXML(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeXML(w, []byte(xml.Header+body))
	}
}

func writeXML(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// logRequests logs every request so the compose logs show what the service
// asked the speaker for.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("[Speaker Mock] %s %s", sanitizeLog(r.Method), sanitizeLog(r.URL.Path))
		next.ServeHTTP(w, r)
	})
}

// escapeText XML-escapes v for use in element text or attribute values.
func escapeText(v string) string {
	var b strings.Builder

	_ = xml.EscapeText(&b, []byte(v))

	return b.String()
}

// sanitizeLog strips newline characters from s to prevent log-injection
// (CodeQL go/log-injection).
func sanitizeLog(s string) string {
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\r`)

	return s
}
