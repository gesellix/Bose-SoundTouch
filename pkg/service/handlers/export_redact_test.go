package handlers

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/gesellix/bose-soundtouch/pkg/service/datastore"
)

// The shapes below follow what real diagnostic reports contained: a linked
// Deezer/Amazon source in Sources.xml and the service's full.xml, a speaker
// <source> with a secret attribute, and speaker logread lines of an OAuth
// refresh. All values are made up.
func TestRedactDiagnosticSecrets(t *testing.T) {
	serial := datastore.GenerateSerialSecret("DEVICEID01")
	notSerial := base64.StdEncoding.EncodeToString([]byte(`{"serial":"x","token":"y"}`))

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "music service token in credential element",
			in:   `<source id="1"><credential type="token">frUtOFAKEdeezerTOKEN0123456789</credential><sourceproviderid>14</sourceproviderid></source>`,
			want: `<source id="1"><credential type="token">[REDACTED]</credential><sourceproviderid>14</sourceproviderid></source>`,
		},
		{
			name: "other credential types are redacted too",
			in:   `<credential type="token_version_3">FAKE-amazon-refresh</credential>`,
			want: `<credential type="token_version_3">[REDACTED]</credential>`,
		},
		{
			name: "serial handle in credential element is kept",
			in:   `<credential type="token">` + serial + `</credential>`,
			want: `<credential type="token">` + serial + `</credential>`,
		},
		{
			name: "base64 JSON with more than a serial is redacted",
			in:   `<credential type="token">` + notSerial + `</credential>`,
			want: `<credential type="token">[REDACTED]</credential>`,
		},
		{
			name: "empty credential stays empty",
			in:   `<credential type="token"></credential><credential type=""/>`,
			want: `<credential type="token"></credential><credential type=""/>`,
		},
		{
			name: "speaker source secret attribute",
			in:   `<source id="10003" secret="FAKEsecretVALUE" secretType="token" type="Audio">`,
			want: `<source id="10003" secret="[REDACTED]" secretType="token" type="Audio">`,
		},
		{
			name: "speaker source serial secret is kept",
			in:   `<source id="10004" secret="` + serial + `" secretType="token" type="Audio">`,
			want: `<source id="10004" secret="` + serial + `" secretType="token" type="Audio">`,
		},
		{
			name: "bearer header in speaker log",
			in:   `CHttpInterface::Post header:  Authorization:  Bearer eyJhbGciFAKE.payload.sig`,
			want: `CHttpInterface::Post header:  Authorization:  Bearer [REDACTED]`,
		},
		{
			name: "AuthToken Bearer in speaker log",
			in:   `streaming.bose.com/streaming/account/1234567/full, AuthToken Bearer FAKEtoken123`,
			want: `streaming.bose.com/streaming/account/1234567/full, AuthToken Bearer [REDACTED]`,
		},
		{
			name: "refresh token in JSON body, grant_type kept",
			in:   `{"code":"","grant_type":"refresh_token","redirect_uri":"","refresh_token":"FAKErefresh"}`,
			want: `{"code":"","grant_type":"refresh_token","redirect_uri":"","refresh_token":"[REDACTED]"}`,
		},
		{
			name: "access token in URL query",
			in:   `URL Fetch ('https://api.deezer.com/user/me?access_token=FAKEaccess&output=xml') failed`,
			want: `URL Fetch ('https://api.deezer.com/user/me?access_token=[REDACTED]&output=xml') failed`,
		},
		{
			name: "grant_type=refresh_token form body is left alone",
			in:   `postData:code=&grant_type=refresh_token&redirect_uri=&`,
			want: `postData:code=&grant_type=refresh_token&redirect_uri=&`,
		},
		{
			name: "basic auth header",
			in:   `Authorization: Basic dXNlcjpwYXNz`,
			want: `Authorization: [REDACTED]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(redactDiagnosticSecrets([]byte(tt.in))); got != tt.want {
				t.Errorf("redactDiagnosticSecrets()\n got: %s\nwant: %s", got, tt.want)
			}
		})
	}
}

// TestAddTarBytesRedacts pins the redaction to the single function every
// archive entry goes through, so a new call site cannot skip it.
func TestAddTarBytesRedacts(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	in := `<credential type="token">FAKEdeezerTOKEN</credential>`
	if err := addTarBytes(tw, "datastore/Sources.xml", []byte(in)); err != nil {
		t.Fatalf("addTarBytes: %v", err)
	}

	entries := tarEntries(t, tw, &buf)
	got := entries["datastore/Sources.xml"]

	if strings.Contains(got, "FAKEdeezerTOKEN") {
		t.Errorf("token reached the archive: %s", got)
	}

	if !strings.Contains(got, redactedValue) {
		t.Errorf("expected %s in archive entry, got %s", redactedValue, got)
	}
}
