// Editable defaults and the values fixed at boot.
import { V1, get, put } from './api.js';
import { h, replace, button, field, setValue, pristine } from './dom.js';
import { form } from './panels.js';
import { store } from './store.js';

const RUNTIME_LABELS = {
    serverAddr: 'Servidor OCPP', clientId: 'Carregador padrão', httpPort: 'Porta HTTP', authEnabled: 'Autenticação',
    settingsPath: 'Arquivo de ajustes', partnersPath: 'Arquivo de parceiros',
};

export function createSettings(root) {
    const url = (props) => h('input', { type: 'url', spellcheck: false, ...props });
    const inputs = {
        ocpiBaseUrl: ['URL do OCPI da plataforma', url({ required: true }), 'Destino dos comandos START e STOP_SESSION.'],
        publicBaseUrl: ['URL pública deste simulador', url({ required: true }), 'Base do response_url e dos receivers entregues à plataforma.'],
        defaultLocationId: ['Location ID padrão', h('input', {})],
        defaultEvseUid: ['EVSE UID padrão', h('input', {})],
        defaultConnectorId: ['Connector ID padrão', h('input', {})],
        batteryCapacityKwh: ['Bateria virtual (kWh)', h('input', { type: 'number', min: 1, step: 'any', required: true })],
    };
    const all = Object.values(inputs).map(([, input]) => input);
    const runtime = h('dl', { class: 'facts' });
    const limits = h('dl', { class: 'facts' });

    function fill(payload) {
        Object.entries(inputs).forEach(([name, [, input]]) => setValue(input, payload.settings?.[name] || ''));
        replace(runtime, Object.entries(RUNTIME_LABELS)
            .filter(([key]) => payload.runtime?.[key] !== undefined && payload.runtime[key] !== '')
            .map(([key, label]) => {
                const value = payload.runtime[key];
                return h('div', {}, h('dt', { text: label }),
                    h('dd', { class: 'mono', text: typeof value === 'boolean' ? (value ? 'ligada' : 'desligada') : String(value) }));
            }));
    }

    const load = () => get(`${V1}/settings`).then(fill);

    const reload = button('Descartar mudanças', () => {
        pristine(...all);
        report.run('Recarregar', load);
    });
    const { node, report } = form({
        submit: 'Salvar ajustes',
        label: 'Ajustes',
        extra: [reload],
        children: [h('div', { class: 'grid two' }, Object.values(inputs).map(([label, input, hint]) => field(label, input, hint)))],
        onSubmit: async () => {
            const body = Object.fromEntries(Object.entries(inputs).map(([name, [, input]]) =>
                [name, name === 'batteryCapacityKwh' ? Number(input.value) : input.value.trim()]));
            const saved = await put(`${V1}/settings`, body);
            pristine(...all);
            fill(saved);
        },
    });

    replace(root,
        h('header', { class: 'view-head' }, h('h2', { text: 'Ajustes' }),
            h('p', { class: 'hint', text: 'Salvos em arquivo; vencem as variáveis de ambiente no próximo boot.' })),
        h('section', { class: 'block' }, node),
        h('section', { class: 'block' }, h('h3', { text: 'Fixo no boot' }),
            h('p', { class: 'hint', text: 'Definido por flag ou variável de ambiente. Mudar exige reiniciar o processo.' }), runtime),
        h('section', { class: 'block' }, h('h3', { text: 'Limites e versão' }), limits));

    return {
        show() {
            const info = store.info;
            replace(limits, info ? [
                ['Versão', info.version || '—'], ['Modo', info.mode], ['Máximo de carregadores', info.limits.maxChargers],
                ['Conectores por carregador', info.limits.maxConnectors], ['Autenticação aceita', (info.auth || []).join(', ') || 'nenhuma (loopback)'],
            ].map(([label, value]) => h('div', {}, h('dt', { text: label }), h('dd', { text: String(value) }))) : []);
            load().catch((error) => report.fail(error));
        },
        hide() {},
    };
}
