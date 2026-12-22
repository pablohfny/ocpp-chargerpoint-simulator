// One-click failure scenarios. The list and its parameters come from the
// backend; this file only translates the ones it knows.
import { V2, get, post, chargerURL } from './api.js';
import { h, replace, button, field, feedback, empty } from './dom.js';

const TEXT = {
    'drop-connection': ['Derrubar conexão', 'Fecha o socket sem aviso, fica fora do ar e reconecta.'],
    'drop-during-charge': ['Cair durante a recarga', 'Derruba a conexão quando o conector estiver carregando; fica armado até lá.'],
    'no-response': ['Não responder', 'Ignora a próxima chamada do servidor, que expira.'],
    'reject-next': ['Recusar a próxima', 'Responde Rejected ao próximo RemoteStart ou RemoteStop.'],
    'slow-response': ['Resposta lenta', 'Atrasa a resposta à próxima chamada do servidor.'],
    'meter-stall': ['Medidor parado', 'Congela o registro de energia enquanto a recarga continua.'],
    'power-loss': ['Queda de energia', 'Desliga, volta, envia Boot e StopTransaction com motivo PowerLoss.'],
};

const PARAMS = {
    seconds: 'Duração (s)', afterSeconds: 'Esperar antes (s)', connectorId: 'Conector', count: 'Quantas chamadas',
    action: 'Ação OCPP', delayMs: 'Atraso (ms)',
};

let catalogue = null;

function paramControl(param, connector) {
    if (param.options) {
        return h('select', {}, param.options.map((o) => h('option', { value: o, text: o || 'qualquer uma' })));
    }
    if (param.type === 'string') return h('input', { maxLength: 64, placeholder: 'qualquer uma', spellcheck: false });
    const value = param.name === 'connectorId' && param.default > 0 ? connector : param.default;
    return h('input', { type: 'number', step: 1, min: param.min, max: param.max, value: String(value ?? '') });
}

const label = (param) => (param.name === 'connectorId' && param.min === 0 ? 'Conector (0 = todos)' : PARAMS[param.name] || param.name);

function card(ctx, scenario) {
    const [title, description] = TEXT[scenario.name] || [scenario.name, scenario.description || ''];
    const report = feedback();
    const controls = (scenario.params || []).map((param) => ({ param, input: paramControl(param, ctx.connector) }));
    const run = h('button', { type: 'submit', class: 'btn', text: title });
    const form = h('form', { class: 'scenario', novalidate: true },
        h('div', { class: 'scenario-text' }, run, h('p', { class: 'hint', text: description })),
        h('div', { class: 'scenario-params' }, controls.map(({ param, input }) => field(label(param), input))),
        report.node);

    form.addEventListener('submit', async (event) => {
        event.preventDefault();
        const invalid = controls.find(({ input }) => !input.validity.valid);
        if (invalid) {
            report.fail({ message: `${label(invalid.param)}: ${invalid.input.validationMessage}` });
            invalid.input.focus();
            return;
        }
        const body = {};
        controls.forEach(({ param, input }) => {
            if (input.value === '') return;
            body[param.name] = param.type === 'integer' ? Number(input.value) : input.value;
        });
        const result = await report.run(title, () => post(chargerURL(ctx.chargerId, `/scenarios/${encodeURIComponent(scenario.name)}`), body), run);
        if (result?.status === 'armed') report.ok(`${title}: armado, age na próxima ocorrência`);
        else if (result) report.ok(`${title}: aplicado`);
    });
    return form;
}

export function createScenarios(ctx) {
    const node = h('div', { class: 'scenarios' }, h('p', { class: 'hint', text: 'Carregando cenários…' }));

    async function load() {
        try {
            catalogue ??= (await get(`${V2}/scenarios`)).scenarios;
        } catch (error) {
            if (error.status === 404) {
                replace(node, empty('Cenários indisponíveis', 'Esta versão do simulador não oferece cenários prontos.'));
                return;
            }
            replace(node, empty('Não foi possível ler os cenários', error.message, button('Tentar de novo', load)));
            return;
        }
        replace(node, catalogue.map((scenario) => card(ctx, scenario)));
    }

    load();
    return { node };
}
