import { h } from 'preact';
import { useRef, useState } from 'preact/hooks';
import htm from 'htm';

const html = htm.bind(h);
const tabs = [
    { id: 'presets', name: 'Presets' },
    { id: 'saved', name: 'Saved' },
    { id: 'recents', name: 'Recents' },
];

export function LibraryTabs({ deviceId, selectedTab, onTabChange, presets, saved, recents }) {
    const [localTab, setLocalTab] = useState('presets');
    const [focusedTab, setFocusedTab] = useState(null);
    const buttons = useRef([]);
    const selected = selectedTab ?? localTab;
    const prefix = `library-${encodeURIComponent(deviceId)}`;
    const panels = { presets, saved, recents };

    function select(tab) {
        setLocalTab(tab);
        onTabChange?.(tab);
    }

    function moveFocus(event, index) {
        let next;
        if (event.key === 'ArrowRight') next = (index + 1) % tabs.length;
        else if (event.key === 'ArrowLeft') next = (index + tabs.length - 1) % tabs.length;
        else if (event.key === 'Home') next = 0;
        else if (event.key === 'End') next = tabs.length - 1;
        else return;
        event.preventDefault();
        buttons.current[next]?.focus();
    }

    return html`
        <section class="library-section" aria-label="Speaker library">
            <div class="library-tabs" role="tablist" aria-label="Speaker library"
                onFocusOut=${event => {
                    if (!event.currentTarget.contains(event.relatedTarget)) setFocusedTab(null);
                }}>
                ${tabs.map(({ id, name }, index) => html`<button type="button" key=${id}
                    ref=${node => { buttons.current[index] = node; }}
                    id=${`${prefix}-tab-${id}`} role="tab"
                    aria-controls=${`${prefix}-panel-${id}`} aria-selected=${selected === id ? 'true' : 'false'}
                    tabIndex=${(focusedTab ?? selected) === id ? 0 : -1}
                    onFocus=${() => setFocusedTab(id)} onKeyDown=${event => moveFocus(event, index)}
                    onClick=${() => select(id)}>${name}</button>`)}
            </div>
            ${tabs.map(({ id }) => html`<div key=${id} class="library-panel"
                id=${`${prefix}-panel-${id}`} role="tabpanel" aria-labelledby=${`${prefix}-tab-${id}`}
                hidden=${selected !== id} tabIndex="0">${panels[id]}</div>`)}
        </section>`;
}
