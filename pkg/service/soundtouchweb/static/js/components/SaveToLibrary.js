import { h } from 'preact';
import htm from 'htm';
import { saveableContent, savedIdentity } from '../savedContent.mjs';
import { sourceLabel } from '../sourceLabels.js';

const html = htm.bind(h);

export function SaveToLibrary({ item, saved, actionLabel = 'Save to library', primary = false, showError = true }) {
    if (saved?.available !== true || !saveableContent(item)) return null;
    const identity = savedIdentity(item);
    const stored = saved.has(item);
    const pending = saved.pending?.operation === 'add' && saved.pending.target === identity;
    const label = stored ? 'Saved to library' : pending ? 'Saving…' : actionLabel;
    const name = item.ItemName?.trim() || sourceLabel(item.Source);
    const error = showError && !stored && saved.actionError?.operation === 'add' && saved.actionError.target === identity
        ? saved.actionError.message : null;

    return html`<span class="save-to-library">
        <button type="button" class=${primary ? 'btn-primary' : 'btn-secondary'} disabled=${stored || !saved.writable}
            aria-label=${`${label} — ${name}`}
            aria-busy=${pending ? 'true' : null} onClick=${event => {
                event.stopPropagation();
                void saved.add(item);
            }}>${label}</button>
        ${error && html`<span class="save-to-library-error" role="alert">${error}</span>`}
    </span>`;
}
