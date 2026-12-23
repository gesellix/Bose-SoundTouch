import assert from 'node:assert/strict';
import test from 'node:test';
import { movePreset, previewGridSave, saveGridPreset, verifyPresetEdit } from '../static/js/presetMove.mjs';

const source = { Source: 'TUNEIN', Location: 's12345', ItemName: 'WDR 2' };
const preset = (ID, ContentItem = source) => ({ ID, ContentItem });

function setup({ afterStore, afterDelete, before = [preset(1)] }) {
    let bank = before;
    const calls = [];
    const options = {
        deviceId: 'speaker', physicalId: 'DEVICE', epoch: 1, from: 1, to: 3, source,
        isCurrent: () => true,
        api: {
            async devicePresets(_, { headers }) {
                assert.equal(headers['X-AfterTouch-Preset-Target'], 'DEVICE');
                assert.equal(headers['X-AfterTouch-Preset-Epoch'], '1');
                calls.push('read');
                return { success: true, data: { info: { device_id: 'DEVICE' }, status: { epoch: 1, presets: { Preset: bank } } } };
            },
            async storePresetContent(_, slot) {
                calls.push(`write ${slot}`);
                if (afterStore) bank = afterStore;
                return { success: true };
            },
            async removePreset(_, slot) {
                calls.push(`clear ${slot}`);
                if (afterDelete) bank = afterDelete;
                return { success: true };
            },
        },
    };
    return { options, calls };
}

test('an acknowledged store without destination evidence never deletes the original preset', async () => {
    const { options, calls } = setup({});
    await assert.rejects(movePreset(options), /did not clear the original slot/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});

test('a contradictory destination readback cannot authorize deletion', async () => {
    const { options, calls } = setup({ afterStore: [preset(1), preset(3, null), preset(3)] });
    await assert.rejects(movePreset(options), /did not clear the original slot/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});

test('a destination that changed since opening requires a new confirmation', async () => {
    const { options, calls } = setup({ before: [preset(1), preset(3, { ...source, Location: 's4321' })] });
    await assert.rejects(movePreset(options), /source or destination preset changed/);
    assert.deepEqual(calls, ['read']);
});

test('a firmware move needs no second write when the original slot is already empty', async () => {
    const { options, calls } = setup({ afterStore: [preset(0, null), preset(1, null), preset(3)] });
    await movePreset(options);
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('a firmware move reports no heads-up when no other slot holds the content', async () => {
    const { options } = setup({ afterStore: [preset(3)] });
    assert.deepEqual(await movePreset(options), { notice: null });
});

test('a move warns about a third duplicate slot the speaker emptied, and still clears the original', async () => {
    const { options, calls } = setup({ before: [preset(1), preset(2)], afterStore: [preset(1), preset(3)], afterDelete: [preset(3)] });
    const { notice } = await movePreset(options);
    assert.equal(notice, 'Heads-up: Preset 2 held the same content and no longer holds it. Speakers usually keep only one copy.');
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'clear 1', 'read']);
});

test('a move warns that a third duplicate slot may still be emptied', async () => {
    const { options, calls } = setup({ before: [preset(1), preset(2)], afterStore: [preset(2), preset(3)] });
    const { notice } = await movePreset(options);
    assert.equal(notice, 'Heads-up: Preset 2 also holds the same content and may end up empty. Speakers usually keep only one copy.');
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('a move with a third duplicate still rejects an unrelated slot change', async () => {
    const other = preset(4, { ...source, Location: 's999', ItemName: 'Other' });
    const { options, calls } = setup({ before: [preset(1), preset(2), other], afterStore: [preset(3)] });
    await assert.rejects(movePreset(options), /did not clear the original slot/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});

test('an acknowledged delete without source-clear evidence leaves the move unverified', async () => {
    const { options, calls } = setup({ afterStore: [preset(1), preset(3)] });
    await assert.rejects(movePreset(options), /clearing the original slot is unverified/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'clear 1', 'read', 'read', 'read']);
});

test('a definite clear rejection identifies the saved destination and keeps the speaker error', async () => {
    const { options, calls } = setup({ afterStore: [preset(1), preset(3)] });
    const remove = options.api.removePreset;
    options.api.removePreset = async (...args) => {
        await remove(...args);
        throw Object.assign(new Error('Target changed'), { definitive: true });
    };
    await assert.rejects(movePreset(options), /destination was saved.*Target changed/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'clear 1']);
});

test('an acknowledged save or clear without a changed preset is not confirmed', async () => {
    for (const { slot, content, expected, write } of [
        { slot: 3, content: source, expected: null, write: 'write 3' },
        { slot: 1, content: null, expected: source, write: 'clear 1' },
    ]) {
        const { options, calls } = setup({ before: slot === 3 ? [] : [preset(1)] });
        await assert.rejects(verifyPresetEdit({ ...options, slot, content, expected }), /Preset change unverified/);
        assert.deepEqual(calls, ['read', write, 'read', 'read', 'read']);
    }
});

test('a lost write response can confirm once the speaker reports the selected content', async () => {
    const { options, calls } = setup({ before: [], afterStore: [preset(3)] });
    const store = options.api.storePresetContent;
    options.api.storePresetContent = async (...args) => { await store(...args); throw new Error('response lost'); };
    await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null });
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('an ambiguous speaker error remains visible if the mutation cannot be confirmed', async () => {
    const { options, calls } = setup({ before: [] });
    const store = options.api.storePresetContent;
    options.api.storePresetContent = async (...args) => {
        await store(...args);
        throw new Error('Speaker refused the item');
    };
    await assert.rejects(verifyPresetEdit({ ...options, slot: 3, content: source, expected: null }),
        /Preset change unverified.*Speaker refused the item/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});

test('a slow checked write has time for best-effort artwork before readback', async t => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const { options, calls } = setup({ before: [], afterStore: [preset(3)] });
    const store = options.api.storePresetContent;
    options.api.storePresetContent = async (_, slot, item, { signal }) => {
        t.mock.timers.tick(4_500);
        assert.equal(signal.aborted, false);
        return store(_, slot, item);
    };
    await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null });
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('a source-only existing preset can be preserved while editing another slot', async () => {
    const input = preset(2, { Source: 'AUX', ItemName: 'Aux input' });
    const { options, calls } = setup({ before: [input], afterStore: [input, preset(3)] });
    await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null });
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('unexpected removal of a source-only preset is still unverified', async () => {
    const input = preset(2, { Source: 'AUX', ItemName: 'Aux input' });
    const { options, calls } = setup({ before: [input], afterStore: [preset(3)] });
    await assert.rejects(verifyPresetEdit({ ...options, slot: 3, content: source, expected: null }),
        /Preset change unverified/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});

test('a plain save of content held elsewhere is stored, and the emptied slot is expected', async () => {
    const another = { ...source, ItemName: 'WDR 2 alternate' };
    const { options, calls } = setup({ before: [preset(1, another)], afterStore: [preset(3)] });
    const { notice } = await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null });
    assert.equal(notice, 'Heads-up: Preset 1 held the same content and no longer holds it. Speakers usually keep only one copy.');
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('a plain save of content held elsewhere warns when the other slot still holds it', async () => {
    const { options, calls } = setup({ before: [preset(1), preset(5)], afterStore: [preset(1), preset(3), preset(5)] });
    const { notice } = await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null });
    assert.equal(notice, 'Heads-up: Presets 1 and 5 also hold the same content and may end up empty. Speakers usually keep only one copy.');
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('a save with a duplicate elsewhere still rejects an unrelated slot change', async () => {
    const other = preset(4, { ...source, Location: 's999', ItemName: 'Other' });
    const { options, calls } = setup({ before: [preset(1), other], afterStore: [preset(3)] });
    await assert.rejects(verifyPresetEdit({ ...options, slot: 3, content: source, expected: null }), /Preset change unverified/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});

test('renaming a preset whose content sits in another slot too is stored with a heads-up', async () => {
    const renamed = { ...source, ItemName: 'WDR 2 renamed' };
    const { options, calls } = setup({ before: [preset(1), preset(3)], afterStore: [preset(1, null), preset(3, renamed)] });
    const { notice } = await verifyPresetEdit({ ...options, slot: 3, content: renamed, expected: source });
    assert.match(notice, /^Heads-up: Preset 1 held the same content/);
    assert.doesNotMatch(notice, /Move|another slot/);
    assert.deepEqual(calls, ['read', 'write 3', 'read']);
});

test('an edit without a duplicate elsewhere reports no heads-up', async () => {
    const { options } = setup({ before: [], afterStore: [preset(3)] });
    assert.deepEqual(await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null }), { notice: null });
});

// A presetsUpdated refresh that publishes while the first read runs makes the
// service answer 409. Nothing has been written yet, so one more read is safe.
function conflictFirst(options, calls, conflicts = 1, status = 409) {
    const read = options.api.devicePresets;
    let left = conflicts;
    options.api.devicePresets = async (...args) => {
        if (left-- > 0) {
            calls.push('conflict');
            throw Object.assign(new Error('A newer preset bank arrived; read the speaker again'), { definitive: true, status });
        }
        return read(...args);
    };
}

test('a save retries its first read once after a newer preset bank arrived', async () => {
    const { options, calls } = setup({ before: [], afterStore: [preset(3)] });
    conflictFirst(options, calls);
    await verifyPresetEdit({ ...options, slot: 3, content: source, expected: null });
    assert.deepEqual(calls, ['conflict', 'read', 'write 3', 'read']);
});

test('a move retries its first read once after a newer preset bank arrived', async () => {
    const { options, calls } = setup({ afterStore: [preset(3)] });
    conflictFirst(options, calls);
    await movePreset(options);
    assert.deepEqual(calls, ['conflict', 'read', 'write 3', 'read']);
});

test('a second conflict on the first read ends the edit before any write', async () => {
    const { options, calls } = setup({ before: [], afterStore: [preset(3)] });
    conflictFirst(options, calls, 2);
    await assert.rejects(verifyPresetEdit({ ...options, slot: 3, content: source, expected: null }), /newer preset bank/);
    assert.deepEqual(calls, ['conflict', 'conflict']);
});

test('a first read failing for another reason is not retried', async () => {
    const { options, calls } = setup({ afterStore: [preset(3)] });
    conflictFirst(options, calls, 1, 502);
    await assert.rejects(movePreset(options), /newer preset bank/);
    assert.deepEqual(calls, ['conflict']);
});

const replacement = preset(3, { ...source, Location: 's98765', ItemName: 'Other station' });
const preview = (...presets) => previewGridSave(3, source, { Preset: presets }).bank;

test('release retries the initial conflict and verifies a firmware move without clearing again', async () => {
    const bank = [preset(1), replacement];
    const { options, calls } = setup({ before: bank, afterStore: [preset(3)] });
    conflictFirst(options, calls);
    const result = await saveGridPreset({ ...options, slot: 3, content: source, previewBank: preview(...bank) });
    assert.deepEqual(result, { movedFrom: 1, notice: null });
    assert.deepEqual(calls, ['conflict', 'read', 'read', 'write 3', 'read']);
});

test('a released hold clears the intended source only after the destination is verified', async () => {
    const bank = [preset(1), replacement];
    const { options, calls } = setup({ before: bank, afterStore: [preset(1), preset(3)], afterDelete: [preset(3)] });
    const result = await saveGridPreset({ ...options, slot: 3, content: source, previewBank: preview(...bank) });
    assert.deepEqual(result, { movedFrom: 1, notice: null });
    assert.deepEqual(calls, ['read', 'read', 'write 3', 'read', 'clear 1', 'read']);
});

for (const firmwareClearsCopy of [false, true]) {
    test(`a hold updates the selected copy in place when firmware ${firmwareClearsCopy ? 'clears' : 'keeps'} another copy`, async () => {
        const old = { ...source, ItemName: 'Kitchen', ContainerArt: 'https://example.com/old.png' };
        const current = { ...source, ContainerArt: 'https://example.com/new.png' };
        const bank = [preset(1, old), preset(3, old)];
        const afterStore = [preset(1, current), ...(firmwareClearsCopy ? [] : [preset(3, old)])];
        const { options, calls } = setup({ before: bank, afterStore, afterDelete: [preset(1, old)] });
        const store = options.api.storePresetContent;
        const writes = [];
        options.api.storePresetContent = (deviceId, slot, item, request) => {
            writes.push([slot, item.itemName, item.containerArt]);
            return store(deviceId, slot, item, request);
        };
        const plan = previewGridSave(1, current, { Preset: bank });
        const result = await saveGridPreset({ ...options, from: undefined, slot: 1, content: current, previewBank: plan.bank });

        assert.deepEqual(calls, ['read', 'read', 'write 1', 'read']);
        assert.deepEqual(writes, [[1, current.ItemName, current.ContainerArt]]);
        assert.deepEqual(plan.duplicates, []);
        assert.deepEqual(plan.copiesAtRisk, [3]);
        assert.equal(result.movedFrom, undefined);
        assert.match(result.notice, firmwareClearsCopy ? /Preset 3 held the same content and no longer holds/ : /Preset 3 also holds/);
    });
}

test('an unchanged selected copy leaves all presets alone', async () => {
    const bank = [preset(1), preset(3)];
    const { options, calls } = setup({ before: bank });
    const plan = previewGridSave(1, source, { Preset: bank });
    const result = await saveGridPreset({ ...options, from: undefined, slot: 1, content: source, previewBank: plan.bank });

    assert.deepEqual(result, { alreadySaved: true });
    assert.deepEqual(plan.copiesAtRisk, []);
    assert.deepEqual(calls, ['read']);
});

test('updating the selected copy does not accept replacement of another copy as firmware deduplication', async () => {
    const old = preset(1, { ...source, ItemName: 'Kitchen' });
    const copy = preset(3, old.ContentItem);
    const other = preset(3, { ...source, Location: 's98765' });
    const bank = [old, copy];
    const { options, calls } = setup({ before: bank, afterStore: [preset(1), other], afterDelete: [old] });
    const plan = previewGridSave(1, source, { Preset: bank });

    await assert.rejects(saveGridPreset({ ...options, from: undefined, slot: 1, content: source, previewBank: plan.bank }), /change unverified/);
    assert.deepEqual(calls, ['read', 'read', 'write 1', 'read', 'read', 'read']);
});

test('a mismatched preview requires another authorization and makes no write', async () => {
    const { options, calls } = setup({ before: [preset(2), replacement] });
    const result = await saveGridPreset({ ...options, slot: 3, content: source, previewBank: preview(preset(1)) });
    assert.deepEqual(result.confirmation.duplicates, [2]);
    assert.equal(result.confirmation.bank[3].itemName, 'Other station');
    assert.deepEqual(calls, ['read']);
});

test('several matching source slots require a choice and never clear another slot explicitly', async () => {
    const bank = [preset(1), preset(2)];
    const { options, calls } = setup({ before: bank, afterStore: [...bank, preset(3)], afterDelete: [preset(1), preset(3)] });
    const request = { ...options, slot: 3, content: source };
    const { confirmation } = await saveGridPreset({ ...request, previewBank: preview(...bank) });
    assert.deepEqual(confirmation.duplicates, [1, 2]);
    assert.deepEqual(calls, ['read']);
    const result = await saveGridPreset({ ...request, approvedBank: confirmation.bank, from: 2 });
    assert.equal(result.movedFrom, 2);
    assert.match(result.notice, /Preset 1 also holds/);
    assert.deepEqual(calls, ['read', 'read', 'write 3', 'read', 'clear 2', 'read']);
});

test('an unrelated replacement in a duplicate slot blocks explicit source clear', async () => {
    const bank = [preset(1), preset(2)];
    const unrelated = preset(2, { ...source, Location: 's98765' });
    const { options, calls } = setup({ before: bank, afterStore: [preset(1), unrelated, preset(3)] });
    await assert.rejects(saveGridPreset({ ...options, slot: 3, content: source, approvedBank: preview(...bank), from: 1 }),
        /did not clear the original slot/);
    assert.deepEqual(calls, ['read', 'write 3', 'read', 'read', 'read']);
});
