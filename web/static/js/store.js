// Shared fleet state, fed by the API and the event stream.
import { V1, V2, get, chargerURL } from './api.js';

const LOG_LIMIT = 1000;

const listeners = new Set();

export const store = {
    info: null,
    runtime: null,
    chargers: new Map(),
    loaded: false,
    selected: '',
    /** Message log of the selected charger, ordered by seq. */
    log: [],
    logError: null,
};

export function subscribe(listener) {
    listeners.add(listener);
    return () => listeners.delete(listener);
}

function emit(type, detail) {
    listeners.forEach((listener) => listener(type, detail));
}

export const current = () => store.chargers.get(store.selected) || null;

export async function loadInfo() {
    store.info = await get(`${V2}/info`);
    // Only the full mode has settings; the target server comes from there.
    store.runtime = await get(`${V1}/settings`).then((r) => r.runtime, () => null);
    emit('info');
}

export async function loadChargers() {
    const { chargers } = await get(`${V2}/chargers`);
    store.chargers = new Map(chargers.map((c) => [c.id, c]));
    store.loaded = true;
    emit('fleet');
    if (!store.chargers.has(store.selected)) {
        const fallback = chargers.find((c) => c.isDefault) || chargers[0];
        await select(fallback?.id || '');
    } else {
        emit('charger', current());
    }
}

export function upsert(charger) {
    const isNew = !store.chargers.has(charger.id);
    store.chargers.set(charger.id, charger);
    emit(isNew ? 'fleet' : 'fleet-item', charger);
    if (charger.id === store.selected) emit('charger', charger);
}

export async function remove(id) {
    if (!store.chargers.delete(id)) return;
    emit('fleet');
    if (store.selected === id) await select(store.chargers.keys().next().value || '');
}

export async function select(id) {
    const changed = store.selected !== id;
    store.selected = id;
    if (changed) {
        store.log = [];
        store.logError = null;
        emit('selected', id);
        emit('log-reset');
    }
    emit('charger', current());
    if (changed && id) await loadLog().catch(() => {});
}

export async function loadLog() {
    const id = store.selected;
    if (!id || !store.chargers.has(id)) return;
    try {
        const { entries } = await get(chargerURL(id, `/logs?afterSeq=0&limit=${LOG_LIMIT}`));
        if (id !== store.selected) return;
        // Keep what the stream delivered while the request was in flight.
        const newest = entries.length ? entries[entries.length - 1] : null;
        const live = newest ? store.log.filter((e) => e.seq > newest.seq && e.timestamp >= newest.timestamp) : [];
        const next = entries.concat(live);
        const same = next.length === store.log.length && next.every((e, i) => e.seq === store.log[i].seq && e.timestamp === store.log[i].timestamp);
        store.logError = null;
        if (same) return;
        store.log = next;
        emit('log-reset');
    } catch (error) {
        store.logError = error;
        emit('log-reset');
    }
}

export function clearLog() {
    store.log = [];
    emit('log-reset');
}

export function addMessage(entry) {
    if (entry.chargerId !== store.selected) return;
    const last = store.log[store.log.length - 1];
    if (last && entry.seq <= last.seq && entry.timestamp <= last.timestamp) return;
    store.log.push(entry);
    if (store.log.length > LOG_LIMIT) store.log.shift();
    emit('log', entry);
}

export async function resync() {
    await loadChargers();
    await loadLog();
}

export function handleEvent(type, payload) {
    if (type === 'charger.state' || type === 'charger.created') {
        // A created event may carry only the id.
        if (payload.connectors) upsert(payload);
        else if (payload.id) get(chargerURL(payload.id)).then(upsert, () => {});
    } else if (type === 'charger.deleted') {
        remove(payload.id || payload.chargerId);
    } else if (type === 'ocpp.message') {
        addMessage(payload);
    }
}
