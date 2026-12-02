const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const { webcrypto } = require('node:crypto');
const OfflineCRUD = require('../static/offline-crud.js');

function loadWorker(fetchImpl = async () => new Response('fresh'), options = {}) {
    const listeners = {};
    const entries = new Map();
    const key = request => typeof request === 'string' ? request : request.url;
    const cache = {
        async match(request) { return entries.get(key(request))?.clone(); },
        async put(request, response) {
            if (options.quotaError) throw new Error('Quota exceeded');
            if (options.cachePut) await options.cachePut;
            entries.set(key(request), response);
        }
    };
    const context = vm.createContext({
        location: { origin: 'http://localhost:3000' }, addEventListener(name, fn) { listeners[name] = fn; },
        importScripts(...urls) {
            for (const url of urls) {
                const path = new URL(url, context.location.origin).pathname;
                vm.runInContext(fs.readFileSync(require.resolve(`..${path}`), 'utf8'), context);
            }
        },
        caches: { open: async () => cache },
        fetch: fetchImpl, URL, Response, AbortController, AbortSignal, DOMException, crypto: webcrypto, console,
        Date: options.Date || Date,
        navigator: { onLine: false },
        setTimeout: options.setTimeout || setTimeout,
        clearTimeout: options.clearTimeout || clearTimeout
    });
    context.self = context;
    vm.runInContext(fs.readFileSync(require.resolve('../static/sw.js'), 'utf8'), context);
    if (options.storage) Object.assign(context.offlineStorage, options.storage);
    const background = [];
    function dispatch(path, mode = 'cors') {
        let response;
        const request = { url: new URL(path, 'http://localhost:3000').href, method: 'GET', mode, headers: new Headers({ accept: 'text/html' }) };
        listeners.fetch({ request, respondWith(value) { response = value; }, waitUntil(promise) { background.push(promise); } });
        return response;
    }
    function sync(tag = OfflineCRUD.backgroundSyncTag) {
        let task;
        listeners.sync({ tag, waitUntil(promise) { task = promise; } });
        return task;
    }
    function retry(origin = context.location.origin) {
        let task;
        listeners.message({ origin, data: { type: 'RETRY_OFFLINE_SYNC' }, waitUntil(promise) { task = promise; } });
        return task;
    }
    return { dispatch, entries, sync, retry, settled: () => Promise.all(background) };
}

async function queuedCompletion(owner) {
    const records = new Map();
    const storage = {
        async getQueueLength() { return 0; },
        async getMetadata(key) { return structuredClone(records.get(key)); },
        async setMetadata(key, value) { records.set(key, structuredClone(value)); },
        async compareAndSetMetadata(key, previous, value) {
            const current = records.get(key);
            if (current?.revision !== previous?.revision || current?.client_id !== previous?.client_id) return false;
            records.set(key, structuredClone(value));
            return true;
        }
    };
    const snapshot = {
        lists: [{ id: 1, name: 'Shopping' }], sections: [{ id: 2, list_id: 1, name: 'Food' }],
        items: [{ id: 3, section_id: 2, name: 'Milk', completed: false }]
    };
    const page = new OfflineCRUD({ storage, owner, request: () => assert.fail('The page is offline') });
    await page.seed(snapshot);
    await page.mutate({ entity: 'item', action: 'update', entity_id: 3, values: { completed: true } });
    snapshot.items[0].completed = true;
    return { storage, page, snapshot };
}

test('background sync drains the page queue with the same operation ID, scope and session', async () => {
    const { storage, page, snapshot } = await queuedCompletion('14:5');
    const requests = [];
    const worker = loadWorker(async (url, options) => {
        requests.push(options.body);
        assert.equal(url, '/api/offline/sync');
        assert.equal(options.method, 'POST');
        assert.equal(options.credentials, 'same-origin');
        assert.equal(options.headers['X-Koffan-Offline-Owner'], '14:5');
        const body = JSON.parse(options.body);
        assert.deepEqual(body, { client_id: page.clientId, operations: page.getPendingOperations() });
        if (requests.length === 1) return new Response('unavailable', { status: 503 });
        if (requests.length === 2) return new Response('workspace changed', { status: 409 });
        const { id, entity, entity_id } = body.operations[0];
        return Response.json({ snapshot, results: [{ id, entity, entity_id, server_id: entity_id }] });
    }, { storage });

    assert.equal(worker.sync('unrelated'), undefined);
    await assert.rejects(worker.sync(), { status: 503 });
    await worker.sync();
    assert.equal((await storage.getMetadata('offline_crud')).operations.length, 1, 'a refused change remains queued');
    await worker.sync();
    await worker.sync();
    assert.equal(requests.length, 3, 'an empty queue needs no network request');
    assert.equal(new Set(requests).size, 1, 'retries use the original payload');
    const stored = await storage.getMetadata('offline_crud');
    assert.deepEqual(stored.operations, []);
    assert.deepEqual(stored.snapshot, snapshot);
});

test('background sync waits for the page to bind legacy records and migrate legacy actions', async () => {
    const { storage, page } = await queuedCompletion();
    const worker = loadWorker(() => assert.fail('The unfinished queue cannot be sent'), { storage });
    await worker.sync();
    const currentPage = new OfflineCRUD({ storage, owner: 'shared', request: () => assert.fail('The page is offline') });
    await currentPage.init();
    assert.equal(currentPage.clientId, page.clientId);
    assert.deepEqual(currentPage.getPendingOperations(), page.getPendingOperations());

    const migrationWorker = loadWorker(() => assert.fail('Legacy actions still need migration'), {
        storage: { ...storage, async getQueueLength() { return 1; } }
    });
    await migrationWorker.sync();
    assert.equal((await storage.getMetadata('offline_crud')).operations.length, 1);
});

test('a late background response cannot update a queue created after switching accounts', async () => {
    const { storage, snapshot } = await queuedCompletion('14:5');
    const next = await queuedCompletion('15:5');
    const replacement = await next.storage.getMetadata('offline_crud');
    const worker = loadWorker(async (_url, options) => {
        const { id, entity, entity_id } = JSON.parse(options.body).operations[0];
        await storage.setMetadata('offline_crud', replacement);
        return Response.json({ snapshot, results: [{ id, entity, entity_id, server_id: entity_id }] });
    }, { storage });

    await assert.rejects(worker.sync(), { code: 'superseded' });
    assert.deepEqual(await storage.getMetadata('offline_crud'), replacement);
});

function retryClock() {
    let now = 0;
    return {
        Date: { now: () => now },
        advance(ms) { now += ms; },
        setTimeout(callback, ms) { return setImmediate(() => { now += ms; callback(); }); }
    };
}

test('a page message retries a failed upload even when the worker still reports offline', async () => {
    const { storage, page, snapshot } = await queuedCompletion('14:5');
    const requests = [];
    const clock = retryClock();
    const worker = loadWorker(async (url, options) => {
        assert.equal(url, '/api/offline/sync');
        assert.equal(options.headers['X-Koffan-Offline-Owner'], '14:5');
        requests.push(options.body);
        if (requests.length === 1) throw new TypeError('Connection lost');
        const { id, entity, entity_id } = JSON.parse(options.body).operations[0];
        return Response.json({ snapshot, results: [{ id, entity, entity_id, server_id: entity_id }] });
    }, { storage, ...clock });

    assert.equal(worker.retry('https://example.com'), undefined);
    const retry = worker.retry();
    assert.equal(worker.retry(), retry, 'page messages share the same retry window');
    await assert.rejects(worker.sync(), /Connection lost/, 'native sync can share the attempt and still receives the failure');
    await retry;

    assert.equal(clock.Date.now(), 5000);
    assert.equal(requests.length, 2);
    assert.equal(requests[0], JSON.stringify({ client_id: page.clientId, operations: page.getPendingOperations() }));
    assert.equal(requests[1], requests[0]);
    assert.deepEqual((await storage.getMetadata('offline_crud')).operations, []);
});

test('a long outage ends the retry window after ten minutes and keeps the unsent operation', async () => {
    const clock = retryClock();
    const { storage, page } = await queuedCompletion('shared');
    const attempts = [];
    const worker = loadWorker(async () => {
        attempts.push(clock.Date.now());
        if (clock.Date.now() === 595_000) worker.retry();
        return new Response('unavailable', { status: 503 });
    }, { storage, ...clock });

    await worker.retry();
    assert.deepEqual(attempts, Array.from({ length: 120 }, (_, i) => i * 5000));
    assert.equal(clock.Date.now(), 600_000, 'a repeated message does not extend an existing window');
    assert.deepEqual((await storage.getMetadata('offline_crud')).operations, page.getPendingOperations());
});

test('an attempt that reaches the queue after the retry window ends sends nothing', async () => {
    const clock = retryClock();
    const { storage, page } = await queuedCompletion('shared');
    let attempts = 0;
    const worker = loadWorker(async () => {
        attempts++;
        return new Response('unavailable', { status: 503 });
    }, {
        ...clock,
        storage: { ...storage, async getQueueLength() { clock.advance(600_000); return 0; } }
    });

    await worker.retry();
    assert.equal(attempts, 0);
    assert.deepEqual((await storage.getMetadata('offline_crud')).operations, page.getPendingOperations());
});

test('a session or conflict error stops the short retry even with multiple page messages', async () => {
    const clock = retryClock();
    const { storage } = await queuedCompletion('shared');
    let attempts = 0;
    const worker = loadWorker(async () => {
        attempts++;
        return new Response('conflict', { status: 409 });
    }, { storage, ...clock });

    const retry = worker.retry();
    worker.retry();
    await retry;
    assert.equal(attempts, 1);
    assert.equal(clock.Date.now(), 0);
    assert.equal((await storage.getMetadata('offline_crud')).operations.length, 1);
});

for (const path of ['/api/data', '/api/item/1/version', '/sections/1/items', '/stats', '/lists/1']) {
    test(`${path} background refresh cannot receive a stale successful fallback`, () => {
        const { dispatch } = loadWorker();
        assert.equal(dispatch(path), undefined, 'API and HTML fragments must use the actual network result');
    });
}

test('cross-origin requests are not intercepted', () => {
    assert.equal(loadWorker().dispatch('https://example.com/static/app.js'), undefined);
});

test('offline navigation returns the exact saved list', async () => {
    const { dispatch, entries } = loadWorker(async () => { throw new TypeError('Offline'); });
    entries.set('http://localhost:3000/lists/1', new Response('saved list 1'));
    entries.set('/', new Response('home'));
    assert.equal(await (await dispatch('/lists/1', 'navigate')).text(), 'saved list 1');
    const uncached = await dispatch('/lists/2', 'navigate');
    assert.equal(uncached.status, 503);
    assert.match(await uncached.text(), /This list is not saved offline/);
});

test('an uncached list uses the generic shopping shell while preserving the requested URL', async () => {
    const { dispatch, entries } = loadWorker(async () => { throw new TypeError('Offline'); });
    const shell = '<main data-list-id="0">Generic local shopping shell</main>';
    entries.set('/offline/list', new Response(shell));
    entries.set('/', new Response('Home overview'));
    entries.set('http://localhost:3000/lists/1', new Response('A different saved list'));
    for (const path of ['/lists/7', '/offline/list?list_id=-9']) {
        const response = await dispatch(path, 'navigate');
        assert.equal(response.status, 200);
        assert.equal(response.redirected, false, 'the browser keeps the requested list URL for the UI model');
        assert.equal(response.headers.get('Location'), null);
        assert.equal(await response.text(), shell);
    }
    assert.equal(await (await dispatch('/lists/1', 'navigate')).text(), 'A different saved list', 'an exact cached document still takes precedence');
});

test('unreachable mobile connection times out and loads saved navigation', async () => {
    let timeout;
    let delay;
    let cleared = false;
    const { dispatch, entries } = loadWorker((_request, { signal }) => new Promise((_resolve, reject) => {
        signal.addEventListener('abort', () => reject(new Error('Aborted')));
    }), {
        setTimeout(fn, ms) { timeout = fn; delay = ms; return 7; },
        clearTimeout(id) { assert.equal(id, 7); cleared = true; }
    });
    entries.set('http://localhost:3000/lists/1', new Response('saved list'));
    const result = dispatch('/lists/1', 'navigate');
    assert.equal(delay, 5000);
    timeout();
    assert.equal(await (await result).text(), 'saved list');
    assert.equal(cleared, true);
});

test('storage quota failure does not replace a successful server document', async () => {
    const { dispatch } = loadWorker(async () => new Response('fresh list'), { quotaError: true });
    assert.equal(await (await dispatch('/lists/1', 'navigate')).text(), 'fresh list');
});

test('a fresh document is returned before its offline copy is written', async () => {
    let finishWrite;
    const cachePut = new Promise(resolve => { finishWrite = resolve; });
    const { dispatch, entries, settled } = loadWorker(async () => new Response('fresh list'), { cachePut });
    assert.equal(await (await dispatch('/lists/1', 'navigate')).text(), 'fresh list');
    assert.equal(entries.has('http://localhost:3000/lists/1'), false, 'the page does not wait for Cache Storage');
    finishWrite();
    await settled();
    assert.equal(await entries.get('http://localhost:3000/lists/1').text(), 'fresh list');
});

test('login redirect cannot overwrite the saved list document', async () => {
    const redirect = new Response('login');
    Object.defineProperty(redirect, 'redirected', { value: true });
    const { dispatch, entries } = loadWorker(async () => redirect);
    entries.set('http://localhost:3000/lists/1', new Response('saved list'));
    assert.equal(await (await dispatch('/lists/1', 'navigate')).text(), 'login');
    assert.equal(await entries.get('http://localhost:3000/lists/1').text(), 'saved list');
});

test('navigation timeout remains active when headers arrive but the document body stalls', { timeout: 1000 }, async () => {
    let timeout;
    let cleared = false;
    const { dispatch, entries } = loadWorker(async (_request, { signal }) => {
        const body = new ReadableStream({
            start(controller) {
                controller.enqueue(new TextEncoder().encode('<html>partial document'));
                signal.addEventListener('abort', () => controller.error(new Error('Body aborted')));
            }
        });
        return new Response(body, { headers: { 'Content-Type': 'text/html' } });
    }, {
        setTimeout(fn) { timeout = fn; return 7; },
        clearTimeout(id) { assert.equal(id, 7); cleared = true; }
    });
    entries.set('http://localhost:3000/lists/1', new Response('complete saved list'));
    const result = dispatch('/lists/1', 'navigate');
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(cleared, false, 'receiving only headers must not disable the navigation deadline');
    timeout();
    assert.equal(await (await result).text(), 'complete saved list');
    assert.equal(cleared, true);
    assert.equal(await entries.get('http://localhost:3000/lists/1').text(), 'complete saved list', 'partial document must not poison the offline cache');
});
