/*
 * Copyright 2025-2026 Nuvolaris Inc
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published
 * by the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */


/**
 * Unit tests for web/js modules that handle untrusted text and polling, without
 * a browser. tests/web-ui-robustness.spec.mjs drives the pages in a real one.
 *
 * Run with:  node --test tests/web-modules.test.mjs
 */

import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { test } from 'node:test';
import vm from 'node:vm';

const read = (path) => readFileSync(new URL('../web/' + path, import.meta.url), 'utf8');
// The scripts moved out of a page, which loads its own after the shared modules.
const PAGE_SCRIPTS = {
    'app.html': 'js/app-page.js',
    'applist.html': 'js/applist-page.js',
    'configure.html': 'js/configure-page.js',
    'index.html': 'js/index-page.js',
};
// A page followed by its own script, for the rules that hold for both.
const readPage = (page) => read(page) + (PAGE_SCRIPTS[page] ? read(PAGE_SCRIPTS[page]) : '');

// ---- sibling-origin.js: the assistant and preview hosts, from the page address

test('the sibling hosts come from the address of the page', () => {
    const originOf = (href) => {
        const window = { location: new URL(href) };
        vm.runInNewContext(read('js/sibling-origin.js'), { window });
        return window.siblingOrigin('truacp');
    };
    assert.equal(originOf('http://trustant.example.test/app.html'), 'http://truacp.example.test');
    assert.equal(originOf('https://trustant.10.0.0.1.nip.io:8910/app.html'), 'https://truacp.10.0.0.1.nip.io:8910');
    for (const other of ['http://localhost:8910/', 'http://trustant/', 'http://demo.example.test/']) {
        assert.equal(originOf(other), '', other);
    }
});

// ---- sanitize-html.js, with a hand-built tree in place of the HTML parser

const HTML = 'http://www.w3.org/1999/xhtml';
const text = (value) => ({ nodeType: 3, nodeValue: value, childNodes: [] });
const element = (localName, attributes = {}, children = [], namespaceURI = HTML) => ({
    nodeType: 1,
    localName,
    namespaceURI,
    attributes: { ...attributes },
    childNodes: children,
    hasAttribute(name) { return Object.hasOwn(this.attributes, name); },
    getAttribute(name) { return this.hasAttribute(name) ? this.attributes[name] : null; },
    setAttribute(name, value) { this.attributes[name] = value; },
    appendChild(child) { this.childNodes.push(child); },
});

function sanitizer(body) {
    const window = {};
    vm.runInNewContext(read('js/sanitize-html.js'), {
        window,
        URL,
        DOMParser: class { parseFromString() { return { body }; } },
        document: {
            createDocumentFragment: () => element('#fragment'),
            createElement: (name) => element(name),
            createTextNode: text,
        },
    });
    return window.TrustantSanitize;
}

const print = (node) => node.nodeType === 3 ? node.nodeValue
    : '<' + [node.localName, ...Object.entries(node.attributes).map(([k, v]) => k + '=' + v)].join(' ') + '>'
        + node.childNodes.map(print).join('') + '</>';

test('links keep only http, https, mailto, relative and fragment targets', () => {
    const { isSafeHref } = sanitizer(element('body'));
    for (const href of ['https://a.test/', 'http://a.test', 'mailto:a@b.test', 'docs/x.md', '/x', '#part', '?q=1', '']) {
        assert.equal(isSafeHref(href), true, href);
    }
    for (const href of [
        'javascript:alert(1)', 'JaVaScRiPt:alert(1)', 'java\nscript:alert(1)', ' \u0001javascript:alert(1)',
        'data:text/html,x', 'vbscript:x', 'blob:https://a.test/1', 'file:///etc/passwd', 'ftp://a.test/', null, undefined,
    ]) {
        assert.equal(isSafeHref(href), false, String(href));
    }
});

test('only listed elements and attributes are copied', () => {
    const { sanitizeHtml } = sanitizer(element('body', {}, [
        element('p', { onclick: 'x', style: 'x', id: 'leftFrame' }, [
            text('a '),
            element('branch', { onmouseover: 'x' }, [text('b '), element('strong', {}, [text('c')])]),
        ]),
        element('a', { href: 'https://a.test/', title: 't', onclick: 'x' }, [text('ok')]),
        element('a', { href: 'javascript:x', target: 'leftFrame' }, [text('bad')]),
        ...['script', 'style', 'iframe', 'form', 'template', 'noscript', 'object', 'textarea']
            .map((name) => element(name, {}, [text(name)])),
        element('svg', {}, [element('a', { href: 'https://a.test/' }, [text('svg')])], 'http://www.w3.org/2000/svg'),
        element('math', {}, [text('math')], 'http://www.w3.org/1998/Math/MathML'),
        element('img', { src: 'https://tracker.test/', alt: 'picture', onerror: 'x' }),
        element('input', { type: 'checkbox', checked: '' }),
        element('input', { type: 'text', onfocus: 'x', autofocus: '' }),
        { nodeType: 8, nodeValue: 'comment', childNodes: [] },
        element('constructor', { href: 'x' }, [text(' end')]),
    ]));
    assert.equal(print(sanitizeHtml('')), '<#fragment>'
        + '<p>a b <strong>c</></>'
        + '<a title=t href=https://a.test/ target=_blank rel=noopener noreferrer>ok</>'
        + '<a>bad</>'
        + 'picture\u2611  end</>');
});

// ---- github-account.js

function githubForm(responses) {
    const timers = [];
    const node = () => ({ textContent: '', innerHTML: '', classList: { toggle() {} } });
    const nodes = {};
    const window = {};
    vm.runInNewContext(read('js/github-account.js'), {
        window,
        document: { getElementById: (id) => (nodes[id] ??= node()) },
        fetch: (url, options) => responses(url, options),
        setTimeout: (fn) => timers.push(fn),
        clearTimeout: () => {},
    });
    const form = new window.GitHubAccountForm(node(), { globalName: 'form' });
    return { form, timers };
}

const connecting = (url) => ({
    ok: true,
    json: async () => url.endsWith('/login') ? { state: 'connecting', code: 'X' } : { available: true },
});

test('the GitHub form polls while a login is pending', async () => {
    const { form, timers } = githubForm(async (url) => connecting(url));
    await form.load();
    assert.equal(timers.length, 1);
    await form.load();
    assert.equal(timers.length, 2);
});

test('closing the GitHub form stops a load or a login start already running', async () => {
    let release;
    const gate = new Promise((resolve) => { release = resolve; });
    const { form, timers } = githubForm(async (url) => {
        await gate;
        return connecting(url);
    });
    const loading = form.load();
    const starting = form.startLogin();
    form.stopPolling();
    release();
    await Promise.all([loading, starting]);
    assert.equal(timers.length, 0);
    // Opening it again resumes.
    await form.load();
    assert.equal(timers.length, 1);
});

// ---- text.js: the only escaping and masking helpers

function textHelpers() {
    const window = {};
    vm.runInNewContext(read('js/text.js'), { window });
    return window;
}

test('escapeHtml covers content and quoted attributes', () => {
    const { escapeHtml } = textHelpers();
    assert.equal(escapeHtml(`<b a="1" c='2'>&amp;`), '&lt;b a=&quot;1&quot; c=&#39;2&#39;&gt;&amp;amp;');
    assert.deepEqual([null, undefined, '', 0, false].map(escapeHtml), ['', '', '', '0', 'false']);
});

test('jsArg gives a literal that survives the attribute it is written in', () => {
    const { jsArg } = textHelpers();
    assert.equal(jsArg(`a'b"c`), '&quot;a&#39;b\\&quot;c&quot;');
    assert.equal(jsArg(null), '&quot;&quot;');
});

test('maskValue shows at most the last four characters', () => {
    const { maskValue } = textHelpers();
    assert.equal(maskValue('sk-1234567890'), '••••7890');
    assert.deepEqual(['abcd', 'abcde'].map(maskValue), ['••••', '••••bcde']);
    assert.deepEqual(['', null, undefined].map(maskValue), ['', '', '']);
});

test('pages and modules take the text helpers from text.js, loaded first', () => {
    const web = new URL('../web/', import.meta.url);
    const pages = readdirSync(web).filter((name) => name.endsWith('.html'));
    const modules = readdirSync(new URL('js/', web))
        .filter((name) => name.endsWith('.js') && !name.endsWith('.min.js') && name !== 'text.js');
    const pageScripts = Object.values(PAGE_SCRIPTS);
    const users = modules.filter((name) => !pageScripts.includes('js/' + name) && /\b(?:escapeHtml|jsArg|maskValue)\b/.test(read('js/' + name)));
    assert.deepEqual(users.sort(), ['bind.js', 'envtable.js', 'shared.js']);
    for (const path of [...pages, ...modules.map((name) => 'js/' + name)]) {
        assert.doesNotMatch(read(path), /function (?:escape(?:html|attr)|jsArg|mask\w*Value)\b/i, path);
    }
    for (const page of pages) {
        const source = readPage(page);
        const at = source.indexOf('<script src="js/text.js"></script>');
        const uses = source.search(/\b(?:escapeHtml|jsArg|maskValue)\(|<script src="js\/(?:bind|envtable|shared)\.js"/);
        if (uses >= 0) assert.ok(at >= 0 && at < uses, page + ' must load js/text.js first');
    }
});

// ---- markup conventions

test('inline handlers never quote an escaped value by hand', () => {
    // HTML escaping is undone before the handler is parsed, so a quote in the
    // value would end the JavaScript string: jsArg() builds the whole literal.
    // Handlers passed as strings, as to actionButton(), are template literals:
    // the second pattern catches a call such as `fn('${escapeX(...)}')` there.
    const web = new URL('../web/', import.meta.url);
    const paths = [
        ...readdirSync(web).filter((name) => name.endsWith('.html')),
        ...readdirSync(new URL('js/', web)).filter((name) => name.endsWith('.js')).map((name) => 'js/' + name),
    ];
    assert.ok(paths.includes('applist.html') && paths.includes('js/shared.js'), paths.join(', '));
    for (const path of paths) {
        const source = read(path);
        assert.doesNotMatch(source, /\bon[a-z]+="[^"]*'\$\{escape/i, path);
        assert.doesNotMatch(source, /\w+\('\$\{escape/, path);
    }
});

test('dialogs mounted by scripts use the scrim that modal-a11y.js watches', () => {
    for (const path of ['js/bind.js', 'js/shared.js']) {
        const source = read(path);
        const dialogs = source.match(/id="\$\{prefix\}Modal" class="[^"]*"/g);
        assert.ok(dialogs.length > 0, path);
        for (const dialog of dialogs) assert.match(dialog, /\bnu-modal-scrim\b/, path);
    }
    for (const page of ['applist.html', 'appconfig.html']) {
        assert.match(read(page), /<script src="js\/modal-a11y\.js" defer>/, page);
    }
});

// ---- page-notice.js: outcomes in the page instead of alert() (#235)

const PAGES = ['app.html', 'appconfig.html', 'applist.html', 'configure.html', 'index.html'];
// Strips comments so a note mentioning alert() is not taken for a call. Not a
// sanitizer: the loop only keeps a comment rebuilt by a removal from staying.
const withoutComments = (source) => {
    let text = source;
    let previous;
    do {
        previous = text;
        text = text.replace(/\/\*[^]*?\*\//g, '').replace(/<!--[^]*?-->/g, '');
    } while (text !== previous);
    return text.replace(/(^|[^:'"`\\])\/\/.*$/gm, '$1');
};

test('pages and their modules report outcomes without alert()', () => {
    const modules = ['js/bind.js', 'js/envtable.js', 'js/github-account.js', 'js/shared.js'];
    for (const path of [...PAGES, ...Object.values(PAGE_SCRIPTS), ...modules]) {
        assert.doesNotMatch(withoutComments(read(path)), /(^|[^.\w])alert\(/m, path);
    }
    for (const page of PAGES) {
        assert.match(read(page), /<script src="js\/page-notice\.js"><\/script>/, page);
    }
});

test('a page loads its own script once, as a classic script after every shared one', () => {
    for (const [page, script] of Object.entries(PAGE_SCRIPTS)) {
        const tags = read(page).match(/<script\b[^>]*>/g);
        assert.equal(tags.at(-1), `<script src="${script}">`, page);
        assert.equal(tags.filter((tag) => tag.includes(script)).length, 1, page);
    }
});

function fakeDocument() {
    const byId = new Map();
    const make = (tag) => {
        const classes = new Set();
        const node = {
            tag, id: '', textContent: '', dataset: {}, attributes: {}, children: [], listeners: {},
            classList: {
                add: (...c) => c.forEach((x) => classes.add(x)),
                remove: (...c) => c.forEach((x) => classes.delete(x)),
                toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)),
                contains: (c) => classes.has(c),
            },
            set className(value) { classes.clear(); value.split(/\s+/).filter(Boolean).forEach((c) => classes.add(c)); },
            setAttribute(name, value) { this.attributes[name] = value; },
            addEventListener(type, fn) { this.listeners[type] = fn; },
            append(...nodes) { nodes.forEach((n) => this.appendChild(n)); },
            appendChild(n) { this.children.push(n); const walk = (x) => { if (x.id) byId.set(x.id, x); x.children.forEach(walk); }; walk(n); },
        };
        return node;
    };
    const body = make('body');
    const document = {
        body, readyState: 'complete', modalOpen: false,
        createElement: make,
        getElementById: (id) => byId.get(id) || null,
        querySelector: () => (document.modalOpen ? {} : null),
        addEventListener() {},
    };
    return document;
}

function loadPageNotice(document, stored = {}) {
    const store = { ...stored };
    const sessionStorage = {
        getItem: (k) => (k in store ? store[k] : null),
        setItem: (k, v) => { store[k] = String(v); },
        removeItem: (k) => { delete store[k]; },
    };
    const window = {};
    vm.runInNewContext(read('js/page-notice.js'), { window, document, sessionStorage, JSON, String });
    return { window, store };
}

test('page notice creates a floating, dismissible line and replaces it', () => {
    const document = fakeDocument();
    const { window } = loadPageNotice(document);
    window.showPageNotice('Failed to save: boom', 'error');
    const box = document.getElementById('pageNotice');
    assert.equal(document.getElementById('pageNoticeText').textContent, 'Failed to save: boom');
    assert.ok(box.classList.contains('nu-page-notice-floating'));
    assert.ok(box.classList.contains('nu-feedback-error'));
    assert.equal(box.attributes.role, 'alert');

    window.showPageNotice('Configuration saved');
    assert.equal(document.getElementById('pageNoticeText').textContent, 'Configuration saved');
    assert.ok(box.classList.contains('nu-feedback-success'));
    assert.ok(!box.classList.contains('nu-feedback-error'));
    assert.equal(box.attributes.role, 'status');

    document.getElementById('pageNoticeClose').listeners.click();
    assert.ok(box.classList.contains('hidden'));
});

test('an in-flow page notice floats only while a modal is open', () => {
    const document = fakeDocument();
    const inflow = document.createElement('div');
    inflow.id = 'pageNotice';
    const text = document.createElement('p');
    text.id = 'pageNoticeText';
    inflow.appendChild(text);
    document.body.appendChild(inflow);
    const { window } = loadPageNotice(document);

    window.showPageNotice('Shared', 'success');
    assert.ok(!inflow.classList.contains('nu-page-notice-floating'));
    document.modalOpen = true;
    window.showPageNotice('Failed to change the shared variable', 'error');
    assert.ok(inflow.classList.contains('nu-page-notice-floating'));
});

test('a notice kept across navigation is shown once on the next page', () => {
    const first = loadPageNotice(fakeDocument());
    first.window.showPageNoticeAfterNavigation('Connected. 3 models found', 'success');

    const document = fakeDocument();
    const next = loadPageNotice(document, first.store);
    assert.equal(document.getElementById('pageNoticeText').textContent, 'Connected. 3 models found');
    assert.deepEqual(next.store, {});
});

// ---- Design tokens and asset loading (UI/UX pass 2026-12-09)

const RAW_PALETTE = /(?<![\w-])(?:hover:|focus:)?(?:text|bg|border|ring|fill|stroke|from|to|divide|outline|placeholder)-(?:red|green|gray|blue|yellow|amber|indigo|slate|emerald|orange|purple|teal|zinc|neutral|sky|rose|lime|cyan|violet|pink|fuchsia|stone)-\d+(?:\/\d+)?(?![\w-])/;

test('pages and their modules use the colour tokens, not the raw Tailwind palette', () => {
    const modules = ['js/bind.js', 'js/envtable.js', 'js/shared.js', 'js/github-account.js',
        'js/ollama-instances.js', 'js/ollama-local.js', 'js/model-limits.js', 'js/page-notice.js', 'js/text.js'];
    for (const path of [...PAGES, ...Object.values(PAGE_SCRIPTS), 'debug.html', 'login.html', ...modules]) {
        const match = withoutComments(read(path)).match(RAW_PALETTE);
        assert.equal(match, null, `${path}: ${match && match[0]} — use a --nu-* token`);
    }
});

test('the redeploy and clean status pages carry no hard-coded colours', () => {
    const page = read('js/app-page.js');
    const start = page.indexOf('function statusPage(');
    assert.ok(start > 0, 'statusPage() not found');
    const builder = page.slice(start, page.indexOf('async function redeploy()', start));
    assert.doesNotMatch(builder, /#[0-9a-fA-F]{3,8}\b/);
    assert.match(builder, /var\(--nu-brand\)/);
    assert.equal((page.match(/rf\.srcdoc = `/g) || []).length, 0, 'every status page goes through statusPage()');
});

test('the editor loads xterm only when the terminal opens', () => {
    const head = read('app.html').split('</head>')[0];
    assert.doesNotMatch(head, /xterm/);
    assert.match(head, /<script src="js\/load-resource\.js"><\/script>/);
});
