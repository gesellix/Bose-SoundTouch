import { h, render } from 'preact';
import { useState, useEffect, useCallback, useRef } from 'preact/hooks';
import htm from 'htm';
import { DeviceList } from './components/DeviceList.js';
import { NowPlaying } from './components/NowPlaying.js';
import { Controls } from './components/Controls.js';
import { Presets } from './components/Presets.js';
import { Sources } from './components/Sources.js';
import { Zone } from './components/Zone.js';
import { StereoPair } from './components/StereoPair.js';
import { Recents } from './components/Recents.js';
import { Saved } from './components/Saved.js';
import { LibraryTabs } from './components/LibraryTabs.js';
import { Browse, BROWSE_TABS, isBrowseTab } from './components/Browse.js';
import { TTS } from './components/TTS.js';
import { Announcements } from './components/Announcements.js';
import { ContentPlaybackCommand } from './components/ContentPlaybackCommand.js';
import { MemberSettings } from './components/MemberSettings.js';
import { api } from './api.js';
import { isSoundTouch10StereoPair } from './stereoPresentation.mjs';
import { previousDetailTarget } from './devicePresentation.js';
import { removeDeviceAndRefresh } from './deviceRemoval.js';
import {
    DISCRETE_COMMAND_READBACK_DELAYS_MS,
    contentExpectation,
    trackSkipExpectation,
    useDiscreteCommand,
} from './discreteCommand.js';
import {
    mergeZoneVolumeReadback,
    maxZoneVolume,
    previewZoneVolume,
    sameZoneMemberVolumes,
    zoneMemberVolumes,
} from './zoneVolumePreview.mjs';
import { zoneTopologyFingerprint } from './zonePresentation.mjs';
import { useSaved } from './useSaved.js';

const html = htm.bind(h);

// The Browse tab to open and remember, read best-effort so the player still
// renders when storage is unavailable.
const BROWSE_TAB_STORAGE_KEY = 'aftertouch.player.browseTab';

function readStoredBrowseTab() {
    try {
        const stored = localStorage.getItem(BROWSE_TAB_STORAGE_KEY);
        if (isBrowseTab(stored)) return stored;
    } catch (err) {
        // fall through to the default
    }
    return BROWSE_TABS[0].id;
}

// Reconnect backoff for the status socket, doubling from base to max.
const RECONNECT_BASE_MS = 1000;
const RECONNECT_MAX_MS = 15000;

function statusRevision(status) {
    const revision = status?.revision;
    return Number.isSafeInteger(revision) && revision >= 0 ? revision : null;
}

function statusEpoch(status) {
    const epoch = status?.epoch;
    return Number.isSafeInteger(epoch) ? epoch : null;
}

// The server advances DeviceStatus.revision on every projection, so a frame
// carrying a revision no newer than what we already hold is stale -- a slow
// `devices` snapshot overtaken by a `status_update` delta, or a REST refresh
// overtaken by either. A device we have never seen is always accepted.
//
// Revisions are only comparable within one epoch. A device id backed by a new
// DeviceConnection, or a restarted service, restarts its revisions at 0, and
// without the epoch check the browser would reject every later frame for that
// id and display a status frozen at whatever it last held.
function acceptsNewerStatus(current, incoming) {
    const currentEpoch = statusEpoch(current);
    const incomingEpoch = statusEpoch(incoming);
    if (currentEpoch !== null && incomingEpoch !== null && incomingEpoch !== currentEpoch) {
        return incomingEpoch > currentEpoch;
    }

    const currentRevision = statusRevision(current);
    const incomingRevision = statusRevision(incoming);
    if (currentRevision === null) return true;
    return incomingRevision !== null && incomingRevision > currentRevision;
}

export function mergeDevicesSnapshot(previous, snapshot) {
    const devices = Object.fromEntries(Object.entries(snapshot || {}).map(([deviceId, incoming]) => {
        const current = Object.prototype.hasOwnProperty.call(previous, deviceId)
            ? previous[deviceId] : null;
        if (!current) {
            return [deviceId, incoming];
        }
        const samePendingRevision = current.settingsIdentityPending && !staleSettingsTargets(incoming, current) &&
            statusEpoch(current.status) === statusEpoch(incoming?.status) &&
            current.status?.revision === incoming?.status?.revision;
        if (acceptsNewerStatus(current.status, incoming?.status) || samePendingRevision) {
            return [deviceId, mergePhysicalSettingsStatus(incoming, current)];
        }
        // Keep the whole entry we already hold, not just its status. The
        // server derives stereoPair from the very status.Group this snapshot
        // lost the comparison on, so taking the incoming projection alongside
        // the newer status would describe a pair the newer status already
        // dissolved. The next snapshot carries a status we accept together
        // with a matching projection, and one is due within 5s (sooner in
        // practice: whatever produced the newer status also queued a
        // device-list broadcast).
        return [deviceId, mergePhysicalSettingsStatus(current, incoming)];
    }));
    return reconcileZoneMemberships(refreshAcceptedZoneMembers(devices));
}

// The server projects a member's zoneMembership from its master's status, but
// each entry above is accepted on its own revision. A join or dissolution that
// only moves the master's revision would leave the member's entry claiming the
// old state. Derive membership from the zones we accepted instead, so the
// master's zone and its members' memberships can't disagree. A stale snapshot
// can't revive a membership this way, because the master's zone is still
// revision-gated.
function reconcileZoneMemberships(devices) {
    const claims = new Map();
    for (const [masterId, device] of Object.entries(devices)) {
        const zone = device?.zone;
        if (zone?.masterControlId !== masterId || !Array.isArray(zone.members)) continue;
        for (const member of zone.members) {
            if (!member?.controlId || member.controlId === masterId) continue;
            claims.set(member.controlId, [...(claims.get(member.controlId) || []), masterId]);
        }
    }

    return Object.fromEntries(Object.entries(devices).map(([id, device]) => {
        const masters = claims.get(id) || [];
        if (masters.length !== 1) {
            if (!device?.zoneMembership) return [id, device];
            const { zoneMembership: _dropped, ...rest } = device;
            return [id, rest];
        }

        const master = devices[masters[0]];
        const masterMember = master.zone.members.find(member => member?.controlId === masters[0]);
        return [id, { ...device, zoneMembership: {
            masterControlId: masters[0],
            masterName: masterMember?.name || master.info?.name || '',
            degraded: Boolean(master.zone.degraded),
        } }];
    }));
}

// Mirrors projectedConnectivity on the server. Null when the status doesn't say.
function statusConnectivity(status) {
    if (status?.connectivity) return status.connectivity;
    if (typeof status?.isConnected !== 'boolean') return null;
    return status.isConnected ? 'online' : 'offline';
}

function withMemberConnectivity(member, identity, connectivity) {
    if (!connectivity || connectivity === member.connectivity) return member;
    const available = connectivity === 'online';
    return { ...member, connectivity, available,
        physicalMembers: member.physicalMembers?.map(physical => physical?.deviceId === identity
            ? { ...physical, connectivity, available } : physical) };
}

// Zone volume and availability depend on every member's accepted status, not
// just the master's revision. Keep accepted topology intact and update only the
// matching logical members' values; a stale master snapshot cannot revive old
// membership.
function refreshAcceptedZoneMembers(devices) {
    return Object.fromEntries(Object.entries(devices).map(([id, device]) => {
        if (!Array.isArray(device?.zone?.members)) return [id, device];
        let changed = false;
        let availabilityChanged = false;
        const members = device.zone.members.map(member => {
            const current = devices[member.controlId];
            const identity = current?.info?.device_id;
            if (current?.volumeIdentityPending || !identity || identity !== member.hwId ||
                !member.deviceIds?.includes(identity)) return member;
            const refreshed = withMemberConnectivity(member, identity,
                statusConnectivity(current.status));
            if (refreshed !== member) {
                changed = true;
                availabilityChanged = true;
            }
            const expectedPair = member.stereoPair;
            const currentPair = current.stereoPair;
            if (Boolean(expectedPair) !== Boolean(currentPair)) return refreshed;
            if (expectedPair && JSON.stringify(volumePairIdentity(expectedPair)) !==
                JSON.stringify(volumePairIdentity(currentPair))) return refreshed;
            const group = current.status?.group;
            if (expectedPair) {
                const reportedPair = { id: String(group?.ID || '').trim(),
                    masterDeviceId: String(group?.MasterDeviceID || '').trim(),
                    members: (group?.Roles?.Roles || []).map(role => ({
                        deviceId: String(role.DeviceID || '').trim(), role: String(role.Role || '').trim().toUpperCase(),
                    })) };
                if (JSON.stringify(volumePairIdentity(expectedPair)) !==
                    JSON.stringify(volumePairIdentity(reportedPair))) return refreshed;
            } else if (group?.ID || group?.MasterDeviceID || group?.Roles?.Roles?.length) return refreshed;
            const volume = current.status?.volume?.ActualVolume;
            if (!Number.isSafeInteger(volume) || volume < 0 || volume > 100 ||
                refreshed.actualVolume === volume) return refreshed;
            changed = true;
            return { ...refreshed, actualVolume: volume };
        });
        if (!changed) return [id, device];
        const volumes = members.map(member => member.actualVolume).filter(Number.isFinite);
        const zone = { ...device.zone, members,
            volume: volumes.length ? Math.max(...volumes) : device.zone.volume };
        if (availabilityChanged) {
            zone.availableMemberCount = members.filter(member => member.available).length;
            zone.degraded = members.some(member => !member.available || member.stereoPair?.degraded);
        }
        return [id, { ...device, zone }];
    }));
}

function volumePairIdentity(pair) {
    return [pair?.id, pair?.masterDeviceId,
        (pair?.members || []).map(member => [member.deviceId, member.role]).sort()];
}

// A status-only readback can overtake the inventory carrying its projection.
// Only identity transitions fence sound; volume/capability changes do not.
function settingsStatusIdentity(status) {
    const group = status?.group;
    return JSON.stringify([statusEpoch(status), group?.ID || '', group?.MasterDeviceID || '',
        (group?.Roles?.Roles || []).map(member => [member.DeviceID, member.Role]).sort()]);
}

function settingsTopology(device) {
    return JSON.stringify([
        device?.info?.device_id || '',
        device?.stereoPair?.id || '',
        device?.stereoPair?.masterDeviceId || '',
        (device?.stereoPair?.members || []).map(member => [member.deviceId, member.role]).sort(),
    ]);
}

// A master revision does not order registry changes of its hidden peer.
// Retain newer connection evidence when a delayed inventory uses an older key.
function staleSettingsTargets(incoming, current) {
    return (incoming?.settingsTargets || []).some(target =>
        (current?.settingsTargets || []).some(previous => {
            if (target.physicalId !== previous.physicalId) return false;
            const before = statusEpoch(previous.status), after = statusEpoch(target.status);
            return before !== null && (after === null || before > after ||
                (before === after && previous.controlId !== target.controlId));
        }));
}

// Hidden physical speakers advance independently of their logical master's
// status. Merge only child status for the same accepted identity/topology;
// taking a rejected snapshot must never revive its old pair membership.
function mergePhysicalSettingsStatus(accepted, other) {
    let pending = Boolean(accepted?.settingsIdentityPending) || staleSettingsTargets(accepted, other);
    if (!Array.isArray(accepted?.settingsTargets) || settingsTopology(accepted) !== settingsTopology(other)) {
        return pending ? { ...accepted, settingsIdentityPending: true } : accepted;
    }
    const targets = accepted.settingsTargets.map(target => {
        const candidates = (other?.settingsTargets || []).filter(candidate =>
            candidate.controlId === target.controlId && candidate.physicalId === target.physicalId && candidate.role === target.role);
        const candidate = candidates.length === 1 ? candidates[0] : null;
        if (!candidate || !acceptsNewerStatus(target.status, candidate.status)) return target;
        pending ||= settingsStatusIdentity(target.status) !== settingsStatusIdentity(candidate.status);
        return { ...target, status: candidate.status };
    });
    return { ...accepted, settingsTargets: targets, settingsIdentityPending: pending };
}

function replaceDevice(previous, deviceId, device) {
    return Object.fromEntries([
        ...Object.entries(previous),
        [deviceId, device],
    ]);
}

export function mergeStatusUpdate(previous, deviceId, status) {
    // Object.prototype.hasOwnProperty, not a plain previous[deviceId] truthy
    // check: a deviceId of "__proto__" or "constructor" would otherwise
    // resolve through the prototype chain to a truthy value and pass the
    // check despite not being a real, known device.
    if (!Object.prototype.hasOwnProperty.call(previous, deviceId)) {
        const physicalId = status?.bass?.DeviceID || status?.balance?.DeviceID ||
            status?.volume?.DeviceID || status?.nowPlaying?.DeviceID;
        if (!physicalId) return previous;
        let changed = false;
        const devices = Object.fromEntries(Object.entries(previous).map(([id, device]) => {
            let memberChanged = false;
            let pending = Boolean(device.settingsIdentityPending);
            const targets = device.settingsTargets?.map(target => {
                if (target.controlId !== deviceId || target.physicalId !== physicalId ||
                    !acceptsNewerStatus(target.status, status)) return target;
                changed = memberChanged = true;
                pending ||= settingsStatusIdentity(target.status) !== settingsStatusIdentity(status);
                return { ...target, status };
            });
            return [id, memberChanged ? { ...device, settingsTargets: targets, settingsIdentityPending: pending } : device];
        }));
        return changed ? devices : previous;
    }
    if (!acceptsNewerStatus(previous[deviceId]?.status, status)) return previous;
    return refreshAcceptedZoneMembers(replaceDevice(previous, deviceId, {
        ...previous[deviceId],
        status,
        settingsIdentityPending: previous[deviceId].settingsIdentityPending ||
            settingsStatusIdentity(previous[deviceId].status) !== settingsStatusIdentity(status),
        // A status delta carries no fresh info identity. After a connection
        // replacement, wait for a full accepted inventory before deriving its
        // contribution to a retained logical group.
        volumeIdentityPending: previous[deviceId].volumeIdentityPending ||
            statusEpoch(previous[deviceId].status) !== statusEpoch(status),
        settingsTargets: previous[deviceId].settingsTargets?.map(target =>
            target.controlId === deviceId && target.physicalId === previous[deviceId].info?.device_id &&
            acceptsNewerStatus(target.status, status) ? { ...target, status } : target),
    }));
}

export function DeviceDetail({
    deviceId,
    devices,
    onBack,
    onDevicesChanged,
    onSelectZoneMember,
    notify,
    onRemove,
    onStatusReadback,
    onNavigate,
    commandReadbackDelays = DISCRETE_COMMAND_READBACK_DELAYS_MS,
    recentsRefreshToken = 0,
    saved,
    libraryTab,
    onLibraryTabChange,
}) {
    const device = devices[deviceId];
    const status = device?.status;
    const physicalId = device?.info?.device_id;
    const nowPlayingDeviceId = status?.nowPlaying?.DeviceID;
    // A delta can carry the new speaker's status before its inventory identity.
    const savedTarget = !device?.volumeIdentityPending &&
        (!nowPlayingDeviceId || nowPlayingDeviceId === physicalId) ? physicalId : null;
    const controlsMode = device?.zone && !device.zone.isStandalone &&
        device.zone.masterControlId === deviceId ? 'zone' : 'device';
    const topologyFingerprint = zoneTopologyFingerprint(device?.zone);
    const memberEpochs = controlsMode === 'zone' ? (device.zone.members || []).map(member =>
        [member.controlId, statusEpoch(devices[member.controlId]?.status)]) : [];
    const controlsTargetKey = `${deviceId}:${controlsMode}:${statusEpoch(status) ?? ''}:${topologyFingerprint}:${JSON.stringify(memberEpochs)}`;
    const [zoneVolumePreview, setZoneVolumePreview] = useState(null);
    const previewExpiryRef = useRef(null);

    function clearPreviewExpiry() {
        if (previewExpiryRef.current !== null) {
            clearTimeout(previewExpiryRef.current);
            previewExpiryRef.current = null;
        }
    }

    // Same dependency as the Controls key below: whenever Controls remounts,
    // its scheduler drops pending callbacks, so a preview it started would
    // never be confirmed or rejected.
    useEffect(() => {
        clearPreviewExpiry();
        setZoneVolumePreview(null);
    }, [controlsTargetKey]);
    useEffect(() => () => clearPreviewExpiry(), []);

    const authoritativeZoneVolumes = zoneMemberVolumes(device?.zone);
    const authoritativeZoneVolumeFingerprint = JSON.stringify(authoritativeZoneVolumes);

    useEffect(() => {
        if (zoneVolumePreview?.phase !== 'reconciling') return;
        if (!sameZoneMemberVolumes(zoneVolumePreview.volumes, authoritativeZoneVolumes)) return;

        clearPreviewExpiry();
        setZoneVolumePreview(null);
    }, [authoritativeZoneVolumeFingerprint, zoneVolumePreview]);
    const {
        command,
        busy: commandBusy,
        statusText: commandStatus,
        run: runDiscreteCommand,
    } = useDiscreteCommand({
        deviceId,
        status,
        onStatusReadback,
        readbackDelays: commandReadbackDelays,
        currentTargetIdentity: savedTarget,
    });
    const source = status?.nowPlaying?.Source;
    const playStatus = status?.nowPlaying?.PlayStatus;

    // A speaker that is offline, or that has not been polled yet, reports no
    // state to predict an outcome from. Reconciling such a command is
    // impossible, but disabling the control is worse: that is exactly the
    // speaker you want to power cycle or prod. These fall back to the
    // behaviour from before reconciliation -- send the key, report nothing --
    // rather than going dead.
    function togglePower() {
        if (!source) {
            api.power(deviceId);
            return;
        }
        runDiscreteCommand(source === 'STANDBY' ? 'power-on' : 'power-off',
            () => api.powerChecked(deviceId));
    }

    function togglePlayback() {
        if (!playStatus) {
            api.key(deviceId, 'PLAY');
            return;
        }
        const isPlaying = playStatus === 'PLAY_STATE';
        runDiscreteCommand(isPlaying ? 'pause' : 'play',
            () => api.keyChecked(deviceId, isPlaying ? 'PAUSE' : 'PLAY'));
    }

    function toggleMute() {
        const muted = status?.volume?.MuteEnabled;
        if (typeof muted !== 'boolean') {
            api.key(deviceId, 'MUTE');
            return;
        }
        runDiscreteCommand(muted ? 'mute-off' : 'mute-on',
            () => api.keyChecked(deviceId, 'MUTE'));
    }

    function toggleShuffle() {
        const shuffle = status?.nowPlaying?.ShuffleSetting;
        if (!shuffle) {
            api.key(deviceId, 'SHUFFLE_ON');
            return;
        }
        const target = shuffle === 'SHUFFLE_ON' ? 'SHUFFLE_OFF' : 'SHUFFLE_ON';
        runDiscreteCommand(target === 'SHUFFLE_ON' ? 'shuffle-on' : 'shuffle-off',
            () => api.keyChecked(deviceId, target));
    }

    function cycleRepeat() {
        const repeat = status?.nowPlaying?.RepeatSetting;
        if (!repeat) {
            api.key(deviceId, 'REPEAT_OFF');
            return;
        }
        const target = repeat === 'REPEAT_OFF' ? 'REPEAT_ALL'
            : repeat === 'REPEAT_ALL' ? 'REPEAT_ONE' : 'REPEAT_OFF';
        runDiscreteCommand(`repeat-${target.substring('REPEAT_'.length).toLowerCase()}`,
            () => api.keyChecked(deviceId, target));
    }

    function previousTrack() {
        runDiscreteCommand('previous-track',
            () => api.keyChecked(deviceId, 'PREV_TRACK'),
            trackSkipExpectation(status?.nowPlaying,
                Boolean(status?.nowPlaying?.SkipPreviousEnabled)));
    }

    function nextTrack() {
        runDiscreteCommand('next-track',
            () => api.keyChecked(deviceId, 'NEXT_TRACK'),
            trackSkipExpectation(status?.nowPlaying,
                Boolean(status?.nowPlaying?.SkipEnabled)));
    }

    function selectPreset(preset) {
        if (!preset?.ContentItem) return;
        runDiscreteCommand('preset',
            () => api.controlChecked(deviceId, 'preset', preset.ID),
            { ...contentExpectation(preset.ContentItem), targetId: String(preset.ID) });
    }

    function playRecent(item) {
        playLibraryItem('recent', item?.ContentItem, item?.ID || item?.UTCTime);
    }

    function playSaved(content, id) {
        if (savedTarget) playLibraryItem('saved', content, id, { targetIdentity: savedTarget });
    }

    function playLibraryItem(action, content, id, options) {
        if (!content?.Location) return;
        runDiscreteCommand(action, () => api.playChecked(deviceId, {
            source: content.Source,
            type: content.Type,
            location: content.Location,
            sourceAccount: content.SourceAccount,
            itemName: content.ItemName,
            containerArt: content.ContainerArt,
            isPresetable: content.IsPresetable,
        }), {
            ...contentExpectation(content),
            targetId: String(id || content.Location),
        }, options);
    }
    if (!device) {
        return html`
            <div class="page-header">
                <button class="back-btn" onClick=${onBack}>← Back</button>
            </div>
            <p>Device not found.</p>
        `;
    }


    function beginGroupVolume(level, generation) {
        clearPreviewExpiry();
        setZoneVolumePreview(current => {
            const startingVolumes = current?.controlId === deviceId
                ? current.volumes
                : zoneMemberVolumes(device.zone);
            return {
                controlId: deviceId,
                generation,
                phase: 'active',
                startingLevel: level,
                startingVolumes,
                volumes: startingVolumes,
            };
        });
    }

    function previewGroupVolume(level, generation) {
        clearPreviewExpiry();
        setZoneVolumePreview(current => {
            const continuing = current?.controlId === deviceId &&
                current.generation === generation && current.phase === 'active';
            const startingVolumes = continuing
                ? current.startingVolumes
                : zoneMemberVolumes(device.zone);
            const startingLevel = continuing
                ? current.startingLevel
                : maxZoneVolume(startingVolumes);
            return {
                controlId: deviceId,
                generation,
                phase: 'active',
                startingLevel,
                startingVolumes,
                volumes: previewZoneVolume(startingVolumes, startingLevel, level),
            };
        });
    }

    function reconcileGroupVolume(data, generation) {
        clearPreviewExpiry();
        setZoneVolumePreview(current => {
            if (current?.controlId !== deviceId || current.generation !== generation) return current;
            return {
                ...current,
                phase: 'reconciling',
                volumes: mergeZoneVolumeReadback(current.volumes, data),
            };
        });
        previewExpiryRef.current = setTimeout(() => {
            previewExpiryRef.current = null;
            setZoneVolumePreview(current =>
                current?.controlId === deviceId && current.generation === generation &&
                    current.phase === 'reconciling'
                    ? null
                    : current);
        }, 1200);
    }

    function rejectGroupVolumePreview(generation) {
        clearPreviewExpiry();
        setZoneVolumePreview(current =>
            current?.controlId === deviceId && current.generation === generation
                ? null
                : current);
    }

    return html`
        <div class="device-detail">
            <div class="page-header">
                <button class="back-btn" onClick=${onBack}>← Back</button>
                <button
                    class="btn-icon command-btn ${command?.action?.startsWith('power-') ? command.outcome : ''}"
                    onClick=${togglePower}
                    title="Power"
                    disabled=${commandBusy}
                    aria-busy=${command?.action?.startsWith('power-') && commandBusy ? 'true' : null}
                >
                    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
                        <path d="M12 2v8" />
                        <path d="M18.36 6.64a9 9 0 1 1-12.73 0" />
                    </svg>
                </button>
            </div>
            <${NowPlaying} nowPlaying=${device.status?.nowPlaying} deviceId=${deviceId}
                physicalId=${device.info?.device_id} epoch=${device.status?.epoch} presets=${device.status?.presets}
                onStatusReadback=${onStatusReadback} saved=${saved} />
            <${Controls}
                key=${controlsMode === 'zone' ? controlsTargetKey : deviceId}
                deviceId=${deviceId}
                device=${device}
                devices=${devices}
                status=${device.status}
                command=${command}
                commandBusy=${commandBusy}
                commandStatus=${commandStatus}
                onTogglePlayback=${togglePlayback}
                onToggleMute=${toggleMute}
                onToggleShuffle=${toggleShuffle}
                onCycleRepeat=${cycleRepeat}
                onPreviousTrack=${previousTrack}
                onNextTrack=${nextTrack}
                onZoneVolumeStart=${beginGroupVolume}
                onZoneVolumePreview=${previewGroupVolume}
                onZoneVolumeReadback=${reconcileGroupVolume}
                onZoneVolumeFailure=${rejectGroupVolumePreview}
            />
            <${LibraryTabs} deviceId=${deviceId} selectedTab=${libraryTab} onTabChange=${onLibraryTabChange}
                presets=${html`<${Presets}
                    key=${JSON.stringify([deviceId, device.info?.device_id, status?.epoch])}
                    deviceId=${deviceId} physicalId=${device.info?.device_id} status=${status}
                    command=${command} commandBusy=${commandBusy} onSelect=${selectPreset}
                    onStatusReadback=${onStatusReadback} />`}
                saved=${html`<${Saved} saved=${saved} status=${status} command=${command}
                    commandBusy=${commandBusy} onPlay=${savedTarget ? playSaved : undefined} />`}
                recents=${html`<${Recents} deviceId=${deviceId} physicalId=${device.info?.device_id}
                    epoch=${status?.epoch} revision=${status?.recentsRevision} refreshToken=${recentsRefreshToken}
                    presets=${status?.presets} command=${command} commandBusy=${commandBusy}
                    onPlay=${playRecent} saved=${saved} showHeading=${false} />`}
            />
            <${Sources}
                deviceId=${deviceId}
                status=${device.status}
                onStatusReadback=${status => onStatusReadback(deviceId, status)}
                onNavigate=${onNavigate}
            />
            <${StereoPair}
                deviceId=${deviceId}
                device=${device}
                devices=${devices}
                onChanged=${onDevicesChanged}
                notify=${notify}
            />
            ${isSoundTouch10StereoPair(device) ? html`
                <aside class="stereo-pair-note" role="note" aria-label="Stereo pair limitation">
                    <strong>AirPlay unavailable while paired.</strong>
                    <span>SoundTouch 10 speakers cannot use AirPlay while paired. Unpair them to use AirPlay.</span>
                </aside>
            ` : null}
            <${Zone}
                deviceId=${deviceId}
                devices=${devices}
                onSelectMember=${onSelectZoneMember}
                volumePreview=${zoneVolumePreview?.controlId === deviceId
                    ? zoneVolumePreview.volumes
                    : null}
            />
            ${!device.zone ? html`<${MemberSettings} deviceId=${deviceId} device=${device} nested=${false} />` : null}
            ${!device.stereoPair ? html`
                <div class="device-management-section">
                    <div class="section-title">Device management</div>
                    <button type="button"
                            class="btn-secondary device-remove-action"
                            aria-label=${`Remove ${device.info?.name || deviceId} from AfterTouch`}
                            onClick=${() => onRemove(deviceId)}>
                        <svg width="16" height="16" viewBox="0 0 24 24" fill="none"
                             stroke="currentColor" stroke-width="2" stroke-linecap="round"
                             stroke-linejoin="round" aria-hidden="true">
                            <path d="M3 6h18" />
                            <path d="M8 6V4h8v2" />
                            <path d="M19 6l-1 14H6L5 6" />
                            <path d="M10 11v5" />
                            <path d="M14 11v5" />
                        </svg>
                        <span>Remove from AfterTouch</span>
                    </button>
                </div>
            ` : null}
        </div>
    `;
}

function App() {
    const [devices, setDevices] = useState({});
    const [page, setPage] = useState('devices');
    const [selectedId, setSelectedId] = useState(null);
    // Device-detail pages opened from a zone's member rows, most recent
    // last, so Back retraces them instead of dropping to the device list.
    const [detailOrigins, setDetailOrigins] = useState([]);
    const [toast, setToast] = useState(null);
    const [version, setVersion] = useState(null);
    const [isDiscovering, setIsDiscovering] = useState(false);
    // 'connecting' until the first frame arrives, so a page opened while the
    // service is down does not claim the connection was lost.
    const [connection, setConnection] = useState('connecting');
    const [recentsRefreshToken, setRecentsRefreshToken] = useState(0);
    const [savedRefreshToken, setSavedRefreshToken] = useState(0);
    const [libraryTab, setLibraryTab] = useState('presets');
    const saved = useSaved(savedRefreshToken);
    const [contentPlaybackRequest, setContentPlaybackRequest] = useState(null);
    const [contentPlaybackBusy, setContentPlaybackBusy] = useState(false);
    const contentPlaybackRef = useRef({ generation: 0, busy: false });

    const getPageTitle = () => {
        if (page === 'devices') return 'Devices';
        if (page === 'device') {
            const device = devices[selectedId];
            const name = device?.info?.name || selectedId || 'Device Detail';
            const ip = device?.info?.ip_address;
            if (ip) {
                return html`
                    <div class="title-with-subtitle">
                        <span class="main-title">${name}</span>
                        <span class="sub-title">${ip}</span>
                    </div>
                `;
            }
            return name;
        }
        if (isBrowseTab(page)) return 'Browse';
        if (page === 'tts') return 'TTS';
        return 'AfterTouch';
    };

    useEffect(() => {
        fetch('/api/control/version')
            .then(res => res.json())
            .then(resp => {
                if (resp.success) {
                    setVersion(resp.data);
                }
            })
            .catch(err => console.error('Failed to fetch version:', err));

        const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
        let socket = null;
        let reconnectTimer;
        let backoff = RECONNECT_BASE_MS;
        let closed = false;

        const handleMessage = (event) => {
            const msg = JSON.parse(event.data);
            if (msg.type === 'devices') {
                setDevices(previous => mergeDevicesSnapshot(previous, msg.data));
            } else if (msg.type === 'discovery_status') {
                if (msg.data?.isDiscovering !== undefined) {
                    setIsDiscovering(msg.data.isDiscovering);
                } else if (msg.data?.status === 'starting') {
                    setIsDiscovering(true);
                } else if (msg.data?.status === 'completed') {
                    setIsDiscovering(false);
                }

                if (msg.data?.status === 'completed') {
                    showToast(`Found ${msg.data.deviceCount} device(s)`);
                }
            } else if (msg.type === 'status_update' && msg.deviceId) {
                setDevices(previous => mergeStatusUpdate(previous, msg.deviceId, msg.data));
            } else if (msg.type === 'saved_changed') {
                setSavedRefreshToken(token => token + 1);
            }
        };

        // Reconnect in place rather than reloading. Reloading a page whose
        // own document is served by the service cannot work while the service
        // is down: it replaces a working UI with the browser's error page and
        // loses everything the page held. Reconnecting keeps the page usable
        // and recovers on its own when the service returns.
        //
        // This is safe because each status carries the epoch of the
        // connection that produced it. A restarted service publishes
        // revisions from 0 again, which the browser would otherwise reject
        // forever; a newer epoch is accepted regardless of its revision, so a
        // reconnected socket resynchronises without a reload.
        function connect() {
            if (closed) return;

            const ws = new WebSocket(`${protocol}//${location.host}/api/control/ws`);
            socket = ws;

            ws.onopen = () => {
                backoff = RECONNECT_BASE_MS;
                setConnection('online');
                setRecentsRefreshToken(token => token + 1);
                setSavedRefreshToken(token => token + 1);
            };

            ws.onmessage = handleMessage;

            ws.onclose = () => {
                if (closed || socket !== ws) return;

                setConnection('offline');
                reconnectTimer = setTimeout(connect, backoff);
                backoff = Math.min(backoff * 2, RECONNECT_MAX_MS);
            };
        }

        connect();

        return () => {
            closed = true;
            clearTimeout(reconnectTimer);
            socket?.close();
        };
    }, []);

    useEffect(() => {
        if (selectedId && !devices[selectedId]) {
            setSelectedId(null);
            if (page === 'device') setPage('devices');
        }
    }, [devices, selectedId, page]);

    function showToast(msg) {
        setToast(null);
        setTimeout(() => setToast(msg), 10);
        setTimeout(() => setToast(null), 3000);
    }

    const navigate = useCallback((p, id = null) => {
        setDetailOrigins([]);
        // A page name doubles as the Browse tab, so remember it for the nav.
        if (isBrowseTab(p)) {
            try {
                localStorage.setItem(BROWSE_TAB_STORAGE_KEY, p);
            } catch (err) {
                // Remembering the tab must not block navigation.
            }
        }
        setPage(p);
        setSelectedId(id);
    }, []);

    function openZoneMember(controlId) {
        // A zone member is an ordinary inventory entry, so open its live
        // entry; the row of the page already open is not a navigation.
        if (!controlId || controlId === selectedId || !devices[controlId]) return;

        setDetailOrigins(origins => [...origins, selectedId]);
        setSelectedId(controlId);
        setPage('device');
    }

    function backFromDevice() {
        const { id, origins } = previousDetailTarget(detailOrigins, devices);
        if (!id) {
            navigate('devices');
            return;
        }

        setDetailOrigins(origins);
        setSelectedId(id);
        setPage('device');
    }

    async function discover() {
        showToast('Discovering devices…');
        await api.discover();
    }

    async function refreshDevices() {
        const resp = await api.devices();
        if (!resp?.success) throw new Error(resp?.error || 'Failed to refresh devices');
        // Ordered like the WebSocket frames: a slow REST snapshot must not
        // clobber a newer status that arrived over the socket meanwhile.
        setDevices(previous => mergeDevicesSnapshot(previous, resp.data));
    }

    function mergeDeviceReadback(deviceId, status, readbackInfo = null) {
        setDevices(previous => {
            if (readbackInfo?.device_id &&
                previous[deviceId]?.info?.device_id !== readbackInfo.device_id) {
                return previous;
            }
            return mergeStatusUpdate(previous, deviceId, status);
        });
    }

    function startContentPlayback(request) {
        if (contentPlaybackRef.current.busy) return false;
        const targetIdentity = devices[request.deviceId]?.info?.device_id;
        if (!targetIdentity) {
            showToast('Playback target is no longer available');
            return false;
        }

        contentPlaybackRef.current.busy = true;
        contentPlaybackRef.current.generation += 1;
        setContentPlaybackBusy(true);
        setContentPlaybackRequest({
            ...request,
            key: `content-playback-${contentPlaybackRef.current.generation}`,
            targetIdentity,
        });
        return true;
    }

    function updateContentPlaybackState(state) {
        contentPlaybackRef.current.busy = state.busy;
        setContentPlaybackBusy(state.busy);
    }

    function clearContentPlayback() {
        if (contentPlaybackRef.current.busy) return;
        setContentPlaybackRequest(null);
    }

    async function removeDevice(id) {
        const name = devices[id]?.info?.name || id;
        if (!confirm(`Remove "${name}" from AfterTouch?\n\nThis does not reset the speaker. A device still online may reappear after the next discovery scan.`)) {
            return;
        }
        await removeDeviceAndRefresh({
            id,
            name,
            remove: api.removeDevice,
            refresh: refreshDevices,
            showDeviceList: () => navigate('devices'),
            notify: showToast,
        });
    }

    return html`
        <div class="app">
            <nav class="navbar">
                <a class="brand" href="/?chooser" title="AfterTouch home">
                    <img src="/app/static/img/logo.svg" alt="AfterTouch" class="nav-logo" />
                    <div class="brand-text">
                        <span class="brand-name">AfterTouch</span>
                        <span class="brand-subtitle">Bose SoundTouch Toolkit</span>
                    </div>
                </a>
                <div class="page-title">${getPageTitle()}</div>
                <div class="nav-links">
                    <a href="#" class="${page === 'devices' || page === 'device' ? 'active' : ''}"
                        onClick=${(e) => { e.preventDefault(); navigate('devices'); }}
                        title="Devices"
                    >
                        <img src="/app/static/img/speaker-mono.svg" alt="Devices" class="nav-device-icon" />
                    </a>
                    <a href="#" class="${isBrowseTab(page) ? 'active' : ''}"
                        onClick=${(e) => { e.preventDefault(); navigate(readStoredBrowseTab()); }}
                        title="Browse"
                    >
                        <svg class="nav-browse-icon" width="20" height="20" viewBox="0 0 24 24" fill="none"
                            stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"
                            aria-hidden="true">
                            <circle cx="11" cy="11" r="8"/>
                            <path d="m21 21-4.35-4.35"/>
                        </svg>
                    </a>
                    <a href="#" class="${page === 'tts' ? 'active' : ''}"
                        onClick=${(e) => { e.preventDefault(); navigate('tts'); }}
                        title="TTS"
                    >
                        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                            <polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/>
                            <path d="M15.54 8.46a5 5 0 0 1 0 7.07"/>
                            <path d="M19.07 4.93a10 10 0 0 1 0 14.14"/>
                        </svg>
                    </a>
                    <span class="nav-separator">|</span>
                    <button class="btn-icon" onClick=${discover} title="Discover">
                        <img src="/app/static/img/knob-mono.svg" alt="Discover" class="nav-discover-icon ${isDiscovering ? 'buzzing' : ''}" />
                    </button>
                    <a href="https://gesellix.github.io/Bose-SoundTouch/" target="_blank" rel="noopener" title="Documentation">
                        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                            <path d="M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2z"/>
                            <path d="M22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z"/>
                        </svg>
                    </a>
                </div>
            </nav>

            <${Announcements} />

            <main class="main-content">
                ${contentPlaybackRequest ? html`
                    <${ContentPlaybackCommand}
                        key=${contentPlaybackRequest.key}
                        request=${contentPlaybackRequest}
                        devices=${devices}
                        onStatusReadback=${mergeDeviceReadback}
                        onStateChange=${updateContentPlaybackState}
                        onClear=${clearContentPlayback}
                    />
                ` : null}
                ${page === 'devices' ? html`
                    <${DeviceList}
                        key="device-list"
                        devices=${devices}
                        isDiscovering=${isDiscovering}
                        onSelect=${(id) => navigate('device', id)}
                        onDiscover=${discover}
                    />
                ` : page === 'device' ? html`
                    <${DeviceDetail}
                        key=${`device-detail:${selectedId}`}
                        deviceId=${selectedId}
                        devices=${devices}
                        onBack=${backFromDevice}
                        onDevicesChanged=${refreshDevices}
                        onSelectZoneMember=${openZoneMember}
                        notify=${showToast}
                        onRemove=${removeDevice}
                        onStatusReadback=${mergeDeviceReadback}
                        recentsRefreshToken=${recentsRefreshToken}
                        saved=${saved}
                        libraryTab=${libraryTab}
                        onLibraryTabChange=${setLibraryTab}
                        onNavigate=${navigate}
                    />
                ` : isBrowseTab(page) ? html`
                    <${Browse}
                        key="browse"
                        tab=${page}
                        onSelectTab=${navigate}
                        devices=${devices}
                        onPlaybackRequest=${startContentPlayback}
                        onStatusReadback=${mergeDeviceReadback}
                        playbackBusy=${contentPlaybackBusy}
                    />
                ` : page === 'tts' ? html`
                    <${TTS} key="tts" devices=${devices} serverServiceUrl=${version?.service_url || ''} />
                ` : null}
            </main>

                ${version ? html`
                    <footer id="footer" key="footer">
                        <span>
                            AfterTouch <a href="${version.release_url || version.repo_url}" target="_blank">${version.version}</a>
                            ${version.commit && version.commit !== 'unknown' ? html`
                                ${' ('}<a href="${version.commit_url}" target="_blank">${version.commit.substring(0, 7)}</a>${')'}
                            ` : null}
                            ${version.date && version.date !== 'unknown' ? html` • ${version.date}` : null}
                        </span>
                    </footer>
                ` : null}

            ${connection !== 'online' ? html`
                <div class="connection-banner ${connection}" role="status" aria-live="polite" key="connection">
                    ${connection === 'connecting'
                        ? 'Connecting to AfterTouch…'
                        : 'Lost contact with AfterTouch. Reconnecting…'}
                </div>
            ` : null}

            ${toast ? html`<div class="toast" role="status" aria-live="polite"
                                aria-atomic="true" key="toast">${toast}</div>` : null}
        </div>
    `;
}

const appRoot = document.getElementById('app');
if (appRoot) render(html`<${App} />`, appRoot);
