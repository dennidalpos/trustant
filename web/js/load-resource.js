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

// Load a script or stylesheet on demand, once per URL. Heavy assets used only
// after a click (xterm for the terminal, about 0.5 MB) stay off the page load.
// A failed load is forgotten, so the next call tries again.
(function () {
    const loads = {};

    window.loadResource = function loadResource(url, stylesheet = false) {
        if (loads[url]) return loads[url];
        loads[url] = new Promise((resolve, reject) => {
            const element = document.createElement(stylesheet ? 'link' : 'script');
            if (stylesheet) { element.rel = 'stylesheet'; element.href = url; }
            else element.src = url;
            element.onload = resolve;
            element.onerror = () => {
                element.remove();
                delete loads[url];
                reject(new Error('Could not load ' + url));
            };
            document.head.appendChild(element);
        });
        return loads[url];
    };

    // The terminal needs its stylesheet, xterm itself, then the fit addon,
    // which extends the global xterm defines.
    window.loadTerminalAssets = function loadTerminalAssets() {
        return Promise.all([
            window.loadResource('js/xterm.css', true),
            window.loadResource('js/xterm.min.js').then(() => window.loadResource('js/xterm-addon-fit.min.js'))
        ]);
    };
})();
