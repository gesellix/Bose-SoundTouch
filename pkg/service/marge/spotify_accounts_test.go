package marge

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/constants"
	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

// registerSpotify does what a booting speaker triggers for the linked accounts.
func registerSpotify(t *testing.T, ds *datastore.DataStore, users ...string) {
	t.Helper()

	RemoveUnlinkedSpotifySources(ds, i924Account, users)

	for _, user := range users {
		if _, err := AddSource(ds, i924Account, user, strconv.Itoa(constants.SpotifyProviderID), "handle-"+user, constants.CredentialTypeTokenV3, ""); err != nil {
			t.Fatal(err)
		}
	}
}

// Linking a second Spotify account used to replace the source of the first,
// and its presets were dropped from /full, which empties their slots.
func TestSpotifyAccounts_PresetsOfBothAreServed(t *testing.T) {
	ds := i924Datastore(t)
	repairStore(t, ds,
		repairItem("1", constants.ProviderSpotify, "", "user-a"),
		repairItem("2", constants.ProviderSpotify, "", "user-b"),
	)

	for _, order := range [][]string{{"user-a", "user-b"}, {"user-b", "user-a"}} {
		registerSpotify(t, ds, order...)

		sources, err := ds.GetConfiguredSources(i924Account, i924DeviceA)
		if err != nil {
			t.Fatal(err)
		}

		presets, _ := repairLoad(t, ds)

		full := mapPresetsToFullResponse(presets, sources)
		if len(full) != 2 {
			t.Fatalf("order %v: /full has %d presets, want 2", order, len(full))
		}

		for i, user := range []string{"user-a", "user-b"} {
			if src := full[i].Source; src.Username != user || src.Credential.Value != "handle-"+user {
				t.Errorf("order %v: preset %d served with source %+v, want the one of %s", order, i+1, src, user)
			}
		}

		if spotify := i924SpotifySources(t, ds, i924DeviceA); len(spotify) != 2 {
			t.Errorf("order %v: want one source per account, got %+v", order, spotify)
		}

		var served []string

		for _, src := range getAccountSources(ds, i924Account, []string{i924DeviceA, i924DeviceB}) {
			if src.SourceProviderID == strconv.Itoa(constants.SpotifyProviderID) {
				served = append(served, src.Username)
			}
		}

		if len(served) != 2 {
			t.Errorf("order %v: account sources list Spotify users %v, want both", order, served)
		}
	}
}

func TestRemoveUnlinkedSpotifySources(t *testing.T) {
	ds := i924Datastore(t)
	registerSpotify(t, ds, "user-a", "bose-cloud-user")

	before, err := ds.GetConfiguredSources(i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	RemoveUnlinkedSpotifySources(ds, i924Account, []string{"user-a"})

	for _, device := range []string{i924DeviceA, i924DeviceB} {
		if spotify := i924SpotifySources(t, ds, device); len(spotify) != 1 || spotify[0].SourceKeyAccount != "user-a" {
			t.Errorf("%s: want only the source of user-a, got %+v", device, spotify)
		}
	}

	after, err := ds.GetConfiguredSources(i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	if len(after) != len(before)-1 {
		t.Errorf("sources went from %d to %d, want one less", len(before), len(after))
	}

	// Nothing left to remove: the file stays untouched.
	file := filepath.Join(ds.AccountDeviceDir(i924Account, i924DeviceA), constants.SourcesFile)

	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}

	RemoveUnlinkedSpotifySources(ds, i924Account, []string{"user-a"})

	if info, err := os.Stat(file); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("Sources.xml was written needlessly (err %v)", err)
	}
}

func TestSpotifyAccounts_OutdatedIDStaysWithItsAccount(t *testing.T) {
	ds := i924Datastore(t)
	registerSpotify(t, ds, "user-a", "user-b")
	repairStore(t, ds,
		repairItem("1", constants.ProviderSpotify, i924StaleID, "user-b"),
		repairItem("2", constants.ProviderSpotify, i924StaleID, ""),
	)

	RepairSpotifySourceIDs(ds, i924Account)

	var presets []models.ServicePreset
	presets, _ = repairLoad(t, ds)

	if want := sourceIDFor(i924Account, strconv.Itoa(constants.SpotifyProviderID), "user-b"); presets[0].SourceID != want {
		t.Errorf("preset of user-b names source %q, want %q", presets[0].SourceID, want)
	}

	if presets[1].SourceID != i924StaleID {
		t.Errorf("preset without account was bound to %q although two accounts are linked", presets[1].SourceID)
	}
}
