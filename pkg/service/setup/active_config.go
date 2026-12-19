package setup

import (
	"encoding/xml"
	"strings"
)

// OverrideSdkPrivateCfgPath is where the firmware stores URLs that were changed
// over telnet. They take precedence over those in SoundTouchSdkPrivateCfgPath.
const OverrideSdkPrivateCfgPath = "/mnt/nv/OverrideSdkPrivateCfg.xml"

// Values of ActiveConfig.Source.
const (
	ActiveConfigNone   = "none"
	ActiveConfigTelnet = "telnet"
	ActiveConfigSSH    = "ssh"
)

// ActiveConfig holds the service URLs that a speaker uses.
type ActiveConfig struct {
	PrivateCfg

	Source string
	Telnet string // the speaker's answer over telnet, if any
}

// ReadActiveConfig asks the speaker over telnet which service URLs it uses. If
// that fails, it reads them from the config files over SSH.
func (m *Manager) ReadActiveConfig(deviceIP string) ActiveConfig {
	if raw := m.readTelnetConfig(deviceIP); raw != "" {
		fields := parseGetpdoConfig(raw)
		if fields["margeServerUrl"] != "" || fields["bmxRegistryUrl"] != "" {
			return ActiveConfig{
				Source: ActiveConfigTelnet,
				Telnet: raw,
				PrivateCfg: PrivateCfg{
					MargeServerUrl: fields["margeServerUrl"],
					StatsServerUrl: fields["statsServerUrl"],
					SwUpdateUrl:    fields["swUpdateUrl"],
					BmxRegistryUrl: fields["bmxRegistryUrl"],
				},
			}
		}
	}

	if m.NewSSH != nil {
		client := m.NewSSH(deviceIP)

		for _, path := range []string{OverrideSdkPrivateCfgPath, SoundTouchSdkPrivateCfgPath} {
			out, err := client.Run("cat " + path)
			if err != nil {
				continue
			}

			var cfg PrivateCfg
			if xml.Unmarshal([]byte(out), &cfg) == nil && cfg.MargeServerUrl != "" {
				return ActiveConfig{Source: ActiveConfigSSH, PrivateCfg: cfg}
			}
		}
	}

	return ActiveConfig{Source: ActiveConfigNone}
}

func (m *Manager) readTelnetConfig(deviceIP string) string {
	if m.NewTelnet == nil {
		return ""
	}

	client := m.NewTelnet(deviceIP)
	if err := client.Dial(); err != nil {
		return ""
	}

	defer func() { _ = client.Close() }()

	_, _ = client.Probe()

	raw, err := client.SendCommand("getpdo CurrentSystemConfiguration")
	if err != nil {
		return ""
	}

	return strings.TrimSpace(raw)
}

// ReadInterception returns the address to which the speaker's /etc/hosts or
// AfterTouch's DNS hook redirects the Bose hosts, or "" if there is none.
func (m *Manager) ReadInterception(deviceIP string) string {
	if m.NewSSH == nil {
		return ""
	}

	out, err := m.NewSSH(deviceIP).Run("cat /etc/hosts /etc/resolv.conf 2>/dev/null; true")
	if err != nil {
		return ""
	}

	if ip := hostsRedirect(out); ip != "" {
		return ip
	}

	if servers, marked := nameservers(out); marked && len(servers) > 0 {
		return servers[0]
	}

	return ""
}
