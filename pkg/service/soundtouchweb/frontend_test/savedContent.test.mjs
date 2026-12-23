import assert from 'node:assert/strict';
import { test } from 'node:test';
import { nowPlayingSavedItem, saveableContent, savedEntry, savedIdentity, savedRequestItem } from '../static/js/savedContent.mjs';

test('both current-item save actions use station metadata and reject stale playback', () => {
    const url = '/station?data=opaque';
    const art = 'https://art.example.test/radio.png';
    const status = {
        Source: 'LOCAL_INTERNET_RADIO',
        ContentItem: { Source: 'LOCAL_INTERNET_RADIO', Location: url, IsPresetable: false },
        StationName: 'The station',
        Track: 'Current track',
        Art: { URL: art },
    };
    assert.deepEqual(nowPlayingSavedItem(status), {
        ...status.ContentItem, ItemName: 'The station', ContainerArt: art,
    });
    assert.equal(nowPlayingSavedItem({ ...status, Source: 'INVALID_SOURCE' }), null);
    assert.equal(nowPlayingSavedItem({ ...status, Source: 'STANDBY' }), null);
    assert.equal(nowPlayingSavedItem({ ...status, ContentItem: { Source: status.Source } }), null);
});

test('Saved translates API fields without trimming opaque replay data or depending on preset eligibility', () => {
    const item = {
        Source: 'STORED_MUSIC', SourceAccount: 'my-server', Location: ' 1$4$2 TRACK ',
        Type: 'track', ItemName: 'Local song', ContainerArt: 'https://art.example.test/song.png', IsPresetable: false,
    };
    const request = savedRequestItem(item);
    assert.deepEqual(request, {
        source: 'STORED_MUSIC', source_account: 'my-server', location: ' 1$4$2 TRACK ',
        type: 'track', name: 'Local song', container_art: 'https://art.example.test/song.png',
    });
    const { IsPresetable, ...replay } = item;
    assert.deepEqual(savedEntry({ id: 'opaque-id', content_item: request }), { id: 'opaque-id', item: replay });
    assert.equal(saveableContent(item), true);
});

test('Saved membership compares Orion and playback adapter forms without rewriting their locations', () => {
    const stream = 'https://radio.example.test/live?key=demonstration';
    const relative = `/station?data=${Buffer.from(JSON.stringify({ streamUrl: stream })).toString('base64url')}`;
    const absolute = `https://orion.example.test/core02/svc-bmx-adapter-orion/prod/orion${relative}`;
    const adapter = `https://old.example.test/custom/v1/playback/${Buffer.from(stream).toString('base64url')}`;
    const item = { Source: 'LOCAL_INTERNET_RADIO', Location: relative };
    const external = { ...item, Location: absolute, SourceAccount: item.Source };
    assert.equal(savedIdentity(external), savedIdentity(item));
    assert.equal(savedIdentity({ ...item, Location: adapter }), savedIdentity(item));
    assert.notEqual(savedIdentity({ ...external, SourceAccount: 'another-account' }), savedIdentity(item));
    assert.equal(savedRequestItem(external).location, absolute);
    const padded = { ...item, Source: ' LOCAL_INTERNET_RADIO ' };
    assert.equal(savedIdentity({ ...padded, Location: absolute }), savedIdentity(padded));
    assert.notEqual(savedIdentity(padded), savedIdentity(item));
});

test('Saved hides the action for inputs and items without replay fields', () => {
    assert.equal(saveableContent(null), false);
    assert.equal(saveableContent({ Source: 'TUNEIN', Location: ' ' }), false);
    for (const Source of [' aux ', 'AIRPLAY', 'BLUETOOTH', 'RAOP', 'STANDBY', 'INVALID_SOURCE']) {
        assert.equal(saveableContent({ Source, Location: 'speaker-input' }), false);
    }
});
