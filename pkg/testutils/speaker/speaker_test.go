package speaker

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
)

const testDeviceID = "B05ECAF1"

// fakeMarge records the speaker's calls and serves a canned /full.
type fakeMarge struct {
	mu           sync.Mutex
	registered   []string
	registerCode int
	full         string
}

func (f *fakeMarge) handler(t *testing.T) http.Handler {
	t.Helper()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/device"):
			body, _ := io.ReadAll(r.Body)

			f.mu.Lock()
			f.registered = append(f.registered, r.URL.Path+" "+string(body))
			code := f.registerCode
			f.mu.Unlock()

			if code == 0 {
				code = http.StatusCreated
			}

			w.WriteHeader(code)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/full"):
			_, _ = io.WriteString(w, f.full)
		default:
			http.NotFound(w, r)
		}
	})
}

func newTestSpeaker(t *testing.T, marge *fakeMarge) (*Speaker, *httptest.Server) {
	t.Helper()

	ms := httptest.NewServer(marge.handler(t))
	t.Cleanup(ms.Close)

	s, err := New(Config{
		DeviceID:  testDeviceID,
		Name:      "SoundTouch-10",
		AccountID: "7654323",
		MargeURL:  ms.URL + "/",
		IPAddress: "192.0.2.102",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	return s, srv
}

func fullWithDevice(presets string) string {
	return `<?xml version="1.0" encoding="UTF-8" ?><account id="7654324"><devices>` +
		`<device deviceid="` + testDeviceID + `"><name>SoundTouch-10</name>` + presets + `</device>` +
		`</devices></account>`
}

const onePresetFromFull = `<presets><preset buttonNumber="3"><containerArt>https://example.invalid/art.png</containerArt>` +
	`<contentItemType>stationurl</contentItemType><createdOn>2026-11-29T12:00:00.000+00:00</createdOn>` +
	`<location>/v1/playback/station/s00001</location><name>NEWS</name>` +
	`<source id="10004" type="Audio"><sourceproviderid>25</sourceproviderid><username></username></source>` +
	`<updatedOn>2026-11-29T12:00:00.000+00:00</updatedOn><username>NEWS</username></preset></presets>`

func pair(t *testing.T, srv *httptest.Server, account string) State {
	t.Helper()

	body := `<PairDeviceWithAccount><accountId>` + account + `</accountId><userAuthToken>aftertouch</userAuthToken></PairDeviceWithAccount>`

	resp, err := http.Post(srv.URL+"/setMargeAccount", "application/xml", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /setMargeAccount: %v", err)
	}

	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /setMargeAccount: status %d", resp.StatusCode)
	}

	var info infoXML
	if err := xml.Unmarshal(raw, &info); err != nil {
		t.Fatalf("setMargeAccount answer is not /info: %v", err)
	}

	if info.MargeAccountUUID != account {
		t.Errorf("answer margeAccountUUID = %q, want %q", info.MargeAccountUUID, account)
	}

	return getState(t, srv)
}

func getState(t *testing.T, srv *httptest.Server) State {
	t.Helper()

	resp, err := http.Get(srv.URL + "/mock/state?wait=1")
	if err != nil {
		t.Fatalf("GET /mock/state: %v", err)
	}
	defer resp.Body.Close()

	var st State
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("decode state: %v", err)
	}

	return st
}

func TestInfoReportsConfigAndAccount(t *testing.T) {
	_, srv := newTestSpeaker(t, &fakeMarge{full: fullWithDevice("")})

	resp, err := http.Get(srv.URL + "/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var info infoXML
	if err := xml.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}

	if info.DeviceID != testDeviceID || info.MargeAccountUUID != "7654323" {
		t.Errorf("info = %+v", info)
	}

	if len(info.NetworkInfo) == 0 || info.NetworkInfo[0].IPAddress != "192.0.2.102" {
		t.Errorf("networkInfo = %+v", info.NetworkInfo)
	}

	if !strings.HasPrefix(info.MargeURL, "http://") || strings.HasSuffix(info.MargeURL, "/") {
		t.Errorf("margeURL = %q", info.MargeURL)
	}
}

func TestSupportedURLsListsSetMargeAccount(t *testing.T) {
	_, srv := newTestSpeaker(t, &fakeMarge{})

	resp, err := http.Get(srv.URL + "/supportedURLs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `location="/setMargeAccount"`) {
		t.Errorf("supportedURLs = %s", body)
	}
}

func TestPresetsServeTheDefaultFixture(t *testing.T) {
	_, srv := newTestSpeaker(t, &fakeMarge{})

	resp, err := http.Get(srv.URL + "/presets")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var ps models.Presets
	if err := xml.NewDecoder(resp.Body).Decode(&ps); err != nil {
		t.Fatal(err)
	}

	if len(ps.Preset) != 2 || ps.Preset[0].ContentItem.Location != "/v1/playback/station/s166521" {
		t.Errorf("presets = %+v", ps.Preset)
	}
}

func TestPairingRegistersThenAppliesPresetsFromFull(t *testing.T) {
	marge := &fakeMarge{full: fullWithDevice(onePresetFromFull)}
	s, srv := newTestSpeaker(t, marge)

	st := pair(t, srv, "7654324")

	if st.AccountID != "7654324" || st.Pairing == nil || st.Pairing.InProgress {
		t.Fatalf("state = %+v", st)
	}

	if st.Pairing.RegisterStatus != http.StatusCreated || st.Pairing.FullStatus != http.StatusOK || !st.Pairing.DeviceListed {
		t.Errorf("pairing = %+v", *st.Pairing)
	}

	marge.mu.Lock()
	registered := append([]string(nil), marge.registered...)
	marge.mu.Unlock()

	if len(registered) != 1 {
		t.Fatalf("registrations = %v", registered)
	}

	want := `/streaming/account/7654324/device <?xml version="1.0" encoding="UTF-8" ?><device deviceid="B05ECAF1"><name>SoundTouch-10</name><macaddress>B05ECAF1</macaddress></device>`
	if registered[0] != want {
		t.Errorf("registration\n got %s\nwant %s", registered[0], want)
	}

	presets := s.Presets()
	if len(presets) != 1 {
		t.Fatalf("presets = %+v", presets)
	}

	p := presets[0]
	if p.ID != 3 || p.ContentItem.Source != "TUNEIN" || p.ContentItem.Location != "/v1/playback/station/s00001" ||
		p.ContentItem.ItemName != "NEWS" || p.ContentItem.Type != "stationurl" || p.CreatedOn == nil {
		t.Errorf("preset = %+v, item %+v", p, *p.ContentItem)
	}
}

// The behaviour that wiped presets on hardware: /full lists the speaker
// without presets, and the speaker empties its buttons.
func TestPairingEmptiesPresetsWhenFullListsNone(t *testing.T) {
	for name, presets := range map[string]string{
		"empty element":   `<presets></presets>`,
		"missing element": ``,
	} {
		t.Run(name, func(t *testing.T) {
			s, srv := newTestSpeaker(t, &fakeMarge{full: fullWithDevice(presets)})

			st := pair(t, srv, "7654324")

			if !st.Pairing.DeviceListed || st.Pairing.PresetsApplied != 0 || st.Presets != 0 {
				t.Errorf("state = %+v, pairing %+v", st, *st.Pairing)
			}

			if got := s.Presets(); len(got) != 0 {
				t.Errorf("presets = %+v", got)
			}
		})
	}
}

func TestPairingKeepsPresetsWhenFullDoesNotListTheDevice(t *testing.T) {
	s, srv := newTestSpeaker(t, &fakeMarge{full: `<account id="7654324"><devices></devices></account>`})

	st := pair(t, srv, "7654324")

	if st.Pairing.DeviceListed || len(s.Presets()) != 2 {
		t.Errorf("state = %+v, pairing %+v", st, *st.Pairing)
	}
}

func TestPairingStopsWhenRegistrationFails(t *testing.T) {
	s, srv := newTestSpeaker(t, &fakeMarge{registerCode: http.StatusInternalServerError, full: fullWithDevice("")})

	st := pair(t, srv, "7654324")

	if st.Pairing.Error == "" || st.Pairing.FullStatus != 0 || len(s.Presets()) != 2 {
		t.Errorf("state = %+v, pairing %+v", st, *st.Pairing)
	}

	if s.Account() != "7654324" {
		t.Errorf("account = %q; the speaker keeps the new account regardless", s.Account())
	}
}

func TestSetMargeAccountRejectsMissingAccount(t *testing.T) {
	_, srv := newTestSpeaker(t, &fakeMarge{})

	resp, err := http.Post(srv.URL+"/setMargeAccount", "application/xml", strings.NewReader(`<PairDeviceWithAccount/>`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d", resp.StatusCode)
	}
}

func TestResetRestoresInitialState(t *testing.T) {
	s, srv := newTestSpeaker(t, &fakeMarge{full: fullWithDevice("")})

	_ = pair(t, srv, "7654324")

	resp, err := http.Post(srv.URL+"/mock/reset", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	st := s.State(0)
	if st.AccountID != "7654323" || st.Presets != 2 || st.Pairing != nil || st.Pairings != 0 {
		t.Errorf("state after reset = %+v", st)
	}
}

func TestStateWaitsForSequenceInFlight(t *testing.T) {
	release := make(chan struct{})

	ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			<-release
			w.WriteHeader(http.StatusCreated)

			return
		}

		_, _ = io.WriteString(w, fullWithDevice(""))
	}))
	defer ms.Close()

	s, err := New(Config{DeviceID: testDeviceID, MargeURL: ms.URL, IPAddress: "192.0.2.102"})
	if err != nil {
		t.Fatal(err)
	}

	done := s.beginPairing("7654324")
	go s.runPairingSequence(t.Context(), "7654324", done)

	if st := s.State(0); st.Pairing == nil || !st.Pairing.InProgress {
		t.Fatalf("state before release = %+v", st)
	}

	time.AfterFunc(50*time.Millisecond, func() { close(release) })

	st := s.State(5 * time.Second)
	if st.Pairing == nil || st.Pairing.InProgress || st.Pairings != 1 {
		t.Errorf("state after wait = %+v", st)
	}
}

func TestNewRequiresIdentity(t *testing.T) {
	for _, cfg := range []Config{
		{MargeURL: "http://x", IPAddress: "192.0.2.1"},
		{DeviceID: testDeviceID, IPAddress: "192.0.2.1"},
		{DeviceID: testDeviceID, MargeURL: "http://x"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("New(%+v) succeeded", cfg)
		}
	}
}
