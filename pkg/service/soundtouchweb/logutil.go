package soundtouchweb

import (
	"log"
	"net/url"
	"strings"

	"github.com/gesellix/bose-soundtouch/pkg/models"
)

// sanitizeLog strips newline characters from s to prevent log-injection
// (CodeQL go/log-injection). Values from speakers, HTTP requests, and
// external APIs may contain attacker-controlled newlines.
func sanitizeLog(s string) string {
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\r`)

	return s
}

// logPlaybackRequest records what soundtouch-player is about to ask a speaker to
// play or switch to. A SoundTouch /select returns HTTP 200 even when the
// source is ultimately rejected: the failure only surfaces afterwards as a
// now_playing transition to an error source (see logNowPlayingError). So this
// line is frequently the only record of what was actually requested, and the
// pair (request here, error transition there) is what closes the loop when
// diagnosing source/playback failures.
//
// sourceAccount here is an account identifier (e.g. "AUX1" for a specific jack,
// or a placeholder username), not a bearer credential: the real OAuth tokens
// live in the service datastore, not in the ContentItem sent on /select. It is
// logged as-is so multi-account sources can be debugged.
func logPlaybackRequest(action, deviceID, source, sourceAccount, location, itemName string) {
	location = strings.TrimSpace(location)
	stream, wrapped := models.StationStreamURL(location)
	title := strings.TrimSpace(itemName)

	// Play URL uses the original URL as the title when a name was not supplied.
	if title == location || title == stream || strings.Contains(title, "://") || strings.HasPrefix(title, "//") {
		itemName = ""
	}

	if wrapped {
		location = stream
	}

	expectsStream := wrapped || strings.EqualFold(source, models.OrionLocalInternetRadioSource) || strings.EqualFold(source, "URL")

	log.Printf("[play] %s device=%q source=%q sourceAccount=%q location=%q itemName=%q",
		sanitizeLog(action),
		sanitizeLog(deviceID),
		sanitizeLog(source),
		sanitizeLog(sourceAccount),
		sanitizeLog(playbackLogLocation(location, expectsStream)),
		sanitizeLog(itemName),
	)
}

func playbackLogLocation(location string, expectsStream bool) string {
	if location == "" {
		return ""
	}

	target, err := url.Parse(location)
	if err != nil || models.IsOrionStationLocation(location) || strings.Contains(target.Path, models.PlaybackAdapterPath) {
		return "[redacted]"
	}

	if target.Hostname() != "" && (target.Scheme == "http" || target.Scheme == "https" || target.Scheme == "") {
		// A stream URL can carry credentials or a signature even in its path.
		origin := url.URL{Scheme: target.Scheme, Host: target.Host}
		return origin.String()
	}

	if expectsStream || target.IsAbs() || target.Host != "" {
		return "[redacted]"
	}

	// Keep speaker-native identifiers, such as a TuneIn station path, without
	// their query or fragment. Those parts can contain credentials as well.
	return target.EscapedPath()
}

// isErrorSource reports whether a now_playing source value indicates the
// speaker rejected or failed a selection rather than entering a normal state.
// It covers INVALID_SOURCE and the family of *_ERROR sources the firmware
// emits (e.g. UNKNOWN_SOURCE_ERROR).
func isErrorSource(source string) bool {
	return source == "INVALID_SOURCE" || strings.HasSuffix(source, "_ERROR")
}

// logNowPlayingError logs when a speaker's now_playing enters an error source.
// Because /select returns 200 regardless, this asynchronous transition is the
// real signal that a selection failed on the device.
func logNowPlayingError(deviceID, source, sourceAccount string) {
	log.Printf("[play] device=%q now_playing entered error source=%q sourceAccount=%q",
		sanitizeLog(deviceID),
		sanitizeLog(source),
		sanitizeLog(sourceAccount),
	)
}

// logZoneVolumePartial retains per-member failures that would otherwise only
// be returned to the requesting browser. Successful updates stay quiet.
func logZoneVolumePartial(result zoneVolumeResult) {
	if !result.Partial {
		return
	}

	failures := make([]string, 0, len(result.Members))
	for _, member := range result.Members {
		if member.Error == "" {
			continue
		}

		failures = append(failures,
			sanitizeLog(member.ControlID)+"="+sanitizeLog(member.Error))
	}

	log.Printf("[zone-volume] partial master=%q requested=%d failures=%q",
		sanitizeLog(result.MasterDeviceID),
		result.Requested,
		strings.Join(failures, "; "),
	)
}
