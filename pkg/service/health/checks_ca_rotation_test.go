package health

import (
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/certmanager"
	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

func TestSpeakerCABundle_ReportsAReplacedCA(t *testing.T) {
	ds := datastore.NewDataStore(t.TempDir())
	_ = ds.Initialize()

	if err := ds.SaveDeviceInfo("default", "DEVICEID01", &models.ServiceDeviceInfo{DeviceID: "DEVICEID01", IPAddress: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}

	later := time.Now().Add(1000 * 24 * time.Hour)
	factory, installed, other := buildCA(t, time.Now(), later), buildCA(t, time.Now(), later), buildCA(t, time.Now(), later)

	toPEM := func(c *x509.Certificate) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	original := toPEM(factory)
	current := original + caLabel + "\n" + toPEM(installed) + caLabel + "\n"
	probe := func(string) (string, string, bool) { return current, original, true }

	run := func(own *x509.Certificate) []Finding {
		return runSpeakerCABundleCheck(ds, probe, func() *x509.Certificate { return own }, nil)
	}

	if got := run(installed); len(got) != 0 {
		t.Errorf("speaker has the CA in use, got %+v", got)
	}

	if got := run(nil); len(got) != 0 {
		t.Errorf("own CA unknown, got %+v", got)
	}

	got := run(other)
	if len(got) != 1 || got[0].Severity != SeverityWarning || got[0].QuickFixes[0].ID != FixIDInjectCACert {
		t.Errorf("expected a warning with a fix, got %+v", got)
	}
}

func TestCAExpiry_OffersToContinueAPendingReplacement(t *testing.T) {
	for _, pending := range []bool{false, true} {
		r := NewRegistry()
		ca := buildCA(t, time.Now(), time.Now().Add(1000*24*time.Hour))
		RegisterCACertExpiryCheck(r, func() *x509.Certificate { return ca }, nil, func() bool { return pending })

		findings := r.RunAll()[0].Findings
		if (len(findings) == 1) != pending {
			t.Errorf("pending=%v: got %+v", pending, findings)
		}

		if pending && len(findings[0].QuickFixes) != 2 {
			t.Errorf("expected both ways to continue, got %+v", findings[0].QuickFixes)
		}
	}
}

func TestSpeakerCABundle_ListsCAsOfOtherInstances(t *testing.T) {
	ds := datastore.NewDataStore(t.TempDir())
	_ = ds.Initialize()

	if err := ds.SaveDeviceInfo("default", "DEVICEID01", &models.ServiceDeviceInfo{DeviceID: "DEVICEID01", IPAddress: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}

	newCA := func(host string) *x509.Certificate {
		cm := certmanager.NewCertificateManager(t.TempDir())
		cm.CommonName = host

		if err := cm.EnsureCA(); err != nil {
			t.Fatal(err)
		}

		return cm.CACert()
	}

	factory, own, replaced, other := newCA("factory"), newCA("own"), newCA("own"), newCA("other-host")

	toPEM := func(c *x509.Certificate) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	original := toPEM(factory)

	run := func(installed ...*x509.Certificate) []Finding {
		current := original + caLabel + "\n"
		for _, c := range installed {
			current += toPEM(c)
		}

		current += caLabel + "\n"

		return runSpeakerCABundleCheck(ds,
			func(string) (string, string, bool) { return current, original, true },
			func() *x509.Certificate { return own },
			func() []*x509.Certificate { return []*x509.Certificate{own, replaced} })
	}

	if got := run(own, replaced); len(got) != 0 {
		t.Errorf("all CAs are ours, got %+v", got)
	}

	got := run(own, other)
	if len(got) != 1 || got[0].Severity != SeverityInfo || got[0].QuickFixes[0].ID != FixIDRemoveOtherCAs {
		t.Fatalf("expected an info with a fix, got %+v", got)
	}

	// The operator decides by this, so it has to be in the confirmation too.
	for _, text := range []string{got[0].Details, got[0].QuickFixes[0].Confirm} {
		if !strings.Contains(text, "other-host") || !strings.Contains(text, other.NotBefore.UTC().Format("2006-01-02")) {
			t.Errorf("doesn't say whose CA it is: %s", text)
		}
	}
}
