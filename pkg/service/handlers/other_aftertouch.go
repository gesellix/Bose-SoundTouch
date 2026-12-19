package handlers

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/health"
)

// Checks whose findings are usually expected for a speaker that uses another
// AfterTouch.
var checksPerAfterTouch = []string{
	health.CheckIDSpeakerMargeURL,
	health.CheckIDRuntimeBmxURLStale,
	health.CheckIDSpeakerCABundle,
}

// addOtherAfterTouchHints tells in the findings of checksPerAfterTouch if the
// speaker uses another AfterTouch. lookup returns where that one is, or "".
func addOtherAfterTouchHints(results []health.CheckResult, lookup func(deviceIP string) string) {
	byIP := map[string][]*health.Finding{}

	for i := range results {
		if !slices.Contains(checksPerAfterTouch, results[i].ID) {
			continue
		}

		for j := range results[i].Findings {
			if f := &results[i].Findings[j]; f.Target.IP != "" {
				byIP[f.Target.IP] = append(byIP[f.Target.IP], f)
			}
		}
	}

	var wg sync.WaitGroup

	for ip, findings := range byIP {
		wg.Go(func() {
			other := lookup(ip)
			if other == "" {
				return
			}

			hint := fmt.Sprintf("This speaker seems to use another AfterTouch (%s). Please check it there. "+
				"Here, this only matters if the speaker should use this AfterTouch.", other)

			for _, f := range findings {
				f.Details = strings.TrimSpace(hint + " " + f.Details)
			}
		})
	}

	wg.Wait()
}

// otherAfterTouch returns where the AfterTouch is that the speaker uses, or ""
// if it's this one, or if there's no telling.
func (s *Server) otherAfterTouch(deviceIP string) string {
	if s.sm == nil {
		return ""
	}

	u, err := url.Parse(s.sm.ReadActiveConfig(deviceIP).MargeServerUrl)
	if err != nil {
		return ""
	}

	host := strings.ToLower(u.Hostname())
	if health.IsBoseCloudHost(host) {
		host = s.sm.ReadInterception(deviceIP)
	}

	if host == "" {
		return ""
	}

	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		if isOwnAddress(deviceIP) {
			return ""
		}

		return "on the speaker itself"
	}

	if s.mayBeOwnHost(host) {
		return ""
	}

	return host
}

// mayBeOwnHost reports whether host is this AfterTouch. It is also true if that
// can't be found out.
func (s *Server) mayBeOwnHost(host string) bool {
	if slices.ContainsFunc(s.ExpectedHosts(), func(own string) bool { return strings.EqualFold(own, host) }) {
		return true
	}

	serverURL, _ := s.GetSettings()

	own, err := s.resolveServerURLIP(serverURL)
	if err != nil {
		return true
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// An IP address is returned as it is.
	ips, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return true
	}

	return slices.ContainsFunc(ips, func(ip string) bool { return ip == own || isOwnAddress(ip) })
}
