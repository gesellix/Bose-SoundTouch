package setup

import (
	"errors"
	"strings"
	"testing"
)

type configTelnet struct {
	answer string
	err    error
}

func (c configTelnet) Dial() error                        { return c.err }
func (c configTelnet) Probe() (string, error)             { return "->", nil }
func (c configTelnet) SendCommand(string) (string, error) { return c.answer, nil }
func (c configTelnet) Close() error                       { return nil }

func configXML(server string) string {
	return "<SoundTouchSdkPrivateCfg><margeServerUrl>" + server + "</margeServerUrl><bmxRegistryUrl>" +
		server + "/bmx</bmxRegistryUrl></SoundTouchSdkPrivateCfg>"
}

func managerWithSpeaker(telnet configTelnet, files map[string]string) *Manager {
	return &Manager{
		NewTelnet: func(string) TelnetClient { return telnet },
		NewSSH: func(string) SSHClient {
			return &mockSSH{runFunc: func(cmd string) (string, error) {
				var out strings.Builder

				for _, path := range strings.Fields(cmd) {
					out.WriteString(files[path])
				}

				if out.Len() == 0 {
					return "", errors.New("no such file")
				}

				return out.String(), nil
			}}
		},
	}
}

func TestReadActiveConfig(t *testing.T) {
	const (
		factory  = "https://bose.invalid"
		override = "http://override.invalid"
		active   = "http://active.invalid"
	)

	answer := "margeServerUrl {\n  text: \"" + active + "\"\n}\nbmxRegistryUrl {\n  text: \"" + active + "/bmx\"\n}\n->OK"
	noTelnet := configTelnet{err: errors.New("refused")}
	both := map[string]string{
		SoundTouchSdkPrivateCfgPath: configXML(factory),
		OverrideSdkPrivateCfgPath:   configXML(override),
	}

	tests := []struct {
		name         string
		telnet       configTelnet
		files        map[string]string
		source, want string
	}{
		{"telnet before files", configTelnet{answer: answer}, both, "telnet", active},
		{"override before factory file", noTelnet, both, "ssh", override},
		{"useless telnet answer", configTelnet{answer: "->"}, both, "ssh", override},
		{"factory file only", noTelnet, map[string]string{SoundTouchSdkPrivateCfgPath: configXML(factory)}, "ssh", factory},
		{"nothing", noTelnet, nil, "none", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := managerWithSpeaker(tt.telnet, tt.files).ReadActiveConfig("192.0.2.10")

			if got.Source != tt.source || got.MargeServerUrl != tt.want {
				t.Errorf("got %q from %q", got.MargeServerUrl, got.Source)
			}

			if tt.want != "" && got.BmxRegistryUrl != tt.want+"/bmx" {
				t.Errorf("bmxRegistryUrl: got %q", got.BmxRegistryUrl)
			}
		})
	}
}

func TestReadInterception(t *testing.T) {
	const hook = "nameserver 192.0.2.1\n" + resolvConfMarker + "\nnameserver 192.0.2.20\n"

	tests := []struct{ name, hosts, resolv, want string }{
		{"DNS hook", "127.0.0.1 localhost\n", hook, "192.0.2.20"},
		{"hosts before DNS", "192.0.2.30 streaming.bose.com\n", hook, "192.0.2.30"},
		{"router DNS", "127.0.0.1 localhost\n", "nameserver 192.0.2.1\n", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := managerWithSpeaker(configTelnet{}, map[string]string{"/etc/hosts": tt.hosts, "/etc/resolv.conf": tt.resolv})

			if got := m.ReadInterception("192.0.2.10"); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
