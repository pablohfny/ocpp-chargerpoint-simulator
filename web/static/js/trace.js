// The OCPP trace of the selected charger: every frame, paired with its answer.
import { del, chargerURL } from './api.js';
import { h, replace, button, block, feedback, empty, setText, clock, pretty, copyText, number } from './dom.js';
import { store, subscribe, current, clearLog, loadLog } from './store.js';

const PAGE = 300;
const NO_ANSWER_MS = 30000;
const KIND = { 2: 'pedido', 3: 'resposta', 4: 'erro' };

function parse(entry) {
    let frame = null;
    try { frame = JSON.parse(entry.raw); } catch { /* malformed frames are shown as they are */ }
    // Frames over the backend's limit arrive cut, so only the leading type survives.
    const truncated = /\.\.\.\[truncated, \d+ bytes\]$/.test(entry.raw);
    const type = Array.isArray(frame) ? frame[0] : Number(/^\s*\[\s*([234])\s*,/.exec(entry.raw)?.[1] || 0);
    const payload = !frame ? entry.raw : type === 2 ? frame[3] : type === 3 ? frame[2] : type === 4 ? frame.slice(2) : entry.raw;
    const outgoing = entry.direction === 'outgoing';
    // A request and its answer travel in opposite directions under one id.
    const requestOutgoing = type === 2 ? outgoing : !outgoing;
    return { entry, type, payload, truncated, outgoing, key: `${requestOutgoing ? 'o' : 'i'}:${entry.messageId}` };
}

/** verdict is the status a response carries, when it has one. */
function verdict(item) {
    if (item.type === 4) return String(item.payload?.[0] ?? 'CALLERROR');
    if (item.type !== 3) return '';
    const status = item.payload?.status ?? item.payload?.idTagInfo?.status;
    return typeof status === 'string' ? status : '';
}

export function createTrace(root) {
    let items = [];
    let pairs = new Map();
    let rows = new Map();
    let paused = false;
    let buffered = 0;
    let limit = PAGE;
    let direction = 'all';
    let exportFor = '';
    let exportMissing = false;

    const report = feedback();
    const actionFilter = h('select', { 'aria-label': 'Filtrar por ação' });
    const textFilter = h('input', { type: 'search', placeholder: 'Buscar no quadro (/)', 'aria-label': 'Buscar nas mensagens' });
    const directions = [['all', 'Todas'], ['outgoing', 'Enviadas'], ['incoming', 'Recebidas']].map(([value, label]) =>
        h('button', {
            type: 'button', class: 'seg', text: label, 'aria-pressed': String(value === direction),
            on: {
                click: () => {
                    direction = value;
                    directions.forEach((d, i) => d.setAttribute('aria-pressed', String(['all', 'outgoing', 'incoming'][i] === value)));
                    render();
                },
            },
        }));
    const pause = button('Pausar', togglePause, { class: 'small' });
    const clear = button('Limpar', (event) => report.run('Limpar mensagens', async () => {
        await del(chargerURL(store.selected, '/logs'));
        buffered = 0;
        clearLog();
    }, event.currentTarget), { class: 'small' });
    const exportLink = h('a', { class: 'btn small', text: 'Baixar JSONL', hidden: true });
    const older = button('', () => { limit += PAGE; render(true); }, { class: 'wide quiet small' });
    const list = h('ol', { class: 'frames' });
    const placeholder = h('div');
    const scroller = h('div', { class: 'scroller', tabIndex: 0, 'aria-label': 'Mensagens OCPP, da mais antiga para a mais nova' }, older, placeholder, list);

    replace(root,
        h('div', { class: 'trace-head' },
            h('h2', { text: 'Mensagens OCPP' }),
            h('div', { class: 'row tight' }, pause, clear, exportLink)),
        h('div', { class: 'trace-filters' }, h('div', { class: 'segmented', role: 'group', 'aria-label': 'Direção' }, directions), actionFilter, textFilter),
        report.node, scroller);

    actionFilter.addEventListener('change', () => render());
    textFilter.addEventListener('input', () => render());
    // The pane has no height while its view is hidden.
    new ResizeObserver(() => toTail()).observe(scroller);
    document.addEventListener('keydown', (event) => {
        if (event.key !== '/' || root.closest('[hidden]') || event.target.closest?.('input, select, textarea, dialog')) return;
        event.preventDefault();
        textFilter.focus();
    });

    function togglePause() {
        paused = !paused;
        if (paused) {
            paintPause();
            return;
        }
        buffered = 0;
        rebuild();
    }

    function paintPause() {
        setText(pause, paused ? `Retomar (${buffered} novas)` : 'Pausar');
        pause.setAttribute('aria-pressed', String(paused));
    }

    function matches(item) {
        if (direction !== 'all' && item.entry.direction !== direction) return false;
        if (actionFilter.value && item.entry.action !== actionFilter.value) return false;
        const needle = textFilter.value.trim().toLowerCase();
        return !needle || `${item.entry.action} ${item.entry.messageId} ${item.entry.raw}`.toLowerCase().includes(needle);
    }

    function index(item) {
        const pair = pairs.get(item.key) || {};
        if (item.type === 2) pair.request = item;
        else pair.response = item;
        pairs.set(item.key, pair);
    }

    function refreshActions() {
        const chosen = actionFilter.value;
        const names = [...new Set(items.map((i) => i.entry.action).filter(Boolean))].sort();
        const signature = names.join();
        if (actionFilter.dataset.signature === signature) return;
        actionFilter.dataset.signature = signature;
        replace(actionFilter, h('option', { value: '', text: 'Todas as ações' }), names.map((n) => h('option', { value: n, text: n })));
        actionFilter.value = names.includes(chosen) ? chosen : '';
    }

    /** timing is the latency cell, filled on the answer and on the request. */
    function timing(item) {
        const pair = pairs.get(item.key);
        if (pair?.request && pair.response) {
            return `${number(new Date(pair.response.entry.timestamp) - new Date(pair.request.entry.timestamp))} ms`;
        }
        if (item.type !== 2) return '';
        return Date.now() - new Date(item.entry.timestamp) > NO_ANSWER_MS ? 'sem resposta' : 'aguardando';
    }

    function buildRow(item) {
        const { entry } = item;
        const latency = h('span', { class: 'f-latency', text: timing(item) });
        const answer = verdict(item);
        const rejected = item.type === 4 || /reject|invalid|blocked|expired|notsupported|notimplemented/i.test(answer);
        const detail = h('div', { class: 'f-detail', hidden: true });
        const toggle = h('button', {
            type: 'button', class: 'f-line', 'aria-expanded': 'false',
            'aria-label': `${clock(entry.timestamp, true)}, ${item.outgoing ? 'enviada' : 'recebida'}, ${entry.action}, ${KIND[item.type] || 'quadro'} ${answer}`,
        },
            h('time', { class: 'f-time', text: clock(entry.timestamp, true) }),
            h('span', { class: 'f-dir', text: item.outgoing ? '↑' : '↓' }),
            h('span', { class: 'f-action' },
                h('strong', { text: entry.action || '(sem ação)' }),
                item.type === 2 ? null : h('span', { class: rejected ? 'f-verdict bad' : 'f-verdict', text: answer || KIND[item.type] || '' })),
            latency);
        const node = h('li', { class: `frame ${item.outgoing ? 'out' : 'in'} kind-${item.type}${rejected ? ' rejected' : ''}` }, toggle, detail);

        toggle.addEventListener('click', () => {
            const open = detail.hidden;
            if (open && !detail.firstChild) {
                const note = h('span', { class: 'hint', role: 'status' });
                const copy = (label, text) => button(label, () => copyText(text).then(
                    () => setText(note, 'Copiado'), (error) => setText(note, error.message)), { class: 'small' });
                replace(detail,
                    h('p', { class: 'mono hint', text: `${item.outgoing ? 'Carregador → servidor' : 'Servidor → carregador'} | id ${entry.messageId}` }),
                    item.truncated ? h('p', { class: 'hint', text: 'Quadro grande demais: o simulador guardou só o começo.' }) : null,
                    h('pre', { text: pretty(item.payload) }),
                    h('div', { class: 'row tight' },
                        item.truncated ? null : copy('Copiar JSON', pretty(item.payload)), copy('Copiar quadro', entry.raw), note));
            }
            detail.hidden = !open;
            toggle.setAttribute('aria-expanded', String(open));
        });
        const highlight = (on) => {
            const pair = pairs.get(item.key);
            [pair?.request, pair?.response].forEach((other) => rows.get(other)?.node.classList.toggle('paired', on));
        };
        node.addEventListener('pointerenter', () => highlight(true));
        node.addEventListener('pointerleave', () => highlight(false));
        node.addEventListener('focusin', () => highlight(true));
        node.addEventListener('focusout', () => highlight(false));
        rows.set(item, { node, latency });
        return node;
    }

    let follow = true;
    scroller.addEventListener('scroll', () => {
        follow = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 24;
    });
    const toTail = () => { if (follow) scroller.scrollTop = scroller.scrollHeight; };

    function paintChrome(shown, total) {
        older.hidden = total <= shown;
        setText(older, `Mostrar anteriores (${total - shown} ocultas)`);
        let state = null;
        if (!store.selected) state = empty('Sem carregador', 'Selecione ou crie um carregador para ver o tráfego.');
        else if (store.logError) state = empty('Não foi possível ler as mensagens', store.logError.message, button('Tentar de novo', () => loadLog()));
        else if (!items.length) state = empty('Nenhuma mensagem', 'Conecte o carregador: o BootNotification aparece aqui.');
        else if (!total) state = empty('Nada com esse filtro', 'Limpe a busca ou escolha outra ação.');
        replace(placeholder, state);
    }

    function render(toTop = false) {
        follow = !toTop;
        const filtered = items.filter(matches);
        const visible = filtered.slice(-limit);
        rows = new Map();
        replace(list, visible.map(buildRow));
        paintChrome(visible.length, filtered.length);
        if (toTop) scroller.scrollTop = 0;
        toTail();
    }

    function rebuild() {
        items = store.log.map(parse);
        pairs = new Map();
        items.forEach(index);
        refreshActions();
        render();
        paintPause();
    }

    function add(entry) {
        if (paused) {
            buffered += 1;
            paintPause();
            return;
        }
        const item = parse(entry);
        items.push(item);
        if (items.length > 1000) items.shift();
        index(item);
        refreshActions();

        const pair = pairs.get(item.key);
        const request = rows.get(pair?.request);
        if (request) setText(request.latency, timing(pair.request));

        if (!matches(item)) return;
        list.append(buildRow(item));
        while (list.childElementCount > limit) list.firstChild.remove();
        const total = items.filter(matches).length;
        paintChrome(list.childElementCount, total);
        toTail();
    }

    // The export route may be missing on an older backend.
    async function probeExport(id) {
        if (!id || exportMissing) {
            exportLink.hidden = true;
            return;
        }
        const url = chargerURL(id, '/logs/export');
        exportLink.href = url;
        exportLink.download = `ocpp-${id}.jsonl`;
        const abort = new AbortController();
        try {
            const response = await fetch(url, { credentials: 'same-origin', signal: abort.signal });
            exportMissing = response.status === 404 && current()?.id === id;
            exportLink.hidden = !response.ok;
        } catch {
            exportLink.hidden = true;
        } finally {
            abort.abort();
        }
    }

    subscribe((type, detail) => {
        if (type === 'log') add(detail);
        else if (type === 'log-reset') {
            buffered = 0;
            rebuild();
        } else if (type === 'selected') {
            paused = false;
            buffered = 0;
            limit = PAGE;
            report.clear();
        } else if (type === 'charger') {
            block(clear, detail ? '' : 'Sem carregador selecionado');
            block(pause, detail ? '' : 'Sem carregador selecionado');
            if ((detail?.id || '') !== exportFor) {
                exportFor = detail?.id || '';
                probeExport(exportFor);
            }
        }
    });

    // Requests that never got an answer stop saying they are waiting.
    setInterval(() => {
        rows.forEach(({ latency }, item) => {
            if (item.type === 2 && latency.textContent === 'aguardando') setText(latency, timing(item));
        });
    }, 5000);

    rebuild();
}
