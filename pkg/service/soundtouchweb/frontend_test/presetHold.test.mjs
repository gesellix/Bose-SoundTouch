import assert from 'node:assert/strict';
import test from 'node:test';
import { createPresetHoldGesture, PRESET_HOLD_INTENT_MS, PRESET_HOLD_FILL_MS } from '../static/js/presetHold.mjs';

function setup(t, overrides = {}) {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    let now = 0;
    const actions = [];
    const changes = [];
    const snapshot = { owner: 'speaker', identity: 'station', current: {}, canTap: true, canHold: true,
        editorOpen: false, preview: () => null, ...overrides };
    const rect = { left: 0, top: 0, right: 100, bottom: 50 };
    const event = {
        button: 0, pointerId: 1, isPrimary: true, clientX: 25, clientY: 25,
        currentTarget: {
            isConnected: true, closest: () => null, getClientRects: () => [rect], getBoundingClientRect: () => rect,
            setPointerCapture: () => {}, hasPointerCapture: () => false,
        },
    };
    const gesture = createPresetHoldGesture({
        window: { performance: { now: () => now } },
        getSnapshot: () => ({ ...snapshot }),
        previewIsVisible: () => true,
        onChange: (next, message = '') => changes.push([next?.phase, message]),
        onTap: slot => actions.push(['tap', slot]),
        onSave: slot => actions.push(['save', slot]),
    });
    const advance = ms => {
        now += ms;
        t.mock.timers.tick(ms);
    };
    return { gesture, event, actions, changes, snapshot, advance, setTime: value => { now = value; } };
}

for (const duration of [220, 400]) {
    test(`a ${duration} ms press plays once without showing hold progress`, t => {
        const { gesture, event, actions, changes, advance } = setup(t);
        gesture.down(event, 1);
        advance(duration);
        gesture.up(event);
        gesture.click({ detail: 1 }, 1);
        assert.deepEqual(actions, [['tap', 1]]);
        assert.deepEqual(changes, [[undefined, '']]);
    });
}

test('the preview starts at 500 ms and release during the fill cancels', t => {
    const { gesture, event, actions, changes, advance } = setup(t);
    gesture.down(event, 1);
    advance(499);
    assert.deepEqual(changes, []);
    advance(1);
    assert.deepEqual(changes, [['holding', '']]);
    advance(100);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
    assert.deepEqual(changes.at(-1), [undefined, 'Saving cancelled.']);
});

test('the editor ignores long pointer presses and keeps short and keyboard activation', t => {
    const { gesture, event, actions, changes, advance } = setup(t, { canHold: false, editorOpen: true });
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS + PRESET_HOLD_FILL_MS + 40);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
    assert.deepEqual(changes, [[undefined, '']]);

    gesture.down(event, 1);
    advance(400);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    gesture.click({ detail: 0 }, 2);
    assert.deepEqual(actions, [['tap', 1], ['tap', 2]]);
});

for (const editorOpen of [false, true]) {
    test(`a still-down pointer is cancelled when the editor ${editorOpen ? 'closes' : 'opens'}`, t => {
        const { gesture, event, actions, snapshot, advance } = setup(t, { canHold: !editorOpen, editorOpen });
        gesture.down(event, 1);
        advance(220);
        snapshot.editorOpen = !editorOpen;
        snapshot.canHold = editorOpen;
        gesture.check();
        gesture.up(event);
        gesture.click({ detail: 1 }, 1);
        assert.deepEqual(actions, []);
    });
}

test('a tile still plays on long release when current playback is unavailable and the editor is closed', t => {
    const { gesture, event, actions, changes, advance } = setup(t, { current: null, identity: '', canHold: false });
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS + PRESET_HOLD_FILL_MS + 40);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, [['tap', 1]]);
    assert.deepEqual(changes, [[undefined, '']]);
});

test('release after elapsed hold time cannot save before delayed progress has filled', t => {
    const { gesture, event, actions, setTime } = setup(t);
    gesture.down(event, 1);
    setTime(700);
    t.mock.timers.tick(PRESET_HOLD_INTENT_MS);
    setTime(PRESET_HOLD_INTENT_MS + PRESET_HOLD_FILL_MS + 40);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
});

test('release outside the movement tolerance cancels even if pointermove was skipped', t => {
    const { gesture, event, actions } = setup(t);
    gesture.down(event, 1);
    t.mock.timers.tick(PRESET_HOLD_INTENT_MS);
    t.mock.timers.tick(PRESET_HOLD_FILL_MS);
    gesture.up({ ...event, clientX: 41 });
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
});

test('keyboard activation cancels the pointer gesture without re-enabling its click', t => {
    const { gesture, event, actions } = setup(t);
    gesture.down(event, 1);
    gesture.click({ detail: 0 }, 2);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, [['tap', 2]]);
});
