package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/service/marge"
)

// Hardware session 2026-11-29: pairing a speaker into another account emptied
// its presets. As soon as setMargeAccount succeeds, the speaker registers
// itself with the new account (POST /streaming/account/{account}/device) and
// fetches that account's /full. AfterTouch filed the device only afterwards,
// so /full listed it without presets and the speaker applied the empty list;
// the late move then failed with "file exists" on the folder the
// registration had created.

// selfRegisteringSpeaker is an i780Speaker whose /setMargeAccount does what the
// real speaker does right after pairing: register with the new account and
// fetch its /full. It records what that /full said about its presets.
type selfRegisteringSpeaker struct {
	i780Speaker

	env           *i780Env
	setMargeFails bool

	fullAtPairing string
}

func (sp *selfRegisteringSpeaker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/setMargeAccount" {
		sp.i780Speaker.ServeHTTP(w, r)
		return
	}

	if sp.setMargeFails {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	body := fmt.Sprintf(`<device deviceid="%s"><name>Adapter</name><macaddress>%s</macaddress></device>`, i780Device, i780Device)
	if _, _, err := marge.AddDeviceToAccount(sp.env.ds, i780Account, []byte(body), ""); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	full, err := marge.AccountFullToXML(sp.env.ds, i780Account)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	sp.fullAtPairing = string(full)

	w.WriteHeader(http.StatusOK)
}

func newSelfRegisteringEnv(t *testing.T, setMargeFails bool) (*i780Env, *selfRegisteringSpeaker) {
	t.Helper()

	speaker := &selfRegisteringSpeaker{
		i780Speaker:   i780Speaker{setMargeSupported: true, presets: i780Presets},
		setMargeFails: setMargeFails,
	}
	env := newI780Env(t, speaker)
	speaker.env = env

	return env, speaker
}

func pairRequest(env *i780Env) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/setup/pair-account/"+i780Device+"?account_id="+i780Account, nil)
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)

	return rec
}

func TestPairAccountFullCarriesPresetsWhenTheSpeakerAsks_PR843(t *testing.T) {
	env, speaker := newSelfRegisteringEnv(t, false)

	env.pair(t)

	if speaker.fullAtPairing == "" {
		t.Fatal("the speaker never fetched /full during pairing")
	}

	if !strings.Contains(speaker.fullAtPairing, "Live Station") {
		t.Errorf("/full fetched right after setMargeAccount has no presets for the speaker, it would clear them: %s", speaker.fullAtPairing)
	}
}

func TestPairAccountMergesIntoTheFolderTheSpeakerRegistered_PR843(t *testing.T) {
	env, _ := newSelfRegisteringEnv(t, false)

	body := env.pair(t)

	if strings.Contains(body, "Could not file") {
		t.Errorf("filing failed: %s", body)
	}

	if got := env.filedUnder(t); got != i780Account {
		t.Fatalf("filed under %q, want %q", got, i780Account)
	}

	presets, err := env.ds.GetPresets(i780Account, i780Device)
	if err != nil {
		t.Fatalf("GetPresets: %v", err)
	}

	if len(presets) != 1 || presets[0].Name != "Live Station" {
		t.Errorf("presets = %+v, want the speaker's one", presets)
	}

	info, err := env.ds.GetExactDeviceInfo(i780Account, i780Device)
	if err != nil {
		t.Fatalf("GetExactDeviceInfo: %v", err)
	}

	if info.IPAddress != env.addr {
		t.Errorf("device info lost its IP (%q), the registration's sparse record won", info.IPAddress)
	}
}

func TestPairAccountMovesTheDeviceBackWhenPairingFails_PR843(t *testing.T) {
	env, _ := newSelfRegisteringEnv(t, true)

	req := pairRequest(env)

	if req.Code != http.StatusInternalServerError {
		t.Fatalf("pair-account: status %d, want 500: %s", req.Code, req.Body.String())
	}

	if got := env.filedUnder(t); got != "default" {
		t.Errorf("filed under %q after a failed pairing, want it back under default", got)
	}

	presets, err := env.ds.GetPresets("default", i780Device)
	if err != nil {
		t.Fatalf("GetPresets: %v", err)
	}

	if len(presets) != 1 {
		t.Errorf("presets under default after the rollback = %+v, want the speaker's one", presets)
	}
}
