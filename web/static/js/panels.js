// The panels under the connectors. Each one is built once per charger and
// connector, then updated in place so that typing is never interrupted.
import { get, post, put, patch, del, chargerURL } from './api.js';
import { h, replace, button, block, field, feedback, setText, setValue, pristine, clock, number } from './dom.js';
import { upsert } from './store.js';
import { statusLabel, CONNECTOR_STATUS } from './status.js';
import { createScenarios } from './scenarios.js';

const connectorURL = (ctx, suffix) => chargerURL(ctx.chargerId, `/connectors/${ctx.connector}/${suffix}`);

const numberInput = (props = {}) => h('input', { type: 'number', step: 'any', inputMode: 'decimal', ...props });

/** form wires submit, feedback and the pristine reset shared by the panels. */
export function form({ submit, label, onSubmit, children, extra = [] }) {
    const report = feedback();
    const send = h('button', { type: 'submit', class: 'btn solid', text: submit });
    const node = h('form', { novalidate: true }, children, h('div', { class: 'row' }, send, extra), report.node);
    node.addEventListener('submit', async (event) => {
        event.preventDefault();
        const invalid = [...node.elements].find((el) => el.willValidate && !el.validity.valid);
        if (invalid) {
            report.fail({ message: `${invalid.closest('label')?.querySelector('.field-label')?.textContent}: ${invalid.validationMessage}` });
            invalid.focus();
            return;
        }
        await report.run(label, onSubmit, send);
    });
    return { node, report };
}

function chargeProfile(ctx) {
    const fields = {
        powerKW: ['Potência (kW)', numberInput({ min: 0, max: 1000 }), 'Vazio: passo fixo de energia a cada 10 s'],
        startSoc: ['SoC inicial (%)', numberInput({ min: 0, max: 100, step: 1 })],
        targetSoc: ['SoC final (%)', numberInput({ min: 0, max: 100, step: 1 })],
        pauseAtSoc: ['Pausar em (%)', numberInput({ min: 0, max: 100, step: 1 }), 'Passa a SuspendedEV uma única vez'],
        meterIntervalSec: ['Intervalo do MeterValues (s)', numberInput({ min: 0, step: 1 })],
        batteryCapacityKWh: ['Bateria (kWh)', numberInput({ min: 0 })],
    };
    const inputs = Object.values(fields).map(([, input]) => input);

    const { node } = form({
        submit: 'Aplicar perfil',
        label: `Perfil do conector ${ctx.connector}`,
        children: [
            h('p', { class: 'hint', text: `Vale para o conector ${ctx.connector}, inclusive durante uma recarga. Campo vazio volta ao padrão.` }),
            h('div', { class: 'grid three' }, Object.values(fields).map(([label, input, hint]) => field(label, input, hint))),
        ],
        onSubmit: async () => {
            const body = {};
            for (const [name, [, input]] of Object.entries(fields)) {
                // Zero clears a field; startSoc has no cleared form.
                if (input.value !== '') body[name] = Number(input.value);
                else if (name !== 'startSoc') body[name] = 0;
            }
            await put(connectorURL(ctx, 'charging'), body);
            pristine(...inputs);
            await ctx.refresh();
        },
    });

    return {
        node,
        update(_, connector) {
            Object.entries(fields).forEach(([name, [, input]]) => setValue(input, connector.charging?.[name] ?? ''));
        },
    };
}

function manualMode(ctx) {
    const report = feedback();
    const toggle = h('input', { type: 'checkbox' });
    const queue = h('div', { class: 'queue' });
    const meter = numberInput({ min: 0, placeholder: 'da fila' });
    const soc = numberInput({ min: 0, max: 100, step: 1, placeholder: 'da fila' });
    const status = h('select', {}, Object.keys(CONNECTOR_STATUS).map((value) => h('option', { value, text: `${statusLabel(value)} (${value})` })));
    let connector = null;
    let queueKey = '';

    const run = async (label, task, trigger) => {
        const done = await report.run(label, task, trigger);
        if (done !== undefined) await ctx.refresh().catch(() => {});
        queueKey = '';
        await loadQueue();
    };

    toggle.addEventListener('change', () => run(toggle.checked ? 'Ligar modo manual' : 'Desligar modo manual',
        () => put(chargerURL(ctx.chargerId, '/simulation'), { manualMode: toggle.checked })));

    const sendNext = button('Enviar próxima leitura', (event) => run('MeterValues', async () => {
        const body = {};
        if (meter.value !== '') body.meterValue = Number(meter.value);
        if (soc.value !== '') body.soc = Math.trunc(Number(soc.value));
        await post(connectorURL(ctx, 'send-meter'), body);
    }, event.currentTarget), { class: 'solid' });
    const flush = button('Esvaziar fila', (event) => run('Esvaziar fila', () => del(connectorURL(ctx, 'meter-queue')), event.currentTarget));
    const apply = button('Definir status', (event) => run(`Status ${status.value}`,
        () => post(connectorURL(ctx, 'set-status'), { status: status.value }), event.currentTarget));
    const stop = button('Enviar StopTransaction', (event) => run('StopTransaction',
        () => post(connectorURL(ctx, 'stop-transaction')), event.currentTarget), { class: 'danger' });

    async function loadQueue() {
        try {
            const data = await get(connectorURL(ctx, 'meter-queue'));
            const entries = data.entries || [];
            if (!entries.length) {
                replace(queue, h('p', { class: 'hint', text: 'Fila vazia. No modo manual, leve o conector de Preparando para Carregando com “Definir status” para gerar leituras.' }));
                return;
            }
            replace(queue,
                h('p', { class: 'hint', text: `${data.queueSize} leituras na fila; a primeira é a próxima a sair.` }),
                h('table', { class: 'data' },
                    h('thead', {}, h('tr', {}, ['Lida às', 'Energia (Wh)', 'SoC'].map((t) => h('th', { text: t })))),
                    h('tbody', {}, entries.slice(0, 20).map((e) => h('tr', {},
                        h('td', { text: clock(e.timestamp) }),
                        h('td', { class: 'num', text: number(e.meterValue, 1) }),
                        h('td', { class: 'num', text: `${e.soc}%` }))))));
        } catch (error) {
            replace(queue, h('p', { class: 'feedback error', text: error.message }));
        }
    }

    const node = h('div', {},
        h('label', { class: 'check' }, toggle, 'Modo manual: o carregador não avança sozinho (vale para todos os conectores)'),
        h('div', { class: 'row end-align' }, field('Status a enviar', status), apply, stop),
        h('div', { class: 'row end-align' }, field('Energia (Wh)', meter), field('SoC (%)', soc), sendNext, flush),
        report.node, queue);

    loadQueue();

    return {
        node,
        update(charger, selected) {
            connector = selected;
            toggle.checked = charger.manualMode;
            const why = charger.manualMode ? '' : 'Ligue o modo manual primeiro';
            block(sendNext, why || (connector.currentTransaction ? '' : 'Não há transação aberta'));
            block(apply, why);
            block(stop, why || (connector.currentTransaction ? '' : 'Não há transação aberta'));
            block(flush, connector.meterQueueSize ? '' : 'A fila já está vazia');
            const key = `${connector.id}:${connector.meterQueueSize}`;
            if (key !== queueKey) {
                const first = queueKey === '';
                queueKey = key;
                if (!first) loadQueue();
            }
        },
    };
}

const SIMULATION_GROUPS = [
    ['delays', 'Atrasos (ms)', { min: 0, max: 600000, step: 1 }, [
        ['remoteStartDelayMs', 'RemoteStart'], ['remoteStopDelayMs', 'RemoteStop'], ['bootNotificationDelayMs', 'BootNotification'],
        ['authorizationDelayMs', 'Authorize'], ['startTransactionDelayMs', 'StartTransaction'], ['stopTransactionDelayMs', 'StopTransaction'],
        ['statusNotificationDelayMs', 'StatusNotification'], ['heartbeatDelayMs', 'Heartbeat'], ['meterValuesDelayMs', 'MeterValues'],
    ]],
    ['failureRates', 'Taxas de falha (0 a 1)', { min: 0, max: 1 }, [
        ['authorizationFailureRate', 'Authorize'], ['startTransactionFailureRate', 'StartTransaction'],
        ['stopTransactionFailureRate', 'StopTransaction'], ['meterValuesFailureRate', 'MeterValues'], ['heartbeatFailureRate', 'Heartbeat'],
    ]],
    ['errorInjection', 'Injeção de erros (0 a 1)', { min: 0, max: 1 }, [
        ['internalErrorRate', 'InternalError'], ['notImplementedRate', 'NotImplemented'], ['notSupportedRate', 'NotSupported'],
        ['messageTimeoutRate', 'Sem resposta'], ['malformedMessageRate', 'Mensagem malformada'],
    ]],
    ['chargingBehavior', 'Comportamento da recarga', {}, [
        ['meterIncrementIntervalSec', 'Passo de energia a cada (s)', { min: 0, max: 3600, step: 1 }, 'Sem potência definida; 0 vale 10 s'],
        ['evDisconnectProbability', 'Chance de o veículo sair (0 a 1)', { min: 0, max: 1 }, 'Sorteada a cada leitura do medidor'],
    ]],
];

function behaviour(ctx) {
    const groups = SIMULATION_GROUPS.map(([key, legend, limits, list]) => ({
        key, legend, inputs: list.map(([name, label, own, hint]) => ({ name, label, hint, input: numberInput({ ...limits, ...own, required: true }) })),
    }));
    const injection = h('input', { type: 'checkbox' });
    const tx = {
        meterStepWh: ['Passo de energia (Wh)', numberInput({ min: 1, required: true })],
        startSOC: ['SoC inicial padrão (%)', numberInput({ min: 0, max: 100, step: 1, required: true })],
        finalSOC: ['SoC final padrão (%)', numberInput({ min: 0, max: 100, step: 1, required: true })],
        finalSOCBehavior: ['No SoC final', h('select', {}, h('option', { value: 'Finishing', text: 'Finalizar' }), h('option', { value: 'SuspendedEV', text: 'Suspender (EV)' }))],
        stopDelaySec: ['Espera para parar (s)', numberInput({ min: 0, step: 1, required: true })],
        preparingDurationSec: ['Tempo em Preparando (s)', numberInput({ min: 0, step: 1, required: true })],
    };
    const all = [...groups.flatMap((g) => g.inputs.map((i) => i.input)), ...Object.values(tx).map((t) => t[1]), injection];
    const url = chargerURL(ctx.chargerId, '/simulation');

    function fill(settings) {
        groups.forEach((g) => g.inputs.forEach(({ name, input }) => setValue(input, settings[g.key]?.[name] ?? 0)));
        Object.entries(tx).forEach(([name, [, input]]) => setValue(input, settings.transaction?.[name] || (name === 'finalSOCBehavior' ? 'Finishing' : 0)));
        if (!injection.dataset.dirty) injection.checked = Boolean(settings.errorInjection?.enabled);
    }

    const load = () => get(url).then(fill);
    injection.addEventListener('change', () => { injection.dataset.dirty = '1'; });

    const reload = button('Descartar mudanças', () => {
        pristine(...all);
        report.run('Recarregar', load);
    });

    const { node, report } = form({
        submit: 'Salvar comportamento',
        label: 'Comportamento',
        extra: [reload],
        children: [
            h('fieldset', {}, h('legend', { text: 'Transação' }),
                h('div', { class: 'grid three' }, Object.values(tx).map(([label, input]) => field(label, input)))),
            groups.map((g) => h('fieldset', {}, h('legend', { text: g.legend }),
                g.key === 'errorInjection' ? h('label', { class: 'check' }, injection, 'Ligar a injeção de erros') : null,
                h('div', { class: 'grid three' }, g.inputs.map(({ label, input, hint }) => field(label, input, hint))))),
        ],
        onSubmit: async () => {
            const body = {};
            groups.forEach((g) => {
                body[g.key] = Object.fromEntries(g.inputs.map(({ name, input }) => [name, Number(input.value)]));
            });
            body.errorInjection.enabled = injection.checked;
            body.transaction = Object.fromEntries(Object.entries(tx).map(([name, [, input]]) =>
                [name, name === 'finalSOCBehavior' ? input.value : Number(input.value)]));
            const saved = await put(url, body);
            pristine(...all);
            fill(saved);
        },
    });

    load().catch((error) => report.fail(error));
    return { node };
}

function configKeys(ctx) {
    const report = feedback();
    const filter = h('input', { type: 'search', placeholder: 'Filtrar chaves', 'aria-label': 'Filtrar chaves' });
    const body = h('tbody');
    const url = chargerURL(ctx.chargerId, '/ocpp-config');
    let rows = [];

    function applyFilter() {
        const needle = filter.value.trim().toLowerCase();
        rows.forEach((r) => { r.node.hidden = Boolean(needle) && !r.key.toLowerCase().includes(needle); });
    }
    filter.addEventListener('input', applyFilter);

    function buildRow(item) {
        const input = h('input', { value: item.value, readOnly: item.readonly, 'aria-label': item.key, spellcheck: false, maxLength: 500 });
        let saved = item.value;
        const save = button('Salvar', () => commit(), { class: 'small' });
        const sync = () => { save.hidden = item.readonly || input.value === saved; };
        const commit = async () => {
            if (item.readonly || input.value === saved) return;
            const value = input.value;
            const done = await report.run(`Gravar ${item.key}`, () => put(url, { key: item.key, value }), save);
            if (done !== undefined) saved = value;
            // The button is about to hide; do not let the focus fall with it.
            if (document.activeElement === save) input.focus();
            sync();
        };
        input.addEventListener('input', sync);
        input.addEventListener('keydown', (event) => {
            if (event.key === 'Enter') commit();
            if (event.key === 'Escape') { input.value = saved; sync(); }
        });
        sync();
        const node = h('tr', {},
            h('th', { scope: 'row', class: 'mono', text: item.key }),
            h('td', {}, input),
            h('td', { class: 'cell-end' }, item.readonly ? h('span', { class: 'hint', text: 'somente leitura' }) : save));
        return { key: item.key, node };
    }

    async function load() {
        const keys = await get(url);
        keys.sort((a, b) => a.key.localeCompare(b.key));
        rows = keys.map(buildRow);
        replace(body, rows.map((r) => r.node));
        applyFilter();
    }

    const node = h('div', {},
        h('div', { class: 'row' }, filter, button('Reler', () => report.run('Ler chaves', load))),
        h('p', { class: 'hint', text: 'Enter grava, Esc desfaz. As chaves voltam ao padrão quando o simulador reinicia.' }),
        report.node,
        h('table', { class: 'data config' }, body));
    load().catch((error) => report.fail(error));
    return { node };
}

function identity(ctx) {
    const password = h('input', { type: 'password', autocomplete: 'new-password', required: true });
    const state = h('p');
    const url = chargerURL(ctx.chargerId);
    const clear = button('Remover senha', () => report.run('Remover senha', async () => {
        upsert(await patch(url, { ocppPassword: '' }));
    }), { class: 'danger' });

    const { node, report } = form({
        submit: 'Gravar senha e reconectar',
        label: 'Senha OCPP',
        extra: [clear],
        children: [
            state,
            field('Nova senha OCPP', password, 'O painel nunca mostra a senha gravada.'),
        ],
        onSubmit: async () => {
            upsert(await patch(url, { ocppPassword: password.value }));
            password.value = '';
            pristine(password);
        },
    });

    return {
        node,
        update(charger) {
            setText(state, charger.hasOcppPassword ? 'Há uma senha gravada.' : 'Nenhuma senha gravada: a conexão não envia credencial.');
            block(clear, charger.hasOcppPassword ? '' : 'Não há senha para remover');
        },
    };
}

export const PANELS = [
    { id: 'charge', label: 'Perfil de carga', create: chargeProfile },
    { id: 'manual', label: 'Modo manual', create: manualMode },
    { id: 'scenarios', label: 'Cenários', create: createScenarios },
    { id: 'behaviour', label: 'Atrasos e falhas', create: behaviour },
    { id: 'config', label: 'Chaves OCPP', create: configKeys },
    { id: 'identity', label: 'Senha', create: identity },
];

