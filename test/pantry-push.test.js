const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const { pantryKeyBytes, pantryPush, pantrySameKey, pantryWithin } = require('../static/pantry.js');

// Load sw.js with just enough of a worker around it to fire push events.
function loadWorker() {
    const listeners = {};
    const shown = [];
    const opened = [];
    const windows = [];
    const context = vm.createContext({
        self: {
            location: { origin: 'http://localhost:3000' },
            addEventListener(name, fn) { listeners[name] = fn; },
            registration: { showNotification: async (title, options) => shown.push({ title, options }) },
            clients: { matchAll: async () => windows, openWindow: async url => opened.push(url) }
        },
        caches: { open: async () => ({}) }, fetch: async () => new Response(''), URL, Response, console, setTimeout, clearTimeout
    });
    vm.runInContext(fs.readFileSync(require.resolve('../static/sw.js'), 'utf8'), context);
    const fire = async (name, event) => {
        let done;
        listeners[name]({ ...event, waitUntil(p) { done = p; } });
        await done;
    };
    return { fire, shown, opened, windows };
}

test('a push message becomes a notification that links to its page', async () => {
    const sw = loadWorker();
    const message = { title: '2 products need your attention', body: 'Expired: Yogurt', url: '/pantry/shopping', tag: 'pantry' };
    await sw.fire('push', { data: { json: () => message, text: () => JSON.stringify(message) } });
    assert.equal(sw.shown.length, 1);
    assert.equal(sw.shown[0].title, message.title);
    assert.equal(sw.shown[0].options.body, 'Expired: Yogurt');
    assert.equal(sw.shown[0].options.tag, 'pantry');
    assert.equal(sw.shown[0].options.data.url, '/pantry/shopping');
});

test('a push without JSON still shows its text', async () => {
    const sw = loadWorker();
    await sw.fire('push', { data: { json: () => { throw new Error('not json'); }, text: () => 'hello' } });
    assert.equal(sw.shown[0].title, 'Koffan');
    assert.equal(sw.shown[0].options.body, 'hello');
});

test('clicking opens the page, or focuses it when it is already open', async () => {
    const sw = loadWorker();
    let closed = false;
    const notification = { data: { url: '/pantry/shopping' }, close() { closed = true; } };
    await sw.fire('notificationclick', { notification });
    assert.ok(closed);
    assert.deepEqual(sw.opened, ['http://localhost:3000/pantry/shopping']);

    let focused = false;
    sw.windows.push({ url: 'http://localhost:3000/pantry/shopping', focus: async () => { focused = true; } });
    await sw.fire('notificationclick', { notification });
    assert.ok(focused);
    assert.equal(sw.opened.length, 1);
});

test('clicking never opens another site', async () => {
    const sw = loadWorker();
    await sw.fire('notificationclick', { notification: { data: { url: 'https://evil.example/' }, close() {} } }).catch(() => {});
    assert.deepEqual(sw.opened, []);
});

test('the VAPID key is decoded from base64url', () => {
    const bytes = pantryKeyBytes(Buffer.from([0xfb, 0xff, 0x01, 0x02]).toString('base64url'));
    assert.deepEqual([...bytes], [0xfb, 0xff, 0x01, 0x02]);
});

test('a push subscription that never answers gives up', async () => {
    await assert.rejects(pantryWithin(new Promise(() => {}), 20), /timeout/);
    assert.equal(await pantryWithin(Promise.resolve('ok'), 1000), 'ok');
});

// A browser with one push subscription, made with the given key bytes.
function fakeBrowserGlobals(subscriptionKey) {
    const calls = { unsubscribed: 0, subscribedWith: null, posted: [] };
    let current = subscriptionKey && {
        endpoint: 'https://fcm.googleapis.com/fcm/send/old',
        options: { applicationServerKey: Uint8Array.from(subscriptionKey).buffer },
        unsubscribe: async () => { calls.unsubscribed++; current = null; return true; },
        toJSON() { return { endpoint: this.endpoint }; }
    };
    const pushManager = {
        getSubscription: async () => current,
        subscribe: async ({ applicationServerKey }) => {
            calls.subscribedWith = [...applicationServerKey];
            current = { endpoint: 'https://fcm.googleapis.com/fcm/send/new', options: { applicationServerKey }, toJSON() { return { endpoint: this.endpoint }; } };
            return current;
        }
    };
    const serverKey = Buffer.from([1, 2, 3, 4]).toString('base64url');
    const globals = {
        navigator: { serviceWorker: { ready: Promise.resolve({ pushManager }) } },
        Notification: { permission: 'granted', requestPermission: async () => 'granted' },
        t: key => key,
        fetch: async (path, options) => {
            if (options && options.method === 'POST') calls.posted.push([path, JSON.parse(options.body)]);
            return { ok: true, json: async () => (path.startsWith('/pantry/push/key') ? { key: serverKey } : { subscribed: true }) };
        }
    };
    const saved = {};
    for (const [name, value] of Object.entries(globals)) {
        saved[name] = Object.getOwnPropertyDescriptor(globalThis, name);
        Object.defineProperty(globalThis, name, { value, configurable: true, writable: true });
    }
    const restore = () => {
        for (const [name, descriptor] of Object.entries(saved)) {
            if (descriptor) Object.defineProperty(globalThis, name, descriptor);
            else delete globalThis[name];
        }
    };
    return { calls, restore };
}

test('a subscription made with an older server key is replaced', async () => {
    const browser = fakeBrowserGlobals([9, 9, 9, 9]);
    try {
        const push = pantryPush();
        await push.enable();
        assert.equal(push.state, 'on');
        assert.equal(browser.calls.unsubscribed, 1);
        assert.deepEqual(browser.calls.subscribedWith, [1, 2, 3, 4]);
        assert.equal(browser.calls.posted[0][1].endpoint, 'https://fcm.googleapis.com/fcm/send/new');
    } finally {
        browser.restore();
    }
});

test('a subscription made with the current key is reused', async () => {
    const browser = fakeBrowserGlobals([1, 2, 3, 4]);
    try {
        const push = pantryPush();
        await push.enable();
        assert.equal(push.state, 'on');
        assert.equal(browser.calls.unsubscribed, 0);
        assert.equal(browser.calls.subscribedWith, null);
        assert.equal(browser.calls.posted[0][1].endpoint, 'https://fcm.googleapis.com/fcm/send/old');
    } finally {
        browser.restore();
    }
});

test('pantrySameKey compares the key bytes', () => {
    const key = Uint8Array.from([1, 2, 3]);
    assert.ok(pantrySameKey({ options: { applicationServerKey: Uint8Array.from([1, 2, 3]).buffer } }, key));
    assert.ok(!pantrySameKey({ options: { applicationServerKey: Uint8Array.from([1, 2, 4]).buffer } }, key));
    assert.ok(!pantrySameKey({ options: {} }, key));
    assert.ok(!pantrySameKey({}, key));
});
