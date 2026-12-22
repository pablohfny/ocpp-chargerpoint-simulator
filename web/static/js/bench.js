// The workspace of the selected charger: link, connectors, actions and panels.
import { get, post, chargerURL } from './api.js';
import { h, replace, button, block, feedback, empty, setText, clock, number, recall, remember } from './dom.js';
import { store, subscribe, current, upsert, loadChargers } from './store.js';
import { linkState, statusClass, statusLabel } from './status.js';
import { deleteCharger } from './fleet.js';
import { createConnectorActions } from './actions.js';
import { PANELS } from './panels.js';

export async function refreshCharger(id) {
    upsert(await get(chargerURL(id)));
}

export function createBench(root) {
    let view = null;
    let connectorNumber = 1;
    let tab = recall('tab', 'charge');
    if (!PANELS.some((p) => p.id === tab)) tab = 'charge';

    const selectedConnector = () => current()?.connectors.find((c) => c.id === connectorNumber) || current()?.connectors[0];

    function build(charger) {
        connectorNumber = Math.min(connectorNumber, charger.connectors.length);
        const report = feedback();
        const chargerId = charger.id;

        const station = (label, action, message) => button(label, async (event) => {
            const done = await report.run(message || label, () => post(chargerURL(chargerId, `/${action}`)), event.target);
            if (done !== undefined && done !== true) upsert(done);
        });

        const title = h('h2', { class: 'charger-id', text: chargerId });
        const state = h('span', { class: 'state' });
        const facts = h('dl', { class: 'facts' });
        const connect = station('Conectar', 'connect');
        const disconnect = station('Desconectar', 'disconnect');
        const boot = station('BootNotification', 'boot');
        const heartbeat = station('Heartbeat', 'heartbeat');
        const reset = station('Reset', 'reset', 'Reset suave');
        const remove = button('Excluir', (event) => deleteCharger(report, event.target), { class: 'quiet danger' });

        const cards = h('div', { class: 'connectors', role: 'group', 'aria-label': 'Conectores' });
        const cardList = charger.connectors.map((c) => buildCard(c.id));
        replace(cards, cardList.map((card) => card.node));

        const actions = createConnectorActions(chargerId);

        const tabs = h('div', { class: 'tabs', role: 'tablist', 'aria-label': 'Ajustes do carregador' });
        const panelHost = h('div', { class: 'tabpanel', role: 'tabpanel', id: 'tabpanel', tabIndex: 0 });
        const tabButtons = PANELS.map((panel) => h('button', {
            type: 'button', role: 'tab', class: 'tab', text: panel.label, id: `tab-${panel.id}`,
            'aria-controls': 'tabpanel',
            on: { click: () => showTab(panel.id), keydown: onTabKey },
        }));
        replace(tabs, tabButtons);

        replace(root,
            h('header', { class: 'charger-head' },
                h('div', { class: 'charger-title' }, title, state, remove),
                facts,
                h('div', { class: 'row' }, connect, disconnect, h('span', { class: 'sep' }), boot, heartbeat, reset),
                report.node),
            cards, actions.node, tabs, panelHost);

        view = {
            chargerId, count: charger.connectors.length, state, facts, connect, disconnect, boot, heartbeat, reset,
            remove, cardList, actions, tabButtons, panelHost, panel: null,
        };
        showTab(tab);
    }

    function onTabKey(event) {
        const step = { ArrowRight: 1, ArrowLeft: -1 }[event.key];
        if (!step) return;
        event.preventDefault();
        const index = PANELS.findIndex((p) => p.id === tab);
        const next = (index + step + PANELS.length) % PANELS.length;
        showTab(PANELS[next].id);
        view.tabButtons[next].focus();
    }

    function showTab(id) {
        tab = id;
        remember('tab', id);
        view.tabButtons.forEach((node, i) => {
            const active = PANELS[i].id === id;
            node.setAttribute('aria-selected', String(active));
            node.tabIndex = active ? 0 : -1;
        });
        mountPanel();
    }

    function mountPanel() {
        const definition = PANELS.find((p) => p.id === tab);
        view.panel?.dispose?.();
        view.panelHost.setAttribute('aria-labelledby', `tab-${tab}`);
        view.panel = definition.create({
            chargerId: view.chargerId,
            connector: connectorNumber,
            charger: current(),
            refresh: () => refreshCharger(view.chargerId),
        });
        replace(view.panelHost, view.panel.node);
        const charger = current();
        if (charger) view.panel.update?.(charger, selectedConnector());
    }

    function buildCard(id) {
        const status = h('span', { class: 'card-status' });
        const fill = h('span', { class: 'strip-fill' });
        const strip = h('span', { class: 'strip', 'aria-hidden': 'true' }, fill);
        const soc = h('span', { class: 'big' });
        const energy = h('dd');
        const power = h('dd');
        const transaction = h('dd');
        const cable = h('dd');
        const note = h('p', { class: 'card-note' });
        const node = h('button', {
            type: 'button', class: 'card',
            on: { click: () => chooseConnector(id) },
        },
            h('span', { class: 'card-head' }, h('span', { class: 'card-name', text: `Conector ${id}` }), status),
            strip,
            h('span', { class: 'card-body' },
                soc,
                h('dl', { class: 'readouts' },
                    h('div', {}, h('dt', { text: 'Energia' }), energy),
                    h('div', {}, h('dt', { text: 'Potência' }), power),
                    h('div', {}, h('dt', { text: 'Transação' }), transaction),
                    h('div', {}, h('dt', { text: 'Cabo' }), cable))),
            note);
        return { id, node, status, fill, soc, energy, power, transaction, cable, note };
    }

    function chooseConnector(id) {
        if (!view || id === connectorNumber || id > view.count) return;
        connectorNumber = id;
        update(current());
        mountPanel();
    }

    function paintCard(card, c) {
        card.node.className = `card ${statusClass(c.status)}`;
        card.node.setAttribute('aria-pressed', String(c.id === connectorNumber));
        setText(card.status, statusLabel(c.status));
        const present = c.cablePlugged || c.currentTransaction > 0;
        card.fill.style.width = `${present ? c.batteryPercent : 0}%`;
        replace(card.soc, present ? [String(c.batteryPercent), h('small', { text: '%' })] : '—');
        setText(card.energy, `${number(c.meterValue / 1000, 3)} kWh`);
        setText(card.power, c.charging?.powerKW ? `${number(c.charging.powerKW, 1)} kW` : 'padrão');
        setText(card.transaction, c.currentTransaction || '—');
        setText(card.cable, c.cablePlugged ? 'plugado' : 'solto');

        const notes = [];
        if (c.status === 'Faulted') notes.push([c.errorCode, c.errorInfo].filter(Boolean).join(': '));
        if (c.reservationId) {
            notes.push(`Reserva ${c.reservationId} para ${c.reservationIdTag}` +
                (c.reservationExpiry ? ` até ${clock(c.reservationExpiry)}` : ''));
        }
        if (c.currentTransaction && !c.cablePlugged && c.status === 'SuspendedEV') notes.push('Veículo desconectado, transação aberta');
        if (c.currentIdTag) notes.push(`idTag ${c.currentIdTag}`);
        if (c.meterQueueSize) notes.push(`${c.meterQueueSize} leituras na fila`);
        setText(card.note, notes.join(' | '));
        card.node.setAttribute('aria-label',
            `Conector ${c.id}, ${statusLabel(c.status)}, ${present ? `bateria ${c.batteryPercent}%, ` : ''}cabo ${c.cablePlugged ? 'plugado' : 'solto'}`);
    }

    function update(charger) {
        const { label, tone, active, waiting } = linkState(charger.connection);
        setText(view.state, label);
        view.state.className = `state ${tone}`;

        const link = charger.connection;
        const rows = [
            ['Servidor', store.runtime?.serverAddr || '—'],
            ['BootNotification', link.bootNotificationStatus || 'sem resposta'],
            ['Tentativas', String(link.reconnectAttempts)],
            ['Senha OCPP', charger.hasOcppPassword ? 'definida' : 'não definida'],
            ['Modelo', [charger.vendor, charger.model].filter(Boolean).join(' ') || '—'],
        ];
        if (link.lastError) rows.push(['Último erro', link.lastError]);
        const signature = JSON.stringify(rows);
        if (view.factSignature !== signature) {
            view.factSignature = signature;
            replace(view.facts, rows.map(([term, value]) =>
                h('div', { class: term === 'Último erro' ? 'wide-fact error-text' : '' },
                    h('dt', { text: term }), h('dd', { text: value }))));
        }

        const offline = link.state !== 'connected' ? 'O carregador não está conectado ao servidor' : '';
        setText(view.connect, waiting ? 'Tentar agora' : 'Conectar');
        block(view.connect, active && !waiting ? 'Já está conectado ou tentando conectar' : '');
        block(view.disconnect, active ? '' : 'Já está desconectado');
        block(view.boot, offline);
        block(view.heartbeat, offline);
        block(view.remove, charger.isDefault ? 'O carregador padrão (CLIENT_ID) não pode ser excluído' : '');

        charger.connectors.forEach((c, i) => paintCard(view.cardList[i], c));
        const connector = selectedConnector();
        view.actions.update(charger, connector);
        view.panel?.update?.(charger, connector);
    }

    function renderEmpty() {
        view?.panel?.dispose?.();
        view = null;
        if (!store.loaded) {
            replace(root, empty('Carregando…', ''));
            return;
        }
        replace(root, empty('Nenhum carregador selecionado',
            'Crie um carregador na lista ao lado para começar a operar.',
            button('Tentar de novo', () => loadChargers().catch(() => {}))));
    }

    subscribe((type) => {
        if (type !== 'charger' && type !== 'selected') return;
        const charger = current();
        if (!charger) return renderEmpty();
        if (!view || view.chargerId !== charger.id || view.count !== charger.connectors.length) build(charger);
        update(charger);
    });

    // 1 to 4 pick a connector while no control has the keyboard.
    document.addEventListener('keydown', (event) => {
        if (event.metaKey || event.ctrlKey || event.altKey || root.closest('[hidden]')) return;
        if (event.target.closest?.('input, select, textarea, dialog')) return;
        const id = Number(event.key);
        if (id >= 1 && id <= 4) chooseConnector(id);
    });

    renderEmpty();
}
