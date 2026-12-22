// The end-to-end run: context, OCPI command, OCPP charge, session and CDR. The
// orchestrator on the server derives every state; this view renders it.
import { V1, OCPI, get, post } from './api.js';
import { h, replace, button, block, field, feedback, empty, setText } from './dom.js';
import { store } from './store.js';
import { createTimeline, poller } from './events.js';
import { statusLabel } from './status.js';

const HOP_STATE = { pending: 'pendente', active: 'em andamento', confirmed: 'confirmado', failed: 'falhou' };

export function createPipeline(root) {
    let state = null;
    let renderedKey = '';

    const partner = h('select', {});
    const location_ = h('input', { autocomplete: 'off', spellcheck: false });
    const evse = h('input', { autocomplete: 'off', spellcheck: false });
    const connector = h('input', { autocomplete: 'off', placeholder: '1' });
    const ocpp = h('input', { type: 'number', min: 1, value: '1' });
    const contextReport = feedback();
    const actionReport = feedback();
    const summary = h('p', { class: 'hint' });
    const hops = h('ol', { class: 'hops' });
    const stageName = h('h3');
    const stageHint = h('p', { class: 'hint' });
    const actions = h('div', { class: 'row' });
    const facts = h('p', { class: 'mono hint' });
    const timeline = createTimeline('Arme o contexto e execute uma ação para acompanhar a rodada.');
    const arm = h('button', { type: 'submit', class: 'btn solid', text: 'Armar contexto' });

    const form = h('form', {
        on: {
            submit: async (event) => {
                event.preventDefault();
                if (arm.getAttribute('aria-disabled') === 'true') return;
                const next = await contextReport.run('Armar contexto', () => post(`${V1}/pipeline/start-context`, {
                    partnerSlug: partner.value,
                    locationId: location_.value.trim(),
                    evseUid: evse.value.trim(),
                    connectorId: connector.value.trim(),
                    ocppConnectorId: Number(ocpp.value) || 1,
                }), arm);
                if (!next) return;
                state = next;
                actionReport.clear();
                render(true);
            },
        },
    },
        h('div', { class: 'grid five' },
            field('Parceiro', partner), field('Location ID', location_), field('EVSE UID', evse),
            field('Connector ID (OCPI)', connector), field('Conector OCPP', ocpp)),
        h('div', { class: 'row' }, arm, summary),
        contextReport.node);

    replace(root,
        h('header', { class: 'view-head' }, h('h2', { text: 'Pipeline fim a fim' }),
            h('p', { class: 'hint', text: 'Usa o carregador padrão (CLIENT_ID) como o lado OCPP da rodada.' })),
        h('section', { class: 'block' }, form),
        h('section', { class: 'block' }, hops, stageName, stageHint, actions, actionReport.node, facts),
        h('section', { class: 'block' }, h('h3', { text: 'Eventos da rodada' }), timeline.node));

    async function loadOptions() {
        const [partners, defaults] = await Promise.all([get(`${OCPI}/partners`), get(`${OCPI}/defaults`).catch(() => ({}))]);
        const chosen = partner.value || state?.context.partnerSlug;
        replace(partner, partners.map((p) => h('option', { value: p.slug, text: `${p.name} (${p.slug})` })));
        if (partners.some((p) => p.slug === chosen)) partner.value = chosen;
        block(arm, partners.length ? '' : 'Cadastre um parceiro em “Parceiro OCPI” primeiro');
        if (!partners.length) contextReport.fail({ message: 'Nenhum parceiro cadastrado. Crie um em “Parceiro OCPI”.' });
        else contextReport.clear();
        if (!location_.value) location_.value = state?.context.locationId || defaults.locationId || '';
        if (!evse.value) evse.value = state?.context.evseUid || defaults.evseUid || '';
    }

    async function refresh() {
        state = await get(`${V1}/pipeline/state`);
        render();
        const slug = state.context?.partnerSlug || '';
        const since = state.run?.sinceEventId || 0;
        const key = `${slug}:${since}`;
        if (key !== renderedKey) {
            renderedKey = key;
            timeline.follow(slug, since);
        }
        await timeline.refresh();
    }

    function render(force) {
        if (!state) return;
        const signature = JSON.stringify(state);
        if (!force && root.dataset.signature === signature) return;
        root.dataset.signature = signature;

        const context = state.context || {};
        setText(summary, context.partnerSlug
            ? `Armado: ${context.partnerSlug}, ${context.locationId || '?'} / ${context.evseUid || '?'}, conector OCPP ${context.ocppConnectorId}` +
                (state.charger ? `. Carregador: ${statusLabel(state.charger.status).toLowerCase()}` : '')
            : 'Nenhum contexto armado.');

        replace(hops, (state.hops || []).map((hop) => h('li', { class: `hop ${hop.status}${hop.expected ? ' expected' : ''}` },
            h('strong', { text: hop.label }),
            h('span', { class: 'hop-state', text: hop.expected && hop.status === 'failed' ? 'falha esperada' : HOP_STATE[hop.status] || hop.status }),
            hop.detail ? h('span', { class: 'hop-detail', text: hop.detail }) : null,
            hop.error ? h('span', { class: 'hop-detail error-text', text: hop.error }) : null)));

        setText(stageName, state.stageLabel || '');
        setText(stageHint, state.stageHint || '');

        const list = state.actions || [];
        const focused = actions.contains(document.activeElement) ? document.activeElement.textContent : '';
        replace(actions, list.length ? list.map((action) => button(action.label, async (event) => {
            const next = await actionReport.run(action.label, () => post(`${V1}/pipeline/action`, { action: action.id }), event.currentTarget);
            if (!next) return;
            state = next;
            if (next.run?.note) actionReport.ok(next.run.note);
            render(true);
            refresh().catch(() => {});
        }, { class: action.primary ? 'solid' : action.destructive ? 'danger' : '', dataset: action.hint ? { tip: action.hint } : {} }))
            : h('span', { class: 'hint', text: 'Nenhuma ação disponível nesta etapa.' }));
        // Redrawing the bar must not drop a keyboard operator at the top.
        if (focused) {
            const again = [...actions.children].find((node) => node.textContent === focused) || actions.querySelector('.btn');
            again?.focus();
        }

        const run = state.run || {};
        setText(facts, [['variação', run.variant], ['command_uid', run.commandUid], ['contract_id', run.contractId],
            ['token_uid', run.tokenUid], ['session_id', run.sessionId]]
            .filter(([, value]) => value).map(([name, value]) => `${name}: ${value}`).join(' | '));
    }

    const polling = poller(refresh);

    return {
        show() {
            if (store.info && store.info.mode !== 'full') return;
            loadOptions().catch((error) => contextReport.fail(error));
            polling.start();
        },
        hide: () => polling.stop(),
    };
}
