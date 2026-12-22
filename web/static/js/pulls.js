// Module pulls shown as tables, and the commands whose targets come from them.
import { post, partnerURL } from './api.js';
import { h, replace, button, field, feedback, number, pretty } from './dom.js';

const when = (value) => (value ? new Date(value).toLocaleString('pt-BR') : '—');
const amount = (value) => (value === undefined || value === null ? '—' : number(value, 2));
const price = (cost) => amount(typeof cost === 'object' ? cost?.incl_vat ?? cost?.excl_vat : cost);

const MODULES = {
    locations: ['Locations', [
        ['ID', (i) => i.id], ['Nome', (i) => i.name || i.address], ['Cidade', (i) => i.city],
        ['EVSEs', (i) => (i.evses || []).map((e) => `${e.uid} ${e.status || ''}`.trim()).join(', ')],
    ]],
    tariffs: ['Tarifas', [
        ['ID', (i) => i.id], ['Moeda', (i) => i.currency],
        ['Componentes', (i) => (i.elements || []).flatMap((e) => e.price_components || []).map((c) => `${c.type} ${amount(c.price)}`).join(', ')],
    ]],
    sessions: ['Sessões', [
        ['ID', (i) => i.id], ['Status', (i) => i.status], ['Início', (i) => when(i.start_date_time)],
        ['kWh', (i) => amount(i.kwh)], ['Location / EVSE', (i) => [i.location_id, i.evse_uid].filter(Boolean).join(' / ')],
    ]],
    cdrs: ['CDRs', [
        ['ID', (i) => i.id], ['Sessão', (i) => i.session_id], ['Início', (i) => when(i.start_date_time)],
        ['Fim', (i) => when(i.end_date_time)], ['kWh', (i) => amount(i.total_energy)], ['Total', (i) => `${price(i.total_cost)} ${i.currency || ''}`],
    ]],
};

export function createPulls(slug, { defaults, onPulled }) {
    const text = (props = {}) => h('input', { autocomplete: 'off', spellcheck: false, ...props });
    const report = feedback();
    const location_ = text({ value: defaults.locationId || '' });
    const evse = text({ value: defaults.evseUid || '' });
    const connector = text();
    const session = text();
    const target = h('select', {});
    const openSessions = h('select', {});
    let targets = [];

    function fillTargets(locations) {
        targets = locations.flatMap((l) => (l.evses || []).flatMap((e) => (e.connectors?.length ? e.connectors : [{ id: '' }]).map((c) => ({
            location: l.id, evse: e.uid, connector: c.id, label: `${l.name || l.id} / ${e.uid}${c.id ? ` / ${c.id}` : ''} ${e.status || ''}`,
        }))));
        replace(target, h('option', { value: '', text: targets.length ? `Escolher entre ${targets.length} alvos` : 'Consulte Locations para listar' }),
            targets.map((t, i) => h('option', { value: String(i), text: t.label })));
        target.disabled = !targets.length;
    }

    function fillSessions(sessions) {
        replace(openSessions, h('option', { value: '', text: sessions.length ? `Escolher entre ${sessions.length} sessões` : 'Consulte Sessões para listar' }),
            sessions.map((s) => h('option', { value: s.id, text: `${s.id} ${s.status || ''} ${when(s.start_date_time)}` })));
        openSessions.disabled = !sessions.length;
    }

    fillTargets([]);
    fillSessions([]);
    target.addEventListener('change', () => {
        const chosen = targets[target.value];
        if (!chosen) return;
        location_.value = chosen.location;
        evse.value = chosen.evse;
        connector.value = chosen.connector;
    });
    openSessions.addEventListener('change', () => { if (openSessions.value) session.value = openSessions.value; });

    async function command(label, path, body, trigger) {
        const result = await report.run(label, () => post(partnerURL(slug, path), body), trigger);
        onPulled();
        if (!result) return;
        // The call to the simulator worked; the platform may still have refused.
        if (result.event?.error) return report.fail({ message: `${label}: falha ao contatar a plataforma: ${result.event.error}` });
        const envelope = result.event?.ocpiStatusCode;
        const summary = `${label}: HTTP ${result.statusCode || '?'}${envelope ? `, status_code ${envelope}` : ''}, command ${result.commandUid}`;
        if (result.statusCode >= 400 || (envelope && envelope !== 1000)) report.fail({ message: summary });
        else report.ok(summary);
    }

    const start = button('START_SESSION', (event) => command('START_SESSION', '/commands/start', {
        locationId: location_.value.trim(), evseUid: evse.value.trim(), connectorId: connector.value.trim(),
    }, event.currentTarget), { class: 'solid' });
    const stop = button('STOP_SESSION', (event) => {
        const sessionId = session.value.trim();
        if (!sessionId) {
            report.fail({ message: 'Informe o Session ID da recarga a parar.' });
            session.focus();
            return;
        }
        command('STOP_SESSION', '/commands/stop', { sessionId }, event.currentTarget);
    }, { class: 'danger' });

    const commands = h('section', { class: 'block' },
        h('h3', { text: 'Comandos' }),
        field('Alvo', target),
        h('div', { class: 'grid three' }, field('Location ID', location_), field('EVSE UID', evse), field('Connector ID', connector)),
        h('div', { class: 'row' }, start),
        h('div', { class: 'grid two' }, field('Sessão', openSessions), field('Session ID', session)),
        h('div', { class: 'row' }, stop),
        report.node);

    const from = h('input', { type: 'datetime-local' });
    const to = h('input', { type: 'datetime-local' });
    const limit = h('input', { type: 'number', min: 1, max: 100, placeholder: 'padrão' });
    const pullReport = feedback();
    const results = h('div');

    function table(module, data) {
        const [title, columns] = MODULES[module];
        const items = data.items || [];
        const rows = items.slice(0, 200).map((item) => {
            const detail = h('tr', { hidden: true }, h('td', { colSpan: columns.length + 1 }));
            const toggle = button('JSON', () => {
                if (!detail.firstChild.firstChild) detail.firstChild.append(h('pre', { text: pretty(item) }));
                detail.hidden = !detail.hidden;
                toggle.setAttribute('aria-expanded', String(!detail.hidden));
            }, { class: 'small', 'aria-expanded': 'false' });
            return [h('tr', {}, columns.map(([, read]) => h('td', { text: String(read(item) ?? '—') })), h('td', { class: 'cell-end' }, toggle)), detail];
        });
        const note = `${title}: ${data.count} itens em ${data.pages} página(s)${data.truncated ? ', há mais (limite de páginas atingido)' : ''}${items.length > 200 ? ', mostrando 200' : ''}`;
        replace(results,
            h('p', { class: 'hint', text: note }),
            items.length ? h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
                h('thead', {}, h('tr', {}, columns.map(([name]) => h('th', { text: name })), h('th'))),
                h('tbody', {}, rows))) : null);
    }

    const buttons = Object.entries(MODULES).map(([module, [title]]) => button(title, async (event) => {
        const body = {};
        if (from.value) body.dateFrom = new Date(from.value).toISOString();
        if (to.value) body.dateTo = new Date(to.value).toISOString();
        if (limit.value) body.limit = Number(limit.value);
        const data = await pullReport.run(`Consultar ${title}`, () => post(partnerURL(slug, `/pull/${module}`), body), event.currentTarget);
        onPulled();
        if (!data) return;
        buttons.forEach((b, i) => b.setAttribute('aria-pressed', String(Object.keys(MODULES)[i] === module)));
        table(module, data);
        if (module === 'locations') fillTargets(data.items || []);
        if (module === 'sessions') fillSessions(data.items || []);
    }));

    const node = h('section', { class: 'block' },
        h('h3', { text: 'Consultar a plataforma' }),
        h('p', { class: 'hint', text: 'Precisa do handshake: os endereços vêm das versões anunciadas pela plataforma.' }),
        h('div', { class: 'grid three' }, field('De', from), field('Até', to), field('Itens por página', limit)),
        h('div', { class: 'row' }, buttons),
        pullReport.node, results);

    return { node, commands };
}
