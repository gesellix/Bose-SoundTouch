// Command mock-speaker runs a stateful fake SoundTouch speaker for the .http
// integration suite (`make test-http-client`). It answers the :8090 routes
// the service uses while pairing a speaker with an account, and after
// /setMargeAccount it registers with the new account and applies the presets
// from that account's /full, like an ST10 on firmware 27.0.6. See
// pkg/testutils/speaker for the behaviour and tests/integration/http-client/
// pair_account_live.http for the flow it serves.
//
// Every flag can also be set through the environment variable named in its
// help text. Example:
//
//	mock-speaker -marge-url http://localhost:8000 -ip 127.0.0.1 -account 7654323
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/testutils/speaker"
)

func main() {
	port := flag.Int("port", 8090, "port to listen on (the speaker's API is on 8090)")
	deviceID := flag.String("device-id", env("SPEAKER_DEVICE_ID", "B05ECAF1"), "device ID, also used as MAC (SPEAKER_DEVICE_ID)")
	name := flag.String("name", env("SPEAKER_NAME", "SoundTouch-10"), "speaker name (SPEAKER_NAME)")
	account := flag.String("account", env("SPEAKER_ACCOUNT", ""), "account the speaker starts paired with, empty for unpaired (SPEAKER_ACCOUNT)")
	margeURL := flag.String("marge-url", env("SPEAKER_MARGE_URL", "http://soundtouch-service:8000"), "service base URL the speaker talks to (SPEAKER_MARGE_URL)")
	ip := flag.String("ip", env("SPEAKER_IP", ""), "IP address /info reports; empty picks the first non-loopback IPv4 (SPEAKER_IP)")
	presetsFile := flag.String("presets", env("SPEAKER_PRESETS", ""), "initial presets, a file in the speaker's /presets format; empty uses the built-in two TuneIn stations (SPEAKER_PRESETS)")
	serial := flag.String("serial", env("SPEAKER_SERIAL", "K12347"), "SCM serial number (SPEAKER_SERIAL)")
	productSerial := flag.String("product-serial", env("SPEAKER_PRODUCT_SERIAL", "237985"), "product serial number (SPEAKER_PRODUCT_SERIAL)")

	flag.Parse()

	addr := *ip
	if addr == "" {
		detected, err := firstIPv4()
		if err != nil {
			log.Fatalf("detect IP: %v (set -ip)", err)
		}

		addr = detected
	}

	var presets []models.Preset

	if *presetsFile != "" {
		data, err := os.ReadFile(*presetsFile)
		if err != nil {
			log.Fatalf("read presets: %v", err)
		}

		presets, err = speaker.ParsePresets(data)
		if err != nil {
			log.Fatalf("parse presets: %v", err)
		}
	}

	s, err := speaker.New(speaker.Config{
		DeviceID:            *deviceID,
		Name:                *name,
		AccountID:           *account,
		MargeURL:            *margeURL,
		IPAddress:           addr,
		SerialNumber:        *serial,
		ProductSerialNumber: *productSerial,
		Presets:             presets,
	})
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("Starting mock speaker %s at %s:%d (account %q, marge %s)",
		sanitizeLog(*deviceID), sanitizeLog(addr), *port, sanitizeLog(*account), sanitizeLog(*margeURL))

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Plaintext HTTP is intentional: speakers serve :8090 without TLS, and
	// this mock only runs on the loopback / CI compose network.
	// nosemgrep: go.lang.security.audit.net.use-tls.use-tls
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}

	return fallback
}

// firstIPv4 returns the first non-loopback IPv4 address, which inside a
// compose container is its address on the test network.
func firstIPv4() (string, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}

	for _, a := range addrs {
		if ipNet, ok := a.(*net.IPNet); ok && !ipNet.IP.IsLoopback() {
			if v4 := ipNet.IP.To4(); v4 != nil {
				return v4.String(), nil
			}
		}
	}

	return "", errors.New("no non-loopback IPv4 address")
}

func sanitizeLog(s string) string {
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\r`)

	return s
}
