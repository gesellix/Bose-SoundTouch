package marge

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/models"
	"github.com/gesellix/bose-soundtouch/pkg/service/constants"
	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

const (
	i924Account  = "1234567"
	i924DeviceA  = "DEVICEID01"
	i924DeviceB  = "DEVICEID02"
	i924User     = "spotify-user"
	i924Secret   = "bs-handle"
	i924StaleID  = "SRC_0000000000000001"
	i924Location = "/playback/container/c3BvdGlmeTpwbGF5bGlzdDoxMjM="
)

func i924Datastore(t *testing.T) *datastore.DataStore {
	t.Helper()

	ds := datastore.NewDataStore(t.TempDir())

	for _, device := range []string{i924DeviceA, i924DeviceB} {
		if err := os.MkdirAll(filepath.Join(ds.AccountDevicesDir(i924Account), device), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	return ds
}

// i924Boot does what a booting speaker triggers: Spotify is registered again
// for every device of the account.
func i924Boot(t *testing.T, ds *datastore.DataStore) string {
	t.Helper()

	id, err := AddSource(ds, i924Account, i924User, strconv.Itoa(constants.SpotifyProviderID), i924Secret, constants.CredentialTypeTokenV3, "Spotify User")
	if err != nil {
		t.Fatal(err)
	}

	return id
}

func i924SpotifySources(t *testing.T, ds *datastore.DataStore, device string) []models.ConfiguredSource {
	t.Helper()

	sources, err := ds.GetConfiguredSources(i924Account, device)
	if err != nil {
		t.Fatal(err)
	}

	var spotify []models.ConfiguredSource

	for i := range sources {
		if sources[i].SourceKeyType == constants.ProviderSpotify {
			spotify = append(spotify, sources[i])
		}
	}

	return spotify
}

func i924Placeholder() models.ConfiguredSource {
	src := models.ConfiguredSource{ID: i924StaleID, Type: "Audio", SecretType: constants.CredentialTypeTokenV3}
	src.SourceKey.Type = constants.ProviderSpotify
	src.SourceKeyType = constants.ProviderSpotify

	return src
}

// i924StorePlaceholder puts the entry an older version learned from an
// outdated ID in front of the device's sources.
func i924StorePlaceholder(t *testing.T, ds *datastore.DataStore, device string) {
	t.Helper()

	_, err := ds.MutateConfiguredSources(i924Account, device, func(current []models.ConfiguredSource) ([]models.ConfiguredSource, error) {
		return append([]models.ConfiguredSource{i924Placeholder()}, current...), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func i924PresetXML() []byte {
	return []byte(`<preset><name>Playlist</name><sourceid>` + i924StaleID + `</sourceid><location>` + i924Location +
		`</location><contentItemType>tracklisturl</contentItemType></preset>`)
}

func i924RecentXML() []byte {
	return []byte(`<recent><name>Playlist</name><sourceid>` + i924StaleID + `</sourceid><location>` + i924Location +
		`</location><contentItemType>tracklisturl</contentItemType></recent>`)
}

func TestI924_SourceIDSurvivesReboots(t *testing.T) {
	ds := i924Datastore(t)

	first := i924Boot(t, ds)
	if second := i924Boot(t, ds); second != first {
		t.Errorf("source ID changed from %s to %s on the second boot", first, second)
	}

	for _, device := range []string{i924DeviceA, i924DeviceB} {
		spotify := i924SpotifySources(t, ds, device)
		if len(spotify) != 1 || spotify[0].ID != first {
			t.Errorf("%s: want one Spotify source with ID %s, got %+v", device, first, spotify)
		}
	}
}

func TestI924_SourceIDsDiffer(t *testing.T) {
	seen := map[string]bool{}

	for _, id := range []string{
		sourceIDFor("1", "7", "udn-a/0"),
		sourceIDFor("1", "7", "udn-b/0"),
		sourceIDFor("1", "15", "udn-a/0"),
		sourceIDFor("2", "7", "udn-a/0"),
	} {
		if seen[id] {
			t.Errorf("duplicate source ID %s", id)
		}

		seen[id] = true
	}
}

func TestI924_AddSourceRemovesPlaceholder(t *testing.T) {
	ds := i924Datastore(t)
	i924Boot(t, ds)

	// Last in the list, where learning a source puts it.
	if _, err := ds.MutateConfiguredSources(i924Account, i924DeviceA, func(current []models.ConfiguredSource) ([]models.ConfiguredSource, error) {
		return append(current, i924Placeholder()), nil
	}); err != nil {
		t.Fatal(err)
	}

	id := i924Boot(t, ds)

	spotify := i924SpotifySources(t, ds, i924DeviceA)
	if len(spotify) != 1 || spotify[0].ID != id || spotify[0].SourceKeyAccount != i924User {
		t.Errorf("want only the usable Spotify source, got %+v", spotify)
	}
}

func TestI924_OutdatedIDFromSpeaker(t *testing.T) {
	for _, withPlaceholder := range []bool{false, true} {
		t.Run("placeholder="+strconv.FormatBool(withPlaceholder), func(t *testing.T) {
			ds := i924Datastore(t)
			i924Boot(t, ds)

			want := 1

			if withPlaceholder {
				i924StorePlaceholder(t, ds, i924DeviceA)

				want = 2
			}

			// The preset comes first: without a preceding recent it used to
			// be rejected.
			if _, err := UpdatePreset(ds, i924Account, i924DeviceA, 1, i924PresetXML()); err != nil {
				t.Fatalf("UpdatePreset: %v", err)
			}

			if _, err := AddRecent(ds, i924Account, i924DeviceA, i924RecentXML()); err != nil {
				t.Fatalf("AddRecent: %v", err)
			}

			presets, err := ds.GetPresets(i924Account, i924DeviceA)
			if err != nil || len(presets) != 1 {
				t.Fatalf("presets = %+v, err = %v", presets, err)
			}

			if presets[0].SourceAccount != i924User {
				t.Errorf("preset account = %q, want %q", presets[0].SourceAccount, i924User)
			}

			recents, err := ds.GetRecents(i924Account, i924DeviceA)
			if err != nil || len(recents) != 1 {
				t.Fatalf("recents = %+v, err = %v", recents, err)
			}

			if recents[0].SourceAccount != i924User {
				t.Errorf("recent account = %q, want %q", recents[0].SourceAccount, i924User)
			}

			spotify := i924SpotifySources(t, ds, i924DeviceA)
			if len(spotify) != want {
				t.Errorf("want %d Spotify sources, got %+v", want, spotify)
			}

			for i := range spotify {
				if spotify[i].SourceKeyAccount == i924User && spotify[i].Secret != i924Secret {
					t.Errorf("stored secret changed to %q", spotify[i].Secret)
				}
			}
		})
	}
}

// Existing data: the preset, the recent and the placeholder an older version
// stored are served with the usable source.
func TestI924_StoredPlaceholderIsNotServed(t *testing.T) {
	ds := i924Datastore(t)
	id := i924Boot(t, ds)
	i924StorePlaceholder(t, ds, i924DeviceA)

	item := models.ServiceContentItem{
		ID:   "1",
		Name: "Playlist", Source: constants.ProviderSpotify, SourceID: i924StaleID,
		Location: i924Location, Type: "tracklisturl", ContentItemType: "tracklisturl",
	}
	presets := []models.ServicePreset{{ServiceContentItem: item, ButtonNumber: "1"}}
	recents := []models.ServiceRecent{{ServiceContentItem: item}}

	if err := ds.SavePresets(i924Account, i924DeviceA, presets); err != nil {
		t.Fatal(err)
	}

	if err := ds.SaveRecents(i924Account, i924DeviceA, recents); err != nil {
		t.Fatal(err)
	}

	sources, err := ds.GetConfiguredSources(i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	fullPresets := mapPresetsToFullResponse(presets, sources)
	fullRecents := mapRecentsToFullResponse(recents, sources)

	if len(fullPresets) != 1 || len(fullRecents) != 1 {
		t.Fatalf("/full: got %d presets, %d recents, want 1 each", len(fullPresets), len(fullRecents))
	}

	for name, src := range map[string]models.FullResponseSource{"preset": fullPresets[0].Source, "recent": fullRecents[0].Source} {
		if src.ID != id || src.Username != i924User || src.Credential.Value != i924Secret {
			t.Errorf("/full %s: source %+v, want ID %s with account and credential", name, src, id)
		}
	}

	presetsXML, err := PresetsToXML(ds, i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	recentsXML, err := RecentsToXML(ds, i924Account, i924DeviceA)
	if err != nil {
		t.Fatal(err)
	}

	for name, body := range map[string]string{"/presets": string(presetsXML), "/recents": string(recentsXML)} {
		if !strings.Contains(body, i924User) || !strings.Contains(body, i924Secret) {
			t.Errorf("%s lacks the account or credential:\n%s", name, body)
		}
	}
}

func TestI924_PlaceholderKeptWithoutUniqueSource(t *testing.T) {
	placeholder := i924Placeholder()
	account := func(name string) models.ConfiguredSource {
		s := i924Placeholder()
		s.ID, s.SourceKey.Account, s.SourceKeyAccount = "SRC_"+name, name, name

		return s
	}

	for name, tc := range map[string]struct {
		sources []models.ConfiguredSource
		claim   string
		wantID  string
	}{
		"no usable source":  {[]models.ConfiguredSource{placeholder}, "", i924StaleID},
		"two, no claim":     {[]models.ConfiguredSource{placeholder, account("a"), account("b")}, "", i924StaleID},
		"two, claimed":      {[]models.ConfiguredSource{placeholder, account("a"), account("b")}, "b", "SRC_b"},
		"one, other claim":  {[]models.ConfiguredSource{placeholder, account("a")}, "b", i924StaleID},
		"one usable source": {[]models.ConfiguredSource{placeholder, account("a")}, "", "SRC_a"},
	} {
		if got := preferAccountSource(tc.sources, &tc.sources[0], tc.claim); got.ID != tc.wantID {
			t.Errorf("%s: got %s, want %s", name, got.ID, tc.wantID)
		}
	}
}
