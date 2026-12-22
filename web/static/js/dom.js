// DOM helpers. Everything is built with text nodes and properties, never HTML
// strings, so data from the CSMS, the OCPI platform or the operator stays inert.

/**
 * h builds an element. Props: class, text, dataset, on (event map), reason and
 * any property or attribute. Children may be nodes, strings or nested arrays.
 */
export function h(tag, props = {}, ...children) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props || {})) {
        if (value === undefined || value === null || value === false) continue;
        if (key === 'class') node.className = value;
        else if (key === 'text') node.textContent = value;
        else if (key === 'on') Object.entries(value).forEach(([type, fn]) => node.addEventListener(type, fn));
        else if (key === 'dataset') Object.assign(node.dataset, value);
        else if (key in node && typeof value !== 'string') node[key] = value;
        else node.setAttribute(key, value === true ? '' : value);
    }
    append(node, children);
    return node;
}

export function append(node, children) {
    for (const child of children.flat(Infinity)) {
        if (child === undefined || child === null || child === false) continue;
        node.append(child instanceof Node ? child : document.createTextNode(String(child)));
    }
    return node;
}

export function replace(node, ...children) {
    node.replaceChildren();
    return append(node, children);
}

export function setText(node, value) {
    const text = String(value ?? '');
    if (node.textContent !== text) node.textContent = text;
}

/** setValue leaves alone a field the operator is editing. */
export function setValue(input, value) {
    if (document.activeElement === input || input.dataset.dirty) return;
    const text = value === undefined || value === null ? '' : String(value);
    if (input.value !== text) input.value = text;
}

/** field wraps a control with its label and optional hint. */
export function field(label, control, hint) {
    control.addEventListener('input', () => { control.dataset.dirty = '1'; });
    return h('label', { class: 'field' },
        h('span', { class: 'field-label', text: label }),
        control,
        hint ? h('span', { class: 'hint', text: hint }) : null);
}

export function pristine(...inputs) {
    inputs.forEach((input) => { delete input.dataset.dirty; });
}

/** button builds a button; onClick is ignored while the button is blocked. */
export function button(label, onClick, props = {}) {
    const { class: extra, ...rest } = props;
    const node = h('button', { type: 'button', class: ['btn', extra].filter(Boolean).join(' '), text: label, ...rest });
    if (onClick) {
        node.addEventListener('click', (event) => {
            if (node.getAttribute('aria-disabled') === 'true') {
                event.preventDefault();
                return;
            }
            onClick(event);
        });
    }
    return node;
}

/**
 * block disables a button but keeps it focusable, so the reason can be read
 * with the pointer or the keyboard. An empty reason re-enables it.
 */
export function block(node, reason) {
    if (reason) {
        node.setAttribute('aria-disabled', 'true');
        node.dataset.reason = reason;
    } else {
        node.removeAttribute('aria-disabled');
        delete node.dataset.reason;
    }
}

/** installTooltips shows the reason or hint of the hovered or focused control. */
export function installTooltips() {
    const tip = h('div', { class: 'tooltip', role: 'tooltip', id: 'tooltip', hidden: true });
    document.body.append(tip);
    let owner = null;

    const hide = () => {
        tip.hidden = true;
        owner?.removeAttribute('aria-describedby');
        owner = null;
    };
    const show = (target) => {
        const node = target instanceof Element ? target.closest('[data-reason],[data-tip]') : null;
        if (!node) return hide();
        owner = node;
        tip.textContent = node.dataset.reason || node.dataset.tip;
        tip.hidden = false;
        node.setAttribute('aria-describedby', 'tooltip');
        const box = node.getBoundingClientRect();
        const width = tip.offsetWidth;
        const left = Math.min(Math.max(8, box.left + box.width / 2 - width / 2), window.innerWidth - width - 8);
        const above = box.top - tip.offsetHeight - 6;
        tip.style.left = `${left}px`;
        tip.style.top = `${above > 4 ? above : box.bottom + 6}px`;
    };

    document.addEventListener('pointerover', (e) => show(e.target));
    document.addEventListener('focusin', (e) => show(e.target));
    document.addEventListener('focusout', hide);
    document.addEventListener('keydown', (e) => { if (e.key === 'Escape') hide(); });
    document.addEventListener('scroll', hide, true);
}

/** feedback is the inline pending / ok / error line under a group of actions. */
export function feedback() {
    const node = h('p', { class: 'feedback', role: 'status' });
    let timer = 0;
    const set = (kind, text) => {
        clearTimeout(timer);
        node.className = `feedback ${kind}`;
        node.textContent = text;
        if (kind === 'ok') timer = setTimeout(() => set('', ''), 6000);
    };
    return {
        node,
        pending: (text) => set('pending', text),
        ok: (text) => set('ok', text),
        fail: (error) => set('error', describe(error)),
        clear: () => set('', ''),
        /**
         * run reports one action. It resolves with the result, or undefined
         * after showing the error.
         */
        async run(label, task, trigger) {
            if (trigger?.getAttribute('aria-busy') === 'true') return undefined;
            trigger?.setAttribute('aria-busy', 'true');
            set('pending', `${label}…`);
            try {
                const result = await task();
                set('ok', `${label}: feito`);
                return result === undefined ? true : result;
            } catch (error) {
                set('error', `${label}: ${describe(error)}`);
                return undefined;
            } finally {
                trigger?.removeAttribute('aria-busy');
            }
        },
    };
}

export function describe(error) {
    if (!error) return 'erro desconhecido';
    return error.code ? `${error.code} — ${error.message}` : error.message || String(error);
}

export function empty(title, hint, ...actions) {
    return h('div', { class: 'empty' },
        h('strong', { text: title }),
        hint ? h('p', { text: hint }) : null,
        actions.length ? h('div', { class: 'row' }, actions) : null);
}

/** confirmDialog resolves true only when the operator confirms. */
export function confirmDialog({ title, body, action }) {
    return new Promise((resolve) => {
        const cancel = h('button', { type: 'button', class: 'btn', text: 'Cancelar' });
        const confirm = h('button', { type: 'button', class: 'btn danger solid', text: action });
        const dialog = h('dialog', { class: 'dialog' },
            h('h2', { text: title }),
            h('p', { text: body }),
            h('div', { class: 'row end' }, cancel, confirm));
        let result = false;
        cancel.addEventListener('click', () => dialog.close());
        confirm.addEventListener('click', () => { result = true; dialog.close(); });
        dialog.addEventListener('close', () => { dialog.remove(); resolve(result); });
        document.body.append(dialog);
        dialog.showModal();
        cancel.focus();
    });
}

export async function copyText(text) {
    try {
        await navigator.clipboard.writeText(text);
    } catch {
        // Clipboard API is unavailable over plain HTTP on a non-loopback host.
        const area = h('textarea', { class: 'offscreen', value: text });
        document.body.append(area);
        area.select();
        const copied = document.execCommand('copy');
        area.remove();
        if (!copied) throw new Error('o navegador recusou a cópia');
    }
}

export function pretty(value) {
    if (typeof value === 'string') {
        try { return JSON.stringify(JSON.parse(value), null, 2); } catch { return value; }
    }
    return JSON.stringify(value, null, 2);
}

const clockFormat = new Intl.DateTimeFormat('pt-BR', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });

export function clock(value, millis = false) {
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return '—';
    const base = clockFormat.format(date);
    return millis ? `${base},${String(date.getMilliseconds()).padStart(3, '0')}` : base;
}

export const number = (value, digits = 0) =>
    Number(value || 0).toLocaleString('pt-BR', { minimumFractionDigits: digits, maximumFractionDigits: digits });

export function remember(key, value) {
    try { localStorage.setItem(`sim.${key}`, value); } catch { /* storage is optional */ }
}

export function recall(key, fallback = '') {
    try { return localStorage.getItem(`sim.${key}`) ?? fallback; } catch { return fallback; }
}
