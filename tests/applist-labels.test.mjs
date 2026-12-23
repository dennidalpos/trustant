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

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const html = readFileSync(new URL('../web/applist.html', import.meta.url), 'utf8');
const script = readFileSync(new URL('../web/js/applist-page.js', import.meta.url), 'utf8');

test('inventory dialog fields have explicit accessible names', () => {
    const labelIds = ['gitPushRepo', 'publishApiHost', 'publishUser', 'publishPassword', 'publishProvisionToken'];
    const sshKeyIds = ['addAppSshKey', 'ownStarterSshKey', 'gitPushSshKey'];

    for (const id of labelIds) {
        assert.match(html, new RegExp('<input\\b[^>]*\\bid="' + id + '"'), id);
        assert.match(html, new RegExp('<label\\b[^>]*\\bfor="' + id + '"[^>]*>\\s*\\S'), id);
    }
    for (const id of sshKeyIds) {
        assert.match(html, new RegExp('<textarea\\b[^>]*\\bid="' + id + '"[^>]*\\baria-label="[^"]+"'), id);
    }
});

test('Open dev goes through the signed-in trustant host when a login is required', () => {
    const body = script.match(/function developmentLink\(appName\) \{[\s\S]*?\n\}/)[0];
    const build = new Function('hostLoginRequired', 'developmentUrl', body + '; return developmentLink;');
    const direct = (name) => 'http://' + name + '.localhost:8910/';

    assert.equal(build(false, direct)('shop'), 'http://shop.localhost:8910/');
    assert.equal(build(true, direct)('shop'), '/auth/host-open?host=shop&next=%2F');
    assert.match(script, /local: developmentLink\(app\.name\)/);
});
