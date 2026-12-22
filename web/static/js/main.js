// Entry point: routing, theme, connection state and the event stream.
import { onReachability } from './api.js';
import { connectLive } from './live.js';
import { installTooltips, recall, remember, setText, describe } from './dom.js';
import { store, subscribe, loadInfo, loadChargers, select, handleEvent, resync } from './store.js';
import { createFleet } from './fleet.js';
import { createBench } from './bench.js';
import { createTrace } from './trace.js';
import { createOCPI } from './ocpi.js';
import { createPipeline } from './pipeline.js';
import { createSettings } from './settings.js';

const $ = (id) => document.getElementById(id);

const THEMES = ['auto', 'light', 'dark'];
const THEME_LABELS = { auto: 'Tema: sistema', light: 'Tema: claro', dark: 'Tema: escuro' };

function applyTheme(theme) {
    if (theme === 'auto') delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = theme;
    $('themeToggle').textContent = THEME_LABELS[theme];
}

function setupTheme() {
    let theme = recall('theme', 'auto');
    if (!THEMES.includes(theme)) theme = 'auto';
    applyTheme(theme);
    $('themeToggle').addEventListener('click', () => {
        theme = THEMES[(THEMES.indexOf(theme) + 1) % THEMES.length];
        remember('theme', theme);
        applyTheme(theme);
    });
}

let stream = 'connecting';
let backendUp = true;

function renderStatus() {
    const labels = { connecting: 'Conectando…', live: 'Ao vivo', reconnecting: 'Reconectando…', polling: 'Consulta a cada 3 s' };
    const node = $('liveState');
    setText(node, backendUp ? labels[stream] : 'Sem contato');
    node.dataset.state = backendUp ? stream : 'down';

    const banner = $('banner');
    let message = '';
    if (!backendUp) message = 'Sem contato com o simulador. Os dados na tela podem estar velhos; tentando reconectar.';
    else if (stream === 'reconnecting') message = 'Fluxo de eventos interrompido. Reconectando…';
    else if (stream === 'polling') message = 'O fluxo de eventos não abre. Atualizando por consulta a cada 3 s enquanto tenta de novo.';
    banner.hidden = !message;
    setText(banner, message);
}

const views = {
    bancada: { node: $('view-bancada'), api: { show() {}, hide() {} } },
    ocpi: { node: $('view-ocpi') },
    pipeline: { node: $('view-pipeline') },
    ajustes: { node: $('view-ajustes') },
};
let activeView = '';

// Hashes of the previous panel keep working.
const LEGACY = { '#carregador': '#/bancada', '#parceiros': '#/ocpi', '#pipeline': '#/pipeline', '#config': '#/ajustes' };

function route() {
    if (LEGACY[location.hash]) {
        location.replace(LEGACY[location.hash]);
        return;
    }
    const [, name = '', arg = ''] = location.hash.split('/');
    const view = views[name] ? name : 'bancada';
    const param = decodeURIComponentSafe(arg);

    if (view !== activeView) {
        views[activeView]?.api.hide();
        activeView = view;
        Object.entries(views).forEach(([key, entry]) => { entry.node.hidden = key !== view; });
        document.querySelectorAll('[data-view]').forEach((link) => {
            if (link.dataset.view === view) link.setAttribute('aria-current', 'page');
            else link.removeAttribute('aria-current');
        });
    }
    if (view === 'bancada') {
        const wanted = param || recall('charger');
        if (wanted && store.chargers.has(wanted) && wanted !== store.selected) select(wanted);
    }
    views[view].api.show(param);
}

function decodeURIComponentSafe(value) {
    try { return decodeURIComponent(value); } catch { return ''; }
}

async function start() {
    installTooltips();
    setupTheme();

    createFleet($('fleet'));
    createBench($('workspace'));
    createTrace($('trace'));
    views.ocpi.api = createOCPI(views.ocpi.node);
    views.pipeline.api = createPipeline(views.pipeline.node);
    views.ajustes.api = createSettings(views.ajustes.node);

    // A hash change would be read as a route.
    document.querySelector('.skip').addEventListener('click', (event) => {
        event.preventDefault();
        $('main').focus();
    });

    onReachability((up) => {
        backendUp = up;
        renderStatus();
    });
    subscribe((type, id) => {
        if (type !== 'selected' || !id) return;
        remember('charger', id);
        if (activeView === 'bancada') history.replaceState(null, '', `#/bancada/${encodeURIComponent(id)}`);
    });

    // The stored selection is restored before the first list arrives.
    store.selected = location.hash.split('/')[2] || recall('charger');

    window.addEventListener('hashchange', route);
    route();

    try {
        await Promise.all([loadInfo(), loadChargers()]);
        await resync();
    } catch (error) {
        $('banner').hidden = false;
        setText($('banner'), `Não foi possível carregar o painel: ${describe(error)}`);
    }

    connectLive({
        onEvent: handleEvent,
        onStatus: (state) => {
            stream = state;
            renderStatus();
        },
        resync,
    });
}

start();
