package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/service/certmanager"
	"github.com/gesellix/bose-soundtouch/pkg/service/setup"
	"github.com/urfave/cli/v2"
)

// minFingerprintLength is what list-cas prints.
const minFingerprintLength = 8

var errSpeakerCAsUnreadable = errors.New("couldn't read the speaker's CA bundle over SSH. Check `setup ssh-check`")

func setupListCAsCmd() *cli.Command {
	return &cli.Command{
		Name:   "list-cas",
		Usage:  "List the AfterTouch CAs the speaker trusts, and where they come from",
		Before: RequireHost,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "service-url", Usage: "AfterTouch base URL, to mark the CA it uses"},
			&cli.StringFlag{Name: "auth", Usage: "Basic-auth credentials for AfterTouch as user:pass (omit to be prompted on 401)"},
		},
		Action: func(c *cli.Context) error {
			host := GetClientConfig(c).Host
			serviceURL := strings.TrimRight(c.String("service-url"), "/")

			var inUse []*x509.Certificate

			if serviceURL != "" {
				if err := validateServiceURL(serviceURL); err != nil {
					PrintError(err.Error())
					return err
				}

				certPEM, err := fetchCACert(serviceURL, c.String("auth"))
				if err != nil {
					PrintError(err.Error())
					return err
				}

				inUse = certmanager.ParseCertificates(certPEM)
			}

			cas, ok := setup.NewManager("", nil, nil).ListAfterTouchCAs(host)
			if !ok {
				PrintError(errSpeakerCAsUnreadable.Error())
				return errSpeakerCAsUnreadable
			}

			if len(cas) == 0 {
				fmt.Println("The speaker has no AfterTouch CA.")
			}

			fmt.Print(formatCAs(cas, inUse, serviceURL, time.Now()))

			if len(inUse) > 0 && !slices.ContainsFunc(cas, inUse[0].Equal) {
				fmt.Printf("The CA of %s is not among them. Install it with `setup install-ca`.\n", serviceURL)
			}

			return nil
		},
	}
}

func setupRemoveCACmd() *cli.Command {
	return &cli.Command{
		Name:   "remove-ca",
		Usage:  "Remove AfterTouch CAs from the speaker's trust store via SSH",
		Before: RequireHost,
		Flags: []cli.Flag{
			&cli.StringSliceFlag{Name: "fingerprint", Required: true, Usage: "`FINGERPRINT` shown by setup list-cas, or \"all\" (repeatable)"},
		},
		Action: func(c *cli.Context) error {
			host := GetClientConfig(c).Host
			m := setup.NewManager("", nil, nil)

			cas, ok := m.ListAfterTouchCAs(host)
			if !ok {
				PrintError(errSpeakerCAsUnreadable.Error())
				return errSpeakerCAsUnreadable
			}

			remove, err := selectCAs(cas, c.StringSlice("fingerprint"))
			if err != nil {
				PrintError(err.Error())
				return err
			}

			logs, err := m.RemoveCAs(host, remove)
			fmt.Print(logs)

			if err != nil {
				PrintError(err.Error())
				return err
			}

			PrintSuccess(fmt.Sprintf("Removed %d CA(s). The speaker rejects HTTPS connections to the AfterTouch they belong to.", len(remove)))

			return nil
		},
	}
}

// selectRevertedCAs decides which CAs a revert removes. A single one goes
// without asking. With more, only the user knows whose migration is reverted.
func selectRevertedCAs(m *setup.Manager, host string, fingerprints []string) error {
	cas, ok := m.ListAfterTouchCAs(host)
	if !ok {
		if len(fingerprints) > 0 {
			return errSpeakerCAsUnreadable
		}

		return nil // the revert itself reports what's wrong
	}

	if len(fingerprints) == 0 {
		if len(cas) <= 1 {
			return nil
		}

		return fmt.Errorf("nothing has changed yet. The speaker has the CAs of more than one AfterTouch:\n%s"+
			"Choose the one to remove with --remove-ca <fingerprint>, or use --remove-ca all",
			formatCAs(cas, nil, "", time.Now()))
	}

	remove, err := selectCAs(cas, fingerprints)
	if err != nil {
		return err
	}

	m.RevertCA = func(ca *x509.Certificate) bool { return slices.ContainsFunc(remove, ca.Equal) }

	return nil
}

// selectCAs finds the CAs by the beginning of their fingerprints. Each one has
// to match exactly one CA.
func selectCAs(cas []*x509.Certificate, fingerprints []string) ([]*x509.Certificate, error) {
	var selected []*x509.Certificate

	for _, given := range fingerprints {
		if given == "all" {
			return cas, nil
		}

		prefix := strings.ToLower(strings.ReplaceAll(given, ":", ""))
		if len(prefix) < minFingerprintLength {
			return nil, fmt.Errorf("fingerprint %q is too short, give at least %d digits", given, minFingerprintLength)
		}

		var matches []*x509.Certificate

		for _, ca := range cas {
			if strings.HasPrefix(certmanager.Fingerprint(ca), prefix) {
				matches = append(matches, ca)
			}
		}

		if len(matches) != 1 {
			return nil, fmt.Errorf("fingerprint %q matches %d CAs on the speaker, see `setup list-cas`", given, len(matches))
		}

		selected = append(selected, matches[0])
	}

	return selected, nil
}

func formatCAs(cas, inUse []*x509.Certificate, serviceURL string, now time.Time) string {
	var b strings.Builder

	for _, ca := range cas {
		b.WriteString("  " + certmanager.DescribeCA(ca))

		if now.After(ca.NotAfter) {
			b.WriteString(" (expired)")
		}

		if slices.ContainsFunc(inUse, ca.Equal) {
			b.WriteString(" (in use by " + serviceURL + ")")
		}

		b.WriteString("\n")
	}

	return b.String()
}
