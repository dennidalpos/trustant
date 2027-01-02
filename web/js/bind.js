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

// Importing variables from the shared pool (spec/19-import.md).
//
// Two pieces, both the consumer side of the Share dialog's Export tab:
//
//   ImportEditor    the Import tab: rows of name + pattern, written to .env.dist
//   ImportResolver  the launch popup: every variable, and what it will be set to.
//                   In production mode (publish) the same rows are resolved
//                   against the target host's pool and answers go to
//                   apps.<name>.production.
//
// The vocabulary is fixed and worth keeping straight: EXPORT is what this app
// publishes for others (.env.shared, shared.js), IMPORT is what it takes from
// them (.env.dist, this file).
(function (global) {
    'use strict';

    // Outcome or warning of a change, as a line in the page (js/page-notice.js)
    // rather than alert(), which holds the page and blocks automated browsers
    // (#235). Without the module the message goes to the console.
    function pageNotice(message, kind) {
        if (typeof global.showPageNotice === 'function') global.showPageNotice(message, kind);
        else if (typeof console !== 'undefined') console.warn(message);
    }

    // js/text.js, loaded before this file.
    const { escapeHtml, jsArg, maskValue } = global;

    // Embedding and reranking models cannot answer a chat request, so they are
    // not offered for AI_CHAT_MODEL (they stay typeable for unusual setups).
    function isChatModel(name) {
        return !/(^|[\/:_-])(bge|nomic-embed|mxbai-embed|snowflake-arctic-embed|all-minilm|gte|e5)\b|embed|rerank/i
            .test(String(name || ''));
    }

    // --- ImportEditor: the Import tab ---------------------------------------

    function ImportEditor(options) {
        options = options || {};
        this.prefix = options.prefix || 'importEditor';
        this.appName = '';
        this.bindings = [];
        this.pool = [];
        this.resolutions = {};
        this.opening = 0;
        this.loaded = false;
        // Called when `loaded` changes, so the host can enable its Save button.
        this.onLoadState = function () {};
    }

    ImportEditor.prototype.el = function (suffix) {
        return document.getElementById(this.prefix + suffix);
    };

    ImportEditor.prototype.url = function () {
        return '/api/imports/' + encodeURIComponent(this.appName);
    };

    ImportEditor.prototype.load = async function (appName) {
        const opening = ++this.opening;
        this.appName = appName;
        // A save writes the whole .env.dist, so the rows of the previous app must
        // not survive into this one, whether the load is slow or fails.
        this.bindings = [];
        this.pool = [];
        this.resolutions = {};
        this.setLoaded(false);
        this.showError('');
        const body = this.el('Body');
        if (body) body.innerHTML = '<div class="text-xs text-[color:var(--nu-muted)] p-3">Loading…</div>';
        try {
            const response = await fetch('/api/imports/' + encodeURIComponent(appName));
            if (!response.ok) throw new Error(await response.text());
            const data = await response.json();
            if (opening !== this.opening) return;
            this.bindings = (data.bindings || []).map((b) => ({ name: b.name, pattern: b.pattern || '' }));
            this.pool = data.pool || [];
            this.resolutions = {};
            (data.resolutions || []).forEach((r) => { this.resolutions[r.name] = r; });
            this.setLoaded(true);
            this.render();
        } catch (err) {
            if (opening !== this.opening) return;
            if (body) body.innerHTML = '';
            this.showError('Failed to load imports: ' + err.message);
        }
    };

    ImportEditor.prototype.setLoaded = function (loaded) {
        this.loaded = loaded;
        this.onLoadState();
    };

    ImportEditor.prototype.showError = function (message) {
        const el = this.el('Error');
        if (!el) return;
        if (!message) {
            el.classList.add('hidden');
            return;
        }
        el.textContent = message;
        el.classList.remove('hidden');
    };

    // matchCount mirrors the server's matcher so the row can show, as the user
    // types, how many pool variables a pattern selects. The server is still the
    // authority; this only avoids a round trip per keystroke.
    ImportEditor.prototype.matchCount = function (binding) {
        const pattern = (binding.pattern || '').trim();
        if (!pattern) {
            return this.pool.indexOf(binding.name) >= 0 ? 1 : 0;
        }
        if (pattern.indexOf('*') < 0) {
            return this.pool.indexOf(pattern) >= 0 ? 1 : 0;
        }
        const parts = pattern.split('*');
        return this.pool.filter((name) => {
            if (name.indexOf(parts[0]) !== 0) return false;
            let rest = name.slice(parts[0].length);
            for (let i = 1; i < parts.length - 1; i++) {
                if (!parts[i]) continue;
                const idx = rest.indexOf(parts[i]);
                if (idx < 0) return false;
                rest = rest.slice(idx + parts[i].length);
            }
            const last = parts[parts.length - 1];
            if (!last) return true;
            return rest.length >= last.length && rest.slice(-last.length) === last;
        }).length;
    };

    ImportEditor.prototype.render = function () {
        const body = this.el('Body');
        if (!body) return;
        const g = this.globalName();

        if (this.bindings.length === 0) {
            body.innerHTML = `
                <div class="text-xs text-[color:var(--nu-muted)] p-3">
                  This application imports nothing yet. Add a variable to take its value
                  from a shared variable another application exports.
                </div>`;
            return;
        }

        body.innerHTML = this.bindings.map((b, i) => {
            const count = this.matchCount(b);
            const res = this.resolutions[b.name];
            let hint;
            if (count === 0) {
                hint = '<span class="text-[color:var(--nu-danger)]">no match</span>';
            } else if (count === 1) {
                const source = res && res.source ? ' — ' + escapeHtml(res.source) : '';
                hint = '<span class="text-[color:var(--nu-muted)]">1 match' + source + '</span>';
            } else {
                hint = '<span class="text-[color:var(--nu-signal-text)]">' + count + ' matches — you will be asked to choose</span>';
            }
            return `
                <div class="nu-card p-2 mb-2">
                  <div class="flex gap-2 items-center">
                    <input type="text" value="${escapeHtml(b.name)}"
                        oninput="${g}.setName(${i}, this.value)"
                        placeholder="VARIABLE_NAME"
                        aria-label="Import ${i + 1} variable name"
                        class="nu-input nu-mono text-xs flex-1" />
                    <span class="text-xs text-[color:var(--nu-muted)]">=</span>
                    <input type="text" value="${escapeHtml(b.pattern)}"
                        oninput="${g}.setPattern(${i}, this.value)"
                        placeholder="leave empty for an exact name, or use * "
                        aria-label="Import ${i + 1} shared variable pattern"
                        class="nu-input nu-mono text-xs flex-1" />
                    <button type="button" onclick="${g}.remove(${i})"
                        class="nu-btn nu-btn-secondary nu-btn-compact">Remove</button>
                  </div>
                  <div class="text-[11px] mt-1 pl-1">${hint}</div>
                </div>`;
        }).join('');
    };

    ImportEditor.prototype.setName = function (index, value) {
        if (!this.bindings[index]) return;
        this.bindings[index].name = value.trim();
        this.renderHintsSoon();
    };

    ImportEditor.prototype.setPattern = function (index, value) {
        if (!this.bindings[index]) return;
        this.bindings[index].pattern = value.trim();
        this.renderHintsSoon();
    };

    // Re-rendering on every keystroke would steal focus from the input being
    // typed into, so the match count is refreshed on a short debounce and only
    // the hint lines are rewritten.
    ImportEditor.prototype.renderHintsSoon = function () {
        clearTimeout(this._hintTimer);
        this._hintTimer = setTimeout(() => {
            const body = this.el('Body');
            if (!body) return;
            const hints = body.querySelectorAll('.nu-card > div:last-child');
            this.bindings.forEach((b, i) => {
                if (!hints[i]) return;
                const count = this.matchCount(b);
                if (count === 0) {
                    hints[i].innerHTML = '<span class="text-[color:var(--nu-danger)]">no match</span>';
                } else if (count === 1) {
                    hints[i].innerHTML = '<span class="text-[color:var(--nu-muted)]">1 match</span>';
                } else {
                    hints[i].innerHTML = '<span class="text-[color:var(--nu-signal-text)]">' + count +
                        ' matches — you will be asked to choose</span>';
                }
            });
        }, 150);
    };

    ImportEditor.prototype.add = function () {
        if (!this.loaded) return;
        this.bindings.push({ name: '', pattern: '' });
        this.render();
    };

    ImportEditor.prototype.remove = function (index) {
        this.bindings.splice(index, 1);
        this.render();
    };

    ImportEditor.prototype.save = async function () {
        if (!this.loaded) return false;
        const opening = this.opening;
        this.showError('');
        const cleaned = this.bindings.filter((b) => b.name);
        try {
            const response = await fetch(this.url(), {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ bindings: cleaned })
            });
            const data = await response.json().catch(() => ({}));
            // Another app was opened meanwhile: the answer is not for its rows.
            if (opening !== this.opening) return false;
            if (!response.ok) {
                // The server refuses in full, so nothing was written and the rows
                // on screen are still exactly what the user meant to save.
                this.showError(data.error || 'Failed to save');
                return false;
            }
            this.bindings = (data.bindings || []).map((b) => ({ name: b.name, pattern: b.pattern || '' }));
            this.resolutions = {};
            (data.resolutions || []).forEach((r) => { this.resolutions[r.name] = r; });
            this.render();
            if (this.onSaved) this.onSaved(data);
            return true;
        } catch (err) {
            if (opening === this.opening) this.showError('Failed to save: ' + err.message);
            return false;
        }
    };

    ImportEditor.prototype.globalName = function () {
        return this._globalName;
    };

    ImportEditor.mount = function (globalName, options) {
        const editor = new ImportEditor(options);
        editor._globalName = globalName;
        global[globalName] = editor;
        return editor;
    };

    // --- ImportResolver: the launch popup -----------------------------------

    // Guidance for the well-known AI variables: a tooltip, a visible hint, and
    // for the base URL a few common endpoints offered in the suggestion menu.
    const VARIABLE_HELP = {
        AI_BASE_URL: {
            title: 'AI_BASE_URL',
            tip: 'Address of the OpenAI-compatible API the app will call, usually ending in /v1.',
            hint: 'OpenAI-compatible endpoint, usually ending in /v1.',
            presets: [
                { label: 'Ollama (local)', value: 'http://localhost:11434/v1' },
                { label: 'OpenAI', value: 'https://api.openai.com/v1' },
                { label: 'OpenRouter', value: 'https://openrouter.ai/api/v1' }
            ]
        },
        AI_API_KEY: {
            title: 'AI_API_KEY',
            tip: 'Secret key issued by your AI provider. It is stored for this app only and never shown again. Local servers such as Ollama accept any non-empty text.',
            hint: 'Your provider key. Local Ollama accepts any non-empty text, e.g. "ollama".'
        },
        AI_CHAT_MODEL: {
            title: 'AI_CHAT_MODEL',
            tip: 'Exact model id sent with every chat request, as your provider names it (for example gpt-4o-mini or llama3.1:8b).',
            hint: 'Model id exactly as the provider names it. Installed models appear in the menu when detected.'
        }
    };

    function ImportResolver(options) {
        options = options || {};
        this.prefix = options.prefix || 'importResolver';
        this.appName = '';
        this.rows = [];
        this.choices = {};
        this.values = {};
        this.mode = 'development';
        this.host = '';
        this.onChangeSettings = null;
        this.opening = 0;
        this.suggestions = {};
        this.saving = false;
    }

    ImportResolver.prototype.el = function (suffix) {
        return document.getElementById(this.prefix + suffix);
    };

    ImportResolver.prototype.globalName = function () {
        return this._globalName;
    };

    // The endpoint for this mode: production carries the target host.
    ImportResolver.prototype.url = function () {
        let url = '/api/imports/' + encodeURIComponent(this.appName);
        if (this.mode === 'production') {
            url += '?mode=production&host=' + encodeURIComponent(this.host);
        }
        return url;
    };

    // options: { mode: 'production', host } opens the publish popup for a host;
    // onChangeSettings adds a "Change settings" button to it. warning says why a
    // value is missing and stays while the popup is open.
    ImportResolver.prototype.open = async function (appName, rows, options) {
        options = options || {};
        const opening = ++this.opening;
        this.appName = appName;
        this.mode = options.mode === 'production' ? 'production' : 'development';
        this.host = options.host || '';
        this.onChangeSettings = (this.mode === 'production' && options.onChangeSettings) || null;
        this.el('Change')?.classList.toggle('hidden', !this.onChangeSettings);
        this.choices = {};
        this.values = {};
        this.suggestions = {};
        this.saving = false;
        let error = '';

        if (rows && rows.length) {
            this.rows = rows;
        } else {
            try {
                const response = await fetch(this.url());
                if (!response.ok) throw new Error(await response.text());
                const data = await response.json();
                if (opening !== this.opening) return;
                this.rows = data.resolutions || [];
            } catch (err) {
                if (opening !== this.opening) return;
                this.rows = [];
                error = 'Failed to load variables: ' + err.message;
            }
        }

        // A first-time binding arrives pending with its single candidate
        // suggested: pre-select it, so confirming is one click.
        this.rows.forEach((row) => {
            if (row.pending && row.suggested) this.choices[row.name] = row.suggested;
            // Publishing a variable that has a default: typed in, to confirm.
            else if (row.pending && row.default) this.values[row.name] = row.default;
        });

        const nameEl = this.el('AppName');
        if (nameEl) nameEl.textContent = appName;
        const hostEl = this.el('Host');
        if (hostEl) {
            hostEl.textContent = this.mode === 'production' ? ' on ' + this.host : '';
        }
        const introEl = this.el('Intro');
        if (introEl) {
            introEl.textContent = this.mode === 'production'
                ? 'Every variable listed here needs a value on this host before the application is published. '
                  + 'Choose the shared variable published to this host, or enter the value.'
                : 'Every variable needs a value before the application starts. Variables '
                  + 'imported from another application are filled from the shared variable '
                  + 'you choose here.';
        }
        this.showError(error);
        const warningEl = this.el('Warning');
        if (warningEl) {
            warningEl.textContent = options.warning || '';
            warningEl.classList.toggle('hidden', !options.warning);
        }
        this.render();

        const modal = this.el('Modal');
        if (modal) {
            modal.classList.remove('hidden');
            modal.classList.add('flex');
        }
        if (this.mode === 'development' && this.rows.some((row) =>
            row.pending && (row.name === 'AI_BASE_URL' || row.name === 'AI_CHAT_MODEL'))) {
            void this.loadSuggestions(opening);
        }
    };

    ImportResolver.prototype.loadSuggestions = async function (opening) {
        try {
            const response = await fetch(this.url() + '?suggestions=1');
            if (!response.ok) return;
            const data = await response.json();
            if (opening !== this.opening) return;
            this.suggestions = data.suggestions || {};
            this.renderSuggestions();
        } catch {
            // Manual entry and shared references remain available offline.
        }
    };

    ImportResolver.prototype.renderSuggestions = function () {
        const url = this.suggestions.baseURL;
        const urlRow = this.rows.find((row) => row.name === 'AI_BASE_URL');
        const selectedURL = this.values.AI_BASE_URL ?? urlRow?.value ?? '';
        const usesSharedURL = !!this.choices.AI_BASE_URL &&
            this.choices.AI_BASE_URL !== (urlRow?.source || urlRow?.suggested);
        const matchesURL = !usesSharedURL && (!selectedURL.trim() ||
            selectedURL.trim().replace(/\/+$/, '') === url);
        const options = {
            AI_BASE_URL: url ? [url] : [],
            AI_CHAT_MODEL: matchesURL ? (this.suggestions.models || []).filter(isChatModel) : []
        };
        for (const [name, values] of Object.entries(options)) {
            const list = this.el('Suggestions-' + name);
            if (list) {
                list.replaceChildren(...values.map((value) => {
                    const option = document.createElement('option');
                    option.value = value;
                    return option;
                }));
            }
            this.renderPresets(name, values);
        }
    };

    // The preset menu: values detected on this system first, then well-known
    // endpoints for the base URL. Picking one fills the text field, which stays
    // editable, so a custom value is always one keystroke away.
    ImportResolver.prototype.renderPresets = function (name, detected) {
        const select = this.el('Preset-' + name);
        if (!select) return;
        const known = (VARIABLE_HELP[name] && VARIABLE_HELP[name].presets) || [];
        const detectedSet = new Set(detected);
        const option = (value, label) => {
            const el = document.createElement('option');
            el.value = value;
            el.textContent = label || value;
            return el;
        };
        const group = (label, items) => {
            if (!items.length) return null;
            const el = document.createElement('optgroup');
            el.label = label;
            items.forEach((item) => el.appendChild(option(item.value, item.label)));
            return el;
        };
        const nodes = [option('', 'Pick a suggestion…')];
        const found = group('Detected on this system', detected.map((value) => ({ value })));
        const common = group('Common choices', known
            .filter((preset) => !detectedSet.has(preset.value))
            .map((preset) => ({ value: preset.value, label: `${preset.label} — ${preset.value}` })));
        if (found) nodes.push(found);
        if (common) nodes.push(common);
        select.replaceChildren(...nodes);
        select.classList.toggle('hidden', nodes.length === 1);
        const input = this.el('Value-' + name);
        const current = this.values[name] ?? '';
        select.value = [...select.options].some((o) => o.value === current) ? current : '';
        if (input && !input.value && current) input.value = current;
    };

    ImportResolver.prototype.applyPreset = function (name, value) {
        if (!value) return;
        const input = this.el('Value-' + name);
        if (input) input.value = value;
        this.setValue(name, value);
    };

    ImportResolver.prototype.close = function () {
        ++this.opening;
        const modal = this.el('Modal');
        if (modal) {
            modal.classList.add('hidden');
            modal.classList.remove('flex');
        }
    };

    ImportResolver.prototype.changeSettings = function () {
        this.close();
        this.onChangeSettings?.();
    };

    ImportResolver.prototype.showError = function (message) {
        const el = this.el('Error');
        if (!el) return;
        if (!message) {
            el.classList.add('hidden');
            return;
        }
        el.textContent = message;
        el.classList.remove('hidden');
    };

    ImportResolver.prototype.render = function () {
        const body = this.el('Body');
        if (!body) return;
        const g = this.globalName();

        if (!this.rows.length) {
            body.innerHTML = '<div class="text-xs text-[color:var(--nu-muted)] p-3">Nothing to resolve.</div>';
            return;
        }

        body.innerHTML = this.rows.map((row) => {
            let control;
            const editable = this.mode === 'development' && row.pending &&
                ['AI_BASE_URL', 'AI_CHAT_MODEL', 'AI_API_KEY'].includes(row.name);
            const literalID = this.prefix + 'Value-' + row.name;
            // An editable row labels its value field, so a click on the name
            // focuses it and assistive technology reads the name with the field.
            const label = editable
                ? `<label for="${literalID}" class="nu-mono text-xs font-semibold">${escapeHtml(row.name)}</label>`
                : `<div class="nu-mono text-xs font-semibold">${escapeHtml(row.name)}</div>`;
            const choiceID = this.prefix + 'Choice-' + row.name;
            const suggestionsID = this.prefix + 'Suggestions-' + row.name;

            if (row.matches && row.matches.length) {
                // A wildcard: the user picks which producer feeds it. The current
                // source is preselected so re-opening the popup does not silently
                // re-point an already resolved variable.
                const current = row.source || row.suggested;
                const options = ['<option value="">Choose a shared variable…</option>'].concat(
                    row.matches.map((m) => {
                        const selected = m === current ? ' selected' : '';
                        return `<option value="${escapeHtml(m)}"${selected}>${escapeHtml(m)}</option>`;
                    })
                ).join('');
                control = `
                    <select ${editable ? `id="${choiceID}" aria-label="${row.name} shared variable"` : ''}
                        onchange="${g}.setChoice(${jsArg(row.name)}, this.value)"
                        class="nu-input nu-mono text-xs w-full">${options}</select>
                    <div class="text-[11px] text-[color:var(--nu-muted)] mt-1">
                      matches <span class="nu-code">${escapeHtml(row.pattern)}</span>
                    </div>`;
            } else if (editable) {
                control = '';
            } else if (row.pattern && !row.source) {
                // Declared as an import but nothing matches: the producer is not
                // installed here. Typing the value is the only way forward, and
                // without it the app could never be launched.
                control = `
                    <input type="text" value="${escapeHtml(row.value || '')}"
                        oninput="${g}.setValue(${jsArg(row.name)}, this.value)"
                        placeholder="No shared variable matches — enter the value"
                        class="nu-input nu-mono text-xs w-full" />
                    <div class="text-[11px] text-[color:var(--nu-signal-text)] mt-1">
                      nothing matches <span class="nu-code">${escapeHtml(row.pattern)}</span>
                    </div>`;
            } else if (row.pending) {
                control = `
                    <input type="text" value="${escapeHtml(row.value || row.default || '')}"
                        aria-label="${escapeHtml(row.name)} value"
                        oninput="${g}.setValue(${jsArg(row.name)}, this.value)"
                        placeholder="Enter a value"
                        class="nu-input nu-mono text-xs w-full" />`;
            } else {
                // Already resolved: shown so the popup states the whole picture,
                // not only what is missing.
                const from = row.source
                    ? `<div class="text-[11px] text-[color:var(--nu-muted)] mt-1">from <span class="nu-code">${escapeHtml(row.source)}</span></div>`
                    : '';
                const shown = row.has_default && !row.value ? 'optional, empty' : maskValue(row.value);
                control = `
                    <div class="nu-mono text-xs text-[color:var(--nu-muted)] px-2 py-1">${escapeHtml(shown)}</div>
                    ${from}`;
            }
            if (editable) {
                const secret = row.name === 'AI_API_KEY';
                const hasPresets = !secret;
                if (hasPresets) {
                    control += `
                    <select id="${this.prefix}Preset-${row.name}" aria-label="${row.name} suggestions"
                        onchange="${g}.applyPreset('${row.name}', this.value)"
                        class="nu-input nu-mono text-xs w-full mb-1 hidden"></select>`;
                }
                control += `
                    <input id="${literalID}" type="${secret ? 'password' : 'text'}"
                        ${secret ? 'autocomplete="off"' : `list="${suggestionsID}"`}
                        aria-label="${row.name} value"
                        oninput="${g}.setValue('${row.name}', this.value)"
                        placeholder="${row.matches?.length ? 'Or enter a value' : 'Enter a value'}"
                        class="nu-input nu-mono text-xs w-full" />
                    ${secret ? '' : `<datalist id="${suggestionsID}"></datalist>`}`;
            }

            const flag = row.pending
                ? `<span class="text-[11px] text-[color:var(--nu-signal-text)] ml-2">${row.suggested || row.default ? 'confirm' : 'needs a value'}</span>`
                : '';
            const help = VARIABLE_HELP[row.name];
            const helpIcon = help
                ? `<span class="nu-help" tabindex="0" role="img" aria-label="${escapeHtml(help.title + ': ' + help.tip)}" title="${escapeHtml(help.title + ': ' + help.tip)}">?</span>`
                : '';
            const helpLine = help && editable
                ? `<div class="text-[11px] text-[color:var(--nu-muted)] mb-1">${escapeHtml(help.hint)}</div>`
                : '';
            // Production: the producer chosen in development has nothing on this
            // host yet. Publishing it there first is the usual way out.
            if (row.producer) {
                control += `
                    <div class="text-[11px] text-[color:var(--nu-signal-text)] mt-1">
                      publish <strong>${escapeHtml(row.producer)}</strong> to this host first, or enter the value
                    </div>`;
            }
            return `
                <div class="nu-card p-2 mb-2">
                  <div class="flex items-center mb-1">${label}${helpIcon}${flag}</div>
                  ${helpLine}
                  ${control}
                </div>`;
        }).join('');
        this.renderSuggestions();
    };

    ImportResolver.prototype.setChoice = function (name, source) {
        if (source) {
            this.choices[name] = source;
            delete this.values[name];
            const input = this.el('Value-' + name);
            if (input) input.value = '';
        } else {
            delete this.choices[name];
        }
        if (name === 'AI_BASE_URL') this.renderSuggestions();
    };

    ImportResolver.prototype.setValue = function (name, value) {
        this.values[name] = value;
        delete this.choices[name];
        const select = this.el('Choice-' + name);
        if (select) select.value = '';
        if (name === 'AI_BASE_URL') this.renderSuggestions();
    };

    // Every variable must end up with a value, so the popup refuses to confirm
    // while one is still blank rather than letting the launch fail later.
    ImportResolver.prototype.unresolved = function () {
        return this.rows.filter((row) => {
            if (!row.pending) return false;
            if (this.choices[row.name]) return false;
            const typed = this.values[row.name];
            return !(typed && typed.trim());
        }).map((row) => row.name);
    };

    ImportResolver.prototype.confirm = async function () {
        if (this.saving) return false;
        this.showError('');
        const missing = this.unresolved();
        if (missing.length) {
            this.showError('Still missing a value: ' + missing.join(', '));
            return false;
        }

        const opening = this.opening;
        this.saving = true;
        try {
            const response = await fetch(this.url(), {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ choices: this.choices, values: this.values })
            });
            const data = await response.json().catch(() => ({}));
            if (opening !== this.opening) return false;
            if (!response.ok) {
                this.showError(data.error || 'Failed to save');
                return false;
            }
            this.close();
            if (data.warning) pageNotice(data.warning, 'warning');
            if (this.onResolved) this.onResolved(this.appName);
            return true;
        } catch (err) {
            if (opening === this.opening) this.showError('Failed to save: ' + err.message);
            return false;
        } finally {
            if (opening === this.opening) this.saving = false;
        }
    };

    ImportResolver.mount = function (globalName, options) {
        const resolver = new ImportResolver(options);
        resolver._globalName = globalName;
        global[globalName] = resolver;

        const prefix = resolver.prefix;
        const container = document.createElement('div');
        container.innerHTML = `
            <div id="${prefix}Modal" class="hidden fixed inset-0 nu-modal-scrim items-center justify-center z-50 p-4">
              <div class="nu-modal w-full max-w-2xl max-h-[90vh] flex flex-col">
                <div class="flex items-center justify-between px-5 py-4 border-b border-[color:var(--nu-border)]">
                  <h3 class="text-lg font-semibold">Set the variables for <span id="${prefix}AppName" class="nu-mono"></span><span id="${prefix}Host" class="nu-mono"></span></h3>
                  <button onclick="${globalName}.close()" class="nu-btn nu-btn-secondary nu-btn-compact">Close</button>
                </div>
                <div id="${prefix}Intro" class="px-5 py-3 text-xs text-[color:var(--nu-muted)] border-b border-[color:var(--nu-border)]">
                  Every variable needs a value before the application starts. Variables
                  imported from another application are filled from the shared variable
                  you choose here.
                </div>
                <div id="${prefix}Error" class="hidden mx-5 mt-3 px-3 py-2 text-xs rounded bg-[color:var(--nu-danger-soft)] text-[color:var(--nu-danger)]"></div>
                <div id="${prefix}Warning" class="hidden mx-5 mt-3 px-3 py-2 text-xs rounded bg-[color:var(--nu-signal-soft)] text-[color:var(--nu-signal-text)]"></div>
                <div id="${prefix}Body" class="flex-1 overflow-y-auto p-5"></div>
                <div class="flex gap-2 px-5 py-4 border-t border-[color:var(--nu-border)]">
                  <button onclick="${globalName}.confirm()" class="nu-btn nu-btn-primary flex-1">Continue</button>
                  <button id="${prefix}Change" type="button" onclick="${globalName}.changeSettings()"
                    class="hidden nu-btn nu-btn-secondary flex-1">Change settings</button>
                  <button onclick="${globalName}.close()" class="nu-btn nu-btn-secondary flex-1">Cancel</button>
                </div>
              </div>
            </div>`;
        const modal = container.firstElementChild;
        document.body.appendChild(modal);
        document.addEventListener('keydown', (e) => {
            if (e.key !== 'Escape' || modal.classList.contains('hidden')) return;
            e.preventDefault();
            resolver.close();
        });
        return resolver;
    };

    global.ImportEditor = ImportEditor;
    global.ImportResolver = ImportResolver;
})(window);
