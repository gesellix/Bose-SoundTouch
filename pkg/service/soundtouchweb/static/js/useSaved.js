import { useCallback, useEffect, useMemo, useRef, useState } from 'preact/hooks';
import { api } from './api.js';
import { saveableContent, savedEntry, savedIdentity, savedRequestItem } from './savedContent.mjs';

// Current playback, Recents, and the Saved tab share this application-wide view.
export function useSaved(refreshToken = 0) {
    const [state, setState] = useState({
        entries: [], usage: null, available: null, loading: true, writable: false,
        pending: null, readError: null, actionError: null,
    });
    const lifecycle = useRef({ active: false, request: null,
        dirty: false, writing: false, writable: false });

    const read = useCallback(async function loadSaved() {
        const view = lifecycle.current;
        if (!view.active) return;
        view.dirty = true;
        if (view.request || view.writing) return;

        const request = new AbortController();
        view.request = request;
        view.dirty = false;
        setState(s => ({ ...s, loading: true }));
        try {
            const response = await api.saved({ signal: request.signal });
            if (view.request !== request || view.dirty) return;
            const data = response?.data;
            if (response?.success !== true || typeof data?.available !== 'boolean' || !Array.isArray(data.entries)) {
                throw new Error('Invalid saved library response.');
            }
            const entries = data.entries.map(savedEntry);
            const { file_bytes, max_file_bytes, warn_at_bytes, large_entries } = data;
            const usage = { file_bytes, max_file_bytes, warn_at_bytes, large_entries };
            view.writable = data.available;
            setState(s => {
                let actionError = s.actionError;
                if (data.available && actionError?.uncertain) {
                    const observed = actionError.operation === 'add'
                        ? entries.some(entry => savedIdentity(entry.item) === actionError.target)
                        : !entries.some(entry => entry.id === actionError.target);
                    if (observed) actionError = null;
                }
                return { ...s, entries, usage, available: data.available,
                    writable: data.available, readError: null, actionError };
            });
        } catch (err) {
            if (view.request !== request || view.dirty) return;
            view.writable = false;
            setState(s => ({ ...s, writable: false,
                readError: err?.status ? err.message : 'Could not load the saved library.' }));
        } finally {
            if (view.request === request) {
                view.request = null;
                if (view.dirty) void loadSaved();
                else setState(s => ({ ...s, loading: false }));
            }
        }
    }, []);

    useEffect(() => {
        const view = lifecycle.current;
        view.active = true;

        const visible = () => { if (document.visibilityState === 'visible') void read(); };
        document.addEventListener('visibilitychange', visible);
        window.addEventListener('online', read);
        return () => {
            view.active = false;
            view.request?.abort();
            view.request = null;
            document.removeEventListener('visibilitychange', visible);
            window.removeEventListener('online', read);
        };
    }, [read]);

    useEffect(() => { void read(); }, [refreshToken, read]);

    const refresh = useCallback(() => {
        setState(s => ({ ...s, actionError: null }));
        return read();
    }, [read]);

    const mutate = useCallback(async (operation, target, request) => {
        const view = lifecycle.current;
        if (!view.active || !view.writable || view.writing) return;
        view.writing = true;
        view.writable = false;
        // A slow read may have captured the state before this change. Drop its
        // ownership now so even a response racing abort cannot replace our list.
        view.request?.abort();
        view.request = null;
        setState(s => ({ ...s, loading: false, writable: false, pending: { operation, target }, actionError: null }));

        try {
            const response = await request();
            if (response?.success !== true) throw new Error('Invalid saved update response.');
            const added = operation === 'add' ? savedEntry(response.data) : null;
            if (view.active) {
                setState(s => {
                    const entries = added
                        ? (s.entries.some(entry => entry.id === added.id) ? s.entries : [added, ...s.entries])
                        : s.entries.filter(entry => entry.id !== target);
                    return { ...s, entries, usage: null };
                });
            }
        } catch (err) {
            if (view.active) {
                const rejected = err?.status >= 400 && err.status < 500;
                const message = rejected ? err.message
                    : `Could not confirm ${operation === 'add' ? 'saving' : 'removing'} the item. Check the saved library before retrying.`;
                setState(s => ({ ...s, actionError: { operation, target, message, uncertain: !rejected } }));
            }
        } finally {
            view.writing = false;
            if (view.active) {
                setState(s => ({ ...s, pending: null }));
                void read();
            }
        }
    }, [read]);

    const identities = useMemo(() => new Set(state.entries.map(entry => savedIdentity(entry.item))), [state.entries]);
    const has = useCallback(item => !!item?.Location && identities.has(savedIdentity(item)), [identities]);
    const add = useCallback(item => {
        if (saveableContent(item) && !has(item)) {
            return mutate('add', savedIdentity(item), () => api.addSaved(savedRequestItem(item)));
        }
    }, [has, mutate]);
    const remove = useCallback(id => mutate('remove', id, () => api.removeSaved(id)), [mutate]);

    return { ...state, busy: !!state.pending, refresh, add, remove, has };
}
