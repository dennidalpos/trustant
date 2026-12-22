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

// Shared editable environment-variable table.
//
// app.html (modal) and appconfig.html (full page) both edit the same
// apps.<name>.development / .production config through POST /api/appconfig/<name>.
// They used to carry independent copies of the render/edit/save logic, which is
// how the modal ended up read-only while the page was editable. This module is
// the single implementation; each host supplies only its own element ids.
//
// Rows flagged `readonly` (the fixed OPS_* keys) keep a static Development value
// because the server regenerates it on every launch — editing it would be lost.
(function (global) {
    'use strict';

    // Outcome or warning of a change, as a line in the page (js/page-notice.js)
    // rather than alert(), which holds the page and blocks automated browsers
    // (#235). Without the module the message goes to the console.
    function pageNotice(message, kind) {
        if (typeof global.showPageNotice === 'function') global.showPageNotice(message, kind);
        else if (typeof console !== 'undefined') console.warn(message);
    }

    // Quotes included: the result is also used inside value="..." attributes.
    function escapeHtml(text) {
        return String(text === undefined || text === null ? '' : text).replace(/[&<>"']/g, (c) => ({
            '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
        }[c]));
    }

    // The production password of an app is shown like the other secrets of the
    // UI: only its last characters, and as a password field when it is edited.
    function isSecret(v) {
        return v.name === 'OPS_PASSWORD';
    }

    function maskValue(value) {
        const text = value === undefined || value === null ? '' : String(value);
        if (text === '') return '';
        if (text.length <= 4) return '••••';
        return '••••' + text.slice(-4);
    }

    function stripInlineComment(value) {
        let quote = '';
        for (let i = 0; i < value.length; i++) {
            const ch = value[i];
            if (quote) {
                if (ch === quote && value[i - 1] !== '\\') quote = '';
                continue;
            }
            if (ch === '"' || ch === "'") {
                quote = ch;
                continue;
            }
            if (ch === '#' && (i === 0 || /\s/.test(value[i - 1]))) {
                return value.slice(0, i).trimEnd();
            }
        }
        return value.trimEnd();
    }

    function unquoteEnvValue(value) {
        const trimmed = value.trim();
        if (trimmed.length >= 2 && trimmed[0] === '"' && trimmed[trimmed.length - 1] === '"') {
            return trimmed.slice(1, -1)
                .replace(/\\n/g, '\n')
                .replace(/\\r/g, '\r')
                .replace(/\\t/g, '\t')
                .replace(/\\"/g, '"')
                .replace(/\\\\/g, '\\');
        }
        if (trimmed.length >= 2 && trimmed[0] === "'" && trimmed[trimmed.length - 1] === "'") {
            return trimmed.slice(1, -1).replace(/\\'/g, "'");
        }
        return stripInlineComment(trimmed).trim();
    }

    function parseEnvText(text) {
        const parsed = [];
        const seen = new Set();
        text.split(/\r?\n/).forEach((rawLine) => {
            let line = rawLine.trim();
            if (!line || line.startsWith('#')) return;
            if (line.startsWith('export ')) line = line.slice(7).trimStart();
            const eq = line.indexOf('=');
            if (eq <= 0) return;
            const name = line.slice(0, eq).trim();
            if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return;
            const value = unquoteEnvValue(line.slice(eq + 1));
            if (seen.has(name)) {
                const existing = parsed.find((item) => item.name === name);
                if (existing) existing.value = value;
            } else {
                parsed.push({ name, value });
                seen.add(name);
            }
        });
        return parsed;
    }

    // A variable is missing when it is declared but has no development value.
    // Fixed rows never count: the server supplies those itself on every launch.
    function isMissing(v) {
        return !v.readonly && !(v.dev_value || '').trim();
    }

    // A value typed in a row that has no name yet: it cannot be saved, and it
    // must not be dropped either. A row with neither holds nothing to lose.
    function isNameless(v) {
        return !(v.name || '').trim() &&
            Boolean((v.dev_value || '').trim() || (v.prod_value || '').trim());
    }

    // The server refuses the row with the same words (namelessVariableError). The
    // message gives the position of the row, from 0 here, never its value.
    function namelessMessage(index) {
        return `Variable ${index + 1} has a value but no name. ` +
            'Give it a name or remove the row. Nothing was saved.';
    }

    // Goes under the name field, which must be the first input of its row.
    const NAME_ERROR_HTML = '<p data-name-error role="alert" class="hidden mt-1 text-xs text-[color:var(--nu-danger)]">Give this variable a name, or remove the row.</p>';

    // Shows or clears the message of each row; isWrong(i) says which to show. In
    // place: a render would take the focus from the input being edited.
    function markNameErrors(tbody, isWrong) {
        tbody.querySelectorAll('tr').forEach((tr, i) => {
            const message = tr.querySelector('[data-name-error]');
            if (!message) return;
            const wrong = isWrong(i);
            message.classList.toggle('hidden', !wrong);
            const input = tr.querySelector('input');
            input.classList.toggle('border-[color:var(--nu-danger)]', wrong);
            if (wrong) input.setAttribute('aria-invalid', 'true');
            else input.removeAttribute('aria-invalid');
        });
    }

    // Records the values as the server knows them. Posted with the row, they tell
    // the server which cells the user edited: the binding of an untouched import
    // is kept even if its shared value changed meanwhile.
    function markLoaded(v, devValue, prodValue) {
        v.dev_loaded = devValue || '';
        v.prod_loaded = prodValue || '';
    }

    function EnvTable(options) {
        this.appName = options.appName;
        this.tbody = document.getElementById(options.tbodyId);
        this.columns = options.columns || 4;
        this.onChange = options.onChange || function () {};
        // Only flag empty rows once the caller knows the app actually declares
        // them as required, so an ordinary blank row is not painted as an error.
        this.highlightMissing = Boolean(options.highlightMissing);
        // A table-level read-only view: every cell renders as text and every
        // mutator is inert. Used by the workbench Env modal, which shows what a
        // launched app received — editing lives in the app list's Env action.
        this.readOnly = Boolean(options.readOnly);
        this.vars = [];
        this.savedSnapshot = '[]';
        this.localEnvKeys = [];
        // False until the server's rows are here: a save posts the whole table,
        // so an empty one would erase the variables of the app.
        this.loaded = false;
        // Rows the last save refused because they have a value and no name.
        this.nameErrors = new Set();
    }

    const NOT_LOADED = 'The variables are not loaded yet. Wait for the table, or reload the page.';

    EnvTable.prototype.load = async function () {
        this.loaded = false;
        this.nameErrors.clear();
        const resp = await fetch(`/api/appconfig/${encodeURIComponent(this.appName)}`);
        if (!resp.ok) {
            throw new Error(await resp.text());
        }
        const data = await resp.json();
        this.vars = data.vars || [];
        this.vars.forEach((v) => markLoaded(v, v.dev_value, v.prod_value));
        this.localEnvKeys = data.localenv_keys || [];
        this.prodHost = data.prod_host || '';
        this.savedSnapshot = JSON.stringify(this.vars);
        this.loaded = true;
        this.render();
        return data;
    };

    EnvTable.prototype.missingNames = function () {
        return this.vars.filter(isMissing).map((v) => v.name).filter(Boolean);
    };

    EnvTable.prototype.setHighlightMissing = function (on) {
        this.highlightMissing = Boolean(on);
        this.render();
    };

    EnvTable.prototype.render = function () {
        if (!this.tbody) return;
        if (this.vars.length === 0) {
            this.tbody.innerHTML = `<tr><td colspan="${this.columns}" class="text-center py-4 text-[color:var(--nu-muted)]">No variables</td></tr>`;
            this.onChange(this);
            return;
        }

        const id = this.instanceId();
        this.tbody.innerHTML = this.vars.map((v, i) => {
            const flag = this.highlightMissing && isMissing(v);
            const devClass = flag ? 'nu-input w-full px-2 py-1 text-xs border-[color:var(--nu-danger)]' : 'nu-input w-full px-2 py-1 text-xs';
            const label = escapeHtml(v.name || `Variable ${i + 1}`);
            const secret = isSecret(v);
            const shown = (value) => escapeHtml(secret ? maskValue(value) : value);
            const valueType = secret ? 'type="password" autocomplete="new-password"' : 'type="text"';

            const nameField = (this.readOnly || v.readonly || v.fixed)
                ? `<span class="nu-code text-xs">${escapeHtml(v.name)}</span>`
                : `<input type="text" value="${escapeHtml(v.name)}" onchange="${id}.update(${i}, 'name', this.value)"
                    aria-label="Variable ${i + 1} name" class="nu-input nu-code w-full px-2 py-1 text-xs">
                    ${NAME_ERROR_HTML}`;

            // An imported variable takes its value from a shared variable another
            // application exports, so it is re-pointed with a pull-down rather
            // than retyped. Editing the text would break the binding silently.
            let devField;
            if (v.imported && v.matches && v.matches.length && !this.readOnly) {
                const options = ['<option value="">Choose a shared variable…</option>'].concat(
                    v.matches.map((m) => {
                        const sel = m === v.source ? ' selected' : '';
                        return `<option value="${escapeHtml(m)}"${sel}>${escapeHtml(m)}</option>`;
                    })
                ).join('');
                devField = `<select onchange="${id}.setImportSource(${i}, this.value)"
                    aria-label="${label} development shared variable" class="nu-input nu-code w-full px-2 py-1 text-xs">${options}</select>`;
            } else if (this.readOnly || v.readonly) {
                devField = `<span class="text-xs text-[color:var(--nu-muted)]">${shown(v.dev_value)}</span>`;
            } else {
                devField = `<input ${valueType} value="${escapeHtml(v.dev_value)}" onchange="${id}.update(${i}, 'dev_value', this.value)"
                    aria-label="${label} development value" class="${devClass}">`;
            }

            // Same pull-down for production, fed by the production host's pool.
            let prodField;
            if (v.prod_matches && v.prod_matches.length && !this.readOnly) {
                const options = ['<option value="">Choose a shared variable…</option>'].concat(
                    v.prod_matches.map((m) => {
                        const sel = m === v.prod_source ? ' selected' : '';
                        return `<option value="${escapeHtml(m)}"${sel}>${escapeHtml(m)}</option>`;
                    })
                ).join('');
                prodField = `<select onchange="${id}.setProdImportSource(${i}, this.value)"
                    aria-label="${label} production shared variable" class="nu-input nu-code w-full px-2 py-1 text-xs">${options}</select>`;
            } else if (this.readOnly) {
                prodField = `<span class="text-xs text-[color:var(--nu-muted)]">${shown(v.prod_value)}</span>`;
            } else {
                prodField = `<input ${valueType} value="${escapeHtml(v.prod_value)}" onchange="${id}.update(${i}, 'prod_value', this.value)"
                    aria-label="${label} production value" class="nu-input w-full px-2 py-1 text-xs">`;
            }

            const removeBtn = (this.readOnly || v.readonly || v.fixed)
                ? ''
                : `<button onclick="${id}.remove(${i})" class="nu-btn nu-btn-danger nu-btn-compact">Remove</button>`;

            return `
                <tr>
                    <td>${nameField}</td>
                    <td>${devField}</td>
                    <td>${prodField}</td>
                    <td class="text-right">${removeBtn}</td>
                </tr>`;
        }).join('');
        this.showNameErrors();
        this.onChange(this);
    };

    // Shows or clears the message next to each row the last save refused.
    EnvTable.prototype.showNameErrors = function () {
        markNameErrors(this.tbody, (i) =>
            this.nameErrors.has(this.vars[i]) && isNameless(this.vars[i]));
    };

    // Inline handlers need a global path back to this instance; hosts register
    // themselves under a stable name via EnvTable.register.
    EnvTable.prototype.instanceId = function () {
        return this._globalName || 'envTable';
    };

    EnvTable.prototype.update = function (index, field, value) {
        this.vars[index][field] = value;
        // A renamed row is another variable: nothing was loaded for it.
        if (field === 'name') {
            delete this.vars[index].dev_loaded;
            delete this.vars[index].prod_loaded;
        }
        // Re-render only when the flag state could change, so typing in a value
        // does not steal focus from the input being edited.
        if (this.highlightMissing && field === 'dev_value') {
            const stillMissing = isMissing(this.vars[index]);
            const input = this.tbody.querySelectorAll('tr')[index]?.querySelectorAll('input')[field === 'name' ? 0 : 1];
            if (input) input.classList.toggle('border-[color:var(--nu-danger)]', stillMissing);
        }
        this.showNameErrors();
        this.onChange(this);
    };

    EnvTable.prototype.remove = function (index) {
        this.vars.splice(index, 1);
        this.render();
    };

    EnvTable.prototype.add = function () {
        if (this.readOnly) return;
        // The rows about to arrive would replace this one.
        if (!this.loaded) {
            pageNotice(NOT_LOADED, 'warning');
            return;
        }
        this.vars.push({ name: '', dev_value: '', prod_value: '', readonly: false, fixed: false });
        this.render();
        const inputs = this.tbody.querySelectorAll('input[type="text"]');
        if (inputs.length > 0) {
            inputs[inputs.length - 3]?.focus();
        }
    };

    EnvTable.prototype.importEnvText = function (text, target) {
        if (this.readOnly) return null;
        const entries = parseEnvText(text);
        if (entries.length === 0) return null;

        const scope = target === 'development' ? 'development' : 'production';
        let added = 0;
        let updated = 0;
        let skippedReadonly = 0;
        entries.forEach(({ name, value }) => {
            const existing = this.vars.find((item) => item.name === name);
            if (existing) {
                if (scope === 'development') {
                    if (existing.readonly) {
                        skippedReadonly++;
                        return;
                    }
                    existing.dev_value = value;
                } else {
                    existing.prod_value = value;
                }
                updated++;
            } else {
                this.vars.push({
                    name,
                    dev_value: scope === 'development' ? value : '',
                    prod_value: scope === 'production' ? value : '',
                    readonly: false,
                    fixed: false
                });
                added++;
            }
        });
        this.render();
        return { total: entries.length, added, updated, skippedReadonly, scope };
    };

    // Fills Development values from the workspace's predefined variables
    // (spec/2a-config.md). Unlike importEnvText this is deliberately
    // conservative, because it runs on a whole set of values the user did not
    // pick for this app:
    //
    // - only variables the app already declares are touched, so an app's .env
    //   stays what its template declared;
    // - only empty Development values are filled, so a value the user typed or
    //   the template supplied is never replaced and the button is safe to click
    //   twice;
    // - readonly rows (the fixed OPS_* keys) are skipped, matching
    //   importEnvText and isMissing.
    //
    // Nothing is saved here: the caller re-renders and the user still presses
    // Save, which is the only path by which a predefined value reaches an app.
    EnvTable.prototype.applyPredefined = function (predefined) {
        if (this.readOnly || !predefined) return { filled: 0, names: [] };
        const names = [];
        this.vars.forEach((v) => {
            if (v.readonly) return;
            if ((v.dev_value || '').trim() !== '') return;
            if (!Object.prototype.hasOwnProperty.call(predefined, v.name)) return;
            const value = predefined[v.name];
            if (!value) return;
            v.dev_value = value;
            names.push(v.name);
        });
        if (names.length > 0) {
            this.render();
            this.onChange();
        }
        return { filled: names.length, names: names };
    };

    // Adds variables chosen from the Shared Variables pool. Unlike
    // applyPredefined, which only fills rows the app already declares, this is
    // the user picking specific names, so it ALSO adds a row for a name the app
    // does not yet declare — that is the whole point of the button.
    //
    // The import is complete: a picked name is added WITH its value, so the row
    // holds exactly the name and value of the shared variable it came from —
    // app-produced entries included. A row left empty here would read as
    // unset until the next launch resolved it, which is what made an import look
    // like it had dropped half the variable.
    //
    // Never overwrites a non-empty value and never touches a readonly row,
    // matching applyPredefined. Nothing is saved here.
    EnvTable.prototype.addFromShared = function (entries, target) {
        if (this.readOnly || !Array.isArray(entries) || entries.length === 0) {
            return { added: 0, filled: 0, names: [] };
        }
        if (!this.loaded) {
            pageNotice(NOT_LOADED, 'warning');
            return { added: 0, filled: 0, names: [] };
        }
        const scope = target === 'production' ? 'production' : 'development';
        const names = [];
        let added = 0;
        let filled = 0;

        entries.forEach((entry) => {
            const name = (entry && entry.name || '').trim();
            if (!name) return;
            // Every entry brings its value with it, whoever produced it.
            const value = (entry && entry.value) || '';
            const existing = this.vars.find((item) => item.name === name);
            if (existing) {
                if (scope === 'development' && existing.readonly) return;
                const field = scope === 'production' ? 'prod_value' : 'dev_value';
                if ((existing[field] || '').trim() !== '') return;
                if (value === '') return;
                existing[field] = value;
                filled++;
                names.push(name);
                return;
            }
            this.vars.push({
                name,
                dev_value: scope === 'development' ? value : '',
                prod_value: scope === 'production' ? value : '',
                readonly: false,
                fixed: false
            });
            added++;
            names.push(name);
        });

        if (names.length > 0) {
            this.render();
            this.onChange();
        }
        return { added, filled, names };
    };

    // Posts the whole vars array. Empty values are preserved server-side, which
    // is what keeps an unfilled required variable visible after a partial save.
    EnvTable.prototype.save = async function () {
        // A read-only table has nothing to save, and posting its rows would
        // rewrite the app's config from a view that was never editable.
        if (this.readOnly) return this.missingNames();
        if (!this.loaded) throw new Error(NOT_LOADED);

        // Refused as a whole, like a blank variable below, and by the server too.
        this.nameErrors = new Set(this.vars.filter(isNameless));
        this.showNameErrors();
        if (this.nameErrors.size) {
            const first = this.vars.findIndex(isNameless);
            this.tbody.querySelectorAll('tr')[first]?.querySelector('input')?.focus();
            throw new Error(namelessMessage(first));
        }

        // The env editor holds only variables that have a value. A blank one
        // belongs in the Import tab of the Share dialog, where the shared pool
        // can fill it. The server refuses too, and its refusal is the real gate;
        // this one just makes the message immediate (spec/19-import.md).
        const blank = this.vars.filter((v) =>
            v.name && !v.readonly && !v.fixed && !v.imported &&
            !(v.dev_value || '').trim() && !(v.prod_value || '').trim());
        if (blank.length) {
            throw new Error(
                blank.map((v) => v.name).join(', ') +
                ' has no value. Give it one, or declare it in the Import tab to take its value from a shared variable.');
        }

        const posted = this.vars.map((v) => [v, v.dev_value, v.prod_value]);
        const resp = await fetch(`/api/appconfig/${encodeURIComponent(this.appName)}`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ vars: this.vars })
        });
        if (!resp.ok) {
            throw new Error(await resp.text());
        }
        // Set when the app is open in Edit and its watcher could not be
        // redeployed with the new values (spec/18-shared.md).
        const saved = await resp.json().catch(() => ({}));
        this.warning = typeof saved.warning === 'string' ? saved.warning : '';
        posted.forEach(([v, dev, prod]) => markLoaded(v, dev, prod));
        this.savedSnapshot = JSON.stringify(this.vars);
        return this.missingNames();
    };

    // Re-points an imported variable at another producer. Posted separately from
    // the table because it writes the binding, not just a value (spec/19-import.md).
    EnvTable.prototype.setImportSource = async function (index, source) {
        const v = this.vars[index];
        if (!v || !source) return;
        const resp = await fetch(`/api/imports/${encodeURIComponent(this.appName)}`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ choices: { [v.name]: source } })
        });
        if (!resp.ok) {
            const data = await resp.json().catch(() => ({}));
            pageNotice(data.error || 'Failed to change the shared variable', 'error');
            return;
        }
        const data = await resp.json().catch(() => ({}));
        if (data.warning) pageNotice(data.warning, 'warning');
        const res = (data.resolutions || []).find((r) => r.name === v.name);
        v.source = source;
        if (res && res.value !== undefined) {
            v.dev_value = res.value;
            v.dev_loaded = res.value;
        }
        await this.refreshFollowedProduction(v);
        if (this.onChange) this.onChange();
    };

    // Production follows the development choice unless it has its own, so a new
    // development producer can change the production cell of the same row.
    EnvTable.prototype.refreshFollowedProduction = async function (v) {
        if (!this.prodHost || (v.prod_value || '') !== v.prod_loaded) return;
        let row;
        try {
            const resp = await fetch(`/api/appconfig/${encodeURIComponent(this.appName)}`);
            if (!resp.ok) return;
            row = ((await resp.json()).vars || []).find((item) => item.name === v.name);
        } catch {
            return; // Only the display is behind: the server keeps the binding.
        }
        if (!row || (v.prod_value || '') !== v.prod_loaded) return;
        v.prod_value = row.prod_value;
        v.prod_loaded = row.prod_value || '';
        v.prod_source = row.prod_source;
        // Updated in place: a render would drop text being typed in another row.
        const cell = this.tbody && this.tbody.querySelectorAll('tr')[this.vars.indexOf(v)]
            ?.querySelector('td:nth-child(3) select, td:nth-child(3) input');
        if (cell) cell.value = (cell.tagName === 'SELECT' ? v.prod_source : v.prod_value) || '';
    };

    // The production twin: records the choice for the production host, the
    // same endpoint the publish popup uses.
    EnvTable.prototype.setProdImportSource = async function (index, source) {
        const v = this.vars[index];
        if (!v || !source || !this.prodHost) return;
        const url = `/api/imports/${encodeURIComponent(this.appName)}?mode=production&host=` +
            encodeURIComponent(this.prodHost);
        const resp = await fetch(url, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ choices: { [v.name]: source } })
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) {
            pageNotice(data.error || 'Failed to change the shared variable', 'error');
            return;
        }
        const res = (data.resolutions || []).find((r) => r.name === v.name);
        v.prod_source = source;
        if (res && res.value !== undefined) {
            v.prod_value = res.value;
            v.prod_loaded = res.value;
        }
        if (this.onChange) this.onChange();
    };

    EnvTable.prototype.hasUnsavedChanges = function () {
        return JSON.stringify(this.vars) !== this.savedSnapshot;
    };

    // Binds the instance to a global name so the table's inline onchange/onclick
    // attributes can reach it. Host pages must NOT also declare `const <name>`:
    // a lexical binding and this window property are two separate slots, and the
    // inline attributes resolve through the scope chain to the window one.
    EnvTable.register = function (name, instance) {
        instance._globalName = name;
        global[name] = instance;
        return instance;
    };

    // The rule for rows without a name, for the Shared Variables card too
    // (configure.html), whose rows are saved in another way.
    EnvTable.nameless = {
        is: isNameless,
        message: namelessMessage,
        errorHtml: NAME_ERROR_HTML,
        mark: markNameErrors
    };

    global.EnvTable = EnvTable;
    global.envTableEscapeHtml = escapeHtml;
    global.envTableParseEnvText = parseEnvText;
})(window);
