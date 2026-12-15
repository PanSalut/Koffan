const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const OfflineCRUD = require('../static/offline-crud.js');

function deferred() {
    let resolve;
    const promise = new Promise(done => { resolve = done; });
    return { resolve, promise };
}

function harness(nativeBridge) {
    const timers = new Map();
    const stored = new Map();
    let timerID = 0;
    const location = { pathname: '/lists/1', search: '', href: '', protocol: 'http:', host: 'localhost' };
    const listeners = new Map();
    const window = {
        YuzuAndroid: nativeBridge,
        shoppingList: () => ({ init() {}, destroy() {}, request() {} }),
        homePage: () => ({}),
        addEventListener(name, callback) { listeners.set(name, callback); },
        removeEventListener(name) { listeners.delete(name); }
    };
    const document = {
        visibilityState: 'visible', querySelector: () => null,
        addEventListener() {}, removeEventListener() {}
    };
    const context = vm.createContext({
        window, document, location, navigator: { onLine: false },
        localStorage: {
            getItem: key => stored.get(key) ?? null,
            setItem: (key, value) => stored.set(key, String(value)),
            removeItem: key => stored.delete(key)
        },
        URLSearchParams, console, confirm: () => true, t: key => key,
        normalizeForExactMatch: name => name.toLowerCase(),
        setTimeout(callback, delay) { const id = ++timerID; timers.set(id, { callback, delay }); return id; },
        clearTimeout(id) { timers.delete(id); }
    });
    vm.runInContext(fs.readFileSync(require.resolve('../static/offline-app.js'), 'utf8'), context);
    const app = window.shoppingList();
    app.renderCRUD = () => {};
    return { app, context, timers, listeners };
}

test('Android records offline mutations in its native queue and reloads a background receipt', async () => {
    let record;
    const nativeBridge = {
        postMessage(raw) {
            const { id, action, record: update, revision, clientId, owner } = JSON.parse(raw);
            assert.equal(owner, 'shared');
            let value = true;
            if (action === 'read') value = record || null;
            if (action === 'write') {
                assert.equal(revision, record?.revision);
                assert.equal(clientId, record?.client_id);
                record = update;
            }
            this.onmessage({ data: JSON.stringify({ id, value }) });
        }
    };
    const { app, context, listeners } = harness(nativeBridge);
    context.window.OfflineCRUD = OfflineCRUD;
    context.document.querySelector = selector => selector.includes('offline-owner') ? { content: 'shared' } : null;
    context.window.offlineStorage = {
        async init() {},
        async getQueuedActions() { return []; }
    };
    context.window.offlineBootstrap = {
        lists: [{ id: 1, name: 'Courses' }], sections: [{ id: 2, list_id: 1 }],
        items: [{ id: 7, section_id: 2, name: 'Lait', completed: false }]
    };
    await app.initCRUD();
    await app.toggleItem(7);
    assert.equal(record.operations.length, 1);
    assert.equal(record.operations[0].values.completed, true);

    record = {
        ...record, revision: record.revision + 1, operations: [], native_rebase: true,
        snapshot: {
            ...record.snapshot, generated_at: 20,
            items: [{ ...record.snapshot.items[0], completed: true, name: 'Lait entier' }]
        }
    };
    listeners.get('yuzu:native-queue')();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(app._pendingActionCount, 0);
    assert.equal(app.crudFind('item', 7).name, 'Lait entier');
    assert.equal(app.crudFind('item', 7).completed, true);
});

async function modelHarness() {
    const h = harness();
    const metadata = new Map();
    const storage = {
        async getMetadata(key) { return structuredClone(metadata.get(key)); },
        async setMetadata(key, value) { metadata.set(key, structuredClone(value)); }
    };
    h.app._crud = new OfflineCRUD({ storage, request: async () => { throw Error('Network must not be needed for local editing'); } });
    await h.app._crud.seed({
        lists: [{ id: 1, name: 'Groceries', icon: '🛒', sort_order: 0, show_completed: true }],
        sections: [{ id: 2, list_id: 1, name: 'Produce', sort_order: 0 }, { id: 3, list_id: 1, name: 'Other', sort_order: 1 }],
        items: [{ id: 7, section_id: 2, name: 'Milk', description: '', quantity: 1, sort_order: 0, completed: false, uncertain: false }]
    });
    h.app._crudReady = true;
    h.app.initCRUD = async () => {};
    return h;
}

test('new items use the placement saved for this workspace, including offline', async () => {
    const { app, context } = await modelHarness();
    let owner = '1:2';
    context.document.querySelector = selector => selector.includes('offline-owner') ? { content: owner } : null;

    assert.equal(app.getNewItemPosition(), 'bottom');
    await app.crudAddItem(2, 'Bread');
    app.setNewItemPosition('top');
    assert.equal(context.window.homePage().getNewItemPosition(), 'top');
    await app.crudAddItem(2, 'Eggs');

    const names = app.crudState().items.sort((a, b) => a.sort_order - b.sort_order).map(item => item.name);
    assert.deepEqual(names, ['Eggs', 'Milk', 'Bread']);
    const [bottom, top] = app._crud.getPendingOperations();
    assert.equal(bottom.prepend, undefined);
    assert.equal(top.prepend, true);
    assert.equal(bottom.values.sort_order, undefined);
    assert.equal(top.values.sort_order, undefined);

    owner = '1:3';
    assert.equal(app.getNewItemPosition(), 'bottom');
    app.setNewItemPosition('bottom');
    owner = '1:2';
    assert.equal(app.getNewItemPosition(), 'top');
});

test('adding a completed item reactivates it with a positive quantity or retains its quantity', async () => {
    const { app } = await modelHarness();
    for (const [quantity, expected] of [['4', 4], ['0', 4], [undefined, 4]]) {
        await app.crudMutate('item', 'update', 7, { completed: true });
        await app.crudAddItem(2, 'Milk', '', quantity);
        assert.equal(app.crudState().items.length, 1);
        assert.equal(app.crudFind('item', 7).completed, false);
        assert.equal(app.crudFind('item', 7).quantity, expected);
    }
});

test('checking an item offline starts both background sync paths after the local write commits', async () => {
    const { app, context } = await modelHarness();
    const saved = deferred();
    const registered = [];
    const messages = [];
    const store = app._crud.storage;
    const setMetadata = store.setMetadata;
    store.setMetadata = async (...args) => { await saved.promise; await setMetadata(...args); };
    context.window.OfflineCRUD = OfflineCRUD;
    context.navigator.serviceWorker = {
        controller: { postMessage(message) { messages.push(message.type); } },
        ready: Promise.resolve({ sync: { async register(tag) {
            const record = await store.getMetadata('offline_crud');
            registered.push([tag, record.operations[0]?.values.completed]);
        } } })
    };
    const tap = app.toggleItem(7);
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(registered, []);
    assert.deepEqual(messages, []);
    saved.resolve();
    await tap;
    assert.deepEqual(registered, [['koffan-outbox', true]]);
    assert.deepEqual(messages, ['RETRY_OFFLINE_SYNC']);
});

test('an online edit in a visible page skips the bounded worker retry', async () => {
    const { app, context } = await modelHarness();
    context.navigator.onLine = true;
    app.isOnline = true;
    app.fullRefresh = async () => {};
    const messages = [];
    context.navigator.serviceWorker = { controller: { postMessage(message) { messages.push(message.type); } } };

    await app.toggleItem(7);

    assert.equal(app._crud.pendingCount, 1);
    assert.deepEqual(messages, []);
});

test('shopping UI completion, editing, moving, quantity and deletion use durable offline mutations', async () => {
    const { app } = await modelHarness();
    await app.toggleItem(7);
    assert.equal(app.crudFind('item', 7).completed, true);
    app.editingItem = { id: 7 };
    app.editItemName = ' Oat milk ';
    app.editItemDescription = ' Unsweetened ';
    app.editItemQuantity = 3;
    await app.submitEditItem();
    assert.equal(app.crudFind('item', 7).name, 'Oat milk');
    assert.equal(app.crudFind('item', 7).description, 'Unsweetened');
    assert.equal(app.editingItem, null);
    await app.moveItemDesktop(7, 2, 3);
    assert.equal(app.crudFind('item', 7).section_id, 3);
    app.mobileActionItem = { id: 7, quantity: 3 };
    await app.adjustQuantity(1);
    assert.equal(app.crudFind('item', 7).quantity, 4);
    await app.toggleUncertainFetch(7);
    assert.equal(app.crudFind('item', 7).uncertain, true);
    await app.deleteItemDirect(7);
    assert.equal(app.crudFind('item', 7), undefined);
    assert.equal(app._crud.pendingCount, 6);
});

test('the history plus adds to the remembered section without submitting the visible form', async () => {
    const { app } = await modelHarness();
    const select = { value: '2', options: [{ value: '2' }, { value: '3' }] };
    app.$refs = { desktopSectionSelect: select };
    app.searchQuery = 'pea';
    const suggestion = { name: 'Pears', last_section_id: 3, last_section_name: 'Other' };

    await Promise.all([app.addHistorySuggestion(suggestion), app.addHistorySuggestion(suggestion)]);

    const matches = app.crudState().items.filter(item => item.name === 'Pears');
    assert.equal(matches.length, 1);
    assert.equal(matches[0].section_id, 3);
    assert.equal(matches[0].description, '');
    assert.equal(matches[0].quantity, 0);
    assert.equal(app._crud.pendingCount, 1);
    assert.equal(app.searchQuery, 'pea');
    assert.equal(select.value, '2');
    assert.equal(app.addingHistorySuggestion, false);
});

test('the mobile add button preserves the product name for submission', async () => {
    const { app, context } = await modelHarness();
    const mobileForm = { name: 'Pears', section_id: '3', quantity: '2' };
    const nameInput = {
        get value() { return mobileForm.name; },
        set value(value) { mobileForm.name = value; },
        dispatchEvent() {}
    };
    const events = new Map();
    context.document.addEventListener = (name, callback) => events.set(name, callback);
    context.document.querySelectorAll = () => [nameInput];
    context.requestAnimationFrame = callback => callback();
    context.Event = class {};
    context.FormData = class { constructor(form) { return Object.entries(form); } };
    const template = fs.readFileSync(require.resolve('../templates/list.html'), 'utf8');
    const start = template.indexOf('// Clear product name input in the add bar');
    const end = template.indexOf('</script>', start);
    vm.runInContext(template.slice(start, end), context);

    // Both buttons share a positioned ancestor containing the search input.
    const wrapper = { querySelector: () => ({}) };
    const target = clear => ({
        closest(selector) {
            if (selector === '[data-search-clear]') return clear ? this : null;
            if (selector === 'button') return this;
            return selector === '.relative' ? wrapper : null;
        },
        getAttribute: () => clear ? 'clearSearch()' : ''
    });
    events.get('click')({ target: target(false) });
    assert.equal(mobileForm.name, 'Pears');

    app.searchQuery = 'Pears';
    app.clearSearch = () => { app.searchQuery = ''; };
    app._resetMobileAddForm = () => {};
    await app.submitAddItemFormMobile(mobileForm);
    const item = app.crudState().items.find(item => item.name === 'Pears');
    assert.deepEqual([item.section_id, item.description, item.quantity], [3, '', 2]);
    assert.equal(app.searchQuery, '');

    events.get('click')({ target: target(true) });
    assert.equal(mobileForm.name, '');
});

test('a failed mobile add keeps the search and form open for correction', async () => {
    const { app, context } = await modelHarness();
    context.FormData = class { constructor(form) { return Object.entries(form); } };
    app.searchQuery = 'Pears';
    app.clearSearch = () => assert.fail('Search was cleared before the save succeeded');
    app._resetMobileAddForm = () => assert.fail('Form was reset before the save succeeded');
    await assert.rejects(app.submitAddItemFormMobile({name: 'Pears', section_id: '99'}), /destination section/);
    assert.equal(app.searchQuery, 'Pears');
    assert.equal(app._crud.pendingCount, 0);
});

test('both quick-add forms save directly to a list without sections, including an offline list', async () => {
    const { app, context } = await modelHarness();
    const list = await app.crudMutate('list', 'create', undefined, {name: 'Course du soir'});
    context.location.pathname = '/offline/list';
    context.location.search = '?list_id=' + list.entity_id;
    context.FormData = class { constructor(form) { return Object.entries(form); } };
    app._resetDesktopAddForm = app._resetMobileAddForm = () => {};
    app.clearSearch = () => { app.searchQuery = ''; };
    app.searchQuery = 'Lait';
    await app.submitAddItemForm({name: 'Lait', description: 'Entier', quantity: '2'});
    assert.equal(app.searchQuery, '');
    app.searchQuery = 'Riz';
    await app.submitAddItemFormMobile({name: 'Riz', quantity: '1'});
    const group = app.crudState().sections.find(s => s.list_id === list.entity_id);
    assert.equal(group.name, 'Course du soir');
    assert.equal(group.is_temporary, true);
    const items = app.crudState().items.filter(item => item.section_id === group.id);
    assert.deepEqual(items.map(item => [item.name, item.description, item.quantity]), [['Lait', 'Entier', 2], ['Riz', '', 1]]);
    await app.toggleItem(items[0].id);
    await app.crudAddItem(undefined, 'Lait');
    assert.equal(app.crudFind('item', items[0].id).completed, false);
    assert.equal(app.crudState().items.filter(i => i.section_id === group.id).length, 2);
});

test('history leaves section setup optional and the temporary group stays out of real section order', async () => {
    const { app, context } = await modelHarness();
    const list = await app.crudMutate('list', 'create', undefined, {name: 'Weekend'});
    context.location.pathname = '/lists/' + list.entity_id;
    app.$refs = {};
    app.isOnline = true;
    app.historySectionMode = 'auto_create_section';
    await app.addHistorySuggestion({name: 'Pommes', last_section_name: 'Fruits'});
    const localSections = () => app.crudState().sections.filter(s => s.list_id === list.entity_id);
    assert.deepEqual(localSections().map(s => s.is_temporary), [true]);
    const real = await app.crudMutate('section', 'create', undefined, {name: 'Weekend', list_id: list.entity_id});
    const other = await app.crudMutate('section', 'create', undefined, {name: 'Fruits', list_id: list.entity_id});
    await app.crudReorderSections([other.entity_id, real.entity_id]);
    assert.equal(app.crudFind('section', other.entity_id).sort_order, 0);
    assert.equal(await app.resolveHistorySection({last_section_name: 'Weekend'}), real.entity_id);
    await app.crudAddItem(real.entity_id, 'Poires');
    assert.equal(app.crudState().items.find(i => i.name === 'Poires').section_id, real.entity_id);
});

test('mobile deletion closes the action sheet and the toast restores the same product offline', async () => {
    const { app, context } = await modelHarness();
    await app.crudMutate('item', 'update', 7, { name: 'Milk & cream', completed: true, description: 'Whole milk' });
    const item = app.crudFind('item', 7);
    const notifications = [];
    context.window.OfflineView = require('../static/offline-view.js');
    context.window.Toast = { show: (message, type, duration, action) => notifications.push({ message, type, duration, action }) };
    context.t = (key, values) => values ? key + ': ' + values.name : key;
    context.confirm = () => { throw Error('Deleting one product must not prompt for confirmation'); };

    app.mobileActionItem = item;
    await app.deleteItem();
    assert.equal(app.mobileActionItem, null);
    assert.equal(app.crudFind('item', 7), undefined);
    assert.equal(notifications.length, 1);
    const toast = notifications[0];
    assert.equal(toast.message, 'items.deleted: Milk &amp; cream');
    assert.equal(toast.action.label, 'common.cancel');
    assert.ok(toast.duration > 0 && toast.duration <= 3000);

    await toast.action.onClick();
    assert.deepEqual(app.crudFind('item', 7), item);
    assert.equal(app._crud.pendingCount, 1, 'undo preserves the existing edit and removes only the deletion');
});

test('new temporary list, section and item remain editable before synchronization', async () => {
    const { app } = await modelHarness();
    const list = await app.crudMutate('list', 'create', undefined, { name: 'Weekend' });
    const section = await app.crudMutate('section', 'create', undefined, { list_id: list.entity_id, name: 'Produce' });
    await app.crudAddItem(section.entity_id, 'Apples');
    const item = app.crudState().items.find(value => value.name === 'Apples');
    assert.ok(list.entity_id < 0 && section.entity_id < 0 && item.id < 0);
    await app.toggleItem(item.id);
    await app.crudUpdateSection(section.entity_id, 'Fruit');
    await app.crudUpdateList(list.entity_id, 'Weekend shopping', '🍎');
    assert.equal(app.crudFind('item', item.id).completed, true);
    assert.equal(app.crudFind('section', section.entity_id).name, 'Fruit');
    assert.equal(app.crudFind('list', list.entity_id).icon, '🍎');
});

test('a realtime event during a snapshot refresh triggers another refresh instead of being lost', async () => {
    const { app, context } = harness();
    context.navigator.onLine = true;
    app._crudReady = true;
    const first = deferred();
    let refreshes = 0;
    app._crud = { pendingCount: 0, async sync() { if (++refreshes === 1) await first.promise; } };
    const refreshing = app.fullRefresh();
    app.handleMessage(JSON.stringify({ type: 'item_toggled', data: { id: 7, section_id: 2, completed: true } }));
    first.resolve();
    await refreshing;
    // A follow-up may be launched in the completion callback rather than awaited
    // by the first caller, but it must start without needing another user action.
    await Promise.resolve();
    await Promise.resolve();
    assert.ok(refreshes >= 2, 'a snapshot requested before the event cannot satisfy the event');
});

test('returning online resumes the socket paused by offline mode', async () => {
    const { app, context } = harness();
    context.window.offlineStorage = { async init() {}, async getQueuedActions() { return []; } };
    context.window.OfflineCRUD = class {
        pendingCount = 0;
        async init() {}
        async seed() {}
    };
    app.fullRefresh = async () => {};
    let socketRunning = true;
    app._realtime = {
        pause() { socketRunning = false; },
        reconnect() { socketRunning = true; },
        start() { socketRunning = true; }
    };
    app.connect = () => { socketRunning = true; };
    await app.initCRUD();
    app._crudOffline();
    assert.equal(socketRunning, false);
    context.navigator.onLine = true;
    app._crudOnline();
    assert.equal(socketRunning, true, 'data refresh alone does not resume a paused realtime connection');
});

function realtimeHarness(page) {
    const { context, timers } = harness();
    const app = context.window[page]();
    context.window.YuzuRealtime = class {
        constructor(options) { this.options = options; }
        start() { this.running = true; }
        pause() { this.running = false; this.connected = false; }
    };
    context.navigator.onLine = true;
    app._crudReady = true;
    app.renderCRUD = () => {};
    return { app, context, timers };
}

for (const page of ['homePage', 'shoppingList']) {
    test(`${page} refreshes over HTTP until the socket connects and responds to pushed changes`, async () => {
        const { app, timers } = realtimeHarness(page);
        let refreshes = 0;
        app._crud = { pendingCount: 0, async sync() { refreshes++; } };
        app.initWebSocket();

        async function runRetry() {
            const [id, timer] = [...timers.entries()][0];
            assert.equal(timer.delay, 5000);
            timers.delete(id);
            timer.callback();
            await app._crudRefresh;
        }

        await runRetry();
        await runRetry();
        assert.equal(refreshes, 2, 'a socket that never opens still gets periodic synchronization');

        app._realtime.connected = true;
        await app._realtime.options.onConnected();
        await runRetry();
        assert.equal(refreshes, 3, 'a healthy socket catches up once and stops polling');

        app._realtime.options.onMessage('{"type":"offline_sync"}');
        await app._crudRefresh;
        assert.equal(refreshes, 4);
        assert.equal(timers.size, 0);

        app._realtime.connected = false;
        app._realtime.options.onDisconnected();
        await runRetry();
        assert.equal(refreshes, 5, 'polling resumes after a working socket disconnects');
        app.destroyCRUD();
        assert.equal(timers.size, 0);
    });
}

test('a failed snapshot is retried even when the socket stays connected and there are no pending edits', async () => {
    const { app, timers } = realtimeHarness('shoppingList');
    let attempts = 0;
    app._crud = { pendingCount: 0, async sync() { if (++attempts === 1) throw Error('temporary outage'); } };
    app.initWebSocket();
    app._realtime.connected = true;
    await app._realtime.options.onConnected();
    const [id, timer] = [...timers.entries()][0];
    timers.delete(id);
    timer.callback();
    await app._crudRefresh;
    assert.equal(attempts, 2);
    assert.equal(app.isOnline, true);
    assert.equal(timers.size, 0);
});

test('the realtime connection and fallback pause in the background and catch up when the page returns', async () => {
    const { app, context, timers } = realtimeHarness('homePage');
    let refreshes = 0;
    const first = deferred();
    app._crud = { pendingCount: 0, async sync() { if (++refreshes === 1) await first.promise; } };
    app.initWebSocket();
    const refreshing = app.fullRefresh();

    app._crudPageHide();
    assert.equal(context.document.visibilityState, 'visible');
    assert.equal(await app.fullRefresh(), undefined, 'pagehide blocks refresh before visibility changes');
    context.document.visibilityState = 'hidden';
    app._crudVisibility();
    assert.equal(app._realtime.running, false);
    assert.equal(timers.size, 0);
    app._crudPageShow({ persisted: true });
    assert.equal(app._realtime.running, false, 'a page restored in the background stays paused');
    assert.equal(await app.fullRefresh(), undefined);

    context.document.visibilityState = 'visible';
    app._crudVisibility();
    assert.equal(app._realtime.running, true);
    first.resolve();
    await refreshing;
    await app._crudRefresh;
    assert.equal(refreshes, 2, 'a snapshot that predates the return cannot satisfy the catch-up');
});

test('a page that becomes hidden hands pending changes to the worker even when the browser reports online', () => {
    const { app, context } = realtimeHarness('shoppingList');
    const messages = [];
    context.navigator.serviceWorker = { controller: { postMessage(message) { messages.push(message.type); } } };
    app._crud = { pendingCount: 0 };
    app.initWebSocket();

    app.requestWorkerSyncRetry();
    assert.deepEqual(messages, []);

    app._crud.pendingCount = 1;
    context.document.visibilityState = 'hidden';
    app._crudVisibility();
    assert.deepEqual(messages, ['RETRY_OFFLINE_SYNC']);

    app._legacyMigrationBlocked = true;
    app.requestWorkerSyncRetry();
    assert.equal(messages.length, 1);
});

test('opening a shared list URL does not redirect using an older local snapshot', () => {
    const { app, context } = harness();
    app.renderCRUD = context.window.shoppingList().renderCRUD;
    app._crudReady = true;
    app._crud = { getState: () => ({ lists: [{ id: 1 }], sections: [], items: [] }) };
    context.location.pathname = '/lists/7';
    app.renderCRUD();
    assert.equal(context.location.href, '', 'the first server refresh must be allowed to discover list 7');
    app._crudSyncedOnce = true;
    app.renderCRUD();
    assert.equal(context.location.href, '/', 'a confirmed missing list may return to the overview');
});

test('offline list shell resolves the requested URL rather than stale document list metadata', () => {
    const { app, context } = harness();
    context.document.querySelector = () => ({ dataset: { listId: '1' } });
    context.location.pathname = '/lists/7';
    assert.equal(app.currentListId(), 7);
    context.location.pathname = '/offline/list';
    context.location.search = '?list_id=-9';
    assert.equal(app.currentListId(), -9);
    app._crud = { resolveID: (entity, id) => entity === 'list' && id === -9 ? 17 : id };
    assert.equal(app.currentListId(), 17, 'temporary list URLs follow persisted server ID aliases');
});

test('the move confirmation toast escapes list names because Toast renders HTML', async () => {
    const { app, context } = harness();
    const shown = [];
    context.window.OfflineView = require('../static/offline-view.js');
    context.window.Toast = { show: (message, type) => shown.push({ message, type }) };
    context.t = (key, params) => `${key}:${params.list}`;
    app.initCRUD = async () => {};
    app.crudState = () => ({ lists: [{ id: 2, name: '<img src=x onerror=alert(1)>' }], sections: [{ id: 5, list_id: 2 }], items: [] });
    let moved;
    app.crudMoveItem = async (id, sectionId) => { moved = [id, sectionId]; };
    await app.moveItemToList(9, 5);
    assert.deepEqual(moved, [9, 5]);
    assert.equal(shown.length, 1);
    assert.equal(shown[0].type, 'success');
    assert.ok(!shown[0].message.includes('<img'), shown[0].message);
    assert.ok(shown[0].message.includes('&lt;img src=x onerror=alert(1)&gt;'));
});

test('the mobile sheet closes and moves the open item to the chosen section of another list', async () => {
    const { app, context } = harness();
    context.window.OfflineView = require('../static/offline-view.js');
    context.window.Toast = { show() {} };
    app.initCRUD = async () => {};
    app.crudState = () => ({ lists: [{ id: 2, name: 'Lidl' }], sections: [{ id: 5, list_id: 2 }], items: [] });
    const moves = [];
    app.crudMoveItem = async (id, sectionId) => { moves.push([id, sectionId]); };
    app.mobileActionItem = null;
    await app.moveToListSection(5);
    assert.deepEqual(moves, [], 'nothing happens without an open item');
    app.mobileActionItem = { id: 9, section_id: 1 };
    await app.moveToListSection(5);
    assert.deepEqual(moves, [[9, 5]]);
    assert.equal(app.mobileActionItem, null);
});

test('list move menus follow the destinations: rows and the mobile sheet are refilled and hidden when empty', () => {
    const { app, context } = harness();
    context.window.OfflineView = require('../static/offline-view.js');
    const element = (dataset = {}) => {
        const hidden = new Set();
        const menu = { innerHTML: '' };
        return { dataset, menu, hidden, classList: { toggle: (name, on) => on ? hidden.add(name) : hidden.delete(name) }, querySelector: () => menu };
    };
    const row = element({ itemId: '7' });
    const sheet = element();
    const options = { innerHTML: '' };
    context.document.querySelectorAll = selector => selector === '.item-move-list' ? [row] : [];
    context.document.getElementById = id => id === 'mobile-move-list' ? sheet : id === 'mobile-move-list-options' ? options : null;
    const destinations = [{ id: 2, name: 'Lidl', icon: '🥬', sections: [{ id: 5, name: 'Dairy' }] }];
    app.refreshListMoveMenus(destinations);
    assert.ok(!row.hidden.has('hidden') && !sheet.hidden.has('hidden'));
    assert.ok(row.menu.innerHTML.includes('moveItemToList(7,5)'));
    assert.ok(options.innerHTML.includes('moveToListSection(5)'));
    app.refreshListMoveMenus([]);
    assert.ok(row.hidden.has('hidden') && sheet.hidden.has('hidden'));
    assert.equal(row.menu.innerHTML, '');
    assert.equal(options.innerHTML, '');
});

test('a completion-only render preserves its row and applies authoritative stats exactly once', () => {
    const { app, context } = harness();
    const item = { id: 7, section_id: 2, name: 'Milk', sort_order: 0, completed: true };
    const section = { id: 2, list_id: 1, name: 'Produce', sort_mode: 'manual', sort_order: 0 };
    app._crudReady = true;
    app._crud = { getState: () => ({ lists: [{ id: 1, show_completed: true }], sections: [section], items: [item] }) };
    app._crudRenderedItems = new Map([[7, { ...item, completed: false }]]);
    const row = { dataset: { itemId: '7' }, nextElementSibling: null };
    const target = done => ({
        firstElementChild: done ? null : row,
        classList: { contains: name => name === 'completed-items' && done },
        appendChild(child) { child.parentNode = this; this.firstElementChild = child; },
        insertBefore(child) { child.parentNode = this; this.firstElementChild = child; }
    });
    const active = target(false), bought = target(true);
    row.parentNode = active;
    const sectionElement = {
        dataset: { sectionId: '2', crudSignature: JSON.stringify(['Produce', 'manual', true]) },
        querySelector(selector) {
            return selector === '.active-items' ? active : selector === '.completed-items' ? bought : null;
        },
        querySelectorAll: selector => selector === '.active-items, .completed-items' ? [active, bought] : [row]
    };
    const container = { firstElementChild: sectionElement, querySelectorAll: () => [sectionElement] };
    const elements = { 'sections-list': container, 'section-2': sectionElement, 'item-7': row };
    context.document.querySelector = () => ({ dataset: { listId: '1' }, querySelector: () => null });
    context.document.getElementById = id => elements[id] || null;
    context.document.querySelectorAll = () => [];
    context.window.OfflineView = require('../static/offline-view.js');
    context.window.checkEmptyStates = () => {};
    let toggles = 0;
    let menuUpdates = 0;
    app.stats = { total: 1, completed: 0, percentage: 0 };
    app._applyOfflineToggle = () => { toggles++; app.stats.completed++; bought.appendChild(row); };
    app.updateSectionCounter = app.updateCompletedCount = app.updateCompletedVisibility = app.updateSectionSelects = () => {};
    app.refreshAllMoveMenus = () => { menuUpdates++; };
    app.$nextTick = callback => callback();
    app.initMobileSortable = () => {};
    app.renderCRUD = context.window.shoppingList().renderCRUD;
    app.renderCRUD();
    assert.equal(toggles, 1);
    assert.equal(row.parentNode, bought);
    assert.equal(app.stats.completed, 1);
    assert.equal(app.stats.total, 1);
    assert.equal(app.stats.percentage, 100);
    assert.equal(menuUpdates, 1, 'section changes also update existing item move destinations');
});

test('bulk completion and reordering publish only their final durable state', async () => {
    const { app } = await modelHarness();
    await app.crudAddItem(2, 'Bread');
    const notifications = [];
    app._crud.onChange = () => notifications.push(app.crudState());
    await app.toggleAllItems(2);
    assert.equal(notifications.length, 1);
    assert.ok(notifications[0].items.every(item => item.completed));
    notifications.length = 0;
    await app.crudMoveSection(3, 'up');
    assert.equal(notifications.length, 1);
    assert.equal(app.crudFind('section', 3).sort_order, 0);
    assert.equal(app.crudFind('section', 2).sort_order, 1);
});

function sectionDragHarness(app, context, ids) {
    const rows = new Map(ids.map(id => [id, { dataset: { manageSectionId: String(id) } }]));
    let displayed = ids.map(id => rows.get(id));
    let options;
    context.Sortable = class {
        constructor(_element, config) { options = config; }
        option(name, value) { options[name] = value; }
    };
    const container = {
        dataset: {},
        querySelectorAll: () => displayed,
        insertBefore(item, next) {
            displayed = displayed.filter(row => row !== item);
            displayed.splice(next ? displayed.indexOf(next) : displayed.length, 0, item);
        }
    };
    app.initManageSectionsSortable(container);
    const display = order => { displayed = order.map(id => rows.get(id)); };
    return {
        options, display,
        order: () => displayed.map(row => Number(row.dataset.manageSectionId)),
        drop(order, itemId, oldIndex, newIndex) {
            options.onStart();
            display(order);
            return options.onEnd({item: rows.get(itemId), oldDraggableIndex: oldIndex, newDraggableIndex: newIndex});
        }
    };
}

test('dragging a section keeps the dropped order visible while saving one offline batch', async () => {
    const { app, context } = await modelHarness();
    const extra = await app._crud.mutate({entity:'section', action:'create', values:{list_id:1, name:'Pantry'}});
    const third = extra.entity_id;
    const panel = sectionDragHarness(app, context, [2, 3, third]);
    assert.equal(panel.options.handle, '[data-section-drag-handle]');
    app.selectMode = true;
    assert.equal(panel.options.onMove(), false);
    app.selectMode = false;
    assert.equal(panel.options.onMove(), true);

    const notifications = [];
    app._crud.onChange = () => notifications.push(app.crudState());
    const writeStarted = deferred();
    const finishWrite = deferred();
    const write = app._crud.storage.setMetadata;
    app._crud.storage.setMetadata = async (...args) => {
        writeStarted.resolve();
        await finishWrite.promise;
        return write(...args);
    };
    const droppedOrder = [third, 2, 3];
    const drop = panel.drop(droppedOrder, third, 2, 0);
    await writeStarted.promise;
    try {
        assert.deepEqual(panel.order(), droppedOrder, 'the drop stays visible before storage completes');
        assert.equal(app._draggingManageSections, true, 'incoming renders must leave the panel alone while saving');
        assert.equal(panel.options.disabled, true);
        assert.equal(notifications.length, 0);
    } finally {
        finishWrite.resolve();
        await drop;
    }
    assert.deepEqual(panel.order(), droppedOrder);
    assert.deepEqual(droppedOrder.map(id => app.crudFind('section', id).sort_order), [0, 1, 2]);
    assert.equal(notifications.length, 1);
    assert.equal(panel.options.disabled, false);
    assert.equal(app._draggingManageSections, false);

    await app.crudReorderSections([third, 2, 99]);
    assert.equal(notifications.length, 1, 'a stale drag cannot reorder missing or foreign sections');
});

test('a failed section reorder restores the last saved order', async () => {
    const { app, context } = await modelHarness();
    const panel = sectionDragHarness(app, context, [2, 3]);
    app._crud.storage.setMetadata = async () => { throw Error('Storage write failed'); };

    await panel.drop([3, 2], 3, 1, 0);
    assert.deepEqual(panel.order(), [2, 3]);
    assert.deepEqual([2, 3].map(id => app.crudFind('section', id).sort_order), [0, 1]);
    assert.equal(panel.options.disabled, false);
});

test('legacy item creation ignores transport-only fields and clears only durable imports', async () => {
    const { app, context } = await modelHarness();
    const removed = [];
    context.window.offlineStorage = {
        getQueuedActions: async () => [{id:12,type:'create_item',method:'POST',url:'/items',body:'section_id=2&name=Legacy+bread&quantity=2&quick_add=true'}],
        clearAction: async id => removed.push(id)
    };
    await app.migrateLegacyCRUD();
    assert.equal(app.crudState().items.find(item => item.name === 'Legacy bread').quantity, 2);
    assert.deepEqual(removed, [12]);
    await app.migrateLegacyCRUD();
    assert.equal(app.crudState().items.filter(item => item.name === 'Legacy bread').length, 1);
});

test('an unsupported legacy action remains queued and does not leave the page hidden', async () => {
    const { app, context } = harness();
    context.window.offlineStorage = {async init() {},async getQueuedActions() {return [{id:12,type:'unknown_legacy_action'}];}};
    context.window.OfflineCRUD = class {
        pendingCount = 0;
        async init() {}
        async seed() {}
        getState() {return {lists:[],sections:[],items:[]};}
    };
    app.fullRefresh = async () => {};
    await app.initCRUD();
    assert.equal(app._crudReady, true);
    assert.equal(app._legacyMigrationBlocked, true);
    assert.equal(app.crudError, 'offline.sync_failed');
});

function earlyRenderHarness({ model = { pending: 0, snapshot_at: 1000 }, generatedAt = 2000 } = {}) {
    const h = harness();
    const drawn = [];
    const stored = new Map(model === null ? [] : [['koffan-offline-model', JSON.stringify(model)]]);
    h.context.localStorage = { getItem: key => stored.get(key) ?? null, setItem: (key, value) => stored.set(key, value) };
    h.context.window.OfflineCRUD = OfflineCRUD;
    h.context.window.offlineStorage = { init: () => new Promise(() => {}) };
    h.context.window.offlineBootstrap = { lists: [{ id: 1, name: 'Groceries' }], sections: [], items: [], generated_at: generatedAt };
    h.app.renderCRUD = state => drawn.push(state);
    h.app.initCRUD();
    return drawn;
}

test('a page snapshot at least as new as the stored model is drawn before the offline store opens', () => {
    const drawn = earlyRenderHarness();
    assert.equal(drawn.length, 1);
    assert.deepEqual(drawn[0].lists.map(list => list.name), ['Groceries']);
    assert.equal(earlyRenderHarness({ generatedAt: 1000 }).length, 1, 'the same snapshot as the stored model');
});

test('the page snapshot waits for the offline store when it may be outdated', () => {
    assert.equal(earlyRenderHarness({ model: null }).length, 0, 'unknown local state');
    assert.equal(earlyRenderHarness({ model: { pending: 2, snapshot_at: 1000 } }).length, 0, 'unsynced local changes');
    assert.equal(earlyRenderHarness({ generatedAt: 500 }).length, 0, 'an older copy, such as a cached offline page');
    assert.equal(earlyRenderHarness({ generatedAt: null }).length, 0, 'a page cached before snapshots carried their time');
});
