package spotify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func postToken(t *testing.T, form url.Values) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/api/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	rec := httptest.NewRecorder()
	HandleToken(rec, req)

	return rec
}

func decodeToken(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()

	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	return body
}

func TestHandleTokenRevokedAuthCodeHandsOutRevokedRefreshToken(t *testing.T) {
	rec := postToken(t, url.Values{"grant_type": {"authorization_code"}, "code": {RevokedAuthCode}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	body := decodeToken(t, rec)
	if body["refresh_token"] != RevokedRefreshToken {
		t.Errorf("refresh_token = %v, want %q", body["refresh_token"], RevokedRefreshToken)
	}

	if body["access_token"] != "spotify-access-token" {
		t.Errorf("access_token = %v, want the regular one so /me finds the same user", body["access_token"])
	}
}

func TestHandleTokenRegularCodeKeepsRegularRefreshToken(t *testing.T) {
	rec := postToken(t, url.Values{"grant_type": {"authorization_code"}, "code": {"mock-auth-code"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	if got := decodeToken(t, rec)["refresh_token"]; got != "spotify-refresh-token" {
		t.Errorf("refresh_token = %v, want spotify-refresh-token", got)
	}
}

func TestHandleTokenRefusesRevokedRefreshToken(t *testing.T) {
	rec := postToken(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {RevokedRefreshToken}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}

	body := decodeToken(t, rec)
	if body["error"] != "invalid_grant" || body["error_description"] != "Refresh token revoked" {
		t.Errorf("body = %v, want invalid_grant / Refresh token revoked", body)
	}
}

func TestHandleTokenRefreshesOtherTokens(t *testing.T) {
	rec := postToken(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"spotify-refresh-token"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}
