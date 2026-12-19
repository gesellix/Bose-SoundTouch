package handlers

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/discovery"
)

const (
	defaultDNSBindAddr      = ":53"
	defaultDNSRetryInterval = 30 * time.Second
)

// dnsConfig is everything the DNS server depends on. A change needs a restart.
type dnsConfig struct {
	bind      string
	upstream  string
	serverURL string
}

// SetDNSSettings applies the DNS settings, and starts, restarts or stops the
// DNS server if needed. If it can't start, for example because the network isn't
// up yet, it is retried in the background. DNS stays enabled in the settings.
func (s *Server) SetDNSSettings(enabled bool, upstream, bind string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if bind == "" {
		bind = defaultDNSBindAddr
	}

	upstreams := parseUpstreamDNS(upstream)

	// Try to get system DNS if none provided
	if enabled && len(upstreams) == 0 {
		upstreams = getSystemDNS()
		if len(upstreams) > 0 {
			log.Printf("[DNS] Using system DNS servers from /etc/resolv.conf: %v", upstreams)
		}
	}

	s.dnsEnabled = enabled
	s.dnsBindAddr = bind
	s.dnsUpstream = upstreams

	// Compare with what the server runs with, not with the previous settings:
	// the settings handler has already replaced those.
	cfg := dnsConfig{bind: bind, upstream: strings.Join(upstreams, ","), serverURL: s.serverURL}
	if enabled && s.dnsDiscovery != nil && s.dnsConfig == cfg {
		return
	}

	s.stopDNSLocked()

	if !enabled {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.dnsCancel = cancel
	s.dnsConfig = cfg

	d, err := s.openDNS(cfg)
	s.setDNSStateLocked(d, err)

	go s.runDNS(ctx, cfg, d)
}

// stopDNSLocked stops the DNS server and its retries. The caller holds s.mu.
func (s *Server) stopDNSLocked() {
	if s.dnsCancel != nil {
		s.dnsCancel()
		s.dnsCancel = nil
	}

	if s.dnsDiscovery != nil {
		log.Printf("[DNS] Stopping DNS discovery server")

		_ = s.dnsDiscovery.Shutdown()
	}

	s.dnsDiscovery = nil
	s.dnsError = ""
}

func (s *Server) setDNSStateLocked(d *discovery.DNSDiscovery, err error) {
	s.dnsDiscovery = d
	s.dnsError = ""

	if err != nil {
		s.dnsError = sanitizeErr(err)
		log.Printf("[DNS] DNS discovery server isn't running, will retry: %s", s.dnsError)
	}
}

// openDNS creates the DNS server and binds its port.
func (s *Server) openDNS(cfg dnsConfig) (*discovery.DNSDiscovery, error) {
	log.Printf("[DNS] Starting DNS discovery server on %s", sanitizeLog(cfg.bind))

	upstreams := parseUpstreamDNS(cfg.upstream)
	if len(upstreams) == 0 {
		upstreams = getSystemDNS()
	}

	if len(upstreams) == 0 {
		return nil, errors.New("upstream DNS is empty and no system DNS found")
	}

	serviceIP, err := s.resolveServerURLIP(cfg.serverURL)
	if err != nil {
		return nil, err
	}

	d := discovery.NewDNSDiscovery(upstreams, serviceIP, cfg.serverURL)
	if err := d.Listen(cfg.bind); err != nil {
		return nil, err
	}

	return d, nil
}

// runDNS serves DNS until ctx is done. d is nil if the first start failed.
func (s *Server) runDNS(ctx context.Context, cfg dnsConfig, d *discovery.DNSDiscovery) {
	// update returns false if the server was stopped in the meantime.
	update := func(d *discovery.DNSDiscovery, err error) bool {
		s.mu.Lock()
		defer s.mu.Unlock()

		if ctx.Err() != nil {
			return false
		}

		s.setDNSStateLocked(d, err)

		return true
	}

	retryInterval := s.dnsRetryInterval
	if retryInterval <= 0 {
		retryInterval = defaultDNSRetryInterval
	}

	for {
		if d != nil {
			err := d.Serve()
			_ = d.Shutdown()

			if err == nil || !update(nil, err) {
				return
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(retryInterval):
		}

		var err error

		d, err = s.openDNS(cfg)
		if !update(d, err) {
			if d != nil {
				_ = d.Shutdown()
			}

			return
		}
	}
}

// GetDNSRunning returns whether DNS discovery is active and its bind address.
func (s *Server) GetDNSRunning() (bool, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.dnsDiscovery != nil && s.dnsDiscovery.IsRunning(s.dnsBindAddr), s.dnsBindAddr
}

// dnsClientIPs returns the speakers that use the DNS server, and when they last
// did.
func (s *Server) dnsClientIPs() map[string]time.Time {
	s.mu.RLock()
	d := s.dnsDiscovery
	s.mu.RUnlock()

	if d == nil {
		return map[string]time.Time{}
	}

	return d.InterceptClientIPs()
}

// dnsStartError returns why the DNS server isn't running although it is
// enabled, or an empty string.
func (s *Server) dnsStartError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.dnsError
}
