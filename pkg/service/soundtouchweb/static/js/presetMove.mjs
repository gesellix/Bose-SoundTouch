import { canonicalLocation } from './contentLocation.mjs';

// Use the same content identity and empty-slot rules as the preset editor.
function presetContent(item) {
    if (!item) return null;
    const source = item.Source ?? item.source ?? '';
    const location = item.Location ?? item.location ?? '';
    const account = item.SourceAccount ?? item.sourceAccount ?? '';
    if (source === 'INVALID_SOURCE' && !location) return null;
    return {
        source,
        sourceAccount: account === source ? '' : account,
        location,
        type: item.Type ?? item.type ?? '',
        itemName: item.ItemName ?? item.itemName ?? '',
        containerArt: item.ContainerArt ?? item.containerArt ?? '',
    };
}

export function currentPresetContent(nowPlaying) {
    const item = nowPlaying?.ContentItem;
    if (['STANDBY', 'INVALID_SOURCE'].includes(nowPlaying?.Source) || !item?.Source || !item?.Location || item.IsPresetable === false) return null;
    const art = nowPlaying.Art;
    return { ...item, ContainerArt: item.ContainerArt || (art?.ArtImageStatus === 'IMAGE_PRESENT' ? art.URL : '') || '' };
}

function samePresetIdentity(expected, actual) {
    return expected && actual && expected.source === actual.source && expected.sourceAccount === actual.sourceAccount &&
        canonicalLocation(expected.source, expected.location) === canonicalLocation(actual.source, actual.location);
}

function samePreset(expected, actual, allowNormalization = false) {
    if (!expected || !actual) return expected === actual;
    return samePresetIdentity(expected, actual) &&
        expected.itemName === actual.itemName &&
        (expected.type === actual.type || (allowNormalization && !expected.type)) &&
        (expected.containerArt === actual.containerArt || (allowNormalization && !expected.containerArt));
}

function presetBank(presets) {
    const entries = presets?.Preset ?? [];
    if (!presets || !Array.isArray(entries)) throw new Error('The speaker did not return its preset bank.');
    const bank = Array(7).fill(null); // Slots are numbered 1…6.
    const seen = new Set();
    for (const entry of entries) {
        const content = presetContent(entry?.ContentItem);
        const slot = Number(entry?.ID);
        if (slot === 0 && !content) continue;
        // Existing source-only presets can still be compared and preserved.
        // Creating content without a location remains unsupported.
        if (!Number.isInteger(slot) || slot < 1 || slot > 6 || seen.has(slot) || (content && !content.source)) {
            throw new Error('The speaker returned an invalid preset bank.');
        }
        seen.add(slot);
        bank[slot] = content;
    }
    return bank;
}

// A checked read makes three speaker requests. A write may also look up the
// speaker's sources and media-server artwork before sending the mutation.
// Keep the browser budget above the normal server-side request budgets.
const READ_TIMEOUT_MS = 35_000;
const WRITE_TIMEOUT_MS = 45_000;

async function timedRequest(request, timeout) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeout);
    try { return await request(controller.signal); }
    finally { clearTimeout(timer); }
}

function unverified(message, error) {
    return new Error(error?.message ? `${message} Speaker request: ${error.message}` : message);
}

// Avoid overlapping bank edits from different controls in the same player.
const activeEdits = new Set();

async function editBank({ api, deviceId, physicalId, epoch, isCurrent, onStatusReadback }, edit) {
    if (!physicalId || !Number.isSafeInteger(epoch) || epoch < 1 || !isCurrent()) {
        throw new Error('Could not verify the speaker. Reopen the preset editor.');
    }
    const headers = { 'X-AfterTouch-Preset-Target': physicalId, 'X-AfterTouch-Preset-Epoch': String(epoch) };
    if (activeEdits.has(physicalId)) throw new Error('Another preset change is still being checked.');
    async function readBank() {
        if (!isCurrent()) throw new Error('The preset editor is no longer open.');
        const response = await timedRequest(signal => api.devicePresets(deviceId, { headers, signal }), READ_TIMEOUT_MS);
        const data = response?.data;
        if (!isCurrent() || response?.success !== true || data?.info?.device_id !== physicalId || data?.status?.epoch !== epoch) {
            throw new Error('Could not verify the speaker and its presets. Reopen the preset editor.');
        }
        const bank = presetBank(data.status.presets);
        if (Number.isSafeInteger(data.status.revision)) onStatusReadback?.(deviceId, data.status, data.info);
        return bank;
    }

    // The first read can lose to a presetsUpdated refresh that publishes a
    // newer bank while it runs (409, "A newer preset bank arrived"). Nothing
    // has been written yet, so read once more instead of ending the edit.
    // Other 409s (a changed target) answer the same way the second time.
    async function readFirstBank() {
        try {
            return await readBank();
        } catch (error) {
            if (error?.status !== 409 || !isCurrent()) throw error;
            await new Promise(resolve => setTimeout(resolve, 150));
            return readBank();
        }
    }

    async function waitForBank(matches) {
        for (const delay of [0, 150, 500]) {
            if (delay) await new Promise(resolve => setTimeout(resolve, delay));
            if (!isCurrent()) return null;
            try {
                const bank = await readBank();
                if (matches(bank)) return bank;
            } catch (_) { /* Retry only the read, never the write. */ }
        }
        return null;
    }

    async function write(slot, item) {
        if (!isCurrent()) throw new Error('The preset editor is no longer open.');
        try {
            await timedRequest(signal => item ? api.storePresetContent(deviceId, slot, item, { headers, signal })
                : api.removePreset(deviceId, slot, { headers, signal }), WRITE_TIMEOUT_MS);
            return null;
        } catch (error) {
            if (error?.definitive) throw error;
            // A lost response is ambiguous. Confirm by reading.
            return error;
        }
    }

    activeEdits.add(physicalId);
    try { return await edit({ readFirstBank, waitForBank, write }); }
    finally { activeEdits.delete(physicalId); }
}

const validSlot = slot => Number.isInteger(slot) && slot >= 1 && slot <= 6;

// Speakers usually keep one copy of a content item: storing it in one slot
// can empty another slot that holds it (an ST10 on firmware 27.0.6 does).
// That is not refused, since the owner asked for this content here. They are
// told what to expect, and the other slot's change counts as part of the
// expected outcome when the edit is verified.
function duplicateSlots(item, bank, ...excluded) {
    return bank.flatMap((entry, slot) => !excluded.includes(slot) && samePresetIdentity(item, entry) ? [slot] : []);
}

// Firmware can empty another copy when storing an item. Finding different
// content in the slot is a concurrent edit, not firmware deduplication.
function sameOrDeduplicated(reference, bank, slot, duplicates) {
    return samePreset(reference[slot], bank[slot]) || (duplicates.includes(slot) && reference[slot] && !bank[slot]);
}

function slotList(slots) {
    const names = slots.length === 1 ? `preset ${slots[0]}`
        : `presets ${slots.slice(0, -1).join(', ')} and ${slots.at(-1)}`;
    return names[0].toUpperCase() + names.slice(1);
}

// Worded for every edit that stores content (save, rename, keep ours, move):
// none of them names where the content goes, only what happens elsewhere.
function duplicateNotice(item, duplicates, bank) {
    if (!duplicates.length) return null;
    const holds = slots => slots.length === 1 ? 'holds' : 'hold';
    const kept = duplicates.filter(slot => samePresetIdentity(item, bank[slot]));
    const gone = duplicates.filter(slot => !kept.includes(slot));
    const parts = [];
    if (gone.length) parts.push(`${slotList(gone)} held the same content and no longer ${holds(gone)} it.`);
    if (kept.length) parts.push(`${slotList(kept)} also ${holds(kept)} the same content and may end up empty.`);
    return `Heads-up: ${parts.join(' ')} Speakers usually keep only one copy.`;
}

export async function movePreset({ from, to, source, destination, isCurrent, ...target }) {
    if (!validSlot(from) || !validSlot(to) || from === to) {
        throw new Error('Choose a different preset slot.');
    }
    return editBank({ ...target, isCurrent }, async ({ readFirstBank, waitForBank, write }) => {
        const item = presetContent(source);
        const before = await readFirstBank();
        if (!item?.source || !item.location || !samePreset(item, before[from]) ||
            !samePreset(presetContent(destination), before[to])) {
            throw new Error('The source or destination preset changed. Reopen the editor before moving it.');
        }
        return moveInBank({ before, from, to, item, isCurrent, waitForBank, write });
    });
}

async function moveInBank({ before, from, to, item, isCurrent, waitForBank, write }) {
    const needsWrite = !samePreset(item, before[to], true);
    const duplicates = needsWrite ? duplicateSlots(item, before, from, to) : [];
    const unchanged = (reference, bank, slot) => sameOrDeduplicated(reference, bank, slot, duplicates);
    const saveError = needsWrite ? await write(to, item) : null;
    const saved = await waitForBank(bank => samePreset(item, bank[to], true) &&
        before.every((_, slot) => slot === to || unchanged(before, bank, slot) || (slot === from && !bank[slot])));
    if (!saved || !isCurrent()) throw unverified('Move unverified. The player did not clear the original slot. Check both presets.', saveError);
    if (!saved[from]) return { notice: duplicateNotice(item, duplicates, saved) };

    let clearError;
    try {
        clearError = await write(from, null);
    } catch (error) {
        throw unverified('The destination was saved, but clearing the original slot was rejected. Check both presets.', error);
    }
    const cleared = await waitForBank(bank => !bank[from] && saved.every((_, slot) => slot === from || unchanged(saved, bank, slot)));
    if (!cleared) {
        throw unverified('The destination was saved, but clearing the original slot is unverified. Check both presets.', clearError);
    }
    return { notice: duplicateNotice(item, duplicates, cleared) };
}

function gridSavePlan(slot, item, bank) {
    const copies = duplicateSlots(item, bank, slot);
    const targetHoldsItem = samePresetIdentity(item, bank[slot]);
    const alreadySaved = samePreset(item, bank[slot], true);
    return {
        bank,
        duplicates: targetHoldsItem ? [] : copies,
        copiesAtRisk: targetHoldsItem && !alreadySaved ? copies : [],
        alreadySaved,
    };
}

// The gesture previews cached status. A fresh, checked bank still gates writes.
export function previewGridSave(slot, content, presets) {
    if (!presets) return null;
    try {
        return gridSavePlan(slot, presetContent(content), presetBank(presets));
    } catch (_) {
        return null;
    }
}

export async function saveGridPreset({ slot, content, previewBank, approvedBank, from, ...target }) {
    const item = presetContent(content);
    if (!validSlot(slot) || !item?.source || !item.location) {
        throw new Error('Choose content and a valid preset slot.');
    }
    const matches = (bank, expected) => expected && bank.every((entry, index) => samePreset(entry, expected[index]));
    return editBank(target, async ({ readFirstBank, waitForBank, write }) => {
        let before = await readFirstBank();
        const plan = gridSavePlan(slot, item, before);
        if (plan.alreadySaved) return { alreadySaved: true };
        if (approvedBank) {
            if (!matches(before, approvedBank)) return { confirmation: plan };
        } else {
            if (!matches(before, previewBank) || plan.duplicates.length > 1) return { confirmation: plan };
            const latest = await readFirstBank();
            if (!matches(latest, before)) return { confirmation: gridSavePlan(slot, item, latest) };
            before = latest;
        }

        if (plan.duplicates.length) {
            const source = from ?? (plan.duplicates.length === 1 ? plan.duplicates[0] : null);
            if (!plan.duplicates.includes(source)) return { confirmation: plan };
            const result = await moveInBank({ before, from: source, to: slot, item: before[source],
                isCurrent: target.isCurrent, waitForBank, write });
            return { movedFrom: source, notice: result.notice };
        }

        const writeError = await write(slot, item);
        const confirmed = await waitForBank(bank => samePreset(item, bank[slot], true) &&
            before.every((_, index) => index === slot || sameOrDeduplicated(before, bank, index, plan.copiesAtRisk)));
        if (!confirmed) throw unverified('Preset change unverified. Check the speaker before trying again.', writeError);
        return { notice: duplicateNotice(item, plan.copiesAtRisk, confirmed) };
    });
}

// Resolves with { notice } once the speaker reports the change. The notice is
// null, or tells that another slot held the same content (see duplicateSlots).
export async function verifyPresetEdit({ slot, content, expected, ...target }) {
    if (!validSlot(slot)) throw new Error('Choose a valid preset slot.');
    const item = presetContent(content);
    if (content !== null && (!item?.source || !item.location)) {
        throw new Error('This content cannot be saved as a preset.');
    }
    return editBank(target, async ({ readFirstBank, waitForBank, write }) => {
        const before = await readFirstBank();
        if (!samePreset(presetContent(expected), before[slot])) {
            throw new Error('The preset changed. Reopen the editor before editing it.');
        }
        if (samePreset(item, before[slot], true)) return { notice: null };
        const duplicates = duplicateSlots(item, before, slot);
        const writeError = await write(slot, item);
        // Only the slots that held the same content may change with it. Any
        // other change leaves the edit unverified.
        const confirmed = await waitForBank(bank => samePreset(item, bank[slot], true) &&
            before.every((entry, index) => index === slot || duplicates.includes(index) || samePreset(entry, bank[index])));
        if (!confirmed) throw unverified('Preset change unverified. Check the speaker before trying again.', writeError);
        return { notice: duplicateNotice(item, duplicates, confirmed) };
    });
}
