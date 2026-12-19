package setup

import "testing"

func TestCheckInterception(t *testing.T) {
	const (
		own   = "192.0.2.10"
		other = "192.0.2.1" // also a prefix of own
	)

	hook := func(ip string) string { return resolvConfMarker + "\nnameserver " + ip + "\n" }
	hosts := func(ip string) string { return "127.0.0.1 localhost\n" + ip + "\tstreaming.bose.com\n" }

	cases := []struct {
		name          string
		resolv, hosts string
		legacyHook    bool
		targetIP      string
		untrusted     bool

		wantResolv, wantHosts bool
		wantOther             string
	}{
		{name: "nothing", resolv: "nameserver 198.51.100.1\n", targetIP: own},
		{name: "hook to this server", resolv: hook(own), targetIP: own, wantResolv: true},
		{name: "hook to this server, no CA", resolv: hook(own), targetIP: own, untrusted: true},
		{name: "hook to another server", resolv: hook(other), targetIP: own, wantOther: other},
		{name: "hook to another server, no CA", resolv: hook(other), targetIP: own, untrusted: true, wantOther: other},
		{name: "other nameserver before the hook", resolv: "nameserver 198.51.100.1\n" + hook(own), targetIP: own, wantResolv: true},
		{name: "own address unknown", resolv: hook(other), wantResolv: true},
		{name: "own address is loopback", resolv: hook(other), targetIP: "127.0.1.1", wantResolv: true},
		{name: "AfterTouch on the speaker", resolv: hook("127.0.0.1"), targetIP: own, wantResolv: true},
		{name: "this server without hook", resolv: "nameserver " + own + "\n", targetIP: own, wantResolv: true},
		{name: "similar address without hook", resolv: "nameserver 192.0.2.100\n", targetIP: own},
		{name: "legacy hook", resolv: "nameserver 198.51.100.1\n", legacyHook: true, targetIP: own, wantResolv: true},
		{name: "legacy hook to another server", resolv: hook(other), legacyHook: true, targetIP: own, wantOther: other},
		{name: "hosts to this server", hosts: hosts(own), targetIP: own, wantHosts: true},
		{name: "hosts to another server", hosts: hosts(other), targetIP: own, wantOther: other},
		{name: "hosts commented out", hosts: "#" + other + " streaming.bose.com\n", targetIP: own},
		{name: "hosts win over DNS", hosts: hosts(own), resolv: hook(other), targetIP: own, wantHosts: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager("http://aftertouch:8000", nil, nil)
			s := &MigrationSummary{CurrentResolvConf: tc.resolv, CACertTrusted: !tc.untrusted, targetIP: tc.targetIP}
			m.checkInterception(s, tc.hosts, tc.legacyHook)

			if s.ResolvMigrated != tc.wantResolv || s.HostsMigrated != tc.wantHosts || s.InterceptedBy != tc.wantOther {
				t.Errorf("got resolv=%v hosts=%v other=%q, want resolv=%v hosts=%v other=%q",
					s.ResolvMigrated, s.HostsMigrated, s.InterceptedBy, tc.wantResolv, tc.wantHosts, tc.wantOther)
			}
		})
	}
}

func TestPopulatePlannedNetworkConfig_TargetIP(t *testing.T) {
	ping := &mockSSH{runFunc: func(string) (string, error) { return "PING aftertouch (192.0.2.10): 56 data bytes", nil }}

	cases := []struct {
		name, url string
		client    SSHClient
		want      string
	}{
		{"looked up by the speaker", "http://aftertouch:8000", ping, "192.0.2.10"},
		{"address in the URL", "http://192.0.2.20:8000", nil, "192.0.2.20"},
		{"not looked up by the speaker", "http://localhost.:8000", nil, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &MigrationSummary{}
			NewManager(tc.url, nil, nil).populatePlannedNetworkConfig(s, "", tc.url, tc.client)

			if s.targetIP != tc.want {
				t.Errorf("got %q, want %q", s.targetIP, tc.want)
			}
		})
	}
}
