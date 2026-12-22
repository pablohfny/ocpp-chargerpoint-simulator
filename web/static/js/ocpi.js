// The simulator as an eMSP against the platform: partner profiles, the OCPI
// handshake, module pulls, commands and the event timeline. Tokens arrive
// masked; revealed ones live only in the DOM while this view is open.
import { OCPI, get, post, put, del, partnerURL } from './api.js';
import { h, replace, button, block, field, feedback, empty, confirmDialog, copyText, recall, remember } from './dom.js';
import { createTimeline, poller } from './events.js';
import { createPulls } from './pulls.js';

export function createOCPI(root) {
    let partners = [];
    let defaults = {};
    let slug = recall('partner');
    let built = '';

    const picker = h('select', {});
    const report = feedback();
    const editButton = button('Editar', () => openForm(selected()));
    const deleteButton = button('Excluir', remove, { class: 'quiet danger' });
    const body = h('div');
    const timeline = createTimeline('Faça o handshake, uma consulta ou um comando; os pushes da plataforma também aparecem aqui.');
    const polling = poller(() => timeline.refresh());

    replace(root,
        h('header', { class: 'view-head' }, h('h2', { text: 'Parceiro OCPI' }),
            h('p', { class: 'hint', text: 'O simulador faz o papel de um eMSP contra a plataforma.' })),
        h('div', { class: 'partner-bar' }, field('Parceiro', picker), editButton, deleteButton,
            button('Novo parceiro', () => openForm(null))),
        report.node, body);

    picker.addEventListener('change', () => choose(picker.value));

    const selected = () => partners.find((p) => p.slug === slug) || null;

    async function load() {
        [partners, defaults] = await Promise.all([get(`${OCPI}/partners`), get(`${OCPI}/defaults`).catch(() => ({}))]);
        if (!selected()) slug = partners[0]?.slug || '';
        replace(picker, partners.map((p) => h('option', { value: p.slug, text: `${p.name} (${p.countryCode}-${p.partyId})` })));
        picker.value = slug;
        block(editButton, slug ? '' : 'Nenhum parceiro');
        block(deleteButton, slug ? '' : 'Nenhum parceiro');
        render();
    }

    function choose(next) {
        slug = next;
        remember('partner', slug);
        picker.value = slug;
        history.replaceState(null, '', `#/ocpi/${encodeURIComponent(slug)}`);
        render();
    }

    let handshake = null;
    let tokens = null;

    function render() {
        const partner = selected();
        if (!partner) {
            built = '';
            timeline.follow('');
            replace(body, empty('Nenhum parceiro cadastrado', 'Crie um perfil com o Party ID e a URL OCPI da plataforma.',
                button('Novo parceiro', () => openForm(null), { class: 'solid' })));
            return;
        }
        if (built !== partner.slug) build(partner);
        handshake.paint(partner);
        tokens.paint(partner);
    }

    function build(partner) {
        built = partner.slug;
        handshake = createHandshake(partner.slug);
        tokens = createTokens(partner.slug);
        const pulls = createPulls(partner.slug, { defaults, onPulled: () => timeline.refresh().catch(() => {}) });
        timeline.follow(partner.slug);
        const eventsReport = feedback();
        const clear = button('Limpar', (event) => eventsReport.run('Limpar eventos', async () => {
            await del(partnerURL(partner.slug, '/events'));
            timeline.follow(partner.slug);
        }, event.currentTarget), { class: 'small' });

        replace(body,
            h('div', { class: 'ocpi-columns' },
                h('div', {}, handshake.node, tokens.node),
                h('div', {}, pulls.commands,
                    h('section', { class: 'block' },
                        h('div', { class: 'block-head' }, h('h3', { text: 'Eventos OCPI' }), clear),
                        eventsReport.node, timeline.node))),
            pulls.node);
        timeline.refresh().catch(() => {});
    }

    function createTokens(forSlug) {
        const list = h('dl', { class: 'facts' });
        const own = feedback();
        let partner = null;
        let revealed = null;

        const toggle = button('Revelar tokens', async (event) => {
            if (revealed) {
                revealed = null;
                draw();
                return;
            }
            const result = await own.run('Revelar', () => post(partnerURL(forSlug, '/reveal-tokens')), event.currentTarget);
            if (!result) return;
            revealed = result;
            own.clear();
            draw();
        }, { class: 'small' });

        function draw() {
            toggle.textContent = revealed ? 'Ocultar tokens' : 'Revelar tokens';
            const source = revealed || partner;
            replace(list, [['tokenToCallUs', 'Token para chamar a plataforma'], ['tokenExpected', 'Token esperado da plataforma']].map(([key, label]) =>
                h('div', { class: 'wide-fact' }, h('dt', { text: label }),
                    h('dd', { class: 'row tight' }, h('span', { class: 'token', text: source[key] || '—' }),
                        revealed && source[key] ? button('Copiar', () => own.run('Copiar', () => copyText(source[key])), { class: 'small' }) : null))));
        }

        const node = h('section', { class: 'block' },
            h('div', { class: 'block-head' }, h('h3', { text: 'Perfil e tokens' }), toggle), list, own.node);

        return {
            node,
            paint(next) {
                // A rotation makes a revealed pair stale.
                if (partner && (partner.tokenToCallUs !== next.tokenToCallUs || partner.tokenExpected !== next.tokenExpected)) revealed = null;
                partner = next;
                draw();
            },
            hide() {
                revealed = null;
                if (partner) draw();
            },
        };
    }

    function createHandshake(forSlug) {
        const own = feedback();
        const tokenA = h('input', { type: 'password', autocomplete: 'off', spellcheck: false });
        const summary = h('p', { class: 'hint' });
        const endpoints = h('div', { class: 'table-wrap' });

        async function step(label, task, event) {
            const done = await own.run(label, task, event.currentTarget);
            await load().catch(() => {});
            timeline.refresh().catch(() => {});
            return done;
        }

        const versions = button('Consultar versões', (event) => step('Versões', () => post(partnerURL(forSlug, '/handshake/versions')), event));
        const register = button('Registrar', async (event) => {
            const value = tokenA.value.trim();
            if (!value) {
                own.fail({ message: 'Cole o token A entregue pela plataforma.' });
                tokenA.focus();
                return;
            }
            const done = await step('Registro', () => post(partnerURL(forSlug, '/handshake/register'), { tokenA: value }), event);
            if (done) tokenA.value = '';
        }, { class: 'solid' });
        const update = button('Trocar tokens', (event) => step('Atualização do registro', () => put(partnerURL(forSlug, '/handshake/register')), event));
        const unregister = button('Cancelar registro', async (event) => {
            const trigger = event.currentTarget;
            const confirmed = await confirmDialog({
                title: 'Cancelar o registro?',
                body: 'A plataforma apaga as credenciais deste parceiro e os tokens daqui deixam de valer.',
                action: 'Cancelar registro',
            });
            if (confirmed) await step('Cancelamento', () => del(partnerURL(forSlug, '/handshake')), { currentTarget: trigger });
        }, { class: 'danger' });

        const items = [
            h('li', {}, h('div', { class: 'step-body' }, h('strong', { text: 'Descobrir a plataforma' }),
                h('p', { class: 'hint', text: 'Lê /ocpi/versions com o token atual. Opcional: o registro já faz isso.' }), versions)),
            h('li', {}, h('div', { class: 'step-body' }, h('strong', { text: 'Registrar com o token A' }),
                field('Token A', tokenA), register)),
            h('li', {}, h('div', { class: 'step-body' }, h('strong', { text: 'Manter o registro' }),
                h('div', { class: 'row' }, update, unregister))),
        ];

        const node = h('section', { class: 'block' },
            h('h3', { text: 'Handshake' }), summary, h('ol', { class: 'steps' }, items), own.node, endpoints);

        return {
            node,
            paint(partner) {
                const info = partner.handshake;
                const registered = Boolean(info?.registered);
                summary.textContent = registered
                    ? `Registrado na plataforma ${info.cpoCountryCode || '??'}-${info.cpoPartyId || '???'}, OCPI ${info.version}` +
                        (info.registeredAt ? `, em ${new Date(info.registeredAt).toLocaleString('pt-BR')}` : '')
                    : info?.endpoints?.length ? `Versões lidas (${info.version}); falta registrar.` : 'Ainda não registrado.';
                items[0].className = info?.endpoints?.length ? 'done' : '';
                items[1].className = registered ? 'done' : '';
                block(versions, partner.tokenToCallUs ? '' : 'Sem token atual: registre com o token A');
                block(update, registered ? '' : 'Só depois do registro');
                block(unregister, registered ? '' : 'Não há registro para cancelar');
                replace(endpoints, info?.endpoints?.length
                    ? h('table', { class: 'data' },
                        h('thead', {}, h('tr', {}, ['Módulo', 'Papel', 'URL'].map((t) => h('th', { text: t })))),
                        h('tbody', {}, info.endpoints.map((e) => h('tr', {},
                            h('td', { text: e.identifier }), h('td', { text: e.role }), h('td', { class: 'mono path', text: e.url })))))
                    : null);
            },
        };
    }

    function openForm(partner) {
        const editing = Boolean(partner);
        const input = (props = {}) => h('input', { autocomplete: 'off', spellcheck: false, ...props });
        const inputs = {
            slug: input({ required: true, pattern: '[a-z0-9]([a-z0-9\\-]*[a-z0-9])?', readOnly: editing }),
            name: input({ required: true }),
            partyId: input({ required: true, minLength: 3, maxLength: 3 }),
            countryCode: input({ required: true, minLength: 2, maxLength: 2 }),
            ocpiBaseUrl: input({ type: 'url' }),
            publicBaseUrl: input({ type: 'url' }),
            tokenToCallUs: input({ type: 'password', autocomplete: 'new-password' }),
            tokenExpected: input({ type: 'password', autocomplete: 'new-password' }),
        };
        const raw = h('input', { type: 'checkbox', checked: Boolean(partner?.sendRawToken) });
        if (editing) {
            ['slug', 'name', 'partyId', 'countryCode', 'ocpiBaseUrl', 'publicBaseUrl'].forEach((k) => { inputs[k].value = partner[k] || ''; });
            inputs.tokenToCallUs.placeholder = partner.tokenToCallUs || 'nenhum';
            inputs.tokenExpected.placeholder = partner.tokenExpected || 'nenhum';
        } else {
            inputs.countryCode.value = 'BR';
            inputs.ocpiBaseUrl.value = defaults.ocpiBaseUrl || '';
            inputs.publicBaseUrl.value = defaults.publicBaseUrl || '';
        }

        const result = feedback();
        const submit = h('button', { type: 'submit', class: 'btn solid', text: 'Salvar parceiro' });
        const keep = editing ? 'Vazio mantém o atual.' : '';
        const form = h('form', { novalidate: true },
            h('h2', { text: editing ? `Editar ${partner.slug}` : 'Novo parceiro' }),
            h('div', { class: 'grid two' },
                field('Slug', inputs.slug, 'Minúsculas, números e hífens.'), field('Nome', inputs.name),
                field('Party ID', inputs.partyId), field('País', inputs.countryCode)),
            field('URL do OCPI da plataforma', inputs.ocpiBaseUrl, 'Vazio usa o padrão dos Ajustes.'),
            field('URL pública deste simulador', inputs.publicBaseUrl, 'Vazio usa o padrão dos Ajustes.'),
            field('Token para chamar a plataforma', inputs.tokenToCallUs, keep || 'Opcional: o handshake preenche.'),
            field('Token esperado da plataforma', inputs.tokenExpected, keep || 'Vazio gera um aleatório.'),
            h('label', { class: 'check' }, raw, 'Enviar o token sem Base64'),
            result.node,
            h('div', { class: 'row end' }, button('Cancelar', () => dialog.close()), submit));
        const dialog = h('dialog', { class: 'dialog broad', on: { close: () => dialog.remove() } }, form);

        form.addEventListener('submit', async (event) => {
            event.preventDefault();
            const invalid = Object.values(inputs).find((el) => el.willValidate && !el.validity.valid);
            if (invalid) {
                result.fail({ message: `${invalid.closest('label').querySelector('.field-label').textContent}: ${invalid.validationMessage}` });
                invalid.focus();
                return;
            }
            const payload = Object.fromEntries(Object.entries(inputs).map(([k, el]) => [k, el.value.trim()]));
            payload.sendRawToken = raw.checked;
            const saved = await result.run('Salvar', () => (editing
                ? put(partnerURL(partner.slug), payload)
                : post(`${OCPI}/partners`, payload)), submit);
            if (!saved) return;
            dialog.close();
            slug = saved.slug;
            built = '';
            await load().catch((error) => report.fail(error));
            choose(saved.slug);
            report.ok(`Parceiro ${saved.slug} salvo`);
        });

        document.body.append(dialog);
        dialog.showModal();
        (editing ? inputs.name : inputs.slug).focus();
    }

    async function remove(event) {
        const partner = selected();
        const trigger = event.currentTarget;
        const confirmed = await confirmDialog({
            title: `Excluir o parceiro ${partner.slug}?`,
            body: 'O perfil e os tokens são apagados daqui. O registro na plataforma não é cancelado.',
            action: 'Excluir parceiro',
        });
        if (!confirmed) return;
        const done = await report.run(`Excluir ${partner.slug}`, () => del(partnerURL(partner.slug)), trigger);
        if (done === undefined) return;
        slug = '';
        built = '';
        await load().catch((error) => report.fail(error));
    }

    return {
        show(param) {
            if (param) slug = param;
            load().then(() => polling.start(), (error) => report.fail(error));
        },
        hide() {
            polling.stop();
            tokens?.hide();
        },
    };
}
