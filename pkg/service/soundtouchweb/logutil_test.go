package soundtouchweb

import (
	"bytes"
	"encoding/base64"
	"log"
	"strings"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/bmx"
)

func TestIsErrorSource(t *testing.T) {
	tests := []struct {
		source string
		want   bool
	}{
		{"INVALID_SOURCE", true},
		{"UNKNOWN_SOURCE_ERROR", true},
		{"INTERNET_RADIO_ERROR", true},
		{"STANDBY", false},
		{"TUNEIN", false},
		{"AUX", false},
		{"", false},
	}

	for _, tt := range tests {
		if got := isErrorSource(tt.source); got != tt.want {
			t.Errorf("isErrorSource(%q) = %v, want %v", tt.source, got, tt.want)
		}
	}
}

func TestLogZoneVolumePartial(t *testing.T) {
	out := captureLog(t, func() {
		logZoneVolumePartial(zoneVolumeResult{
			MasterDeviceID: "MASTER",
			Requested:      42,
			Partial:        true,
			Members: []zoneVolumeMemberResult{
				{ControlID: "192.0.2.10", Error: "readback volume: timeout"},
				{ControlID: "192.0.2.20", Error: "read volume: failed\nINJECTED"},
			},
		})
	})

	for _, want := range []string{
		`[zone-volume] partial`,
		`master="MASTER"`,
		`requested=42`,
		`192.0.2.10=readback volume: timeout`,
		`192.0.2.20=read volume: failed\\nINJECTED`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log output %q missing %q", out, want)
		}
	}
	if strings.Contains(out, "failed\nINJECTED") {
		t.Errorf("log output not sanitized against newline injection: %q", out)
	}
}

func TestLogZoneVolumeSuccessIsQuiet(t *testing.T) {
	out := captureLog(t, func() {
		logZoneVolumePartial(zoneVolumeResult{MasterDeviceID: "MASTER", Requested: 42})
	})

	if out != "" {
		t.Fatalf("successful group-volume update logged: %q", out)
	}
}

// captureLog redirects the standard logger for the duration of f and returns
// what was written.
func captureLog(t *testing.T, f func()) string {
	t.Helper()

	var buf bytes.Buffer

	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)

	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	f()

	return buf.String()
}

func TestLogPlaybackRequest(t *testing.T) {
	out := captureLog(t, func() {
		logPlaybackRequest("source-select", "DEVICEID01", "AUX", "AUX1", "", "")
	})

	for _, want := range []string{`[play]`, `source-select`, `device="DEVICEID01"`, `source="AUX"`, `sourceAccount="AUX1"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log output %q missing %q", out, want)
		}
	}
}

func TestLogPlaybackRequest_SanitizesNewlines(t *testing.T) {
	out := captureLog(t, func() {
		logPlaybackRequest("device-play", "DEVICEID01", "TUNEIN", "", "station", "Station\nINJECTED line")
	})

	if strings.Contains(out, "\nINJECTED") {
		t.Errorf("log output not sanitized against newline injection: %q", out)
	}
	if !strings.Contains(out, `\nINJECTED`) {
		t.Errorf("expected escaped newline in output, got %q", out)
	}
}

func TestLogPlaybackRequestRedactsStreamURLs(t *testing.T) {
	stream := "https://private-user:private-password@radio.example:8443/path-secret/live?sig=query-secret#fragment-secret"
	orion := bmx.BuildOrionLocation("Station", "https://art.example/?key=art-secret", stream)
	tests := []struct {
		name     string
		source   string
		location string
		title    string
		want     string
	}{
		{"direct URL", "URL", stream, stream, "https://radio.example:8443"},
		{"relative Orion", models.OrionLocalInternetRadioSource, orion, stream, "https://radio.example:8443"},
		{"absolute Orion", models.OrionLocalInternetRadioSource, "https://bmx.example" + models.OrionBasePath + orion, "Station", "https://radio.example:8443"},
		{"old playback adapter", models.OrionLocalInternetRadioSource, "https://bmx.example" + models.PlaybackAdapterPath +
			base64.RawURLEncoding.EncodeToString([]byte(stream)), "Station", "https://radio.example:8443"},
		{"invalid Orion", models.OrionLocalInternetRadioSource, "/station?data=invalid-payload", "/station?data=invalid-payload", "[redacted]"},
		{"invalid URL", "URL", "https://private-user:private-password@[invalid/stream", "Station", "[redacted]"},
		{"relative stream URL", "URL", "/path-secret/live", "Station", "[redacted]"},
		{"native station ID", "TUNEIN", "/v1/playback/station/s1234?sig=query-secret#fragment-secret", "Station", "/v1/playback/station/s1234"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := captureLog(t, func() {
				logPlaybackRequest("device-play", "DEVICEID01", tt.source, "", tt.location, tt.title)
			})

			if want := `location="` + tt.want + `"`; !strings.Contains(out, want) {
				t.Errorf("log output %q missing %q", out, want)
			}
			for _, secret := range []string{
				"private-user", "private-password", "path-secret", "query-secret", "fragment-secret",
				"art-secret", "data=", models.PlaybackAdapterPath, "bmx.example",
			} {
				if strings.Contains(out, secret) {
					t.Errorf("playback log contains %q: %q", secret, out)
				}
			}
			if tt.title == "Station" && !strings.Contains(out, `itemName="Station"`) {
				t.Errorf("playback log lost the station name: %q", out)
			}
		})
	}
}

func TestLogNowPlayingError(t *testing.T) {
	out := captureLog(t, func() {
		logNowPlayingError("DEVICEID01", "INVALID_SOURCE", "")
	})

	for _, want := range []string{`now_playing entered error`, `source="INVALID_SOURCE"`, `device="DEVICEID01"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log output %q missing %q", out, want)
		}
	}
}
