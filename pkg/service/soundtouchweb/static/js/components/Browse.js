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

// On a phone the four tabs share the screen width and "RadioBrowser" no longer
// fits on one line. A <wbr> where a lowercase letter meets a capital lets the browser wrap the
// label there when it has to, while it reads unchanged when there is room.
function withWordBreaks(label) {
    return label.replace(/([a-z])([A-Z])/g, '$1|$2').split('|').flatMap((part, i) => (i === 0 ? [part] : [html`<wbr />`, part]));
}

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
                        <span>${withWordBreaks(label)}</span>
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
