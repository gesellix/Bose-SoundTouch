package handlers

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/setup"
)

const (
	// caCleanupDelay gives the speakers time to restart before the previous CA
	// is removed from them.
	caCleanupDelay = 5 * time.Minute

	caCleanupInterval = time.Hour

	// caCleanupGiveUp ends the search for speakers that never come back.
	caCleanupGiveUp = 30 * 24 * time.Hour

	// ownSpeakerRestartDelay lets the response reach the browser before the
	// speaker that runs AfterTouch restarts.
	ownSpeakerRestartDelay = 3 * time.Second

	caSpeakerConcurrency = 4
)

var errCARotationRunning = errors.New("the CA is already being replaced")

// caSpeaker is a known speaker and what became of it in one step.
type caSpeaker struct {
	name, ip string
	err      error
	outcome  caOutcome
}

type caOutcome int

const (
	caUnaffected  caOutcome = iota // doesn't use our CA
	caUnreachable                  // no SSH
	caFailed                       // see err
	caDone
)

// caRotationPending reports whether a new CA is prepared but not in use yet.
func (s *Server) caRotationPending() bool {
	return s.sm != nil && s.sm.Crypto != nil && s.sm.Crypto.NextCACert() != nil
}

// rotateCA replaces AfterTouch's CA, here and on the speakers:
//
//  1. Install the new CA on the speakers, next to the current one.
//  2. Switch the server certificate to the new CA.
//  3. Restart these speakers.
//  4. Remove the old CA from them (later, see StartCARotationCleanup).
//
// If step 1 fails on a speaker, it stops there, and the current CA stays in
// use. The same applies to unreachable speakers, unless skipUnreachable is set.
// Calling it again continues with the same new CA.
func (s *Server) rotateCA(skipUnreachable bool) (string, error) {
	if s.sm == nil || s.sm.Crypto == nil {
		return "", errors.New("AfterTouch has no CA of its own")
	}

	if !s.caRotation.TryLock() {
		return "", errCARotationRunning
	}
	defer s.caRotation.Unlock()

	crypto := s.sm.Crypto

	current, err := os.ReadFile(crypto.GetCACertPath())
	if err != nil {
		return "", fmt.Errorf("read the current CA: %w", err)
	}

	currentCert := crypto.CACert()
	if currentCert == nil {
		return "", errors.New("the current CA certificate is damaged")
	}

	next, err := crypto.PrepareNextCA()
	if err != nil {
		return "", fmt.Errorf("create the new CA: %w", err)
	}

	nextCert := crypto.NextCACert()

	both := append(append([]byte{}, current...), next...)

	speakers, err := s.forEachSpeaker(func(ip string) (caOutcome, error) {
		cas := s.sm.ReadSpeakerCAs(ip)

		switch {
		case !cas.Reachable:
			return caUnreachable, nil
		case !cas.Trusts(currentCert) && !cas.Trusts(nextCert):
			return caUnaffected, nil
		case cas.Trusts(currentCert) && cas.Trusts(nextCert):
			return caDone, nil
		}

		_, installErr := s.sm.TrustCACertFromBytes(ip, both)

		return caDone, installErr
	})
	if err != nil {
		return "", err
	}

	if failed := speakers.describe(caFailed); failed != "" {
		return "", fmt.Errorf("nothing has changed yet, the current CA stays in use. Installing the new CA failed on: %s", failed)
	}

	unreachable := speakers.describe(caUnreachable)
	if unreachable != "" && !skipUnreachable {
		return "", fmt.Errorf("nothing has changed yet, the current CA stays in use. Not reachable over SSH: %s. "+
			"Switch on the speaker and enable SSH, then try again. To continue without it, refresh the Health tab", unreachable)
	}

	if err := crypto.ActivateNextCA(); err != nil {
		return "", err
	}

	log.Printf("[TLS] Replaced the CA. Updated speakers: %s. Skipped: %s",
		sanitizeLog(orNone(speakers.describe(caDone))), sanitizeLog(orNone(unreachable)))

	restartFailed := s.restartSpeakers(speakers)

	msg := fmt.Sprintf("The new CA is in use, valid until %s.", nextCert.NotAfter.UTC().Format("2006-01-02"))
	if done := speakers.describe(caDone); done != "" {
		msg += fmt.Sprintf(" Installed on: %s. These speakers are restarting.", done)
	}

	if restartFailed != "" {
		msg += fmt.Sprintf(" Please restart these yourself: %s.", restartFailed)
	}

	if unreachable != "" {
		msg += fmt.Sprintf(" Still without the new CA: %s.", unreachable)
	}

	return msg, nil
}

// restartSpeakers restarts the updated speakers, so that they load the new CA.
// It returns those where that failed. A speaker that runs AfterTouch itself
// comes last, because its restart ends this process.
func (s *Server) restartSpeakers(speakers caSpeakers) string {
	var (
		failed caSpeakers
		mu     sync.Mutex
		wg     sync.WaitGroup
	)

	for _, sp := range speakers {
		if sp.outcome != caDone {
			continue
		}

		if isOwnAddress(sp.ip) {
			defer time.AfterFunc(ownSpeakerRestartDelay, func() {
				if _, err := s.sm.Reboot(sp.ip, setup.RebootMethodSSH); err != nil {
					log.Printf("[TLS] Failed to restart %s: %v", sanitizeLog(sp.name), err)
				}
			})

			continue
		}

		wg.Go(func() {
			if _, err := s.sm.Reboot(sp.ip, setup.RebootMethodSSH); err != nil {
				mu.Lock()
				defer mu.Unlock()

				sp.outcome, sp.err = caFailed, err
				failed = append(failed, sp)
			}
		})
	}

	wg.Wait()

	return failed.describe(caFailed)
}

// StartCARotationCleanup finishes CA replacements in the background: it removes
// the previous CA from the speakers, and installs the new one on those that
// were skipped. It picks up where it left off after a restart of the service.
func (s *Server) StartCARotationCleanup() {
	if s.sm == nil || s.sm.Crypto == nil {
		return
	}

	go func() {
		var lastAttempt time.Time

		for {
			time.Sleep(time.Minute)

			previous, replacedAt := s.sm.Crypto.PreviousCACert()
			if previous == nil || !caCleanupDue(replacedAt, lastAttempt, time.Now()) {
				continue
			}

			lastAttempt = time.Now()

			s.cleanUpPreviousCA(lastAttempt)
		}
	}()
}

// caCleanupDue is true once the speakers had time to restart, then hourly.
func caCleanupDue(replacedAt, lastAttempt, now time.Time) bool {
	if now.Sub(replacedAt) < caCleanupDelay {
		return false
	}

	return lastAttempt.Before(replacedAt) || now.Sub(lastAttempt) >= caCleanupInterval
}

func (s *Server) cleanUpPreviousCA(now time.Time) {
	if !s.caRotation.TryLock() {
		return
	}
	defer s.caRotation.Unlock()

	crypto := s.sm.Crypto
	current := crypto.CACert()
	previous, replacedAt := crypto.PreviousCACert()

	if current == nil || previous == nil {
		return
	}

	speakers, err := s.forEachSpeaker(func(ip string) (caOutcome, error) {
		cas := s.sm.ReadSpeakerCAs(ip)

		switch {
		case !cas.Reachable:
			return caUnreachable, nil
		case !cas.Trusts(current) && !cas.Trusts(previous):
			return caUnaffected, nil
		case cas.Trusts(current) && cas.Installed() <= 1:
			return caDone, nil
		}

		if !cas.Trusts(current) {
			log.Printf("[TLS] Installing the new CA on %s, which missed the replacement. Restart the speaker if it still rejects HTTPS connections.", sanitizeLog(ip))
		}

		_, err := s.sm.TrustCACert(ip)

		return caDone, err
	})
	if err != nil {
		log.Printf("[TLS] Failed to remove the previous CA from the speakers: %v", err)
		return
	}

	failed, unreachable := speakers.describe(caFailed), speakers.describe(caUnreachable)
	if failed != "" {
		log.Printf("[TLS] Failed to update the CA, will retry: %s", sanitizeLog(failed))
	}

	if (failed != "" || unreachable != "") && now.Sub(replacedAt) < caCleanupGiveUp {
		return
	}

	if err := crypto.ForgetPreviousCA(); err != nil {
		log.Printf("[TLS] Failed to remove the previous CA: %v", err)
		return
	}

	log.Printf("[TLS] The CA replacement is complete. Speakers never reached: %s", sanitizeLog(orNone(unreachable)))
}

type caSpeakers []caSpeaker

// describe lists the speakers with the given outcome, "" if there are none.
func (l caSpeakers) describe(outcome caOutcome) string {
	var names []string

	for _, sp := range l {
		if sp.outcome != outcome {
			continue
		}

		name := sp.name
		if sp.err != nil {
			name += fmt.Sprintf(" (%v)", sp.err)
		}

		names = append(names, name)
	}

	return strings.Join(names, ", ")
}

// forEachSpeaker runs step for every known speaker, a few at a time.
func (s *Server) forEachSpeaker(step func(ip string) (caOutcome, error)) (caSpeakers, error) {
	devices, err := s.ds.ListAllDevices()
	if err != nil {
		return nil, fmt.Errorf("list speakers: %w", err)
	}

	// The same speaker can be filed under more than one account.
	seen := make(map[string]bool)

	var speakers caSpeakers

	for i := range devices {
		dev := &devices[i]
		if dev.IPAddress == "" || seen[dev.IPAddress] {
			continue
		}

		seen[dev.IPAddress] = true

		name := dev.Name
		if name == "" {
			name = dev.IPAddress
		}

		speakers = append(speakers, caSpeaker{name: name, ip: dev.IPAddress})
	}

	var wg sync.WaitGroup

	slots := make(chan struct{}, caSpeakerConcurrency)

	for i := range speakers {
		sp := &speakers[i]

		wg.Go(func() {
			slots <- struct{}{}

			defer func() { <-slots }()

			sp.outcome, sp.err = step(sp.ip)
			if sp.err != nil {
				sp.outcome = caFailed
			}
		})
	}

	wg.Wait()

	return speakers, nil
}

func isOwnAddress(ip string) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}

	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}

	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.Equal(parsed) {
			return true
		}
	}

	return false
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}

	return s
}
