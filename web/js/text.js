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

// Text helpers shared by the pages and by the scripts that build markup.
// Load it before them. There is one copy of each on purpose: the pages used to
// carry their own, and not all of them escaped the quotes.
//
//   escapeHtml(value)  text for HTML content and for quoted attribute values
//   jsArg(value)       a string argument of an inline handler
//   maskValue(value)   a secret as shown on the screen
(function (global) {
    'use strict';

    const ENTITIES = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

    // null and undefined give an empty string.
    function escapeHtml(value) {
        return String(value ?? '').replace(/[&<>"']/g, (c) => ENTITIES[c]);
    }

    // A JavaScript literal first, then escaped for the attribute that carries
    // it: HTML escaping alone is undone before the handler is parsed.
    function jsArg(value) {
        return escapeHtml(JSON.stringify(String(value ?? '')));
    }

    // Only the last four characters, and none of a value that short. An empty
    // value stays empty, so a caller can tell it from a hidden one.
    function maskValue(value) {
        const text = String(value ?? '');
        if (text === '') return '';
        return '••••' + (text.length > 4 ? text.slice(-4) : '');
    }

    global.escapeHtml = escapeHtml;
    global.jsArg = jsArg;
    global.maskValue = maskValue;
})(window);
