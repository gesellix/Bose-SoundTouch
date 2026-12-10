import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';

// Issue 755: the four "find something to play" views share one Browse entry.
// A source row still navigates by page name, so the tab ids must stay in sync
// with those destinations.

const js = new URL('../static/js/', import.meta.url);
const app = await readFile(new URL('app.js', js), 'utf8');
const browse = await readFile(new URL('components/Browse.js', js), 'utf8');
const sources = await readFile(new URL('components/Sources.js', js), 'utf8');

const browseTabs = [...browse.matchAll(/\{ id: '([a-z]+)', label: /g)].map(match => match[1]);

test('Browse lists the four views, and each is still a source destination', () => {
    assert.deepEqual(browseTabs, ['tunein', 'radiobrowser', 'playurl', 'library']);

    for (const tab of browseTabs) {
        assert.match(sources, new RegExp(`page: '${tab}'`), `'${tab}' is no longer a source destination`);
    }
});

test('the navigation bar offers Browse instead of the four separate entries', () => {
    assert.match(app, /title="Browse"/);

    for (const label of ['TuneIn', 'RadioBrowser', 'Play URL', 'Library']) {
        assert.doesNotMatch(app, new RegExp(`title="${label}"`), `${label} still has its own nav entry`);
    }
});

test('Browse remembers the last tab and falls back to the first', () => {
    assert.match(app, /localStorage\.setItem\(BROWSE_TAB_STORAGE_KEY, p\)/);
    assert.match(app, /const stored = localStorage\.getItem\(BROWSE_TAB_STORAGE_KEY\);/);
    assert.match(app, /return BROWSE_TABS\[0\]\.id;/);
});

test('segmented options share one border line however many there are', async () => {
    const css = await readFile(new URL('../css/app.css', js), 'utf8');
    // Pulling only the last option left collapses the border of a two-option
    // control, but leaves double lines between the middle Browse tabs.
    assert.match(css, /\.segmented label \+ label \{ margin-left: -1px; \}/);
    assert.doesNotMatch(css, /\.segmented label:last-of-type \{[^}]*margin-left/);
});
