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

// The script of applist.html: the application list and its dialogs, launch, Git,
// sharing, publishing and the global terminal (spec/1-applist.md). A classic
// script at the end of the body, after the shared modules: its functions stay
// global for the inline handlers of the page, and it expects the elements above
// it to exist.

let appToDelete = null;
let appToUndeploy = null;
let sshKeyAvailable = false;
let allApps = [];
let appFilter = 'all';
let appView = 'list';
let githubAccountAuthenticated = false;
let githubAccountLogin = '';

// The server error prefixes below are a contract with license.go:
// requireValidLicense writes "License required: ..." and
// requireLicensedHost writes "Host not licensed: ...". Changing the
// wording server-side breaks this modal. See spec/14-license.md.
function isLicenseError(msg) {
    return typeof msg === 'string' &&
        (msg.indexOf('License required') !== -1 || msg.indexOf('Host not licensed') !== -1);
}

function feedbackClass(type) {
    const tone = type === 'error'
        ? 'nu-feedback-error'
        : type === 'warning'
            ? 'nu-feedback-warning'
            : 'nu-feedback-success';
    return `mb-4 nu-feedback ${tone} max-h-48 overflow-y-auto text-left text-sm nu-code p-3 whitespace-pre-wrap`;
}

// showLicenseModal explains what is missing. `detail` is the raw server
// error, used to name the rejected apihost in the host-gate case.
function showLicenseModal(kind, detail) {
    const ids = ['gitPushModal', 'publishModal'];
    ids.forEach(id => {
        const el = document.getElementById(id);
        if (el) {
            el.classList.add('hidden');
            el.classList.remove('flex');
        }
    });

    const title = document.getElementById('licenseModalTitle');
    const body = document.getElementById('licenseModalBody');
    const hostsBox = document.getElementById('licenseModalHosts');
    hostsBox.classList.add('hidden');
    hostsBox.textContent = '';

    if (kind === 'host') {
        title.textContent = 'Host not licensed';
        body.textContent = detail
            ? detail.replace(/^.*?Host not licensed:\s*/, 'Your license does not cover ')
            : 'Your license does not cover this Trustant Serverless host.';
        // List the hosts the current license does cover.
        fetch('/api/license')
            .then(r => r.json())
            .then(st => {
                if (st && st.hosts && st.hosts.length) {
                    hostsBox.textContent = 'Licensed hosts:\n' + st.hosts.join('\n');
                    hostsBox.classList.remove('hidden');
                }
            })
            .catch(() => { });
    } else {
        title.textContent = 'License required';
        body.textContent = detail
            ? detail.replace(/^.*?License required:\s*/, 'Publishing requires a valid license — ')
            : 'Publishing requires a valid Trustant license.';
    }

    const feedback = document.getElementById('licenseModalFeedback');
    feedback.classList.add('hidden');
    feedback.textContent = '';

    const m = document.getElementById('licenseModal');
    m.classList.remove('hidden');
    m.classList.add('flex');
}

function hideLicenseModal() {
    const m = document.getElementById('licenseModal');
    m.classList.add('hidden');
    m.classList.remove('flex');
}

async function saveLicense() {
    const input = document.getElementById('licenseInput');
    const feedback = document.getElementById('licenseModalFeedback');
    const token = (input.value || '').trim();
    if (!token) {
        feedback.className = feedbackClass('error');
        feedback.textContent = 'Paste a license first.';
        feedback.classList.remove('hidden');
        return;
    }
    try {
        const res = await fetch('/api/license', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ license: token })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
            feedback.className = feedbackClass('error');
            feedback.textContent = data.error || ('HTTP ' + res.status);
            feedback.classList.remove('hidden');
            return;
        }
        feedback.className = feedbackClass('success');
        feedback.textContent = 'License accepted. Reloading...';
        feedback.classList.remove('hidden');
        input.value = '';
        setTimeout(() => window.location.reload(), 900);
    } catch (e) {
        feedback.className = feedbackClass('error');
        feedback.textContent = 'Failed to save license: ' + e.message;
        feedback.classList.remove('hidden');
    }
}

// Application starters, loaded from /api/starters (static published index).
// OWN_STARTER is the sentinel radio value for "My Application Starter".
const OWN_STARTER = '__own__';
const OWN_STARTER_DEFAULT_NAME = 'myapp';
// The Lovable mode clones a Lovable project and converts it to run in
// Trustant (spec/21-lovable.md). It takes a repository like the own
// starter, but also accepts a GitHub URL and an optional @branch.
const LOVABLE_DEFAULT_NAME = 'lovableapp';
const REPO_PATTERN = '[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+';
const LOVABLE_REPO_PATTERN = '\\s*((https?://)?(www\\.)?github\\.com/|git@github\\.com:)?[a-zA-Z0-9_.\\-]+/[a-zA-Z0-9_.\\-]+(/tree/[A-Za-z0-9._\\/\\-]+)?/?(@[A-Za-z0-9._\\/\\-]+)?\\s*';
let starters = [];
// The grouped application catalog from GET /api/starters, keyed by group.
let applicationGroups = {};
// 'new' creates an application from a starter, 'lovable' imports a
// Lovable project, 'template' copies a ready-made application.
let addAppMode = 'new';
// The mode the shared form is filled for: 'new' or 'lovable'. Template
// mode does not use the form and leaves this alone.
let addAppFormMode = 'new';
// What the user typed in each form mode, kept across mode switches.
let addAppDrafts = {};
// The catalog group shown in template mode.
let activeAddAppGroup = '';
// The tile the user clicked, shown by the inline name panel.
let selectedApplication = null;
// Once the user edits the name field we never overwrite it again.
let appNameTouched = false;

function selectedStarter() {
    if (addAppFormMode === 'lovable') return { own: true, lovable: true };
    const checked = document.querySelector('input[name="starterChoice"]:checked');
    if (!checked) return null;
    if (checked.value === OWN_STARTER) return { own: true };
    return starters.find(s => s.repo === checked.value) || null;
}

// Applies the current radio selection to the two fields: the repository
// is locked to the starter, the name follows it until the user types.
function applyStarterSelection() {
    const choice = selectedStarter();
    const nameField = document.getElementById('appName');
    const repoField = document.getElementById('appRepo');
    const own = !choice || choice.own === true;
    const lovable = !!(choice && choice.lovable);

    repoField.pattern = lovable ? LOVABLE_REPO_PATTERN : REPO_PATTERN;
    repoField.placeholder = lovable ? 'https://github.com/user/my-app or user/my-app@branch' : 'org/repo';
    repoField.title = lovable
        ? 'A Lovable project repository: org/repo or a GitHub URL, optionally with @branch'
        : 'Format: org/repo (e.g., nuvolaris/trustant-workspace)';
    document.getElementById('appRepoHint').textContent = lovable
        ? 'Lovable repository: org/repo or GitHub URL, optional @branch. It is cloned and converted to run in Trustant.'
        : 'Format: org/repo';

    const wasLocked = repoField.readOnly;
    repoField.readOnly = !own;
    repoField.classList.toggle('opacity-60', !own);
    repoField.classList.toggle('cursor-not-allowed', !own);
    if (own) {
        repoField.setAttribute('list', 'githubRepoOptions');
        // Drop a locked starter's repo, never one the user typed: this
        // also runs after a GitHub connect or a late starter load.
        if (wasLocked) repoField.value = '';
    } else {
        repoField.removeAttribute('list');
        repoField.value = choice.repo;
    }

    if (!appNameTouched) {
        nameField.value = lovable ? LOVABLE_DEFAULT_NAME : (own ? OWN_STARTER_DEFAULT_NAME : choice.name);
    }
    hideAppNameError();
    // The GitHub picker, the connect form and the SSH key only apply to
    // your own repo. Connect is offered while no account is attached;
    // once one is, the picker above already says so.
    document.getElementById('githubRepoNotice').classList.toggle('hidden', !own || !githubAccountAuthenticated);
    const githubNotice = document.getElementById('addAppGithubNotice');
    const showConnect = own && !githubAccountAuthenticated;
    if (githubNotice) {
        githubNotice.classList.toggle('hidden', !showConnect);
        if (showConnect) {
            mountGitHubPanel('addAppGithubForm', 'addAppGithubPanel', function () {
                refreshGitHubRepositories(true);
                applyStarterSelection();
            });
        }
    }
    const sshNotice = document.getElementById('sshKeyNotice');
    if (sshNotice) {
        sshNotice.classList.toggle('hidden', !own || !sshKeyAvailable || githubAccountAuthenticated);
    }
}

function onStarterChoice(value) {
    applyStarterSelection();
    if (value === OWN_STARTER) showOwnStarterModal(false);
}

// Connecting an account here is what grants access to the user's own
// private starter repo, so the connect form is offered in the modal
// itself; the SSH key stays as the collapsed fallback beneath it.
async function showOwnStarterModal(lovable) {
    document.getElementById('lovableStarterIntro').classList.toggle('hidden', !lovable);
    document.getElementById('ownStarterIntro').classList.toggle('hidden', !!lovable);
    const modal = document.getElementById('ownStarterModal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    document.getElementById('ownStarterSshCopied').classList.add('hidden');
    document.getElementById('ownStarterSshReveal').classList.add('hidden');
    const notice = document.getElementById('ownStarterGithubNotice');
    const connected = document.getElementById('ownStarterGithubConnected');
    const block = document.getElementById('ownStarterSshBlock');
    notice.classList.add('hidden');
    connected.classList.add('hidden');
    block.classList.add('hidden');
    if (githubAccountAuthenticated) {
        showGitHubConnected('ownStarterGithubNotice', 'ownStarterGithubConnected',
            { login: githubAccountLogin }, 'ownStarterSshBlock');
        return;
    }
    notice.classList.remove('hidden');
    mountGitHubPanel('ownStarterGithubForm', 'ownStarterGithubPanel', function (status) {
        githubAccountLogin = status.login || '';
        showGitHubConnected('ownStarterGithubNotice', 'ownStarterGithubConnected',
            status, 'ownStarterSshBlock');
        refreshGitHubRepositories(true);
        applyStarterSelection();
    });
    const key = await loadSSHKey();
    if (key) {
        document.getElementById('ownStarterSshKey').value = key;
        block.classList.remove('hidden');
    }
}

function hideOwnStarterModal() {
    const modal = document.getElementById('ownStarterModal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    if (window.ownStarterGithubForm) window.ownStarterGithubForm.stopPolling();
}

// Hover explanations for the starter rows. Catalog starters not listed
// here fall back to their published description.
const STARTER_TOOLTIPS = {
    truchat: 'A chat application with an AI assistant that answers from your own documents (RAG: retrieval-augmented generation). Pick it to build chatbots, knowledge bases or document Q&A.',
    trureact: 'A bare React application with no AI features. Pick it to build any web interface from scratch with the assistant.',
    [OWN_STARTER]: 'Start from a GitHub repository of your own instead of a standard starter. The repository must already exist and follow the Trustant conventions.'
};

// The "?" mark tells the user a tooltip is available on hover or focus.
function helpIcon(text) {
    const icon = document.createElement('span');
    icon.className = 'nu-help';
    icon.tabIndex = 0;
    icon.setAttribute('role', 'img');
    icon.setAttribute('aria-label', text);
    icon.title = text;
    icon.textContent = '?';
    return icon;
}

function renderStarters(warning) {
    const list = document.getElementById('starterList');
    const warningEl = document.getElementById('starterWarning');
    list.innerHTML = '';

    // An empty catalog with no warning is a real empty catalog; with a
    // warning the catalog is unreachable. Say which one this is.
    if (starters.length === 0 && !warning) {
        const empty = document.createElement('p');
        empty.className = 'text-xs text-[color:var(--nu-muted)]';
        empty.textContent = 'No application starters are published yet.';
        list.appendChild(empty);
    } else if (starters.length === 0) {
        const offline = document.createElement('p');
        offline.className = 'text-xs text-[color:var(--nu-muted)]';
        offline.textContent = 'The starter catalog is unavailable right now (not empty). Reopen this dialog to retry, or use My Application Starter.';
        list.appendChild(offline);
    }

    for (const starter of starters) {
        const row = document.createElement('label');
        row.className = 'flex items-start gap-2 text-sm cursor-pointer';
        const input = document.createElement('input');
        input.type = 'radio';
        input.name = 'starterChoice';
        input.value = starter.repo;
        input.className = 'mt-1';
        input.addEventListener('change', () => onStarterChoice(starter.repo));
        const text = document.createElement('span');
        const link = document.createElement('a');
        link.href = 'https://github.com/' + starter.repo;
        link.target = '_blank';
        link.rel = 'noopener';
        link.className = 'nu-link font-medium';
        link.textContent = starter.name;
        // The link must not toggle the radio it sits inside.
        link.addEventListener('click', e => e.stopPropagation());
        text.appendChild(link);
        if (starter.description) {
            text.appendChild(document.createTextNode(' — ' + starter.description));
        }
        text.appendChild(helpIcon(STARTER_TOOLTIPS[starter.name] || starter.description || starter.name));
        row.appendChild(input);
        row.appendChild(text);
        list.appendChild(row);
    }

    const ownRow = document.createElement('label');
    ownRow.className = 'flex items-start gap-2 text-sm cursor-pointer';
    const ownInput = document.createElement('input');
    ownInput.type = 'radio';
    ownInput.name = 'starterChoice';
    ownInput.value = OWN_STARTER;
    ownInput.className = 'mt-1';
    ownInput.addEventListener('change', () => onStarterChoice(OWN_STARTER));
    const ownText = document.createElement('span');
    ownText.className = 'font-medium';
    ownText.textContent = 'My Application Starter';
    ownText.appendChild(helpIcon(STARTER_TOOLTIPS[OWN_STARTER]));
    ownRow.appendChild(ownInput);
    ownRow.appendChild(ownText);
    list.appendChild(ownRow);

    if (warning) {
        warningEl.className = feedbackClass('warning') + ' text-xs mt-2';
        warningEl.textContent = warning;
        warningEl.classList.remove('hidden');
    } else {
        warningEl.classList.add('hidden');
    }

    // Preselect the first starter, or "My Application Starter" when the
    // list could not be loaded, so the form is always usable.
    const first = document.querySelector('input[name="starterChoice"]');
    if (first) {
        first.checked = true;
        applyStarterSelection();
    }
}

// A 1x1 transparent GIF, used when an entry's icon is not published yet.
// index.py deliberately keeps such an entry, so a missing image is
// expected and must never leave a broken-image glyph in the modal.
const APPLICATION_ICON_PLACEHOLDER =
    'data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7';

// Catalog groups in published order — index.py sorts them by name, so
// sorting the object keys reproduces it without an array in the payload.
function applicationGroupNames() {
    return Object.keys(applicationGroups || {}).sort();
}

const ADD_APP_MODES = {
    new: {
        title: 'New Application',
        hint: 'Create a NEW application from a minimal starter. You build the features with the AI assistant.'
    },
    lovable: {
        title: 'Import from Lovable',
        hint: 'Clone a Lovable app and convert it to run in Trustant.'
    },
    template: {
        title: 'Application from Template',
        hint: 'Copy an EXISTING working application, then run and customize it as your own.'
    }
};

// The template button exists only when there is a catalog to copy from.
function renderAddAppModes() {
    const groups = applicationGroupNames();
    if (groups.length === 0 && addAppMode === 'template') {
        selectAddAppMode('new');
        return;
    }
    document.getElementById('addAppTemplateButton').classList.toggle('hidden', groups.length === 0);
    const modeButtons = document.getElementById('addAppModeButtons');
    modeButtons.classList.toggle('sm:grid-cols-2', groups.length === 0);
    modeButtons.classList.toggle('sm:grid-cols-3', groups.length > 0);
    document.querySelectorAll('[data-add-app-mode]').forEach(btn => {
        const active = btn.dataset.addAppMode === addAppMode;
        btn.setAttribute('aria-pressed', String(active));
        btn.classList.toggle('nu-btn-primary', active);
        btn.classList.toggle('nu-btn-secondary', !active);
    });
    document.getElementById('addModalTitle').textContent = ADD_APP_MODES[addAppMode].title;
    document.getElementById('addAppModeHint').textContent = ADD_APP_MODES[addAppMode].hint;
    renderAddAppTabs();
}

function renderAddAppTabs() {
    const strip = document.getElementById('addAppTabs');
    const groups = applicationGroupNames();
    if (addAppMode !== 'template' || groups.length === 0) {
        strip.classList.add('hidden');
        document.getElementById('applicationCatalogStatus').textContent = '';
        return;
    }
    if (!groups.includes(activeAddAppGroup)) activeAddAppGroup = groups[0];
    strip.classList.remove('hidden');
    const buttons = Array.from(strip.children);
    // Keep the focused group button mounted when only its pressed state changes.
    if (buttons.length !== groups.length || buttons.some((button, i) => button.textContent !== groups[i])) {
        strip.replaceChildren(...groups.map(group => {
            const button = document.createElement('button');
            button.type = 'button';
            button.textContent = group;
            button.addEventListener('click', () => selectAddAppGroup(group));
            return button;
        }));
    }
    for (const button of strip.children) {
        const active = button.textContent === activeAddAppGroup;
        button.className = 'nu-btn nu-btn-compact whitespace-nowrap ' +
            (active ? 'nu-btn-primary' : 'nu-btn-secondary');
        button.setAttribute('aria-pressed', String(active));
    }
}

// Refills the form shared by New application and Import from Lovable,
// keeping what the user typed in each.
function switchAddAppForm(mode) {
    const nameField = document.getElementById('appName');
    const repoField = document.getElementById('appRepo');
    addAppDrafts[addAppFormMode] = {
        name: nameField.value, touched: appNameTouched, repo: repoField.value
    };
    const draft = addAppDrafts[mode] || { name: '', touched: false, repo: '' };
    addAppFormMode = mode;
    appNameTouched = draft.touched;
    nameField.value = draft.name;
    // Unlock first, so applyStarterSelection keeps the restored repo.
    repoField.readOnly = false;
    repoField.value = draft.repo;
    applyStarterSelection();
}

// Switching modes never loses the other modes' state: the starter form
// keeps its radio selection and the typed values.
function selectAddAppMode(mode) {
    const enteringLovable = mode === 'lovable' && addAppMode !== 'lovable';
    addAppMode = mode;
    if (mode !== 'template' && mode !== addAppFormMode) switchAddAppForm(mode);
    document.getElementById('starterChoiceBlock').classList.toggle('hidden', mode === 'lovable');
    const onTemplate = mode === 'template';
    document.getElementById('addAppForm').classList.toggle('hidden', onTemplate);
    document.getElementById('addAppApplicationPane').classList.toggle('hidden', !onTemplate);
    // The catalog needs room for a full-width application; the starter
    // form does not, so the larger size lasts only while browsing.
    document.getElementById('addModalPanel').classList.toggle('nu-modal-browse', onTemplate);
    renderAddAppModes();
    selectAddAppGroup(activeAddAppGroup);
    if (enteringLovable) showOwnStarterModal(true);
}

function selectAddAppGroup(group) {
    activeAddAppGroup = group;
    renderAddAppTabs();
    // Leaving an application selected behind a group switch would
    // resurface it, so every switch returns to the carousel — at the
    // start of the group it is now showing.
    applicationSlideIndex = 0;
    showApplicationRow();
    if (addAppMode === 'template') renderApplicationRow();
}

// Index of the application on show within the active group.
let applicationSlideIndex = 0;

function activeApplications() {
    return applicationGroups[activeAddAppGroup] || [];
}

// Steps the carousel, wrapping at both ends so the arrows are never
// dead: a group is a short ring, not a list with a start and a finish.
function stepApplication(delta) {
    const entries = activeApplications();
    if (entries.length === 0) return;
    applicationSlideIndex =
        (applicationSlideIndex + delta + entries.length) % entries.length;
    renderApplicationRow();
}

function renderApplicationRow() {
    const slide = document.getElementById('applicationSlide');
    const position = document.getElementById('applicationPosition');
    const status = document.getElementById('applicationCatalogStatus');
    const entries = activeApplications();
    // Arrow keys can change a slide while its link or copy button has focus.
    const focusedTag = slide.contains(document.activeElement) ? document.activeElement.tagName : '';
    slide.replaceChildren();

    if (entries.length === 0) {
        position.textContent = '';
        status.textContent = '';
        document.getElementById('applicationPrev').classList.add('hidden');
        document.getElementById('applicationNext').classList.add('hidden');
        return;
    }
    if (applicationSlideIndex >= entries.length) applicationSlideIndex = 0;
    const entry = entries[applicationSlideIndex];

    // One application at a time, so the arrows are the only way across
    // the group; with a single entry they would do nothing, so hide them.
    const single = entries.length === 1;
    document.getElementById('applicationPrev').classList.toggle('hidden', single);
    document.getElementById('applicationNext').classList.toggle('hidden', single);
    position.textContent = single
        ? '' : (applicationSlideIndex + 1) + ' of ' + entries.length;

    const title = entry.title || entry.name;
    status.textContent = single ? title : title + ', ' + position.textContent;

    const card = document.createElement('div');
    card.className = 'nu-application-card nu-card p-4 h-full w-full flex flex-col gap-3 text-center items-center';

    const link = document.createElement('a');
    link.href = 'https://github.com/' + entry.repo;
    link.target = '_blank';
    link.rel = 'noopener';
    link.className = 'nu-link font-medium text-lg shrink-0';
    link.textContent = title;
    card.appendChild(link);

    const icon = document.createElement('img');
    icon.src = entry.icon || APPLICATION_ICON_PLACEHOLDER;
    icon.alt = '';
    icon.loading = 'lazy';
    // min-h-0 lets the icon shrink inside the flex column instead of
    // pushing the description off the bottom of the card.
    icon.className = 'flex-1 min-h-0 max-w-full object-contain';
    icon.addEventListener('error', () => { icon.src = APPLICATION_ICON_PLACEHOLDER; });
    card.appendChild(icon);

    if (entry.description) {
        const description = document.createElement('p');
        description.className = 'text-sm text-[color:var(--nu-muted)] shrink-0 mt-auto';
        description.textContent = entry.description;
        card.appendChild(description);
    }
    const copy = document.createElement('button');
    copy.type = 'button';
    copy.className = 'nu-application-copy nu-btn nu-btn-primary shrink-0';
    copy.textContent = 'Use template';
    copy.setAttribute('aria-label', 'Use template: ' + title);
    copy.addEventListener('click', () => showApplicationConfig(entry));
    card.appendChild(copy);
    slide.appendChild(card);
    if (focusedTag === 'A') link.focus();
    if (focusedTag === 'BUTTON') copy.focus();
}

// An application "name" is already a legal slug, so it is the prefill as
// published. When that name is taken we append the smallest free integer
// — tetris, tetris1, tetris2 — searching the loaded list only; addApp's
// applicationNameTaken check stays the authority on Confirm.
function prefillApplicationName(name) {
    const taken = new Set((allApps || []).map(appNameOf));
    if (!taken.has(name.toLowerCase())) return name;
    for (let suffix = 1; ; suffix++) {
        // A 20-character slug leaves no room for the digits, so trim the
        // base rather than emit a name the pattern would reject.
        const base = name.slice(0, 20 - String(suffix).length);
        const candidate = base + suffix;
        if (!taken.has(candidate.toLowerCase())) return candidate;
    }
}

function showApplicationRow() {
    selectedApplication = null;
    document.getElementById('applicationRow').classList.remove('hidden');
    document.getElementById('applicationPosition').classList.remove('hidden');
    document.getElementById('applicationConfigForm').classList.add('hidden');
    hideApplicationNameError();
}

function cancelApplicationConfig() {
    showApplicationRow();
    document.querySelector('#applicationSlide .nu-application-copy')?.focus();
}

function showApplicationConfig(entry) {
    selectedApplication = entry;
    document.getElementById('applicationRow').classList.add('hidden');
    document.getElementById('applicationPosition').classList.add('hidden');
    document.getElementById('applicationConfigForm').classList.remove('hidden');
    document.getElementById('applicationConfigTitle').textContent = entry.title || entry.name;
    document.getElementById('applicationConfigRepo').textContent = entry.repo;
    const field = document.getElementById('applicationName');
    field.value = prefillApplicationName(entry.name);
    hideApplicationNameError();
    field.focus();
}

function showApplicationNameError(message) {
    document.getElementById('applicationName').setAttribute('aria-invalid', 'true');
    document.getElementById('applicationNameError').textContent = message;
}

function hideApplicationNameError() {
    document.getElementById('applicationName').removeAttribute('aria-invalid');
    document.getElementById('applicationNameError').textContent = '';
}

async function loadStarters() {
    try {
        const response = await fetch('/api/starters');
        if (!response.ok) throw new Error(`HTTP ${response.status}`);
        const data = await response.json();
        starters = Array.isArray(data.starters) ? data.starters : [];
        applicationGroups = (data.applications && typeof data.applications === 'object')
            ? data.applications : {};
        renderStarters(data.warning || '');
        renderAddAppModes();
    } catch (e) {
        starters = [];
        applicationGroups = {};
        renderStarters('Could not load application starters: ' + e.message);
        renderAddAppModes();
    }
}

function showAppNameError(message) {
    const el = document.getElementById('appNameError');
    el.className = feedbackClass('error') + ' text-xs mt-1';
    el.textContent = message;
    el.classList.remove('hidden');
}

function hideAppNameError() {
    document.getElementById('appNameError').classList.add('hidden');
}

function showAddModal() {
    document.getElementById('addModal').classList.remove('hidden');
    document.getElementById('addModal').classList.add('flex');
    const reveal = document.getElementById('sshKeyReveal');
    if (reveal) reveal.classList.add('hidden');
    const copied = document.getElementById('addAppSshCopied');
    if (copied) copied.classList.add('hidden');
    appNameTouched = false;
    hideAppNameError();
    // Always reopen on New application, the catalog back at its first group.
    // renderStarters refills the form once the starters are loaded.
    activeAddAppGroup = '';
    addAppFormMode = 'new';
    addAppDrafts = {};
    selectAddAppMode('new');
    document.getElementById('starterList').innerHTML =
        '<p class="text-xs text-[color:var(--nu-muted)]">Loading application starters...</p>';
    refreshAddAppSshKeyNotice();
    refreshGitHubRepositories(true);
    loadStarters();
}

function hideAddModal() {
    document.getElementById('addModal').classList.add('hidden');
    document.getElementById('addModal').classList.remove('flex');
    document.getElementById('addAppForm').reset();
    // Drop the catalog size now: the modal always reopens on New application,
    // and a stale class would flash the browsing size on the way in.
    document.getElementById('addModalPanel').classList.remove('nu-modal-browse');
    appNameTouched = false;
    hideAppNameError();
    hideOwnStarterModal();
    const reveal = document.getElementById('sshKeyReveal');
    if (reveal) reveal.classList.add('hidden');
}

// SSH key helpers — the key is rendered inline in the Git Push and Add App panels.
let sshKeyText = '';

async function refreshGitHubRepositories(loadRepositories) {
    const notice = document.getElementById('githubRepoNotice');
    const account = document.getElementById('githubRepoAccount');
    const hint = document.getElementById('githubRepoHint');
    const options = document.getElementById('githubRepoOptions');
    if (options && loadRepositories) options.innerHTML = '';
    try {
        const response = await fetch('/api/github/status');
        const status = await response.json();
        githubAccountAuthenticated = Boolean(status.authenticated);
        githubAccountLogin = status.login || '';
        if (!githubAccountAuthenticated) {
            if (notice) notice.classList.add('hidden');
            return;
        }
        if (account) account.textContent = status.login || 'github.com';
        // Only meaningful when the user supplies their own repository.
        const choice = selectedStarter();
        const ownSelected = !choice || choice.own === true;
        if (notice) notice.classList.toggle('hidden', !ownSelected);
        if (!loadRepositories) return;
        if (hint) hint.textContent = 'Loading repositories...';
        const repoResponse = await fetch('/api/github/repos?page=1&per_page=50');
        const data = await repoResponse.json();
        if (!repoResponse.ok) {
            if (hint) hint.textContent = data.error || 'Repository list unavailable; manual input remains available.';
            return;
        }
        const repositories = Array.isArray(data.repositories) ? data.repositories : [];
        for (const repository of repositories) {
            const option = document.createElement('option');
            option.value = repository.name;
            option.label = `${repository.visibility || 'repository'} · ${repository.default_branch || 'default branch'}`;
            options.appendChild(option);
        }
        if (hint) {
            hint.textContent = repositories.length
                ? `${repositories.length} repositories available, including private repositories.`
                : 'No repositories returned; manual input remains available.';
        }
    } catch (error) {
        githubAccountAuthenticated = false;
        githubAccountLogin = '';
        if (hint) hint.textContent = 'GitHub status unavailable; manual input and SSH remain available.';
    }
}

async function loadSSHKey() {
    if (sshKeyText) return sshKeyText;
    try {
        const response = await fetch('/api/sshkey');
        if (response.ok) {
            const text = (await response.text()).trim();
            if (text) sshKeyText = text;
        }
    } catch (e) {}
    return sshKeyText;
}

async function refreshAddAppSshKeyNotice() {
    const notice = document.getElementById('sshKeyNotice');
    const textarea = document.getElementById('addAppSshKey');
    if (!notice || !textarea) return '';
    const key = await loadSSHKey();
    if (key) {
        sshKeyAvailable = true;
        textarea.value = key;
        // Shown only in "My Application Starter" mode, and only as the
        // fallback when no GitHub account is connected; the warning
        // dialog carries its own copy of the key.
        const choice = selectedStarter();
        const own = !choice || choice.own === true;
        notice.classList.toggle('hidden', !own || githubAccountAuthenticated);
    } else {
        sshKeyAvailable = false;
        textarea.value = '';
        notice.classList.add('hidden');
    }
    return key;
}

// Trustant is served over plain http on a nip.io host, which is not a
// secure context, so `navigator.clipboard` is undefined here — reading
// `.writeText` off it throws rather than rejecting. The textarea path is
// what actually copies in practice; the modern API is tried first for
// the day this is served over https.
async function copyKeyFromTextarea(textareaId, feedbackId) {
    const el = document.getElementById(textareaId);
    const feedback = document.getElementById(feedbackId);
    let copied = false;
    if (navigator.clipboard && window.isSecureContext) {
        try {
            await navigator.clipboard.writeText(el.value);
            copied = true;
        } catch (e) {
            // Permission denied or a transient failure: fall through.
        }
    }
    if (!copied) {
        // execCommand copies the live selection, and the key is already
        // in a real textarea, so no staging node is needed here.
        const wasReadOnly = el.readOnly;
        el.readOnly = false;
        // focus() as well as select(): execCommand copies the focused
        // element's selection, and some browsers ignore a selection in
        // an unfocused node.
        el.focus();
        el.select();
        el.setSelectionRange(0, el.value.length);
        copied = document.execCommand('copy');
        el.readOnly = wasReadOnly;
    }
    if (feedback && copied) {
        feedback.classList.remove('hidden');
        setTimeout(() => feedback.classList.add('hidden'), 2000);
    }
}

function toggleGitPushSshKey() {
    const el = document.getElementById('gitPushSshKeyReveal');
    el.classList.toggle('hidden');
}

async function toggleAddAppSshKey() {
    const el = document.getElementById('sshKeyReveal');
    const key = await refreshAddAppSshKeyNotice();
    if (!key) return;
    el.classList.toggle('hidden');
}

function toggleOwnStarterSshKey() {
    document.getElementById('ownStarterSshReveal').classList.toggle('hidden');
}

// Shared GitHub connect panels (web/js/github-account.js). Each of the
// three flows that needs repo access mounts the same form: connecting is
// the primary path, the SSH key below it only a fallback. Mounts are
// created once and reloaded afterwards, so a login started in one panel
// is still reflected when the surface is reopened.
//
// The instances live only on `window` — the component publishes them
// there for its inline onclick attributes, and a lexical binding of the
// same name would be a second, separate slot.
function mountGitHubPanel(globalName, containerId, onAuthenticated) {
    if (window[globalName]) {
        window[globalName].load();
        return window[globalName];
    }
    return renderGitHubAccountForm(containerId, {
        globalName: globalName,
        compact: true,
        onStatus: function (status) {
            githubAccountAuthenticated = Boolean(status.authenticated);
        },
        onAuthenticated: onAuthenticated
    });
}

// Swaps a surface between "connect" and "connected" once an account is
// available, and hides the SSH fallback that is then pointless.
function showGitHubConnected(noticeId, connectedId, status, sshNoticeId) {
    const notice = document.getElementById(noticeId);
    const connected = document.getElementById(connectedId);
    if (notice) notice.classList.add('hidden');
    if (connected) {
        connected.textContent = `Connected to GitHub as ${status.login || 'github.com'}.`;
        connected.classList.remove('hidden');
    }
    if (sshNoticeId) {
        const ssh = document.getElementById(sshNoticeId);
        if (ssh) ssh.classList.add('hidden');
    }
}

// License modal: lazily fetches each embedded text once (see spec/20-legal.md).
const legalCache = {};
let legalTab = 'deps';

function showLegalModal() {
    const modal = document.getElementById('legalModal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    showLegalTab(legalTab);
}

function hideLegalModal() {
    const modal = document.getElementById('legalModal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

async function showLegalTab(name) {
    legalTab = name;
    document.querySelectorAll('[data-legal-tab]').forEach(btn => {
        const active = btn.dataset.legalTab === name;
        btn.classList.toggle('nu-segment-btn-active', active);
        btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
    const pre = document.getElementById('legalText');
    if (!(name in legalCache)) {
        pre.textContent = 'Loading...';
        try {
            const resp = await fetch('/api/legal/' + name);
            if (!resp.ok) throw new Error('HTTP ' + resp.status);
            legalCache[name] = await resp.text();
        } catch (err) {
            if (legalTab === name) pre.textContent = 'Cannot load ' + name.toUpperCase() + ': ' + err.message;
            return;
        }
    }
    if (legalTab === name) {
        pre.textContent = legalCache[name];
        pre.scrollTop = 0;
    }
}

document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !document.getElementById('legalModal').classList.contains('hidden')) {
        hideLegalModal();
    }
});

function showUndeployModal(name) {
    appToUndeploy = name;
    document.getElementById('undeployAppName').textContent = name;
    document.getElementById('undeploySpinner').classList.add('hidden');
    document.getElementById('undeployMessage').classList.remove('hidden');
    document.getElementById('undeployConfirmButtons').classList.remove('hidden');
    document.getElementById('undeployResult').classList.add('hidden');
    document.getElementById('undeployModal').classList.remove('hidden');
    document.getElementById('undeployModal').classList.add('flex');
}

function hideUndeployModal() {
    document.getElementById('undeployModal').classList.add('hidden');
    document.getElementById('undeployModal').classList.remove('flex');
    appToUndeploy = null;
}

async function confirmUndeploy() {
    if (!appToUndeploy) return;

    document.getElementById('undeploySpinner').classList.remove('hidden');
    document.getElementById('undeployMessage').classList.add('hidden');
    document.getElementById('undeployConfirmButtons').classList.add('hidden');

    const resultText = document.getElementById('undeployResultText');
    try {
        const response = await fetch('/api/undeploy', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name: appToUndeploy })
        });
        const data = await response.json().catch(() => ({}));

        document.getElementById('undeploySpinner').classList.add('hidden');

        if (response.ok) {
            resultText.textContent = data.output
                ? (data.message || 'Undeploy completed') + '\n\n' + data.output
                : (data.message || 'Undeploy completed');
            resultText.className = feedbackClass('success');
        } else {
            const err = data.error || 'Undeploy failed';
            resultText.textContent = data.output ? err + '\n\n' + data.output : err;
            resultText.className = feedbackClass('error');
        }
    } catch (error) {
        document.getElementById('undeploySpinner').classList.add('hidden');
        resultText.textContent = error.message;
        resultText.className = feedbackClass('error');
    }
    document.getElementById('undeployResult').classList.remove('hidden');
}

// How the app got its OpenServerless user: "created", "adopted" or ""
// when it was not recorded (apps created before it was).
function appUserOwnership(name) {
    const app = (allApps || []).find(a => appNameOf(a) === String(name).toLowerCase());
    return (app && typeof app.user === 'string') ? app.user : '';
}

function showDeleteModal(name) {
    appToDelete = name;
    document.getElementById('deleteAppName').textContent = name;
    const ownership = appUserOwnership(name);
    const note = document.getElementById('deleteUserNote');
    note.textContent = ownership === 'created'
        ? 'Its OpenServerless user is deleted too, with all its actions and data.'
        : ownership === 'adopted'
            ? 'Its OpenServerless user existed before this app and is kept, with its actions and data.'
            : '';
    note.classList.toggle('hidden', !note.textContent);
    document.getElementById('deleteUserName').textContent = name;
    document.getElementById('deleteUserCheckbox').checked = true;
    document.getElementById('deleteUserChoice').classList.toggle('hidden', ownership !== '');
    document.getElementById('deleteSpinner').classList.add('hidden');
    document.getElementById('deleteMessage').classList.remove('hidden');
    document.getElementById('deleteConfirmButtons').classList.remove('hidden');
    document.getElementById('deleteResult').classList.add('hidden');
    document.getElementById('deleteModal').classList.remove('hidden');
    document.getElementById('deleteModal').classList.add('flex');
}

function hideDeleteModal() {
    const modal = document.getElementById('deleteModal');
    const deleteAttempted = !modal.classList.contains('hidden') &&
        document.getElementById('deleteConfirmButtons').classList.contains('hidden');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    appToDelete = null;
    if (deleteAttempted) {
        document.getElementById('appCount').focus();
        loadApps();
    }
}

// Git Pull functions
let gitPullApp = null;

async function handleGitPull(name) {
    gitPullApp = name;
    showGitPullModal();

    try {
        const response = await fetch('/api/git/pull', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name })
        });
        const data = await response.json();
        if (data.error) {
            showGitPullResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            loadApps();
            if (data.workbench_updated) {
                showGitPullDeployPrompt();
            } else {
                showGitPullResult((data.message || 'Pull completed successfully') + (data.output ? '\n' + data.output : ''), 'success');
            }
        }
    } catch (error) {
        showGitPullResult('Failed: ' + error.message, 'error');
    }
}

function showGitPullModal() {
    document.getElementById('gitPullSpinnerText').textContent = 'Pulling updates...';
    document.getElementById('gitPullSpinner').classList.remove('hidden');
    document.getElementById('gitPullResult').classList.add('hidden');
    document.getElementById('gitPullDeployPrompt').classList.add('hidden');
    document.getElementById('gitPullModal').classList.remove('hidden');
    document.getElementById('gitPullModal').classList.add('flex');
}

function hideGitPullModal() {
    document.getElementById('gitPullModal').classList.add('hidden');
    document.getElementById('gitPullModal').classList.remove('flex');
    document.getElementById('gitPullDeployPrompt').classList.add('hidden');
    gitPullApp = null;
}

function showGitPullResult(message, type) {
    document.getElementById('gitPullSpinner').classList.add('hidden');
    document.getElementById('gitPullDeployPrompt').classList.add('hidden');
    const textEl = document.getElementById('gitPullResultText');
    textEl.textContent = message;
    textEl.className = feedbackClass(type);
    document.getElementById('gitPullResult').classList.remove('hidden');
}

function showGitPullDeployPrompt() {
    document.getElementById('gitPullSpinner').classList.add('hidden');
    document.getElementById('gitPullResult').classList.add('hidden');
    document.getElementById('gitPullDeployPrompt').classList.remove('hidden');
}

function skipGitPullDeploy() {
    hideGitPullModal();
}

async function deployGitPullApp() {
    if (!gitPullApp) return;
    const name = gitPullApp;
    document.getElementById('gitPullDeployPrompt').classList.add('hidden');
    document.getElementById('gitPullSpinnerText').textContent = 'Deploying application...';
    document.getElementById('gitPullSpinner').classList.remove('hidden');

    try {
        const response = await fetch('/api/git/deploy', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name })
        });
        const data = await response.json();
        if (data.error) {
            showGitPullResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            showGitPullResult((data.message || 'Deployment completed') + (data.output ? '\n' + data.output : ''), 'success');
            loadApps();
        }
    } catch (error) {
        showGitPullResult('Failed: ' + error.message, 'error');
    }
}

// Git Push functions
let gitPushApp = null;

// Like handlePublishRemote: when OPS_REPO is already configured this
// call performs the actual push, so it is streamed rather than run as
// a silent probe.
async function handleGitPush(name) {
    gitPushApp = name;
    showPublishProgressModal('gitPush', 'Pushing to production...');
    try {
        const response = await fetchPublishResponse('/api/publish/push', { name }, 'gitPush');
        const data = await response.json();
        if (data.needs_config) {
            // Not configured yet: fall back to the form.
            showGitPushModal();
        } else if (data.error) {
            showGitPushResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            showGitPushResult(data.output || 'Push completed successfully', 'success');
        }
    } catch (error) {
        showGitPushResult('Failed: ' + error.message, 'error');
    }
}

function showGitPushModal() {
    document.getElementById('gitPushSpinner').classList.add('hidden');
    document.getElementById('gitPushForm').classList.remove('hidden');
    document.getElementById('gitPushResult').classList.add('hidden');
    document.getElementById('gitPushGithubConnected').classList.add('hidden');
    document.getElementById('gitPushSshNotice').classList.add('hidden');
    document.getElementById('gitPushGithubNotice').classList.add('hidden');
    document.getElementById('gitPushSshKeyReveal').classList.add('hidden');
    document.getElementById('gitPushSshCopied').classList.add('hidden');
    if (githubAccountAuthenticated) {
        showGitHubConnected('gitPushGithubNotice', 'gitPushGithubConnected',
            { login: githubAccountLogin }, 'gitPushSshNotice');
    } else {
        // Connect is the primary path; the key only backs it up.
        document.getElementById('gitPushGithubNotice').classList.remove('hidden');
        mountGitHubPanel('gitPushGithubForm', 'gitPushGithubPanel', function (status) {
            githubAccountLogin = status.login || '';
            showGitHubConnected('gitPushGithubNotice', 'gitPushGithubConnected',
                status, 'gitPushSshNotice');
        });
        if (sshKeyAvailable) {
            document.getElementById('gitPushSshNotice').classList.remove('hidden');
            loadSSHKey().then(key => {
                document.getElementById('gitPushSshKey').value = key || 'SSH key not available';
            });
        }
    }
    document.getElementById('gitPushModal').classList.remove('hidden');
    document.getElementById('gitPushModal').classList.add('flex');
}

function hideGitPushModal() {
    document.getElementById('gitPushModal').classList.add('hidden');
    document.getElementById('gitPushModal').classList.remove('flex');
    document.getElementById('gitPushRepo').value = '';
    setGitPushRepoError('');
    // Leave no poll running behind a closed modal.
    if (window.gitPushGithubForm) window.gitPushGithubForm.stopPolling();
    gitPushApp = null;
}

function showGitPushResult(message, type) {
    if (type === 'error' && isLicenseError(message)) {
        // Git push is gated by the valid-license check only.
        showLicenseModal('license', message);
        return;
    }
    document.getElementById('gitPushSpinner').classList.add('hidden');
    document.getElementById('gitPushForm').classList.add('hidden');
    document.getElementById('forcePushConfirm').classList.add('hidden');
    const textEl = document.getElementById('gitPushResultText');
    textEl.textContent = message;
    textEl.className = feedbackClass(type);
    if (type === 'error') {
        document.getElementById('forcePushBtn').classList.remove('hidden');
    } else {
        document.getElementById('forcePushBtn').classList.add('hidden');
    }
    document.getElementById('gitPushResult').classList.remove('hidden');
}

function showForcePushConfirm() {
    document.getElementById('gitPushResult').classList.add('hidden');
    document.getElementById('forcePushConfirm').classList.remove('hidden');
}

function hideForcePushConfirm() {
    document.getElementById('forcePushConfirm').classList.add('hidden');
    document.getElementById('gitPushResult').classList.remove('hidden');
}

async function confirmForcePush() {
    document.getElementById('forcePushConfirm').classList.add('hidden');
    resetPublishProgress('gitPush', 'Force pushing to production...');
    document.getElementById('gitPushSpinner').classList.remove('hidden');

    try {
        const response = await fetchPublishResponse('/api/publish/force-push',
            { name: gitPushApp }, 'gitPush');
        const data = await response.json();
        if (data.error) {
            showGitPushResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            showGitPushResult(data.output || 'Force push completed successfully', 'success');
        }
    } catch (error) {
        showGitPushResult('Failed: ' + error.message, 'error');
    }
}

// A wrong repository is reported under the field, inside the dialog,
// not with alert() (#235).
function setGitPushRepoError(message) {
    const el = document.getElementById('gitPushRepoError');
    el.textContent = message;
    el.classList.toggle('hidden', !message);
    const input = document.getElementById('gitPushRepo');
    if (message) input.setAttribute('aria-invalid', 'true');
    else input.removeAttribute('aria-invalid');
}

async function confirmGitPush() {
    if (!gitPushApp) return;
    const repo = document.getElementById('gitPushRepo').value.trim();
    if (!repo || !/^[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+$/.test(repo)) {
        setGitPushRepoError('Please enter a valid repository in org/repo format');
        document.getElementById('gitPushRepo').focus();
        return;
    }
    setGitPushRepoError('');

    document.getElementById('gitPushForm').classList.add('hidden');
    resetPublishProgress('gitPush', 'Pushing to production...');
    document.getElementById('gitPushSpinner').classList.remove('hidden');

    try {
        const response = await fetchPublishResponse('/api/publish/push',
            { name: gitPushApp, repo }, 'gitPush');
        const data = await response.json();
        if (data.error) {
            showGitPushResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            showGitPushResult(data.output || 'Push completed successfully', 'success');
        }
    } catch (error) {
        showGitPushResult('Failed: ' + error.message, 'error');
    }
}

// Publish progress (shared by the publish-remote and git-push modals).
// Both stream the same SSE contract the launch flow uses; see
// spec/6-publish.md. `prefix` selects the modal's element ids.
const publishProgressState = { publish: 0, gitPush: 0 };

function resetPublishProgress(prefix, message) {
    publishProgressState[prefix] = 0;
    const track = document.getElementById(prefix + 'ProgressTrack');
    track.setAttribute('aria-valuenow', '0');
    document.getElementById(prefix + 'ProgressBar').style.width = '0%';
    document.getElementById(prefix + 'ProgressStep').textContent = 'Starting...';
    document.getElementById(prefix + 'ProgressPercent').textContent = '0%';
    document.getElementById(prefix + 'StatusMessage').textContent = message;
    const output = document.getElementById(prefix + 'Output');
    output.textContent = '';
    output.classList.add('hidden');
    const toggle = document.getElementById(prefix + 'OutputToggle');
    toggle.textContent = 'Show output';
    toggle.setAttribute('aria-expanded', 'false');
}

function updatePublishProgress(prefix, stage, total, message) {
    const safeTotal = Math.max(1, Number(total) || 1);
    const safeStage = Math.max(0, Math.min(safeTotal, Number(stage) || 0));
    const percent = Math.max(publishProgressState[prefix], Math.round((safeStage / safeTotal) * 100));
    publishProgressState[prefix] = percent;
    document.getElementById(prefix + 'ProgressTrack').setAttribute('aria-valuenow', String(percent));
    document.getElementById(prefix + 'ProgressBar').style.width = percent + '%';
    document.getElementById(prefix + 'ProgressStep').textContent = 'Step ' + safeStage + ' of ' + safeTotal;
    document.getElementById(prefix + 'ProgressPercent').textContent = percent + '%';
    if (message) document.getElementById(prefix + 'StatusMessage').textContent = message;
}

function appendPublishOutput(prefix, line) {
    const output = document.getElementById(prefix + 'Output');
    output.textContent += (output.textContent ? '\n' : '') + line;
    // Keep the newest line in view; harmless while collapsed.
    output.scrollTop = output.scrollHeight;
}

function setPublishOutputExpanded(prefix, expanded) {
    const output = document.getElementById(prefix + 'Output');
    const toggle = document.getElementById(prefix + 'OutputToggle');
    output.classList.toggle('hidden', !expanded);
    toggle.textContent = expanded ? 'Hide output' : 'Show output';
    toggle.setAttribute('aria-expanded', expanded ? 'true' : 'false');
    if (expanded) output.scrollTop = output.scrollHeight;
}

// Opens a publish modal straight into its progress state: form and
// result hidden, progress bar reset and visible.
function showPublishProgressModal(prefix, message) {
    const modalId = prefix === 'publish' ? 'publishModal' : 'gitPushModal';
    const formId = prefix === 'publish' ? 'publishForm' : 'gitPushForm';
    const resultId = prefix === 'publish' ? 'publishResult' : 'gitPushResult';
    document.getElementById(formId).classList.add('hidden');
    document.getElementById(resultId).classList.add('hidden');
    if (prefix === 'gitPush') {
        document.getElementById('forcePushConfirm').classList.add('hidden');
    }
    resetPublishProgress(prefix, message);
    document.getElementById(prefix + 'Spinner').classList.remove('hidden');
    document.getElementById(modalId).classList.remove('hidden');
    document.getElementById(modalId).classList.add('flex');
}

function togglePublishOutput() {
    setPublishOutputExpanded('publish', document.getElementById('publishOutput').classList.contains('hidden'));
}

function toggleGitPushOutput() {
    setPublishOutputExpanded('gitPush', document.getElementById('gitPushOutput').classList.contains('hidden'));
}

// POSTs with Accept: text/event-stream and drives the progress UI from
// the stream. Falls back to the plain JSON response when the server
// does not stream, so the non-streaming path keeps working.
async function fetchPublishResponse(url, body, prefix) {
    const response = await fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Accept': 'text/event-stream' },
        body: JSON.stringify(body)
    });
    const contentType = response.headers.get('content-type') || '';
    if (!response.body || !contentType.includes('text/event-stream')) return response;
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    let terminalPayload = null;
    let terminalEvent = '';
    // Remembered so completion can fill the bar against the real
    // stage count rather than inventing one.
    let lastTotal = 0;
    const consume = block => {
        const parsed = parseStreamEvent(block);
        if (!parsed) return;
        if (parsed.event === 'progress') { lastTotal = Number(parsed.payload.total) || lastTotal; updatePublishProgress(prefix, parsed.payload.stage, parsed.payload.total, parsed.payload.message); }
        else if (parsed.event === 'output') appendPublishOutput(prefix, parsed.payload.line);
        else if (parsed.event === 'done' || parsed.event === 'error') { terminalEvent = parsed.event; terminalPayload = parsed.payload; }
    };
    while (true) {
        const { value, done } = await reader.read();
        buffer += decoder.decode(value || new Uint8Array(), { stream: !done });
        let boundary;
        while ((boundary = buffer.indexOf('\n\n')) !== -1) { consume(buffer.slice(0, boundary)); buffer = buffer.slice(boundary + 2); }
        if (done) break;
    }
    if (buffer.trim()) consume(buffer.trim());
    if (terminalPayload === null) throw new Error('Publish progress stream ended before completion');
    // A failure is exactly when the user wants the output, so open it.
    // On success complete the bar against the real total; `needs_config`
    // means nothing ran, so the bar is left where it is.
    if (terminalEvent === 'error') setPublishOutputExpanded(prefix, true);
    else if (lastTotal && !terminalPayload.needs_config) updatePublishProgress(prefix, lastTotal, lastTotal, 'Done');
    return { ok: response.ok, status: response.status, statusText: response.statusText, headers: response.headers, json: async () => terminalPayload };
}

// Publish Remote functions
let publishApp = null;

// The publish gate for imports. `needs_config` also carries
// `pending_imports` when an imported variable has no value on THIS host
// (or has never been confirmed there) — showing the credentials form
// would be wrong: the fields are already filled. Instead the import
// popup opens in production mode for the host; confirming records the
// choice in the production config and retries the publish.
function openPublishImports(name, data) {
    hidePublishModal();
    importResolver.resumeLaunch = false;
    importResolver.resumePublish = true;
    importResolver.open(name, data.pending_imports, { mode: 'production', host: data.host });
}

// This endpoint does double duty: it answers `needs_config` when the
// production config is missing, but when the config is already present
// the very same call performs the whole deploy. So it is streamed like
// any other publish, and the modal opens in its progress state — an
// already-configured app must not run a silent, invisible publish.
async function handlePublishRemote(name) {
    publishApp = name;
    showPublishProgressModal('publish', 'Publishing to production...');
    try {
        const response = await fetchPublishResponse('/api/publish/remote', { name }, 'publish');
        const data = await response.json();
        if (data.pending_imports && data.pending_imports.length > 0) {
            openPublishImports(name, data);
        } else if (data.needs_config) {
            // Not configured yet: fall back to the form.
            showPublishModal();
        } else if (data.error) {
            showPublishResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            showPublishResult(data.message || data.output || 'Published successfully', 'success');
            loadApps(); // show the new production link on the card
        }
    } catch (error) {
        showPublishResult('Failed: ' + error.message, 'error');
    }
}

// Shows the configuration form. Also reached from the progress state
// when the server answers needs_config, so it hides the spinner block
// (which carries the progress bar and output pane).
function showPublishModal() {
    document.getElementById('publishSpinner').classList.add('hidden');
    document.getElementById('publishForm').classList.remove('hidden');
    document.getElementById('publishResult').classList.add('hidden');
    document.getElementById('publishModal').classList.remove('hidden');
    document.getElementById('publishModal').classList.add('flex');
    updatePublishButton();
    loadProvisionLicense();
}

function hidePublishModal() {
    document.getElementById('publishModal').classList.add('hidden');
    document.getElementById('publishModal').classList.remove('flex');
    document.getElementById('publishApiHost').value = '';
    document.getElementById('publishUser').value = '';
    document.getElementById('publishPassword').value = '';
    document.getElementById('publishExistsWarning').classList.add('hidden');
    hideProvisionTokenPanel();
    publishApp = null;
}

// Publish stays disabled until every field is filled.
function updatePublishButton() {
    const filled = ['publishApiHost', 'publishUser', 'publishPassword']
        .every(id => document.getElementById(id).value.trim() !== '');
    document.getElementById('publishConfirmBtn').disabled = !filled;
}

// ---- Create App on <license host> (spec/6-publish.md) ----
let provisionLicense = null;

// Shows "Create App on <host>" when a license host is configured.
async function loadProvisionLicense() {
    const box = document.getElementById('publishCreateApp');
    box.classList.add('hidden');
    provisionLicense = null;
    try {
        const resp = await fetch('/api/license');
        if (!resp.ok) return;
        const st = await resp.json();
        if (!st.license_host) return;
        provisionLicense = st;
        document.getElementById('publishCreateAppBtn').textContent = 'Create App on ' + st.license_host;
        box.classList.remove('hidden');
    } catch (e) {
        console.error('Failed to load license:', e);
    }
}

function showProvisionTokenPanel(host, invalid) {
    document.getElementById('publishTokenInvalid').classList.toggle('hidden', !invalid);
    document.getElementById('publishTokenHost').textContent = host;
    document.getElementById('publishTokenHost2').textContent = host;
    document.getElementById('publishProvisionToken').value = '';
    document.getElementById('publishCreateApp').classList.add('hidden');
    document.getElementById('publishTokenPanel').classList.remove('hidden');
    document.getElementById('publishProvisionToken').focus();
}

function hideProvisionTokenPanel() {
    document.getElementById('publishTokenPanel').classList.add('hidden');
    document.getElementById('publishProvisionToken').value = '';
    if (provisionLicense) document.getElementById('publishCreateApp').classList.remove('hidden');
}

function createAppOnLicenseHost() {
    if (!provisionLicense) return;
    if (!provisionLicense.provisioning_token_set) {
        showProvisionTokenPanel(provisionLicense.license_host);
        return;
    }
    runProvision('');
}

function submitProvisionToken() {
    const token = document.getElementById('publishProvisionToken').value.trim();
    if (!token) return;
    runProvision(token);
}

// Creates the app's user on the license host, waits until the app
// answers, then fills the publish form with the new credentials.
async function runProvision(token) {
    if (!publishApp) return;
    const host = provisionLicense ? provisionLicense.license_host : '';
    document.getElementById('publishTokenPanel').classList.add('hidden');
    document.getElementById('publishExistsWarning').classList.add('hidden');
    document.getElementById('publishForm').classList.add('hidden');
    resetPublishProgress('publish', 'Creating app on ' + host + '...');
    document.getElementById('publishSpinner').classList.remove('hidden');
    try {
        const response = await fetchPublishResponse('/api/publish/provision',
            { name: publishApp, token }, 'publish');
        const data = await response.json();
        document.getElementById('publishSpinner').classList.add('hidden');
        if (data.needs_token) {
            if (provisionLicense) provisionLicense.provisioning_token_set = false;
            document.getElementById('publishForm').classList.remove('hidden');
            showProvisionTokenPanel(data.host || host, data.token_invalid);
            return;
        }
        if (data.error) {
            showPublishResult(data.error, 'error');
            return;
        }
        if (provisionLicense) provisionLicense.provisioning_token_set = true;
        document.getElementById('publishApiHost').value = data.apihost || '';
        document.getElementById('publishUser').value = data.user || '';
        document.getElementById('publishPassword').value = data.password || '';
        if (data.exists) {
            const warning = document.getElementById('publishExistsWarning');
            warning.textContent = 'The user ' + data.user + ' already exists on ' + data.apihost +
                '. Publishing will override the existing app.';
            warning.classList.remove('hidden');
        }
        document.getElementById('publishForm').classList.remove('hidden');
        updatePublishButton();
    } catch (error) {
        showPublishResult('Failed: ' + error.message, 'error');
    }
}

function showPublishResult(message, type) {
    if (type === 'error' && isLicenseError(message)) {
        const kind = message.indexOf('Host not licensed') !== -1 ? 'host' : 'license';
        showLicenseModal(kind, message);
        return;
    }
    document.getElementById('publishSpinner').classList.add('hidden');
    document.getElementById('publishForm').classList.add('hidden');
    const textEl = document.getElementById('publishResultText');
    textEl.textContent = message;
    textEl.className = feedbackClass(type);
    document.getElementById('publishResult').classList.remove('hidden');
}

async function confirmPublish() {
    if (!publishApp) return;
    const apihost = document.getElementById('publishApiHost').value.trim();
    const user = document.getElementById('publishUser').value.trim();
    const password = document.getElementById('publishPassword').value.trim();

    if (!apihost || !user || !password) return;

    document.getElementById('publishForm').classList.add('hidden');
    resetPublishProgress('publish', 'Publishing to production...');
    document.getElementById('publishSpinner').classList.remove('hidden');

    try {
        const response = await fetchPublishResponse('/api/publish/remote',
            { name: publishApp, apihost, user, password }, 'publish');
        const data = await response.json();
        if (data.pending_imports && data.pending_imports.length > 0) {
            openPublishImports(publishApp, data);
        } else if (data.needs_config) {
            // The credentials are saved but something else is unresolved;
            // never report this as a success.
            showPublishResult('Production configuration is incomplete.', 'error');
        } else if (data.error) {
            showPublishResult(data.error + (data.output ? '\n' + data.output : ''), 'error');
        } else {
            showPublishResult(data.message || data.output || 'Published successfully', 'success');
            loadApps(); // show the new production link on the card
        }
    } catch (error) {
        showPublishResult('Failed: ' + error.message, 'error');
    }
}

// Names are compared case-insensitively: the workspace directory and the
// OpenServerless user would collide regardless of the casing typed here.
function appNameOf(app) {
    return String(typeof app === 'string' ? app : (app && app.name) || '').toLowerCase();
}

// Hosts Trustant serves itself (routingLabels in middleware.go). "vite"
// is too short to be an application name.
function applicationNameReserved(name) {
    return ['trustant', 'truacp'].includes(name.toLowerCase());
}

async function applicationNameTaken(name) {
    const wanted = name.toLowerCase();
    if ((allApps || []).some(app => appNameOf(app) === wanted)) return true;
    // Re-check against the server: the list may be stale, and an app can
    // exist in the workspace without being rendered here.
    try {
        const response = await fetch('/api/repo');
        if (!response.ok) return false;
        const apps = await response.json();
        return (apps || []).some(app => appNameOf(app) === wanted);
    } catch (e) {
        return false;
    }
}

let appLoadState = 'loading';

function retryApps() {
    // The list gets replaced on loading. Keep focus on its persistent status.
    document.getElementById('appCount').focus();
    void loadApps();
}

// With local authentication on, an application host needs its own session.
let hostLoginRequired = false;

async function localAuthEnabled() {
    try {
        return Boolean((await window.TrustantAuth.loadSession(false)).enabled);
    } catch (e) {
        return false;
    }
}

async function loadApps() {
    appLoadState = 'loading';
    renderApps();
    try {
        const response = await fetch('/api/repo');
        if (!response.ok) throw new Error(`HTTP ${response.status}`);
        const apps = await response.json();
        if (!Array.isArray(apps)) throw new Error('Invalid application list');
        hostLoginRequired = await localAuthEnabled();
        allApps = apps;
        appLoadState = 'loaded';
        renderApps();
    } catch (error) {
        console.error('Failed to load apps:', error);
        appLoadState = 'error';
        renderApps();
    }
}

function renderApps() {
    const appList = document.getElementById('appList');
    if (appLoadState !== 'loaded') {
        document.getElementById('appCount').textContent = appLoadState === 'loading' ? 'Loading applications…' : 'Application count unavailable';
        ['totalAppsMetric', 'productionAppsMetric', 'developmentAppsMetric', 'repoAppsMetric'].forEach(id => setText(id, '—'));
        appList.innerHTML = appLoadState === 'loading'
            ? '<p>Loading applications…</p>'
            : '<div class="md:col-span-2 xl:col-span-3 text-center py-4"><p role="alert">Could not load applications. Try again.</p><button type="button" class="nu-btn nu-btn-primary mt-2" onclick="retryApps()">Retry</button></div>';
        return;
    }
    const search = (document.getElementById('appSearch')?.value || '').trim().toLowerCase();
    const sortBy = document.getElementById('appSort')?.value || 'name';
    const apps = allApps
        .filter(app => {
            const productionReady = hasProduction(app);
            if (appFilter === 'production' && !productionReady) return false;
            if (appFilter === 'development' && productionReady) return false;
            if (!search) return true;
            const haystack = [
                app.name || '',
                app.repo || '',
                app.opsrepo || '',
                app.apihost || '',
                app.opsuser || ''
            ].join(' ').toLowerCase();
            return haystack.includes(search);
        })
        .sort((a, b) => {
            const left = String(sortBy === 'repo' ? (a.opsrepo || a.repo || '') : (a.name || '')).toLowerCase();
            const right = String(sortBy === 'repo' ? (b.opsrepo || b.repo || '') : (b.name || '')).toLowerCase();
            return left.localeCompare(right) || String(a.name || '').localeCompare(String(b.name || ''));
        });

    updateAppCount(apps.length, allApps.length);
    updateAppSummary(allApps);
    updateToolbarState();

    if (!allApps || allApps.length === 0) {
        appList.innerHTML = `
                    <div class="md:col-span-2 xl:col-span-3 border border-dashed border-[color:var(--nu-rule)] rounded p-8 text-center bg-[color:var(--nu-accent)]">
                        <p class="text-[color:var(--nu-ink)] font-medium">No applications yet</p>
                        <p class="text-sm text-[color:var(--nu-muted)] mt-1">Create the first app to start working.</p>
                    </div>`;
        return;
    }
    if (apps.length === 0) {
        appList.innerHTML = `
                    <div class="md:col-span-2 xl:col-span-3 border border-dashed border-[color:var(--nu-rule)] rounded p-8 text-center bg-[color:var(--nu-accent)]">
                        <p class="text-[color:var(--nu-ink)] font-medium">No matching applications</p>
                        <p class="text-sm text-[color:var(--nu-muted)] mt-1">Try a different search or filter.</p>
                    </div>`;
        return;
    }

    if (appView === 'list') {
        appList.className = 'space-y-2';
        appList.innerHTML = renderAppTable(apps);
    } else {
        appList.className = 'grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4';
        appList.innerHTML = apps.map(renderAppCard).join('');
    }
}

function renderAppCard(app) {
    const links = appLinks(app);
    const status = hasProduction(app);
    const name = jsArg(app.name);
    const label = escapeHtml(app.name);
    return `
                <div class="nu-card overflow-hidden transition-colors">
                    <div class="p-4">
                        <div class="flex items-start gap-3">
                            <div class="${avatarClass(app.name)}">${escapeHtml(initials(app.name))}</div>
                            <div class="min-w-0 flex-1">
                                <div class="flex items-start justify-between gap-3">
                                    <div class="min-w-0">
                                        <h3 class="text-lg font-semibold text-[color:var(--nu-ink)] truncate">${escapeHtml(app.name)}</h3>
                                        ${links.repo ? `<a href="${escapeHtml(links.repo)}" target="_blank" class="nu-link nu-app-link text-sm mt-0.5"><span class="truncate">${escapeHtml(links.repoLabel)}</span></a>` : '<p class="text-sm text-[color:var(--nu-muted)] mt-0.5">No repository</p>'}
                                    </div>
                                    <button onclick="launchApp(${name})"
                                        title="Open this application in the editor"
                                        class="nu-btn nu-btn-primary shrink-0">
                                        ${editIcon('w-4 h-4')}
                                        Edit
                                    </button>
                                </div>
                                <div class="flex flex-wrap gap-1.5 mt-3">
                                    ${statusBadge(status)}
                                    ${links.repo ? '<span class="nu-chip px-2 py-1 text-xs font-medium">Repo</span>' : '<span class="nu-chip px-2 py-1 text-xs font-medium">No repo</span>'}
                                </div>
                            </div>
                        </div>
                    </div>
                    <div class="px-4 py-3 border-y border-[color:var(--nu-rule)] bg-[color:var(--nu-accent)]">
                        <div class="grid grid-cols-2 gap-2 text-sm">
                            <a href="${escapeHtml(links.local)}" target="_blank" class="nu-btn nu-btn-secondary">${weblinkIcon()} Open dev</a>
                            ${links.production ? `<a href="${escapeHtml(links.production)}" target="_blank" class="nu-btn nu-btn-secondary">${weblinkIcon()} Open production</a>` : ''}
                        </div>
                    </div>
                    <div class="p-3 flex flex-wrap gap-2">
                        ${actionButton('Env', `configureApp(${name})`, gearIcon(), 'purple')}
                        ${actionButton('Share', `openSharedPicker(${name})`, shareIcon(), 'purple')}
                        ${actionButton('Git Pull', `handleGitPull(${name})`, downloadIcon(), 'neutral')}
                        ${actionButton('Git Push', `handleGitPush(${name})`, uploadIcon(), 'indigo', `data-tour-push="${label}"`)}
                        ${actionButton('Publish', `handlePublishRemote(${name})`, globeIcon(), 'teal')}
                        ${actionButton('Undeploy', `showUndeployModal(${name})`, undeployIcon(), 'orange')}
                        <button onclick="showDeleteModal(${name})"
                            title="Permanently delete this application and its repository"
                            class="nu-btn nu-btn-danger ml-auto">
                            ${trashIcon()}
                            Delete
                        </button>
                    </div>
                </div>`;
}

function renderAppTable(apps) {
    return `
                <div class="nu-card nu-app-table" role="table" aria-labelledby="applicationsHeading">
                    <div role="row" class="nu-app-table-head nu-app-table-line grid rounded-t gap-3 px-4 py-3 bg-[color:var(--nu-accent)] border-b border-[color:var(--nu-rule)] nu-mono text-xs font-medium uppercase text-[color:var(--nu-muted)]">
                        <div role="columnheader">Application</div>
                        <div role="columnheader">Repository</div>
                        <div role="columnheader" class="text-center">Status</div>
                        <div role="columnheader">Actions</div>
                    </div>
                    ${apps.map(renderAppRow).join('')}
                </div>`;
}

function renderAppRow(app) {
    const links = appLinks(app);
    const name = jsArg(app.name);
    const label = escapeHtml(app.name);
    return `
                <div role="row" class="nu-app-table-line grid gap-3 px-4 py-3 border-b border-[color:var(--nu-rule)] last:border-b-0 items-center hover:bg-[color:var(--nu-accent)] transition-colors">
                    <div role="cell" class="flex items-center gap-3 min-w-0">
                        <div class="${avatarClass(app.name)}" aria-hidden="true">${escapeHtml(initials(app.name))}</div>
                        <div class="min-w-0">
                            <div class="font-semibold text-[color:var(--nu-ink)] truncate">${escapeHtml(app.name)}</div>
                            <div class="flex flex-wrap gap-x-3 gap-y-1 text-sm mt-1">
                                <a href="${escapeHtml(links.local)}" target="_blank" class="nu-link nu-app-link gap-1">${weblinkIcon('w-3.5 h-3.5')} Open dev</a>
                                ${links.production ? `<a href="${escapeHtml(links.production)}" target="_blank" class="nu-link nu-app-link gap-1">${weblinkIcon('w-3.5 h-3.5')} Open production</a>` : ''}
                            </div>
                        </div>
                    </div>
                    <div role="cell" class="text-sm min-w-0">
                        ${links.repo ? `<a href="${escapeHtml(links.repo)}" target="_blank" class="nu-link nu-app-link"><span class="truncate">${escapeHtml(links.repoLabel)}</span></a>` : '<span class="text-[color:var(--nu-muted)]">No repository</span>'}
                    </div>
                    <div role="cell" class="xl:text-center">${statusBadge(hasProduction(app))}</div>
                    <div role="cell" class="nu-app-actions flex flex-wrap gap-2">
                        <button onclick="launchApp(${name})" title="Open this application in the editor" class="nu-btn nu-btn-primary">${editIcon('w-3.5 h-3.5')} Edit</button>
                        ${actionButton('Publish', `handlePublishRemote(${name})`, globeIcon(), 'teal')}
                        <details class="nu-app-actions-menu" name="inventory-app-actions">
                            <summary class="nu-btn nu-btn-secondary" aria-label="More actions for ${label}">
                                More actions
                                <svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="m6 9 6 6 6-6"/></svg>
                            </summary>
                            <div class="nu-app-actions-panel">
                                ${actionButton('Env', `configureApp(${name})`, gearIcon(), 'purple')}
                                ${actionButton('Share', `openSharedPicker(${name})`, shareIcon(), 'purple')}
                                ${actionButton('Git Pull', `handleGitPull(${name})`, downloadIcon(), 'neutral')}
                                ${actionButton('Git Push', `handleGitPush(${name})`, uploadIcon(), 'indigo', `data-tour-push="${label}"`)}
                                ${actionButton('Undeploy', `showUndeployModal(${name})`, undeployIcon(), 'orange')}
                                <button onclick="showDeleteModal(${name})" title="Permanently delete this application and its repository" class="nu-btn nu-btn-danger">${trashIcon()} Delete</button>
                            </div>
                        </details>
                    </div>
                </div>`;
}

function closeAppActionsMenu(menu) {
    menu.open = false;
    menu.querySelector('summary').focus();
}

document.addEventListener('click', event => {
    const menu = document.querySelector('.nu-app-actions-menu[open]');
    if (!menu) return;
    if (!menu.contains(event.target)) {
        menu.open = false;
    } else if (event.target.closest('.nu-app-actions-panel button')) {
        // Dialogs remember the focused trigger when they open.
        closeAppActionsMenu(menu);
    }
}, true);

document.addEventListener('focusin', event => {
    const menu = document.querySelector('.nu-app-actions-menu[open]');
    if (menu && !menu.contains(event.target)) menu.open = false;
});

function setAppFilter(filter) {
    appFilter = filter;
    renderApps();
}

function setAppView(view) {
    appView = view;
    renderApps();
}

function updateToolbarState() {
    const filterIds = { all: 'filterAllBtn', production: 'filterProductionBtn', development: 'filterDevelopmentBtn' };
    Object.entries(filterIds).forEach(([key, id]) => {
        const el = document.getElementById(id);
        if (!el) return;
        const pressed = key === appFilter;
        el.setAttribute('aria-pressed', String(pressed));
        el.className = pressed
            ? 'nu-chip nu-chip-active px-3 py-1.5 text-sm font-medium'
            : 'nu-chip px-3 py-1.5 text-sm font-medium hover:bg-[color:var(--nu-accent)]';
    });
    const viewIds = { grid: 'gridViewBtn', list: 'listViewBtn' };
    Object.entries(viewIds).forEach(([key, id]) => {
        const el = document.getElementById(id);
        if (!el) return;
        const pressed = key === appView;
        el.setAttribute('aria-pressed', String(pressed));
        el.classList.toggle('nu-segment-btn-active', pressed);
    });
}

function updateAppSummary(apps) {
    const total = apps.length;
    const production = apps.filter(hasProduction).length;
    const repos = apps.filter(app => app.opsrepo || app.repo).length;
    setText('totalAppsMetric', total);
    setText('productionAppsMetric', production);
    setText('developmentAppsMetric', total - production);
    setText('repoAppsMetric', repos);
}

function updateAppCount(visible, total) {
    const el = document.getElementById('appCount');
    if (!el) return;
    let message;
    if (!total) {
        message = 'No applications';
    } else if (visible === total) {
        message = total === 1 ? '1 application' : `${total} applications`;
    } else {
        message = `${visible} of ${total} applications`;
    }
    if (el.textContent !== message) el.textContent = message;
}

function setText(id, value) {
    const el = document.getElementById(id);
    if (el) el.textContent = value;
}

function appLinks(app) {
    const repoLabel = app.opsrepo || app.repo || '';
    return {
        local: developmentLink(app.name),
        repoLabel,
        repo: repoLabel ? `https://github.com/${repoLabel}` : '',
        production: productionUrl(app)
    };
}

// The production host is <opsuser>.<apihost hostname>. An opsuser
// that is not a plain DNS label gives no production link.
function productionUrl(app) {
    if (!app.apihost || !app.opsuser) return '';
    if (!/^[a-z0-9-]+$/.test(String(app.opsuser))) return '';
    try {
        const u = new URL(app.apihost);
        if (u.protocol !== 'https:' && u.protocol !== 'http:') return '';
        u.hostname = `${app.opsuser}.${u.hostname}`;
        return u.origin;
    } catch(e) {
        return '';
    }
}

function hasProduction(app) {
    return Boolean(productionUrl(app));
}

function statusBadge(productionReady) {
    return productionReady
        ? '<span class="inline-flex items-center px-2 py-1 rounded-full border border-[color:var(--nu-brand-soft)] bg-[color:var(--nu-accent)] text-[color:var(--nu-ink)] text-xs font-medium">Production</span>'
        : '<span class="inline-flex items-center px-2 py-1 rounded-full border border-[color:var(--nu-rule)] text-[color:var(--nu-muted)] text-xs font-medium">Development</span>';
}

function initials(name) {
    const value = String(name || '?');
    if (value.toLowerCase().startsWith('tru') && value.length > 3) {
        return ('T' + value.charAt(3)).toUpperCase();
    }
    return value.slice(0, 2).toUpperCase();
}

function avatarClass(name) {
    const colors = [
        'nu-avatar-a',
        'nu-avatar-b',
        'nu-avatar-c',
        'nu-avatar-d',
        'nu-avatar-e'
    ];
    const value = String(name || 'a');
    const code = value.toLowerCase().startsWith('tru') && value.length > 3
        ? value.charCodeAt(3)
        : value.charCodeAt(0);
    return `w-11 h-11 rounded border ${colors[code % colors.length]} flex items-center justify-center font-semibold text-sm shrink-0`;
}

// `attrs` carries extra markup such as the data-tour-push marker the
// guided tutorial spotlights (spec/16-tutorial.md).
/* Hover help for the per-card actions. Keyed by label so grid and list
 * views, which both render through actionButton(), stay in step. */
const ACTION_TOOLTIPS = {
    'Env': 'Edit this application\'s environment variables',
    'Git Pull': 'Fetch the latest changes from the remote repository',
    'Git Push': 'Send your committed changes to the remote repository',
    'Publish': 'Deploy this application to its production cluster',
    'Undeploy': 'Remove this application from its production cluster'
};

function actionButton(label, action, icon, color, attrs) {
    const colors = {
        purple: 'nu-btn-secondary',
        indigo: 'nu-btn-secondary',
        teal: 'nu-btn-secondary',
        orange: 'nu-btn-secondary',
        neutral: 'nu-btn-secondary'
    };
    const tip = ACTION_TOOLTIPS[label];
    const help = tip
        ? `<span class="nu-help" tabindex="0" role="img" aria-label="${escapeHtml(tip)}" title="${escapeHtml(tip)}">?</span>`
        : '';
    return `<button onclick="${action}" ${attrs || ''} class="nu-btn ${colors[color]}">${icon}${label}${help}</button>`;
}

function editIcon(cls) {
    return `<svg aria-hidden="true" class="${cls}" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M11 5H6a2 2 0 00-2 2v11a2 2 0 002 2h11a2 2 0 002-2v-5m-1.414-9.414a2 2 0 112.828 2.828L11.828 15H9v-2.828l8.586-8.586z"/></svg>`;
}

function shareIcon() {
    return `<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M8.7 10.7a3 3 0 100 2.6m0-2.6l6.6-3.4m-6.6 6l6.6 3.4M18 7a3 3 0 11-2.7-1.7A3 3 0 0118 7zm0 10a3 3 0 11-2.7-1.7A3 3 0 0118 17z"/></svg>`;
}

function gearIcon() {
    return '<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.066 2.573c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.573 1.066c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.066-2.573c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.573-1.066z"/><circle cx="12" cy="12" r="3"/></svg>';
}

function uploadIcon() {
    return '<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M4 16v2a2 2 0 002 2h12a2 2 0 002-2v-2M12 4v12m0-12l-4 4m4-4l4 4"/></svg>';
}

function globeIcon() {
    return '<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M3.055 11H5a2 2 0 012 2v1a2 2 0 002 2 2 2 0 012 2v2.945M8 3.935V5.5A2.5 2.5 0 0010.5 8h.5a2 2 0 012 2 2 2 0 104 0 2 2 0 012-2h1.064M15 20.488V18a2 2 0 012-2h3.064M21 12a9 9 0 11-18 0 9 9 0 0118 0z"/></svg>';
}

function undeployIcon() {
    return '<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M7 16a4 4 0 01-.88-7.903A5 5 0 1115.9 6H16a4 4 0 011.6 7.663"/><path stroke-linecap="round" stroke-linejoin="round" d="M12 11v7m0 0l-3-3m3 3l3-3"/></svg>';
}

function weblinkIcon(cls = 'w-3.5 h-3.5') {
    return `<svg aria-hidden="true" class="${cls}" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M13.5 6H18a2 2 0 012 2v10a2 2 0 01-2 2H8a2 2 0 01-2-2v-4.5"/><path stroke-linecap="round" stroke-linejoin="round" d="M10 14L20 4m0 0h-6m6 0v6"/></svg>`;
}

function trashIcon() {
    return '<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16"/></svg>';
}

function downloadIcon() {
    return '<svg aria-hidden="true" class="w-3.5 h-3.5" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M4 16v2a2 2 0 002 2h12a2 2 0 002-2v-2M12 4v12m0 0l-4-4m4 4l4-4"/></svg>';
}

// "Open dev" goes through the trustant host when a login is required: the
// session cookie is Strict, so only a same-site navigation carries it, and
// that page hands the application host a one-time token
// (spec/authentication.md).
function developmentLink(appName) {
    if (!hostLoginRequired) return developmentUrl(appName);
    return '/auth/host-open?host=' + encodeURIComponent(appName) + '&next=%2F';
}

function developmentUrl(appName) {
    try {
        const url = new URL(window.location.href);
        const labels = url.hostname.split('.');
        if (labels.length > 1) {
            labels[0] = appName;
            url.hostname = labels.join('.');
            url.pathname = '/';
            url.search = '';
            url.hash = '';
            return url.toString();
        }
    } catch (e) {}
    return window.location.origin + '/';
}

function showCreatingModal() {
    document.getElementById('creatingSpinner').classList.remove('hidden');
    document.getElementById('creatingTitle').textContent = 'Creating Application';
    document.getElementById('creatingMessage').textContent = 'Please wait. Creating an application can take about a minute.';
    document.getElementById('creatingMessage').classList.remove('hidden');
    document.getElementById('creatingResult').classList.add('hidden');
    document.getElementById('creatingModal').classList.remove('hidden');
    document.getElementById('creatingModal').classList.add('flex');
}

function showCreatingResult(message, type) {
    document.getElementById('creatingSpinner').classList.add('hidden');
    document.getElementById('creatingMessage').classList.add('hidden');
    const textEl = document.getElementById('creatingResultText');
    textEl.textContent = message;
    if (type === 'error') {
        textEl.className = feedbackClass('error');
        document.getElementById('creatingTitle').textContent = 'Error';
    } else if (type === 'warning') {
        textEl.className = feedbackClass('warning');
        document.getElementById('creatingTitle').textContent = 'Application Created';
    } else {
        textEl.className = feedbackClass('success');
        document.getElementById('creatingTitle').textContent = 'Application Created';
    }
    document.getElementById('creatingResult').classList.remove('hidden');
}

// What follows once the user has read the creation result.
let afterCreatingResult = null;

function hideCreatingModal() {
    document.getElementById('creatingModal').classList.add('hidden');
    document.getElementById('creatingModal').classList.remove('flex');
    loadApps();
    const next = afterCreatingResult;
    afterCreatingResult = null;
    if (next) next();
}

// The name check runs before the form closes, so a second submit in the
// meantime would create the same application twice.
let creationInFlight = false;

async function submitCreation(event, submit) {
    event.preventDefault();
    if (creationInFlight) return;
    creationInFlight = true;
    try {
        await submit(event);
    } finally {
        creationInFlight = false;
    }
}

async function addApp(event) {
    event.preventDefault();
    const name = document.getElementById('appName').value.trim();
    const repo = document.getElementById('appRepo').value.trim();

    if (!/^[a-zA-Z][a-zA-Z0-9]{5,19}$/.test(name)) {
        showAppNameError('The name must be 6-20 alphanumeric characters and start with a letter.');
        return;
    }
    if (applicationNameReserved(name)) {
        showAppNameError('The name "' + name + '" is reserved by Trustant. Please choose a different name.');
        return;
    }
    if (await applicationNameTaken(name)) {
        showAppNameError('An application named "' + name + '" already exists. Please choose a different name.');
        return;
    }
    hideAppNameError();

    const choice = selectedStarter();
    const payload = { name, repo };
    // Apps created from a starter inherit that starter's templates repo.
    if (choice && choice.own !== true && choice.templates) {
        payload.templates = choice.templates;
    }
    if (choice && choice.lovable) {
        payload.source = 'lovable';
    }
    await createApplication(payload);
}

// Confirm on the inline name panel. An application is created from its
// own repository and sends no templates, so it falls back to the global
// notebook.repository; everything downstream is the starter path.
async function addApplicationFromCatalog(event) {
    event.preventDefault();
    if (!selectedApplication) return;
    const name = document.getElementById('applicationName').value.trim();

    if (!/^[a-zA-Z][a-zA-Z0-9]{5,19}$/.test(name)) {
        showApplicationNameError('The name must be 6-20 alphanumeric characters and start with a letter.');
        return;
    }
    if (applicationNameReserved(name)) {
        showApplicationNameError('The name "' + name + '" is reserved by Trustant. Please choose a different name.');
        return;
    }
    if (await applicationNameTaken(name)) {
        showApplicationNameError('An application named "' + name + '" already exists. Please choose a different name.');
        return;
    }
    hideApplicationNameError();

    await createApplication({ name, repo: selectedApplication.repo });
}

// The Lovable import report: what Trustant converted now, what is left
// flagged, and that the agent finishes the conversion on first launch.
function lovableSummaryText(name, data) {
    const summary = data.report_summary || {};
    const items = list => (list || []).map(item => '\u2022 ' + item).join('\n');
    let text = 'Lovable project "' + name + '" imported and converted.\n\n'
        + 'Launch it: the agent finishes the conversion automatically (template.md) and writes LOVABLE_CONVERSION.md.\n\n'
        + 'Applied:\n' + items(summary.applied);
    if (summary.flagged && summary.flagged.length) {
        text += '\n\nFlagged:\n' + items(summary.flagged);
    }
    if (data.warning) text += '\n\n' + data.warning;
    return text;
}

// Shared by both panes: closes the modal, runs the create, and reports.
async function createApplication(payload) {
    const name = payload.name;

    hideAddModal();
    showCreatingModal();
    if (payload.source === 'lovable') {
        document.getElementById('creatingMessage').textContent = 'Cloning and converting the Lovable project...';
    }

    try {
        const response = await fetch('/api/repo', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload)
        });

        if (response.ok) {
            const data = await response.json();
            if (data.report_summary) {
                showCreatingResult(lovableSummaryText(name, data), data.report_summary.flagged && data.report_summary.flagged.length ? 'warning' : 'success');
            } else if (data.warning) {
                showCreatingResult(data.warning, 'warning');
            } else {
                showCreatingResult('Application "' + name + '" created successfully.', 'success');
            }
            // The clone declares imports this installation cannot resolve.
            // Open the popup now rather than letting them find out at the
            // first launch. Nothing to resume: no launch was in flight.
            if (data.missing_env && data.missing_env.length > 0) {
                afterCreatingResult = () => {
                    importResolver.resumeLaunch = false;
                    importResolver.resumePublish = false;
                    importResolver.open(name);
                };
                // A conversion report or a warning is shown nowhere else:
                // the popup then waits for the user to close it.
                if (!data.report_summary && !data.warning) hideCreatingModal();
            }
        } else {
            const error = await response.text();
            showCreatingResult('Failed to add application: ' + error, 'error');
        }
    } catch (error) {
        showCreatingResult('Failed to add application: ' + error.message, 'error');
    }
}

async function confirmDelete() {
    if (!appToDelete) return;

    document.getElementById('deleteSpinner').classList.remove('hidden');
    document.getElementById('deleteMessage').classList.add('hidden');
    document.getElementById('deleteConfirmButtons').classList.add('hidden');

    const request = { name: appToDelete };
    if (appUserOwnership(appToDelete) === '') {
        request.delete_user = document.getElementById('deleteUserCheckbox').checked;
    }
    try {
        const response = await fetch('/api/repo', {
            method: 'DELETE',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(request)
        });

        document.getElementById('deleteSpinner').classList.add('hidden');

        if (response.ok) {
            // 200 with a message when the OpenServerless user was kept.
            const data = response.status === 200 ? await response.json().catch(() => ({})) : {};
            document.getElementById('deleteResultText').textContent = data.message || 'Application deleted successfully';
            document.getElementById('deleteResultText').className = feedbackClass('success');
        } else {
            const error = await response.text();
            document.getElementById('deleteResultText').textContent = 'Failed to delete: ' + error.trim();
            document.getElementById('deleteResultText').className = feedbackClass('error');
        }
        document.getElementById('deleteResult').classList.remove('hidden');
    } catch (error) {
        document.getElementById('deleteSpinner').classList.add('hidden');
        document.getElementById('deleteResultText').textContent = error.message;
        document.getElementById('deleteResultText').className = feedbackClass('error');
        document.getElementById('deleteResult').classList.remove('hidden');
    }
}

let launchProgressPercent = 0;
const launchProgressTotal = 8;

function resetLaunchProgress() {
    launchProgressPercent = 0;
    document.getElementById('launchMessage').textContent = 'Preparing launch...';
    const track = document.getElementById('launchProgressTrack');
    track.setAttribute('aria-valuenow', '0');
    document.getElementById('launchProgressBar').style.width = '0%';
    document.getElementById('launchProgressStep').textContent = 'Starting...';
    document.getElementById('launchProgressPercent').textContent = '0%';
    document.getElementById('launchProgress').classList.remove('hidden');
}

function updateLaunchProgress(stage, total, message) {
    const safeTotal = Math.max(1, Number(total) || 1);
    const safeStage = Math.max(0, Math.min(safeTotal, Number(stage) || 0));
    launchProgressPercent = Math.max(launchProgressPercent, Math.round((safeStage / safeTotal) * 100));
    const track = document.getElementById('launchProgressTrack');
    track.setAttribute('aria-valuenow', String(launchProgressPercent));
    document.getElementById('launchProgressBar').style.width = launchProgressPercent + '%';
    document.getElementById('launchProgressStep').textContent = 'Step ' + safeStage + ' of ' + safeTotal;
    document.getElementById('launchProgressPercent').textContent = launchProgressPercent + '%';
    if (message) document.getElementById('launchMessage').textContent = message;
}

// Shared SSE block parser: used by both the launch and the publish
// progress streams, which speak the same wire format.
function parseStreamEvent(block) {
    let event = 'message';
    const data = [];
    block.split('\n').forEach(line => {
        if (line.startsWith('event:')) event = line.slice(6).trim();
        else if (line.startsWith('data:')) data.push(line.slice(5).trimStart());
    });
    if (data.length === 0) return null;
    return { event, payload: JSON.parse(data.join('\n')) };
}

function parseLaunchStreamEvent(block) {
    return parseStreamEvent(block);
}

async function fetchLaunchResponse(name) {
    const response = await fetch('/api/launch/' + encodeURIComponent(name), { headers: { 'Accept': 'text/event-stream' } });
    const contentType = response.headers.get('content-type') || '';
    if (!response.body || !contentType.includes('text/event-stream')) return response;
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    let terminalPayload = null;
    let terminalEvent = '';
    const consume = block => {
        const parsed = parseLaunchStreamEvent(block);
        if (!parsed) return;
        if (parsed.event === 'progress') updateLaunchProgress(parsed.payload.stage, parsed.payload.total, parsed.payload.message);
        else if (parsed.event === 'done' || parsed.event === 'error') { terminalEvent = parsed.event; terminalPayload = parsed.payload; }
    };
    while (true) {
        const { value, done } = await reader.read();
        buffer += decoder.decode(value || new Uint8Array(), { stream: !done });
        let boundary;
        while ((boundary = buffer.indexOf('\n\n')) !== -1) { consume(buffer.slice(0, boundary)); buffer = buffer.slice(boundary + 2); }
        if (done) break;
    }
    if (buffer.trim()) consume(buffer.trim());
    if (terminalPayload === null) throw new Error('Launch progress stream ended before completion');
    if (terminalEvent === 'done') updateLaunchProgress(launchProgressTotal, launchProgressTotal, 'Ready');
    return { ok: response.ok, status: response.status, statusText: response.statusText, headers: response.headers, json: async () => terminalPayload };
}

function showLaunchModal(name) {
    resetLaunchProgress();
    document.getElementById('launchAppName').textContent = name;
    document.getElementById('launchSpinner').classList.remove('hidden');
    document.getElementById('launchMessage').classList.remove('hidden');
    document.getElementById('launchError').classList.add('hidden');
    document.getElementById('launchModal').classList.remove('hidden');
    document.getElementById('launchModal').classList.add('flex');
}

function showLaunchError(error) {
    document.getElementById('launchSpinner').classList.add('hidden');
    document.getElementById('launchMessage').classList.add('hidden');
    document.getElementById('launchErrorText').textContent = error;
    document.getElementById('launchError').classList.remove('hidden');
}

function hideLaunchModal() {
    document.getElementById('launchModal').classList.add('hidden');
    document.getElementById('launchModal').classList.remove('flex');
}

// The env editor shown when the launch gate stops a launch, or when a
// fresh clone seeded empty keys. It replaces the launch modal in place:
// saving the last missing value resumes the very same launch, so the user
// performs one action, not two. `missingEnvResumeApp` is the app whose
// launch is waiting; null means the editor was opened after a clone and
// there is nothing to resume.
let missingEnvResumeApp = null;

// No `const missingEnvTable`: register() puts the instance on window,
// which is the binding the table's inline handlers resolve to. appName is
// set per-open, since this page edits whichever app is being launched.
// One picker instance for the whole list: it is per-app, but the page
// shows many, so openSharedPicker re-points it before opening.
SharedPicker.mount('sharedPicker', { appName: '' });
sharedPicker.onSaved = (data) => {
    if (data && data.warning) {
        showPageNotice(`${data.app}: ${data.warning}`, 'warning');
        return;
    }
    const count = data && data.resolved ? data.resolved : 0;
    showPageNotice(`${data.app}: ${data.declared} variable${data.declared === 1 ? '' : 's'} shared, ${count} resolved into Shared Variables.`, 'success');
};

// The page-level outcome line (spec/18-shared.md). kind is success,
// warning or error and picks the nu-feedback colour.

function openSharedPicker(name) {
    sharedPicker.open(name);
}

// The launch popup. Confirming writes the values into the app config and
// resumes the launch that was blocked, so the user never has to start it
// again by hand.
ImportResolver.mount('importResolver', {});
// Resuming is conditional: the launch path wants the app started once the
// values are in, the add path does not — nothing was in flight there.
importResolver.onResolved = (name) => {
    if (importResolver.resumePublish) {
        importResolver.resumePublish = false;
        handlePublishRemote(name);
    } else if (importResolver.resumeLaunch) {
        launchApp(name);
    }
};

EnvTable.register('missingEnvTable', new EnvTable({
    appName: '',
    tbodyId: 'missingEnvTableBody',
    columns: 4,
    highlightMissing: true,
    onChange: () => updateMissingEnvBanner()
}));

function showMissingEnvModal(name, resumeLaunch) {
    missingEnvResumeApp = resumeLaunch ? name : null;
    document.getElementById('missingEnvAppName').textContent = name;
    document.getElementById('missingEnvError').classList.add('hidden');
    document.getElementById('missingEnvModal').classList.remove('hidden');
    document.getElementById('missingEnvModal').classList.add('flex');
    loadMissingEnv(name);
}

function hideMissingEnvModal() {
    document.getElementById('missingEnvModal').classList.add('hidden');
    document.getElementById('missingEnvModal').classList.remove('flex');
}

// Cancelling abandons the launch. The gate ran before anything was
// created on the cluster, so there is nothing to undo.
function cancelMissingEnv() {
    if (missingEnvTable.hasUnsavedChanges() &&
        !confirm('You have unsaved changes. Are you sure you want to close?')) {
        return;
    }
    missingEnvResumeApp = null;
    hideMissingEnvModal();
}

function updateMissingEnvBanner() {
    const banner = document.getElementById('missingEnvBanner');
    const missing = missingEnvTable.missingNames();
    if (missing.length > 0) {
        banner.textContent = `${missing.length} required variable${missing.length === 1 ? ' has' : 's have'} no value. Fill them in to launch this app.`;
        banner.classList.remove('hidden');
    } else {
        banner.classList.add('hidden');
    }
}

// The workspace's predefined variables, fetched when the modal opens.
// They are only ever offered here, through the button — nothing applies
// them to an app automatically (spec/2a-config.md).
let predefinedEnvValues = {};

async function loadPredefinedEnvValues() {
    const button = document.getElementById('missingEnvPredefinedBtn');
    document.getElementById('missingEnvPredefinedStatus').textContent = '';
    predefinedEnvValues = {};
    try {
        const response = await fetch('/api/predefined-env');
        if (response.ok) {
            const data = await response.json();
            (data.vars || []).forEach(v => {
                if (v.name && v.value) predefinedEnvValues[v.name] = v.value;
            });
        }
    } catch (e) {
        // A missing palette is not an error worth blocking the editor.
    }
    button.classList.toggle('hidden', Object.keys(predefinedEnvValues).length === 0);
}

function applyPredefinedEnv() {
    const status = document.getElementById('missingEnvPredefinedStatus');
    const result = missingEnvTable.applyPredefined(predefinedEnvValues);
    status.textContent = result.filled > 0
        ? `Filled ${result.filled} variable${result.filled === 1 ? '' : 's'} from shared values. Review and press Save.`
        : 'No empty variables matched your shared values.';
}

async function loadMissingEnv(name) {
    document.getElementById('missingEnvLoading').classList.remove('hidden');
    document.getElementById('missingEnvContent').classList.add('hidden');
    try {
        missingEnvTable.appName = name;
        missingEnvTable.highlightMissing = true;
        await Promise.all([missingEnvTable.load(), loadPredefinedEnvValues()]);
        document.getElementById('missingEnvLoading').classList.add('hidden');
        document.getElementById('missingEnvContent').classList.remove('hidden');
    } catch (error) {
        document.getElementById('missingEnvLoading').classList.add('hidden');
        document.getElementById('missingEnvError').textContent = error.message;
        document.getElementById('missingEnvError').classList.remove('hidden');
    }
}

async function saveMissingEnv() {
    const errorBox = document.getElementById('missingEnvError');
    errorBox.classList.add('hidden');
    const saveBtn = document.getElementById('missingEnvSaveBtn');
    saveBtn.disabled = true;
    try {
        const missing = await missingEnvTable.save();
        missingEnvTable.render();
        if (missing.length > 0) {
            // Still incomplete: stay here rather than resuming into the
            // same refusal.
            return;
        }
        const resume = missingEnvResumeApp;
        missingEnvResumeApp = null;
        hideMissingEnvModal();
        if (resume) {
            launchApp(resume);
        }
    } catch (error) {
        errorBox.textContent = error.message;
        errorBox.classList.remove('hidden');
    } finally {
        saveBtn.disabled = false;
    }
}

// Hands the launch response's warning to app.html, which shows it as a
// banner. Keep the key in step with app.html.
const LAUNCH_WARNING_KEY = 'trustant.launchWarning';

async function launchApp(name) {
    showLaunchModal(name);

    const currentHostname = window.location.hostname;
    const currentPort = window.location.port;
    const protocol = window.location.protocol;
    const dotIdx = currentHostname.indexOf('.');
    if (dotIdx === -1 || !currentHostname.startsWith('trustant.')) {
        showLaunchError('Invalid domain format. Expected: trustant.<domain>');
        return;
    }
    const domain = currentHostname.substring(dotIdx + 1);
    const portSuffix = currentPort ? `:${currentPort}` : '';
    const leftURL = `${protocol}//truacp.${domain}${portSuffix}`;
    const rightURL = `${protocol}//vite.${domain}${portSuffix}`;

    try {
        const response = await fetchLaunchResponse(name);
        const data = await response.json();

        // The API repeats the Pi setup guard for stale/direct tabs.
        // Route to the same explicit hard-cutover flow as page boot.
        if (data.setup_required) {
            window.location.href = 'configure.html?setup=1';
            return;
        }
        // Variables still without a value. Nothing was started on the
        // cluster. Swap the launch modal for the resolution popup, which
        // offers the matching shared variables to pick from; confirming
        // resumes this same launch (spec/19-import.md).
        if (data.missing_env && data.missing_env.length > 0) {
            hideLaunchModal();
            importResolver.resumeLaunch = true;
            importResolver.resumePublish = false;
            importResolver.open(name, data.imports);
            return;
        }
        if (data.error) {
            showLaunchError(data.error);
            return;
        }

        // The editor shows the warning as a banner (spec/4-launch.md).
        // A native dialog here would hold the navigation until someone
        // answers it, and it blocks automated browsers outright.
        try {
            if (data.warning) {
                sessionStorage.setItem(LAUNCH_WARNING_KEY, JSON.stringify({ app: name, warning: data.warning }));
            } else {
                sessionStorage.removeItem(LAUNCH_WARNING_KEY);
            }
        } catch (_) {
            // Storage refused (private mode, quota): open the editor anyway.
        }

        document.cookie = `LEFT=${encodeURIComponent(leftURL)};path=/`;
        document.cookie = `RIGHT=${encodeURIComponent(rightURL)};path=/`;
        document.cookie = `NAME=${encodeURIComponent(name)};path=/`;
        // TruACP owns ACP session creation and cwd selection. Do not recreate
        // the removed OpenCode directory/session cookies in the outer shell.

        window.location.href = 'app.html';
    } catch (error) {
        showLaunchError(error.message);
    }
}

function configureApp(name) {
    window.location.href = `appconfig.html?app=${encodeURIComponent(name)}`;
}

// Global terminal — xterm.js over the /api/terminal/ WebSocket with no app
// name, so the shell runs in $WORKBENCH_DIR itself. See spec/12-terminal.md.
// Closing the modal closes the socket, which terminates the shell — the
// same contract as the app.html pane.
(function() {
    const modal = document.getElementById('terminalModal');
    const host = document.getElementById('terminalHost');
    const button = document.getElementById('terminalBtn');

    let term = null;
    let fit = null;
    let socket = null;
    let openGeneration = 0;
    const status = document.getElementById('terminalStatus');

    async function loadTerminal() {
        const generation = ++openGeneration;
        status.textContent = 'Loading terminal…';
        try {
            await window.loadTerminalAssets();
            if (generation !== openGeneration || !window.terminalModalOpen()) return;
            status.textContent = '';
            openTerminal();
            setTimeout(sendResize, 50);
        } catch (error) {
            if (generation !== openGeneration || !window.terminalModalOpen()) return;
            console.error('Failed to load terminal:', error);
            status.textContent = 'Could not load the terminal. Close and open it to try again.';
        }
    }

    function sendResize() {
        if (!fit || !term || !socket || socket.readyState !== WebSocket.OPEN) return;
        try { fit.fit(); } catch (e) { return; }
        socket.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
    }

    function openTerminal() {
        if (!term) {
            term = new Terminal({
                cursorBlink: true,
                fontSize: 13,
                fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
                theme: { background: '#000000' }
            });
            fit = new FitAddon.FitAddon();
            term.loadAddon(fit);
            term.open(host);
        }

        const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
        // No app name: the server picks $WORKBENCH_DIR. The client never
        // sends a path.
        socket = new WebSocket(protocol + '//' + location.host + '/api/terminal/');
        socket.binaryType = 'arraybuffer';

        socket.onopen = () => {
            sendResize();
            term.focus();
        };
        socket.onmessage = (event) => {
            if (typeof event.data === 'string') {
                term.write(event.data);
            } else {
                term.write(new Uint8Array(event.data));
            }
        };
        socket.onclose = () => {
            if (term) term.write('\r\n\x1b[90m[session ended]\x1b[0m\r\n');
        };

        if (!term._trustantWired) {
            term.onData((data) => {
                if (socket && socket.readyState === WebSocket.OPEN) {
                    socket.send(new TextEncoder().encode(data));
                }
            });
            term._trustantWired = true;
        }
    }

    function closeTerminal() {
        if (socket) {
            socket.onclose = null;
            socket.close();
            socket = null;
        }
        if (term) term.clear();
    }

    window.terminalModalOpen = function() {
        return !modal.classList.contains('hidden');
    };

    window.showTerminalModal = function() {
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        button.classList.add('nu-btn-primary');
        button.classList.remove('nu-btn-secondary');
        loadTerminal();
    };

    window.hideTerminalModal = function() {
        ++openGeneration;
        status.textContent = '';
        modal.classList.add('hidden');
        modal.classList.remove('flex');
        button.classList.remove('nu-btn-primary');
        button.classList.add('nu-btn-secondary');
        closeTerminal();
    };

    // Backdrop click closes; a click inside the panel must not.
    modal.addEventListener('click', (e) => {
        if (e.target === modal) hideTerminalModal();
    });

    // xterm handles Escape inside its textarea before it reaches bubble listeners.
    document.addEventListener('keydown', (event) => {
        if (event.key !== 'Escape' || !window.terminalModalOpen()) return;
        event.preventDefault();
        event.stopPropagation();
        hideTerminalModal();
    }, true);

    window.addEventListener('resize', () => {
        if (window.terminalModalOpen()) sendResize();
    });

    // Leaving the page should not leave a shell attached to a dead socket.
    window.addEventListener('beforeunload', closeTerminal);
})();

// Close modals on escape key
document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
        if (!document.getElementById('licenseModal').classList.contains('hidden')) {
            e.preventDefault();
            hideLicenseModal();
            return;
        }
        const menu = e.target.closest('.nu-app-actions-menu[open]');
        if (menu) {
            e.preventDefault();
            closeAppActionsMenu(menu);
            return;
        }
        hideAddModal();
        if (typeof hideSSHKeyModal === 'function') hideSSHKeyModal();
        // Not while a delete is in flight, like the backdrop click below.
        if (!document.getElementById('deleteResult').classList.contains('hidden') ||
            !document.getElementById('deleteConfirmButtons').classList.contains('hidden')) {
            hideDeleteModal();
        }
        if (!document.getElementById('gitPushResult').classList.contains('hidden') ||
            !document.getElementById('gitPushForm').classList.contains('hidden')) {
            hideGitPushModal();
        }
        if (!document.getElementById('gitPullResult').classList.contains('hidden') ||
            !document.getElementById('gitPullDeployPrompt').classList.contains('hidden')) {
            hideGitPullModal();
        }
        if (!document.getElementById('publishResult').classList.contains('hidden') ||
            !document.getElementById('publishForm').classList.contains('hidden')) {
            hidePublishModal();
        }
        if (!document.getElementById('launchError').classList.contains('hidden')) {
            hideLaunchModal();
        }
        if (!document.getElementById('creatingResult').classList.contains('hidden')) {
            hideCreatingModal();
        }
    }
});

// Close modals on backdrop click
document.getElementById('addModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideAddModal();
});
document.getElementById('deleteModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget && (
        !document.getElementById('deleteResult').classList.contains('hidden') ||
        !document.getElementById('deleteConfirmButtons').classList.contains('hidden')
    )) {
        hideDeleteModal();
    }
});
// The spinner being visible means a push is in flight: stay open.
document.getElementById('gitPushModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget &&
        document.getElementById('gitPushSpinner').classList.contains('hidden')) {
        hideGitPushModal();
    }
});
document.getElementById('gitPullModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget && (
        !document.getElementById('gitPullResult').classList.contains('hidden') ||
        !document.getElementById('gitPullDeployPrompt').classList.contains('hidden')
    )) {
        hideGitPullModal();
    }
});
document.getElementById('publishModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget &&
        document.getElementById('publishSpinner').classList.contains('hidden')) {
        hidePublishModal();
    }
});
document.getElementById('launchModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget && !document.getElementById('launchError').classList.contains('hidden')) {
        hideLaunchModal();
    }
});
document.getElementById('creatingModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget && !document.getElementById('creatingResult').classList.contains('hidden')) {
        hideCreatingModal();
    }
});

document.getElementById('addAppForm').addEventListener('submit', (e) => submitCreation(e, addApp));
document.getElementById('applicationConfigForm').addEventListener('submit', (e) => submitCreation(e, addApplicationFromCatalog));
document.getElementById('addModal').addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    e.preventDefault();
    hideAddModal();
});
document.getElementById('applicationPrev').addEventListener('click', () => stepApplication(-1));
document.getElementById('applicationNext').addEventListener('click', () => stepApplication(1));
// Arrow keys step the carousel too, but only while it is what the modal
// is showing — never while the name field has focus.
document.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
    if (document.getElementById('addModal').classList.contains('hidden')) return;
    if (addAppMode !== 'template') return;
    if (!document.getElementById('applicationConfigForm').classList.contains('hidden')) return;
    e.preventDefault();
    stepApplication(e.key === 'ArrowLeft' ? -1 : 1);
});
// Once the user types a name, the starter selection stops overwriting it.
document.getElementById('appName').addEventListener('input', () => {
    appNameTouched = true;
    hideAppNameError();
});
document.getElementById('applicationName').addEventListener('input', hideApplicationNameError);
document.getElementById('appSearch').addEventListener('input', renderApps);
document.getElementById('appSort').addEventListener('change', renderApps);

// Load version and apps
(async function() {
    const bootParams = new URLSearchParams(window.location.search);
    const configurationJustSaved = bootParams.get('configured') === '1';
    if (configurationJustSaved) {
        // Remove the one-shot marker without reloading so bookmarks
        // and subsequent visits return to the normal catalog checks.
        bootParams.delete('configured');
        const cleanQuery = bootParams.toString();
        window.history.replaceState(
            null,
            '',
            'applist.html' + (cleanQuery ? '?' + cleanQuery : '')
        );
    }

    // Guard: no provider configured -> send user to provider selection
    let bootProvider = '';
    let bootConfig = null;
    try {
        const cfgResp = await fetch('/api/configuration');
        const cfg = await cfgResp.json();
        if (!cfg || !cfg.provider) {
            window.location.href = 'index.html';
            return;
        }
        bootProvider = cfg.provider;
        bootConfig = cfg;
    } catch (e) {
        window.location.href = 'index.html';
        return;
    }

    // Issue #51 intentionally provides no legacy opencode migration.
    // An existing installation must choose pi.default once before any
    // app can be launched, making the global runtime contract explicit.
    if (!bootConfig.pi || !String(bootConfig.pi.default || '').trim()) {
        window.location.href = 'configure.html?setup=1';
        return;
    }

    // Status check (every applist load): show the operator message
    // banner AND, for the active provider, detect a modelsVersion
    // change and route the user through configure.html?reselect=1.
    // The catalog default is only an initial seed; it may legitimately
    // differ from the Pi model selected by the user.
    try {
        const sresp = await fetch('/api/status');
        if (sresp.ok) {
            const sdata = await sresp.json();
            if (sdata && !sdata.error) {
                // 1) Operator message banner.
                const message = typeof sdata.message === 'string' ? sdata.message.trim() : '';
                if (message && message !== 'Welcome') {
                    const banner = document.getElementById('statusMessage');
                    banner.textContent = message;
                    banner.classList.remove('hidden');
                }
                // 2) Per-provider catalog drift -> reselect.
                // Own-host Ollama is exempt: its model list comes
                // from /api/discover-models on the user's machine,
                // not from the proxy catalog.
                const bootBaseURL = String((bootConfig && bootConfig.base_url) || '').trim();
                const ownHostOllama = bootProvider === 'ollama' && bootBaseURL !== ''
                    && (!!bootConfig.ollama_active
                        || !/^http:\/\/(localhost|127\.0\.0\.1|ollama)(:|\/)/i.test(bootBaseURL));
                const sec = sdata[bootProvider];
                // Configure already saved and tested this exact
                // selection. Suppress only the immediate reselect
                // redirect; a later visit performs the normal check.
                if (!configurationJustSaved && !ownHostOllama && sec && sec.models) {
                    const savedVer = (bootConfig.model_versions && bootConfig.model_versions[bootProvider]) || 0;
                    const savedPi = bootConfig.pi || {};
                    const versionChanged = typeof sec.modelsVersion === 'number'
                        && sec.modelsVersion > 0
                        && sec.modelsVersion !== savedVer;
                    if (versionChanged) {
                        const newVersions = Object.assign({}, bootConfig.model_versions || {});
                        if (typeof sec.modelsVersion === 'number') {
                            newVersions[bootProvider] = sec.modelsVersion;
                        }
                        // Preserve an available user choice across a
                        // catalog refresh; fall back only when that
                        // model was removed from the catalog.
                        const refreshedDefault = savedPi.default
                            && Object.prototype.hasOwnProperty.call(sec.models, savedPi.default)
                            ? savedPi.default
                            : (sec.default || '');
                        const updated = Object.assign({}, bootConfig, {
                            models: sec.models,
                            pi: { default: refreshedDefault },
                            model_versions: newVersions
                        });
                        delete updated.opencode;
                        delete updated.model_version;
                        delete updated.env;
                        try {
                            await fetch('/api/configuration', {
                                method: 'POST',
                                headers: { 'Content-Type': 'application/json' },
                                body: JSON.stringify(updated)
                            });
                        } catch (e) {}
                        window.location.href = 'configure.html?reselect=1';
                        return;
                    }
                }
            }
        }
    } catch (e) {
        // Status unreachable: leave banner hidden, no redirect.
    }

    try {
        const resp = await fetch('/api/version');
        const data = await resp.json();
        const releaseTag = document.getElementById('releaseTag');
        const shortVersion = String(data.version || '').replace(/^Trustant\s+/, '');
        const stream = data.stream || data.branch || '';
        if (shortVersion || stream) {
            releaseTag.textContent = [shortVersion, stream].filter(Boolean).join(' \u00b7 ');
            releaseTag.title = [
                data.branch ? 'Branch: ' + data.branch : '',
                data.build ? 'Build: ' + data.build : ''
            ].filter(Boolean).join(' | ') || 'Build information';
        }
        if (data.build) {
            document.getElementById('buildText').textContent = 'Build: ' + data.build;
        }
        // Only the short task hash goes here — it identifies the tasks in
        // use at a glance. The full ops -info lives on the Configure page.
        if (data.tasks) {
            var taskSep = data.build ? ' \u2014 ' : '';
            document.getElementById('taskText').textContent = taskSep + 'Task: ' + data.tasks;
        }
    } catch (e) {
        console.error('Failed to check version:', e);
    }
    await refreshGitHubRepositories(false);
    // Check if SSH key is available and prime inline panels
    await refreshAddAppSshKeyNotice();
    loadApps();
})();
