// The fleet rail: every charger with its link state and one light per connector.
import { V2, post, del, chargerURL } from './api.js';
import { h, replace, button, block, field, feedback, empty, confirmDialog, setText } from './dom.js';
import { store, subscribe, current, upsert, remove, select } from './store.js';
import { linkState, statusClass, statusLabel } from './status.js';

const ID_PATTERN = /^[A-Za-z0-9]{1,30}$/;

export function createFleet(root) {
    const count = h('span', { class: 'hint' });
    const list = h('ul', { class: 'fleet-list' });
    const report = feedback();
    const add = button('Novo carregador', openCreate, { class: 'wide' });
    replace(root,
        h('div', { class: 'fleet-head' }, h('h2', { text: 'Carregadores' }), count),
        list, add, report.node);

    const rows = new Map();

    function row(charger) {
        const name = h('span', { class: 'fleet-id' });
        const link = h('span', { class: 'fleet-link' });
        const lights = h('span', { class: 'lights' });
        const node = h('button', {
            type: 'button',
            class: 'fleet-row',
            on: {
                click: () => {
                    select(charger.id);
                    location.hash = `#/bancada/${encodeURIComponent(charger.id)}`;
                },
            },
        }, name, lights, link);
        const item = h('li', {}, node);
        return { item, node, name, link, lights };
    }

    function paint(entry, charger) {
        const { label, tone } = linkState(charger.connection);
        setText(entry.name, charger.id);
        setText(entry.link, label + (charger.manualMode ? ', manual' : ''));
        entry.link.className = `fleet-link ${tone}`;
        entry.node.setAttribute('aria-current', String(charger.id === store.selected));
        const summary = charger.connectors.map((c) => `conector ${c.id}: ${statusLabel(c.status)}`).join(', ');
        entry.node.setAttribute('aria-label', `${charger.id}, ${label}, ${summary}`);
        replace(entry.lights, charger.connectors.map((c) =>
            h('span', { class: `light ${statusClass(c.status)}`, dataset: { tip: `Conector ${c.id}: ${statusLabel(c.status)}` } })));
    }

    function renderLimits() {
        const max = store.info?.limits.maxChargers;
        setText(count, max ? `${store.chargers.size} de ${max}` : String(store.chargers.size));
        block(add, max && store.chargers.size >= max ? `Limite de ${max} carregadores atingido (SIM_MAX_CHARGERS)` : '');
    }

    function renderAll() {
        renderLimits();
        rows.clear();
        if (!store.chargers.size) {
            replace(list, h('li', {}, empty('Nenhum carregador', 'Crie o primeiro para conectar ao servidor OCPP.')));
            return;
        }
        replace(list, [...store.chargers.values()].map((charger) => {
            const entry = row(charger);
            rows.set(charger.id, entry);
            paint(entry, charger);
            return entry.item;
        }));
    }

    function openCreate() {
        const limit = store.info?.limits.maxConnectors || 4;
        const id = h('input', { required: true, maxLength: 30, autocomplete: 'off', spellcheck: false, pattern: '[A-Za-z0-9]{1,30}' });
        const connectors = h('select', {}, Array.from({ length: limit }, (_, i) =>
            h('option', { value: String(i + 1), text: String(i + 1) })));
        connectors.value = String(Math.min(2, limit));
        const password = h('input', { type: 'password', autocomplete: 'new-password' });
        const vendor = h('input', { autocomplete: 'off', maxLength: 20 });
        const model = h('input', { autocomplete: 'off', maxLength: 20 });
        const autoConnect = h('input', { type: 'checkbox', checked: true });
        const result = feedback();
        const submit = h('button', { type: 'submit', class: 'btn solid', text: 'Criar carregador' });
        const cancel = button('Cancelar', () => dialog.close());
        const form = h('form', { novalidate: true },
            h('h2', { text: 'Novo carregador' }),
            field('Identificador', id, 'De 1 a 30 letras ou números. É o último segmento da URL OCPP.'),
            field('Conectores', connectors),
            field('Senha OCPP (opcional)', password, 'Enviada como HTTP Basic na conexão. Não é exibida depois.'),
            h('div', { class: 'grid two' }, field('Fabricante', vendor), field('Modelo', model)),
            h('label', { class: 'check' }, autoConnect, 'Conectar assim que criar'),
            result.node,
            h('div', { class: 'row end' }, cancel, submit));
        const dialog = h('dialog', { class: 'dialog', on: { close: () => dialog.remove() } }, form);

        form.addEventListener('submit', async (event) => {
            event.preventDefault();
            if (!ID_PATTERN.test(id.value)) {
                result.fail({ message: 'O identificador aceita só letras e números, até 30.' });
                id.focus();
                return;
            }
            const body = { id: id.value, connectors: Number(connectors.value), autoConnect: autoConnect.checked };
            if (password.value) body.ocppPassword = password.value;
            if (vendor.value.trim()) body.vendor = vendor.value.trim();
            if (model.value.trim()) body.model = model.value.trim();
            const created = await result.run('Criando', () => post(`${V2}/chargers`, body), submit);
            if (!created) return;
            upsert(created);
            select(created.id);
            location.hash = `#/bancada/${encodeURIComponent(created.id)}`;
            dialog.close();
            report.ok(`${created.id} criado`);
        });

        document.body.append(dialog);
        dialog.showModal();
        id.focus();
    }

    subscribe((type, detail) => {
        if (type === 'fleet' || type === 'info') renderAll();
        else if (type === 'fleet-item') {
            const entry = rows.get(detail.id);
            if (entry) paint(entry, detail);
        } else if (type === 'selected') {
            rows.forEach((entry, id) => entry.node.setAttribute('aria-current', String(id === store.selected)));
        }
    });
}

/** deleteCharger asks before removing the selected charger. */
export async function deleteCharger(report, trigger) {
    const charger = current();
    if (!charger) return;
    const confirmed = await confirmDialog({
        title: `Excluir ${charger.id}?`,
        body: 'O carregador é desconectado e sua definição é apagada. Transações em andamento são perdidas.',
        action: 'Excluir carregador',
    });
    if (!confirmed) return;
    const done = await report.run(`Excluir ${charger.id}`, () => del(chargerURL(charger.id)), trigger);
    if (done === undefined) return;
    await remove(charger.id);
    // The button that had the focus went away with the charger.
    document.querySelector('.fleet-row[aria-current="true"]')?.focus();
}
