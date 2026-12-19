package handlers

import (
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
	"github.com/miekg/dns"
)

func newDNSTestServer(t *testing.T, serverURL string) (http.Handler, *Server) {
	t.Helper()

	ds := datastore.NewDataStore(t.TempDir())
	if err := ds.Initialize(); err != nil {
		t.Fatal(err)
	}

	r, s := setupRouter(serverURL, ds)
	s.dnsRetryInterval = 10 * time.Millisecond

	t.Cleanup(func() { s.SetDNSSettings(false, "", "") })

	return r, s
}

// freeDNSPort returns a free address below the ports that systems hand out on their
// own. Otherwise, another process could take the port while a test restarts the
// DNS server.
func freeDNSPort(t *testing.T) string {
	t.Helper()

	for range 100 {
		addr := fmt.Sprintf("127.0.0.1:%d", 20000+rand.IntN(10000))

		conn, err := net.ListenPacket("udp", addr)
		if err != nil {
			continue
		}

		_ = conn.Close()

		return addr
	}

	t.Fatal("no free port")

	return ""
}

func waitForDNS(t *testing.T, s *Server, want bool) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if running, _ := s.GetDNSRunning(); running == want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("DNS running: want %v, error: %q", want, s.dnsStartError())
		}
	}
}

// lookup returns the A record for a Bose host, or "" without an answer.
func lookup(addr, network string) string {
	m := new(dns.Msg)
	m.SetQuestion("streaming.bose.com.", dns.TypeA)

	in, _, err := (&dns.Client{Net: network, Timeout: 2 * time.Second}).Exchange(m, addr)
	if err != nil || len(in.Answer) == 0 {
		return ""
	}

	if a, ok := in.Answer[0].(*dns.A); ok {
		return a.A.String()
	}

	return ""
}

func postDNSSettings(t *testing.T, r http.Handler, serverURL, bind string) {
	t.Helper()

	body := fmt.Sprintf(`{"server_url":%q,"dns_enabled":true,"dns_upstream":"192.0.2.53","dns_bind_addr":%q}`, serverURL, bind)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/setup/settings", strings.NewReader(body)))

	if rr.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rr.Code, rr.Body)
	}
}

// The port is taken at first, as any other reason that goes away by itself,
// like a host name that can't be resolved before the router is up.
func TestDNS_RetriesAFailedStart(t *testing.T) {
	r, s := newDNSTestServer(t, "http://192.0.2.10:8000")

	blocker, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := blocker.LocalAddr().String()
	postDNSSettings(t, r, "http://192.0.2.10:8000", addr)

	if running, _ := s.GetDNSRunning(); running || s.dnsStartError() == "" {
		t.Errorf("want a failed start with a reason, got running=%v, error %q", running, s.dnsStartError())
	}

	if s.DNSHijackEnabled() {
		t.Error("DNS counts as active although it isn't running")
	}

	// Saving the settings while it fails must not switch DNS off for good.
	postDNSSettings(t, r, "http://192.0.2.10:8000", addr)

	if persisted, err := s.ds.GetSettings(); err != nil || !persisted.DNSEnabled || !s.dnsEnabled {
		t.Errorf("DNS got disabled: persisted=%v, in memory=%v, err=%v", persisted.DNSEnabled, s.dnsEnabled, err)
	}

	blocker.Close()
	waitForDNS(t, s, true)

	if got := lookup(addr, "udp"); got != "192.0.2.10" || s.dnsStartError() != "" {
		t.Errorf("got answer %q, error %q", got, s.dnsStartError())
	}
}

func TestDNS_UnresolvableServerURLKeepsItEnabled(t *testing.T) {
	_, s := newDNSTestServer(t, "http://aftertouch.invalid:8000")
	s.SetDNSSettings(true, "192.0.2.53", freeDNSPort(t))

	if !s.dnsEnabled || !strings.Contains(s.dnsStartError(), "aftertouch.invalid") {
		t.Errorf("want enabled with a reason, got enabled=%v, error %q", s.dnsEnabled, s.dnsStartError())
	}

	s.SetDNSSettings(false, "", "")

	if s.dnsStartError() != "" {
		t.Error("disabled DNS still reports an error")
	}
}

func TestDNS_SavedChangesApplyWithoutRestart(t *testing.T) {
	r, s := newDNSTestServer(t, "http://192.0.2.10:8000")
	first, second := freeDNSPort(t), freeDNSPort(t)

	postDNSSettings(t, r, "http://192.0.2.10:8000", first)

	for _, network := range []string{"udp", "tcp"} {
		if got := lookup(first, network); got != "192.0.2.10" {
			t.Fatalf("%s: got %q", network, got)
		}
	}

	unchanged := s.dnsDiscovery
	postDNSSettings(t, r, "http://192.0.2.10:8000", first)

	if s.dnsDiscovery != unchanged {
		t.Error("restarted without a change")
	}

	postDNSSettings(t, r, "http://192.0.2.10:8000", second)

	if got := lookup(second, "udp"); got != "192.0.2.10" {
		t.Errorf("new address: got %q", got)
	}

	if got := lookup(first, "udp"); got != "" {
		t.Errorf("still answers on the old address: %q", got)
	}

	postDNSSettings(t, r, "http://192.0.2.11:8000", second)

	if got := lookup(second, "udp"); got != "192.0.2.11" {
		t.Errorf("new server URL: got %q", got)
	}
}

func TestDNS_EmptyBindAddressIsTheDefault(t *testing.T) {
	_, s := newDNSTestServer(t, "http://192.0.2.10:8000")
	s.SetDNSSettings(false, "", "")

	if _, bind := s.GetDNSRunning(); bind != ":53" {
		t.Errorf("got %q, want :53", bind)
	}
}

// Quick changes must not leave a port in use.
func TestDNS_QuickToggling(t *testing.T) {
	_, s := newDNSTestServer(t, "http://192.0.2.10:8000")
	addr := freeDNSPort(t)

	for range 50 {
		s.SetDNSSettings(true, "192.0.2.53", addr)

		if err := s.dnsStartError(); err != "" {
			t.Fatal(err)
		}

		s.SetDNSSettings(false, "", addr)
	}
}
