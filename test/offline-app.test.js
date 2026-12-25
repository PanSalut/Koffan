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

function harness() {
    const timers = new Map();
    let timerID = 0;
    const location = { pathname: '/lists/1', search: '', href: '', protocol: 'http:', host: 'localhost' };
    const window = {
        getNewItemPlacement: () => 'bottom',
        shoppingList: () => ({ init() {}, destroy() {}, request() {} }),
        homePage: () => ({}),
        Price: require('../static/price.js'),
        addEventListener() {}, removeEventListener() {}
    };
    const document = {
        visibilityState: 'visible', querySelector: () => null,
        addEventListener() {}, removeEventListener() {}
    };
    const context = vm.createContext({
        window, document, location, navigator: { onLine: false },
        URLSearchParams, console, confirm: () => true, t: key => key,
        setTimeout(callback, delay) { const id = ++timerID; timers.set(id, { callback, delay }); return id; },
        clearTimeout(id) { timers.delete(id); }
    });
    vm.runInContext(fs.readFileSync(require.resolve('../static/offline-app.js'), 'utf8'), context);
    const app = window.shoppingList();
    app.renderCRUD = () => {};
    return { app, context, timers };
}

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

test('showing prices is saved with the list, off by default', async () => {
    const { app } = await modelHarness();
    assert.ok(!app.crudFind('list', 1).show_prices);
    await app.toggleShowPrices();
    assert.equal(app.crudFind('list', 1).show_prices, true);
    await app.toggleShowPrices();
    assert.equal(app.crudFind('list', 1).show_prices, false);
});

test('prices can be added, edited, kept and removed', async () => {
    const { app } = await modelHarness();
    app.showPrices = true;
    await app.crudAddItem(2, 'Butter', '', 0, '2,49');
    const id = app.crudState().items.find(item => item.name === 'Butter').id;
    assert.equal(app.crudFind('item', id).price, 249);
    await app.crudMutate('item', 'update', id, { completed: true });
    await app.crudAddItem(2, 'Butter');
    assert.equal(app.crudFind('item', id).price, 249, 're-adding without a price keeps it');
    const edit = async price => {
        Object.assign(app, { editingItem: { id }, editItemName: 'Butter', editItemDescription: '', editItemQuantity: 0, editItemPrice: price });
        await app.submitEditItem();
        return app.crudFind('item', id).price;
    };
    assert.equal(await edit('3'), 300);
    assert.equal(await edit('abc'), 300, 'unreadable text changes nothing');
    app.showPrices = false;
    assert.equal(await edit(''), 300, 'an edit with prices turned off keeps the price');
    app.showPrices = true;
    assert.equal(await edit(''), 0);
});

test('re-adding a bought item takes a new positive quantity and keeps the old one otherwise', async () => {
    const { app } = await modelHarness();
    await app.crudMutate('item', 'update', 7, { completed: true });
    await app.crudAddItem(2, 'Milk', '', '4');
    assert.equal(app.crudFind('item', 7).completed, false);
    assert.equal(app.crudFind('item', 7).quantity, 4);

    await app.crudMutate('item', 'update', 7, { completed: true });
    await app.crudAddItem(2, 'Milk', '', '0');
    assert.equal(app.crudFind('item', 7).completed, false);
    assert.equal(app.crudFind('item', 7).quantity, 4, 'the add form sends 0 when no quantity was chosen');

    await app.crudMutate('item', 'update', 7, { completed: true });
    await app.crudAddItem(2, 'Milk');
    assert.equal(app.crudFind('item', 7).completed, false);
    assert.equal(app.crudFind('item', 7).quantity, 4, 'quick add sends no quantity');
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

test('a page being left starts no sync until it is shown again', async () => {
    const { app, context } = harness();
    context.navigator.onLine = true;
    app._crudReady = true;
    let syncs = 0;
    app._crud = { pendingCount: 0, async sync() { syncs++; } };
    app._pageHidden = true;
    await app.fullRefresh();
    assert.equal(syncs, 0, 'a frozen page could keep holding the offline store lock');
    app._pageHidden = false;
    await app.fullRefresh();
    assert.equal(syncs, 1);
});

function homeLifecycle({ online = true } = {}) {
    const { context } = harness();
    context.navigator.onLine = online;
    const handlers = { window: {}, document: {} };
    context.window.addEventListener = (type, handler) => { handlers.window[type] = handler; };
    context.document.addEventListener = (type, handler) => { handlers.document[type] = handler; };
    const calls = [];
    context.window.KoffanRealtime = class {
        start() { calls.push('start'); }
        pause() { calls.push('pause'); }
        reconnect() { calls.push('reconnect'); }
    };
    context.KoffanRealtime = context.window.KoffanRealtime;
    const home = context.window.homePage();
    home.initCRUD = async () => {};
    home.fullRefresh = () => calls.push('refresh');
    return { home, handlers, calls, context };
}

test('the home page pauses its socket on pagehide and catches up only when restored', async () => {
    const { home, handlers, calls } = homeLifecycle();
    await home.init();
    handlers.window.pageshow();
    assert.deepEqual(calls, ['start'], 'the first pageshow after load changes nothing');
    handlers.window.pagehide();
    assert.equal(home._pageHidden, true);
    handlers.window.pageshow();
    assert.deepEqual(calls, ['start', 'pause', 'reconnect', 'refresh']);
    assert.equal(home._pageHidden, false);
});

test('the home page resumes when it becomes visible again without a pageshow', async () => {
    const { home, handlers, calls, context } = homeLifecycle();
    await home.init();
    handlers.window.pagehide();
    context.document.hidden = true;
    handlers.document.visibilitychange();
    context.document.hidden = false;
    handlers.document.visibilitychange();
    assert.equal(home._pageHidden, false, 'sync must not stay disabled on a live page');
    assert.deepEqual(calls, ['start', 'pause', 'pause', 'reconnect', 'refresh']);
});

test('restoring the home page while offline does not restart the paused socket', async () => {
    const { home, handlers, calls } = homeLifecycle({ online: false });
    await home.init();
    handlers.window.pagehide();
    handlers.window.pageshow();
    assert.deepEqual(calls, ['start', 'pause', 'refresh'], 'fullRefresh itself returns while offline');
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

test('new items follow the current placement, including consecutive offline adds', async () => {
    const { app, context } = await modelHarness();
    await app.crudAddItem(2, 'Bread');
    context.window.getNewItemPlacement = () => 'top';
    await app.crudAddItem(2, 'Tea');
    await app.crudAddItem(2, 'Coffee');
    const names = app.crudState().items.sort((a, b) => a.sort_order - b.sort_order).map(item => item.name);
    assert.deepEqual(names, ['Coffee', 'Tea', 'Milk', 'Bread']);
});

test('a drop within a section queues one update anchored to the post-drop DOM neighbour', async () => {
    const { app, context } = await modelHarness();
    const bread = await app.crudMutate('item', 'create', undefined, { name: 'Bread', section_id: 2 });
    for (const [ids, place] of [
        [[7, bread.entity_id], { before: bread.entity_id }],
        [[bread.entity_id, 7], { after: bread.entity_id }],
        [[7], { last: true }]
    ]) {
        const children = [{ dataset: {} }, ...ids.map(id => ({ dataset: { itemId: String(id) } }))];
        context.document.getElementById = () => ({ querySelector: () => ({ children }) });
        const count = app._crud.pendingCount;
        await app.syncItemPosition('7', '2', ids.indexOf(7) + 1);
        const queued = app._crud.getPendingOperations().slice(count);
        assert.equal(queued.length, 1);
        assert.deepEqual(queued[0], { id: queued[0].id, entity: 'item', action: 'update', entity_id: 7, values: { section_id: 2 }, place });
    }
});

test('moving an item queues one placement using the sorted destination rows excluding itself', async () => {
    const { app } = await modelHarness();
    const tea = await app.crudMutate('item', 'create', undefined, { name: 'Tea', section_id: 3 });
    const rice = await app.crudMutate('item', 'create', undefined, { name: 'Rice', section_id: 3 });
    await app.crudMutate('item', 'update', tea.entity_id, { sort_order: 9 });
    for (const [position, place] of [
        [1, { after: rice.entity_id }],
        [0, { before: rice.entity_id }],
        [1, { after: rice.entity_id }],
        [undefined, { last: true }]
    ]) {
        const count = app._crud.pendingCount;
        await app.crudMoveItem('7', '3', position);
        const queued = app._crud.getPendingOperations().slice(count);
        assert.equal(queued.length, 1);
        assert.deepEqual(queued[0], { id: queued[0].id, entity: 'item', action: 'update', entity_id: 7, values: { section_id: 3 }, place });
    }
});

test('cross-section drops use active DOM neighbours or fall back to active destination items', async () => {
    for (const [domIDs, expectedAnchor] of [
        [[8, 10, 9], 8], // Bread, Eggs, Tea after the drop.
        [[8, 9], 8],     // Destination exists but the dragged row is absent.
        [null, 8],       // No destination container.
        [[9, 10, 8], 9]  // The rendered order differs from manual order.
    ]) {
        const { app, context } = await modelHarness();
        await app._crud.seed({ ...app.crudState(), generated_at: 1, items: [
            { id: 7, section_id: 3, name: 'Milk', sort_order: 0, completed: true },
            { id: 8, section_id: 3, name: 'Bread', sort_order: 1, completed: false },
            { id: 9, section_id: 3, name: 'Tea', sort_order: 2, completed: false },
            { id: 10, section_id: 2, name: 'Eggs', sort_order: 0, completed: false }
        ] });
        context.document.getElementById = id => {
            assert.equal(id, 'section-3');
            return { querySelector(selector) {
                assert.equal(selector, '.active-items');
                return domIDs && { children: domIDs.map(id => ({ dataset: { itemId: String(id) } })) };
            } };
        };
        await app.moveItemToSection('10', '2', '3', 1);
        const queued = app._crud.getPendingOperations();
        assert.equal(queued.length, 1);
        assert.deepEqual(queued[0], { id: queued[0].id, entity: 'item', action: 'update',
            entity_id: 10, values: { section_id: 3 }, place: { after: expectedAnchor } });
    }
});

// --- Accidental taps (#123, #128, #172), first product (#66), printing (#116) ---

function withToasts(h) {
    const toasts = [];
    h.context.window.Toast = { show(message, type, duration, action) { toasts.push({ message, type, duration, action }); } };
    h.context.window.OfflineView = require('../static/offline-view.js');
    return toasts;
}

test('checking an item offers an undo that puts it back', async () => {
    const h = await modelHarness();
    const toasts = withToasts(h);
    await h.app.toggleItem(7);
    assert.equal(h.app.crudFind('item', 7).completed, true);
    assert.equal(toasts.length, 1);
    assert.equal(toasts[0].message, 'undo.checked');
    assert.equal(toasts[0].duration, 5000);
    assert.equal(toasts[0].action.label, 'undo.action');
    await toasts[0].action.run();
    assert.equal(h.app.crudFind('item', 7).completed, false);
    // Undo again changes nothing: the item already has its old state.
    const pending = h.app._crud.pendingCount;
    await toasts[0].action.run();
    assert.equal(h.app._crud.pendingCount, pending);
});

test('undo of an item deleted in the meantime does nothing', async () => {
    const h = await modelHarness();
    const toasts = withToasts(h);
    await h.app.toggleItem(7);
    await h.app.deleteItemDirect(7);
    await toasts[0].action.run();
    assert.equal(h.app.crudFind('item', 7), undefined);
});

test('checking a whole section asks first and can be undone', async () => {
    const h = await modelHarness();
    const toasts = withToasts(h);
    await h.app.crudAddItem(2, 'Bread');
    await h.app.crudMutate('item', 'update', 7, { completed: true });
    const asked = [];
    h.context.confirm = message => { asked.push(message); return false; };
    await h.app.toggleAllItems(2);
    assert.deepEqual(asked, ['confirm.check_all'], 'a declined question changes nothing');
    assert.equal(h.app.crudState().items.filter(item => item.section_id === 2 && item.completed).length, 1);
    assert.equal(toasts.length, 0);

    h.context.confirm = () => true;
    await h.app.toggleAllItems(2);
    assert.ok(h.app.crudState().items.filter(item => item.section_id === 2).every(item => item.completed));
    assert.equal(toasts[0].message, 'undo.checked_all');
    await toasts[0].action.run();
    // Only the item the section tap changed goes back; Milk was bought before.
    const states = Object.fromEntries(h.app.crudState().items.map(item => [item.name, item.completed]));
    assert.deepEqual(states, { Milk: true, Bread: false });
});

test('with "circle only" a tap on the item text does not check it', async () => {
    const h = await modelHarness();
    let circleOnly = true;
    h.context.window.getCheckboxOnly = () => circleOnly;
    await h.app.toggleItemFromText(7, 2);
    assert.equal(h.app.crudFind('item', 7).completed, false);
    await h.app.toggleItem(7);
    assert.equal(h.app.crudFind('item', 7).completed, true, 'the circle still works');
    circleOnly = false;
    await h.app.toggleItemFromText(7, 2);
    assert.equal(h.app.crudFind('item', 7).completed, false);
});

function quickAddForm(name) {
    return { values: { name }, resets: 0, reset() { this.resets++; } };
}

test('the first product of a list without sections creates a default section', async () => {
    const h = await modelHarness();
    h.context.FormData = class { constructor(form) { this.form = form; } get(key) { return this.form.values[key]; } };
    const list = await h.app.crudMutate('list', 'create', undefined, { name: 'Empty' });
    h.context.location.pathname = `/lists/${list.entity_id}`;
    const field = quickAddForm('  Apples ');
    await h.app.addFirstItem(field);
    const sections = h.app.crudState().sections.filter(section => section.list_id === list.entity_id);
    assert.deepEqual(sections.map(section => section.name), ['sections.default']);
    const items = h.app.crudState().items.filter(item => item.section_id === sections[0].id);
    assert.deepEqual(items.map(item => item.name), ['Apples']);
    assert.equal(field.resets, 1);

    // A second product goes to the same section, not to a new one.
    await h.app.addFirstItem(quickAddForm('Pears'));
    assert.equal(h.app.crudState().sections.filter(section => section.list_id === list.entity_id).length, 1);
    await h.app.addFirstItem(quickAddForm('   '));
    assert.equal(h.app.crudState().items.filter(item => item.section_id === sections[0].id).length, 2);
});

test('the first product of a list with sections goes to its first section', async () => {
    const h = await modelHarness();
    h.context.FormData = class { constructor(form) { this.form = form; } get(key) { return this.form.values[key]; } };
    await h.app.deleteItemDirect(7);
    await h.app.addFirstItem(quickAddForm('Tea'));
    assert.equal(h.app.crudState().items.find(item => item.name === 'Tea').section_id, 2);
    assert.equal(h.app.crudState().sections.length, 2);
});

test('the print sheet lists only what is left to buy, escaped and by section', async () => {
    const h = await modelHarness();
    withToasts(h);
    const sheet = { id: '', innerHTML: '' };
    let appended = 0;
    h.context.document.getElementById = id => (id === 'print-sheet' && appended ? sheet : null);
    h.context.document.createElement = () => sheet;
    h.context.document.body = { appendChild() { appended++; } };
    const classes = new Set();
    h.context.document.documentElement = { classList: { add: c => classes.add(c), remove: c => classes.delete(c) } };
    await h.app.crudAddItem(3, '<b>Soap</b>', 'Lavender', 2);
    await h.app.crudAddItem(2, 'Bananas');
    await h.app.crudMutate('item', 'update', 7, { completed: true });
    h.app.preparePrint();
    assert.equal(sheet.id, 'print-sheet');
    assert.ok(classes.has('print-sheet-ready'), 'print CSS shows only the sheet');
    assert.match(sheet.innerHTML, /<h1>🛒 Groceries<\/h1>/);
    assert.match(sheet.innerHTML, /print\.to_buy/);
    assert.doesNotMatch(sheet.innerHTML, /Milk/, 'bought items are not printed');
    assert.match(sheet.innerHTML, /&lt;b&gt;Soap&lt;\/b&gt;/);
    assert.match(sheet.innerHTML, /<span class="print-qty">2×<\/span>/);
    assert.match(sheet.innerHTML, /Lavender/);
    assert.ok(sheet.innerHTML.indexOf('Produce') < sheet.innerHTML.indexOf('Other'), 'sections keep their order');
    h.app.preparePrint();
    assert.equal(appended, 1, 'the sheet is reused');

    await h.app.crudBatch(h.app.crudState().items.filter(item => !item.completed).map(item => ({ entity: 'item', action: 'update', entity_id: item.id, values: { completed: true } })));
    h.app.preparePrint();
    assert.match(sheet.innerHTML, /print\.nothing/);

    // The print button builds the sheet itself, not only through "beforeprint".
    let printed = 0;
    h.context.window.print = () => { printed++; };
    sheet.innerHTML = '';
    h.app.printList();
    assert.equal(printed, 1);
    assert.match(sheet.innerHTML, /print\.nothing/);

    // Without loaded data the page prints as it is rather than a blank sheet.
    const saved = h.app._crud;
    h.app._crud = null;
    h.app.preparePrint();
    assert.ok(!classes.has('print-sheet-ready'));
    h.app._crud = saved;
});

test('a double submit on an empty list creates one default section', async () => {
    const h = await modelHarness();
    h.context.FormData = class { constructor(form) { this.form = form; } get(key) { return this.form.values[key]; } };
    const list = await h.app.crudMutate('list', 'create', undefined, { name: 'Empty' });
    h.context.location.pathname = `/lists/${list.entity_id}`;
    await Promise.all([h.app.addFirstItem(quickAddForm('Apples')), h.app.addFirstItem(quickAddForm('Apples'))]);
    const sections = h.app.crudState().sections.filter(section => section.list_id === list.entity_id);
    assert.equal(sections.length, 1);
    assert.equal(h.app.crudState().items.filter(item => item.section_id === sections[0].id).length, 1);
    // …and the field works again afterwards.
    await h.app.addFirstItem(quickAddForm('Pears'));
    assert.equal(h.app.crudState().items.filter(item => item.section_id === sections[0].id).length, 2);
});
