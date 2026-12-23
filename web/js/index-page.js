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

// The script of index.html: splash, provider choice and first configuration
// (spec/1-index.md). A classic script at the end of the body, after the shared
// modules: its functions stay global for the inline handlers of the page, and
// it expects the elements above it to exist when it runs.

let currentConfig = null;
let bootStatus = null;

function showProviderModal() {
    document.getElementById('providerModal').classList.remove('hidden');
    document.getElementById('providerModal').classList.add('flex');
}

function hideProviderModal() {
    document.getElementById('providerModal').classList.add('hidden');
    document.getElementById('providerModal').classList.remove('flex');
}

function showRegisterOverlay(url) {
    document.getElementById('registerIframe').src = url;
    document.getElementById('registerOverlay').classList.remove('hidden');
    document.getElementById('registerOverlay').classList.add('flex');
}

function hideRegisterOverlay() {
    document.getElementById('registerOverlay').classList.add('hidden');
    document.getElementById('registerOverlay').classList.remove('flex');
    document.getElementById('registerIframe').src = 'about:blank';
}

function cancelRegister() {
    hideRegisterOverlay();
    // During a reauthentication Cancel only gives up on it.
    const reauth = _trustantReauthResolve;
    if (reauth) {
        _trustantReauthResolve = null;
        reauth(false);
        return;
    }
    showProviderModal();
}

async function fetchStatus() {
    try {
        const resp = await fetch('/api/status');
        if (!resp.ok) return null;
        const data = await resp.json();
        if (data && typeof data === 'object' && !data.error) return data;
        return null;
    } catch (e) {
        return null;
    }
}

function catalogSelectionError(providerLabel, section) {
    const models = section && section.models;
    const defaultModel = String((section && section.default) || '').trim();
    // Catalog-backed providers have no later discovery step. Treat an
    // empty or internally inconsistent status block as unavailable so
    // it cannot become a saved configuration that fails in testmodel.
    if (!models || typeof models !== 'object' || Array.isArray(models)
        || Object.keys(models).length === 0) {
        return providerLabel + ' model catalog is empty. Please retry later.';
    }
    if (!defaultModel || !Object.prototype.hasOwnProperty.call(models, defaultModel)) {
        return providerLabel + ' model catalog has no valid default model. Please retry later.';
    }
    return '';
}

// Cloud AI is always the internal Ollama server with the recommended
// cloud models. Pointing Trustant at a user-supplied Ollama host is
// now covered by the Private AI card, so there is no mode sub-modal.
async function selectOllama() {
    hideProviderModal();
    await selectOllamaInternal();
}

async function selectOllamaInternal() {
    const catalogError = catalogSelectionError('Ollama', bootStatus && bootStatus.ollama);
    if (catalogError) {
        showPageNotice(catalogError, 'error');
        showProviderModal();
        return;
    }
    const sec = bootStatus.ollama;
    const cfg = Object.assign({}, currentConfig || {}, {
        provider: 'ollama',
        models: sec.models,
        pi: { default: sec.default || '' },
        base_url: 'http://localhost:11434/v1',
        api_key: 'dummy'
    });
    cfg.model_versions = Object.assign({}, (currentConfig && currentConfig.model_versions) || {});
    if (typeof sec.modelsVersion === 'number') {
        cfg.model_versions.ollama = sec.modelsVersion;
    }
    // Drop legacy fields if present.
    delete cfg.opencode;
    delete cfg.env;
    await saveAndRunConfiguration(cfg);
}

async function selectTrustant() {
    hideProviderModal();
    const url = (currentConfig && currentConfig.register_url) || '';
    if (!url) {
        showPageNotice('The AIP_REGISTER_URL environment variable is not set.', 'error');
        showProviderModal();
        return;
    }
    const catalogError = catalogSelectionError('Trustant', bootStatus && bootStatus.trustant);
    if (catalogError) {
        showPageNotice(catalogError, 'error');
        showProviderModal();
        return;
    }
    showRegisterOverlay(url);
}

// Private AI: the user supplies an OpenAI-compatible endpoint. Unlike
// own-host Ollama, models are discovered here in the dialog, so a
// broken endpoint is never persisted and the user goes straight through
// the normal Configuration flow instead of via configure.html.
const PRIVATE_BASE_URL_RE = /^https?:\/\/[^\s]+\/v1\/?$/;
let privateDiscovery = null;

function selectPrivate() {
    hideProviderModal();
    showPrivateError('');
    const modal = document.getElementById('privateModal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    document.getElementById('privateBaseUrl').focus();
    syncOllamaLocal();
}

// Start/Stop and status of the Ollama service on this machine, offered
// while the Base URL points at localhost.
let ollamaLocal = null;
function syncOllamaLocal() {
    const root = document.getElementById('ollamaLocalControl');
    if (!root || !window.TrustantOllamaLocal) return;
    if (!ollamaLocal) ollamaLocal = window.TrustantOllamaLocal.mount(root);
    const local = window.TrustantOllamaLocal.isLocalBaseUrl(document.getElementById('privateBaseUrl').value);
    ollamaLocal.setVisible(local);
    if (local) ollamaLocal.refresh();
}
document.getElementById('privateBaseUrl').addEventListener('change', syncOllamaLocal);

function hidePrivateModal() {
    const modal = document.getElementById('privateModal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

function cancelPrivate() {
    privateDiscovery?.abort();
    hidePrivateModal();
    showProviderModal();
}

function showPrivateError(msg) {
    const el = document.getElementById('privateError');
    if (!el) return;
    el.textContent = msg || '';
    el.classList.toggle('hidden', !msg);
}

async function confirmPrivate() {
    if (privateDiscovery) return;
    const baseUrl = document.getElementById('privateBaseUrl').value.trim();
    const apiKey = document.getElementById('privateApiKey').value.trim();

    // 1. Base URL format — blocking.
    if (!PRIVATE_BASE_URL_RE.test(baseUrl)) {
        showPrivateError('That does not look like a valid endpoint. The format is usually http(s)://.../v1');
        return;
    }
    // 2. HTTPS without a key — confirmation, not blocking. An http://
    //    endpoint with no key is the normal local case and saves silently.
    if (baseUrl.toLowerCase().startsWith('https://') && !apiKey) {
        if (!confirm('Are you sure there is no API key required? An https:// endpoint usually requires one.')) {
            return;
        }
    }

    const btn = document.getElementById('privateSaveBtn');
    const label = btn.textContent;
    const discovery = new AbortController();
    privateDiscovery = discovery;
    btn.disabled = true;
    btn.textContent = 'Discovering models…';
    showPrivateError('');

    let models;
    let limits = {};
    try {
        const resp = await fetch('/api/discover-models', {
            method: 'POST',
            signal: discovery.signal,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ base_url: baseUrl, api_key: apiKey })
        });
        const data = await resp.json().catch(() => null);
        if (!resp.ok || !data || data.error) {
            throw new Error((data && data.error) || ('HTTP ' + resp.status));
        }
        models = Array.isArray(data.models) ? data.models : [];
        limits = (data.limits && typeof data.limits === 'object') ? data.limits : {};
    } catch (e) {
        if (!discovery.signal.aborted) showPrivateError('Could not discover models: ' + e.message);
        return;
    } finally {
        privateDiscovery = null;
        btn.disabled = false;
        btn.textContent = label;
    }
    if (discovery.signal.aborted) return;
    if (models.length === 0) {
        showPrivateError('The endpoint returned no models.');
        return;
    }

    // Only the limits the endpoint reports are stored (marked as the
    // provider's); the rest stay empty and Pi applies the defaults
    // (spec/2a-config.md "Model limits").
    const modelMap = window.TrustantModelLimits.mergeDiscovered({}, models, limits);

    const cfg = Object.assign({}, currentConfig || {}, {
        provider: 'private',
        base_url: baseUrl,
        // Pi needs a non-empty key to consider the provider configured.
        api_key: apiKey || 'dummy',
        models: modelMap,
        // A user-supplied endpoint carries no catalog metadata saying
        // which model is suitable for coding, so guessing the first
        // discovered one would silently pick an embedding or tiny
        // model. Leave the default empty and make the user choose.
        pi: { default: '' }
    });
    // Drop legacy fields if present.
    delete cfg.opencode;
    delete cfg.env;

    hidePrivateModal();
    try {
        const resp = await fetch('/api/configuration', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(cfg)
        });
        if (!resp.ok) {
            showPageNotice('Failed to save configuration: ' + (await resp.text()), 'error');
            showProviderModal();
            return;
        }
    } catch (e) {
        showPageNotice('Failed to save configuration: ' + e.message, 'error');
        showProviderModal();
        return;
    }
    // The splash Configuration flow does not run on this turn: without
    // a pi.default there is nothing to probe. Setup completes on the
    // configure screen.
    showPageNoticeAfterNavigation('Connected. ' + models.length + ' model'
        + (models.length === 1 ? '' : 's')
        + ' found — select the default model to finish the setup.', 'success');
    window.location.href = 'configure.html?setup=1';
}

function isAcceptableRegisterPayload(data) {
    return data && typeof data === 'object'
        && typeof data.base_url === 'string' && data.base_url.length > 0
        && typeof data.api_key === 'string' && data.api_key.length > 0;
}

let _trustantReauthResolve = null;

window.addEventListener('message', async (event) => {
    // Only react when the iframe overlay is open.
    const overlay = document.getElementById('registerOverlay');
    if (overlay.classList.contains('hidden')) return;
    // The message sets where every prompt and the API key go: accept it
    // only from the registration page, not from an opener or other frame.
    if (event.source !== document.getElementById('registerIframe').contentWindow) return;
    const data = event.data;

    if (!isAcceptableRegisterPayload(data)) return;

    // Reauth path: only refresh base_url/api_key, then resume the
    // health-check loop. No full Configuration re-run.
    if (_trustantReauthResolve) {
        const cfg = Object.assign({}, currentConfig || {}, {
            base_url: data.base_url,
            api_key: data.api_key
        });
        hideRegisterOverlay();
        try {
            await fetch('/api/configuration', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(cfg)
            });
            const fresh = await fetch('/api/configuration');
            currentConfig = await fresh.json();
        } catch (e) {}
        const resolve = _trustantReauthResolve;
        _trustantReauthResolve = null;
        resolve(true);
        return;
    }

    if (!bootStatus || !bootStatus.trustant || !bootStatus.trustant.models) {
        showPageNotice('Status response is not available. Cannot configure Trustant.', 'error');
        hideRegisterOverlay();
        showProviderModal();
        return;
    }

    const sec = bootStatus.trustant;
    const statusPi = { default: sec.default || '' };

    const cfg = Object.assign({}, currentConfig || {}, {
        provider: 'trustant',
        models: sec.models,
        base_url: data.base_url,
        api_key: data.api_key
    });
    // Issue #51 is a hard cutover: only a Pi payload can override the
    // provider default. Legacy data.opencode is deliberately ignored.
    // An empty Pi value from an older registration page is not a real
    // selection; retain the validated status default in that case.
    const registeredPiDefault = String(
        (data.pi && typeof data.pi === 'object' && data.pi.default) || ''
    ).trim();
    cfg.pi = {
        default: registeredPiDefault || statusPi.default
    };
    cfg.model_versions = Object.assign({}, (currentConfig && currentConfig.model_versions) || {});
    if (typeof sec.modelsVersion === 'number') {
        cfg.model_versions.trustant = sec.modelsVersion;
    }
    // Drop legacy fields if present.
    delete cfg.opencode;
    delete cfg.env;
    hideRegisterOverlay();
    await saveAndRunConfiguration(cfg);
});

async function trustantReauth() {
    const url = (currentConfig && currentConfig.register_url) || '';
    if (!url) return false;
    return await new Promise(resolve => {
        _trustantReauthResolve = resolve;
        showRegisterOverlay(url);
    });
}

async function saveAndRunConfiguration(cfg) {
    let saveResult = null;
    try {
        const resp = await fetch('/api/configuration', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(cfg)
        });
        if (!resp.ok) {
            showPageNotice('Failed to save configuration: ' + (await resp.text()), 'error');
            showProviderModal();
            return;
        }
        saveResult = await resp.json();
    } catch (e) {
        showPageNotice('Failed to save configuration: ' + e.message, 'error');
        showProviderModal();
        return;
    }
    // Refresh in-memory config so subsequent flows see the new provider.
    try {
        const fresh = await fetch('/api/configuration');
        currentConfig = await fresh.json();
    } catch (e) {}
    // POST /api/configuration already performs a model probe. Honour
    // its structured auth result instead of discarding it and letting
    // the following streamed gate surface a misleading generic error.
    if (saveResult && saveResult.testmodel && saveResult.testmodel.auth_required) {
        await waitForOllamaSignin();
    }
    await runConfiguration();
}

function showConfigModal() {
    document.getElementById('configMessages').innerHTML = '';
    document.getElementById('configSpinner').classList.remove('hidden');
    document.getElementById('configDone').classList.add('hidden');
    document.getElementById('configModal').classList.remove('hidden');
    document.getElementById('configModal').classList.add('flex');
}

function hideConfigModal() {
    document.getElementById('configModal').classList.add('hidden');
    document.getElementById('configModal').classList.remove('flex');
    // After config is done, navigate to app list
    window.location.href = 'applist.html';
}

async function showSigninModal() {
    const modal = document.getElementById('signinModal');
    const loading = document.getElementById('signinLoading');
    const withLink = document.getElementById('signinWithLink');
    const withoutLink = document.getElementById('signinWithoutLink');
    const retry = document.getElementById('signinRetryBtn');
    withLink.classList.add('hidden');
    withoutLink.classList.add('hidden');
    loading.classList.remove('hidden');
    retry.disabled = true;
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    document.getElementById('signinTitle').focus();

    let url;
    try {
        const resp = await fetch('/api/ollama-connect', { signal: AbortSignal.timeout(30000) });
        if (resp.ok) url = (await resp.json()).url;
    } catch {
        // The terminal sign-in instructions are also the network fallback.
    }
    if (url) document.getElementById('ollamaConnectLink').href = url;
    withLink.classList.toggle('hidden', !url);
    withoutLink.classList.toggle('hidden', !!url);
    loading.classList.add('hidden');
    retry.disabled = false;
}

function hideSigninModal() {
    document.getElementById('signinModal').classList.add('hidden');
    document.getElementById('signinModal').classList.remove('flex');
}

let _openaiTestResolve = null;

function retryOpenAITest() {
    hideSigninModal();
    const resolve = _openaiTestResolve;
    _openaiTestResolve = null;
    if (resolve) resolve();
}

// Both the JSON connectivity probe and the streamed Pi gate can detect
// the same missing Ollama Cloud identity. Keep one managed wait point
// so Retry resumes the operation that originally required sign-in.
async function waitForOllamaSignin() {
    await new Promise(resolve => {
        _openaiTestResolve = resolve;
        showSigninModal();
    });
}

function isSigninError(message) {
    const text = String(message || '').toLowerCase();
    if (text.includes('usage limit') || text.includes('usage credits') || text.includes('quota') || text.includes('upgrade')) {
        return false;
    }
    return [
        'not logged in',
        'not signed in',
        'sign in',
        'sign-in',
        'signin',
        'unauthorized',
        'authentication',
        '401'
    ].some(token => text.includes(token));
}

async function testOpenAIConnection() {
    const isOllama = !currentConfig || currentConfig.provider !== 'trustant';
    while (true) {
        let result;
        try {
            const resp = await fetch('/api/testmodel');
            result = await resp.json();
        } catch (e) {
            result = { error: e.message };
        }

        if (!result.error) return result;

        if (isOllama) {
            if (result.auth_required || isSigninError(result.error)) {
                await waitForOllamaSignin();
                continue;
            }
            return result;
        }

        // Trustant: re-open the registration iframe so the user can
        // sign in again. On postMessage we merge {base_url, api_key}
        // into the workspace config and retry the health check.
        const reauthed = await trustantReauth();
        if (!reauthed) return result;
    }
}

async function runConfiguration() {
    showConfigModal();
    const msgEl = document.getElementById('configMessages');
    let configError = false;
    let authRequired = false;
    function appendConfigLine(line) {
        if (!line.trim()) return;
        const div = document.createElement('div');
        if (line.startsWith('AUTH_REQUIRED:')) {
            div.className = 'text-[color:var(--nu-danger)]';
            div.textContent = line.substring('AUTH_REQUIRED:'.length).trim();
            authRequired = true;
        } else {
            div.textContent = line;
            if (line.startsWith('ERROR:')) {
                div.className = 'text-[color:var(--nu-danger)]';
                configError = true;
            } else {
                div.className = line.startsWith('OK:')
                    ? 'text-[color:var(--nu-signal-text)]' : 'text-[color:var(--nu-muted)]';
            }
        }
        msgEl.appendChild(div);
        msgEl.scrollTop = msgEl.scrollHeight;
    }
    try {
        const resp = await fetch('/api/configure');
        if (!resp.ok) throw new Error('HTTP ' + resp.status);
        const reader = resp.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';
        while (true) {
            const { done, value } = await reader.read();
            if (done) break;
            buffer += decoder.decode(value, { stream: true });
            const lines = buffer.split('\n');
            buffer = lines.pop();
            lines.forEach(appendConfigLine);
        }
        appendConfigLine(buffer + decoder.decode());
    } catch (e) {
        const div = document.createElement('div');
        div.className = 'text-[color:var(--nu-danger)]';
        div.textContent = 'Error: ' + e.message;
        msgEl.appendChild(div);
        configError = true;
    }
    document.getElementById('configSpinner').classList.add('hidden');

    if (authRequired) {
        await waitForOllamaSignin();
        // Rerun the full gate, not only /api/testmodel: a successful
        // retry must also materialize Pi's global models/auth/settings.
        return runConfiguration();
    }

    if (!configError) {
        // Test OpenAI API connection
        const testDiv = document.createElement('div');
        testDiv.className = 'text-[color:var(--nu-muted)]';
        testDiv.textContent = 'Testing AI model connection…';
        msgEl.appendChild(testDiv);
        msgEl.scrollTop = msgEl.scrollHeight;

        const testResult = await testOpenAIConnection();

        const testStatus = document.createElement('div');
        if (testResult.warning || testResult.error) {
            configError = true;
            testStatus.className = 'text-[color:var(--nu-danger)]';
            testStatus.textContent = 'ERROR: AI model test failed: ' + (testResult.warning || testResult.error);
        } else {
            testStatus.className = 'text-[color:var(--nu-signal-text)]';
            testStatus.textContent = 'OK: AI model connection successful';
        }
        msgEl.appendChild(testStatus);
        msgEl.scrollTop = msgEl.scrollHeight;
    }

    document.getElementById('configRetryBtn').classList.toggle('hidden', !configError);
    document.getElementById('configEditBtn').classList.toggle('hidden', !configError);
    document.getElementById('configChooseBtn').classList.toggle('hidden', !configError);
    document.getElementById('configContinueBtn').classList.toggle('hidden', configError);
    document.getElementById('configDone').classList.remove('hidden');
}

// The container entrypoint chowns the mounted workspace in the
// background so supervisord can start immediately. While that runs the
// workspace is only partially owned, so gate the whole boot on it and
// show the running file count rather than letting the user reach a
// half-initialized app with no explanation.
//
// A missing lock means "not initializing" — the normal steady state,
// and also development, where image/start.sh never runs.
async function waitForInit() {
    const el = document.getElementById('initText');
    for (;;) {
        let data;
        try {
            const resp = await fetch('/api/initstatus');
            data = await resp.json();
        } catch (e) {
            // Never block on a backend hiccup: a failed poll must not
            // lock the user out of the UI.
            console.error('Failed to check init status:', e);
            break;
        }
        if (!data || !data.initializing) break;
        el.textContent = 'Initializing: ' + (data.count || 0) + ' files processed in workspace';
        el.classList.remove('hidden');
        await new Promise(r => setTimeout(r, 500));
    }
    el.classList.add('hidden');
    el.textContent = '';
}

// Boot: wait for workspace init, then version check, then either
// provider choice or configuration.
(async function() {
    await waitForInit();

    try {
        const resp = await fetch('/api/version');
        const data = await resp.json();
        if (data.version) {
            document.getElementById('versionText').textContent = data.version;
        }
        // ENABLE_REGOLO off: drop the Sovereign AI card entirely and
        // let the two remaining providers share the row.
        if (!data.regolo) {
            document.getElementById('providerTrustant').remove();
            document.getElementById('providerGrid').classList.replace('md:grid-cols-3', 'md:grid-cols-2');
        }
    } catch (e) {
        console.error('Failed to check version:', e);
    }

    try {
        const resp = await fetch('/api/configuration');
        currentConfig = await resp.json();
    } catch (e) {
        currentConfig = {};
    }

    // STATUS_URL is the single source of truth for the per-provider
    // catalog (models + default + small + modelsVersion). On each
    // splash we compare the active provider's saved catalog version
    // against the live response. The catalog's default is only a seed:
    // a different saved Pi model is an intentional user choice, not
    // drift, and must never create a configure/applist redirect loop.
    bootStatus = await fetchStatus();

    const params = new URLSearchParams(window.location.search);
    const forceChoose = params.get('choose') === '1';
    const provider = currentConfig && currentConfig.provider;
    const configuredPiDefault = String((currentConfig.pi && currentConfig.pi.default) || '').trim();

    // Issue #51 deliberately ignores legacy opencode selections. Stop
    // before configure/testmodel so upgrades land on the model picker
    // instead of exposing "pi.default not defined" as a runtime error.
    if (provider && !forceChoose && !configuredPiDefault) {
        window.location.href = 'configure.html?setup=1';
        return;
    }

    // Own-host Ollama is exempt from the reselect redirect: those
    // users discover their model list via /api/discover-models on
    // their own machine, so the proxy catalog can drift freely.
    // Internal Ollama (localhost base_url) and Trustant both stay
    // catalog-backed and DO redirect on a modelsVersion bump.
    const baseURL = String((currentConfig && currentConfig.base_url) || '').trim();
    const ownHostOllama = provider === 'ollama' && baseURL !== ''
        && (!!currentConfig.ollama_active
            || !/^http:\/\/(localhost|127\.0\.0\.1|ollama)(:|\/)/i.test(baseURL));

    if (provider && !ownHostOllama && !forceChoose && bootStatus && bootStatus[provider]) {
        const sec = bootStatus[provider];
        const savedVer = (currentConfig.model_versions && currentConfig.model_versions[provider]) || 0;
        const savedPi = currentConfig.pi || {};
        const versionChanged = typeof sec.modelsVersion === 'number'
            && sec.modelsVersion > 0
            && sec.modelsVersion !== savedVer;

        if (versionChanged && sec.models) {
            const newVersions = Object.assign({}, currentConfig.model_versions || {});
            if (typeof sec.modelsVersion === 'number') {
                newVersions[provider] = sec.modelsVersion;
            }
            // Keep the user's selection when it still exists in the
            // refreshed catalog; use the catalog default only when the
            // previous model disappeared.
            const refreshedDefault = savedPi.default
                && Object.prototype.hasOwnProperty.call(sec.models, savedPi.default)
                ? savedPi.default
                : (sec.default || '');
            const cfg = Object.assign({}, currentConfig, {
                models: sec.models,
                pi: { default: refreshedDefault },
                model_versions: newVersions
            });
            delete cfg.opencode;
            delete cfg.env;
            try {
                await fetch('/api/configuration', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify(cfg)
                });
            } catch (e) {}
            window.location.href = 'configure.html?reselect=1';
            return;
        }
    }

    if (forceChoose || !provider) {
        showProviderModal();
    } else {
        await runConfiguration();
    }
})();
