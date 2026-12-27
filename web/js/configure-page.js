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

// The script of configure.html: provider settings, models, predefined variables
// and the GitHub account (spec/2a-config.md). A classic script at the end of the
// body, after the shared modules: its functions stay global for the inline
// handlers of the page, and it expects the elements above it to exist.

// Model limits live in js/model-limits.js (defaults matching
// piDefaultContextWindow / piDefaultMaxOutput in configure_pi.go, parsing,
// presets, source of each value and the discovery merge).
const ModelLimits = window.TrustantModelLimits;
const { DEFAULT_CONTEXT, DEFAULT_MAX_OUTPUT, parseSizeInput, formatSize,
    effectiveContext, effectiveMaxOutput } = ModelLimits;
// Limits reported by the last model discovery, per model; used as the
// provider maximum for the presets. Not persisted.
let discoveredLimits = {};

let config = {
    models: {},
    pi: { default: '' },
    notebook: { repository: 'trustable-ai/templates', ref: 'main', has_token: false }
};
// No `let githubAccountForm` here: the component publishes the instance
// as window.githubAccountForm for its inline onclick attributes, and a
// lexical binding of the same name would be a second, separate slot.
function setGitHubElementVisible(id, visible) {
    const element = document.getElementById(id);
    if (element) element.classList.toggle('hidden', !visible);
}

// The form itself lives in web/js/github-account.js. Hiding the Git User
// card while an account is connected is Configure-specific, so it stays
// here and rides the shared component's status callback.
function loadGitHubAccount() {
    if (!window.githubAccountForm) {
        window.githubAccountForm = new GitHubAccountForm(document.getElementById('githubAccountPanel'), {
            globalName: 'githubAccountForm',
            badgeId: 'githubAccountBadge',
            onStatus: function (status) {
                setGitHubElementVisible('gitUserCard', !status.authenticated);
            }
        });
    }
    return window.githubAccountForm.load();
}

// Plain text; a line break is a newline, rendered by showProviderLabel.
function providerLabel(name) {
    if (name === 'trustant') return 'Sovereign AI\npowered by Regolo.AI';
    if (name === 'ollama') return 'Ollama';
    if (name === 'private') return 'Private AI';
    return 'not set';
}

function showProviderLabel(el, name) {
    el.replaceChildren();
    providerLabel(name).split('\n').forEach((line, i) => {
        if (i > 0) el.appendChild(document.createElement('br'));
        el.appendChild(document.createTextNode(line));
    });
}

function modelsHeading(name) {
    if (name === 'trustant') return 'Sovereign AI Models';
    if (name === 'ollama') return 'Ollama Models';
    if (name === 'private') return 'Private AI Models';
    return 'Models';
}

async function loadConfig(initialConfig) {
    config = initialConfig;
    if (!config.models) config.models = {};
    if (!config.pi) config.pi = { default: '' };
    if (!config.notebook) {
        config.notebook = {
            repository: 'trustable-ai/templates',
            ref: 'main',
            has_token: false
        };
    }

    showProviderLabel(document.getElementById('currentProvider'), config.provider);
    document.getElementById('modelsHeading').textContent = modelsHeading(config.provider);
    renderOllamaHost();
    const instances = syncOllamaInstances();
    const localRuntime = renderPrivateHost();
    renderModels();
    renderPiSelect();
    document.getElementById('gitUser').value = config.git?.user || '';
    document.getElementById('gitEmail').value = config.git?.email || '';
    document.getElementById('notebookRepository').value =
        config.notebook.repository || 'trustable-ai/templates';
    document.getElementById('notebookRef').value =
        config.notebook.ref || 'main';
    document.getElementById('notebookGitHubToken').value = '';
    document.getElementById('notebookClearToken').checked = false;
    renderNotebookTokenStatus();
    await Promise.all([
        instances,
        localRuntime,
        config.provider === 'private' ? loadPrivateModels() : undefined
    ]);
}

async function loadVersion() {
    try {
        const resp = await fetch('/api/version');
        const data = await resp.json();
        licenseEnabled = !!data.license;
        renderOpsInfo(data.opsinfo);
    } catch (e) {
        console.error('Failed to check version:', e);
    }
    return loadLicenseStatus();
}

// ---- License (spec/14-license.md) ----

// Set from /api/version on boot. With ENABLE_LICENSE off the server
// does not gate anything, so the whole card stays hidden.
let licenseEnabled = false;

// Renders the parsed `ops -info` rows as a key/value table. Values are
// filesystem paths and URLs from the environment, so both columns are
// escaped; long ones wrap rather than forcing horizontal scroll.
function renderOpsInfo(entries) {
    const card = document.getElementById('opsInfoCard');
    if (!Array.isArray(entries) || entries.length === 0) return;
    document.getElementById('opsInfoTable').innerHTML = entries.map(entry => `
                <div class="grid grid-cols-1 sm:grid-cols-[minmax(140px,auto)_1fr] gap-1 sm:gap-3 py-1.5 border-b border-[color:var(--nu-rule)] last:border-b-0">
                    <div class="nu-mono text-xs uppercase text-[color:var(--nu-muted)] break-all">${escapeHtml(entry.key || '')}</div>
                    <div class="nu-mono text-xs break-all">${entry.value ? escapeHtml(entry.value) : '\u2014'}</div>
                </div>`).join('');
    card.classList.remove('hidden');
}

async function loadLicenseStatus() {
    if (!licenseEnabled) return;
    document.getElementById('licenseCard').classList.remove('hidden');
    const el = document.getElementById('licenseStatus');
    const removeBtn = document.getElementById('licenseRemoveBtn');
    try {
        const resp = await fetch('/api/license');
        const st = await resp.json();
        renderLicenseSettings(st);
        if (!st.present) {
            el.textContent = 'No license installed. Publishing is disabled.';
            removeBtn.classList.add('hidden');
            return;
        }
        removeBtn.classList.remove('hidden');
        const lines = [];
        lines.push(st.valid ? 'Licensed to: ' + (st.sub || 'unknown')
            : 'License NOT valid: ' + (st.reason || 'unknown reason'));
        if (st.hosts && st.hosts.length) {
            lines.push('Covered hosts: ' + st.hosts.join(', '));
        }
        lines.push('Expires: ' + (st.exp ? st.exp : 'never'));
        el.textContent = lines.join('\n');
        el.style.whiteSpace = 'pre-wrap';
    } catch (e) {
        el.textContent = 'Failed to load license status: ' + e.message;
        removeBtn.classList.add('hidden');
    }
}

function renderLicenseSettings(st) {
    document.getElementById('licenseHost').value = st.license_host || '';
    document.getElementById('licenseEmail').value = st.license_email || '';
    const token = document.getElementById('provisioningToken');
    token.value = '';
    token.placeholder = st.provisioning_token_set ? '•••••••• (set)' : 'Not set';
    document.getElementById('provisioningTokenClearBtn').classList.toggle('hidden', !st.provisioning_token_set);
}

async function saveLicenseSettings(clearToken) {
    const el = document.getElementById('licenseSettingsFeedback');
    const show = (message, ok) => {
        el.className = 'nu-feedback ' + (ok ? 'nu-feedback-success' : 'nu-feedback-error') +
            ' text-sm p-3 whitespace-pre-wrap';
        el.textContent = message;
        el.classList.remove('hidden');
    };
    try {
        const resp = await fetch('/api/license/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                license_host: document.getElementById('licenseHost').value.trim(),
                license_email: document.getElementById('licenseEmail').value.trim(),
                provisioning_token: clearToken ? '' : document.getElementById('provisioningToken').value.trim(),
                clear_token: clearToken
            })
        });
        const text = await resp.text();
        let data = {};
        try { data = JSON.parse(text); } catch (e) { data = { error: text }; }
        if (!resp.ok) {
            show(data.error || ('HTTP ' + resp.status), false);
            return;
        }
        renderLicenseSettings(data);
        show(clearToken ? 'Provisioning token cleared.' : 'Settings saved.', true);
    } catch (e) {
        show('Failed to save settings: ' + e.message, false);
    }
}

function showLicenseFeedback(message, ok) {
    const el = document.getElementById('licenseFeedback');
    el.className = 'nu-feedback ' + (ok ? 'nu-feedback-success' : 'nu-feedback-error') +
        ' text-sm p-3 whitespace-pre-wrap';
    el.textContent = message;
    el.classList.remove('hidden');
}

async function saveLicense() {
    const input = document.getElementById('licenseToken');
    const token = (input.value || '').trim();
    if (!token) {
        showLicenseFeedback('Paste a license first.', false);
        return;
    }
    try {
        const resp = await fetch('/api/license', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ license: token })
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) {
            showLicenseFeedback(data.error || ('HTTP ' + resp.status), false);
            return;
        }
        input.value = '';
        showLicenseFeedback('License saved.', true);
        loadLicenseStatus();
    } catch (e) {
        showLicenseFeedback('Failed to save license: ' + e.message, false);
    }
}

async function removeLicense() {
    if (!confirm('Remove the installed license? Publishing will be disabled.')) {
        return;
    }
    try {
        const resp = await fetch('/api/license', { method: 'DELETE' });
        if (!resp.ok) {
            showLicenseFeedback('Failed to remove license: HTTP ' + resp.status, false);
            return;
        }
        showLicenseFeedback('License removed.', true);
        loadLicenseStatus();
    } catch (e) {
        showLicenseFeedback('Failed to remove license: ' + e.message, false);
    }
}

function renderNotebookTokenStatus() {
    const status = document.getElementById('notebookTokenStatus');
    const replacement = document.getElementById('notebookGitHubToken').value.trim();
    const clear = document.getElementById('notebookClearToken');
    clear.disabled = !config.notebook?.has_token && !replacement;
    if (clear.checked) {
        status.textContent = 'The current token will be removed when you save.';
        return;
    }
    if (replacement) {
        status.textContent = 'A new write token will be stored when you save.';
        return;
    }
    status.textContent = config.notebook?.has_token
        ? 'Write access configured.'
        : 'No token configured. Template save, add, and remove actions will stay disabled.';
}

function renderPrivateHost() {
    const section = document.getElementById('privateHostSection');
    section.classList.toggle('hidden', config.provider !== 'private');
    const value = document.getElementById('privateHostValue');
    if (value) value.textContent = String(config.base_url || '');
    return syncOllamaLocal();
}

// Start/Stop and status of the Ollama service on this machine, offered
// while the saved endpoint points at localhost.
let ollamaLocal = null;
function syncOllamaLocal() {
    const root = document.getElementById('ollamaLocalControl');
    if (!root || !window.TrustantOllamaLocal) return;
    if (!ollamaLocal) ollamaLocal = window.TrustantOllamaLocal.mount(root, { onChange: refreshPrivateModels });
    const local = config.provider === 'private' && window.TrustantOllamaLocal.isLocalBaseUrl(config.base_url);
    ollamaLocal.setVisible(local);
    if (local) return ollamaLocal.refresh();
}

// Private AI: discover the model list from the user-supplied endpoint
// using the stored api_key (sent as Authorization: Bearer unless it is
// the literal "dummy"). Preserve any previously-saved per-model limits
// so a returning user keeps the selected Pi model.
// Returns true when the list was refreshed from the endpoint.
async function loadPrivateModels() {
    const status = document.getElementById('privateModelDiscoveryStatus');
    status.textContent = '';
    try {
        const resp = await fetch('/api/discover-models', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ base_url: config.base_url, api_key: config.api_key })
        });
        const data = await resp.json().catch(() => null);
        if (!resp.ok || data?.error) {
            throw new Error(data?.error || ('HTTP ' + resp.status));
        }
        if (!Array.isArray(data?.models)) {
            throw new Error('The discovery service returned an invalid model list.');
        }
        discoveredLimits = data.limits || {};
        config.models = ModelLimits.mergeDiscovered(config.models, data.models, discoveredLimits);
        renderModels();
        renderPiSelect();
        return true;
    } catch (e) {
        status.textContent = 'The saved Private AI model list may be out of date. '
            + 'Check the endpoint and reload this page. ' + e.message;
        return false;
    }
}

// Re-reads the model list from the saved endpoint on demand, for example
// after changing the Ollama behind it or starting/stopping the local one.
let privateRefreshing = false;
async function refreshPrivateModels() {
    if (privateRefreshing) return;
    privateRefreshing = true;
    const btn = document.getElementById('privateRefreshBtn');
    const note = document.getElementById('privateRefreshStatus');
    const label = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Refreshing…';
    note.textContent = '';
    const ok = await loadPrivateModels();
    const count = Object.keys(config.models || {}).length;
    note.textContent = ok ? 'Found ' + count + (count === 1 ? ' model.' : ' models.') : 'Could not read the models (see below).';
    btn.disabled = false;
    btn.textContent = label;
    privateRefreshing = false;
}

function parseOllamaBaseURL(url) {
    const m = /^http:\/\/([^:/]+):(\d+)\/v1\/?$/.exec(String(url || ''));
    if (m) return { host: m[1], port: m[2] };
    return { host: 'localhost', port: '11434' };
}

function isOwnHostMode() {
    const params = new URLSearchParams(window.location.search);
    if (params.get('ollama') === 'own') return true;
    const base = String(config.base_url || '').trim();
    if (!base) return true;
    return !/^http:\/\/(localhost|127\.0\.0\.1|ollama)(:|\/)/i.test(base);
}

// Default / saved Ollama instances (web/js/ollama-instances.js).
let ollamaInstances = null;
function syncOllamaInstances() {
    const section = document.getElementById('ollamaInstancesSection');
    const show = config.provider === 'ollama';
    section.classList.toggle('hidden', !show);
    if (!show || !window.TrustantOllamaInstances) return;
    if (!ollamaInstances) {
        ollamaInstances = window.TrustantOllamaInstances.mount(
            document.getElementById('ollamaInstancesRoot'), { onChange: onOllamaInstanceChange });
    }
    return ollamaInstances.refresh();
}

// The server has already persisted the choice (instances, active one and
// base_url); keep the in-memory form in step so Save & Configure echoes it.
function onOllamaInstanceChange(state, discovered) {
    config.ollama_instances = state.instances;
    config.ollama_active = state.active || '';
    if (state.base_url) config.base_url = state.base_url;
    config.api_key = 'dummy';
    if (discovered && Array.isArray(discovered.models) && discovered.models.length) {
        const previous = config.pi && config.pi.default;
        discoveredLimits = discovered.limits || {};
        config.models = ModelLimits.mergeDiscovered({}, discovered.models, discoveredLimits);
        // A different server needs an explicit Pi model unless the old one is still offered.
        config.pi = { default: previous && config.models[previous] ? previous : '' };
        renderModels();
        renderPiSelect();
    }
    renderOllamaHost();
}

function renderOllamaHost() {
    const section = document.getElementById('ollamaHostSection');
    const ownBody = document.getElementById('ollamaOwnHostBody');
    const internalNote = document.getElementById('ollamaInternalNote');
    // The Ollama Instance card covers the default and the saved
    // instances; this one remains only for workspaces that were set up
    // with a hand-typed own host.
    if (config.provider !== 'ollama' || config.ollama_active || !isOwnHostMode()) {
        section.classList.add('hidden');
        return;
    }
    section.classList.remove('hidden');
    if (isOwnHostMode()) {
        ownBody.classList.remove('hidden');
        internalNote.classList.add('hidden');
        const base = String(config.base_url || '').trim();
        if (base) {
            const { host, port } = parseOllamaBaseURL(base);
            document.getElementById('ollamaHost').value = host;
            document.getElementById('ollamaPort').value = port;
        } else {
            document.getElementById('ollamaHost').value = '';
            document.getElementById('ollamaPort').value = '11434';
        }
    } else {
        ownBody.classList.add('hidden');
        internalNote.classList.remove('hidden');
    }
}

function setTestStatus(msg, kind) {
    const el = document.getElementById('ollamaTestStatus');
    el.textContent = msg;
    el.classList.remove('hidden', 'text-[color:var(--nu-danger)]', 'text-[color:var(--nu-signal-text)]', 'text-[color:var(--nu-muted)]');
    if (kind === 'error') el.classList.add('text-[color:var(--nu-danger)]');
    else if (kind === 'ok') el.classList.add('text-[color:var(--nu-signal-text)]');
    else el.classList.add('text-[color:var(--nu-muted)]');
}

async function testOllamaHost() {
    const host = document.getElementById('ollamaHost').value.trim();
    const port = document.getElementById('ollamaPort').value.trim();
    if (!host || !port) {
        setTestStatus('Host and port are required.', 'error');
        return;
    }
    const btn = document.getElementById('ollamaTestBtn');
    const origLabel = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Testing…';
    setTestStatus('Contacting ' + host + ':' + port + '…', 'info');
    try {
        const baseUrl = 'http://' + host + ':' + port + '/v1';
        const resp = await fetch('/api/discover-models', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ base_url: baseUrl, api_key: 'dummy' })
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok || data.error) {
            setTestStatus(data.error || ('HTTP ' + resp.status), 'error');
            return;
        }
        const models = Array.isArray(data.models) ? data.models : [];
        if (models.length === 0) {
            setTestStatus('Connected, but no models are installed on that host.', 'error');
            return;
        }
        config.base_url = baseUrl;
        config.api_key = 'dummy';
        discoveredLimits = data.limits || {};
        config.models = ModelLimits.mergeDiscovered({}, models, discoveredLimits);
        // A discovered catalog requires an explicit Pi selection; do
        // not silently reuse an identifier from the previous host.
        config.pi = { default: '' };
        renderModels();
        renderPiSelect();
        setTestStatus('Found ' + models.length + ' model(s). Pick the Pi model below, then Save & Configure.', 'ok');
    } catch (e) {
        setTestStatus('Error: ' + e.message, 'error');
    } finally {
        btn.disabled = false;
        btn.textContent = origLabel;
    }
}

function renderModels() {
    const tbody = document.getElementById('modelTableBody');
    const models = config.models || {};
    const keys = Object.keys(models);
    const editable = config.provider === 'ollama' || config.provider === 'private';

    // Toggle header buttons: Add for Ollama/Private AI (manual model entry);
    // Refresh for catalog-backed providers only. Ollama and Private AI model
    // lists must never be overwritten from /api/status (Ollama is
    // user-controlled; Private AI is discover-models-backed and has no
    // status.private catalog) — see also splash boot logic.
    document.getElementById('addModelBtn').classList.toggle('hidden', !editable);
    document.getElementById('refreshModelsBtn').classList.toggle('hidden', !config.provider || config.provider === 'ollama' || config.provider === 'private');

    if (keys.length === 0) {
        tbody.innerHTML = '<tr><td colspan="5" class="text-center py-4 text-[color:var(--nu-muted)]">No models configured</td></tr>';
        return;
    }
    tbody.innerHTML = keys.map((name, index) => {
        const policy = piModelPolicy(name, models[name]);
        const badgeClass = policy.allowed && !policy.overridden
            ? 'border-[color:var(--nu-rule)] bg-white text-[color:var(--nu-ink)]'
            : 'border-[color:var(--nu-signal-line)] bg-[color:var(--nu-signal-soft)] text-[color:var(--nu-signal-text)]';
        const badgeText = policy.overridden ? 'Used anyway' : policy.allowed ? 'Available' : 'Hidden';
        const statusNote = policy.overridden
            ? 'Smaller than recommended: it may follow instructions or call tools poorly.'
            : policy.reason;
        const badgeClasses = `model-control rounded-full border ${badgeClass}`;
        const overrideButton = editable && policy.overridable
            ? (policy.overridden
                ? `<button type="button" onclick="revokeSmallModel(${jsArg(name)})" class="nu-btn nu-btn-secondary model-control">Hide again</button>`
                : `<button type="button" onclick="allowSmallModel(${jsArg(name)})" class="nu-btn nu-btn-secondary model-control">Use anyway</button>`)
            : '';
        return `
                <tr>
                    <td data-label="Model" class="model-name nu-code">${escapeHtml(name)}</td>
                    <td data-label="Context Size" data-limit-cell="maxToken" data-model="${escapeHtml(name)}">${limitCell(name, 'maxToken', index)}</td>
                    <td data-label="Max Output" data-limit-cell="maxOutput" data-model="${escapeHtml(name)}">${limitCell(name, 'maxOutput', index)}</td>
                    <td data-label="For coding">
                        ${statusNote ? `
                            <details>
                                <summary class="${badgeClasses}">${badgeText}</summary>
                                <p class="model-status-note text-[color:var(--nu-muted)]">${escapeHtml(statusNote)}</p>
                            </details>
                        ` : `<span class="${badgeClasses}">${badgeText}</span>`}
                    </td>
                    <td>${editable ? `
                        <div class="model-actions">
                            ${overrideButton}
                            <button type="button" onclick="removeModel(${jsArg(name)})"
                                class="nu-btn nu-btn-danger model-control">Remove</button>
                        </div>
                    ` : ''}</td>
                </tr>
            `}).join('');
}

// Catalog-backed providers (Trustant, internal Ollama) carry limits from
// status.json; Private AI and own-host Ollama only have what discovery reports.
function isCatalogProvider() {
    if (config.provider === 'private') return false;
    if (config.provider === 'ollama') return !config.ollama_active && !isOwnHostMode();
    return !!config.provider;
}

// One limit cell: the input (free value or a preset from its datalist)
// and a line saying where the value comes from.
function limitCell(name, field, index) {
    const entry = (config.models || {})[name];
    const catalog = isCatalogProvider();
    const max = ModelLimits.providerMax(entry, field, discoveredLimits[name], catalog);
    const presets = field === 'maxToken'
        ? ModelLimits.contextPresets(max)
        : ModelLimits.outputPresets(max, effectiveContext(entry));
    const value = field === 'maxToken' ? effectiveContext(entry) : effectiveMaxOutput(entry);
    const source = ModelLimits.sourceText(ModelLimits.limitSource(entry, field, catalog));
    const label = field === 'maxToken' ? 'Context Size' : 'Max Output';
    const listId = `limit-presets-${field}-${index}`;
    const what = field === 'maxToken' ? 'Context window' : 'Maximum output tokens';
    const hint = `${what}: pick a preset or type a value (e.g. 256K). Empty uses the default `
        + `(${formatSize(field === 'maxToken' ? DEFAULT_CONTEXT : DEFAULT_MAX_OUTPUT)}).`
        + (max ? ` The provider reports up to ${max}.` : '');
    return `
                        <input type="text" value="${escapeHtml(formatSize(value))}" list="${listId}"
                            aria-label="${label} for ${escapeHtml(name)}" aria-describedby="${listId}-source"
                            onchange="setModelLimit(${jsArg(name)}, '${field}', this.value, this)"
                            title="${escapeHtml(hint)}"
                            class="nu-input nu-code model-limit px-2 py-1 text-xs">
                        <datalist id="${listId}">${presets.map(p =>
                    `<option value="${escapeHtml(p.value)}"${p.label ? ` label="${escapeHtml(p.label)}"` : ''}></option>`).join('')}</datalist>
                        <span id="${listId}-source" class="model-limit-source">${escapeHtml(source)}</span>`;
}

// After a change, redraw only that row's two limit cells: a full table
// render would move the focus away from the next field.
function refreshLimitCells(name) {
    const keys = Object.keys(config.models || {});
    const index = keys.indexOf(name);
    if (index < 0) return;
    for (const cell of document.querySelectorAll('[data-limit-cell]')) {
        if (cell.dataset.model !== name) continue;
        const focused = cell.contains(document.activeElement);
        cell.innerHTML = limitCell(name, cell.dataset.limitCell, index);
        if (focused) cell.querySelector('input').focus();
    }
}

async function refreshModelsFromStatus() {
    const btn = document.getElementById('refreshModelsBtn');
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Refreshing…';
    try {
        const resp = await fetch('/api/status');
        if (!resp.ok) {
            showPageNotice('Failed to refresh models: ' + (await resp.text()), 'error');
            return;
        }
        const status = await resp.json();
        if (status && status.error) {
            showPageNotice('Failed to refresh models: ' + status.error, 'error');
            return;
        }
        const sec = status && status[config.provider];
        if (!sec || !sec.models) {
            showPageNotice('Status response has no models for provider: ' + config.provider, 'error');
            return;
        }
        config.models = sec.models;
        config.pi = { default: sec.default || '' };
        if (typeof sec.modelsVersion === 'number') {
            if (!config.model_versions) config.model_versions = {};
            config.model_versions[config.provider] = sec.modelsVersion;
        }
        renderModels();
        renderPiSelect();
    } catch (e) {
        showPageNotice('Error refreshing models: ' + e.message, 'error');
    } finally {
        btn.disabled = false;
        btn.textContent = orig;
    }
}

/**
 * Write one of the two limits for a model. An empty box deletes the key
 * rather than storing 0: Go treats absent and zero identically
 * (omitempty plus the `> 0` guards), so a stored 0 would only mislead
 * whoever reads trustant.json.
 */
function setModelLimit(name, field, value, input) {
    if (!config.models) config.models = {};
    let entry = config.models[name];
    if (entry == null || typeof entry !== 'object') {
        entry = {};
        config.models[name] = entry;
    }
    const n = parseSizeInput(value);
    if (Number.isNaN(n)) {
        showPageNotice('Invalid size (use e.g. 256K or 262144)', 'error');
        if (input) {
            input.value = field === 'maxToken'
                ? formatSize(effectiveContext(config.models[name]))
                : formatSize(effectiveMaxOutput(config.models[name]));
        }
        return;
    }
    const max = ModelLimits.providerMax(entry, field, discoveredLimits[name], isCatalogProvider());
    ModelLimits.setUserLimit(entry, field, n);
    if (n !== null && max && n > max) {
        showPageNotice(`${name}: ${formatSize(n)} is above what the provider reports (${max}); the model may refuse longer requests.`, 'warning');
    }
    refreshLimitCells(name);
}

function hasModelRole(entry, roles) {
    const got = Array.isArray(entry?.roles) ? entry.roles.map(r => String(r).toLowerCase()) : [];
    return roles.some(role => got.includes(role));
}

function piModelPolicy(name, entry) {
    const id = String(name || '').toLowerCase();
    if (!id) return { allowed: false, reason: 'model id is empty' };
    if (entry && entry.enabled === false) {
        return { allowed: false, reason: entry.reason || 'disabled by model catalog' };
    }
    if (hasModelRole(entry, ['embedding', 'embed', 'rerank', 'vector'])) {
        return { allowed: false, reason: 'not a chat/coding model' };
    }
    // The catalog still calls this capability "opencode"; it is
    // metadata supplied by the provider, not the persisted runtime.
    if (hasModelRole(entry, ['opencode', 'agent', 'coding', 'chat'])) {
        return { allowed: true, reason: '' };
    }
    const blocked = [
        'embedding',
        'embed-text',
        'nomic-embed',
        'gte-',
        'bge-',
        'rerank',
        'whisper',
        'tts',
        'vision',
        'audio'
    ];
    if (blocked.some(part => id.includes(part))) {
        return { allowed: false, reason: 'not suitable for Pi agent work' };
    }
    // Size rules: the only ones the user can lift with "Use anyway".
    // Everything above cannot work as a chat model, so it stays blocked.
    let small = '';
    if (['/tiny:', '/small:', 'flash:e4b'].some(part => id.includes(part))) {
        small = 'not suitable for Pi agent work';
    }
    const match = /(^|[/:_-])([0-9]+(?:\.[0-9]+)?)b($|[/:_-])/i.exec(id);
    if (match && parseFloat(match[2]) > 0 && parseFloat(match[2]) < 20) {
        small = 'below the recommended 20B minimum';
    }
    if (small) {
        if (entry && entry.allowSmall === true) {
            return { allowed: true, reason: '', overridable: true, overridden: true };
        }
        return { allowed: false, reason: small, overridable: true };
    }
    return { allowed: true, reason: '' };
}

/**
 * "Use anyway": lets a model below the recommended size be chosen for Pi.
 * The user is warned first; only the size rules are lifted (piModelPolicy).
 */
function allowSmallModel(name) {
    const ok = window.confirm(
        name + ' is smaller than the recommended 20B minimum for Pi agent work.\n\n' +
        'Small models often misread instructions, produce broken tool calls and edit code poorly. ' +
        'You can use it anyway, and hide it again at any time.\n\nUse it anyway?');
    if (!ok) return;
    setSmallModelOverride(name, true);
}

function revokeSmallModel(name) {
    setSmallModelOverride(name, false);
}

function setSmallModelOverride(name, on) {
    if (!config.models) config.models = {};
    let entry = config.models[name];
    if (entry == null || typeof entry !== 'object') {
        entry = {};
        config.models[name] = entry;
    }
    if (on) entry.allowSmall = true;
    else delete entry.allowSmall;
    // A default that is no longer allowed must be chosen again.
    if (!on && config.pi?.default === name) config.pi.default = '';
    renderModels();
    renderPiSelect();
}

function piModelNames() {
    return Object.keys(config.models || {})
        .filter(name => piModelPolicy(name, config.models[name]).allowed);
}

function renderPiSelect() {
    const keys = piModelNames();
    const def = config.pi?.default || '';
    populateSelect('piDefault', keys, keys.includes(def) ? def : '');
}

function populateSelect(id, options, selected) {
    const el = document.getElementById(id);
    el.innerHTML = '';
    if (options.length === 0) {
        const opt = document.createElement('option');
        opt.value = '';
        opt.textContent = '(no models available)';
        el.appendChild(opt);
        return;
    }
    // If the previously selected value is not in the new list, surface it
    // as a stale option so the user can see they must reselect.
    const stale = selected && !options.includes(selected);
    if (stale) {
        const opt = document.createElement('option');
        opt.value = selected;
        opt.textContent = selected + ' (no longer available — please re-select)';
        opt.disabled = true;
        opt.selected = true;
        el.appendChild(opt);
    }
    // No saved default (e.g. right after Private AI discovery): show an
    // explicit empty choice instead of letting the browser display the
    // first model, which would look selected while the backend has none.
    // Save & Configure stays blocked until the user picks a model.
    if (!selected) {
        const placeholder = document.createElement('option');
        placeholder.value = '';
        placeholder.textContent = 'Select the default model…';
        placeholder.disabled = true;
        placeholder.selected = true;
        el.appendChild(placeholder);
    }
    for (const o of options) {
        const opt = document.createElement('option');
        opt.value = o;
        opt.textContent = o;
        if (!stale && o === selected) opt.selected = true;
        el.appendChild(opt);
    }
}

function showAddModelModal() {
    document.getElementById('newModelName').value = '';
    setAddModelError('');
    // Prefilled rather than blank, so the value that will be applied is
    // visible and can be edited instead of guessed at.
    document.getElementById('newModelContext').value = formatSize(DEFAULT_CONTEXT);
    document.getElementById('newModelMaxOutput').value = formatSize(DEFAULT_MAX_OUTPUT);
    document.getElementById('addModelModal').classList.remove('hidden');
    document.getElementById('addModelModal').classList.add('flex');
    document.getElementById('newModelName').focus();
}

function hideAddModelModal() {
    document.getElementById('addModelModal').classList.add('hidden');
    document.getElementById('addModelModal').classList.remove('flex');
}

// Validation of the Add Model dialog is reported inside it, next to
// the buttons, not with alert() (#235). field is the input to focus.
function setAddModelError(message, field) {
    const el = document.getElementById('addModelError');
    el.textContent = message;
    el.classList.toggle('hidden', !message);
    if (field) document.getElementById(field).focus();
}

function addModel() {
    const name = document.getElementById('newModelName').value.trim();
    if (!name) {
        setAddModelError('Model name is required', 'newModelName');
        return;
    }
    // Only the name is mandatory: an empty size box means "use the
    // default", which is what the table's inputs mean too.
    const ctx = parseSizeInput(document.getElementById('newModelContext').value);
    if (Number.isNaN(ctx)) {
        setAddModelError('Invalid context size (use e.g. 256K or 262144)', 'newModelContext');
        return;
    }
    const out = parseSizeInput(document.getElementById('newModelMaxOutput').value);
    if (Number.isNaN(out)) {
        setAddModelError('Invalid max output (use e.g. 8192)', 'newModelMaxOutput');
        return;
    }
    if (!config.models) config.models = {};
    // The modal is prefilled with the defaults: an unchanged default is
    // not stored, so the table shows it as the default and a later
    // discovery can still fill in what the provider reports.
    const entry = {};
    if (ctx !== null && ctx !== DEFAULT_CONTEXT) ModelLimits.setUserLimit(entry, 'maxToken', ctx);
    if (out !== null && out !== DEFAULT_MAX_OUTPUT) ModelLimits.setUserLimit(entry, 'maxOutput', out);
    config.models[name] = entry;
    renderModels();
    renderPiSelect();
    hideAddModelModal();
}

function removeModel(name) {
    if (config.models) {
        delete config.models[name];
        renderModels();
        renderPiSelect();
    }
}

function buildConfig() {
    let baseURL = config.base_url || '';
    // Only rebuild base_url from inputs in own-host mode. Internal mode
    // shows a read-only note instead of inputs, so we keep whatever
    // base_url is already in config.
    if (config.provider === 'ollama' && !config.ollama_active && isOwnHostMode()) {
        const host = document.getElementById('ollamaHost').value.trim();
        const port = document.getElementById('ollamaPort').value.trim();
        baseURL = `http://${host}:${port}/v1`;
    }
    const notebook = {
        repository: document.getElementById('notebookRepository').value.trim(),
        ref: document.getElementById('notebookRef').value.trim()
    };
    const notebookToken = document.getElementById('notebookGitHubToken').value.trim();
    if (notebookToken) notebook.github_token = notebookToken;
    if (document.getElementById('notebookClearToken').checked) {
        notebook.clear_token = true;
    }
    return {
        provider: config.provider || '',
        base_url: baseURL,
        api_key: config.api_key || '',
        model_versions: config.model_versions || {},
        models: config.models || {},
        pi: {
            default: document.getElementById('piDefault').value.trim()
        },
        git: {
            user: document.getElementById('gitUser').value.trim(),
            email: document.getElementById('gitEmail').value.trim()
        },
        notebook
    };
}

function validateNotebookConfiguration() {
    const repository = document.getElementById('notebookRepository').value.trim();
    const ref = document.getElementById('notebookRef').value.trim();
    if (!repository) return 'Template repository is required';
    if (!ref) return 'Template branch / ref is required';
    return null;
}

// Without a default model the save would fail deep in the probe with
// "pi.default not defined". Catch it here so the user gets an
// actionable message instead of an internal diagnostic.
function validatePiDefault() {
    if (document.getElementById('piDefault').value.trim()) return null;
    return 'Please select the default model before saving.';
}

function validateOllamaHost() {
    if (config.provider !== 'ollama') return null;
    // An active saved instance owns the endpoint and the hand-typed
    // host card is hidden, so there is nothing to validate.
    if (config.ollama_active) return null;
    if (!isOwnHostMode()) return null;
    const host = document.getElementById('ollamaHost').value.trim();
    const port = document.getElementById('ollamaPort').value.trim();
    if (!host) return 'Ollama hostname is required';
    if (!/^[a-zA-Z0-9.\-]+$/.test(host)) return 'Ollama hostname contains invalid characters';
    if (!/^\d+$/.test(port)) return 'Ollama port must be a number';
    const p = parseInt(port, 10);
    if (p < 1 || p > 65535) return 'Ollama port must be between 1 and 65535';
    return null;
}

function setSaveStatus(msg, kind) {
    const el = document.getElementById('saveStatus');
    el.classList.remove('hidden', 'text-[color:var(--nu-muted)]', 'text-[color:var(--nu-success)]', 'text-[color:var(--nu-danger)]', 'bg-[color:var(--nu-danger-soft)]', 'border-[color:var(--nu-danger-line)]');
    if (kind === 'error') {
        el.classList.add('text-[color:var(--nu-danger)]', 'bg-[color:var(--nu-danger-soft)]', 'border-[color:var(--nu-danger-line)]');
        el.innerHTML = '';
        const span = document.createElement('span');
        span.textContent = msg;
        el.appendChild(span);
        el.appendChild(document.createTextNode(' '));
        const retry = document.createElement('button');
        retry.textContent = 'Retry';
        retry.className = 'nu-btn nu-btn-danger text-xs min-h-0 ml-2 px-3 py-1';
        retry.onclick = saveAndConfigure;
        el.appendChild(retry);
    } else if (kind === 'ok') {
        el.classList.add('text-[color:var(--nu-success)]');
        el.textContent = msg;
    } else {
        el.classList.add('text-[color:var(--nu-muted)]');
        el.textContent = msg;
    }
}

// Predefined environment variables.
//
// Deliberately not an EnvTable: that component is bound to one app's
// dev/prod pair and posts to /api/appconfig/<name>, which is both the
// wrong shape and the wrong endpoint here.
//
// There is no Save button: every mutation persists through
// persistPredefinedEnv(). A palette that needed a separate click was
// lost whenever the user pressed the page's own Save Configuration,
// which navigates away on success.
let predefinedEnvVars = [];
// Nothing may be saved before the palette has loaded. The table starts
// holding a placeholder row with no inputs, so a save that read it would
// post an empty set — and POST /api/predefined-env replaces the WHOLE
// set, erasing predefined_env in trustant.json.
let predefinedEnvLoaded = false;
// Rows the last save refused because they have a value and no name.
let predefinedEnvNameErrors = new Set();

function isNamelessPredefinedEnv(v) {
    return EnvTable.nameless.is({ name: v.name, dev_value: v.value });
}

function showPredefinedEnvNameErrors() {
    if (predefinedEnvScope) return; // other rows are on screen
    EnvTable.nameless.mark(document.getElementById('predefinedEnvTableBody'), (i) => {
        const v = predefinedEnvVars[i];
        return predefinedEnvNameErrors.has(v) && isNamelessPredefinedEnv(v);
    });
}

// Marks the rows that have a value and no name, with the same rule and
// words as the variables editor of an app (js/envtable.js). Returns the
// message for the first one, or ''.
function checkPredefinedEnvNames() {
    predefinedEnvNameErrors = new Set(predefinedEnvVars.filter(isNamelessPredefinedEnv));
    showPredefinedEnvNameErrors();
    return predefinedEnvNameErrors.size
        ? EnvTable.nameless.message(predefinedEnvVars.findIndex(isNamelessPredefinedEnv)) : '';
}

// For a button that would reload the table or leave the page, and lose
// the row: reports it, brings it on screen and moves the focus there.
// The save on edit does not: it would take the focus while typing.
function refuseNamelessPredefinedEnv() {
    const message = checkPredefinedEnvNames();
    if (!message) return '';
    if (predefinedEnvScope) setPredefinedEnvScope('');
    setPredefinedEnvStatus(message, 'error');
    document.getElementById('predefinedEnvTableBody')
        .querySelectorAll('tr')[predefinedEnvVars.findIndex(isNamelessPredefinedEnv)]
        ?.querySelector('input')?.focus();
    return message;
}

// Which pool the table is showing: '' for development, or a production
// apihost. A flat list would show the same name several times with no way
// to tell which cluster each value belongs to.
let predefinedEnvScope = '';
let predefinedEnvProduction = {};
// Masked by default: these are real secrets on screen.
let predefinedEnvRevealed = {};

function setPredefinedEnvScope(scope) {
    predefinedEnvScope = scope || '';
    predefinedEnvRevealed = {};
    renderPredefinedEnv();
}

function currentPredefinedEnvRows() {
    if (!predefinedEnvScope) return predefinedEnvVars;
    // Production is grouped host → producing app; rows are listed app by
    // app, each marked "shared by <app>".
    const byApp = predefinedEnvProduction[predefinedEnvScope] || {};
    return Object.keys(byApp).sort().flatMap(app =>
        (byApp[app] || []).map(v => Object.assign({}, v, { app: v.app || app })));
}

function togglePredefinedEnvReveal(name) {
    predefinedEnvRevealed[name] = !predefinedEnvRevealed[name];
    renderPredefinedEnv();
}

function renderPredefinedEnvScopes() {
    const select = document.getElementById('predefinedEnvScope');
    if (!select) return;
    const hosts = Object.keys(predefinedEnvProduction).sort();
    select.innerHTML = ['<option value="">Development</option>']
        .concat(hosts.map(h => `<option value="${escapeHtml(h)}">Production — ${escapeHtml(h)}</option>`))
        .join('');
    select.value = predefinedEnvScope;
}

function renderPredefinedEnv() {
    const tbody = document.getElementById('predefinedEnvTableBody');
    renderPredefinedEnvScopes();
    const rows = currentPredefinedEnvRows();
    if (rows.length === 0) {
        tbody.innerHTML = '<tr><td colspan="3" class="text-sm text-[color:var(--nu-muted)] py-3">'
            + (predefinedEnvScope
                ? 'No values have been resolved for this host yet.'
                : 'No shared variables yet.') + '</td></tr>';
        return;
    }
    // Production is a view only: its values are written by a publish, and
    // there is no per-host editor here.
    const viewOnly = Boolean(predefinedEnvScope);
    tbody.innerHTML = rows.map((v, i) => {
        // An app-produced row is derived from that app's .env.shared and
        // is replaced on the next refresh, so editing it here would
        // silently do nothing. It still carries hidden inputs: the save
        // path reads the DOM, and a row with no inputs would be dropped
        // from the set it posts.
        const readOnly = viewOnly || Boolean(v.app);
        const nameCell = readOnly
            ? `<span class="nu-code text-sm">${escapeHtml(v.name)}</span>
                       ${v.app ? `<span class="text-xs text-[color:var(--nu-muted)] ml-2">shared by ${escapeHtml(v.app)}</span>` : ''}
                       <input type="hidden" value="${escapeHtml(v.name)}"
                            data-predefined-env="name" data-index="${i}">`
            : `<input type="text" value="${escapeHtml(v.name)}"
                            placeholder="VARIABLE_NAME"
                            data-predefined-env="name" data-index="${i}"
                            oninput="updatePredefinedEnv(${i}, 'name', this.value)"
                            onblur="flushPredefinedEnv()"
                            class="nu-input nu-code w-full px-2 py-1 text-sm">
                       ${EnvTable.nameless.errorHtml}`;
        const valueCell = readOnly
            ? `<span class="nu-code text-sm text-[color:var(--nu-muted)]">${escapeHtml(predefinedEnvRevealed[v.name] ? v.value : maskValue(v.value))}</span>
                       <input type="hidden" value="${escapeHtml(v.value)}"
                            data-predefined-env="value" data-index="${i}">`
            : `<input type="text" value="${escapeHtml(v.value)}"
                            data-predefined-env="value" data-index="${i}"
                            oninput="updatePredefinedEnv(${i}, 'value', this.value)"
                            onblur="flushPredefinedEnv()"
                            class="nu-input nu-code w-full px-2 py-1 text-sm">`;
        // A read-only row cannot be edited, but it must still be
        // removable: a derived entry whose producer was deleted, or
        // which the producer stopped exporting, is otherwise stuck in
        // the pool forever. It deletes by NAME against the server rather
        // than by splicing the model, because the bulk save carries
        // app-produced entries over and would put it straight back.
        const action = readOnly
            ? `<button type="button" onclick="togglePredefinedEnvReveal(${jsArg(v.name)})"
                            class="nu-btn nu-btn-secondary nu-btn-compact">${predefinedEnvRevealed[v.name] ? 'Hide' : 'Show'}</button>
                       <button type="button" onclick="deletePredefinedEnvVar(${jsArg(v.name)}, ${jsArg(v.app || '')})"
                            class="nu-btn nu-btn-secondary nu-btn-compact ml-1">Remove</button>`
            : `<button type="button" onclick="removePredefinedEnvRow(${i})"
                            class="nu-btn nu-btn-secondary nu-btn-compact">Remove</button>`;
        return `
                <tr>
                    <td class="pr-2 py-1">${nameCell}</td>
                    <td class="pr-2 py-1">${valueCell}</td>
                    <td class="text-right py-1">${action}</td>
                </tr>`;
    }).join('');
    showPredefinedEnvNameErrors();
}

// Typing fires oninput per keystroke, so the edit path is debounced.
// Every other mutation persists straight away.
const PREDEFINED_ENV_DEBOUNCE_MS = 600;
let predefinedEnvDebounce = null;

function updatePredefinedEnv(index, field, value) {
    predefinedEnvVars[index][field] = value;
    showPredefinedEnvNameErrors();
    setPredefinedEnvStatus('Saving…', 'info');
    if (predefinedEnvDebounce) clearTimeout(predefinedEnvDebounce);
    predefinedEnvDebounce = setTimeout(() => {
        predefinedEnvDebounce = null;
        // Never re-render on this path: renderPredefinedEnv() rebuilds
        // the whole tbody and would steal focus mid-keystroke.
        persistPredefinedEnv({ rerender: false });
    }, PREDEFINED_ENV_DEBOUNCE_MS);
}

// Run a pending debounced save now. Bound to each row input's blur and
// to page-hide, so the last keystrokes cannot escape unsaved.
function flushPredefinedEnv() {
    if (!predefinedEnvDebounce) return;
    clearTimeout(predefinedEnvDebounce);
    predefinedEnvDebounce = null;
    persistPredefinedEnv({ rerender: false });
}

// A fresh row is empty, and the server drops empty rows, so
// saving here would POST a no-op. It persists on the first edit.
function addPredefinedEnvRow() {
    if (predefinedEnvScope) {
        setPredefinedEnvStatus('Production values come from publishing the producing application.', 'info');
        return;
    }
    if (!predefinedEnvEditable()) return;
    predefinedEnvVars.push({ name: '', value: '' });
    renderPredefinedEnv();
}

function removePredefinedEnvRow(index) {
    // Belt and braces: the button is not rendered for these rows, and the
    // server carries them over regardless, but removing one from the
    // model would still make the table disagree with what is stored.
    if (predefinedEnvVars[index] && predefinedEnvVars[index].app) return;
    // A queued edit would re-add the row it is holding in the DOM.
    if (predefinedEnvDebounce) {
        clearTimeout(predefinedEnvDebounce);
        predefinedEnvDebounce = null;
    }
    predefinedEnvVars.splice(index, 1);
    renderPredefinedEnv();
    persistPredefinedEnv({ rerender: false, fromModel: true });
}

// Remove one variable by name, server-side. This is the path for rows
// the bulk save cannot drop: app-produced ones, which the server carries
// over deliberately, and production ones, which this page never posts.
//
// An app-produced entry is derived, so removing it here is not durable
// while its producer still exports it. Saying so is the honest
// description of the button, and it points at the real fix.
async function deletePredefinedEnvVar(name, app) {
    if (refuseNamelessPredefinedEnv()) return;
    if (app) {
        const ok = confirm(
            name + ' is shared by ' + app + '.\n\n'
            + 'Removing it here will not stop ' + app + ' exporting it: it comes back '
            + 'the next time ' + app + ' is launched. To stop it for good, remove the '
            + 'entry from ' + app + "'s .env.shared.\n\nRemove it anyway?");
        if (!ok) return;
    } else if (!confirm('Remove ' + name + ' from the shared variables?')) {
        return;
    }

    setPredefinedEnvStatus('Removing…', 'info');
    try {
        const resp = await fetch('/api/predefined-env?name=' + encodeURIComponent(name), {
            method: 'DELETE'
        });
        if (!resp.ok) throw new Error(await resp.text());
    } catch (e) {
        setPredefinedEnvStatus('Could not remove ' + name + ': ' + e.message, 'error');
        return;
    }
    // Reload rather than splice: the delete spans the development pool
    // and every production host, so the model here is not enough to
    // know what is left.
    // A failed reload keeps its own error message.
    if (!await loadPredefinedEnv()) return;
    setPredefinedEnvStatus('Removed ' + name + '.', 'success');
}

// Same rules as parseEnvFile in configure_appenv.go: trim the line, skip empty
// lines and comments, split on the FIRST '=', trim both sides. No
// `export ` stripping and no quote unwrapping — the two paths have to
// agree, so this parser is deliberately as plain as the Go one.
function parsePredefinedEnvText(text) {
    const parsed = [];
    for (const rawLine of text.split('\n')) {
        const line = rawLine.trim();
        if (line === '' || line.startsWith('#')) continue;
        const eq = line.indexOf('=');
        if (eq < 0) continue;
        parsed.push({
            name: line.slice(0, eq).trim(),
            value: line.slice(eq + 1).trim()
        });
    }
    return parsed;
}

async function importPredefinedEnvFile(input) {
    if (predefinedEnvScope) {
        input.value = '';
        setPredefinedEnvStatus('Switch to Development to import variables.', 'info');
        return;
    }
    const file = input.files && input.files[0];
    // Reset first so re-picking the same file fires `change` again.
    input.value = '';
    if (!file) return;
    if (!predefinedEnvEditable()) return;

    let text;
    try {
        text = await file.text();
    } catch (e) {
        setPredefinedEnvStatus('Could not read the file: ' + e.message, 'error');
        return;
    }
    // Any text file is welcome, but the picker now offers binaries too.
    // File.text() decodes arbitrary bytes without throwing, so reject
    // here instead of letting mojibake become variable rows: a NUL byte
    // or a U+FFFD from a failed UTF-8 decode means this is not text.
    if (/[\0�]/.test(text)) {
        setPredefinedEnvStatus('That looks like a binary file, not a text file.', 'error');
        return;
    }
    const parsed = parsePredefinedEnvText(text);
    if (parsed.length === 0) {
        setPredefinedEnvStatus('No variables found in that file.', 'error');
        return;
    }

    // Validate everything before merging anything: a partial import
    // would leave the table in a state the user did not choose.
    const namePattern = /^[A-Za-z_][A-Za-z0-9_]*$/;
    for (const v of parsed) {
        if (!namePattern.test(v.name)) {
            setPredefinedEnvStatus('Invalid variable name: ' + v.name, 'error');
            return;
        }
    }
    // Same limit the server enforces in handlePostPredefinedEnv.
    const merged = predefinedEnvVars.slice();
    for (const v of parsed) {
        const existing = merged.findIndex(row => row.name.trim() === v.name);
        if (existing >= 0) {
            merged[existing] = { name: merged[existing].name, value: v.value };
        } else {
            merged.push({ name: v.name, value: v.value });
        }
    }
    if (merged.length > 256) {
        setPredefinedEnvStatus(
            `Too many predefined variables: ${merged.length} exceeds the limit of 256.`, 'error');
        return;
    }

    predefinedEnvVars = merged;
    renderPredefinedEnv();
    // Stored straight away, like every other edit on this card. Read the
    // model, not the DOM: renderPredefinedEnv() has just rebuilt it from
    // exactly this array, and going through the table would only add a
    // way for the merge to be lost.
    await persistPredefinedEnv({ rerender: true, fromModel: true });
}

function setPredefinedEnvStatus(message, kind) {
    const el = document.getElementById('predefinedEnvStatus');
    el.textContent = message;
    el.classList.remove('text-[color:var(--nu-success)]', 'text-[color:var(--nu-danger)]', 'text-[color:var(--nu-muted)]');
    if (!message) return;
    el.classList.add(kind === 'error' ? 'text-[color:var(--nu-danger)]'
        : kind === 'ok' ? 'text-[color:var(--nu-success)]' : 'text-[color:var(--nu-muted)]');
}

// Resolves to whether the palette was read.
async function loadPredefinedEnv() {
    try {
        const resp = await fetch('/api/predefined-env');
        if (!resp.ok) throw new Error(await resp.text());
        const data = await resp.json();
        predefinedEnvVars = Array.isArray(data.vars) ? data.vars : [];
        predefinedEnvProduction = data.production || {};
        // Only a successful load licenses a save. On the failure path
        // below predefinedEnvVars is [], and saving that would erase the
        // very palette we could not read.
        predefinedEnvLoaded = true;
    } catch (e) {
        predefinedEnvVars = [];
        // Also after an earlier successful load: the model is empty now.
        predefinedEnvLoaded = false;
        setPredefinedEnvStatus('Could not load predefined variables: ' + e.message, 'error');
    }
    renderPredefinedEnv();
    scrollToSharedVariables();
    return predefinedEnvLoaded;
}

// Edits made while the palette is not loaded are never saved, so refuse
// them instead of showing rows that will be lost.
function predefinedEnvEditable() {
    if (predefinedEnvLoaded) return true;
    setPredefinedEnvStatus('The shared variables are not loaded. Reload the page and try again.', 'error');
    return false;
}

// The card is rendered after /api/configuration resolves, so the
// browser's native fragment scroll has already fired against markup that
// did not exist. Arriving from the app list must land on the section.
let sharedVariablesScrolled = false;
function scrollToSharedVariables() {
    if (document.getElementById('configurationSettings').classList.contains('is-loading')) return;
    if (sharedVariablesScrolled || location.hash !== '#sharedVariables') return;
    const card = document.getElementById('sharedVariables');
    if (!card) return;
    sharedVariablesScrolled = true;
    card.scrollIntoView({ behavior: 'smooth', block: 'start' });
    card.classList.add('ring-2', 'ring-[color:var(--nu-accent)]');
    setTimeout(() => card.classList.remove('ring-2', 'ring-[color:var(--nu-accent)]'), 2000);
}

// The table, not the model, is the source of truth at save time. The row
// inputs bind with `oninput`, but relying on any event to have fired is
// what once made saving silently store nothing: a row still empty in the
// model is dropped by the server as "not filled in yet".
// Reading the DOM here cannot lose an edit the user can see.
function collectPredefinedEnvRows() {
    const tbody = document.getElementById('predefinedEnvTableBody');
    const names = tbody.querySelectorAll('input[data-predefined-env="name"]');
    const rows = [];
    names.forEach(nameInput => {
        const i = nameInput.dataset.index;
        const valueInput = tbody.querySelector(
            `input[data-predefined-env="value"][data-index="${i}"]`);
        const row = {
            name: nameInput.value,
            value: valueInput ? valueInput.value : ''
        };
        // The inputs do not carry the producing app. Without it the next
        // render would offer an app-produced row for editing, and the
        // server discards those edits.
        const known = predefinedEnvVars[i];
        if (known && known.app) row.app = known.app;
        rows.push(row);
    });
    return rows;
}

// The single persistence path for the card. Every mutation ends here;
// there is no Save button to press and nothing is left pending.
//
// `rerender` reloads the server's canonical set (sorted, blank rows
// dropped) into the table afterwards. It must stay false on the edit
// path: re-rendering rebuilds the tbody and would steal focus from the
// field being typed into. `fromModel` sends predefinedEnvVars instead of
// the DOM, for a removal whose row is already gone from the table.
async function persistPredefinedEnv(options) {
    const opts = options || {};
    // Never write on behalf of a palette the user has not seen loaded.
    if (!predefinedEnvLoaded) return;
    // The production view shows a different map, keyed by host, which
    // this endpoint does not write. Posting its rows would replace the
    // development palette with production values.
    if (predefinedEnvScope) return;
    // The table, not the model, is the source of truth by default, so a
    // save can never miss an edit the user can see on screen.
    if (!opts.fromModel) {
        const rows = collectPredefinedEnvRows();
        // An empty read is not evidence the user cleared the palette:
        // renderPredefinedEnv() draws a placeholder row with no inputs
        // whenever the table is empty, and the same shape appears if the
        // table has not been rendered yet. Clearing is only ever
        // expressed through Remove, which saves fromModel. Posting []
        // here would replace the whole set and erase trustant.json.
        if (rows.length === 0) return;
        predefinedEnvVars = rows;
    }
    // Refused as a whole, and by the server too.
    const nameless = checkPredefinedEnvNames();
    if (nameless) {
        setPredefinedEnvStatus(nameless, 'error');
        return;
    }
    // Only a model save can post an empty set (the DOM path returns
    // above), and the model is empty only when Remove took the last row.
    const sentEmpty = opts.fromModel && predefinedEnvVars.length === 0;
    setPredefinedEnvStatus('Saving…', 'info');
    try {
        const resp = await fetch('/api/predefined-env', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ vars: predefinedEnvVars })
        });
        if (!resp.ok) {
            setPredefinedEnvStatus((await resp.text()).trim() || 'Save failed', 'error');
            return;
        }
        const data = await resp.json();
        if (opts.rerender && !await loadPredefinedEnv()) return;
        // A zero-count save is a real outcome (clearing the palette) but
        // it is also what a silently-dropped row looks like, so never
        // dress it as success — green "Saved 0 variables" is exactly how
        // this bug hid. A half-typed name is legitimately blank, though,
        // so say so plainly rather than as an error.
        //
        // The one zero count that is the user's own doing is a Remove
        // that posted an empty set: nothing could have been dropped, so
        // confirm the removal instead of saying there was nothing to do.
        if (data.count === 0 && sentEmpty) {
            setPredefinedEnvStatus('Removed. No shared variables left.', 'ok');
            return;
        }
        if (data.count === 0) {
            setPredefinedEnvStatus('Nothing to save: no variables with a name.', 'info');
            return;
        }
        setPredefinedEnvStatus(`Saved ${data.count} variable${data.count === 1 ? '' : 's'}.`, 'ok');
    } catch (e) {
        setPredefinedEnvStatus('Error saving: ' + e.message, 'error');
    }
}

// A debounced edit still in flight when the page goes away would be lost,
// which is the whole bug this card had. pagehide covers the cases
// beforeunload misses (bfcache, mobile tab switches).
window.addEventListener('beforeunload', flushPredefinedEnv);
window.addEventListener('pagehide', flushPredefinedEnv);

async function saveAndConfigure() {
    // Last: a success leaves the page, with any shared variable that
    // could not be saved.
    const err = validatePiDefault() || validateOllamaHost() || validateNotebookConfiguration()
        || refuseNamelessPredefinedEnv();
    if (err) {
        showPageNotice(err, 'error');
        return;
    }
    const cfg = buildConfig();
    const btn = document.getElementById('saveBtn');
    btn.disabled = true;
    setSaveStatus('Saving configuration…', 'info');
    try {
        const resp = await fetch('/api/configuration', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(cfg)
        });
        if (!resp.ok) {
            const text = await resp.text();
            setSaveStatus('Failed to save: ' + text, 'error');
            btn.disabled = false;
            return;
        }
        setSaveStatus('Testing connection…', 'info');
        const data = await resp.json().catch(() => ({}));
        const tm = data.testmodel || {};
        if (tm.ok) {
            setSaveStatus('Success — opening app list…', 'ok');
            // A successful save and model probe is authoritative for
            // this navigation. The one-shot flag prevents an
            // immediately concurrent catalog check from bouncing the
            // user back into Configure; normal checks resume on the
            // next app-list load.
            window.location.href = 'applist.html?configured=1';
            return;
        }
        setSaveStatus('Connection test failed: ' + (tm.error || 'unknown error'), 'error');
        btn.disabled = false;
    } catch (e) {
        setSaveStatus('Error saving: ' + e.message, 'error');
        btn.disabled = false;
    }
}

document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
        hideAddModelModal();
    }
});

document.getElementById('addModelModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideAddModelModal();
});

// Boot: version check, then load config; show reselect banner if requested
// by query string or if the cached catalog version differs from the saved one.
(async function() {
    // Guard: no provider configured -> send user to provider selection
    let cfg;
    try {
        const cfgResp = await fetch('/api/configuration');
        cfg = await cfgResp.json();
        if (!cfg || !cfg.provider) {
            window.location.href = 'index.html?choose=1';
            return;
        }
    } catch (e) {
        window.location.href = 'index.html?choose=1';
        return;
    }

    try {
        await Promise.all([loadConfig(cfg), loadVersion(), loadGitHubAccount(), loadPredefinedEnv()]);
    } catch (e) {
        console.error('Failed to load configuration:', e);
        document.getElementById('configurationLoadStatus').textContent = 'Configuration could not be loaded.';
        document.getElementById('configurationRetry').classList.remove('hidden');
        return;
    }

    // setup=1 is provider-independent: every provider must make the
    // new Pi selection explicitly because legacy opencode settings are
    // intentionally not migrated. reselect=1 remains catalog-only.
    const params = new URLSearchParams(window.location.search);
    const setupRequired = params.get('setup') === '1';
    const catalogReselect = params.get('reselect') === '1'
        && config.provider !== 'ollama'
        && config.provider !== 'private';
    if (setupRequired || catalogReselect) {
        if (setupRequired) {
            document.getElementById('configurationBannerMessage').innerHTML =
                'Choose the Pi model to complete the runtime setup, then click <strong>Save &amp; Configure</strong>.';
        }
        document.getElementById('reselectBanner').classList.remove('hidden');
    }

    // Show the completed form in one paint, after the provider-specific
    // panels and rows have reached their initial sizes.
    document.getElementById('configurationLoading').classList.add('hidden');
    document.getElementById('configurationSettings').classList.remove('is-loading');
    scrollToSharedVariables();
})();
window.addEventListener('beforeunload', () => {
    if (window.githubAccountForm) window.githubAccountForm.stopPolling();
});
