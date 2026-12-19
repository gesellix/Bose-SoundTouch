package handlers

import (
	"errors"
	"strings"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
	"github.com/gesellix/bose-soundtouch/pkg/service/health"
	"github.com/gesellix/bose-soundtouch/pkg/service/setup"
)

type urlTelnet struct {
	mockSetupTelnet
	url string
}

func (u *urlTelnet) SendCommand(string) (string, error) {
	return "margeServerUrl {\n  text: \"" + u.url + "\"\n}\nbmxRegistryUrl {\n  text: \"" + u.url + "/bmx\"\n}\n", nil
}

type filesSSH struct {
	mockSSH
	out string
}

func (f *filesSSH) Run(string) (string, error) {
	if f.out == "" {
		return "", errors.New("unreachable")
	}

	return f.out, nil
}

func serverWithSpeaker(t *testing.T, serverURL, speakerURL, networkFiles string) *Server {
	t.Helper()

	_, s := setupRouter(serverURL, datastore.NewDataStore(t.TempDir()))
	s.sm = setup.NewManager(serverURL, nil, nil)
	s.sm.NewTelnet = func(string) setup.TelnetClient { return &urlTelnet{url: speakerURL} }
	s.sm.NewSSH = func(string) setup.SSHClient { return &filesSSH{out: networkFiles} }
	s.SetExpectedHosts([]string{"alias.invalid"})

	return s
}

func ownLANAddress(t *testing.T) string {
	t.Helper()

	for _, ip := range activeIPv4Addrs() {
		return ip.String()
	}

	t.Skip("no network")

	return ""
}

func TestOtherAfterTouch(t *testing.T) {
	const (
		own     = "http://192.0.2.10:8000"
		bose    = "https://streaming.bose.com"
		speaker = "192.0.2.50"
		hook    = "# Priority nameserver for Bose service redirection\nnameserver "
	)

	tests := []struct{ name, serverURL, speakerURL, files, want string }{
		{"this one", own, own, "", ""},
		{"this one by another name", own, "http://alias.invalid:8000", "", ""},
		{"another address", own, "http://192.0.2.20:8000", "", "192.0.2.20"},
		{"on the speaker", own, "http://localhost:8000", "", "on the speaker itself"},
		{"DNS hook to this one", own, bose, hook + "192.0.2.10", ""},
		{"DNS hook to another one", own, bose, hook + "192.0.2.20", "192.0.2.20"},
		{"not migrated", own, bose, "nameserver 192.0.2.1", ""},
		{"not migrated, no SSH", own, bose, "", ""},
		{"unknown host name", own, "http://other.invalid:8000", "", ""},
		{"own address unknown", "http://aftertouch.invalid:8000", "http://192.0.2.20:8000", "", ""},
		{"speaker unreachable", own, "", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := serverWithSpeaker(t, tt.serverURL, tt.speakerURL, tt.files)

			if got := s.otherAfterTouch(speaker); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// AfterTouch runs on the speaker that it looks at.
func TestOtherAfterTouch_OnDevice(t *testing.T) {
	s := serverWithSpeaker(t, "http://localhost:8000", "http://localhost:8000", "")

	if got := s.otherAfterTouch(ownLANAddress(t)); got != "" {
		t.Errorf("own speaker: got %q", got)
	}

	if got := s.otherAfterTouch("192.0.2.50"); got != "on the speaker itself" {
		t.Errorf("other speaker: got %q", got)
	}
}

func TestAddOtherAfterTouchHints(t *testing.T) {
	finding := func(ip string) health.Finding {
		return health.Finding{Severity: health.SeverityError, Target: health.Target{IP: ip}, Details: "Details."}
	}

	results := []health.CheckResult{
		{ID: health.CheckIDSpeakerCABundle, Severity: health.SeverityError, Findings: []health.Finding{finding("192.0.2.50"), finding("192.0.2.51")}},
		{ID: health.CheckIDRuntimeBmxURLStale, Findings: []health.Finding{finding("192.0.2.50"), finding("")}},
		{ID: "some_other_check", Findings: []health.Finding{finding("192.0.2.50")}},
	}

	addOtherAfterTouchHints(results, func(ip string) string {
		if ip == "192.0.2.50" {
			return "192.0.2.20"
		}

		return ""
	})

	hinted := func(f health.Finding) bool {
		return strings.Contains(f.Details, "another AfterTouch (192.0.2.20)") && strings.HasSuffix(f.Details, "Details.")
	}

	if !hinted(results[0].Findings[0]) || !hinted(results[1].Findings[0]) {
		t.Errorf("hint missing: %+v", results)
	}

	for _, f := range []health.Finding{results[0].Findings[1], results[1].Findings[1], results[2].Findings[0]} {
		if f.Details != "Details." {
			t.Errorf("unexpected hint: %q", f.Details)
		}
	}

	if results[0].Severity != health.SeverityError || results[0].Findings[0].Severity != health.SeverityError {
		t.Error("the severity must stay")
	}
}

func TestReadSpeakerBmxRegistryURL_UsesActiveConfig(t *testing.T) {
	s := serverWithSpeaker(t, "http://192.0.2.10:8000", "http://192.0.2.10:8000",
		"<SoundTouchSdkPrivateCfg><margeServerUrl>https://streaming.bose.com</margeServerUrl><bmxRegistryUrl>https://content.api.bose.io</bmxRegistryUrl></SoundTouchSdkPrivateCfg>")

	if got, ok := s.readSpeakerBmxRegistryURL("192.0.2.50"); !ok || got != "http://192.0.2.10:8000/bmx" {
		t.Errorf("got %q, %v", got, ok)
	}
}
