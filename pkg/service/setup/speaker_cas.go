package setup

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/certmanager"
)

// SpeakerCAs tells which CAs a speaker trusts.
type SpeakerCAs struct {
	// Reachable is false when the speaker couldn't be read over SSH.
	Reachable bool
	trusted   []*x509.Certificate
}

// Trusts reports whether the CA is in the speaker's bundle. A nil ca is not.
func (c SpeakerCAs) Trusts(ca *x509.Certificate) bool {
	return ca != nil && slices.ContainsFunc(c.trusted, ca.Equal)
}

// ReadSpeakerCAs reads the speaker's CA bundle over SSH.
func (m *Manager) ReadSpeakerCAs(deviceIP string) SpeakerCAs {
	bundle, _, sshOK := m.ProbeCABundles(deviceIP)

	return SpeakerCAs{Reachable: sshOK, trusted: certmanager.ParseCertificates([]byte(bundle))}
}

// RemoveOtherCAs leaves only this instance's CA on the speaker. The speaker
// then rejects HTTPS connections to any other AfterTouch.
func (m *Manager) RemoveOtherCAs(deviceIP string) (string, error) {
	if m.Crypto == nil {
		return "", errors.New("this AfterTouch has no CA of its own")
	}

	own := m.Crypto.CACert()
	if own == nil {
		return "", errors.New("the CA certificate is missing or damaged")
	}

	return m.updateSpeakerCAs(deviceIP, []*x509.Certificate{own}, func(ca *x509.Certificate) bool { return !m.isOwnCA(ca) })
}

// Origins of a CA, as seen by this instance.
const (
	CAOriginCurrent  = "current"  // in use
	CAOriginPrepared = "prepared" // about to replace the current one
	CAOriginReplaced = "replaced" // used before
	CAOriginOther    = "other"    // from another instance, or from before this one lost its data
)

// SpeakerCA describes an AfterTouch CA on a speaker.
type SpeakerCA struct {
	Fingerprint string    `json:"fingerprint"`
	Host        string    `json:"host,omitempty"` // only known for CAs created after v0.143.0
	Created     time.Time `json:"created"`
	ValidUntil  time.Time `json:"valid_until"`
	Expired     bool      `json:"expired"`
	Origin      string    `json:"origin"`
}

func (m *Manager) describeSpeakerCAs(bundle string) []SpeakerCA {
	var (
		current, next *x509.Certificate
		replaced      []*x509.Certificate
		described     []SpeakerCA
	)

	if m.Crypto != nil {
		current, next, replaced = m.Crypto.CACert(), m.Crypto.NextCACert(), m.Crypto.ReplacedCAs()
	}

	cas, _ := mergeCAs(labelledCAs(bundle), nil, func(*x509.Certificate) bool { return false })
	for _, ca := range cas {
		d := SpeakerCA{
			Fingerprint: certmanager.Fingerprint(ca),
			Host:        strings.Join(ca.Subject.OrganizationalUnit, ", "),
			Created:     ca.NotBefore.UTC(),
			ValidUntil:  ca.NotAfter.UTC(),
			Expired:     time.Now().After(ca.NotAfter),
			Origin:      CAOriginOther,
		}

		switch {
		case ca.Equal(current):
			d.Origin = CAOriginCurrent
		case ca.Equal(next):
			d.Origin = CAOriginPrepared
		case slices.ContainsFunc(replaced, ca.Equal):
			d.Origin = CAOriginReplaced
		}

		described = append(described, d)
	}

	return described
}

// ListAfterTouchCAs returns the CAs that AfterTouch installed on the speaker,
// from any instance. ok is false when the speaker couldn't be read over SSH.
func (m *Manager) ListAfterTouchCAs(deviceIP string) (cas []*x509.Certificate, ok bool) {
	bundle, _, sshOK := m.ProbeCABundles(deviceIP)

	cas, _ = mergeCAs(labelledCAs(bundle), nil, func(*x509.Certificate) bool { return false })

	return cas, sshOK
}

// RemoveCAs removes the given AfterTouch CAs from the speaker.
func (m *Manager) RemoveCAs(deviceIP string, remove []*x509.Certificate) (string, error) {
	return m.updateSpeakerCAs(deviceIP, nil, func(ca *x509.Certificate) bool {
		return slices.ContainsFunc(remove, ca.Equal)
	})
}

// RestoreCABundle puts the factory bundle back in place and installs the
// AfterTouch CAs again, including those of other instances.
func (m *Manager) RestoreCABundle(deviceIP string) error {
	if m.Crypto == nil {
		return errors.New("this AfterTouch has no CA of its own")
	}

	install, err := os.ReadFile(m.Crypto.GetCACertPath())
	if err != nil {
		return fmt.Errorf("failed to read CA certificate: %w", err)
	}

	bundle, _, _ := m.ProbeCABundles(deviceIP)

	keep, _ := mergeCAs(labelledCAs(bundle), nil, m.isObsoleteCA)
	for _, ca := range keep {
		install = append(install, encodeCA(ca)...)
	}

	if err = m.RestoreCABundleFromOriginal(deviceIP); err != nil {
		return err
	}

	_, err = m.TrustCACertFromBytes(deviceIP, install)

	return err
}

// isOwnCA reports whether this instance uses the CA, or is about to.
func (m *Manager) isOwnCA(ca *x509.Certificate) bool {
	return m.Crypto != nil && slices.ContainsFunc(m.Crypto.CAsInUse(), ca.Equal)
}

func (m *Manager) isRevertedCA(ca *x509.Certificate) bool {
	switch {
	case m.RevertCA != nil:
		return m.RevertCA(ca)
	case m.Crypto != nil:
		return m.isOwnCA(ca) || m.isObsoleteCA(ca)
	default:
		return true
	}
}

// isObsoleteCA reports whether no AfterTouch needs the CA anymore: it has
// expired, or this instance replaced it. Any other CA may belong to another
// AfterTouch, or to this one before its data was lost. There's no telling.
func (m *Manager) isObsoleteCA(ca *x509.Certificate) bool {
	if time.Now().After(ca.NotAfter) {
		return true
	}

	return m.Crypto != nil && slices.ContainsFunc(m.Crypto.ReplacedCAs(), ca.Equal)
}

// labelledCAs returns the CAs that AfterTouch installed, from any instance.
func labelledCAs(bundle string) []*x509.Certificate {
	parts := strings.Split(bundle, CALabel)

	var cas []*x509.Certificate

	// Parts at odd positions are between two labels. The last part isn't, even
	// if a closing label is missing.
	for i := 1; i < len(parts)-1; i += 2 {
		cas = append(cas, certmanager.ParseCertificates([]byte(parts[i]))...)
	}

	return cas
}

// mergeCAs adds install to the existing CAs, without duplicates and without
// obsolete ones. It also returns how many existing ones were dropped.
func mergeCAs(existing, install []*x509.Certificate, obsolete func(*x509.Certificate) bool) (merged []*x509.Certificate, dropped int) {
	for i, ca := range existing {
		toInstall := slices.ContainsFunc(install, ca.Equal)

		switch {
		case slices.ContainsFunc(existing[:i], ca.Equal) || !toInstall && obsolete(ca):
			dropped++
		case !toInstall: // the others are added below
			merged = append(merged, ca)
		}
	}

	for _, ca := range install {
		if !slices.ContainsFunc(merged, ca.Equal) {
			merged = append(merged, ca)
		}
	}

	return merged, dropped
}

// appendCAs puts the AfterTouch CAs at the end of a bundle that has none.
// Removing the previous entry leaves blank lines behind. They are trimmed here,
// otherwise the bundle would grow with every change.
func appendCAs(bundle string, cas []*x509.Certificate) string {
	bundle = strings.TrimRight(bundle, "\n")
	if bundle != "" {
		bundle += "\n"
	}

	return bundle + labelledEntry(cas)
}

// labelledEntry is the text that holds the AfterTouch CAs in a bundle.
func labelledEntry(cas []*x509.Certificate) string {
	if len(cas) == 0 {
		return ""
	}

	var b strings.Builder

	b.WriteString("\n" + CALabel + "\n")

	for _, ca := range cas {
		b.Write(encodeCA(ca))
	}

	b.WriteString(CALabel + "\n")

	return b.String()
}

func encodeCA(ca *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
}
