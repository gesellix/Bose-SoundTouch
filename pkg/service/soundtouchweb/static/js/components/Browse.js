import { h } from 'preact';
import htm from 'htm';
import { TuneInBrowser } from './TuneInBrowser.js';
import { RadioBrowser } from './RadioBrowser.js';
import { PlayURL } from './PlayURL.js';
import { Library } from './Library.js';

const html = htm.bind(h);

// Issue 755: the four "find something to play" views behind one nav entry.
// A tab id is the page name the view used to have, so existing entry points
// (a source row calling navigate('playurl')) still resolve.
export const BROWSE_TABS = [
    { id: 'tunein', label: 'TuneIn' },
    { id: 'radiobrowser', label: 'RadioBrowser' },
    { id: 'playurl', label: 'Play URL' },
    { id: 'library', label: 'Library' },
];

export function isBrowseTab(page) {
    return BROWSE_TABS.some(tab => tab.id === page);
}

export function Browse({
    tab,
    onSelectTab,
    devices,
    onPlaybackRequest,
    onStatusReadback,
    playbackBusy = false,
}) {
    return html`
        <section class="browse-view">
            <fieldset class="segmented browse-tabs" aria-label="Browse">
                ${BROWSE_TABS.map(({ id, label }) => html`
                    <label key=${id} class=${tab === id ? 'selected' : ''}>
                        <input
                            type="radio"
                            name="browse-tab"
                            value=${id}
                            checked=${tab === id}
                            onChange=${() => onSelectTab(id)}
                        />
                        <span>${label}</span>
                    </label>
                `)}
            </fieldset>
            ${tab === 'tunein' ? html`
                <${TuneInBrowser}
                    key="tunein-browser"
                    devices=${devices}
                    onPlaybackRequest=${onPlaybackRequest}
                    playbackBusy=${playbackBusy}
                />
            ` : tab === 'radiobrowser' ? html`
                <${RadioBrowser}
                    key="radiobrowser-browser"
                    devices=${devices}
                    onPlaybackRequest=${onPlaybackRequest}
                    playbackBusy=${playbackBusy}
                />
            ` : tab === 'playurl' ? html`
                <${PlayURL}
                    key="play-url"
                    devices=${devices}
                    onPlaybackRequest=${onPlaybackRequest}
                    playbackBusy=${playbackBusy}
                />
            ` : tab === 'library' ? html`
                <${Library}
                    key="library"
                    devices=${devices}
                    onPlaybackRequest=${onPlaybackRequest}
                    onStatusReadback=${onStatusReadback}
                    playbackBusy=${playbackBusy}
                />
            ` : null}
        </section>
    `;
}
