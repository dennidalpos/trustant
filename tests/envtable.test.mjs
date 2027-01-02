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
 * Unit tests for the environment table (web/js/envtable.js): the values posted
 * for imported rows (spec/19-import.md) and the escaping of rendered cells.
 *
 * Run with:  node --test tests/envtable.test.mjs
 */

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

// In the order the pages load them.
const SOURCE = ['text.js', 'envtable.js']
    .map((name) => readFileSync(new URL('../web/js/' + name, import.meta.url), 'utf8')).join('\n');

// Values built inside the vm context are not reference-equal to local ones.
const plain = (v) => JSON.parse(JSON.stringify(v));

const reply = (data) => ({ ok: true, json: async () => plain(data), text: async () => '' });

/** Loads a table over a fake server: `state` holds the appconfig answer. */
async function table(state, resolution) {
    const posts = [];
    const tbody = { innerHTML: '', querySelectorAll: () => [] };
    const window = {};
    vm.runInNewContext(SOURCE, {
        window,
        document: { getElementById: () => tbody },
        alert: (message) => { throw new Error(message); },
        fetch: async (url, options) => {
            if (!options) return reply(state);
            posts.push({ url, body: JSON.parse(options.body) });
            return reply(resolution ? { resolutions: [resolution] } : {});
        },
    });
    const env = new window.EnvTable({ appName: 'consumer', tbodyId: 'env' });
    await env.load();
    return { env, posts, tbody };
}

const importRow = (over = {}) => ({
    name: 'EXT_URL', dev_value: 'db://billing', prod_value: '', imported: true,
    source: 'BILLING__DB', matches: ['BILLING__DB', 'CRM__DB'], ...over,
});

test('quotes cannot close the value attribute', async () => {
    const { tbody } = await table({ vars: [{ name: 'A', dev_value: `"x" onfocus='y' <b>&`, prod_value: '' }] });
    assert.ok(tbody.innerHTML.includes('value="&quot;x&quot; onfocus=&#39;y&#39; &lt;b&gt;&amp;"'));
});

test('rows are posted with the values they were loaded with', async () => {
    const { env, posts } = await table({ vars: [importRow()] });
    env.update(0, 'prod_value', 'typed');
    await env.save();
    const [row] = posts[0].body.vars;
    assert.deepEqual([row.dev_value, row.dev_loaded], ['db://billing', 'db://billing']);
    assert.deepEqual([row.prod_value, row.prod_loaded], ['typed', '']);

    // The saved value is the baseline of the next save.
    await env.save();
    assert.equal(posts[1].body.vars[0].prod_loaded, 'typed');
});

test('a re-pointed import is posted with the value of the new producer', async () => {
    const state = { prod_host: 'https://prod.example.test', vars: [importRow({ prod_value: 'db://billing-prod', prod_source: 'BILLING__DB' })] };
    const { env, posts } = await table(state, { name: 'EXT_URL', source: 'CRM__DB', value: 'db://crm' });
    state.vars = [importRow({ dev_value: 'db://crm', source: 'CRM__DB', prod_value: 'db://crm-prod', prod_source: 'CRM__DB' })];
    await env.setImportSource(0, 'CRM__DB');
    await env.save();

    assert.deepEqual(posts[0].body, { choices: { EXT_URL: 'CRM__DB' } });
    const [row] = posts[1].body.vars;
    assert.deepEqual([row.source, row.dev_value, row.dev_loaded], ['CRM__DB', 'db://crm', 'db://crm']);
    // Production follows development unless it was edited.
    assert.deepEqual([row.prod_source, row.prod_value, row.prod_loaded], ['CRM__DB', 'db://crm-prod', 'db://crm-prod']);
});

test('re-pointing development keeps a production value being edited', async () => {
    const state = { prod_host: 'https://prod.example.test', vars: [importRow({ prod_value: 'db://billing-prod' })] };
    const { env } = await table(state, { name: 'EXT_URL', source: 'CRM__DB', value: 'db://crm' });
    env.update(0, 'prod_value', 'typed');
    state.vars = [importRow({ prod_value: 'db://crm-prod' })];
    await env.setImportSource(0, 'CRM__DB');
    assert.equal(env.vars[0].prod_value, 'typed');
    assert.equal(env.vars[0].prod_loaded, 'db://billing-prod');
});

test('a renamed row has no loaded values', async () => {
    const { env, posts } = await table({ vars: [{ name: 'OLD', dev_value: 'x', prod_value: '' }] });
    env.update(0, 'name', 'NEW');
    await env.save();
    const [row] = posts[0].body.vars;
    assert.equal(row.name, 'NEW');
    assert.ok(!('dev_loaded' in row) && !('prod_loaded' in row));
});

const defaultsState = () => ({ defaults_editable: true, vars: [
    { name: 'GREETING', dev_value: '', prod_value: '', default_value: 'hello' },
    { name: 'NOTE', dev_value: '', prod_value: '', default_value: '' },
] });

test('the default column is drawn only where it is asked for', async () => {
    const { env, tbody } = await table(defaultsState());
    assert.ok(!tbody.innerHTML.includes('default value'));
    assert.deepEqual(plain(env.missingNames()), []);
    env.showDefault = true;
    env.render();
    assert.ok(tbody.innerHTML.includes('aria-label="GREETING default value"'));
    env.defaultsEditable = false;
    env.render();
    assert.ok(!tbody.innerHTML.includes('default value'));
    assert.ok(tbody.innerHTML.includes('hello'));
});

test('a default is enough, and becomes the development value as on the server', async () => {
    const { env, posts } = await table(defaultsState());
    await env.save();
    assert.deepEqual(posts[0].body.vars.map((v) => v.default_value), ['hello', '']);
    assert.deepEqual([env.vars[0].dev_value, env.vars[0].dev_loaded], ['hello', 'hello']);
    assert.equal(env.hasUnsavedChanges(), false);
});

test('a row without a default posts none, and one that was removed is forgotten', async () => {
    const { env, posts } = await table({ defaults_editable: true, vars: [
        { name: 'A', dev_value: 'x', prod_value: '' },
        { name: 'B', dev_value: 'y', prod_value: '', default_value: 'old' },
    ] });
    env.update(1, 'default_value', '');
    await env.save();
    assert.ok(!('default_value' in posts[0].body.vars[0]));
    assert.equal(posts[0].body.vars[1].default_value, '');
    assert.ok(!('default_value' in env.vars[1]));
});

test('a renamed optional variable needs a value', async () => {
    const { env, posts } = await table(defaultsState());
    env.update(1, 'name', 'OTHER');
    await assert.rejects(env.save(), /OTHER has no value/);
    assert.equal(posts.length, 0);
});

test('a default without a name is refused', async () => {
    const { env, posts } = await table(defaultsState());
    env.vars.push({ name: '', dev_value: '', prod_value: '', default_value: 'x' });
    await assert.rejects(env.save(), /no name/);
    assert.equal(posts.length, 0);
});
