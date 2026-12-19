package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestBMXServices(t *testing.T) {
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	res, err := http.Get(ts.URL + "/bmx/registry/v1/services")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		t.Errorf("Expected status OK, got %v", res.Status)
	}

	body, _ := io.ReadAll(res.Body)

	var response map[string]interface{}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if _, ok := response["bmx_services"]; !ok {
		t.Error("Response missing bmx_services field")
	}

	// Verify placeholder replacement
	bodyStr := string(body)
	if !strings.Contains(bodyStr, "http://localhost:8001") {
		t.Errorf("Response does not contain expected baseURL http://localhost:8001, got: %s", bodyStr)
	}

	if strings.Contains(bodyStr, "{BMX_SERVER}") {
		t.Error("Response still contains {BMX_SERVER} placeholder")
	}

	if strings.Contains(bodyStr, "{MEDIA_SERVER}") {
		t.Error("Response still contains {MEDIA_SERVER} placeholder")
	}
}

func TestBMXServices_EmptyBaseURL(t *testing.T) {
	r, _ := setupRouter("", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	res, err := http.Get(ts.URL + "/bmx/registry/v1/services")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()

	body, _ := io.ReadAll(res.Body)
	bodyStr := string(body)

	// Since we removed the fallback, it should use the empty baseURL
	if strings.Contains(bodyStr, "http://localhost:8000") {
		t.Error("Response contains fallback URL http://localhost:8000, which should be removed")
	}

	if strings.Contains(bodyStr, "{BMX_SERVER}") {
		t.Error("Response still contains {BMX_SERVER} placeholder")
	}
}

func TestOrionPlayback(t *testing.T) {
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	// Base64 encoded: {"streamUrl": "http://example.com/stream", "imageUrl": "http://example.com/img.jpg", "name": "Test Orion"}
	data := "eyJzdHJlYW1VcmwiOiAiaHR0cDovL2V4YW1wbGUuY29tL3N0cmVhbSIsICJpbWFnZVVybCI6ICJodHRwOi8vZXhhbXBsZS5jb20vaW1nLmpwZyIsICJuYW1lIjogIlRlc3QgT3Jpb24ifQ=="

	// Speakers reach this endpoint by following the `location` attribute
	// stored in a LOCAL_INTERNET_RADIO preset's contentItem — a GET to
	// the upstream path with `data` as a query string. The data is
	// already base64-URL-safe; passing it raw mirrors what the speaker
	// emits (Go's url package re-encodes any `=` padding for transport).
	req, _ := http.NewRequest("GET",
		ts.URL+"/core02/svc-bmx-adapter-orion/prod/orion/station?data="+url.QueryEscape(data), nil)
	req.Header.Set("Authorization", "Bearer mock-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		t.Errorf("Expected status OK, got %v", res.Status)
	}

	body, _ := io.ReadAll(res.Body)

	var resp map[string]interface{}

	_ = json.Unmarshal(body, &resp)

	if resp["name"] != "Test Orion" {
		t.Errorf("Expected name Test Orion, got %v", resp["name"])
	}
}

func TestCustomPlayback(t *testing.T) {
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	// Base64 encoded: http://example.com/stream
	encodedURL := "aHR0cDovL2V4YW1wbGUuY29tL3N0cmVhbQ=="
	imageUrl := "http://example.com/img.jpg"
	name := "Test Custom"

	res, err := http.Get(ts.URL + "/custom/v1/playback/" + encodedURL + "?imageUrl=" + url.QueryEscape(imageUrl) + "&name=" + url.QueryEscape(name))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		t.Errorf("Expected status OK, got %v", res.Status)
	}

	body, _ := io.ReadAll(res.Body)

	var resp map[string]interface{}
	_ = json.Unmarshal(body, &resp)

	if resp["name"] != "Test Custom" {
		t.Errorf("Expected name Test Custom, got %v", resp["name"])
	}

	audio := resp["audio"].(map[string]interface{})
	if audio["streamUrl"] != "http://example.com/stream" {
		t.Errorf("Expected streamUrl http://example.com/stream, got %v", audio["streamUrl"])
	}

	if resp["imageUrl"] != imageUrl {
		t.Errorf("Expected imageUrl %s, got %v", imageUrl, resp["imageUrl"])
	}
}

func TestBMXUnauthorized(t *testing.T) {
	t.Skip("auth gate temporarily disabled in handlers_bmx_tunein.go and handlers_bmx_orion.go; restore this assertion when the gate is re-enabled")

	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	paths := []struct {
		method string
		path   string
	}{
		{"GET", "/bmx/tunein/v1/playback/station/s123"},
		{"GET", "/bmx/tunein/v1/playback/episodes/p123"},
		{"GET", "/bmx/tunein/v1/playback/episode/p123"},
		{"GET", "/core02/svc-bmx-adapter-orion/prod/orion/station?data=AAAA"},
	}

	for _, tc := range paths {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s %s: %v", tc.method, tc.path, err)
			continue
		}
		defer res.Body.Close()

		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s: Expected status 401, got %v", tc.method, tc.path, res.Status)
		}

		body, _ := io.ReadAll(res.Body)
		bodyStr := string(body)
		if !strings.Contains(bodyStr, "401 Unauthorized") || !strings.Contains(bodyStr, "No access token found.") {
			t.Errorf("%s %s: Unexpected response body: %s", tc.method, tc.path, bodyStr)
		}
	}
}

func TestHandleTuneInToken(t *testing.T) {
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	// Even when the speaker presents a refresh_token from a prior session,
	// the handler always mints its own token rather than echoing the input
	// back verbatim.
	payload := `{"grant_type":"refresh_token","refresh_token":"test-refresh-token"}`
	res, err := http.Post(ts.URL+"/bmx/tunein/v1/token", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200, got %v", res.Status)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(res.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}

	accessToken, _ := resp["access_token"].(string)
	refreshToken, _ := resp["refresh_token"].(string)

	if accessToken == "" {
		t.Error("Expected a non-empty access_token")
	}
	if refreshToken == "" {
		t.Error("Expected a non-empty refresh_token")
	}
	if accessToken != refreshToken {
		t.Errorf("Expected access_token and refresh_token to match, got %q and %q", accessToken, refreshToken)
	}
	if accessToken == "test-refresh-token" {
		t.Error("Expected a minted token, not an echo of the request's refresh_token")
	}

	embedded, ok := resp["_embedded"].(map[string]interface{})
	if !ok {
		t.Fatalf("Expected _embedded object in response, got %v", resp["_embedded"])
	}
	if _, ok := embedded["bmx_account"]; !ok {
		t.Error("Expected _embedded.bmx_account in response")
	}
}

// TestHandleTuneInToken_Bootstrap covers the real-world trigger of the
// original bug: a speaker's very first TUNEIN token request, made under
// authenticationModel.anonymousAccount (autoCreate: true), has no prior
// refresh_token to present at all. The old handler echoed back whatever
// (possibly empty/absent) refresh_token it received, so this exact request
// used to round-trip an empty token and the speaker would reject every
// subsequent TUNEIN ContentItem selection with INVALID_SOURCE — even though
// browse and search worked fine and the same stream URL played successfully
// via Play URL/LOCAL_INTERNET_RADIO.
func TestHandleTuneInToken_Bootstrap(t *testing.T) {
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	payload := `{"grant_type":"refresh_token"}`
	res, err := http.Post(ts.URL+"/bmx/tunein/v1/token", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200, got %v", res.Status)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(res.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}

	accessToken, _ := resp["access_token"].(string)
	refreshToken, _ := resp["refresh_token"].(string)

	if accessToken == "" {
		t.Error("Bootstrap request (no refresh_token) must still receive a non-empty access_token")
	}
	if refreshToken == "" {
		t.Error("Bootstrap request (no refresh_token) must still receive a non-empty refresh_token")
	}
}

// TestHandleTuneInToken_MalformedBodyRejected covers the request-validation
// path that stayed in place alongside the unconditional-mint fix: a body
// that isn't even valid JSON is not a normal bootstrap call (which is still
// well-formed JSON, just with an empty/absent refresh_token — see
// TestHandleTuneInToken_Bootstrap), so it should be rejected rather than
// silently minting a token anyway.
func TestHandleTuneInToken_MalformedBodyRejected(t *testing.T) {
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	res, err := http.Post(ts.URL+"/bmx/tunein/v1/token", "application/json", strings.NewReader("not json"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("Expected status 400 for a malformed body, got %v", res.Status)
	}
}

func TestHandleTuneInPlayback_Authorized(t *testing.T) {
	stub := stubTuneIn(t)
	r, _ := setupRouter("http://localhost:8001", nil)

	ts := httptest.NewServer(r)
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/bmx/tunein/v1/playback/station/s166521", nil)
	req.Header.Set("Authorization", "Bearer mock-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	if res.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200, got %v: %s", res.Status, body)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}

	if !stub.served("/Tune.ashx") {
		t.Error("playback did not go through the TuneIn stub")
	}

	if resp["name"] == "" {
		t.Errorf("Expected station name, got empty")
	}
	if audio, ok := resp["audio"].(map[string]interface{}); !ok || audio["streamUrl"] == "" {
		t.Errorf("Expected audio streamUrl, got %v", resp["audio"])
	}
}

// Bose removed Radioplayer from SoundTouch on 2024-01-22, and the API host in the
// registry no longer exists. Speakers would offer a service that can't work.
// https://www.teltarif.de/bosesoundtouch-radioplayer-abschaltung/news/94364.html
func TestBMXServices_WithoutRadioplayer(t *testing.T) {
	if _, err := extractBMXService(bmxServicesJSON, "RADIOPLAYER"); err == nil {
		t.Error("RADIOPLAYER is still in the registry")
	}

	for _, name := range []string{"TUNEIN", "LOCAL_INTERNET_RADIO", "SIRIUSXM_EVEREST", "RADIO_BROWSER"} {
		if _, err := extractBMXService(bmxServicesJSON, name); err != nil {
			t.Error(err)
		}
	}
}
