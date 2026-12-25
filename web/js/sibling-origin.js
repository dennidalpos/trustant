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

// The origins of the hosts next to the UI: truacp.<domain> for the assistant,
// vite.<domain> for the preview. They come from the address of the page, never
// from a cookie: an app on a sibling host can set cookies for the whole domain,
// and the assistant's frame receives a one-time login token.
(function () {
    window.siblingOrigin = function siblingOrigin(label) {
        const { protocol, hostname, port } = window.location;
        if (!hostname.startsWith('trustant.')) return '';
        const domain = hostname.slice('trustant.'.length);
        return domain ? `${protocol}//${label}.${domain}${port ? ':' + port : ''}` : '';
    };
})();
