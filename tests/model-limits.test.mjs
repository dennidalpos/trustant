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
 * Unit tests for the model limits of the Configure table (web/js/model-limits.js,
 * spec/2a-config.md "Model limits").
 *
 * Run with:  node --test tests/model-limits.test.mjs
 */

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import vm from 'node:vm';

const window = {};
vm.runInNewContext(readFileSync(new URL('../web/js/model-limits.js', import.meta.url), 'utf8'), { window });
const L = window.TrustantModelLimits;
const plain = (value) => JSON.parse(JSON.stringify(value));

test('sizes parse and format without confusing 128000 with 128K', () => {
    assert.equal(L.parseSizeInput('128K'), 131072);
    assert.equal(L.parseSizeInput('128000'), 128000);
    assert.equal(L.parseSizeInput(''), null);
    assert.ok(Number.isNaN(L.parseSizeInput('lots')));
    assert.equal(L.formatSize(131072), '128K');
    assert.equal(L.formatSize(128000), '128000');
    assert.equal(L.formatSize(1048576), '1024K');
});

test('the source tells provider, custom and default apart', () => {
    assert.equal(L.limitSource({}, 'maxToken', false), 'default');
    assert.equal(L.limitSource({ maxToken: 262144, limitsSource: { maxToken: 'provider' } }, 'maxToken', false), 'provider');
    assert.equal(L.limitSource({ maxToken: 131072 }, 'maxToken', false), 'custom');
    assert.equal(L.limitSource({ maxToken: 131072 }, 'maxToken', true), 'provider');
    assert.equal(L.limitSource({ maxInput: 120000 }, 'maxToken', true), 'provider');
});

test('context presets are capped at the provider maximum', () => {
    assert.deepEqual(plain(L.contextPresets(0)).map(p => p.value), ['32K', '64K', '128K', '256K', '512K', '1024K']);
    const capped = plain(L.contextPresets(200000));
    assert.deepEqual(capped.map(p => p.value), ['32K', '64K', '128K', '200000']);
    assert.equal(capped.at(-1).label, 'Provider max (200000)');
    const exact = plain(L.contextPresets(262144));
    assert.equal(exact.at(-1).value, '256K');
    assert.equal(exact.at(-1).label, 'Provider max (262144)');
});

test('output presets stay within the provider maximum and the context', () => {
    assert.deepEqual(plain(L.outputPresets(0, 0)).map(p => p.value), ['4K', '8K', '16K', '32K', '64K', '128K']);
    assert.deepEqual(plain(L.outputPresets(0, 32768)).map(p => p.value), ['4K', '8K', '16K', '32K']);
    const capped = plain(L.outputPresets(65536, 262144));
    assert.deepEqual(capped.map(p => p.value), ['4K', '8K', '16K', '32K', '64K']);
    assert.equal(capped.at(-1).label, 'Provider max (65536)');
});

test('a discovery keeps user values and replaces defaults and provider values', () => {
    const prev = {
        legacyDefault: { maxToken: 128000, maxOutput: 32768 },
        legacyDialog: { maxToken: 131072, maxOutput: 32768 },
        legacyUser: { maxToken: 200000, maxOutput: 16384 },
        typed: { maxToken: 65536, limitsSource: { maxToken: 'user' } },
        oldProvider: { maxToken: 32768, limitsSource: { maxToken: 'provider' } },
        gone: { maxToken: 1 },
    };
    const limits = {
        legacyDefault: { maxToken: 262144, maxOutput: 65536 },
        typed: { maxToken: 1048576 },
        oldProvider: { maxToken: 131072 },
        fresh: { maxToken: 200000 },
    };
    const next = plain(L.mergeDiscovered(prev, ['legacyDefault', 'legacyDialog', 'legacyUser', 'typed', 'oldProvider', 'fresh', 'none'], limits));
    assert.deepEqual(next.legacyDefault, { maxToken: 262144, maxOutput: 65536, limitsSource: { maxToken: 'provider', maxOutput: 'provider' } });
    assert.deepEqual(next.legacyDialog, {});
    assert.deepEqual(next.legacyUser, { maxToken: 200000, maxOutput: 16384 });
    assert.deepEqual(next.typed, { maxToken: 65536, limitsSource: { maxToken: 'user' } });
    assert.deepEqual(next.oldProvider, { maxToken: 131072, limitsSource: { maxToken: 'provider' } });
    assert.deepEqual(next.fresh, { maxToken: 200000, limitsSource: { maxToken: 'provider' } });
    assert.deepEqual(next.none, {});
    assert.equal(next.gone, undefined);
});

test('a typed value is marked as the user\'s and a cleared one returns to the default', () => {
    const entry = { maxToken: 262144, maxInput: 200000, limitsSource: { maxToken: 'provider' } };
    L.setUserLimit(entry, 'maxToken', 131072);
    assert.deepEqual(plain(entry), { maxToken: 131072, maxInput: 200000, limitsSource: { maxToken: 'user' } });
    L.setUserLimit(entry, 'maxToken', null);
    assert.deepEqual(plain(entry), {});
});

test('the provider maximum comes from the last discovery, then from a provider value', () => {
    assert.equal(L.providerMax({ maxToken: 131072, limitsSource: { maxToken: 'user' } }, 'maxToken', { maxToken: 262144 }, false), 262144);
    assert.equal(L.providerMax({ maxToken: 200000, limitsSource: { maxToken: 'provider' } }, 'maxToken', undefined, false), 200000);
    assert.equal(L.providerMax({ maxToken: 131072 }, 'maxToken', undefined, false), 0);
});
