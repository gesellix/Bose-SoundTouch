package health

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"strings"

	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

// CheckIDSpeakerCABundle is the registry ID of the speaker CA bundle
// integrity check.
const CheckIDSpeakerCABundle = "speaker_ca_bundle"

// FixIDRestoreAndInjectCA is the registry ID of the fix that restores
// the .original factory backup and re-injects the AfterTouch CA.
// Used when check (1) — original certs still present — fails.
const FixIDRestoreAndInjectCA = "restore_and_inject_ca"

// FixIDInjectCACert is the registry ID of the fix that injects the
// AfterTouch CA into the speaker's bundle.
// Used when check (2) — AfterTouch CA present — fails.
const FixIDInjectCACert = "inject_ca_cert"

// FixIDRemoveOtherCAs is the registry ID of the fix that removes the CAs
// of other AfterTouch instances from a speaker.
const FixIDRemoveOtherCAs = "remove_other_cas"

// caLabel is the AfterTouch sentinel written by TrustCACertFromBytes.
// Keep in sync with setup.CALabel in pkg/service/setup/setup.go.
// The health package deliberately avoids importing setup to keep its
// transitive dependency surface small.
const caLabel = "# AfterTouch"

// RegisterSpeakerCABundleCheck registers a per-device health check that
// verifies the integrity of the CA bundle on each speaker. probeFn must
// return the live bundle content, the .original backup content, and
// whether SSH succeeded. An empty bundle string means the file was
// absent on the device. ownCAFn returns the CA in use, knownCAsFn every
// CA this AfterTouch has or had.
func RegisterSpeakerCABundleCheck(
	r *Registry,
	ds *datastore.DataStore,
	probeFn func(deviceIP string) (current, original string, sshOK bool),
	ownCAFn func() *x509.Certificate,
	knownCAsFn func() []*x509.Certificate,
) {
	r.Register(Check{
		ID:    CheckIDSpeakerCABundle,
		Title: "Speaker CA bundle integrity",
		Run: func() []Finding {
			return runSpeakerCABundleCheck(ds, probeFn, ownCAFn, knownCAsFn)
		},
	})
}

func runSpeakerCABundleCheck(
	ds *datastore.DataStore,
	probeFn func(deviceIP string) (current, original string, sshOK bool),
	ownCAFn func() *x509.Certificate,
	knownCAsFn func() []*x509.Certificate,
) []Finding {
	if ds == nil {
		return nil
	}

	devices, err := ds.ListAllDevices()
	if err != nil {
		return []Finding{{
			Severity: SeverityError,
			Message:  "Could not enumerate devices: " + err.Error(),
		}}
	}

	ownCA := &x509.Certificate{}

	if ownCAFn != nil {
		if ca := ownCAFn(); ca != nil {
			ownCA = ca
		}
	}

	var known []*x509.Certificate
	if knownCAsFn != nil {
		known = knownCAsFn()
	}

	var findings []Finding

	for i := range devices {
		dev := &devices[i]
		if dev.IPAddress == "" {
			continue
		}

		current, original, sshOK := probeFn(dev.IPAddress)

		target := Target{Account: dev.AccountID, Device: dev.DeviceID}
		name := displayName(dev.Name, dev.DeviceID)

		if !sshOK {
			findings = append(findings, Finding{
				Severity: SeverityInfo,
				Target:   target,
				Message:  fmt.Sprintf("Device %s: SSH unavailable — CA bundle integrity cannot be verified", name),
				Details:  "SSH access is required to inspect the on-device CA bundle. Enable SSH via USB stick or the remote_services panel, run the check again, then disable it.",
			})

			continue
		}

		// Check (1): every PEM block from .original must be present in current.
		if original == "" {
			findings = append(findings, Finding{
				Severity: SeverityWarning,
				Target:   target,
				Message:  fmt.Sprintf("Device %s: original CA bundle backup not found on speaker", name),
				Details:  "The .original backup is created by `setup install-ca` on first injection. Run `soundtouch-cli setup install-ca` to inject the AfterTouch CA and establish the backup in one step.",
			})
			// Fall through to check (2) — we still know whether the AfterTouch CA
			// is in the current bundle even without the backup.
		} else {
			missing := missingPEMBlocks(original, stripCALabel(current))
			if len(missing) > 0 {
				findings = append(findings, Finding{
					Severity: SeverityError,
					Target:   target,
					Message: fmt.Sprintf(
						"Device %s: %d original CA certificate(s) missing from current bundle",
						name, len(missing),
					),
					Details: "The live CA bundle has fewer certificates than the factory backup. " +
						"External HTTPS connections (Spotify, Amazon Music, firmware updates) may fail. " +
						"Use the fix to restore the factory bundle and re-inject the AfterTouch CA.",
					QuickFixes: []QuickFix{{
						ID:    FixIDRestoreAndInjectCA,
						Label: "Restore original bundle and re-inject AfterTouch CA",
						Confirm: fmt.Sprintf(
							"This will overwrite the live CA bundle on speaker %s with its factory backup, "+
								"then re-inject the AfterTouch CA. SSH access is required.",
							name,
						),
					}},
				})
			}
		}

		// Check (2): AfterTouch CA must be present in the current bundle.
		if !strings.Contains(current, caLabel) {
			findings = append(findings, Finding{
				Severity: SeverityError,
				Target:   target,
				Message:  fmt.Sprintf("Device %s: AfterTouch CA certificate not found in speaker's bundle", name),
				Details: "Without the AfterTouch CA, the speaker will reject AfterTouch's TLS certificate " +
					"and migration is effectively inactive. Use the fix to install the CA.",
				QuickFixes: []QuickFix{{
					ID:    FixIDInjectCACert,
					Label: "Install AfterTouch CA on speaker",
					Confirm: fmt.Sprintf(
						"This will inject the AfterTouch CA certificate into the CA bundle on speaker %s. SSH access is required.",
						name,
					),
				}},
			})

			continue
		}

		// Check (3): it must be the CA in use, not one that was replaced since.
		if _, trusted := pemDERSet(current)[string(ownCA.Raw)]; len(ownCA.Raw) > 0 && !trusted {
			findings = append(findings, Finding{
				Severity: SeverityWarning,
				Target:   target,
				Message:  fmt.Sprintf("Device %s: the speaker has the CA of another AfterTouch, but not this one's", name),
				Details: "The CA was probably replaced while the speaker wasn't reachable, or the speaker belongs to another AfterTouch. " +
					"It rejects HTTPS connections to this AfterTouch. Use the fix to install the current CA, then restart the speaker.",
				QuickFixes: []QuickFix{{
					ID:    FixIDInjectCACert,
					Label: "Install the current CA on speaker",
					Confirm: fmt.Sprintf(
						"This will add the AfterTouch CA certificate to the CA bundle on speaker %s. SSH access is required.",
						name,
					),
				}},
			})
		}

		// Check (4): CAs of other AfterTouch instances. Only the operator
		// knows whether the speaker still needs them.
		if others := unknownCAs(current, known); len(known) > 0 && len(others) > 0 {
			list := strings.Join(others, "; ")

			findings = append(findings, Finding{
				Severity: SeverityInfo,
				Target:   target,
				Message:  fmt.Sprintf("Device %s: trusts %d CA(s) of another AfterTouch", name, len(others)),
				Details: "Nothing is wrong if you use the speaker with more than one AfterTouch. Otherwise they are probably left over from an earlier installation and can be removed. " +
					"Found: " + list + ".",
				QuickFixes: []QuickFix{{
					ID:    FixIDRemoveOtherCAs,
					Label: "Remove them from the speaker",
					Confirm: fmt.Sprintf(
						"Speaker %s will then reject HTTPS connections to any other AfterTouch. This removes: %s. SSH access is required.",
						name, list,
					),
				}},
			})
		}
	}

	return findings
}

// unknownCAs describes the AfterTouch CAs in bundle that are not among
// known. The host name is only in CAs created since v0.144.0.
func unknownCAs(bundle string, known []*x509.Certificate) []string {
	var out []string

	seen := map[string]bool{}
	for _, ca := range known {
		seen[string(ca.Raw)] = true
	}

	parts := strings.Split(bundle, caLabel)

	for i := 1; i < len(parts)-1; i += 2 {
		for rest := []byte(parts[i]); ; {
			var block *pem.Block

			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}

			ca, err := x509.ParseCertificate(block.Bytes)
			if err != nil || seen[string(ca.Raw)] {
				continue
			}

			seen[string(ca.Raw)] = true

			host := "unknown host"
			if len(ca.Subject.OrganizationalUnit) > 0 {
				host = "host " + ca.Subject.OrganizationalUnit[0]
			}

			fingerprint := sha256.Sum256(ca.Raw)
			out = append(out, fmt.Sprintf("%s, created %s, SHA-256 %x",
				host, ca.NotBefore.UTC().Format("2006-01-02"), fingerprint[:4]))
		}
	}

	return out
}

// stripCALabel removes AfterTouch-labelled blocks from bundle so that
// the containment check compares only the original factory entries.
// This mirrors the sentinel-scan in setup.stripAfterTouchEntries without
// importing that package.
func stripCALabel(bundle string) string {
	var out strings.Builder

	inBlock := false

	for _, line := range strings.Split(bundle, "\n") {
		if line == caLabel {
			inBlock = !inBlock
			continue
		}

		if !inBlock {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}

	return out.String()
}

// missingPEMBlocks returns the number of PEM blocks present in want that
// are absent from have. Comparison is by raw DER bytes so header
// differences (e.g. different Proc-Type lines) are ignored.
func missingPEMBlocks(want, have string) [][]byte {
	haveSet := pemDERSet(have)

	var missing [][]byte

	rest := []byte(want)

	for {
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}

		if _, ok := haveSet[string(block.Bytes)]; !ok {
			missing = append(missing, block.Bytes)
		}
	}

	return missing
}

// pemDERSet decodes all PEM blocks from s and returns a set of their
// DER (raw Bytes) values for O(1) membership tests.
func pemDERSet(s string) map[string]struct{} {
	set := make(map[string]struct{})
	rest := []byte(s)

	for {
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}

		set[string(block.Bytes)] = struct{}{}
	}

	return set
}
