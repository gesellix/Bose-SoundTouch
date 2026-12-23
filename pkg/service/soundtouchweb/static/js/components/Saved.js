import { h } from 'preact';
import { useMemo, useState } from 'preact/hooks';
import htm from 'htm';
import { missingSourceFor } from '../sourceAvailability.mjs';
import { nowPlayingSavedItem } from '../savedContent.mjs';
import { SaveToLibrary } from './SaveToLibrary.js';
import { SourceIcon } from '../sourceIcons.js';
import { sourceLabel } from '../sourceLabels.js';

const html = htm.bind(h);
const PAGE_SIZE = 40;
const NO_ENTRIES = [];

function displayName(item) {
    return item.ItemName?.trim() || sourceLabel(item.Source) || 'Saved item';
}

function Capacity({ usage, largeEntries }) {
    if (!usage?.max_file_bytes) return null;
    const nearCapacity = usage.file_bytes >= usage.warn_at_bytes;
    if (!nearCapacity && largeEntries.size === 0) return null;
    return html`<p class="saved-capacity">
        ${usage.file_bytes.toLocaleString()} of ${usage.max_file_bytes.toLocaleString()} bytes used.
        ${nearCapacity && ` Storage warning at ${usage.warn_at_bytes.toLocaleString()} bytes.`}
        ${largeEntries.size > 0 && ` ${largeEntries.size} unusually large ${largeEntries.size === 1 ? 'item' : 'items'}.`}
    </p>`;
}

export function Saved({ saved, status, command, commandBusy = false, onPlay }) {
    const [query, setQuery] = useState('');
    const [visibleCount, setVisibleCount] = useState(PAGE_SIZE);
    const { entries = NO_ENTRIES, usage, available, loading, readError, actionError, pending, writable } = saved ?? {};
    const currentItem = nowPlayingSavedItem(status?.nowPlaying);
    const needle = query.trim().toLowerCase();
    const filtered = useMemo(() => needle ? entries.filter(({ item }) =>
        `${displayName(item)} ${sourceLabel(item.Source)}`.toLowerCase().includes(needle)) : entries, [entries, needle]);
    const largeEntries = useMemo(() => new Map((usage?.large_entries ?? []).map(({ id, bytes }) => [id, bytes])), [usage]);

    return html`
        <div class="saved-section" aria-busy=${loading || pending ? 'true' : null}>
            ${available === true && html`<p class="saved-note">Saved for all your speakers.</p>`}
            ${readError && html`<div class="saved-error" role="alert">
                <span>${readError}</span>
                <button type="button" class="btn-secondary" disabled=${loading || !!pending}
                    onClick=${() => saved.refresh()}>Retry</button>
            </div>`}
            ${actionError && html`<p class="saved-error" role="alert">${actionError.message}</p>`}
            ${loading && available === null && html`<p class="saved-note" role="status">Loading saved library…</p>`}
            ${available === false && html`<p class="saved-note">Saved storage is unavailable on this player.</p>`}
            ${available === true && html`<${Capacity} usage=${usage} largeEntries=${largeEntries} />`}
            ${!loading && !readError && available === true && entries.length === 0 && html`
                <p class="saved-empty">No saved items yet.${!currentItem && ' You can save an item from Recents.'}</p>
                <${SaveToLibrary} item=${currentItem} saved=${saved} primary=${true}
                    actionLabel="Save what’s playing" showError=${false} />`}
            ${(entries.length > 6 || query) && html`<input type="search" class="saved-filter"
                aria-label="Filter saved items" placeholder="Filter saved items" value=${query}
                onInput=${event => { setQuery(event.target.value); setVisibleCount(PAGE_SIZE); }} />`}
            ${filtered.length > 0 && html`<ul class="saved-list">
                ${filtered.slice(0, visibleCount).map(({ id, item }) => {
                    const name = displayName(item);
                    const missing = missingSourceFor(status?.sources, item.Source, item.SourceAccount);
                    const large = largeEntries.get(id);
                    const sourceHint = missing ? `saved-source-${id}` : '';
                    const sizeHint = large ? `saved-size-${id}` : '';
                    return html`<li class="saved-row" key=${id} data-source=${item.Source}>
                        <button type="button" class="saved-play" disabled=${commandBusy || !onPlay}
                            onClick=${() => onPlay(item, id)} aria-label=${`Play ${name}`} title=${name}
                            aria-busy=${commandBusy && command?.action === 'saved' && command.expected?.targetId === id
                                ? 'true' : null}
                            aria-describedby=${[sourceHint, sizeHint].filter(Boolean).join(' ') || null}>
                            <span class="saved-art">
                                ${item.ContainerArt ? html`<img src=${item.ContainerArt} alt="" loading="lazy" />`
                                    : html`<${SourceIcon} source=${item.Source} className="saved-source-icon" />`}
                            </span>
                            <span class="saved-info">
                                <span class="saved-name">${name}</span>
                                <span class="saved-source">${sourceLabel(item.Source)}</span>
                                ${missing && html`<span id=${sourceHint} class="saved-warning">${missing}</span>`}
                                ${large && html`<span id=${sizeHint} class="saved-warning">Large saved item (${large.toLocaleString()} bytes)</span>`}
                            </span>
                            <span aria-hidden="true">▶</span>
                        </button>
                        <button type="button" class="saved-remove" disabled=${!writable}
                            aria-label=${`Remove ${name} from saved library`} title="Remove from saved library"
                            aria-busy=${pending?.operation === 'remove' && pending.target === id ? 'true' : null}
                            onClick=${() => saved.remove(id)}>×</button>
                    </li>`;
                })}
            </ul>`}
            ${filtered.length > visibleCount && html`<button type="button" class="btn-secondary saved-more"
                onClick=${() => setVisibleCount(count => count + PAGE_SIZE)}>Show more</button>`}
            ${needle && entries.length > 0 && filtered.length === 0 && html`
                <p class="saved-empty">Nothing matches that filter.</p>`}
        </div>
    `;
}
