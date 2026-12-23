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

// Files viewer (spec/11-files.md): runs the real script of app.html (web/js/app-page.js)
// against a stub DOM, with fetches resolved by hand to control their order.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const script = fs.readFileSync(new URL('../web/js/app-page.js', import.meta.url), 'utf8');
const start = script.indexOf("let filesCurrentContent = '';");
const end = script.indexOf('async function copyFileContent()');
assert.ok(start > 0 && end > start, 'Files viewer script not found in js/app-page.js');

const tick = () => new Promise((resolve) => setImmediate(resolve));

function element() {
    const classes = new Set();
    let text = '';
    return {
        scrollTop: 0, style: {}, dataset: {},
        get textContent() { return text; },
        // Like a browser: replacing the content resets the scroll position.
        set textContent(value) { text = value; this.scrollTop = 0; },
        appendChild() {}, setAttribute() {},
        classList: {
            add: (c) => classes.add(c),
            remove: (c) => classes.delete(c),
            contains: (c) => classes.has(c),
            toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)),
        },
    };
}

function panel() {
    const elements = {};
    const pending = [];
    const $ = (id) => (elements[id] ??= element());
    const context = vm.createContext({
        appName: 'demo',
        document: { getElementById: $, createElement: element, querySelectorAll: () => [] },
        fetch: (url) => new Promise((resolve, reject) => pending.push({
            url,
            reject,
            reply: (data) => resolve({ ok: true, json: async () => data }),
        })),
    });
    vm.runInContext(script.slice(start, end), context);
    return { $, pending, context };
}

async function withOpenFile() {
    const p = panel();
    p.context.openFile('a.txt');
    p.pending.shift().reply({ content: 'old' });
    await tick();
    p.$('filesContent').scrollTop = 120;
    return p;
}

test('a slow response does not overwrite the file selected after it', async () => {
    const { $, pending, context } = panel();
    context.openFile('a.txt');
    context.openFile('b.txt');
    pending[1].reply({ content: 'B' });
    await tick();
    pending[0].reply({ content: 'A' });
    await tick();
    assert.equal($('filesContent').textContent, 'B');
});

test('a late failure does not overwrite the current file', async () => {
    const { $, pending, context } = panel();
    context.openFile('a.txt');
    context.openFile('b.txt');
    pending[1].reply({ content: 'B' });
    await tick();
    pending[0].reject(new Error('boom'));
    await tick();
    assert.equal($('filesContent').textContent, 'B');
});

test('of two loads of the same file the newer one wins', async () => {
    const { $, pending, context } = panel();
    context.openFile('a.txt');
    context.openFile('a.txt', { refresh: true });
    pending[1].reply({ content: 'new' });
    await tick();
    pending[0].reply({ content: 'old' });
    await tick();
    assert.equal($('filesContent').textContent, 'new');
});

test('Refresh keeps the content and the scroll position', async () => {
    const { $, pending, context } = await withOpenFile();
    context.loadFileTree();
    assert.equal($('filesBody').classList.contains('hidden'), false);
    pending.shift().reply({ files: [{ path: 'a.txt' }] });
    await tick();
    assert.equal($('filesContent').textContent, 'old');
    pending.shift().reply({ content: 'new' });
    await tick();
    assert.equal($('filesContent').textContent, 'new');
    assert.equal($('filesContent').scrollTop, 120);
});

test('Refresh clears a file that was deleted', async () => {
    const { $, pending, context } = await withOpenFile();
    context.loadFileTree();
    pending.shift().reply({ files: [] });
    await tick();
    assert.equal($('filesContent').textContent, '');
    assert.equal($('filesCurrentPath').textContent, 'Select a file');
});
