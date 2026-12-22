// The OCPI event timeline, shared by the partner view and the pipeline.
import { h, replace, clock, pretty, empty } from './dom.js';
import { get, partnerURL } from './api.js';

const KINDS = {
    session: 'Sessão', cdr: 'CDR', location: 'Location', tariff: 'Tarifa',
    command_result: 'CommandResult', command_sent: 'Comando enviado', auth_failed: 'Autenticação recusada',
    handshake: 'Handshake', pull: 'Consulta',
};

function payload(label, value) {
    const details = h('details', {}, h('summary', { text: label }));
    details.addEventListener('toggle', () => {
        if (details.open && details.childElementCount === 1) details.append(h('pre', { text: pretty(value) }));
    });
    return details;
}

function renderEvent(event) {
    // An OCPI rejection rides inside a 200, so the envelope verdict counts too.
    const failed = event.authFailed || event.error || event.statusCode >= 400 ||
        (event.ocpiStatusCode && event.ocpiStatusCode !== 1000) || event.echoOk === false;
    const facts = [];
    if (event.statusCode) facts.push(`HTTP ${event.statusCode}`);
    if (event.ocpiStatusCode) facts.push(`status_code ${event.ocpiStatusCode}${event.ocpiStatusMessage ? ` (${event.ocpiStatusMessage})` : ''}`);
    if (event.echoOk === true) facts.push('cdr_token confere');
    if (event.echoOk === false) facts.push(`cdr_token diverge: ${(event.echoDiff || []).join(', ')}`);
    if (event.sessionId) facts.push(`session ${event.sessionId}`);
    if (event.commandUid) facts.push(`command ${event.commandUid}`);
    if (event.contractId) facts.push(`contract_id ${event.contractId}`);
    if (event.tokenUid) facts.push(`token ${event.tokenUid}`);
    if (event.error) facts.push(`erro: ${event.error}`);

    return h('li', { class: `ocpi-event ${event.direction === 'in' ? 'in' : 'out'}${failed ? ' failed' : ''}` },
        h('div', { class: 'ocpi-event-head' },
            h('time', { text: clock(event.timestamp, true) }),
            h('span', { class: 'f-dir', text: event.direction === 'in' ? '↓' : '↑' }),
            h('strong', { text: KINDS[event.kind] || event.kind }),
            h('span', { class: 'mono path', text: `${event.method} ${event.path}` })),
        facts.length ? h('p', { class: 'ocpi-event-facts', text: facts.join(' | ') }) : null,
        event.body !== undefined && event.body !== null ? payload('Corpo', event.body) : null,
        event.responseBody !== undefined && event.responseBody !== null ? payload('Resposta', event.responseBody) : null);
}

/** createTimeline follows a partner's event feed, newest first. */
export function createTimeline(emptyText) {
    const list = h('ol', { class: 'ocpi-events', reversed: true });
    const state = h('div');
    const node = h('div', { class: 'timeline' }, state, list);
    let slug = '';
    let after = 0;
    let generation = 0;

    function follow(nextSlug, since = 0) {
        slug = nextSlug;
        after = since;
        generation += 1;
        replace(list);
        replace(state, empty('Nenhum evento ainda', emptyText));
    }

    async function refresh() {
        if (!slug) return;
        const asked = generation;
        const data = await get(partnerURL(slug, `/events?after=${after}`));
        if (asked !== generation) return;
        const events = data.events || [];
        if (!events.length) return;
        after = data.lastId || after;
        replace(state);
        events.forEach((event) => list.prepend(renderEvent(event)));
        while (list.childElementCount > 200) list.lastChild.remove();
    }

    follow('');
    return { node, follow, refresh, get slug() { return slug; } };
}

/** poller runs a task every few seconds, only while its view is on screen. */
export function poller(task, interval = 2000) {
    let timer = 0;
    let running = false;
    const tick = async () => {
        if (running || document.hidden) return;
        running = true;
        try { await task(); } catch { /* the banner reports a lost backend */ }
        running = false;
    };
    return {
        start() {
            if (timer) return;
            timer = setInterval(tick, interval);
            tick();
        },
        stop() {
            clearInterval(timer);
            timer = 0;
        },
        now: tick,
    };
}
