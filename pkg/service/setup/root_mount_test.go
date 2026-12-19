package setup

import (
	"crypto/x509"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	mountsRO = "rootfs / rootfs rw 0 0\nubi0:rootfs / ubifs ro,relatime 0 0\nubi1:nv /mnt/nv ubifs rw 0 0\n"
	mountsRW = "rootfs / rootfs rw 0 0\nubi0:rootfs / ubifs rw,relatime 0 0\ntmpfs /tmp tmpfs ro 0 0\n"
)

func TestUpdateSpeakerCAs_KeepsRootMountState(t *testing.T) {
	_, ca := testCA(t, "a")
	_, factory := testCA(t, "")

	cases := []struct {
		name, mounts string
		uploadErr    error
		wantRO       bool
	}{
		{"read-only", mountsRO, nil, true},
		{"read-only, failed change", mountsRO, errors.New("no space left on device"), true},
		{"writable", mountsRW, nil, false},
		{"unknown", "", nil, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var commands []string

			uploaded := ""
			m := NewManager("", nil, nil)
			m.NewSSH = func(string) SSHClient {
				return &mockSSH{
					runFunc: func(command string) (string, error) {
						commands = append(commands, command)

						switch {
						case command == "cat /proc/mounts":
							return tc.mounts, nil
						case command == "cat /etc/pki/tls/certs/ca-bundle.crt":
							return string(encodeCA(factory)), nil
						case strings.HasPrefix(command, "cat "):
							return uploaded, nil
						}

						return "", nil
					},
					uploadContentFunc: func(content []byte, _ string) error {
						uploaded = string(content)
						return tc.uploadErr
					},
				}
			}

			if _, err := m.TrustCACertFromBytes("192.0.2.10", encodeCA(ca)); (err != nil) != (tc.uploadErr != nil) {
				t.Fatalf("unexpected result: %v", err)
			}

			if got := slices.Contains(commands, remountRootRO); got != tc.wantRO {
				t.Errorf("made read-only: %v, want %v", got, tc.wantRO)
			}

			if last := commands[len(commands)-1]; tc.wantRO && last != remountRootRO {
				t.Errorf("read-only before the last command: %s", last)
			}
		})
	}
}

func TestAppendCAs_DoesNotGrow(t *testing.T) {
	_, ca := testCA(t, "a")
	_, factory := testCA(t, "")

	original := string(encodeCA(factory))
	once := appendCAs(original, []*x509.Certificate{ca})
	bundle := once

	for range 3 {
		bundle = appendCAs(stripAfterTouchEntries(bundle).CleanedBundle, []*x509.Certificate{ca})
	}

	if bundle != once {
		t.Errorf("grew from %d to %d bytes", len(once), len(bundle))
	}

	if got := appendCAs(stripAfterTouchEntries(bundle).CleanedBundle, nil); got != original {
		t.Errorf("removing the CA doesn't restore the original: %d bytes, want %d", len(got), len(original))
	}
}
