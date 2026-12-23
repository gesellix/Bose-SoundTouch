const JSON_HEADERS = { 'Content-Type': 'application/json' };
const SETTINGS_TARGET_HEADER = 'X-AfterTouch-Settings-Target';

async function req(url, opts = {}) {
    const r = await fetch(url, opts);
    return r.json();
}

// checkedReq turns a failed request into a thrown Error, tagging whether the
// failure is DEFINITIVE, meaning proof the command never reached the speaker.
//
// Only 4xx qualifies. Every 4xx on the control endpoints is produced before
// any speaker call (missing/unknown device, unparseable body, empty source,
// unknown action), so nothing was sent onward. A 5xx is NOT proof of anything:
// handleSourceControl reports a failed Client.SelectSource through
// sendControlResponse, which maps any speaker-call error to 500, and a request
// that timed out after the speaker already switched looks exactly like one it
// never received. Transport errors are ambiguous for the same reason.
//
// Callers that verify by readback must keep verifying unless the failure is
// definitive.
async function checkedReq(url, opts = {}) {
    const r = await fetch(url, opts);
    const definitive = r.status >= 400 && r.status < 500;
    let response;
    try {
        response = await r.json();
    } catch (_) {
        throw Object.assign(new Error(`Request failed (${r.status})`), { definitive, status: r.status });
    }
    if (!r.ok || response?.success === false) {
        throw Object.assign(
            new Error(response?.error || `Request failed (${r.status})`),
            { definitive, status: r.status },
        );
    }
    return response;
}

// settingsMutation returns the settings API's own answer, which already says
// whether a change was confirmed, rejected or unverified. Only a request that
// produced no such answer is ambiguous: a transport failure, or a non-JSON 5xx
// from a proxy or a timeout, can come after the speaker applied the change, so
// it is reported as unverified rather than rejected. A non-JSON 4xx never
// reached the handler that talks to the speaker.
async function settingsMutation(url, method, targetIdentity, body) {
    const headers = { [SETTINGS_TARGET_HEADER]: targetIdentity };
    const options = { method, headers };
    if (body !== undefined) {
        Object.assign(headers, JSON_HEADERS);
        options.body = JSON.stringify(body);
    }

    let response;
    try {
        response = await fetch(url, options);
    } catch (_) {
        return {
            success: false,
            outcome: 'unverified',
            error: 'The request did not complete; the change may or may not have been applied.',
        };
    }

    try {
        return await response.json();
    } catch (_) {
        if (response.status >= 400 && response.status < 500) {
            return { success: false, error: `Request failed (${response.status})` };
        }
        return {
            success: false,
            outcome: 'unverified',
            error: `The service answered ${response.status} without a result; the change may or may not have been applied.`,
        };
    }
}

export const api = {
    devices: () => req('/api/control/devices'),
    device: (id) => req(`/api/control/devices/${id}`),
    // Refreshes only /now_playing. Used by the source-selection readback,
    // which would otherwise poll every field to answer one question.
    deviceNowPlaying: (id) => req(`/api/control/devices/${id}/now-playing`),
    removeDevice: (id) => req(`/api/control/devices/${id}`, { method: 'DELETE' }),
    settings: (id) => req(`/api/control/devices/${id}/settings/`),
    setClockDisplay: (id, targetIdentity, body) => settingsMutation(
        `/api/control/devices/${id}/settings/clock-display`, 'PATCH', targetIdentity, body),
    setClockTime: (id, targetIdentity) => settingsMutation(
        `/api/control/devices/${id}/settings/clock-time`, 'POST', targetIdentity),
    setSystemTimeout: (id, targetIdentity, enabled) => settingsMutation(
        `/api/control/devices/${id}/settings/system-timeout`, 'PATCH', targetIdentity, { enabled }),
    setLanguage: (id, targetIdentity, code) => settingsMutation(
        `/api/control/devices/${id}/settings/language`, 'PATCH', targetIdentity, { code }),
    setSync: (id, targetIdentity, mode) => settingsMutation(
        `/api/control/devices/${id}/settings/sync`, 'PATCH', targetIdentity, { mode }),
    bluetoothPair: (id, targetIdentity) => settingsMutation(
        `/api/control/devices/${id}/settings/bluetooth/pair`, 'POST', targetIdentity),
    clearBluetoothPairings: (id, targetIdentity) => settingsMutation(
        `/api/control/devices/${id}/settings/bluetooth/pairings?confirmed=true`, 'DELETE', targetIdentity),
    setSourceName: (id, targetIdentity, source, sourceAccount, name) => settingsMutation(
        `/api/control/devices/${id}/settings/source-name`, 'PATCH', targetIdentity,
        { source, sourceAccount, name }),
    // What this service has seen stored or played (issue 754). Service-wide,
    // not device-scoped: the pick list exists so one speaker can be given
    // what another one had.
    catalog: () => req('/api/control/catalog'),
    discover: () => req('/api/control/discover', { method: 'POST' }),
    key: (id, key) => req(`/api/control/devices/${id}/key/${key}`, { method: 'POST' }),
    // Checked variants of the mutations the discrete-command hook issues. They
    // send the same request, but surface the failure and whether it is
    // definitive, which is what tells the hook to stop verifying (see
    // checkedReq). The plain forms keep their response-level behaviour for the
    // callers that already rely on it.
    keyChecked: (id, key) => checkedReq(`/api/control/devices/${id}/key/${key}`, { method: 'POST' }),
    volume: (id, level) => req(`/api/control/devices/${id}/volume/${level}`, { method: 'POST' }),
    zoneVolume: (id, level) => req(`/api/control/devices/${id}/zone/volume/${level}`, { method: 'POST' }),
    zoneMemberVolume: (zoneMasterId, memberId, level) =>
        req(`/api/control/devices/${zoneMasterId}/zone/member/${memberId}/volume/${level}`, { method: 'POST' }),
    bassChecked: (id, level) => checkedReq(`/api/control/devices/${id}/action/bass`, {
        method: 'POST', headers: JSON_HEADERS, body: JSON.stringify({ level }),
    }),
    balanceChecked: (id, level) => checkedReq(`/api/control/devices/${id}/action/balance`, {
        method: 'POST', headers: JSON_HEADERS, body: JSON.stringify({ level }),
    }),
    power: (id) => req(`/api/control/devices/${id}/power`, { method: 'POST' }),
    powerChecked: (id) => checkedReq(`/api/control/devices/${id}/power`, { method: 'POST' }),
    recents: (id, options = {}) => req(`/api/control/devices/${id}/recents`, options),
    saved: (options = {}) => checkedReq('/api/control/saved', { ...options, cache: 'no-store' }),
    addSaved: (item) => checkedReq('/api/control/saved', {
        method: 'POST', headers: JSON_HEADERS, body: JSON.stringify(item),
    }),
    removeSaved: (id) => checkedReq(`/api/control/saved/${encodeURIComponent(id)}`, { method: 'DELETE' }),
    zone: (id) => req(`/api/control/devices/${id}/zone`),
    zoneCandidates: (id) => req(`/api/control/devices/${id}/zone/candidates`),
    zoneAdd: (masterId, slaveId) => req(`/api/control/devices/${masterId}/zone/add/${slaveId}`, { method: 'POST' }),
    zoneRemove: (masterId, slaveId) => req(`/api/control/devices/${masterId}/zone/remove/${slaveId}`, { method: 'POST' }),
    zoneDissolve: (id) => req(`/api/control/devices/${id}/zone/dissolve`, { method: 'POST' }),
    zoneLeave: (id) => req(`/api/control/devices/${id}/zone/leave`, { method: 'POST' }),
    stereoPair: (id) => req(`/api/control/devices/${id}/stereo-pair/`),
    stereoPairCreate: (leftId, rightId, name) => req(`/api/control/devices/${leftId}/stereo-pair/`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ rightId, name }),
    }),
    stereoPairRename: (id, groupId, name) => req(`/api/control/devices/${id}/stereo-pair/`, {
        method: 'PATCH',
        headers: JSON_HEADERS,
        body: JSON.stringify({ groupId, name }),
    }),
    stereoPairDissolve: (id, groupId, group) => req(`/api/control/devices/${id}/stereo-pair/`, {
        method: 'DELETE',
        headers: JSON_HEADERS,
        body: JSON.stringify({ groupId, group }),
    }),
    play: (id, item) => req(`/api/control/devices/${id}/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(item),
    }),
    // Same request as play, but surfaces failures. Used by the source-selection
    // command path, which reports an outcome and so must be able to tell a
    // rejected write from an accepted one. play() keeps its response-level
    // behaviour for the callers that already rely on it.
    playChecked: (id, item) => checkedReq(`/api/control/devices/${id}/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(item),
    }),
    tuneInBrowse: (path) => req(path ? `/api/control/providers/tunein/navigate/${path}` : '/api/control/providers/tunein/navigate'),
    tuneInSearch: (q) => req(`/api/control/providers/tunein/search?q=${encodeURIComponent(q)}`),
    tuneInSearchNext: (cursor) => req(`/api/control/providers/tunein/search/next?cursor=${encodeURIComponent(cursor)}`),
    control: (id, action, presetId) => req(`/api/control/devices/${id}/action/${action}?id=${presetId}`),
    controlChecked: (id, action, presetId) => checkedReq(`/api/control/devices/${id}/action/${action}?id=${presetId}`),
    storePreset: (id, slotId) => req(`/api/control/devices/${id}/action/storepreset?id=${slotId}`),
    // Stores named content rather than whatever is playing, so a Library row
    // can be saved to a slot without interrupting playback (issue 700).
    storePresetContent: (id, slotId, item, options = {}) => (options.headers ? checkedReq : req)(`/api/control/devices/${id}/preset/${slotId}`, {
        signal: options.signal,
        method: 'POST',
        headers: { ...JSON_HEADERS, ...options.headers },
        body: JSON.stringify(item),
    }),
    devicePresets: (id, options) => checkedReq(`/api/control/devices/${id}/presets`, { ...options, cache: 'no-store' }),
    // Sources the service's other speakers have and this one does not
    // (issue 754). Identity only; the service never projects credentials.
    sourcesElsewhere: (id) => req(`/api/control/devices/${id}/sources-elsewhere`),
    // Gives this speaker a source one of the others has. Only the addable
    // kinds get this far; a music service has to be linked on the speaker
    // itself, and the service says so.
    addSourceElsewhere: (id, body) => req(`/api/control/devices/${id}/sources-elsewhere/add`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(body),
    }),
    // What the service stores for a speaker, and the repair for when that
    // disagrees with what the speaker reports (issue 697). The repair is the
    // one preset write that goes to the service rather than to the speaker.
    storedPresets: (id) => req(`/api/control/devices/${id}/stored-presets/`),
    repairStoredPresets: (id, drop, expected) => req(`/api/control/devices/${id}/stored-presets/repair`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ drop, expected }),
    }),
    // Takes the speaker's side for one slot: what it reports for that button
    // becomes what AfterTouch stores (issue 697). The per-slot alternative to
    // importing the speaker's whole list.
    adoptSpeakerPreset: (id, slot) => req(`/api/control/devices/${id}/stored-presets/adopt`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ slot }),
    }),
    // Empties a slot. The catalog keeps the entry, so this loses the slot's
    // contents, not the station (issue 754).
    removePreset: (id, slotId, options = {}) => (options.headers ? checkedReq : req)(`/api/control/devices/${id}/preset/${slotId}`, {
        ...options, method: 'DELETE',
    }),
    selectSource: (id, source, account) => checkedReq(`/api/control/devices/${id}/action/source`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ source, account: account ?? '' }),
    }),
    tuneInPlay: (deviceId, item) => req(`/api/control/devices/${deviceId}/providers/tunein/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(item),
    }),
    tuneInPlayChecked: (deviceId, item) => checkedReq(`/api/control/devices/${deviceId}/providers/tunein/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(item),
    }),
    radioBrowserSearch: (q) => req(`/api/control/providers/radiobrowser/search?q=${encodeURIComponent(q)}`),
    radioBrowserPlay: (deviceId, item) => req(`/api/control/devices/${deviceId}/providers/radiobrowser/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(item),
    }),
    radioBrowserPlayChecked: (deviceId, item) => checkedReq(`/api/control/devices/${deviceId}/providers/radiobrowser/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify(item),
    }),
    playURL: (deviceId, url, name, imageUrl) => req(`/api/control/devices/${deviceId}/providers/url/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ url, name, imageUrl }),
    }),
    playURLChecked: (deviceId, url, name, imageUrl) => checkedReq(`/api/control/devices/${deviceId}/providers/url/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ url, name, imageUrl }),
    }),
    speak: (deviceId, text) => req(`/api/control/devices/${deviceId}/providers/tts/play`, {
        method: 'POST',
        headers: JSON_HEADERS,
        body: JSON.stringify({ text }),
    }),
    libraryDiscover: (timeout) => req(`/api/control/providers/library/servers${timeout ? `?timeout=${timeout}` : ''}`),
    libraryServers: (id) => req(`/api/control/devices/${id}/library/servers`),
    libraryAddServer: (id, body) => req(`/api/control/devices/${id}/library/servers`, { method: 'POST', headers: JSON_HEADERS, body: JSON.stringify(body) }),
    // Nudges the speaker to re-read its sources, then returns what it has
    // (issue 580: a media server can vanish from one speaker's list).
    libraryRefreshServers: (id) => req(`/api/control/devices/${id}/library/servers/refresh`, { method: 'POST' }),
    libraryRemoveServer: (id, account) => req(`/api/control/devices/${id}/library/servers/${encodeURIComponent(account)}`, { method: 'DELETE' }),
    libraryBrowse: (id, { account, location, type, start, count }) => {
        const qs = [
            `account=${encodeURIComponent(account)}`,
            location !== undefined && location !== '' ? `location=${encodeURIComponent(location)}` : null,
            type ? `type=${encodeURIComponent(type)}` : null,
            start !== undefined ? `start=${encodeURIComponent(start)}` : null,
            count !== undefined ? `count=${encodeURIComponent(count)}` : null,
        ].filter(Boolean).join('&');
        return req(`/api/control/devices/${id}/library/browse?${qs}`);
    },
    libraryPlay: (id, body) => req(`/api/control/devices/${id}/library/play`, { method: 'POST', headers: JSON_HEADERS, body: JSON.stringify(body) }),
    libraryPlayChecked: (id, body) => checkedReq(`/api/control/devices/${id}/library/play`, { method: 'POST', headers: JSON_HEADERS, body: JSON.stringify(body) }),
};
