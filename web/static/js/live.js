// The event stream. It is read with fetch instead of EventSource so that the
// Last-Event-ID resume survives any kind of drop, and so the panel can fall
// back to polling when a proxy will not let the stream through.
import { V2, setReachable } from './api.js';

const RETRY_STEPS = [500, 1000, 2000, 4000, 8000];
const POLL_MS = 3000;
// The server writes a heartbeat every 15 s.
const SILENCE_MS = 40000;

export function connectLive({ onEvent, onStatus, resync }) {
    let lastEventId = '';
    let failures = 0;
    let pollTimer = 0;
    let polling = false;

    async function poll() {
        polling = true;
        try { await resync(); } catch { /* reachability is reported by the API layer */ }
        polling = false;
    }

    function startPolling() {
        if (pollTimer) return;
        pollTimer = setInterval(() => { if (!polling) poll(); }, POLL_MS);
        poll();
    }

    function stopPolling() {
        clearInterval(pollTimer);
        pollTimer = 0;
    }

    function dispatch(block) {
        let type = 'message';
        let id = '';
        const data = [];
        for (const line of block.split('\n')) {
            const colon = line.indexOf(':');
            if (colon === 0) continue;
            const name = colon < 0 ? line : line.slice(0, colon);
            const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '');
            if (name === 'event') type = value;
            else if (name === 'id') id = value;
            else if (name === 'data') data.push(value);
        }
        if (id) lastEventId = id;
        if (!data.length) return;
        let payload;
        try { payload = JSON.parse(data.join('\n')); } catch { return; }
        onEvent(type, payload);
    }

    async function stream() {
        const abort = new AbortController();
        let watchdog = setTimeout(() => abort.abort(), SILENCE_MS);
        try {
            const headers = { Accept: 'text/event-stream' };
            if (lastEventId) headers['Last-Event-ID'] = lastEventId;
            const response = await fetch(`${V2}/events`, { headers, credentials: 'same-origin', signal: abort.signal });
            if (!response.ok || !response.body) throw new Error(`HTTP ${response.status}`);

            setReachable(true);
            failures = 0;
            stopPolling();
            onStatus('live');
            // Subscribed now; reread what may have changed while away.
            resync().catch(() => {});

            const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
            let buffer = '';
            for (;;) {
                const { value, done } = await reader.read();
                if (done) break;
                clearTimeout(watchdog);
                watchdog = setTimeout(() => abort.abort(), SILENCE_MS);
                buffer += value;
                let end;
                while ((end = buffer.indexOf('\n\n')) >= 0) {
                    dispatch(buffer.slice(0, end));
                    buffer = buffer.slice(end + 2);
                }
            }
        } finally {
            clearTimeout(watchdog);
        }
    }

    async function loop() {
        for (;;) {
            try {
                await stream();
            } catch {
                failures += 1;
            }
            onStatus(failures >= 3 ? 'polling' : 'reconnecting');
            if (failures >= 3) startPolling();
            await new Promise((resolve) => setTimeout(resolve, RETRY_STEPS[Math.min(failures, RETRY_STEPS.length - 1)]));
        }
    }

    loop();
}
