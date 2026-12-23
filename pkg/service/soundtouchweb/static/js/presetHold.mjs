export const PRESET_HOLD_INTENT_MS = 300;
export const PRESET_HOLD_MOVE_PX = 12;

export const alreadySavedMessage = slot => `Already saved in preset ${slot}.`;

// Pointer activation is handled here; native keyboard/assistive clicks stay
// with the button. No pointerdown preventDefault: vertical scrolling is native.
export function createPresetHoldGesture({ getSnapshot, onChange, onTap, onSave, previewIsVisible,
    window: win = globalThis.window, document: doc = globalThis.document }) {
    let gesture = null;
    let timer = null;
    let suppressClick = false;
    const pointers = new Set();
    const visible = button => button.isConnected && !button.closest('[hidden], [inert]') && button.getClientRects().length > 0;
    const moved = (event, g) => Math.hypot(event.clientX - g.x, event.clientY - g.y) > PRESET_HOLD_MOVE_PX;
    const readyRendered = g => g.button.classList.contains('preset-hold-ready');
    function inside(button, x, y) {
        const rect = button.getBoundingClientRect();
        return x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom;
    }

    function cancel(message = '') {
        if (!gesture) return;
        const previous = gesture;
        gesture = null;
        clearTimeout(timer);
        timer = null;
        if (previous.commitFrame !== undefined) win.cancelAnimationFrame(previous.commitFrame);
        onChange(null, message);
        try { if (previous.button.hasPointerCapture(previous.id)) previous.button.releasePointerCapture(previous.id); } catch (_) { /* Already released. */ }
    }
    function valid(g) {
        const latest = getSnapshot();
        return gesture === g && latest.canTap && visible(g.button) && latest.owner === g.snapshot.owner &&
            latest.identity === g.snapshot.identity && latest.editorOpen === g.snapshot.editorOpen &&
            (!g.snapshot.canHold || latest.canHold);
    }
    const cancelEvent = () => cancel('Saving cancelled.');
    function commit(g) {
        const preview = previewIsVisible(g.button) ? g.plan : null;
        cancel();
        onSave(g.slot, g.item, preview);
    }

    const pointerDown = event => {
        pointers.add(event.pointerId);
        if (pointers.size > 1 || event.isPrimary === false) cancelEvent();
    };
    const pointerEnd = event => {
        pointers.delete(event.pointerId);
        if (gesture?.id === event.pointerId) gesture.released = true;
    };
    const leave = () => { pointers.clear(); cancelEvent(); };
    const visibility = () => { if (doc.hidden) leave(); };
    const methods = {
        attach() {
            const observer = new win.MutationObserver(() => methods.check());
            observer.observe(doc.documentElement, { subtree: true, attributes: true, attributeFilter: ['hidden', 'inert'] });
            doc.addEventListener('pointerdown', pointerDown, true);
            doc.addEventListener('pointerup', pointerEnd, true);
            doc.addEventListener('pointercancel', pointerEnd, true);
            doc.addEventListener('scroll', cancelEvent, true);
            doc.addEventListener('visibilitychange', visibility);
            win.addEventListener('blur', leave);
            return () => {
                observer.disconnect();
                cancel();
                pointers.clear();
                doc.removeEventListener('pointerdown', pointerDown, true);
                doc.removeEventListener('pointerup', pointerEnd, true);
                doc.removeEventListener('pointercancel', pointerEnd, true);
                doc.removeEventListener('scroll', cancelEvent, true);
                doc.removeEventListener('visibilitychange', visibility);
                win.removeEventListener('blur', leave);
            };
        },
        check() { if (gesture && !valid(gesture)) cancelEvent(); },
        cancel,
        down(event, slot) {
            suppressClick = true;
            cancel();
            const snapshot = getSnapshot();
            if (event.button !== 0 || event.isPrimary === false || pointers.size > 1 || !snapshot.canTap || !visible(event.currentTarget)) return;
            const g = gesture = { id: event.pointerId, button: event.currentTarget, slot, x: event.clientX, y: event.clientY,
                lastX: event.clientX, lastY: event.clientY,
                started: win.performance.now(), snapshot, item: snapshot.current ? { ...snapshot.current } : null,
                plan: snapshot.canHold ? snapshot.preview(slot) : null };
            try { g.button.setPointerCapture(g.id); } catch (_) { cancel(); return; }
            if (!snapshot.canHold) return;
            timer = setTimeout(() => {
                if (!valid(g)) { cancelEvent(); return; }
                if (g.plan?.alreadySaved) {
                    onChange(null, alreadySavedMessage(slot));
                    return;
                }
                g.filling = true;
                onChange({ slot, phase: 'holding', item: g.item, plan: g.plan });
            }, PRESET_HOLD_INTENT_MS);
        },
        progressEnded(event) {
            const g = gesture;
            if (!g?.filling || g.readyAt !== undefined || event.currentTarget !== g.button || event.animationName !== 'preset-hold-fill' ||
                event.target !== g.button.querySelector('.preset-hold-fill')) return;
            if (!valid(g)) { cancelEvent(); return; }
            g.readyAt = event.timeStamp;
            onChange({ slot: g.slot, phase: 'ready', item: g.item, plan: g.plan });
            // Give the ready tile a frame to paint and queued pointer events
            // a chance to cancel before committing a still-held gesture.
            g.commitFrame = win.requestAnimationFrame(() => {
                if (gesture !== g) return;
                g.commitFrame = win.requestAnimationFrame(() => {
                    if (gesture !== g) return;
                    if (g.released || !valid(g) || !readyRendered(g) || !inside(g.button, g.lastX, g.lastY)) { cancelEvent(); return; }
                    commit(g);
                });
            });
        },
        move(event) {
            const g = gesture;
            if (g?.id !== event.pointerId) return;
            // Mouse chords can release the primary button without pointerup.
            if (moved(event, g) || (event.pointerType === 'mouse' && !(event.buttons & 1))) { cancelEvent(); return; }
            g.lastX = event.clientX;
            g.lastY = event.clientY;
        },
        up(event) {
            const g = gesture;
            if (!g || g.id !== event.pointerId) return;
            const elapsed = win.performance.now() - g.started;
            const allowed = valid(g) && inside(g.button, event.clientX, event.clientY) && !moved(event, g);
            // Same-tick events may share a timestamp even if the release came first.
            if (allowed && event.timeStamp > g.readyAt && readyRendered(g)) { commit(g); return; }
            const alreadySaved = allowed && elapsed >= PRESET_HOLD_INTENT_MS && g.plan?.alreadySaved;
            cancel(alreadySaved ? alreadySavedMessage(g.slot) : '');
            if (!allowed || alreadySaved) return;
            if (elapsed < PRESET_HOLD_INTENT_MS || (!g.snapshot.canHold && !g.snapshot.editorOpen)) onTap(g.slot);
            else if (g.snapshot.canHold) onChange(null, 'Saving cancelled.');
        },
        click(event, slot) {
            // Browser pointer clicks follow our pointerup action. detail=0
            // without a pointerType is native keyboard/assistive activation.
            if (event.detail === 0 && !event.pointerType) {
                cancel();
                if (getSnapshot().canTap) onTap(slot);
                return;
            }
            if (!suppressClick && getSnapshot().canTap) onTap(slot);
            suppressClick = false;
        },
        interrupted: cancelEvent,
    };
    return methods;
}
