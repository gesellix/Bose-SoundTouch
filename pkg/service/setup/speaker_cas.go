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

	own, err := os.ReadFile(m.Crypto.GetCACertPath())
	if err != nil {
		return "", fmt.Errorf("failed to read CA certificate: %w", err)
	}

	return m.updateSpeakerCAs(deviceIP, own, func(ca *x509.Certificate) bool { return !m.isOwnCA(ca) })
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

// labelledEntry is the text that holds the AfterTouch CAs in a bundle.
func labelledEntry(cas []*x509.Certificate) string {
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
