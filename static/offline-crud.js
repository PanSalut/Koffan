// Durable offline list, section and item mutations shared by all open tabs.
(function(root) {
    'use strict';

    const KEY = 'offline_crud';
    const COLLECTION = { list: 'lists', section: 'sections', item: 'items' };
    const FIELDS = {
        list: ['name', 'icon', 'sort_order', 'is_active', 'show_completed'],
        section: ['name', 'list_id', 'sort_order', 'sort_mode'],
        item: ['name', 'description', 'section_id', 'list_id', 'quantity', 'completed', 'uncertain', 'sort_order']
    };
    const clone = value => JSON.parse(JSON.stringify(value));
    const emptyState = () => ({ lists: [], sections: [], items: [] });
    const validID = id => Number.isSafeInteger(id) && id !== 0;

    function uuid() {
        const crypto = root.crypto || globalThis.crypto;
        if (crypto?.randomUUID) return crypto.randomUUID();
        if (!crypto?.getRandomValues) throw new Error('Secure random identifiers are unavailable');
        const bytes = crypto.getRandomValues(new Uint8Array(16));
        bytes[6] = (bytes[6] & 15) | 64;
        bytes[8] = (bytes[8] & 63) | 128;
        const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('');
        return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
    }

    function error(message, code = 'validation', status) {
        return Object.assign(new Error(message), { code, status });
    }

    function normalizeSnapshot(snapshot) {
        if (!snapshot || !Object.values(COLLECTION).every(key => Array.isArray(snapshot[key]))) {
            throw error('Invalid offline snapshot', 'protocol');
        }
        const result = emptyState();
        for (const key of Object.values(COLLECTION)) {
            const ids = new Set();
            result[key] = snapshot[key].map(value => {
                if (!value || !validID(value.id) || ids.has(value.id)) throw error('Invalid snapshot entity', 'protocol');
                ids.add(value.id);
                const record = clone(value);
                // Sections in the normalized model never contain a second item copy.
                if (key === 'sections') delete record.items;
                return record;
            });
        }
        if (Number.isFinite(snapshot.generated_at)) result.generated_at = snapshot.generated_at;
        return result;
    }

    function resolveID(aliases, entity, id) {
        const seen = new Set();
        while (aliases[entity]?.[id] !== undefined && !seen.has(id)) {
            seen.add(id);
            id = aliases[entity][id];
        }
        return id;
    }

    function remapOperation(operation, aliases) {
        const result = clone(operation);
        result.entity_id = resolveID(aliases, result.entity, result.entity_id);
        if (result.values.list_id !== undefined) result.values.list_id = resolveID(aliases, 'list', result.values.list_id);
        if (result.values.section_id !== undefined) result.values.section_id = resolveID(aliases, 'section', result.values.section_id);
        return result;
    }

    function find(state, entity, id) {
        return state[COLLECTION[entity]].find(value => value.id === id);
    }

    function validateValues(entity, action, values) {
        if (!values || typeof values !== 'object' || Array.isArray(values)) throw error('Operation values must be an object');
        const result = clone(values);
        for (const [field, value] of Object.entries(result)) {
            if (!FIELDS[entity].includes(field)) throw error(`Unsupported ${entity} field: ${field}`);
            if (['name', 'description', 'icon'].includes(field) && typeof value !== 'string') throw error(`${field} must be text`);
            if (field === 'name') {
                result.name = value.trim();
                if (!result.name) throw error('Name is required');
            }
            if (['list_id', 'section_id'].includes(field) && !validID(value)) throw error(`${field} must be a nonzero integer`);
            if (['sort_order', 'quantity'].includes(field) && (!Number.isSafeInteger(value) || value < 0)) throw error(`${field} must be a nonnegative integer`);
            if (['is_active', 'show_completed', 'completed', 'uncertain'].includes(field) && typeof value !== 'boolean') throw error(`${field} must be boolean`);
            if (field === 'sort_mode' && !['manual', 'alphabetical', 'alphabetical_desc'].includes(value)) throw error('Invalid section sort mode');
        }
        if (action === 'create' && !result.name) throw error('Name is required');
        if (action === 'delete' && Object.keys(result).length) throw error('Delete operations cannot update fields');
        if (entity === 'item') {
            const hasList = result.list_id !== undefined;
            const hasSection = result.section_id !== undefined;
            if (action === 'create' && hasList === hasSection) {
                throw error('An item needs exactly one destination: list_id or section_id');
            }
            if (action !== 'create' && hasList) throw error('list_id is only valid when creating an item');
        }
        return result;
    }

    function defaults(state, entity, values) {
        const siblings = state[COLLECTION[entity]].filter(value => entity === 'list' ||
            (entity === 'section' ? value.list_id === values.list_id : value.section_id === values.section_id));
        const sort_order = Math.max(-1, ...siblings.map(value => value.sort_order || 0)) + 1;
        const common = { sort_order };
        if (entity === 'list') return { ...common, icon: '🛒', is_active: state.lists.length === 0, show_completed: true, ...values };
        if (entity === 'section') return { ...common, sort_mode: 'manual', ...values };
        return { ...common, description: '', quantity: 0, completed: false, uncertain: false, ...values };
    }

    function temporarySection(state, listID) {
        return state.sections.find(section => section.list_id === listID && section.is_temporary);
    }

    function removeEmptyTemporarySection(state, sectionID) {
        const section = find(state, 'section', sectionID);
        if (section?.is_temporary && !state.items.some(item => item.section_id === sectionID)) {
            state.sections = state.sections.filter(row => row.id !== sectionID);
        }
    }

    function apply(state, operation, strict = true) {
        const { entity, action, entity_id: id } = operation;
        let { values } = operation;
        const collection = COLLECTION[entity];
        const existing = find(state, entity, id);
        if (strict && entity === 'section' && existing?.is_temporary) {
            throw error('A temporary section cannot be edited directly');
        }
        if (strict && entity === 'section' && action === 'delete' && id < 0 && !existing) {
            throw error('The local section no longer exists', 'conflict', 409);
        }
        if (action === 'delete') {
            if (entity === 'list') {
                const sectionIDs = new Set(state.sections.filter(section => section.list_id === id).map(section => section.id));
                state.sections = state.sections.filter(section => section.list_id !== id);
                state.items = state.items.filter(item => !sectionIDs.has(item.section_id));
            } else if (entity === 'section') {
                state.items = state.items.filter(item => item.section_id !== id);
            }
            state[collection] = state[collection].filter(value => value.id !== id);
            if (entity === 'item' && existing) removeEmptyTemporarySection(state, existing.section_id);
            return;
        }
        if (action === 'update' && !existing) {
            if (strict) throw error('The edited entity no longer exists', 'conflict', 409);
            return;
        }
        if (entity === 'item' && values.list_id !== undefined) {
            const { list_id, ...itemValues } = values;
            const list = find(state, 'list', list_id);
            if (!list) {
                if (strict) throw error('The destination list no longer exists', 'conflict', 409);
                return;
            }
            let section = temporarySection(state, list_id);
            if (!section) {
                // All creates share one negative ID sequence, so the first item's ID
                // cannot collide with a local section. Only list_id enters the outbox.
                section = { id, list_id, name: list.name, is_temporary: true, sort_order: -1, sort_mode: 'manual' };
                state.sections.push(section);
            }
            values = { ...itemValues, section_id: section.id };
        }
        const next = { ...(existing || defaults(state, entity, values)), ...values, id };
        if (entity === 'section' && !find(state, 'list', next.list_id)) {
            if (strict) throw error('The destination list no longer exists', 'conflict', 409);
            return;
        }
        if (entity === 'item') {
            const section = find(state, 'section', next.section_id);
            if (!section) {
                if (strict) throw error('The destination section no longer exists', 'conflict', 409);
                return;
            }
            if (strict && operation.values.section_id !== undefined && section.is_temporary) {
                throw error('A temporary section is not a destination');
            }
        }
        if (entity === 'item' && action === 'create' && !existing) {
            if (next.sort_order > Number.MAX_SAFE_INTEGER) {
                if (strict) throw error('Cannot insert beyond the maximum sort_order', 'conflict', 409);
                return;
            }
            if (operation.prepend) {
                next.sort_order = 0;
                for (const sibling of state.items) {
                    if (sibling.section_id !== next.section_id) continue;
                    next.sort_order = Math.min(next.sort_order, sibling.sort_order);
                    sibling.sort_order++;
                }
            }
        }
        if (entity === 'list') {
            if (next.is_active) state.lists.forEach(list => { list.is_active = false; });
            const section = temporarySection(state, id);
            if (section) section.name = next.name;
        }
        const previousSection = existing?.section_id;
        if (existing) Object.assign(existing, next);
        else state[collection].push(next);
        if (entity === 'item' && existing && previousSection !== next.section_id) {
            removeEmptyTemporarySection(state, previousSection);
        }
    }

    function rebase(record, snapshot = record.snapshot) {
        const previous = record.state;
        const state = normalizeSnapshot(snapshot);
        delete state.generated_at;
        // Keep a pending edit visible when a remote deletion creates a conflict.
        // The server will reject it with 409; the durable operation remains intact.
        function restore(entity, id) {
            if (find(state, entity, id)) return id;
            const old = previous[COLLECTION[entity]].find(value => resolveID(record.aliases, entity, value.id) === id);
            if (!old) return id;
            const copy = clone(old);
            copy.id = id;
            if (entity === 'section') {
                copy.list_id = resolveID(record.aliases, 'list', copy.list_id);
                restore('list', copy.list_id);
                if (copy.is_temporary) {
                    // Another device may already have emptied and recreated the group.
                    const current = temporarySection(state, copy.list_id);
                    if (current) return current.id;
                    copy.name = find(state, 'list', copy.list_id)?.name ?? copy.name;
                }
            } else if (entity === 'item') {
                copy.section_id = restore('section', resolveID(record.aliases, 'section', copy.section_id));
            }
            state[COLLECTION[entity]].push(copy);
            return id;
        }
        for (const pending of record.operations) {
            const operation = remapOperation(pending, record.aliases);
            if (operation.action === 'update') restore(operation.entity, operation.entity_id);
            if (operation.action !== 'delete') {
                if (operation.values.list_id !== undefined) restore('list', operation.values.list_id);
                if (operation.entity === 'item' && operation.values.section_id !== undefined) restore('section', operation.values.section_id);
            }
            apply(state, operation, false);
        }
        record.snapshot = normalizeSnapshot(snapshot);
        record.state = state;
    }

    class OfflineCRUD {
        constructor({ storage, request, owner, onChange, onError, lockPatience }) {
            if (!storage?.getMetadata || (!storage.setMetadata && !storage.compareAndSetMetadata) || typeof request !== 'function') throw error('Offline storage and a request function are required');
            this.storage = storage;
            this.request = request;
            this.owner = owner;
            this.onChange = onChange;
            this.onError = onError;
            this._record = null;
            this._writes = Promise.resolve();
            this._network = Promise.resolve();
            this._syncPromise = null;
            this._refreshPromise = null;
            this._initPromise = null;
            this._closed = false;
            this._lockPatience = { store: 5000, sync: 30000, ...lockPatience };
            if ((typeof window !== 'undefined' || typeof ServiceWorkerGlobalScope !== 'undefined') && root.BroadcastChannel) {
                this._channel = new root.BroadcastChannel('koffan-offline-crud');
                if (typeof window !== 'undefined') {
                    this._channel.onmessage = () => {
                        this._transact(() => ({ save: false })).catch(cause => this._report(cause));
                    };
                }
            }
        }

        get pendingCount() { return this._record?.operations.length || 0; }
        get clientId() { return this._record?.client_id || null; }
        // Server generation time of the snapshot the model is based on (0 if unknown).
        get snapshotTime() { return this._record?.snapshot?.generated_at || 0; }
        get nativeError() { return this._record?.native_error; }
        getState() { return clone(this._record?.state || emptyState()); }
        getPendingOperations() { return clone(this._record?.operations || []); }
        resolveID(entity, id) {
            return resolveID(this._record?.aliases || {}, entity, Number(id));
        }

        _report(cause) {
            try { this.onError?.(cause); } catch (_) { /* Observer failures cannot discard durable work. */ }
        }

        _emit() {
            try {
                const returned = this.onChange?.(this.getState(), { pendingCount: this.pendingCount, clientId: this.clientId });
                if (returned?.catch) returned.catch(cause => this._report(cause));
            } catch (cause) { this._report(cause); }
        }

        // Web Locks are shared by every tab of the origin. A tab that was frozen
        // or suspended in the background (typically the browser tab left open next
        // to an installed PWA) can keep a lock forever, so a plain request would
        // make this page wait silently. Wait for the holder for a while, then
        // take the lock over (callback(true)). The previous holder may still wake
        // up and finish its work, so every write is a compare-and-set on the
        // record revision (see _transact) and network commits are fenced by an
        // epoch (see _networkWork).
        _lock(name, callback, patience = this._lockPatience.store) {
            const locks = root.navigator?.locks || globalThis.navigator?.locks;
            if (!locks) return callback();
            const waiting = new AbortController();
            let running = null;
            const timer = setTimeout(() => waiting.abort(), patience);
            return locks.request(name, { signal: waiting.signal }, () => {
                clearTimeout(timer);
                running = Promise.resolve().then(() => callback(false));
                return running;
            }).catch(cause => {
                clearTimeout(timer);
                if (cause?.name !== 'AbortError') throw cause;
                // Our own lock was taken over while the callback still runs: the
                // request rejects, but the work goes on, so report its real outcome.
                if (running) return running;
                return locks.request(name, { steal: true }, () => callback(true));
            });
        }

        _newRecord() {
            return {
                version: 1, revision: 0, client_id: uuid(), next_temp_id: -1,
                snapshot: emptyState(), state: emptyState(), initialized: false,
                operations: [], sent_ids: [], importedLegacyIds: {}, aliases: { list: {}, section: {}, item: {} }
            };
        }

        _transact(change) {
            const work = this._writes.then(() => this._lock('koffan-offline-crud-store', async () => {
                // A lock holder that was taken over can still write once it wakes
                // up. Writing only while the stored revision is unchanged keeps it
                // from erasing newer data; a rejected write is redone on fresh data.
                for (let attempt = 0; attempt < 5; attempt++) {
                    const stored = await this.storage.getMetadata(KEY);
                    const record = stored ? clone(stored) : this._newRecord();
                    if (record.version !== 1) throw error('Unsupported offline database version', 'storage');
                    if (this.owner && record.owner && this.owner !== record.owner) {
                        throw error('The offline data belongs to another account or workspace', 'conflict', 409);
                    }
                    const bindOwner = this.owner && !record.owner;
                    if (bindOwner) record.owner = this.owner;
                    if (record.native_rebase) {
                        rebase(record);
                        delete record.native_rebase;
                    }
                    const result = await change(record) || {};
                    const changed = !stored || bindOwner || result.save !== false;
                    if (changed) {
                        record.revision++;
                        if (this.storage.compareAndSetMetadata) {
                            if (!await this.storage.compareAndSetMetadata(KEY, stored, record)) continue;
                        } else {
                            await this.storage.setMetadata(KEY, record);
                        }
                    }
                    const notify = !this._record || this._record.revision !== record.revision;
                    this._record = clone(record);
                    if (notify) this._emit();
                    if (changed) this._channel?.postMessage({ revision: record.revision });
                    return result.value;
                }
                throw error('The offline store keeps changing in another tab', 'storage');
            }));
            this._writes = work.catch(() => {});
            return work;
        }

        async init() {
            if (!this._initPromise) {
                this._initPromise = this._transact(() => ({ save: false })).catch(cause => {
                    this._initPromise = null;
                    this._report(cause);
                    throw cause;
                });
            }
            await this._initPromise;
            return this;
        }

        async reload() {
            await this.init();
            return this._transact(() => ({ save: false }));
        }

        async seed(snapshot) {
            await this.init();
            try {
                const normalized = normalizeSnapshot(snapshot);
                return await this._transact(record => {
                    // A page embeds the snapshot current when it was rendered. Use it
                    // when nothing is stored yet or when it is newer than the stored
                    // copy; pending operations are replayed on top, as after a refresh.
                    const empty = !record.initialized && !record.operations.length;
                    const newer = normalized.generated_at > (record.snapshot.generated_at || 0);
                    // A fresh snapshot may already include a batch whose response was lost.
                    if (record.sent_ids?.length || (!empty && !newer)) return { save: false, value: false };
                    rebase(record, normalized);
                    record.initialized = true;
                    return { value: true };
                });
            } catch (cause) { this._report(cause); throw cause; }
        }

        async mutate(input) {
            const operations = await this.mutateMany([input]);
            return operations[0];
        }

        async mutateMany(inputs) {
            await this.init();
            try {
                if (!Array.isArray(inputs)) throw error('Offline mutation batch must be an array');
                return await this._transact(record => {
                    record.importedLegacyIds ||= {};
                    let changed = false;
                    const operations = inputs.map(input => {
                        const legacyID = input?.legacy_id === undefined ? null : String(input.legacy_id);
                        if (legacyID !== null && Object.prototype.hasOwnProperty.call(record.importedLegacyIds, legacyID)) {
                            return clone(record.importedLegacyIds[legacyID]);
                        }
                        const { entity, action } = input || {};
                        if (!COLLECTION[entity] || !['create', 'update', 'delete'].includes(action)) throw error('Invalid offline operation');
                        const values = validateValues(entity, action, input.values || {});
                        const id = action === 'create' ? record.next_temp_id-- : input.entity_id;
                        if (!validID(id)) throw error('Entity ID must be a nonzero integer');
                        const operation = remapOperation({ id: uuid(), entity, action, entity_id: id, values }, record.aliases);
                        const undoMs = input.undo_ms ?? 0;
                        if (undoMs) {
                            if (entity !== 'item' || action !== 'delete' || !Number.isSafeInteger(undoMs) || undoMs < 0) {
                                throw error('Only item deletions can have an undo window');
                            }
                            if (!find(record.state, entity, operation.entity_id)) return null;
                        }
                        if (action === 'create') {
                            operation.values = defaults(record.state, entity, operation.values);
                            if (entity === 'item' && (input.prepend === true || values.sort_order === undefined)) {
                                // Resolve placement against the current section when replaying this create.
                                delete operation.values.sort_order;
                                if (input.prepend === true) operation.prepend = true;
                            }
                        }
                        apply(record.state, operation);
                        record.operations.push(operation);
                        if (legacyID !== null) record.importedLegacyIds[legacyID] = clone(operation);
                        changed = true;
                        if (undoMs) {
                            const undo_until = Date.now() + undoMs;
                            (record.undo_deadlines ||= {})[operation.id] = undo_until;
                            return { ...clone(operation), undo_until };
                        }
                        return clone(operation);
                    });
                    return { save: changed, value: operations };
                });
            } catch (cause) { this._report(cause); throw cause; }
        }

        async discardOperation(id, { undoDeletion = false } = {}) {
            await this.init();
            try {
                return await this._transact(record => {
                    if (undoDeletion && (!(record.undo_deadlines?.[id] > Date.now()) || record.sent_ids.includes(id))) {
                        return { save: false, value: [] };
                    }
                    const discarded = new Set([id]);
                    const removedEntities = { list: new Set(), section: new Set(), item: new Set() };
                    // Discarding a new parent also discards operations that require
                    // that parent. Independent edits and existing entities remain.
                    for (const operation of record.operations) {
                        const effective = remapOperation(operation, record.aliases);
                        if (removedEntities[effective.entity].has(effective.entity_id) ||
                            removedEntities.list.has(effective.values.list_id) ||
                            removedEntities.section.has(effective.values.section_id)) discarded.add(operation.id);
                        if (discarded.has(operation.id) && operation.action === 'create') removedEntities[effective.entity].add(effective.entity_id);
                    }
                    const removed = record.operations.filter(operation => discarded.has(operation.id)).map(operation => operation.id);
                    if (!removed.length) return { save: false, value: [] };
                    record.operations = record.operations.filter(operation => !discarded.has(operation.id));
                    record.sent_ids = record.sent_ids.filter(operationID => !discarded.has(operationID));
                    if (record.undo_deadlines) removed.forEach(operationID => { delete record.undo_deadlines[operationID]; });
                    rebase(record);
                    return { value: removed };
                });
            } catch (cause) { this._report(cause); throw cause; }
        }

        // A lock takeover or a database reset can supersede an in-flight sync.
        _networkWork(callback) {
            const work = this._network.then(() => this._lock('koffan-offline-crud-sync', async stolen => {
                const fence = await this._transact(record => {
                    if (stolen) record.sync_epoch = (record.sync_epoch || 0) + 1;
                    return { save: stolen, value: { clientId: record.client_id, epoch: record.sync_epoch || 0 } };
                });
                return callback(fence);
            }, this._lockPatience.sync));
            this._network = work.catch(() => {});
            return work;
        }

        _fenced(fence, change) {
            return this._transact(record => {
                if (record.client_id !== fence.clientId || (record.sync_epoch || 0) !== fence.epoch) {
                    throw error('Synchronization was superseded', 'superseded');
                }
                return change(record);
            });
        }

        async _json(url, options) {
            const response = await this.request(url, options);
            if (response.redirected || !response.ok) {
                let details;
                try { details = await response.json(); } catch (_) {}
                const status = response.redirected ? 401 : response.status;
                const cause = error(details?.error || 'Offline synchronization failed', status === 409 ? 'conflict' : (status === 401 || status === 403 ? 'authentication' : 'http'), status);
                cause.operationId = details?.operation_id;
                throw cause;
            }
            return response.json();
        }

        async _refresh(fence) {
            const snapshot = normalizeSnapshot(await this._json('/api/offline/snapshot', { method: 'GET', cache: 'no-store' }));
            await this._fenced(fence, record => {
                if (record.sent_ids?.length || snapshot.generated_at < (record.snapshot.generated_at || 0)) return { save: false };
                rebase(record, snapshot);
                record.initialized = true;
            });
            return this.getState();
        }

        async refresh() {
            await this.init();
            if (!this._refreshPromise) {
                // Serialize snapshot requests with synchronization, but not mutations.
                this._refreshPromise = this._networkWork(fence => this._refresh(fence))
                    .catch(cause => { if (cause?.code === 'superseded') return this.getState(); this._report(cause); throw cause; })
                    .finally(() => { this._refreshPromise = null; });
            }
            return this._refreshPromise;
        }

        async sync({ background = false } = {}) {
            await this.init();
            if (!this._syncPromise) {
                this._syncPromise = this._networkWork(async fence => {
                    let synced = false;
                    while (!this._closed) {
                        const batch = await this._fenced(fence, record => {
                            // Older records are bound to their owner by the page on startup.
                            if (background && !record.owner) return { save: false, value: null };
                            // Hold undoable deletes locally while allowing other edits to sync.
                            const now = Date.now();
                            const operations = record.operations
                                .filter(operation => !(record.undo_deadlines?.[operation.id] > now))
                                .slice(0, 100);
                            if (!operations.length) {
                                // Reject the sync event so the browser retries after the undo window.
                                if (background && record.operations.length) throw error('Undo window is still open', 'undo_pending');
                                return { save: false, value: null };
                            }
                            const sent = new Set(record.sent_ids);
                            const newlySent = new Set();
                            for (const operation of operations) {
                                if (!sent.has(operation.id)) newlySent.add(operation.id);
                                if (record.undo_deadlines) delete record.undo_deadlines[operation.id];
                            }
                            record.sent_ids = [...sent, ...newlySent];
                            return { value: { owner: record.owner, newlySent, body: { client_id: record.client_id, operations: clone(operations) } } };
                        });
                        if (!batch) {
                            if (!background && !synced) await this._refresh(fence);
                            break;
                        }
                        const headers = { 'Content-Type': 'application/json' };
                        if (batch.owner) headers['X-Koffan-Offline-Owner'] = batch.owner;
                        let reply;
                        try {
                            reply = await this._json('/api/offline/sync', {
                                method: 'POST', headers, body: JSON.stringify(batch.body)
                            });
                        } catch (cause) {
                            // A rejection settles this attempt only. Earlier sends may have committed.
                            if (cause?.status >= 400 && cause.status < 500 && batch.newlySent.size) {
                                await this._fenced(fence, record => {
                                    record.sent_ids = record.sent_ids.filter(id => !batch.newlySent.has(id));
                                });
                            }
                            throw cause;
                        }
                        const snapshot = normalizeSnapshot(reply.snapshot);
                        if (!Array.isArray(reply.results) || !reply.results.length) throw error('Synchronization did not acknowledge any operations', 'protocol');
                        const sent = new Map(batch.body.operations.map(operation => [operation.id, operation]));
                        const acknowledgements = new Set();
                        for (const result of reply.results) {
                            const operation = sent.get(result.id);
                            if (!operation || acknowledgements.has(result.id) || operation.entity !== result.entity || operation.entity_id !== result.entity_id || !Number.isSafeInteger(result.server_id) || result.server_id <= 0) {
                                throw error('Invalid synchronization acknowledgement', 'protocol');
                            }
                            acknowledgements.add(result.id);
                        }
                        await this._fenced(fence, record => {
                            for (const result of reply.results) {
                                if (result.entity_id < 0) record.aliases[result.entity][result.entity_id] = result.server_id;
                            }
                            record.operations = record.operations.filter(operation => !acknowledgements.has(operation.id));
                            record.sent_ids = record.sent_ids.filter(id => !acknowledgements.has(id));
                            const previouslySent = new Set(record.sent_ids);
                            // A request whose acknowledgement was lost must retain its exact
                            // payload and operation ID for the server's idempotency check.
                            record.operations = record.operations.map(operation => previouslySent.has(operation.id) ? operation : remapOperation(operation, record.aliases));
                            rebase(record, snapshot);
                            record.initialized = true;
                        });
                        synced = true;
                    }
                    return this.getState();
                }).catch(cause => {
                    if (!background && cause?.code === 'superseded') return this.getState();
                    this._report(cause);
                    throw cause;
                })
                    .finally(() => { this._syncPromise = null; });
            }
            return this._syncPromise;
        }

        close() {
            this._closed = true;
            this._channel?.close();
        }
    }

    OfflineCRUD.normalizeSnapshot = normalizeSnapshot;
    OfflineCRUD.backgroundSyncTag = 'koffan-outbox';

    if (typeof module !== 'undefined' && module.exports) module.exports = OfflineCRUD;
    root.OfflineCRUD = OfflineCRUD;
})(typeof window !== 'undefined' ? window : globalThis);
