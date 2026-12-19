package setup

import (
	"net"
	"net/url"
	"slices"
	"strings"
)

const resolvConfMarker = "# Priority nameserver for Bose service redirection"

// Bose hosts that the deprecated /etc/hosts migration redirects.
var migratedHostsDomains = []string{
	"streaming.bose.com",
	"updates.bose.com",
	"stats.bose.com",
	"bmx.bose.com",
}

// checkInterception finds out whether the speaker's /etc/hosts and
// /etc/resolv.conf redirect the Bose hosts, and whether to this AfterTouch or
// to another server. legacyHook tells whether the hook file of older AfterTouch
// releases exists.
func (m *Manager) checkInterception(summary *MigrationSummary, hosts string, legacyHook bool) {
	if ip := hostsRedirect(hosts); ip != "" {
		if m.isOtherServer(summary, ip) {
			summary.InterceptedBy = ip
		} else {
			summary.HostsMigrated = summary.CACertTrusted
		}
	}

	servers, marked := nameservers(summary.CurrentResolvConf)

	switch {
	case marked && len(servers) > 0 && m.isOtherServer(summary, servers[0]):
		// /etc/hosts comes before DNS
		if summary.InterceptedBy == "" && !summary.HostsMigrated {
			summary.InterceptedBy = servers[0]
		}
	case marked, legacyHook, slices.ContainsFunc(servers, func(s string) bool { return m.isThisServer(summary, s) }):
		summary.ResolvMigrated = summary.CACertTrusted
	}
}

// isThisServer reports whether address is the one under which the speaker
// reaches this AfterTouch.
func (m *Manager) isThisServer(summary *MigrationSummary, address string) bool {
	if address == "" {
		return false
	}

	if address == summary.targetIP {
		return true
	}

	u, err := url.Parse(m.ServerURL)

	return err == nil && address == u.Hostname()
}

// isOtherServer reports whether address certainly belongs to another server.
// It is false when there's no telling: if the speaker couldn't look up this
// AfterTouch's address, or for a loopback address, which is the speaker itself.
func (m *Manager) isOtherServer(summary *MigrationSummary, address string) bool {
	ip, own := net.ParseIP(address), net.ParseIP(summary.targetIP)
	if ip == nil || own == nil || ip.IsLoopback() || own.IsLoopback() {
		return false
	}

	return !m.isThisServer(summary, address)
}

// hostsRedirect returns the address that an /etc/hosts file has for the first
// Bose host in it.
func hostsRedirect(hosts string) string {
	for line := range strings.Lines(hosts) {
		line, _, _ = strings.Cut(line, "#")

		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		if slices.ContainsFunc(fields[1:], func(name string) bool { return slices.Contains(migratedHostsDomains, name) }) {
			return fields[0]
		}
	}

	return ""
}

// nameservers returns the nameservers in a resolv.conf. If AfterTouch's hook
// added one, marked is true and only those after the marker are returned.
func nameservers(resolvConf string) (servers []string, marked bool) {
	if _, after, found := strings.Cut(resolvConf, resolvConfMarker); found {
		resolvConf, marked = after, true
	}

	for line := range strings.Lines(resolvConf) {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "nameserver" {
			servers = append(servers, fields[1])
		}
	}

	return servers, marked
}
