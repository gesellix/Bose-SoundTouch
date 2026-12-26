package marge

import (
	"errors"
	"log"
	"os"
	"reflect"
	"strings"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/constants"
	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

// errNothingToRepair aborts a datastore mutation without writing the file.
var errNothingToRepair = errors.New("nothing to repair")

// RepairSpotifySourceIDs replaces outdated Spotify source IDs in the stored
// presets and recents of every device of the account. Older versions gave the
// Spotify source a new ID at each speaker boot, which left entries naming an ID
// that no longer exists (issue 924). Call it once all linked accounts are
// registered; in between, the current source isn't settled.
//
// It changes nothing but the ID, and only if the entry resolves to the same
// source before and after. An empty account stays empty on purpose: such an
// entry follows whichever account is linked, while one naming an account is
// dropped from /full when that account isn't linked. Files without an outdated ID
// aren't written.
func RepairSpotifySourceIDs(ds *datastore.DataStore, account string) {
	entries, err := ds.ReadDirUnderBase(ds.AccountDevicesDir(account))
	if os.IsNotExist(err) {
		return // no devices yet
	}

	if err != nil {
		log.Printf("[Marge] Source ID repair: listing the devices of account %s failed: %s", sanitizeLog(account), sanitizeErr(err))
		return
	}

	for _, entry := range entries {
		if entry.IsDir() {
			repairDeviceSpotifySourceIDs(ds, account, entry.Name())
		}
	}
}

func repairDeviceSpotifySourceIDs(ds *datastore.DataStore, account, device string) {
	sources, err := ds.GetConfiguredSources(account, device)
	if err != nil {
		log.Printf("[Marge] Source ID repair: reading the sources of device %s failed: %s", sanitizeLog(device), sanitizeErr(err))
		return
	}

	repaired := 0

	_, err = ds.MutatePresets(account, device, func(current []models.ServicePreset) ([]models.ServicePreset, error) {
		repaired = 0

		for i := range current {
			next := current[i]
			if next.SourceID = currentSpotifySourceID(sources, &next.ServiceContentItem); next.SourceID == current[i].SourceID {
				continue
			}

			if reflect.DeepEqual(findMatchingSourceForPreset(sources, current[i]), findMatchingSourceForPreset(sources, next)) {
				current[i] = next
				repaired++
			}
		}

		return current, repairResult(repaired)
	})
	logSourceIDRepair("preset", device, repaired, err)

	_, err = ds.MutateRecents(account, device, func(current []models.ServiceRecent) ([]models.ServiceRecent, error) {
		repaired = 0

		for i := range current {
			next := current[i]
			if next.SourceID = currentSpotifySourceID(sources, &next.ServiceContentItem); next.SourceID == current[i].SourceID {
				continue
			}

			if reflect.DeepEqual(findMatchingSourceForRecent(&current[i], sources), findMatchingSourceForRecent(&next, sources)) {
				current[i] = next
				repaired++
			}
		}

		return current, repairResult(repaired)
	})
	logSourceIDRepair("recent", device, repaired, err)
}

// currentSpotifySourceID returns the ID item should name: that of the only
// usable Spotify source if item names a generated ID no source has any more,
// otherwise its present one.
func currentSpotifySourceID(sources []models.ConfiguredSource, item *models.ServiceContentItem) string {
	if item.Source != constants.ProviderSpotify || !strings.HasPrefix(item.SourceID, sourceIDPrefix) ||
		findMatchingSource(sources, item.SourceID) != nil {
		return item.SourceID
	}

	if src := soleAccountSource(sources, constants.ProviderSpotify, item.SourceAccount); src != nil {
		return src.ID
	}

	return item.SourceID
}

func repairResult(repaired int) error {
	if repaired == 0 {
		return errNothingToRepair
	}

	return nil
}

func logSourceIDRepair(kind, device string, repaired int, err error) {
	switch {
	case errors.Is(err, errNothingToRepair):
	case err != nil:
		log.Printf("[Marge] Source ID repair: updating the %ss of device %s failed: %s", kind, sanitizeLog(device), sanitizeErr(err))
	default:
		log.Printf("[Marge] Source ID repair: updated the Spotify source ID of %d %s(s) of device %s", repaired, kind, sanitizeLog(device))
	}
}
