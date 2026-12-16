const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

function deferred() {
    let resolve;
    const promise = new Promise(done => { resolve = done; });
    return { promise, resolve };
}

function loadApp({ elements = {}, actions = [], sections = [], querySelector = () => null } = {}) {
    const timers = new Map();
    const listeners = new Map();
    let nextTimer = 0;
    let nextAction = Math.max(0, ...actions.map(action => action.id || 0));
    const queued = actions.map(action => ({ ...action }));
    const cleared = [];
    const document = {
        visibilityState: 'visible',
        addEventListener(event, callback) { listeners.set(event, callback); },
        removeEventListener() {},
        getElementById: id => elements[id] || null,
        querySelector,
        querySelectorAll: () => [],
        body: { addEventListener() {} }
    };
    const window = {
        addEventListener() {}, removeEventListener() {},
        location: { protocol: 'http:', host: 'localhost:3000', pathname: '/lists/1' },
        offlineStorage: {
            async getSections() { return sections; },
            async queueAction(action) {
                const id = ++nextAction;
                queued.push({ ...action, id });
                return id;
            },
            async getQueuedActions() { return queued.map(action => ({ ...action })); },
            async clearAction(id) {
                cleared.push(id);
                const index = queued.findIndex(action => action.id === id);
                if (index !== -1) queued.splice(index, 1);
            }
        }
    };
    const preferences = new Map();
    const context = vm.createContext({
        window, document, navigator: { onLine: true },
        localStorage: {
            getItem: key => preferences.get(key) ?? null,
            setItem: (key, value) => preferences.set(key, String(value)),
            removeItem: key => preferences.delete(key)
        },
        console: { log() {}, warn() {}, error() {} },
        setTimeout(callback, delay) { const id = ++nextTimer; timers.set(id, { callback, delay }); return id; },
        clearTimeout(id) { timers.delete(id); },
        URLSearchParams, AbortController,
        Alpine: { destroyTree() {} },
        t: key => key
    });
    vm.runInContext(fs.readFileSync(require.resolve('../static/app.js'), 'utf8'), context);
    const app = context.shoppingList();
    app.$nextTick = callback => callback();
    app.initMobileSortable = () => {};
    app._applyOfflineToggle = async () => {};
    return { app, queued, cleared, timers, context, listeners, preferences };
}

test('the fallback page stays paused when Firefox restores it in the background', async () => {
    const { app, context, listeners } = loadApp();
    let syncs = 0;
    app.processOfflineQueue = async () => { syncs++; };
    app.hasPendingChanges = () => true;
    context.window.YuzuRealtime = class {
        constructor(options) { this.options = options; }
        start() { this.enabled = true; }
        reconnect() { this.enabled = true; }
        pause() { this.enabled = false; this.options.onDisconnected(); }
    };
    app.initWebSocket();
    app._onPageHide();
    assert.equal(syncs, 0, 'pausing while still visible must not start a sync');
    await app.fullRefresh();
    assert.equal(syncs, 0);

    context.document.visibilityState = 'hidden';
    app._onPageShow();
    assert.equal(app._realtime.enabled, false);
    assert.equal(syncs, 0);

    context.document.visibilityState = 'visible';
    listeners.get('visibilitychange')();
    await app._fullRefreshPromise;
    assert.equal(app._realtime.enabled, true);
    assert.equal(syncs, 1);
});

function startupHarness() {
    const { context, preferences } = loadApp();
    preferences.set('lastOpenedListId', '7');
    const session = new Map();
    context.sessionStorage = {
        getItem: key => session.get(key),
        setItem: (key, value) => session.set(key, value),
        removeItem: key => session.delete(key)
    };
    const redirects = [];
    context.location = { replace: url => redirects.push(url) };
    context.window.shoppingList = context.shoppingList;
    context.window.homePage = () => ({});
    context.window.YuzuRealtime = class { start() {} };
    vm.runInContext(fs.readFileSync(require.resolve('../static/offline-app.js'), 'utf8'), context);

    async function openHome(ids = [7, 9], crud = {}) {
        const home = context.window.homePage();
        home.initCRUD = async () => {
            home._crud = crud;
            home._crudReady = true;
            home.renderCRUD({ lists: ids.map(id => ({ id, name: 'List ' + id })) });
        };
        await home.init();
        return home;
    }
    return { context, preferences, session, redirects, openHome };
}

test('startup opens the last list by default and respects a saved opt-out', async () => {
    const { context, preferences, redirects, openHome } = startupHarness();
    assert.equal(context.shoppingList().openLastList, true);
    await openHome();
    assert.deepEqual(redirects, ['/lists/7']);

    await openHome(); // The remembered list redirected back to the overview.
    assert.deepEqual(redirects, ['/lists/7']);

    preferences.set('openLastList', 'false');
    assert.equal(context.shoppingList().openLastList, false);
    await openHome();
    assert.deepEqual(redirects, ['/lists/7']);
});

test('one default wins over the last visit, can be replaced, and never traps the user on the list', async () => {
    const { redirects, openHome, session } = startupHarness();
    session.set('skipAutoOpenList', '1');
    const home = await openHome();
    home.toggleDefaultList(7);
    home.toggleDefaultList(9);
    assert.deepEqual(redirects, [], 'changing a preference leaves the current page open');
    assert.equal((await openHome()).defaultListId, 9);
    assert.deepEqual(redirects, ['/lists/9']);
    const returned = await openHome();
    assert.deepEqual(redirects, ['/lists/9'], 'the back-to-lists action bypasses auto-open once');
    returned.toggleDefaultList(9);
    assert.equal((await openHome()).defaultListId, null);
    assert.deepEqual(redirects, ['/lists/9', '/lists/7']);
});

test('a current page snapshot can launch the default without opening storage or starting a second sync', async () => {
    const { context, preferences, session, redirects, openHome } = startupHarness();
    session.set('skipAutoOpenList', '1');
    (await openHome()).toggleDefaultList(9);
    preferences.set('koffan-offline-model', JSON.stringify({pending: 0, snapshot_at: 20}));
    context.window.OfflineCRUD = require('../static/offline-crud.js');
    context.window.offlineBootstrap = {
        generated_at: 21, lists: [{id: 7}, {id: 9}], sections: [], items: []
    };
    const home = context.window.homePage();
    home.initWebSocket = () => assert.fail('the destination page should start the socket');
    context.window.offlineStorage.init = () => assert.fail('unnecessary database open');
    await home.init();
    assert.deepEqual(redirects, ['/lists/9']);
});

test('an early snapshot missing the default waits for local changes instead of opening the last list', async () => {
    const { context, session, redirects, openHome } = startupHarness();
    session.set('skipAutoOpenList', '1');
    const crud = {clientId: 'original', resolveID: (_, id) => id === -2 ? 9 : id};
    (await openHome([7, -2], crud)).toggleDefaultList(-2);
    const home = context.window.homePage();
    home.initCRUD = async () => {
        home.renderCRUD({lists: [{id: 7}]});
        assert.deepEqual(redirects, []);
        home._crud = crud;
        home._crudReady = true;
        home.renderCRUD({lists: [{id: 7}, {id: 9}]});
    };
    await home.init();
    assert.deepEqual(redirects, ['/lists/9']);
});

test('settings preserve all-lists mode and keep defaults separate by workspace and browser', async () => {
    const { context, redirects, openHome, session } = startupHarness();
    let owner = '1:2';
    context.document.querySelector = () => ({content: owner});
    session.set('skipAutoOpenList', '1');
    const home = await openHome();
    home.setStartupList('all');
    assert.equal((await openHome()).openLastList, false);
    home.setStartupList('9');
    owner = '1:3';
    assert.equal((await openHome()).defaultListId, null);
    assert.equal((await startupHarness().openHome()).defaultListId, null);
    owner = '1:2';
    session.clear();
    await openHome();
    assert.deepEqual(redirects, ['/lists/7', '/lists/9']);
    (await openHome()).setStartupList('last');
    await openHome();
    assert.deepEqual(redirects, ['/lists/7', '/lists/9', '/lists/7']);
});

test('a removed default falls back to a valid last list and does not reopen if its ID reappears', async () => {
    const { redirects, openHome, session } = startupHarness();
    session.set('skipAutoOpenList', '1');
    (await openHome()).setStartupList('9');
    const missing = await openHome([7]);
    assert.equal(missing.defaultListId, null);
    assert.deepEqual(redirects, ['/lists/7']);
    session.clear();
    await openHome([]);
    assert.deepEqual(redirects, ['/lists/7']);
    await openHome();
    assert.deepEqual(redirects, ['/lists/7', '/lists/7']);
});

test('a default created offline follows its server ID and never uses a recycled temporary ID', async () => {
    const { redirects, openHome, session } = startupHarness();
    const crud = {clientId: 'original', resolveID: (_, id) => id};
    session.set('skipAutoOpenList', '1');
    (await openHome([7, -2], crud)).toggleDefaultList(-2);
    await openHome([7, -2], crud);
    session.clear();
    crud.resolveID = (_, id) => id === -2 ? 10 : id;
    await openHome([7, 10], crud);
    session.clear();
    const synced = await openHome([7, 10, -2], {clientId: 'new'});
    assert.equal(synced.defaultListId, 10);
    assert.deepEqual(redirects, ['/offline/list?list_id=-2', '/lists/10', '/lists/10']);
    synced.setStartupList('-2');
    session.clear();
    await openHome([7, -2], crud);
    assert.equal(redirects.at(-1), '/lists/7');
});

test('history suggestions show only current results and remove an entry without a confirmation', async () => {
    const { app, context, timers } = loadApp();
    const stale = deferred();
    const suggestion = { id: 71, name: 'Milk chocolate' };
    const requests = [];
    context.fetch = async (path, options) => {
        requests.push([path, options?.method]);
        if (options?.method === 'DELETE') return { ok: true };
        if (path.includes('q=mi&')) return stale.promise;
        return { ok: true, json: async () => [suggestion, { id: 72, name: 'Mílk' }] };
    };
    context.confirm = () => assert.fail('the history section removes suggestions directly');
    let removedName;
    context.window.offlineStorage.removeSuggestion = async name => { removedName = name; };
    app.cacheSuggestions = () => {};
    app._currentProductNames.add('milk');

    app.searchQuery = 'mi';
    app.fetchSuggestions('mi', 'history');
    const first = [...timers.values()].at(-1).callback();
    app.searchQuery = 'milk';
    app.fetchSuggestions('milk', 'history');
    await [...timers.values()].at(-1).callback();
    stale.resolve({ ok: true, json: async () => [{ id: 73, name: 'Mint' }] });
    await first;
    assert.deepEqual(Array.from(app.historySuggestions), [suggestion]);

    await app.deleteHistoryItem(suggestion, { confirmDeletion: false });
    assert.deepEqual(requests.at(-1), ['/api/history/71', 'DELETE']);
    assert.equal(removedName, suggestion.name);
    assert.equal(app.historySuggestions.length, 0);
    assert.equal(app.searchQuery, 'milk');
});

test('history fetches another page when products in the list exhaust the first page', async () => {
    const { app, context, timers } = loadApp();
    const first = Array.from({ length: 100 }, (_, id) => ({ id: id + 1, name: `milk ${id}` }));
    const later = { id: 101, name: 'whole milk' };
    app._currentProductNames = new Set(first.map(item => item.name));
    const offsets = [];
    context.fetch = async path => {
        const offset = Number(new URL(path, 'http://localhost').searchParams.get('offset'));
        offsets.push(offset);
        return { ok: true, json: async () => offset === 0 ? first : [later] };
    };

    app.searchQuery = 'milk';
    app.fetchSuggestions('milk', 'history');
    await [...timers.values()].at(-1).callback();

    assert.deepEqual(offsets, [0, 100]);
    assert.deepEqual(Array.from(app.historySuggestions), [later]);
});

test('batch deletion removes suggestions immediately and keeps selections made during the request', async () => {
    const { app, context } = loadApp();
    const removed = { id: 71, name: 'Milk' };
    const retained = { id: 72, name: 'Milk chocolate' };
    app.historyItems = [removed, retained];
    app.selectedHistoryIds = [71];
    app.suggestions = [removed, retained];
    app.showSuggestions = true;
    app.suggestionSource = 'history';
    app.suggestionQuery = app.searchQuery = 'milk';
    const response = deferred();
    context.confirm = () => true;
    context.fetch = (_, options) => {
        assert.equal(options.body, 'ids=71');
        return response.promise;
    };
    context.window.Toast = { show() {} };
    const removedFromCache = [];
    context.window.offlineStorage.removeSuggestion = async name => removedFromCache.push(name);
    app.cacheSuggestions = () => {};

    const deletion = app.deleteSelectedHistory();
    app.selectedHistoryIds.push(72);
    response.resolve({ ok: true, json: async () => ({ deleted: 1 }) });
    await deletion;

    assert.deepEqual(Array.from(app.historySuggestions), [retained]);
    assert.deepEqual(Array.from(app.selectedHistoryIds), [72]);
    assert.deepEqual(removedFromCache, ['Milk']);
});

test('exact product matches use product names instead of result IDs', () => {
    const { app } = loadApp();
    app._currentProductNames = new Set(['12 packs', 'creme']);
    app.searchResults = ['12'];
    app.searchQuery = '12';
    assert.equal(app.isSearchActive, true);
    assert.equal(app.hasExactItemMatch(app.searchQuery), false);
    assert.equal(app.hasExactItemMatch(' Crème '), true);
    app.clearSearch();
    assert.equal(app.isSearchActive, false);
});

test('section selects refresh while another field in the add form is focused', () => {
    const note = {};
    const { app, context } = loadApp({ elements: { 'add-item-form': { contains: el => el === note } } });
    const select = {
        value: '3',
        options: [{ value: 3, textContent: 'Old name' }],
        set innerHTML(_) { this.options = []; this.value = ''; },
        appendChild(option) { this.options.push(option); }
    };
    context.document.activeElement = note;
    context.document.createElement = () => ({});
    context.document.querySelectorAll = () => [select];
    app.updateSectionSelects([{ id: 2, name: 'Other' }, { id: 3, name: 'New name' }]);
    assert.equal(select.value, '3');
    assert.equal(select.options[1].textContent, 'New name');
});

test('the history edit action fills both add forms after the row is detached', async () => {
    const { app: baseApp, context } = loadApp();
    context.window.shoppingList = () => baseApp;
    context.window.homePage = () => ({});
    context.location = context.window.location;
    vm.runInContext(fs.readFileSync(require.resolve('../static/offline-app.js'), 'utf8'), context);
    const app = context.window.shoppingList();
    app.crudState = () => ({
        sections: [
            { id: 2, list_id: 1, name: 'Pantry' },
            { id: 3, list_id: 1, name: 'Dairy' },
            { id: 9, list_id: 2, name: 'Dairy' }
        ]
    });
    app.crudMutate = () => assert.fail('selecting a suggestion only fills the form');
    const options = [{ value: '2' }, { value: '3' }];
    const desktop = { value: '2', options };
    const mobile = { value: '2', options };
    context.MutationObserver = class {};
    context.window.Element = class {};
    context.document.createElement = () => ({});
    context.queueMicrotask = () => {};
    vm.runInContext(fs.readFileSync(require.resolve('../static/alpine.min.js'), 'utf8'), context);
    const alpine = context.window.Alpine;
    const root = { _x_refs: { desktopSectionSelect: desktop, mobileQuickAddSectionSelect: mobile } };
    const button = { parentNode: root };
    alpine.addScopeToNode(root, app);
    app.initCRUD = async () => { button.parentNode = null; };
    app.searchQuery = 'mi';
    app.suggestions = [{ id: 71, name: 'Milk', last_section_id: 9, last_section_name: 'Dairy' }];

    const click = alpine.evaluateLater(button, 'selectHistorySuggestion(suggestion)');
    await new Promise(resolve => click(resolve, { scope: { suggestion: app.suggestions[0] } }));

    assert.equal(app.searchQuery, 'Milk');
    assert.equal(desktop.value, '3');
    assert.equal(mobile.value, '3');
    assert.equal(app.suggestions.length, 0);
});

test('removing the only matched product hides its section until the search is cleared', () => {
    const rows = new Map();
    for (const [id, name] of [[7, 'Milk'], [8, 'Bread']]) {
        rows.set(id, {
            dataset: { itemId: String(id) },
            querySelector: () => ({ textContent: name }),
            remove: () => rows.delete(id)
        });
    }
    const section = { id: 2, list_id: 1, name: 'Pantry', sort_mode: 'manual' };
    const sectionElement = {
        dataset: { sectionId: '2', crudSignature: JSON.stringify(['Pantry', 'manual', true]) },
        querySelector: () => null,
        querySelectorAll: selector => selector === '.active-items, .completed-items' ? [] : [...rows.values()]
    };
    const { app: baseApp, context } = loadApp({
        elements: {
            'section-2': sectionElement,
            'sections-list': { firstElementChild: sectionElement, querySelectorAll: () => [sectionElement] }
        },
        querySelector: selector => selector === '[data-list-id]' ? { dataset: { listId: '1' }, querySelector: () => null } : null
    });
    context.window.shoppingList = () => baseApp;
    context.window.homePage = () => ({});
    context.window.OfflineView = require('../static/offline-view.js');
    context.window.checkEmptyStates = () => {};
    context.location = context.window.location;
    context.document.querySelectorAll = selector => selector === '[data-item-id]' ? [...rows.values()] : [];
    vm.runInContext(fs.readFileSync(require.resolve('../static/offline-app.js'), 'utf8'), context);
    const app = context.window.shoppingList();
    app.updateSectionCounter = app.updateCompletedCount = app.updateCompletedVisibility = () => {};

    app.searchQuery = 'Milk';
    app.performSearch(app.searchQuery);
    assert.equal(app.searchResults.length, 1);
    assert.equal(app.isSectionVisible(2), true);

    app.renderCRUD({
        lists: [{ id: 1, show_completed: true }], sections: [section],
        items: [{ id: 8, section_id: 2, name: 'Bread', completed: false }]
    });
    assert.equal(app.searchQuery, 'Milk');
    assert.equal(app.searchResults.length, 0);
    assert.equal(app.isSectionVisible(2), false);
    assert.equal(rows.has(8), true);

    app.clearSearch();
    assert.equal(app.isSectionVisible(2), true);
});

test('pull to refresh respects the scroll position of the mobile list and ignores its controls', () => {
    const list = { scrollTop: 40 };
    const classes = new Set();
    const spinner = {
        style: {},
        querySelector: () => ({ style: {} }),
        classList: { add: name => classes.add(name), remove: name => classes.delete(name) }
    };
    const { context, listeners } = loadApp({
        elements: { 'pull-to-refresh': spinner },
        querySelector: selector => selector === '.shopping-list-content' ? list : null
    });
    context.window.scrollY = 0;
    const pull = (fromControls = false) => {
        const target = { closest: () => fromControls ? {} : null };
        listeners.get('touchstart')({ target, touches: [{ pageY: 100 }] });
        listeners.get('touchmove')({ touches: [{ pageY: 160 }] });
    };

    pull();
    assert.equal(classes.has('visible'), false);

    list.scrollTop = 0;
    pull(true);
    assert.equal(classes.has('visible'), false);
    pull();
    assert.equal(classes.has('visible'), true);
});

test('a toast action stays clickable and dismisses the notification when used', () => {
    let clicked;
    let dismissed = false;
    let actions = 0;
    const button = {
        addEventListener(event, callback) {
            assert.equal(event, 'click');
            clicked = callback;
        }
    };
    const toast = { style: {}, setAttribute() {}, addEventListener() {}, appendChild: child => assert.equal(child, button), remove() { dismissed = true; } };
    const container = { appendChild: child => assert.equal(child, toast) };
    const { context, timers } = loadApp({ elements: { 'toast-container': container } });
    context.document.createElement = tag => tag === 'button' ? button : toast;
    context.requestAnimationFrame = callback => callback();

    context.window.Toast.show('Item deleted', 'info', 8000, { label: 'Undo', onClick() { actions++; } });
    assert.equal(button.textContent, 'Undo');
    assert.match(button.className, /pointer-events-auto/);
    assert.equal(toast.style.opacity, '1');
    assert.deepEqual([...timers.values()].map(timer => timer.delay), [3000]);
    clicked();
    assert.equal(actions, 1);
    assert.equal(button.disabled, true);
    assert.equal(toast.style.opacity, '0');
    assert.ok([...timers.values()].every(timer => timer.delay !== 3000));
    [...timers.values()].find(timer => timer.delay === 300).callback();
    assert.ok(dismissed);
});

test('a toast can be swiped away in either direction without triggering its action', () => {
    for (const direction of [-1, 1]) {
        const listeners = {};
        let captured;
        const toast = {
            style: {},
            addEventListener(type, cb) { listeners[type] = cb; },
            setPointerCapture(id) { captured = id; },
            setAttribute() {},
            appendChild() {},
            remove() { this.removed = true; }
        };
        let clicked;
        const button = { addEventListener(_, cb) { clicked = cb; } };
        const { context, timers } = loadApp({ elements: { 'toast-container': { appendChild() {} } } });
        context.document.createElement = tag => tag === 'button' ? button : toast;
        context.requestAnimationFrame = cb => cb();
        context.window.Toast.show('Item deleted', 'info', 3000, {
            label: 'Undo',
            onClick: () => assert.fail('swiping should not confirm the action')
        });
        const send = (type, x, y = 0) => listeners[type]({ type, isPrimary: true, button: 0, pointerId: 1, clientX: x, clientY: y });
        send('pointerdown', 0);
        send('pointermove', direction * 24);
        assert.equal(captured, 1);
        assert.equal(toast.style.transform, `translateX(${direction * 24}px)`);
        send('pointerup', direction * 24);
        clicked({ detail: 1 });
        assert.equal(toast.style.transform, 'translateX(0)');
        assert.equal(toast.style.opacity, '1');

        send('pointerdown', 0);
        send('pointermove', direction * 80);
        send('pointerup', direction * 80);
        assert.equal(toast.style.transform, `translateX(${direction * 100}vw)`);
        assert.equal(toast.style.opacity, '0');
        assert.deepEqual([...timers.values()].map(timer => timer.delay), [300]);
        [...timers.values()][0].callback();
        assert.equal(toast.removed, true);
    }
});

test('a tap queued during foreground refresh schedules retry and is sent after that refresh', async () => {
    const { app, queued, cleared, timers } = loadApp();
    app.offlineStorageReady = true;
    const refreshing = deferred();
    const release = deferred();
    let refreshes = 0;
    const sent = [];
    app.refreshSectionsSmooth = async () => {
        if (++refreshes === 1) { refreshing.resolve(); await release.promise; }
    };
    app.refreshStats = () => {};
    app.cacheData = async () => {};
    app.request = async (_url, options) => {
        sent.push(options.body);
        return { ok: true, status: 200 };
    };
    const foreground = app.fullRefresh();
    await refreshing.promise;
    await app.queueOfflineAction(toggleAction(undefined, true));
    assert.ok([...timers.values()].some(timer => timer.delay === 5000), 'every persisted tap has a retry even if a refresh is already running');
    const tapRefresh = app.fullRefresh();
    release.resolve();
    await Promise.all([foreground, tapRefresh]);
    if (!sent.length) {
        const retry = [...timers.values()].find(timer => timer.delay === 5000);
        retry.callback();
        await app._fullRefreshPromise;
    }
    assert.deepEqual(sent, ['completed=true']);
    assert.equal(queued.length, 0);
    assert.deepEqual(cleared, [1]);
});

test('a retry firing during a slow refresh cannot strand a newly queued tap', async () => {
    const { app, queued, timers } = loadApp();
    app.offlineStorageReady = true;
    const refreshing = deferred();
    const release = deferred();
    let refreshes = 0;
    const sent = [];
    app.refreshSectionsSmooth = async () => {
        if (++refreshes === 1) { refreshing.resolve(); await release.promise; }
    };
    app.refreshStats = () => {};
    app.cacheData = async () => {};
    app.request = async (_url, options) => {
        sent.push(options.body);
        return { ok: true, status: 200 };
    };
    const foreground = app.fullRefresh();
    await refreshing.promise;
    await app.queueOfflineAction(toggleAction(undefined, true));
    const [timerId, retry] = [...timers.entries()].find(([, timer]) => timer.delay === 5000);
    timers.delete(timerId);
    retry.callback();
    await Promise.resolve();
    release.resolve();
    await foreground;
    if (!sent.length) {
        const nextRetry = [...timers.values()].find(timer => timer.delay === 5000);
        assert.ok(nextRetry, 'finishing the slow refresh must rearm retry for remaining work');
        nextRetry.callback();
        await app._fullRefreshPromise;
    }
    assert.deepEqual(sent, ['completed=true']);
    assert.equal(queued.length, 0);
});

test('request timeout also aborts a response whose headers arrive but body stalls', async () => {
    const { app, context, timers } = loadApp();
    const reading = deferred();
    let signal;
    context.fetch = async (_url, options) => {
        signal = options.signal;
        return {
            ok: true, status: 200,
            text() {
                reading.resolve();
                return new Promise((_resolve, reject) => {
                    signal.addEventListener('abort', () => reject(new Error('Body aborted')), { once: true });
                });
            }
        };
    };
    const request = app.request('/sections/2/html');
    await reading.promise;
    const timeout = [...timers.values()].find(timer => timer.delay === 8000);
    assert.ok(timeout, 'timeout stays active after response headers arrive');
    timeout.callback();
    await assert.rejects(request, /Body aborted/);
    assert.equal(signal.aborted, true);
    assert.equal(app.isOnline, false);
    assert.equal(timers.size, 0);
});

test('an unreachable server on cold reload restores cached completions before pending tap intentions', async () => {
    const { app, queued, context } = loadApp({
        actions: [toggleAction(1, true)],
        sections: [{ id: 2, items: [{ id: 7, completed: false }, { id: 8, completed: true }] }]
    });
    app.offlineStorageReady = true;
    const applied = [];
    const visible = new Map([['7', false], ['8', false]]);
    app._applyOfflineToggle = async (itemId, _sectionId, completed, pending = true) => {
        applied.push({ id: String(itemId), completed, pending });
        visible.set(String(itemId), completed);
    };
    app.request = async () => { throw new TypeError('Server unreachable'); };
    assert.equal(context.navigator.onLine, true, 'the browser still reports network connectivity');
    await app.processOfflineQueue();
    assert.deepEqual(applied, [
        { id: '7', completed: false, pending: false },
        { id: '8', completed: true, pending: false },
        { id: '7', completed: true, pending: true }
    ]);
    assert.equal(visible.get('8'), true, 'already synchronized completion survives stale HTML');
    assert.equal(visible.get('7'), true, 'the pending tap overrides the older cached completion');
    assert.equal(queued.length, 1);
    assert.equal(app._pendingCompletions['7'], true);
});

test('cache hydration failure still restores pending intentions and leaves sync retryable', async () => {
    const { app, queued, context, timers } = loadApp({ actions: [toggleAction(1, true)] });
    app.offlineStorageReady = true;
    context.window.offlineStorage.getSections = async () => { throw new Error('Cache unavailable'); };
    app.request = async () => { throw new TypeError('Server unreachable'); };
    const applied = [];
    app._applyOfflineToggle = async (itemId, _sectionId, completed) => applied.push([String(itemId), completed]);
    await assert.doesNotReject(() => app.processOfflineQueue());
    assert.deepEqual(applied, [['7', true]]);
    assert.equal(queued.length, 1);
    assert.equal(app.processingQueue, false);
    assert.equal(app._queuePromise, null);
    assert.ok([...timers.values()].some(timer => timer.delay === 5000));
});

test('failure to update optional item cache does not roll back a durably queued tap', async () => {
    function classes(...initial) {
        const values = new Set(initial);
        return {
            contains: name => values.has(name),
            add: (...names) => names.forEach(name => values.add(name)),
            remove: (...names) => names.forEach(name => values.delete(name)),
            toggle(name, force) {
                const present = force === undefined ? !values.has(name) : force;
                if (present) values.add(name); else values.delete(name);
                return present;
            }
        };
    }
    const checkbox = { classList: classes('border-2', 'border-stone-300'), innerHTML: '' };
    const name = { classList: classes('text-stone-700') };
    const item = {
        dataset: {}, classList: classes(),
        querySelector(selector) {
            if (selector === 'button > span') return checkbox;
            if (selector === 'button') return { setAttribute() {} };
            if (selector === '.item-name') return name;
            if (selector === '.offline-sync-badge') return { remove() {} };
            if (selector === '.text-stone-700') return name.classList.contains('text-stone-700') ? name : null;
            if (selector === '.line-through') return name.classList.contains('line-through') ? name : null;
            return null;
        }
    };
    const { app, context, queued } = loadApp({ elements: { 'item-7': item } });
    app._applyOfflineToggle = context.shoppingList()._applyOfflineToggle;
    app.offlineStorageReady = true;
    context.navigator.onLine = false;
    app.isOnline = false;
    app.stats = { total: 2, completed: 0, percentage: 0 };
    let cacheWrites = 0;
    context.window.offlineStorage.updateItemInCache = async () => {
        cacheWrites++;
        throw new Error('Cache transaction failed');
    };
    await app.toggleItem(7, 2);
    assert.equal(cacheWrites, 1);
    assert.equal(queued.length, 1);
    assert.equal(queued[0].body, 'completed=true');
    assert.equal(checkbox.classList.contains('bg-yuzu-400'), true);
    assert.equal(item.dataset.pendingSync, 'true');
    assert.equal(app.stats.completed, 1);
    assert.equal(app._pendingCompletions[7], true);
    assert.equal(app._toggleInFlight[7], undefined);
});

test('a local create response cannot duplicate the row already inserted by its realtime event', () => {
    const elements = {};
    const { app } = loadApp({ elements });
    const inserted = [];
    const container = {
        insertAdjacentHTML(position, html) {
            inserted.push({ position, html });
            const id = html.match(/id=["'](item-\d+)["']/)?.[1];
            if (id) elements[id] = { id };
        }
    };
    const firstItem = '<div id="item-7">Milk</div>';
    app.insertItemHTML(container, firstItem);
    app.insertItemHTML(container, firstItem);
    app.insertItemHTML(container, '<div id="item-8">Bread</div>', 'afterbegin');
    assert.deepEqual(inserted, [
        { position: 'beforeend', html: firstItem },
        { position: 'afterbegin', html: '<div id="item-8">Bread</div>' }
    ]);
});

function toggleAction(id, completed) {
    return {
        id, type: 'toggle_item', url: '/items/7/toggle', method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: `completed=${completed}`, completed, sectionId: 2, timestamp: 1700000000
    };
}

test('another shopper completion is applied even immediately after a local toggle', () => {
    const { app } = loadApp();
    const changes = [];
    app.toggleRemoteItem = (...args) => changes.push(args);
    app.refreshStats = () => {};
    app.markLocalAction('item_toggled');
    app.handleMessage(JSON.stringify({ type: 'item_toggled', data: { id: 8, section_id: 2, completed: true } }));
    assert.deepEqual(changes, [[8, 2, true]]);
});

test('remote events received while changes are pending request later reconciliation', () => {
    const { app } = loadApp();
    let toggled = false;
    app._pendingActionCount = 1;
    app.toggleRemoteItem = () => { toggled = true; };
    app.handleMessage(JSON.stringify({ type: 'item_toggled', data: { id: 8, section_id: 2, completed: true } }));
    assert.equal(toggled, false);
    assert.equal(app._needsRefresh, true);
});

test('simultaneous foreground refresh calls both await the actual list refresh', async () => {
    const { app } = loadApp();
    const refresh = deferred();
    const started = deferred();
    let refreshes = 0;
    let cached = false;
    let firstDone = false;
    let secondDone = false;
    app.processOfflineQueue = async () => false;
    app.refreshList = () => { refreshes++; started.resolve(); return refresh.promise; };
    app.refreshStats = () => {};
    app.cacheData = async () => { cached = true; };
    const first = app.fullRefresh().then(() => { firstDone = true; });
    const second = app.fullRefresh().then(() => { secondDone = true; });
    await started.promise;
    await Promise.resolve();
    assert.equal(refreshes, 1);
    assert.equal(firstDone, false);
    assert.equal(secondDone, false);
    assert.equal(cached, false);
    refresh.resolve();
    await Promise.all([first, second]);
    assert.equal(cached, true);
    assert.equal(app._fullRefreshInProgress, false);
});

test('an older section response cannot overwrite a newer response for the same section', async () => {
    const inserted = [];
    const section = {
        insertAdjacentHTML(_position, html) { inserted.push(html); },
        remove() {}
    };
    const { app } = loadApp({ elements: { 'section-2': section } });
    const oldResponse = deferred();
    const newResponse = deferred();
    const responses = [oldResponse, newResponse];
    app.request = () => responses.shift().promise;
    const first = app.refreshSection(2);
    const second = app.refreshSection(2);
    newResponse.resolve({ ok: true, text: async () => '<section>new state</section>' });
    await second;
    oldResponse.resolve({ ok: true, text: async () => '<section>old state</section>' });
    await first;
    assert.deepEqual(inserted, ['<section>new state</section>']);
});

test('a section response started before a local tap cannot replace optimistic state', async () => {
    let inserted = false;
    const { app } = loadApp({ elements: { 'section-2': { insertAdjacentHTML() { inserted = true; }, remove() {} } } });
    const response = deferred();
    app.request = () => response.promise;
    const refresh = app.refreshSection(2);
    app.markLocalAction('item_toggled');
    app._pendingActionCount = 1;
    response.resolve({ ok: true, text: async () => '<section>old state</section>' });
    await refresh;
    assert.equal(inserted, false);
    assert.equal(app._needsRefresh, true);
});

test('a section response cannot replace the row being touched before its click arrives', async () => {
    let replacements = 0;
    const { app } = loadApp({
        elements: { 'section-2': { insertAdjacentHTML() { replacements++; }, remove() {} } }
    });
    const response = deferred();
    app.request = () => response.promise;
    const refresh = app.refreshSection(2);
    app._pointerDown = true;
    response.resolve({ ok: true, text: async () => '<section>server state</section>' });
    await refresh;
    assert.equal(replacements, 0);
    assert.equal(app._needsRefresh, true);
});

test('remote events wait while an item is touched instead of removing the future click target', () => {
    const { app } = loadApp();
    let mutations = 0;
    app._pointerDown = true;
    app.toggleRemoteItem = () => { mutations++; };
    app.removeRemoteItem = () => { mutations++; };
    app.refreshStats = () => {};
    for (const type of ['item_toggled', 'item_deleted']) {
        app.handleMessage(JSON.stringify({ type, data: { id: 7, section_id: 2, completed: true } }));
    }
    assert.equal(mutations, 0);
    assert.equal(app._needsRefresh, true);
});

test('a touch starting during section refresh also defers the final list reorder', async () => {
    let reorders = 0;
    const section = { dataset: { sectionId: '2' } };
    const container = {
        querySelectorAll: () => [section],
        appendChild() { reorders++; }
    };
    const { app, context } = loadApp({ elements: { 'sections-list': container, 'section-2': section } });
    const refreshing = deferred();
    const release = deferred();
    app.request = async () => ({ ok: true, json: async () => [{ id: 2 }] });
    app.refreshSection = async () => { refreshing.resolve(); await release.promise; };
    app.updateSectionSelects = () => {};
    context.window.checkEmptyStates = () => {};
    const refresh = app.refreshList();
    await refreshing.promise;
    app._pointerDown = true;
    release.resolve();
    await refresh;
    assert.equal(reorders, 0);
    assert.equal(app._needsRefresh, true);
});

for (const failure of ['network error', 'HTTP 503']) {
    test(`${failure} preserves queued completion and skips refresh that would undo it`, async () => {
        const { app, queued, cleared, timers } = loadApp({ actions: [toggleAction(1, true)] });
        app.offlineStorageReady = true;
        const optimistic = [];
        app._applyOfflineToggle = async (_itemId, _sectionId, completed) => optimistic.push(completed);
        app.request = async () => {
            if (failure === 'network error') throw new TypeError('Connection lost');
            return { ok: false, status: 503 };
        };
        let refreshes = 0;
        app.refreshSectionsSmooth = async () => { refreshes++; };
        app.refreshStats = () => { refreshes++; };
        app.cacheData = async () => { refreshes++; };
        await app.fullRefresh();
        assert.equal(queued.length, 1);
        assert.deepEqual(cleared, []);
        assert.equal(refreshes, 0);
        assert.deepEqual(optimistic, [true]);
        assert.equal(app._pendingCompletions['7'], true);
        assert.equal(app.processingQueue, false);
        assert.ok([...timers.values()].some(timer => timer.delay === 5000), 'a transient failure schedules retry');
    });
}

test('two explicit completion intents replay in FIFO order without timestamp conflict loss', async () => {
    const { app, queued, cleared } = loadApp({ actions: [toggleAction(1, true), toggleAction(2, false)] });
    app.offlineStorageReady = true;
    const sent = [];
    let versionChecks = 0;
    app.getItemVersion = async () => { versionChecks++; return { updated_at: 1900000000 }; };
    app.request = async (_url, options) => { sent.push(options.body); return { ok: true, status: 200 }; };
    await app.processOfflineQueue();
    assert.deepEqual(sent, ['completed=true', 'completed=false']);
    assert.deepEqual(cleared, [1, 2]);
    assert.equal(queued.length, 0);
    assert.equal(versionChecks, 0, 'replaying the first intent must not make the second one look obsolete');
    assert.equal(app.hasPendingChanges(), false);
});

for (const status of ['redirect', 401, 403]) {
    test(`authentication failure ${status} is not acknowledged or retried endlessly`, async () => {
        const { app, queued, cleared, timers } = loadApp({ actions: [toggleAction(1, true)] });
        app.offlineStorageReady = true;
        app.request = async () => ({ ok: status === 'redirect', redirected: status === 'redirect', status: status === 'redirect' ? 200 : status });
        await app.processOfflineQueue();
        assert.equal(queued.length, 1);
        assert.deepEqual(cleared, []);
        assert.equal(app._syncNeedsLogin, true);
        assert.equal(timers.size, 0);
    });
}

const itemOrderCases = require('./item-order-cases.json');
for (const [mode, expected] of Object.entries(itemOrderCases.orders)) {
    test(`completion inserts directly at the saved ${mode} position in either group`, () => {
        const { app } = loadApp();
        const rows = new Map(itemOrderCases.items.map(item => [item.id, {
            dataset: { itemId: String(item.id), sortName: item.name, sortOrder: String(item.sort_order) }
        }]));
        const group = ids => ({
            children: ids.map(id => rows.get(id)),
            insertBefore(item, next) {
                this.children = this.children.filter(row => row !== item);
                const index = next ? this.children.indexOf(next) : this.children.length;
                this.children.splice(index, 0, item);
            }
        });
        // Test both destinations and every insertion position, including ties.
        for (const id of expected) {
            for (const destination of ['active', 'completed']) {
                const container = group(expected.filter(other => other !== id));
                app.insertItemInOrder(container, rows.get(id), mode);
                assert.deepEqual(container.children.map(row => Number(row.dataset.itemId)), expected, `${destination}: item ${id}`);
            }
        }
    });
}
