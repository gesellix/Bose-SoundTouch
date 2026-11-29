package soundtouchweb

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/client"
	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/soundtouchweb/webtypes"
)

// A speaker configured by hostname (soundtouch-player --devices
// speaker-kitchen.local) is registered under that name. The speakers' zone XML
// only accepts a numeric ipaddress for members, so adding, removing or leaving
// must name the member by the IP from /info, not by the registry key. Before,
// the handlers passed the hostname on and the zone validation answered 500
// "invalid IP address" without contacting the master.

const hostnameMemberKey = "speaker-kitchen.local"

type zoneWrite struct {
	mu   sync.Mutex
	path string
	body string
}

func (z *zoneWrite) get() (string, string) {
	z.mu.Lock()
	defer z.mu.Unlock()

	return z.path, z.body
}

// fakeZoneSpeaker answers the reads a zone change makes and records the one
// write (setZone, removeZoneSlave) it receives.
func fakeZoneSpeaker(t *testing.T, deviceID, zoneXML string, write *zoneWrite) *httptest.Server {
	t.Helper()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/now_playing":
			_, _ = w.Write([]byte(`<nowPlaying deviceID="` + deviceID + `" source="LOCAL_INTERNET_RADIO"><playStatus>PLAY_STATE</playStatus></nowPlaying>`))
		case "/sources":
			_, _ = w.Write([]byte(`<sources deviceID="` + deviceID + `"><sourceItem source="LOCAL_INTERNET_RADIO" status="READY" isLocal="false" multiroomallowed="true" /></sources>`))
		case "/getZone":
			_, _ = w.Write([]byte(zoneXML))
		default:
			b, _ := io.ReadAll(r.Body)

			if write != nil {
				write.mu.Lock()
				write.path, write.body = r.URL.Path, string(b)
				write.mu.Unlock()
			}

			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(s.Close)

	return s
}

// hostnameZoneApp registers the master under its IP and the member under a
// hostname; slaveURL may be empty when the member's own API isn't needed.
func hostnameZoneApp(masterURL, slaveURL string) *WebApp {
	app := NewWebApp()

	master := webtypes.NewDeviceConnection(client.NewClient(&client.Config{Host: masterURL}),
		&models.DeviceInfo{Name: "Master", DeviceID: "MASTERHW01", IPAddress: "192.0.2.10"})
	master.SetStatus(&webtypes.DeviceStatus{IsConnected: true, LastActivity: time.Now()})
	app.AddDevice("192.0.2.10", master)

	var slaveClient *client.Client
	if slaveURL != "" {
		slaveClient = client.NewClient(&client.Config{Host: slaveURL})
	}

	// addDeviceByHost stores the resolved address in DeviceInfo.IPAddress.
	app.AddDevice(hostnameMemberKey, webtypes.NewDeviceConnection(slaveClient,
		&models.DeviceInfo{Name: "Kitchen", DeviceID: "SLAVEHW02", IPAddress: "192.0.2.20"}))

	return app
}

func assertMemberNamedByIP(t *testing.T, w *httptest.ResponseRecorder, write *zoneWrite, wantPath string) {
	t.Helper()

	path, body := write.get()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s; want 200", w.Code, strings.TrimSpace(w.Body.String()))
	}

	if path != wantPath {
		t.Fatalf("master received %q, want %q", path, wantPath)
	}

	if !strings.Contains(body, `ipaddress="192.0.2.20"`) || strings.Contains(body, hostnameMemberKey) {
		t.Fatalf("member must be named by its IP from /info, got body %q", body)
	}
}

func TestZoneAddNamesHostnameMemberByIP(t *testing.T) {
	write := &zoneWrite{}
	master := fakeZoneSpeaker(t, "MASTERHW01", `<zone master="MASTERHW01"/>`, write)
	app := hostnameZoneApp(master.URL, "")

	req := withChiParams(httptest.NewRequest(http.MethodPost, "/x", nil), map[string]string{"id": "192.0.2.10", "slaveId": hostnameMemberKey})
	w := httptest.NewRecorder()
	app.HandleZoneAdd(w, req)

	assertMemberNamedByIP(t, w, write, "/setZone")
}

func TestZoneRemoveNamesHostnameMemberByIP(t *testing.T) {
	write := &zoneWrite{}
	master := fakeZoneSpeaker(t, "MASTERHW01", `<zone master="MASTERHW01"><member ipaddress="192.0.2.20">SLAVEHW02</member></zone>`, write)
	app := hostnameZoneApp(master.URL, "")

	req := withChiParams(httptest.NewRequest(http.MethodPost, "/x", nil), map[string]string{"id": "192.0.2.10", "slaveId": hostnameMemberKey})
	w := httptest.NewRecorder()
	app.HandleZoneRemove(w, req)

	assertMemberNamedByIP(t, w, write, "/removeZoneSlave")
}

func TestZoneLeaveNamesHostnameMemberByIP(t *testing.T) {
	zoneXML := `<zone master="MASTERHW01"><member ipaddress="192.0.2.20">SLAVEHW02</member></zone>`
	write := &zoneWrite{}
	master := fakeZoneSpeaker(t, "MASTERHW01", zoneXML, write)
	slave := fakeZoneSpeaker(t, "SLAVEHW02", zoneXML, nil)
	app := hostnameZoneApp(master.URL, slave.URL)

	req := withChiParams(httptest.NewRequest(http.MethodPost, "/x", nil), map[string]string{"id": hostnameMemberKey})
	w := httptest.NewRecorder()
	app.HandleZoneLeave(w, req)

	assertMemberNamedByIP(t, w, write, "/removeZoneSlave")
}

func TestZoneAddRefusesMemberWithoutIP(t *testing.T) {
	write := &zoneWrite{}
	master := fakeZoneSpeaker(t, "MASTERHW01", `<zone master="MASTERHW01"/>`, write)
	app := NewWebApp()
	masterConn := webtypes.NewDeviceConnection(client.NewClient(&client.Config{Host: master.URL}),
		&models.DeviceInfo{Name: "Master", DeviceID: "MASTERHW01", IPAddress: "192.0.2.10"})
	masterConn.SetStatus(&webtypes.DeviceStatus{IsConnected: true, LastActivity: time.Now()})
	app.AddDevice("192.0.2.10", masterConn)
	// A member whose /info carried no address, registered by hostname.
	app.AddDevice(hostnameMemberKey, webtypes.NewDeviceConnection(nil,
		&models.DeviceInfo{Name: "Kitchen", DeviceID: "SLAVEHW02"}))

	req := withChiParams(httptest.NewRequest(http.MethodPost, "/x", nil), map[string]string{"id": "192.0.2.10", "slaveId": hostnameMemberKey})
	w := httptest.NewRecorder()
	app.HandleZoneAdd(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}

	if path, _ := write.get(); path != "" {
		t.Fatalf("master must not be written to, got %q", path)
	}
}
