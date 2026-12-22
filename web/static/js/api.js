// HTTP access to the simulator. Requests are same-origin, so the browser adds
// the Basic credential and the Origin header on its own.

export const V1 = '/api/v1';
export const V2 = '/api/v2';
export const OCPI = '/ocpi/api';

export class APIError extends Error {
    constructor(status, code, message) {
        super(message);
        this.status = status;
        this.code = code;
    }
}

const reachListeners = new Set();
let reachable = true;

/** onReachability reports when the panel loses or regains the backend. */
export function onReachability(listener) {
    reachListeners.add(listener);
}

export function setReachable(value) {
    if (value === reachable) return;
    reachable = value;
    reachListeners.forEach((listener) => listener(value));
}

export async function request(url, { method = 'GET', body } = {}) {
    let response;
    try {
        response = await fetch(url, {
            method,
            credentials: 'same-origin',
            headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
            body: body === undefined ? undefined : JSON.stringify(body),
            signal: AbortSignal.timeout(35000),
        });
    } catch (error) {
        setReachable(false);
        const timedOut = error.name === 'TimeoutError';
        throw new APIError(0, timedOut ? 'TIMEOUT' : 'OFFLINE', timedOut ? 'o simulador não respondeu a tempo' : 'sem contato com o simulador');
    }
    setReachable(true);

    const text = await response.text();
    let payload = null;
    if (text) {
        try { payload = JSON.parse(text); } catch { payload = null; }
    }
    if (!response.ok) {
        const detail = payload?.error;
        const fallback = text.trim().slice(0, 200) || response.statusText;
        throw new APIError(response.status, detail?.code || `HTTP_${response.status}`, detail?.message || fallback);
    }
    return payload;
}

export const get = (url) => request(url);
export const post = (url, body) => request(url, { method: 'POST', body });
export const put = (url, body) => request(url, { method: 'PUT', body });
export const patch = (url, body) => request(url, { method: 'PATCH', body });
export const del = (url) => request(url, { method: 'DELETE' });

export const chargerURL = (id, suffix = '') => `${V2}/chargers/${encodeURIComponent(id)}${suffix}`;
export const partnerURL = (slug, suffix = '') => `${OCPI}/partners/${encodeURIComponent(slug)}${suffix}`;
