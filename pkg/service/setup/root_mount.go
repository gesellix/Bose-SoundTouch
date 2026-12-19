package setup

import (
	"log"
	"slices"
	"strings"
)

const remountRootRO = "mount -o remount,ro /"

// keepRootMountState returns a function that makes the speaker's root filesystem
// read-only again, if it is now. Otherwise, or if the state is unknown, that
// function does nothing: some speakers run with a writable one on purpose.
func keepRootMountState(client SSHClient) func() {
	mounts, err := client.Run("cat /proc/mounts")
	if err != nil || !isRootReadOnly(mounts) {
		return func() {}
	}

	return func() {
		if out, err := client.Run(remountRootRO); err != nil {
			log.Printf("The speaker's root filesystem stays writable until it restarts: %v (%s)", err, sanitizeLog(strings.TrimSpace(out)))
		}
	}
}

// isRootReadOnly reads the content of /proc/mounts. Speakers list / twice, first
// the initial rootfs, then the real one. The last one counts.
func isRootReadOnly(mounts string) bool {
	readOnly := false

	for line := range strings.Lines(mounts) {
		// device, mount point, type, options
		if fields := strings.Fields(line); len(fields) >= 4 && fields[1] == "/" {
			readOnly = slices.Contains(strings.Split(fields[3], ","), "ro")
		}
	}

	return readOnly
}
