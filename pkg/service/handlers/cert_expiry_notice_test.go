package handlers

import (
	"crypto/x509"
	"strings"
	"testing"
	"time"
)

func TestCertExpiryNotices(t *testing.T) {
	now := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	in := func(days int) *x509.Certificate {
		return &x509.Certificate{NotAfter: now.AddDate(0, 0, days)}
	}

	cases := []struct {
		name               string
		ca, server         *x509.Certificate
		wantCA, wantServer string // dismissSuffix prefix, "" = no notice
	}{
		{"nothing loaded", nil, nil, "", ""},
		{"all fine", in(3000), in(300), "", ""},
		{"server renewal due, not overdue", in(3000), in(20), "", ""},
		{"server renewal overdue", in(3000), in(10), "", "-soon-"},
		{"server expired", in(3000), in(-1), "", "-expired-"},
		{"CA expires soon", in(20), in(20), "-soon-", ""},
		{"CA ends together with the server cert", in(5), in(5), "-soon-", ""},
		{"CA expired", in(-1), in(-1), "-expired-", ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			check := func(label, want string, got certNotice) {
				if (got.message != "") != (want != "") || !strings.HasPrefix(got.dismissSuffix, want) {
					t.Errorf("%s notice: want %q, got %+v", label, want, got)
				}
			}

			check("CA", c.wantCA, caExpiryNotice(c.ca, c.server, now))
			check("server", c.wantServer, serverCertExpiryNotice(c.ca, c.server, now))
		})
	}
}

// Dismissing "expires soon" must not hide the later "has expired".
func TestCertExpiryNotice_DismissalIsPerStage(t *testing.T) {
	s := newAnnouncementsTestServer(t)
	ca := &x509.Certificate{NotAfter: time.Now().Add(24 * time.Hour)}

	// The notice itself, with a CA whose expiry the test controls.
	original := announcements

	t.Cleanup(func() { announcements = original })

	announcements = []Announcement{certExpiryAnnouncement("ca-cert-expiry",
		func(_, _ *x509.Certificate, now time.Time) certNotice { return caExpiryNotice(ca, nil, now) })}

	active := func() string {
		_, app := listAnnouncements(t, s, announcementTargetApp)
		_, admin := listAnnouncements(t, s, announcementTargetAdmin)

		if len(app) != len(admin) {
			t.Fatalf("notice differs between player and admin area: %+v vs. %+v", app, admin)
		}

		if len(app) == 0 {
			return ""
		}

		return app[0].ID
	}

	soon := active()
	if !strings.HasPrefix(soon, "ca-cert-expiry-soon-") {
		t.Fatalf("expected the CA notice, got %q", soon)
	}

	if err := s.RecordDismissal(soon); err != nil {
		t.Fatal(err)
	}

	if got := active(); got != "" {
		t.Errorf("notice still active after dismissal: %q", got)
	}

	ca.NotAfter = time.Now().Add(-time.Minute)

	if got := active(); !strings.HasPrefix(got, "ca-cert-expiry-expired-") {
		t.Errorf("expected the expired notice despite the earlier dismissal, got %q", got)
	}
}
