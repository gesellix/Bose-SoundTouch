import assert from 'node:assert/strict';
import test from 'node:test';

import { api } from '../static/js/api.js';

test('selectSource posts the exact source and account body', async () => {
    const requests = [];
    globalThis.fetch = async (url, options) => {
        requests.push({ url, options });
        return new Response('{"success":true}', {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
        });
    };

    await api.selectSource('speaker', 'AUX', 'AUX1');
    await api.selectSource('speaker', 'PRODUCT');

    const request = requests[0];
    assert.equal(request.url, '/api/control/devices/speaker/action/source');
    assert.equal(request.options.method, 'POST');
    assert.deepEqual(JSON.parse(request.options.body), { source: 'AUX', account: 'AUX1' });
    assert.deepEqual(JSON.parse(requests[1].options.body), { source: 'PRODUCT', account: '' });
});

// A 4xx is produced before any speaker call (unknown device, unparseable
// body, empty source), so the command provably never went out.
test('source selection reports a 4xx as definitive', async () => {
    globalThis.fetch = async () => new Response('{"success":false,"error":"Device not found"}', {
        status: 404,
        headers: { 'Content-Type': 'application/json' },
    });

    await assert.rejects(api.selectSource('speaker', 'AUX', 'AUX1'), error => {
        assert.match(error.message, /Device not found/);
        assert.equal(error.definitive, true);
        return true;
    });
});

// A 5xx is how a failed Client.SelectSource surfaces, and a request that timed
// out after the speaker already switched is indistinguishable from one it never
// received. The caller must keep verifying by readback.
test('source selection reports a 5xx as non-definitive', async () => {
    globalThis.fetch = async () => new Response('{"success":false,"error":"speaker unreachable"}', {
        status: 500,
        headers: { 'Content-Type': 'application/json' },
    });

    await assert.rejects(api.selectSource('speaker', 'AUX', 'AUX1'), error => {
        assert.match(error.message, /speaker unreachable/);
        assert.equal(error.definitive, false);
        return true;
    });
});

test('source selection reports an unreadable body as non-definitive on 5xx', async () => {
    globalThis.fetch = async () => new Response('gateway timeout', { status: 504 });

    await assert.rejects(api.selectSource('speaker', 'AUX', 'AUX1'), error => {
        assert.equal(error.definitive, false);
        return true;
    });
});

test('legacy API consumers retain response-level error handling', async () => {
    globalThis.fetch = async () => new Response('{"success":false,"error":"offline"}', {
        status: 503,
        headers: { 'Content-Type': 'application/json' },
    });

    assert.deepEqual(await api.devices(), { success: false, error: 'offline' });
});

test('settings mutations report an answerless failure as unverified, not rejected', async () => {
    globalThis.fetch = async () => { throw new TypeError('Failed to fetch'); };
    const transport = await api.setSystemTimeout('speaker', 'target-id', false);
    assert.equal(transport.outcome, 'unverified');
    assert.equal(transport.success, false);

    globalThis.fetch = async () => new Response('<html>Gateway Timeout</html>', { status: 504 });
    const proxy = await api.setSystemTimeout('speaker', 'target-id', false);
    assert.equal(proxy.outcome, 'unverified');
    assert.match(proxy.error, /504/);

    globalThis.fetch = async () => new Response('Not Found', { status: 404 });
    const missing = await api.setSystemTimeout('speaker', 'target-id', false);
    assert.equal(missing.outcome, undefined);
    assert.match(missing.error, /404/);

    globalThis.fetch = async () => new Response(
        '{"success":false,"error":"Automatic standby is not supported by this device"}',
        { status: 409, headers: { 'Content-Type': 'application/json' } },
    );
    const rejected = await api.setSystemTimeout('speaker', 'target-id', false);
    assert.equal(rejected.outcome, undefined);
    assert.match(rejected.error, /not supported/);
});

test('logical zone volume methods use only volume routes', async () => {
    const calls = [];
    const originalFetch = globalThis.fetch;
    globalThis.fetch = async (url, options) => {
        calls.push({ url, options });
        return { json: async () => ({ success: true }) };
    };

    try {
        await api.zoneVolume('master.local', 42);
        await api.zoneMemberVolume('master.local', 'stereo.local', 37);
    } finally {
        globalThis.fetch = originalFetch;
    }

    assert.deepEqual(calls, [
        {
            url: '/api/control/devices/master.local/zone/volume/42',
            options: { method: 'POST' },
        },
        {
            url: '/api/control/devices/master.local/zone/member/stereo.local/volume/37',
            options: { method: 'POST' },
        },
    ]);
    assert.equal(calls.some(call => call.url.includes('balance')), false);
});


test('checked sound mutations preserve wire routes and distinguish rejection from uncertainty', async () => {
    const previous = globalThis.fetch;
    try {
        for (const kind of ['bass', 'balance']) {
            for (const code of [400, 500]) {
                const calls = [];
                globalThis.fetch = async (url, options) => {
                    calls.push({ url, options });
                    return new Response(JSON.stringify({ success: false, error: 'Sound request failed' }), { status: code });
                };
                await assert.rejects(api[`${kind}Checked`]('speaker.local', -1), error => error.definitive === (code === 400));
                assert.equal(calls.length, 1);
                assert.equal(calls[0].url, `/api/control/devices/speaker.local/action/${kind}`);
                assert.equal(calls[0].options.method, 'POST');
                assert.deepEqual(JSON.parse(calls[0].options.body), { level: -1 });
            }
        }
    } finally { globalThis.fetch = previous; }
});

// A preset edit retries its first bank read only after a conflict, so the
// checked request keeps the HTTP status.
test('a checked preset read keeps the conflict status', async () => {
    globalThis.fetch = async () => new Response('{"success":false,"error":"A newer preset bank arrived; read the speaker again"}', {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
    });

    await assert.rejects(api.devicePresets('speaker', { headers: {} }), error => {
        assert.match(error.message, /newer preset bank/);
        assert.equal(error.status, 409);
        assert.equal(error.definitive, true);
        return true;
    });
});
