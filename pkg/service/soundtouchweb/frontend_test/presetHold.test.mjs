import assert from 'node:assert/strict';
import test from 'node:test';
import { createPresetHoldGesture, PRESET_HOLD_INTENT_MS } from '../static/js/presetHold.mjs';

function setup(t, overrides = {}) {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    let now = 0;
    let frameId = 0;
    const frames = new Map();
    const actions = [];
    const changes = [];
    const snapshot = { owner: 'speaker', identity: 'station', current: {}, canTap: true, canHold: true,
        editorOpen: false, preview: () => null, ...overrides };
    const rect = { left: 0, top: 0, right: 100, bottom: 50 };
    const fill = {};
    let renderedReady = false;
    const event = {
        button: 0, pointerId: 1, isPrimary: true, clientX: 25, clientY: 25,
        get timeStamp() { return now; },
        currentTarget: {
            isConnected: true, closest: () => null, getClientRects: () => [rect], getBoundingClientRect: () => rect,
            querySelector: () => fill, classList: { contains: () => renderedReady },
            setPointerCapture: () => {}, hasPointerCapture: () => false,
        },
    };
    const gesture = createPresetHoldGesture({
        window: {
            performance: { now: () => now },
            requestAnimationFrame: callback => {
                frames.set(++frameId, callback);
                return frameId;
            },
            cancelAnimationFrame: id => frames.delete(id),
        },
        getSnapshot: () => ({ ...snapshot }),
        previewIsVisible: () => true,
        onChange: (next, message = '') => {
            renderedReady = next?.phase === 'ready';
            changes.push([next?.phase, message]);
        },
        onTap: slot => actions.push(['tap', slot]),
        onSave: slot => actions.push(['save', slot]),
    });
    const advance = ms => {
        now += ms;
        t.mock.timers.tick(ms);
    };
    const animationEnd = { currentTarget: event.currentTarget, target: fill, animationName: 'preset-hold-fill',
        get timeStamp() { return now; } };
    const frame = () => {
        advance(16);
        for (const [id, callback] of [...frames]) {
            if (frames.delete(id)) callback(now);
        }
    };
    return { gesture, event, actions, changes, snapshot, advance, animationEnd, frame,
        setRenderedReady: value => { renderedReady = value; } };
}

for (const duration of [220, 299]) {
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

test('the preview starts at 300 ms and a release at 400 ms cancels', t => {
    const { gesture, event, actions, changes, advance } = setup(t);
    gesture.down(event, 1);
    advance(299);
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
    advance(1800);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
    assert.deepEqual(changes, [[undefined, '']]);

    gesture.down(event, 1);
    advance(220);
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
    advance(1800);
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, [['tap', 1]]);
    assert.deepEqual(changes, [[undefined, '']]);
});

test('release after elapsed hold time cannot save before delayed progress has filled', t => {
    const { gesture, event, actions, changes, advance, animationEnd } = setup(t);
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS);
    advance(2000);
    gesture.progressEnded({ ...animationEnd, target: {} });
    gesture.up(event);
    gesture.progressEnded(animationEnd);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
    assert.deepEqual(changes.at(-1), [undefined, 'Saving cancelled.']);
});

for (const painted of [false, true]) {
    test(`an ended animation ${painted ? 'can save once ready is rendered' : 'cancels before ready is rendered'}`, t => {
        const { gesture, event, actions, advance, animationEnd, setRenderedReady, frame } = setup(t);
        gesture.down(event, 1);
        advance(PRESET_HOLD_INTENT_MS);
        advance(1100);
        gesture.progressEnded(animationEnd);
        assert.deepEqual(actions, []);
        setRenderedReady(painted);
        advance(1);
        gesture.up(event);
        gesture.click({ detail: 1 }, 1);
        frame();
        frame();
        assert.deepEqual(actions, painted ? [['save', 1]] : []);
    });
}

test('completed progress saves once while held and consumes the eventual pointer click', t => {
    const { gesture, event, actions, advance, animationEnd, frame } = setup(t);
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS);
    advance(1100);
    gesture.progressEnded(animationEnd);
    gesture.progressEnded(animationEnd);
    frame();
    assert.deepEqual(actions, []);
    frame();
    assert.deepEqual(actions, [['save', 1]]);

    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, [['save', 1]]);
});

test('an interruption while waiting for the finished animation to paint prevents saving', t => {
    const { gesture, event, actions, advance, animationEnd, frame } = setup(t);
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS);
    advance(1100);
    gesture.progressEnded(animationEnd);
    frame();
    gesture.interrupted();
    frame();
    gesture.up(event);
    gesture.click({ detail: 1 }, 1);
    assert.deepEqual(actions, []);
});

test('releasing the primary mouse button while another remains down cancels', t => {
    const { gesture, event, actions, advance, animationEnd, frame } = setup(t);
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS);
    gesture.move({ ...event, pointerType: 'mouse', buttons: 2 });
    advance(1100);
    gesture.progressEnded(animationEnd);
    frame();
    frame();
    assert.deepEqual(actions, []);
});

test('a small pointer drift beyond the tile edge cannot authorize automatic saving', t => {
    const { gesture, event, actions, advance, animationEnd, frame } = setup(t);
    gesture.down({ ...event, clientX: 2 }, 1);
    advance(PRESET_HOLD_INTENT_MS);
    gesture.move({ ...event, clientX: -2 });
    advance(1100);
    gesture.progressEnded(animationEnd);
    frame();
    frame();
    assert.deepEqual(actions, []);
});

for (const delay of [100, 0]) {
    test(`a queued release ${delay ? 'before' : 'on the same clock tick as'} the end of the animation cancels`, t => {
        const { gesture, event, actions, advance, animationEnd, frame } = setup(t);
        gesture.down(event, 1);
        advance(PRESET_HOLD_INTENT_MS);
        advance(1100 - delay);
        const release = { ...event };
        advance(delay);
        gesture.progressEnded(animationEnd);
        gesture.up(release);
        gesture.click({ detail: 1 }, 1);
        frame();
        frame();
        assert.deepEqual(actions, []);
    });
}

test('release outside the movement tolerance cancels even if pointermove was skipped', t => {
    const { gesture, event, actions, advance, animationEnd } = setup(t);
    gesture.down(event, 1);
    advance(PRESET_HOLD_INTENT_MS);
    advance(1100);
    gesture.progressEnded(animationEnd);
    advance(1);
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
