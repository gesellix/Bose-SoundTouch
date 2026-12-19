package handlers

import (
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/certmanager"
	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
	"github.com/gesellix/bose-soundtouch/pkg/service/setup"
)

const caBundlePath = "/etc/pki/tls/certs/ca-bundle.crt"

// caTestSpeaker is a speaker's file system, as far as the CA bundle goes.
type caTestSpeaker struct {
	mu         sync.Mutex
	files      map[string]string
	offline    bool
	failUpload bool
	restarts   int
	// onRestart sees the state at the time of the restart.
	onRestart func()
}

func (c *caTestSpeaker) Run(command string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	fields := strings.Fields(command)

	switch {
	case c.offline:
		return "", errors.New("connection refused")
	case strings.Contains(command, "@SSH_OK@"):
		return "@SSH_OK@\n@FILE@" + caBundlePath + "@\n" +
			base64.StdEncoding.EncodeToString([]byte(c.files[caBundlePath])) + "\n@END@\n", nil
	case strings.HasSuffix(command, "reboot"):
		c.restarts++

		if c.onRestart != nil {
			c.onRestart()
		}
	case fields[0] == "cat":
		return c.files[fields[1]], nil
	case fields[0] == "mv":
		c.files[fields[2]] = c.files[fields[1]]
		delete(c.files, fields[1])
	}

	return "", nil
}

func (c *caTestSpeaker) UploadContent(content []byte, path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.failUpload {
		return errors.New("no space left on device")
	}

	c.files[path] = string(content)

	return nil
}

func (c *caTestSpeaker) Connect() error { return nil }
func (c *caTestSpeaker) Close() error   { return nil }

type caTestSetup struct {
	*Server
	crypto               *certmanager.CertificateManager
	kitchen, bath, plain *caTestSpeaker
}

// newCATestSetup has two speakers that trust the CA, and one that doesn't use it.
func newCATestSetup(t *testing.T) caTestSetup {
	t.Helper()

	dir := t.TempDir()
	ds := datastore.NewDataStore(dir)
	_ = ds.Initialize()

	crypto := certmanager.NewCertificateManager(dir + "/certs")
	if err := crypto.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	if _, err := crypto.EnsureServerCertificate([]string{"localhost"}); err != nil {
		t.Fatal(err)
	}

	// Any valid certificate does as the factory content of the bundle.
	factory := certmanager.NewCertificateManager(dir + "/factory")
	if err := factory.EnsureCA(); err != nil {
		t.Fatal(err)
	}

	factoryPEM, err := os.ReadFile(factory.GetCACertPath())
	if err != nil {
		t.Fatal(err)
	}

	c := caTestSetup{crypto: crypto}
	speakers := map[string]*caTestSpeaker{}

	for _, sp := range []struct {
		id, name, ip string
		target       **caTestSpeaker
	}{
		{"DEVICEID01", "Kitchen", "192.0.2.11", &c.kitchen},
		{"DEVICEID02", "Bath", "192.0.2.12", &c.bath},
		{"DEVICEID03", "Plain", "192.0.2.13", &c.plain},
	} {
		*sp.target = &caTestSpeaker{files: map[string]string{caBundlePath: string(factoryPEM)}}
		speakers[sp.ip] = *sp.target

		if err := ds.SaveDeviceInfo("default", sp.id, &models.ServiceDeviceInfo{DeviceID: sp.id, Name: sp.name, IPAddress: sp.ip}); err != nil {
			t.Fatal(err)
		}
	}

	sm := setup.NewManager("http://localhost:8000", ds, crypto)
	sm.NewSSH = func(host string) setup.SSHClient { return speakers[host] }

	c.Server = NewServer(ds, sm, "http://localhost:8000", false, false, false)

	for _, ip := range []string{"192.0.2.11", "192.0.2.12"} {
		if _, err := sm.TrustCACert(ip); err != nil {
			t.Fatal(err)
		}
	}

	return c
}

// trusts checks a speaker's AfterTouch CAs: exactly want, by certificate name.
func (c caTestSetup) installed(ip string) (current, previous bool, count int) {
	cas := c.sm.ReadSpeakerCAs(ip)
	previousCA, _ := c.crypto.PreviousCACert()

	return cas.Trusts(c.crypto.CACert()), cas.Trusts(previousCA), cas.Installed()
}

func TestRotateCA(t *testing.T) {
	c := newCATestSetup(t)
	oldCA := c.crypto.CACert()
	plainBefore := c.plain.files[caBundlePath]

	c.kitchen.onRestart = func() {
		if c.crypto.CACert().Equal(oldCA) {
			t.Error("restarted before the new CA was in use")
		}

		if strings.Count(c.kitchen.files[caBundlePath], "BEGIN CERTIFICATE") != 3 {
			t.Error("the speaker should have the factory, the old and the new CA when it restarts")
		}
	}

	msg, err := c.rotateCA(false)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(msg, "Kitchen") || !strings.Contains(msg, "Bath") || strings.Contains(msg, "Plain") {
		t.Errorf("unexpected message: %s", msg)
	}

	if c.crypto.CACert().Equal(oldCA) {
		t.Fatal("the CA wasn't replaced")
	}

	if err := c.crypto.ServingCertificate().CheckSignatureFrom(c.crypto.CACert()); err != nil {
		t.Errorf("the server certificate isn't from the new CA: %v", err)
	}

	if c.kitchen.restarts != 1 || c.bath.restarts != 1 || c.plain.restarts != 0 {
		t.Errorf("restarts: %d, %d, %d; want 1, 1, 0", c.kitchen.restarts, c.bath.restarts, c.plain.restarts)
	}

	c.cleanUpPreviousCA(time.Now())

	for _, ip := range []string{"192.0.2.11", "192.0.2.12"} {
		if current, _, count := c.installed(ip); !current || count != 1 || c.sm.ReadSpeakerCAs(ip).Trusts(oldCA) {
			t.Errorf("%s should have only the new CA (current=%v, count=%d)", ip, current, count)
		}
	}

	if c.plain.files[caBundlePath] != plainBefore {
		t.Error("changed a speaker that doesn't use the CA")
	}

	if previous, _ := c.crypto.PreviousCACert(); previous != nil {
		t.Error("the cleanup is still pending")
	}
}

func TestRotateCA_StopsWhenASpeakerFails(t *testing.T) {
	cases := map[string]func(*caTestSpeaker){
		"unreachable":   func(sp *caTestSpeaker) { sp.offline = true },
		"install fails": func(sp *caTestSpeaker) { sp.failUpload = true },
	}

	for name, breakSpeaker := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCATestSetup(t)
			oldCA := c.crypto.CACert()

			breakSpeaker(c.bath)

			_, err := c.rotateCA(false)
			if err == nil || !strings.Contains(err.Error(), "Bath") {
				t.Fatalf("expected an error naming the speaker, got %v", err)
			}

			if !c.crypto.CACert().Equal(oldCA) || c.kitchen.restarts != 0 {
				t.Error("went on despite the failure")
			}

			if current, _, _ := c.installed("192.0.2.11"); !current {
				t.Error("the reachable speaker lost the current CA")
			}

			if !c.caRotationPending() {
				t.Error("the Health tab doesn't offer to continue")
			}

			// Fixed, second attempt.
			c.bath.offline, c.bath.failUpload = false, false

			if _, err := c.rotateCA(false); err != nil {
				t.Fatal(err)
			}

			if c.crypto.CACert().Equal(oldCA) || c.caRotationPending() {
				t.Error("the second attempt didn't finish")
			}
		})
	}
}

// A skipped speaker gets the new CA once it's back.
func TestRotateCA_SkippedSpeakerCatchesUp(t *testing.T) {
	c := newCATestSetup(t)
	c.bath.offline = true

	msg, err := c.rotateCA(true)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(msg, "Still without the new CA: Bath") {
		t.Errorf("unexpected message: %s", msg)
	}

	c.cleanUpPreviousCA(time.Now())

	if previous, _ := c.crypto.PreviousCACert(); previous == nil {
		t.Fatal("gave up on the unreachable speaker")
	}

	c.bath.offline = false
	c.cleanUpPreviousCA(time.Now())

	if current, _, count := c.installed("192.0.2.12"); !current || count != 1 {
		t.Errorf("the speaker didn't catch up (current=%v, count=%d)", current, count)
	}

	if previous, _ := c.crypto.PreviousCACert(); previous != nil {
		t.Error("the cleanup is still pending")
	}
}

func TestCACleanupGivesUpEventually(t *testing.T) {
	c := newCATestSetup(t)
	c.bath.offline = true

	if _, err := c.rotateCA(true); err != nil {
		t.Fatal(err)
	}

	c.cleanUpPreviousCA(time.Now().Add(31 * 24 * time.Hour))

	if previous, _ := c.crypto.PreviousCACert(); previous != nil {
		t.Error("still looking for the speaker after 31 days")
	}
}

func TestCACleanupDue(t *testing.T) {
	replaced := time.Date(2036, 1, 1, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name             string
		lastAttempt, now time.Time
		want             bool
	}{
		{"speakers still restarting", time.Time{}, replaced.Add(time.Minute), false},
		{"first attempt", time.Time{}, replaced.Add(6 * time.Minute), true},
		{"just tried", replaced.Add(6 * time.Minute), replaced.Add(7 * time.Minute), false},
		{"an hour later", replaced.Add(6 * time.Minute), replaced.Add(67 * time.Minute), true},
		{"last attempt was for an earlier replacement", replaced.Add(-time.Minute), replaced.Add(6 * time.Minute), true},
	}

	for _, tc := range cases {
		if got := caCleanupDue(replaced, tc.lastAttempt, tc.now); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
