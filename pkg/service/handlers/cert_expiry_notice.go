package handlers

import (
	"crypto/x509"
	"fmt"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/health"
)

const certRenewalDocsURL = "https://gesellix.github.io/Bose-SoundTouch/docs/guides/HTTPS-SETUP/#certificate-validity-and-renewal"

// certNotice is a certificate problem the operator has to act on. The zero
// value means there is none.
type certNotice struct {
	message string
	// dismissSuffix names the certificate and the stage, so that dismissing
	// "expires soon" doesn't hide "has expired".
	dismissSuffix string
}

// certExpiryAnnouncement builds an announcement that shows while noticeFn
// reports a problem with the given CA and server certificate (either may be nil).
func certExpiryAnnouncement(id string, noticeFn func(ca, server *x509.Certificate, now time.Time) certNotice) Announcement {
	notice := func(s *Server) certNotice {
		return noticeFn(s.loadOwnCACert(), s.servingCertificate(), time.Now())
	}

	return Announcement{
		ID:             id,
		Level:          "warning",
		Targets:        []string{announcementTargetApp, announcementTargetAdmin},
		ShowWhile:      func(s *Server) bool { return notice(s).message != "" },
		MessageFunc:    func(s *Server) string { return notice(s).message },
		DismissKeyFunc: func(s *Server) string { return id + notice(s).dismissSuffix },
		LinkText:       "What to do",
		LinkURL:        certRenewalDocsURL,
	}
}

// servingCertificate returns the HTTPS certificate being served, or nil when
// there is none (yet).
func (s *Server) servingCertificate() *x509.Certificate {
	if s.sm == nil || s.sm.Crypto == nil {
		return nil
	}

	return s.sm.Crypto.ServingCertificate()
}

// caExpiryNotice covers AfterTouch's CA. It isn't replaced automatically,
// because that restarts the speakers.
func caExpiryNotice(ca, _ *x509.Certificate, now time.Time) certNotice {
	if ca == nil || ca.NotAfter.Sub(now) > health.CAExpiryWarnThreshold {
		return certNotice{}
	}

	date := ca.NotAfter.UTC().Format("2006-01-02")

	if !now.Before(ca.NotAfter) {
		return certNotice{
			message:       fmt.Sprintf("The AfterTouch CA certificate expired on %s. Speakers reject HTTPS connections until it is replaced. The Health tab in the admin area has a button for that.", date),
			dismissSuffix: "-expired-" + date,
		}
	}

	return certNotice{
		message:       fmt.Sprintf("The AfterTouch CA certificate expires on %s. Replace it before then with the button on the Health tab in the admin area.", date),
		dismissSuffix: "-soon-" + date,
	}
}

// serverCertExpiryNotice covers the HTTPS server certificate, which AfterTouch
// renews on its own. It only speaks up when that evidently didn't work.
func serverCertExpiryNotice(ca, server *x509.Certificate, now time.Time) certNotice {
	if server == nil || server.NotAfter.Sub(now) > health.ServerCertWarnThreshold {
		return certNotice{}
	}

	// It ends together with the CA: caExpiryNotice has the right advice.
	if ca != nil && !ca.NotAfter.After(server.NotAfter) {
		return certNotice{}
	}

	date := server.NotAfter.UTC().Format("2006-01-02")

	if !now.Before(server.NotAfter) {
		return certNotice{
			message:       fmt.Sprintf("The HTTPS server certificate expired on %s and wasn't renewed. Speakers reject HTTPS connections to AfterTouch.", date),
			dismissSuffix: "-expired-" + date,
		}
	}

	return certNotice{
		message:       fmt.Sprintf("The HTTPS server certificate expires on %s and wasn't renewed automatically.", date),
		dismissSuffix: "-soon-" + date,
	}
}
