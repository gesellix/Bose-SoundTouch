import { h } from 'preact';
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'preact/hooks';
import htm from 'htm';
import { api } from '../api.js';
import { SourceIcon } from '../sourceIcons.js';
import { sourceLabel } from '../sourceLabels.js';
import { CatalogPicker } from './CatalogPicker.js';
import { StoredPresets } from './StoredPresets.js';
import { canonicalLocation, sameContentLocation } from '../contentLocation.mjs';
import { currentPresetContent, previewGridSave, saveGridPreset } from '../presetMove.mjs';
import { alreadySavedMessage, createPresetHoldGesture } from '../presetHold.mjs';
import { usePresetTarget } from '../usePresetTarget.js';

const html = htm.bind(h);
const slotNumbers = [1, 2, 3, 4, 5, 6];
const noticeDurationMs = 4500;

function PresetSlot({ preset, active, command, busy, gesture, hold }) {
    const item = preset.ContentItem;
    const name = item?.ItemName || `Preset ${preset.ID}`;
    return html`
        <div class="preset-slot-wrap ${active ? 'active' : ''}">
            <button type="button"
                class="preset-slot ${item ? '' : 'empty'} ${active ? 'active' : ''} ${hold ? 'preset-holding' : ''} ${hold?.phase === 'ready' ? 'preset-hold-ready' : ''}"
                data-source=${item?.Source ?? ''}
                data-preset-slot=${preset.ID}
                onPointerDown=${event => gesture.down(event, Number(preset.ID))}
                onPointerMove=${gesture.move} onPointerUp=${gesture.up}
                onPointerCancel=${gesture.interrupted} onLostPointerCapture=${gesture.interrupted}
                onAnimationEnd=${gesture.progressEnded}
                onContextMenu=${event => event.preventDefault()} onDragStart=${event => event.preventDefault()}
                onClick=${event => gesture.click(event, Number(preset.ID))}
                onKeyDown=${event => { if (event.key === 'Escape') gesture.interrupted(); }}
                disabled=${busy} aria-pressed=${active ? 'true' : 'false'}
                aria-label=${`Preset ${preset.ID}: ${item ? name : 'empty, edit preset'}`}
                aria-busy=${command?.action === 'preset' && busy && command?.expected?.targetId === String(preset.ID) ? 'true' : null}
                title=${item ? name : `Edit empty preset ${preset.ID}`}>
                <span class="preset-hold-fill" aria-hidden="true"></span>
                <span class="preset-thumb">
                    ${item?.ContainerArt
                        ? html`<img class="preset-art" src=${item.ContainerArt} alt="" />`
                        : item && html`<${SourceIcon} source=${item.Source} className="preset-source-icon" />`}
                </span>
                <span class="preset-text">
                    ${item && html`<span class="preset-source-label">${sourceLabel(item.Source)}</span>`}
                    <span class="preset-name">${item ? name : 'Empty · Edit'}</span>
                </span>
                ${hold && html`<span class="preset-hold-caption" aria-hidden="true">
                    <span class="preset-hold-label">${planLabel(hold.slot, hold.plan)}</span>
                    <span class="preset-hold-name">${replacement(hold.slot, hold.plan) || hold.item.ItemName || 'Current playback'}</span>
                </span>`}
                <span class="preset-num">${preset.ID}</span>
            </button>
        </div>`;
}

function planLabel(slot, plan) {
    if (!plan) return `Check preset ${slot}`;
    if (plan.alreadySaved) return `Already in preset ${slot}`;
    if (plan.duplicates.length > 1) return `Choose a source for preset ${slot}`;
    if (plan.duplicates.length === 1) return `Move from preset ${plan.duplicates[0]} to ${slot}`;
    return plan.bank[slot] ? `Replace preset ${slot}` : `Save to preset ${slot}`;
}

function replacement(slot, plan) {
    const previous = plan?.bank[slot];
    const replaced = previous && !plan.alreadySaved ? `Replaces “${previous.itemName || 'Unnamed station'}”` : '';
    const copies = plan?.copiesAtRisk ?? [];
    if (!copies.length) return replaced;
    const warning = `Speaker may empty preset${copies.length === 1 ? '' : 's'} ${copies.join(', ')}`;
    return replaced ? `${replaced} · ${warning}` : warning;
}

function confirmationMessage(slot, item, plan) {
    const label = planLabel(slot, plan);
    const name = item.ItemName || 'Current playback';
    const previous = replacement(slot, plan);
    const copies = plan.duplicates.length > 1 ? ' The speaker may also empty other slots that hold the same item.' : '';
    return `${label} · ${name}.${previous ? ` ${previous}.` : ''}${copies}`;
}

function previewIsVisible(button) {
    if (!button.classList.contains('preset-hold-ready')) return false;
    const lines = button.querySelectorAll('.preset-hold-label, .preset-hold-name');
    const view = window.visualViewport;
    const top = view?.offsetTop ?? 0;
    const left = view?.offsetLeft ?? 0;
    const bottom = top + (view?.height ?? window.innerHeight);
    const right = left + (view?.width ?? window.innerWidth);
    return lines.length === 2 && Array.from(lines).every(line => {
        const bounds = line.getBoundingClientRect();
        return line.clientWidth > 0 && line.scrollWidth <= line.clientWidth &&
            bounds.top >= top && bounds.bottom <= bottom && bounds.left >= left && bounds.right <= right;
    });
}

export function Presets({ deviceId, physicalId, status, command, commandBusy = false, onSelect, onStatusReadback }) {
    const [editingSlot, setEditingSlot] = useState(null);
    const [hold, setHold] = useState(null);
    const [notice, setNotice] = useState(null);
    const [saveState, setSaveState] = useState(null);
    const [saveNotice, setSaveNotice] = useState(null);
    const latest = useRef(null);
    const pending = useRef(false);
    const confirmationText = useRef(null);
    const target = usePresetTarget(deviceId, physicalId, status?.epoch, onStatusReadback);
    const owner = JSON.stringify([deviceId, physicalId, status?.epoch]);
    const presets = status?.presets?.Preset ?? [];
    const byId = Object.fromEntries(presets.map(preset => [preset.ID, preset]));
    const current = currentPresetContent(status?.nowPlaying);
    const account = current?.SourceAccount === current?.Source ? '' : current?.SourceAccount || '';
    const identity = current ? JSON.stringify([current.Source, account, canonicalLocation(current.Source, current.Location)]) : '';
    const busy = commandBusy || ['checking', 'confirm'].includes(saveState?.phase);
    const editorOpen = editingSlot !== null;
    const playing = status?.nowPlaying?.ContentItem;
    const isActive = item => item && item.Source === playing?.Source && sameContentLocation(item.Source, item.Location, playing?.Location);
    const activeSlot = slotNumbers.find(id => isActive(byId[id]?.ContentItem));
    const holdStatus = hold && `${hold.phase === 'ready' ? 'Finishing. ' : 'Keep holding. '}${hold.plan
        ? confirmationMessage(hold.slot, hold.item, hold.plan) : `Check preset ${hold.slot}.`}`;
    const footerStatus = saveState?.phase === 'checking' ? 'Checking presets…' : holdStatus || notice?.message;

    async function save(operation, approvedBank, from) {
        if (pending.current || !operation.target.isCurrent()) return;
        pending.current = true;
        setNotice(null);
        setSaveNotice(null);
        setSaveState({ phase: 'checking' });
        try {
            const result = await saveGridPreset({ api, ...operation.target, slot: operation.slot,
                content: operation.item, previewBank: operation.previewBank, approvedBank, from });
            if (!operation.target.isCurrent()) return;
            if (result.confirmation) {
                setSaveState({ phase: 'confirm', operation, confirmation: result.confirmation });
            } else if (result.alreadySaved) {
                setSaveState(null);
                setNotice({ message: alreadySavedMessage(operation.slot) });
            } else {
                const message = result.movedFrom ? `Moved from preset ${result.movedFrom} to ${operation.slot}.`
                    : `Preset ${operation.slot} saved.`;
                setSaveState(null);
                setNotice({ message });
                setSaveNotice(result.notice ?? null);
            }
        } catch (error) {
            if (operation.target.isCurrent()) setSaveState({ phase: 'error', message: error.message });
        } finally {
            if (operation.target.isCurrent()) pending.current = false;
        }
    }

    function showNotice(result) {
        if (target.isCurrent()) setSaveNotice(result?.notice ?? null);
    }

    latest.current = { owner, current, identity, byId, deviceId, onSelect, target, save,
        preview: slot => previewGridSave(slot, current, status?.presets),
        canTap: !busy, canHold: !!current && !busy && !editorOpen, editorOpen };
    const gesture = useMemo(() => createPresetHoldGesture({
        getSnapshot: () => ({ ...latest.current, canTap: latest.current.canTap && !pending.current,
            canHold: latest.current.canHold && !pending.current }),
        onChange: (next, message = '') => {
            setHold(next);
            setNotice(message ? { message } : null);
        },
        previewIsVisible,
        onTap: slot => {
            const props = latest.current;
            if (pending.current || !props.canTap) return;
            const preset = props.byId[slot];
            if (!preset?.ContentItem) {
                setSaveState(null);
                setEditingSlot(slot);
            } else if (props.onSelect) {
                props.onSelect(preset);
            } else {
                api.control(props.deviceId, 'preset', slot);
            }
        },
        onSave: (slot, item, plan) => {
            const props = latest.current;
            if (props.canHold) props.save({ slot, item, target: props.target, previewBank: plan?.bank });
        },
    }), []);
    useLayoutEffect(() => {
        gesture.cancel();
        pending.current = false;
        setNotice(null);
        setSaveState(null);
        setSaveNotice(null);
        setEditingSlot(null);
    }, [gesture, owner]);
    useLayoutEffect(() => gesture.attach(), [gesture]);
    useLayoutEffect(() => { gesture.check(); }, [gesture, owner, identity, busy, editorOpen]);
    useLayoutEffect(() => {
        if (saveState?.phase === 'confirm') confirmationText.current?.focus();
    }, [saveState]);
    useEffect(() => {
        if (!notice) return;
        const timer = setTimeout(() => setNotice(previous => previous === notice ? null : previous), noticeDurationMs);
        return () => clearTimeout(timer);
    }, [notice]);

    function cancelConfirmation() {
        setSaveState(null);
        setNotice({ message: 'Saving cancelled.' });
    }

    function edit() {
        gesture.cancel();
        setSaveState(null);
        setEditingSlot(editorOpen ? null : activeSlot || 1);
    }

    return html`
        <div class="presets-section">
            <h3 class="section-title">Presets</h3>
            <${StoredPresets} key=${owner}
                deviceId=${deviceId} physicalId=${physicalId} epoch=${status?.epoch} revision=${status?.revision}
                onStatusReadback=${onStatusReadback} onNotice=${showNotice} />
            <div class="preset-grid">
                ${slotNumbers.map(id => html`<${PresetSlot} key=${owner + ':' + id}
                    preset=${byId[id] ?? { ID: id, ContentItem: null }}
                    active=${isActive(byId[id]?.ContentItem)} command=${command} busy=${busy}
                    gesture=${gesture} hold=${hold?.slot === id ? hold : null} />`)}
            </div>
            <div class="presets-footer">
                <div class="preset-footer-feedback">
                    ${!footerStatus && current && !busy && !editorOpen && html`<p class="preset-hold-hint">Tap to play · hold to save current playback</p>`}
                    <p class="preset-hold-status" role="status" title=${holdStatus || null}>${footerStatus}</p>
                </div>
                <button type="button" class="preset-edit-control" aria-label="Edit presets" aria-expanded=${editorOpen ? 'true' : 'false'}
                    disabled=${busy} onClick=${edit}>Edit</button>
            </div>
            ${saveState?.phase === 'confirm' && html`<div class="preset-outcome"
                onKeyDown=${event => { if (event.key === 'Escape') cancelConfirmation(); }}>
                <p role="status" tabIndex="-1" ref=${confirmationText}>
                    ${confirmationMessage(saveState.operation.slot, saveState.operation.item, saveState.confirmation)}</p>
                ${saveState.confirmation.duplicates.length > 1
                    ? saveState.confirmation.duplicates.map(id => html`<button type="button" key=${id}
                        class="btn-secondary preset-confirm" disabled=${commandBusy}
                        onClick=${() => save(saveState.operation, saveState.confirmation.bank, id)}>
                        Move from preset ${id} · ${saveState.confirmation.bank[id].itemName || 'Unnamed station'}</button>`)
                    : html`<button type="button" class="btn-secondary preset-confirm" disabled=${commandBusy}
                        onClick=${() => save(saveState.operation, saveState.confirmation.bank)}>
                        ${planLabel(saveState.operation.slot, saveState.confirmation)}</button>`}
                <button type="button" class="btn-secondary preset-cancel" onClick=${cancelConfirmation}>Cancel</button>
            </div>`}
            ${saveState?.phase === 'error' && html`<p class="settings-error" role="alert">${saveState.message}</p>`}
            ${saveNotice && html`<p class="preset-notice" role="status">${saveNotice}</p>`}
            ${editorOpen && html`<div class="preset-editor">
                <label class="preset-editor-choice">Preset
                    <select aria-label="Preset to edit" value=${editingSlot} disabled=${busy}
                        onChange=${event => { setSaveState(null); setEditingSlot(Number(event.currentTarget.value)); }}>
                        ${slotNumbers.map(id => html`<option value=${id}>${id} · ${byId[id]?.ContentItem?.ItemName ||
                            (byId[id]?.ContentItem ? 'Unnamed station' : 'Empty')}</option>`)}
                    </select>
                </label>
                <button type="button" class="btn-secondary preset-save-current" disabled=${!current || busy}
                    onClick=${() => save({ slot: editingSlot, item: current, target })}>Save current here</button>
                <div inert=${busy ? '' : null}>
                    <${CatalogPicker} key=${owner + ':' + editingSlot}
                        deviceId=${deviceId} physicalId=${physicalId} epoch=${status?.epoch}
                        slot=${editingSlot} presets=${status?.presets} sources=${status?.sources} current=${byId[editingSlot] ?? null}
                        onStatusReadback=${onStatusReadback} onClose=${() => setEditingSlot(null)}
                        onAssigned=${(_, result) => { setEditingSlot(null); showNotice(result); }} />
                </div>
            </div>`}
        </div>`;
}
