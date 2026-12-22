// Connector actions. Each one states when it applies; otherwise the button stays
// visible and explains why it is blocked.
import { get, post, chargerURL } from './api.js';
import { h, button, block, field, feedback, setText, recall, remember } from './dom.js';
import { upsert } from './store.js';
import { ERROR_CODES, statusLabel } from './status.js';

export function createConnectorActions(chargerId) {
    const report = feedback();
    const title = h('h3');
    let connector = null;
    let link = 'disconnected';

    const url = (suffix) => chargerURL(chargerId, `/connectors/${connector.id}/${suffix}`);

    async function run(label, task, trigger) {
        const done = await report.run(`${label} (conector ${connector.id})`, task, trigger);
        if (done !== undefined) get(chargerURL(chargerId)).then(upsert, () => {});
    }

    const rules = [];
    /** act registers a button with the rule that returns why it is blocked. */
    function act(label, why, task, props) {
        const node = button(label, (event) => run(label, task, event.currentTarget), props);
        rules.push([node, why]);
        return node;
    }

    const idTag = h('input', { value: recall('idTag', 'SIM-TAG'), maxLength: 20, spellcheck: false, autocomplete: 'off' });
    idTag.addEventListener('input', () => remember('idTag', idTag.value));
    const tag = () => {
        const value = idTag.value.trim();
        if (!value) throw new Error('informe um idTag');
        return value;
    };

    const errorCode = h('select', {}, ERROR_CODES.map((code) => h('option', { value: code, text: code })));
    errorCode.value = 'InternalError';
    const errorInfo = h('input', { maxLength: 50, placeholder: 'opcional', autocomplete: 'off' });
    const vendorCode = h('input', { maxLength: 50, placeholder: 'opcional', autocomplete: 'off' });
    const reservationId = h('input', { type: 'number', min: 1, value: '1' });
    const reservationMinutes = h('input', { type: 'number', min: 1, value: '30' });

    const offline = () => (link !== 'connected' ? 'Conecte o carregador ao servidor primeiro' : '');
    const is = (...statuses) => statuses.includes(connector.status);
    const current = () => statusLabel(connector.status).toLowerCase();

    // The cable can read as plugged while the car is gone: the connector may keep it locked.
    const carMayReturn = () => connector.evDisconnected && is('SuspendedEV');
    const plug = act('Plugar cabo', () => (connector.cablePlugged && !carMayReturn() ? 'O cabo já está plugado' : ''), () => post(url('plug')));
    const unplug = act('Desplugar', () => (connector.cablePlugged ? '' : 'Não há cabo plugado'), () => post(url('unplug')));
    const preparing = act('Só preparar', () => (is('Available', 'Reserved') ? '' : `Só a partir de disponível ou reservado (agora: ${current()})`), () => post(url('preparing')));

    const start = act('Iniciar recarga', () => offline() ||
        (connector.currentTransaction ? 'Já há uma transação aberta' : '') ||
        (is('Available', 'Preparing', 'Reserved') ? '' : `Não dá para iniciar com o conector ${current()}`),
    async () => {
        const value = tag();
        if (connector.status !== 'Preparing') await post(url('preparing'));
        // An accepted Authorize is followed by StartTransaction on the charger.
        await post(chargerURL(chargerId, '/ocpp/trigger/authorize'), { connectorId: connector.id, idTag: value });
    }, { class: 'solid' });

    const stop = act('Parar recarga', () => (connector.currentTransaction ? '' : 'Não há transação aberta') || (is('Finishing') ? 'Já está finalizando' : ''),
        () => post(url('stop')), { class: 'solid' });

    const authorizeLocal = act('Marcar idTag', () => (is('Available', 'Preparing', 'Reserved') ? '' : `Só antes da recarga (agora: ${current()})`),
        () => post(url('authorize'), { idTag: tag() }));

    const suspendEV = act('Suspender pelo veículo', () => (is('Charging', 'SuspendedEVSE') ? '' : 'Só durante uma recarga'), () => post(url('suspend-ev')));
    const suspendEVSE = act('Suspender pelo carregador', () => (is('Charging', 'SuspendedEV') ? '' : 'Só durante uma recarga'), () => post(url('suspend-evse')));
    const resume = act('Retomar', () => (is('SuspendedEV', 'SuspendedEVSE') ? '' : 'A recarga não está pausada') ||
        (connector.evDisconnected ? 'O veículo saiu: plugue o cabo para retomar' : ''), () => post(url('resume')));

    const fault = act('Injetar falha', () => (is('Faulted') ? 'O conector já está com falha' : ''), () => post(url('fault'), {
        errorCode: errorCode.value,
        ...(errorInfo.value.trim() && { info: errorInfo.value.trim() }),
        ...(vendorCode.value.trim() && { vendorErrorCode: vendorCode.value.trim() }),
    }), { class: 'danger' });
    const clearFault = act('Limpar falha', () => (is('Faulted') ? '' : 'Não há falha para limpar'), () => post(url('clear-fault')));

    // While finishing, only the backend knows whether StopTransaction already left.
    const busy = () => (is('Charging') || (connector.currentTransaction && !is('Finishing')) ? 'Encerre a recarga antes' : '');
    const unavailable = act('Indisponibilizar', () => (is('Unavailable') ? 'Já está indisponível' : '') || busy(), () => post(url('unavailable')));
    const available = act('Disponibilizar', () => (is('Available') ? 'Já está disponível' : '') || busy(), () => post(url('available')));

    const reserve = act('Reservar', () => (is('Available') ? '' : `Só um conector disponível aceita reserva (agora: ${current()})`), () => post(url('reserve'), {
        reservationId: Number(reservationId.value) || 1,
        idTag: tag(),
        expiryMinutes: Number(reservationMinutes.value) || 30,
    }));
    const cancel = act('Cancelar reserva', () => (is('Reserved') ? '' : 'Não há reserva'), () => post(url('cancel-reservation')));

    const trigger = (label, name) => act(label, offline, () => post(chargerURL(chargerId, `/ocpp/trigger/${name}`), { connectorId: connector.id }), { class: 'quiet' });

    const group = (name, ...children) => h('fieldset', { class: 'action-group' }, h('legend', { text: name }), children);

    const node = h('section', { class: 'actions' },
        title,
        group('Sessão',
            h('div', { class: 'row end-align' }, field('idTag', idTag), start, stop),
            h('div', { class: 'row' }, plug, unplug, suspendEV, suspendEVSE, resume)),
        group('Condição',
            h('div', { class: 'row end-align' }, field('Código de erro', errorCode), field('Informação', errorInfo), field('Código do fabricante', vendorCode)),
            h('div', { class: 'row' }, fault, clearFault, unavailable, available),
            h('div', { class: 'row end-align' }, field('Nº da reserva', reservationId), field('Minutos', reservationMinutes), reserve, cancel)),
        h('details', { class: 'more' },
            h('summary', { text: 'Passos avulsos e mensagens OCPP' }),
            h('div', { class: 'row' }, preparing, authorizeLocal,
                trigger('Enviar StatusNotification', 'status-notification'),
                trigger('Enviar MeterValues', 'meter-values'))),
        report.node);

    return {
        node,
        update(charger, selected) {
            connector = selected;
            link = charger.connection.state;
            setText(title, `Ações do conector ${connector.id}`);
            rules.forEach(([node_, why]) => block(node_, why()));
        },
    };
}
