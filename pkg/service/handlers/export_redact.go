package handlers

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
)

// redactedValue replaces a credential in a diagnostic archive.
const redactedValue = "[REDACTED]"

var (
	// <credential type="token">VALUE</credential> in Sources.xml and the
	// service's full/sources/presets/recents XML.
	credentialElementRe = regexp.MustCompile(`(<credential\b[^>]*>)([^<]+)(</credential>)`)
	// secret="VALUE" on a speaker's <source> element.
	secretAttrRe = regexp.MustCompile(`(\bsecret=")([^"]+)(")`)

	// Log shapes seen in speaker logread and service logs.
	bearerRe       = regexp.MustCompile(`(?i)(\bBearer\s+)[A-Za-z0-9._~+/=-]+`)
	jsonTokenRe    = regexp.MustCompile(`("(?:access_token|refresh_token|id_token)"\s*:\s*")[^"]+(")`)
	queryTokenRe   = regexp.MustCompile(`(\b(?:access_token|refresh_token|id_token)=)[^&\s"'<]+`)
	authHeaderRe   = regexp.MustCompile(`(?i)(\bAuthorization:\s*)(?:Basic\s+)[A-Za-z0-9+/=]+`)
	serialHandleRe = regexp.MustCompile(`^[A-Za-z0-9+/=]+$`)
)

// redactDiagnosticSecrets removes credentials from a file before it goes into
// a diagnostic archive. Account tokens of linked music services (Deezer,
// Amazon, ...) and OAuth bearer/refresh tokens in logs are replaced with
// [REDACTED]. The {"serial": ...} handles AfterTouch puts into the credential
// field of sources it holds no secret for are kept: they identify the device a
// source belongs to and help diagnosis.
func redactDiagnosticSecrets(data []byte) []byte {
	data = credentialElementRe.ReplaceAllFunc(data, func(m []byte) []byte {
		sub := credentialElementRe.FindSubmatch(m)
		if isSerialHandle(string(sub[2])) {
			return m
		}

		return joinBytes(sub[1], []byte(redactedValue), sub[3])
	})
	data = secretAttrRe.ReplaceAllFunc(data, func(m []byte) []byte {
		sub := secretAttrRe.FindSubmatch(m)
		if isSerialHandle(string(sub[2])) {
			return m
		}

		return joinBytes(sub[1], []byte(redactedValue), sub[3])
	})
	data = bearerRe.ReplaceAll(data, []byte("${1}"+redactedValue))
	data = jsonTokenRe.ReplaceAll(data, []byte("${1}"+redactedValue+"${2}"))
	data = queryTokenRe.ReplaceAll(data, []byte("${1}"+redactedValue))
	data = authHeaderRe.ReplaceAll(data, []byte("${1}"+redactedValue))

	return data
}

// isSerialHandle reports whether v is a base64-encoded {"serial": "..."}
// object, as produced by datastore.GenerateSerialSecret, and nothing else.
func isSerialHandle(v string) bool {
	if !serialHandleRe.MatchString(v) {
		return false
	}

	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return false
	}

	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) != 1 {
		return false
	}

	_, ok := obj["serial"].(string)

	return ok
}

func joinBytes(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}

	return out
}
