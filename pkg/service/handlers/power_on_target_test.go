package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
	"github.com/gesellix/bose-soundtouch/pkg/service/spotify"
)

// TestMargePowerOn_NeverPrimesTheBodyIP pins that the Spotify priming after a
// power_on only ever goes to the request's source address. The <ip-address>
// in the body is self-reported, so any LAN client could name another host
// there and receive a Spotify access token. Before, an empty source address
// made the handler fall back to that body IP (code scanning alert 305).
func TestMargePowerOn_NeverPrimesTheBodyIP(t *testing.T) {
	tmpDir := t.TempDir()
	ds := datastore.NewDataStore(tmpDir)
	server := NewServer(ds, nil, "http://localhost", false, false, false)

	// The host the body points at. It records any ZeroConf push.
	var pushed atomic.Int32

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pushed.Add(1)
		http.NotFound(w, r)
	}))
	defer target.Close()

	targetHostPort := strings.TrimPrefix(target.URL, "http://")

	// A linked Spotify account, so a priming would really push a token.
	spotifyDir := filepath.Join(tmpDir, "spotify")
	if err := os.MkdirAll(spotifyDir, 0o755); err != nil {
		t.Fatalf("MkdirAll spotify dir: %v", err)
	}

	accountsJSON, err := json.Marshal(map[string]map[string]any{
		"spotify-user": {
			"user_id":       "spotify-user",
			"display_name":  "Spotify User",
			"access_token":  "fresh-access-token",
			"refresh_token": "refresh-token",
			"expires_at":    time.Now().Add(time.Hour).Unix(),
		},
	})
	if err != nil {
		t.Fatalf("marshal accounts: %v", err)
	}

	if err := os.WriteFile(filepath.Join(spotifyDir, "accounts.json"), accountsJSON, 0o600); err != nil {
		t.Fatalf("write accounts.json: %v", err)
	}

	ss := spotify.NewSpotifyService("client-id", "client-secret", "http://localhost/callback", tmpDir)
	ss.SetEndpoints("http://127.0.0.1:1/token", "http://127.0.0.1:1")

	if err := ss.Load(); err != nil {
		t.Fatalf("Load spotify accounts: %v", err)
	}

	server.SetSpotifyService(ss)

	body := `<device-data><device id="DEVICEID01"><serialnumber>SERIAL01</serialnumber></device>` +
		`<diagnostic-data><device-landscape><ip-address>` + targetHostPort + `</ip-address>` +
		`</device-landscape></diagnostic-data></device-data>`

	req := httptest.NewRequest(http.MethodPost, "/marge/streaming/support/power_on", strings.NewReader(body))
	req.RemoteAddr = "" // no usable source address
	rec := httptest.NewRecorder()

	server.HandleMargePowerOn(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("power_on answered %d, want 200", rec.Code)
	}

	// The priming runs in a goroutine; give it time to reach the host.
	time.Sleep(500 * time.Millisecond)

	if n := pushed.Load(); n != 0 {
		t.Fatalf("the host named in the power_on body received %d request(s); the body IP must never be primed", n)
	}
}
