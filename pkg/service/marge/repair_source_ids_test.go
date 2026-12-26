package marge

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/constants"
	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

func repairItem(id, source, sourceID, account string) models.ServiceContentItem {
	return models.ServiceContentItem{
		ID: id, Name: "Item " + id, Source: source, SourceID: sourceID, SourceAccount: account,
		Location: i924Location + id, Type: "tracklisturl", ContentItemType: "tracklisturl", IsPresetable: "true",
	}
}

// repairStore saves the items as presets and as recents of device A.
func repairStore(t *testing.T, ds *datastore.DataStore, items ...models.ServiceContentItem) {
	t.Helper()

	var (
		presets []models.ServicePreset
		recents []models.ServiceRecent
	)

	for _, item := range items {
		presets = append(presets, models.ServicePreset{
			ServiceContentItem: item, ID: item.ID, ButtonNumber: item.ID, ContainerArt: "http://192.0.2.1/art.png", CreatedOn: "1", UpdatedOn: "2",
		})
		recents = append(recents, models.ServiceRecent{ServiceContentItem: item, DeviceID: i924DeviceA, UtcTime: "3", CreatedOn: "4", UpdatedOn: "5"})
	}

	if err := ds.SavePresets(i924Account, i924DeviceA, presets); err != nil {
		t.Fatal(err)
	}

	if err := ds.SaveRecents(i924Account, i924DeviceA, recents); err != nil {
		t.Fatal(err)
	}
}

func repairLoad(t *testing.T, ds *datastore.DataStore) ([]models.ServicePreset, []models.ServiceRecent) {
	t.Helper()

	presets, err := ds.GetPresets(i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	recents, err := ds.GetRecents(i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	return presets, recents
}

func TestRepairSpotifySourceIDs_ChangesOnlyOutdatedIDs(t *testing.T) {
	ds := i924Datastore(t)
	id := i924Boot(t, ds)

	repairStore(t, ds,
		repairItem("1", constants.ProviderSpotify, i924StaleID, ""),
		repairItem("2", constants.ProviderSpotify, i924StaleID, i924User),
		repairItem("3", constants.ProviderSpotify, i924StaleID, "other-user"),
		repairItem("4", constants.ProviderSpotify, constants.ProviderSpotify, ""),
		repairItem("5", constants.ProviderTunein, "10004", ""),
		repairItem("6", constants.ProviderAmazon, i924StaleID, ""),
	)

	wantPresets, wantRecents := repairLoad(t, ds)
	for _, i := range []int{0, 1} {
		wantPresets[i].SourceID = id
		wantRecents[i].SourceID = id
	}

	RepairSpotifySourceIDs(ds, i924Account)

	presets, recents := repairLoad(t, ds)
	if !reflect.DeepEqual(presets, wantPresets) {
		t.Errorf("presets\n got %+v\nwant %+v", presets, wantPresets)
	}

	if !reflect.DeepEqual(recents, wantRecents) {
		t.Errorf("recents\n got %+v\nwant %+v", recents, wantRecents)
	}
}

func TestRepairSpotifySourceIDs_NoUsableSource(t *testing.T) {
	ds := i924Datastore(t)
	repairStore(t, ds, repairItem("1", constants.ProviderSpotify, i924StaleID, ""))

	RepairSpotifySourceIDs(ds, i924Account)

	presets, recents := repairLoad(t, ds)
	if presets[0].SourceID != i924StaleID || recents[0].SourceID != i924StaleID {
		t.Errorf("source IDs changed to %q and %q without a Spotify source", presets[0].SourceID, recents[0].SourceID)
	}
}

// A repaired preset must still be served after a different Spotify account is
// linked, as it was before the repair.
func TestRepairSpotifySourceIDs_PresetSurvivesOtherAccount(t *testing.T) {
	ds := i924Datastore(t)
	i924Boot(t, ds)
	repairStore(t, ds, repairItem("1", constants.ProviderSpotify, i924StaleID, ""))
	RepairSpotifySourceIDs(ds, i924Account)

	RemoveUnlinkedSpotifySources(ds, i924Account, []string{"new-user"})

	id, err := AddSource(ds, i924Account, "new-user", strconv.Itoa(constants.SpotifyProviderID), "new-handle", constants.CredentialTypeTokenV3, "")
	if err != nil {
		t.Fatal(err)
	}

	sources, err := ds.GetConfiguredSources(i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	presets, _ := repairLoad(t, ds)

	full := mapPresetsToFullResponse(presets, sources)
	if len(full) != 1 || full[0].Source.ID != id || full[0].Source.Username != "new-user" {
		t.Errorf("/full presets = %+v, want one with source %s of new-user", full, id)
	}
}

// Without anything to repair the files stay untouched, including one that
// can't be parsed and would otherwise be replaced by an empty list.
func TestRepairSpotifySourceIDs_DoesNotWriteNeedlessly(t *testing.T) {
	ds := i924Datastore(t)
	id := i924Boot(t, ds)
	repairStore(t, ds, repairItem("1", constants.ProviderSpotify, id, i924User))

	presetsFile := filepath.Join(ds.AccountDeviceDir(i924Account, i924DeviceA), constants.PresetsFile)
	recentsFile := filepath.Join(ds.AccountDeviceDir(i924Account, i924DeviceA), constants.RecentsFile)

	const malformed = "<recents><recent"
	if err := os.WriteFile(recentsFile, []byte(malformed), 0o600); err != nil {
		t.Fatal(err)
	}

	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(presetsFile, old, old); err != nil {
		t.Fatal(err)
	}

	RepairSpotifySourceIDs(ds, i924Account)

	info, err := os.Stat(presetsFile)
	if err != nil {
		t.Fatal(err)
	}

	if !info.ModTime().Equal(old) {
		t.Error("Presets.xml was written although nothing was outdated")
	}

	if data, err := os.ReadFile(recentsFile); err != nil || string(data) != malformed {
		t.Errorf("malformed Recents.xml became %q (err %v)", data, err)
	}

	if _, err := os.Stat(filepath.Join(ds.AccountDeviceDir(i924Account, i924DeviceB), constants.PresetsFile)); !os.IsNotExist(err) {
		t.Errorf("a Presets.xml was created for a device without presets (err %v)", err)
	}
}
