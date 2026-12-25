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

// The script of app.html, the workbench of an app: preview, assistant, menus,
// Files, Skills, Env and terminal (spec/3-app.md). A classic script at the end
// of the body, after the shared modules: its functions stay global for the
// inline handlers of the page, and it expects the elements above it to exist.
// The saved theme is set by a script that stays in the head of the page, before
// its stylesheets.

// Read cookies
function getCookie(name) {
    const value = `; ${document.cookie}`;
    const parts = value.split(`; ${name}=`);
    if (parts.length === 2) return decodeURIComponent(parts.pop().split(';').shift());
    return null;
}

const toolbarMenuNames = ['tutorial', 'config', 'utils'];

// Expose the pulldowns to assistive technology as menus.
toolbarMenuNames.forEach((name) => {
    const menu = document.getElementById(name + 'Menu');
    const button = document.getElementById(name + 'Btn');
    if (!menu || !button) return;
    button.setAttribute('aria-haspopup', 'menu');
    menu.setAttribute('role', 'menu');
    menu.querySelectorAll('button').forEach((item) => item.setAttribute('role', 'menuitem'));
});

function toggleToolbarMenu(name) {
    const menu = document.getElementById(name + 'Menu');
    if (!menu.classList.contains('hidden')) {
        closeToolbarMenu(name);
        return;
    }
    toolbarMenuNames.forEach(closeToolbarMenu);
    menu.classList.remove('hidden');
    document.getElementById(name + 'Btn').setAttribute('aria-expanded', 'true');
}

function closeToolbarMenu(name) {
    const menu = document.getElementById(name + 'Menu');
    if (menu.classList.contains('hidden')) return;

    const restoreFocus = menu.contains(document.activeElement);
    const button = document.getElementById(name + 'Btn');
    menu.classList.add('hidden');
    button.setAttribute('aria-expanded', 'false');
    if (restoreFocus) button.focus();
}

function openDebugWindow() {
    if (!appName) {
        showPageNotice('No application is open.', 'warning');
        return;
    }
    const url = 'debug.html?app=' + encodeURIComponent(appName);
    window.open(url, 'trustant-debug-' + appName, 'width=1000,height=720');
}

document.addEventListener('click', (event) => {
    toolbarMenuNames.forEach((name) => {
        const button = document.getElementById(name + 'Btn');
        if (!button.parentElement.contains(event.target)) closeToolbarMenu(name);
    });
});

// A route always starts with '/'. Appended to an origin, "@host" or ":80@host"
// would otherwise name another site.
function withLeadingSlash(route) {
    return (route || '/').replace(/^(?!\/)/, '/');
}
// ROUTE is a cookie a sibling app host can also set.
function routeCookie() {
    return withLeadingSlash(getCookie('ROUTE'));
}
const leftURL = window.siblingOrigin('truacp');
const rightURL = window.siblingOrigin('vite');
const appName = getCookie('NAME');
const currentRoute = routeCookie();

// Set app name in title bar
document.getElementById('appName').textContent = appName || 'Unknown App';
document.title = `Trustant - ${appName || 'App'}`;

// Set route label
document.getElementById('routeLabel').textContent = currentRoute;

// The workbench owns the saved theme; TruACP gets it in the initial
// URL for its first paint and again by message after every frame load.
function currentWorkbenchTheme() {
    return document.documentElement.dataset.theme === 'dark' ? 'dark' : 'light';
}
function postChatTheme() {
    const frame = document.getElementById('leftFrame');
    if (!frame.hasAttribute('src') || !frame.contentWindow) return;
    try {
        const origin = new URL(frame.src, window.location.href).origin;
        if (origin !== 'null') {
            frame.contentWindow.postMessage(
                { type: 'trustant-theme', theme: currentWorkbenchTheme() }, origin
            );
        }
    } catch (e) {
        // A not-yet-loaded frame receives the theme on its load event.
    }
}
function applyWorkbenchTheme(theme) {
    const value = theme === 'dark' ? 'dark' : 'light';
    document.documentElement.dataset.theme = value;
    try { localStorage.setItem('trustant-theme', value); } catch (e) { /* storage off */ }
    const button = document.getElementById('themeBtn');
    const next = value === 'dark' ? 'light' : 'dark';
    button.title = `Switch to ${next} theme`;
    button.setAttribute('aria-label', button.title);
    button.setAttribute('aria-pressed', String(value === 'dark'));
    document.getElementById('leftFrame').style.colorScheme = value;
    postChatTheme();
    dataPanel?.setTheme();
}
function toggleWorkbenchTheme() {
    applyWorkbenchTheme(currentWorkbenchTheme() === 'dark' ? 'light' : 'dark');
}

// The Data panel (spec/23-browsers.md) covers the preview, which stays
// loaded. The panel keeps its state when it is hidden.
let dataPanel = null;
function toggleDataPanel() {
    const pane = document.getElementById('dataPane');
    const opening = pane.classList.contains('hidden');
    if (opening && !dataPanel) {
        dataPanel = TrustantViewHost.mount(pane, appName, currentWorkbenchTheme);
    }
    pane.classList.toggle('hidden', !opening);
    const button = document.getElementById('dataBtn');
    button.setAttribute('aria-pressed', String(opening));
    button.classList.toggle('nu-btn-primary', opening);
    button.classList.toggle('nu-btn-secondary', !opening);
    // The preview is out of sight, and out of the keyboard's way.
    document.getElementById('deviceStage').inert = opening;
    if (opening && singlePane.matches) setSidebarHidden(true);
}
applyWorkbenchTheme(currentWorkbenchTheme());
document.getElementById('leftFrame').addEventListener('load', postChatTheme);

// The launch warning applist.html stored for this app, if any. It is
// read once, so a reload or a later launch without a warning does not
// show it again; Dismiss only hides it.
const LAUNCH_WARNING_KEY = 'trustant.launchWarning';
function showLaunchWarning() {
    let stored = null;
    try {
        stored = JSON.parse(sessionStorage.getItem(LAUNCH_WARNING_KEY) || 'null');
        sessionStorage.removeItem(LAUNCH_WARNING_KEY);
    } catch (_) {
        return;
    }
    if (!stored || stored.app !== appName || !stored.warning) return;
    document.getElementById('launchWarningText').textContent = stored.warning;
    const banner = document.getElementById('launchWarning');
    banner.classList.remove('hidden');
    banner.classList.add('flex');
}
function dismissLaunchWarning() {
    const banner = document.getElementById('launchWarning');
    banner.classList.add('hidden');
    banner.classList.remove('flex');
}
showLaunchWarning();

// TruACP owns its cwd and ACP sessions. The public hostname is
// truacp.<domain>, but the iframe always loads the
// runtime root instead of an OpenCode directory/session route.
// With local authentication on, the assistant host needs its own
// host-only session: trade the Trustant login for a one-time token and
// let the host redeem it (spec/authentication.md). With authentication
// off there is no token to ask for and the frame loads the plain URL.
// The preview host vite.<domain> is gated the same way. Once redeemed,
// the host cookie lets later reloads and route changes load plain URLs.
async function openGatedFrame(frameId, host, base, next, fragment) {
    const frame = document.getElementById(frameId);
    try {
        const session = await window.TrustantAuth.loadSession(false);
        if (session.enabled) {
            const response = await fetch('/api/auth/host-token', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ host })
            });
            if (response.ok) {
                const data = await response.json();
                frame.src = `${base}${data.path}?token=${encodeURIComponent(data.token)}&next=${encodeURIComponent(next)}${fragment}`;
                return;
            }
        }
    } catch (error) {
        // fall through to the plain URL
    }
    frame.src = `${base}${next}${fragment}`;
}
if (leftURL) {
    const chatNext = `/?theme=${encodeURIComponent(currentWorkbenchTheme())}`;
    openGatedFrame('leftFrame', 'truacp', leftURL, chatNext, '');
}
if (rightURL) {
    const currentQuery = getCookie('QUERY') || '';
    const q = currentQuery ? '?' + currentQuery : '';
    openGatedFrame('rightFrame', 'vite', rightURL, currentRoute + q, '#' + currentRoute);
}

// Git status tracking. `clean` covers the workbench files, `ahead` the
// commits (usually the assistant's) not yet saved to the app repository.
// Both are lost with the workbench, so either one is something to save.
let gitStatus = { clean: true, ahead: 0 };

function nothingToSave(status) {
    return status.clean && status.ahead === 0;
}

function onlyCommitsToSave(status) {
    return status.clean && status.ahead > 0;
}

function commitsText(count) {
    return count + (count === 1 ? ' commit' : ' commits');
}

function warnBeforeLeavingEdit(event) {
    event.preventDefault();
    event.returnValue = true;
}

// Resolves to the fresh status, or to null when it could not be read.
async function refreshGitStatus() {
    if (!appName) return null;
    try {
        const resp = await fetch(`/api/git/status/${encodeURIComponent(appName)}`, {
            cache: 'no-store',
            signal: AbortSignal.timeout(15000)
        });
        const data = await resp.json();
        if (!resp.ok || typeof data.clean !== 'boolean') return null;

        const status = { clean: data.clean, ahead: data.ahead > 0 ? data.ahead : 0 };
        gitStatus = status;
        if (nothingToSave(status)) {
            window.removeEventListener('beforeunload', warnBeforeLeavingEdit);
        } else {
            window.addEventListener('beforeunload', warnBeforeLeavingEdit);
        }
        const dot = document.getElementById('gitDot');
        const text = document.getElementById('gitText');
        const saveBtn = document.getElementById('saveBtn');
        const revertBtn = document.getElementById('utilsRevert');

        saveBtn.disabled = nothingToSave(status);
        // Revert restores the files; it does not undo commits.
        revertBtn.disabled = data.clean;
        if (nothingToSave(status)) {
            dot.className = 'w-2.5 h-2.5 rounded-full bg-[color:var(--nu-success)] inline-block';
            text.textContent = 'No changes';
        } else {
            dot.className = 'w-2.5 h-2.5 rounded-full bg-[color:var(--nu-signal)] inline-block';
            const parts = [];
            if (data.changed > 0) parts.push(data.changed + ' changed');
            if (data.added > 0) parts.push(data.added + ' added');
            if (data.deleted > 0) parts.push(data.deleted + ' deleted');
            if (status.ahead > 0) parts.push(commitsText(status.ahead) + ' to save');
            text.textContent = parts.join(', ');
        }
        return status;
    } catch (e) {
        console.error('Failed to fetch git status:', e);
        return null;
    }
}

// Some refusals are plain text: never lose the reason to a parse error.
async function readApiResult(response) {
    const text = await response.text();
    try {
        return JSON.parse(text);
    } catch (e) {
        return { error: text.trim() || ('Request failed (HTTP ' + response.status + ')') };
    }
}

// Poll git status every 10 seconds
refreshGitStatus();
setInterval(refreshGitStatus, 10000);
document.addEventListener('visibilitychange', () => {
    if (!document.hidden) refreshGitStatus();
});

// Save modal functions
function showSaveModal() {
    document.getElementById('saveSpinner').classList.add('hidden');
    // With only commits pending there is nothing to describe: they keep
    // their own messages.
    const commitsOnly = onlyCommitsToSave(gitStatus);
    document.getElementById('saveTitle').textContent = commitsOnly ? 'Save Commits' : 'Commit Changes';
    document.getElementById('saveMessage').textContent = commitsOnly
        ? 'Save ' + commitsText(gitStatus.ahead) + ' to workspace?'
        : 'Commit all changes to workspace?';
    document.getElementById('saveConfirmBtn').textContent = commitsOnly ? 'Save' : 'Commit';
    document.getElementById('saveMessage').classList.remove('hidden');
    const commitMsg = document.getElementById('saveCommitMessage');
    commitMsg.value = '';
    document.getElementById('saveCommitMessageBox').classList.toggle('hidden', commitsOnly);
    if (!commitsOnly) setTimeout(() => commitMsg.focus(), 0);
    document.getElementById('saveConfirmButtons').classList.remove('hidden');
    document.getElementById('saveResult').classList.add('hidden');
    document.getElementById('saveModal').classList.remove('hidden');
    document.getElementById('saveModal').classList.add('flex');
}

function hideSaveModal() {
    document.getElementById('saveModal').classList.add('hidden');
    document.getElementById('saveModal').classList.remove('flex');
}

async function confirmSave() {
    document.getElementById('saveSpinner').classList.remove('hidden');
    document.getElementById('saveMessage').classList.add('hidden');
    document.getElementById('saveConfirmButtons').classList.add('hidden');
    const commitMessage = document.getElementById('saveCommitMessage').value.trim();
    document.getElementById('saveCommitMessageBox').classList.add('hidden');

    try {
        const response = await fetch('/api/git/save', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name: appName, message: commitMessage })
        });

        const data = await readApiResult(response);
        document.getElementById('saveSpinner').classList.add('hidden');

        const saveBaseClasses = ' max-h-48 overflow-y-auto text-left text-sm nu-code nu-output p-3 whitespace-pre-wrap';
        if (data.error) {
            document.getElementById('saveResultText').textContent = data.error;
            document.getElementById('saveResultText').className = 'mb-4 text-[color:var(--nu-danger)]' + saveBaseClasses;
        } else {
            document.getElementById('saveResultText').textContent = data.message || 'Committed successfully';
            document.getElementById('saveResultText').className = 'mb-4 text-[color:var(--nu-success)]' + saveBaseClasses;
        }
        // Also after an error: a failed deploy comes after the commit.
        refreshGitStatus();
        document.getElementById('saveResult').classList.remove('hidden');
    } catch (error) {
        document.getElementById('saveSpinner').classList.add('hidden');
        document.getElementById('saveResultText').textContent = error.message;
        document.getElementById('saveResultText').className = 'mb-4 text-[color:var(--nu-danger)] max-h-48 overflow-y-auto text-left text-sm nu-code nu-output p-3 whitespace-pre-wrap';
        document.getElementById('saveResult').classList.remove('hidden');
    }
}

// Clean modal functions. Clean deletes node_modules and stops the
// preview until a redeploy, so it asks first.
function showCleanModal() {
    document.getElementById('cleanModal').classList.remove('hidden');
    document.getElementById('cleanModal').classList.add('flex');
}

function hideCleanModal() {
    document.getElementById('cleanModal').classList.add('hidden');
    document.getElementById('cleanModal').classList.remove('flex');
}

function confirmClean() {
    hideCleanModal();
    cleanWorkbench();
}

// Revert modal functions
function showRevertModal() {
    document.getElementById('revertSpinner').classList.add('hidden');
    document.getElementById('revertMessage').classList.remove('hidden');
    document.getElementById('revertConfirmButtons').classList.remove('hidden');
    document.getElementById('revertResult').classList.add('hidden');
    document.getElementById('revertModal').classList.remove('hidden');
    document.getElementById('revertModal').classList.add('flex');
}

function hideRevertModal() {
    document.getElementById('revertModal').classList.add('hidden');
    document.getElementById('revertModal').classList.remove('flex');
}

async function confirmRevert() {
    document.getElementById('revertSpinner').classList.remove('hidden');
    document.getElementById('revertMessage').classList.add('hidden');
    document.getElementById('revertConfirmButtons').classList.add('hidden');
    const revertBaseClasses = ' max-h-48 overflow-y-auto text-left text-sm nu-code nu-output p-3 whitespace-pre-wrap';

    try {
        const response = await fetch('/api/git', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                name: appName,
                cmd: 'checkout .'
            })
        });

        const data = await readApiResult(response);
        document.getElementById('revertSpinner').classList.add('hidden');

        if (response.ok && !data.error) {
            document.getElementById('revertResultText').textContent = data.output || 'Revert completed successfully';
            document.getElementById('revertResultText').className = 'mb-4 text-[color:var(--nu-success)]' + revertBaseClasses;
            refreshGitStatus();
        } else {
            document.getElementById('revertResultText').textContent = data.error || data.output || 'Revert failed';
            document.getElementById('revertResultText').className = 'mb-4 text-[color:var(--nu-danger)]' + revertBaseClasses;
        }
        document.getElementById('revertResult').classList.remove('hidden');
    } catch (error) {
        document.getElementById('revertSpinner').classList.add('hidden');
        document.getElementById('revertResultText').textContent = error.message;
        document.getElementById('revertResultText').className = 'mb-4 text-[color:var(--nu-danger)]' + revertBaseClasses;
        document.getElementById('revertResult').classList.remove('hidden');
    }
}

// The workbench is temporary, so the owner can opt in to committing when leaving Edit.
// Stored per browser (default off) and shared by the Commit and Uncommitted Changes dialogs.
const AUTO_COMMIT_KEY = 'trustant.autoCommitOnBack';

function autoCommitOnBack() {
    return localStorage.getItem(AUTO_COMMIT_KEY) === '1';
}

function setAutoCommitOnBack(enabled) {
    localStorage.setItem(AUTO_COMMIT_KEY, enabled ? '1' : '0');
    syncAutoCommitToggles();
}

function syncAutoCommitToggles() {
    const enabled = autoCommitOnBack();
    document.querySelectorAll('.autoCommitToggle').forEach((box) => { box.checked = enabled; });
}
syncAutoCommitToggles();

// Back with unsaved changes warning
let checkingBeforeBack = false;

async function goBack() {
    if (checkingBeforeBack) return;
    // Ask now: the polled status can be ten seconds old, and the
    // assistant may have written files since.
    checkingBeforeBack = true;
    let status;
    try {
        status = await refreshGitStatus();
    } finally {
        checkingBeforeBack = false;
    }
    if (appName && (!status || !nothingToSave(status))) {
        if (autoCommitOnBack()) {
            await commitAndGoBack();
            return;
        }
        showUnsavedModal(status ? '' : 'Could not check for uncommitted changes.');
        return;
    }
    forceGoBack();
}

function showUnsavedModal(errorText) {
    const commitsOnly = onlyCommitsToSave(gitStatus);
    document.getElementById('unsavedTitle').textContent = commitsOnly ? 'Unsaved Commits' : 'Uncommitted Changes';
    document.getElementById('unsavedMessage').textContent = commitsOnly
        ? 'This application has ' + commitsText(gitStatus.ahead) + ' not saved to its repository. The workbench is temporary: if the application is restarted, unsaved commits are permanently lost. Saving is the only way to keep them.'
        : (nothingToSave(gitStatus) ? 'There may be uncommitted changes.' : 'You have uncommitted changes.') + ' The workbench is temporary: if the application is restarted, uncommitted work is permanently lost. Committing is the only way to keep it.';
    const commitBtn = document.getElementById('commitAndBackBtn');
    commitBtn.textContent = commitsOnly ? 'Save and go back' : 'Commit and go back';
    commitBtn.classList.remove('hidden');
    openUnsavedModal('Go back anyway', errorText);
}

// The commit is safe and only the deploy failed: nothing to commit again.
function showNotDeployedModal(errorText) {
    document.getElementById('unsavedTitle').textContent = 'Saved, Not Deployed';
    document.getElementById('unsavedMessage').textContent = 'The changes are saved, but the deploy failed. The deployed application may still be the previous version, in whole or in part.';
    document.getElementById('commitAndBackBtn').classList.add('hidden');
    openUnsavedModal('Go back', errorText);
}

function openUnsavedModal(leaveText, errorText) {
    document.getElementById('goBackAnywayBtn').textContent = leaveText;
    const error = document.getElementById('unsavedError');
    error.textContent = errorText || '';
    error.classList.toggle('hidden', !errorText);
    document.getElementById('unsavedModal').classList.remove('hidden');
    document.getElementById('unsavedModal').classList.add('flex');
}

function hideUnsavedModal() {
    document.getElementById('unsavedModal').classList.add('hidden');
    document.getElementById('unsavedModal').classList.remove('flex');
}

// Uses the same endpoint as the Commit button. On failure the workbench stays open and
// the dialog shows the reason, so nothing is lost silently.
async function commitAndGoBack() {
    const commitBtn = document.getElementById('commitAndBackBtn');
    const backBtn = document.getElementById('backBtn');
    commitBtn.disabled = true;
    backBtn.disabled = true;
    try {
        const response = await fetch('/api/git/save', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name: appName })
        });
        const data = await response.json().catch(() => ({}));
        if (data.error && data.saved) {
            refreshGitStatus();
            showNotDeployedModal(data.error);
            return;
        }
        if (!response.ok || data.error) {
            showUnsavedModal('Commit failed, nothing was lost: ' + (data.error || response.statusText));
            return;
        }
    } catch (error) {
        showUnsavedModal('Commit failed, nothing was lost: ' + error.message);
        return;
    } finally {
        commitBtn.disabled = false;
        backBtn.disabled = false;
    }
    forceGoBack();
}

async function forceGoBack() {
    hideUnsavedModal();
    stopCreditsInterval();
    try {
        await fetch(`/api/launch?name=${encodeURIComponent(appName)}`, {
            method: 'DELETE',
            headers: { 'Content-Type': 'application/json' }
        });
    } catch (error) {
        console.error('Failed to stop app:', error);
    }
    window.removeEventListener('beforeunload', warnBeforeLeavingEdit);
    window.location.href = 'applist.html';
}

// Upload functions
function triggerUpload() {
    document.getElementById('fileInput').click();
}

async function handleFileUpload(event) {
    const file = event.target.files[0];
    if (!file) return;

    // Reset the file input so the same file can be uploaded again
    event.target.value = '';

    // Show modal with spinner
    showUploadModal();

    try {
        const formData = new FormData();
        formData.append('file', file);
        formData.append('name', appName);

        const response = await fetch('/api/upload', {
            method: 'POST',
            body: formData
        });

        if (response.ok) {
            const filePath = await response.text();
            document.getElementById('uploadSpinner').classList.add('hidden');
            document.getElementById('uploadedFilePath').value = filePath;
            document.getElementById('uploadResult').classList.remove('hidden');
        } else {
            const errorText = await response.text();
            document.getElementById('uploadSpinner').classList.add('hidden');
            document.getElementById('uploadErrorText').textContent = errorText || 'Upload failed';
            document.getElementById('uploadError').classList.remove('hidden');
        }
    } catch (error) {
        document.getElementById('uploadSpinner').classList.add('hidden');
        document.getElementById('uploadErrorText').textContent = error.message;
        document.getElementById('uploadError').classList.remove('hidden');
    }
}

function showUploadModal() {
    document.getElementById('uploadSpinner').classList.remove('hidden');
    document.getElementById('uploadResult').classList.add('hidden');
    document.getElementById('uploadError').classList.add('hidden');
    document.getElementById('copyFeedback').classList.add('hidden');
    document.getElementById('uploadModal').classList.remove('hidden');
    document.getElementById('uploadModal').classList.add('flex');
}

function hideUploadModal() {
    document.getElementById('uploadModal').classList.add('hidden');
    document.getElementById('uploadModal').classList.remove('flex');
}

// Trustant is served over plain http on a nip.io host, which is not a
// secure context, so `navigator.clipboard` is undefined here — reading
// `.writeText` off it throws rather than rejecting. Anything that copies
// must therefore go through this helper, which falls back to a detached
// textarea plus execCommand. Returns whether the text was copied.
async function copyTextToClipboard(text) {
    if (navigator.clipboard && window.isSecureContext) {
        try {
            await navigator.clipboard.writeText(text);
            return true;
        } catch (error) {
            // Permission denied or a transient failure: fall through.
        }
    }
    // execCommand only copies a live selection, so the text needs a real
    // focusable node in the document for the duration of the call.
    const staging = document.createElement('textarea');
    staging.value = text;
    staging.setAttribute('readonly', '');
    staging.style.position = 'fixed';
    staging.style.top = '-1000px';
    staging.style.opacity = '0';
    document.body.appendChild(staging);
    // Restore focus afterwards: copying must not steal the caret from
    // whatever the user was typing in.
    const previous = document.activeElement;
    try {
        // focus() as well as select() — execCommand copies the focused
        // element's selection, and some browsers ignore a selection in
        // an unfocused node.
        staging.focus();
        staging.select();
        staging.setSelectionRange(0, staging.value.length);
        return document.execCommand('copy');
    } catch (error) {
        return false;
    } finally {
        document.body.removeChild(staging);
        if (previous && typeof previous.focus === 'function') previous.focus();
    }
}

async function copyFilePath() {
    const filePath = document.getElementById('uploadedFilePath').value;
    if (!await copyTextToClipboard(filePath)) return;
    document.getElementById('copyFeedback').classList.remove('hidden');
    setTimeout(() => {
        document.getElementById('copyFeedback').classList.add('hidden');
    }, 2000);
}

// Route & Query modal (combined)
function showRouteModal() {
    document.getElementById('routeInput').value = routeCookie();

    const queryPairs = document.getElementById('queryPairs');
    queryPairs.innerHTML = '';
    const queryStr = getCookie('QUERY') || '';
    const params = new URLSearchParams(queryStr);
    let hasPairs = false;
    for (const [key, value] of params) {
        addQueryPairRow(key, value);
        hasPairs = true;
    }
    if (!hasPairs) {
        addQueryPairRow('', '');
    }

    document.getElementById('routeModal').classList.remove('hidden');
    document.getElementById('routeModal').classList.add('flex');
}

function hideRouteModal() {
    document.getElementById('routeModal').classList.add('hidden');
    document.getElementById('routeModal').classList.remove('flex');
}

function confirmRoute() {
    const newRoute = withLeadingSlash(document.getElementById('routeInput').value);
    document.cookie = `ROUTE=${encodeURIComponent(newRoute)};path=/`;
    document.getElementById('routeLabel').textContent = newRoute;

    const rows = document.getElementById('queryPairs').children;
    const params = new URLSearchParams();
    for (const row of rows) {
        const key = row.querySelector('.query-key').value.trim();
        const value = row.querySelector('.query-value').value;
        if (key) params.append(key, value);
    }
    const queryStr = params.toString();
    document.cookie = `QUERY=${encodeURIComponent(queryStr)};path=/`;

    if (rightURL) {
        const q = queryStr ? '?' + queryStr : '';
        const rf = document.getElementById('rightFrame');
        rf.removeAttribute('srcdoc');   // see reloadRightIframe()
        rf.src = rightURL + newRoute + q + '#' + newRoute;
    }
    hideRouteModal();
}

function addQueryPair() {
    addQueryPairRow('', '');
}

function addQueryPairRow(key, value) {
    const container = document.getElementById('queryPairs');
    const row = document.createElement('div');
    row.className = 'flex items-center gap-2';
    row.innerHTML = `
                <input type="text" placeholder="key" aria-label="Parameter name" value="${escapeHtml(key)}" class="nu-input nu-code flex-1 min-w-0 px-2 py-1 text-sm query-key">
                <input type="text" placeholder="value" aria-label="Parameter value" value="${escapeHtml(value)}" class="nu-input nu-code flex-1 min-w-0 px-2 py-1 text-sm query-value">
                <button onclick="this.parentElement.remove()" aria-label="Remove parameter" class="nu-close text-lg leading-none">&times;</button>
            `;
    container.appendChild(row);
}

// Submit on Enter key in route input
document.getElementById('routeInput').addEventListener('keydown', (e) => {
    if (e.key !== 'Enter') return;
    // Closing gives the focus back to the Route button, which the same key
    // press would then activate, opening the dialog again.
    e.preventDefault();
    confirmRoute();
});

// Close modal on escape key
document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
        const openMenu = toolbarMenuNames.find((name) => !document.getElementById(name + 'Menu').classList.contains('hidden'));
        if (openMenu) {
            closeToolbarMenu(openMenu);
            return;
        }
        if (!document.getElementById('saveResult').classList.contains('hidden')) {
            hideSaveModal();
        }
        if (!document.getElementById('uploadResult').classList.contains('hidden') ||
            !document.getElementById('uploadError').classList.contains('hidden')) {
            hideUploadModal();
        }
        if (!document.getElementById('revertResult').classList.contains('hidden') ||
            !document.getElementById('revertConfirmButtons').classList.contains('hidden')) {
            hideRevertModal();
        }
        hideUnsavedModal();
        hideCleanModal();
        hideEnvModal();
        hideSkillsModal();
        hideSkillsUpdateModal();
        hideRouteModal();
        hideMemoryModal();
        hideFilesModal();
        hideTopupModal();
    }
});

// Close modal on backdrop click
document.getElementById('saveModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) {
        if (!document.getElementById('saveResult').classList.contains('hidden') ||
            !document.getElementById('saveConfirmButtons').classList.contains('hidden')) {
            hideSaveModal();
        }
    }
});

document.getElementById('uploadModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) {
        if (!document.getElementById('uploadResult').classList.contains('hidden') ||
            !document.getElementById('uploadError').classList.contains('hidden')) {
            hideUploadModal();
        }
    }
});

document.getElementById('cleanModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideCleanModal();
});

document.getElementById('revertModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) {
        if (!document.getElementById('revertResult').classList.contains('hidden') ||
            !document.getElementById('revertConfirmButtons').classList.contains('hidden')) {
            hideRevertModal();
        }
    }
});

document.getElementById('unsavedModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideUnsavedModal();
});

document.getElementById('envModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideEnvModal();
});

document.getElementById('skillsModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideSkillsModal();
});

document.getElementById('skillsUpdateModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideSkillsUpdateModal();
});

document.getElementById('routeModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideRouteModal();
});


document.getElementById('memoryModal').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) hideMemoryModal();
});


// Device preview — constrain the right (Vite) iframe to a real device
// viewport and scale it down to fit the pane. The iframe keeps its true
// device pixel width, so the previewed app's media queries fire exactly
// as they would on the device. See spec/3-app.md "Device Preview".
const DEVICE_SIZES = { desktop: null, tablet: [820, 1180], mobile: [390, 844] };
const DEVICE_PAD = 24;
let currentDevice = 'desktop';

function applyDevice() {
    const pane = document.getElementById('rightPane');
    const stage = document.getElementById('deviceStage');
    const size = DEVICE_SIZES[currentDevice];

    if (!size) {
        stage.className = 'absolute inset-0';
        stage.style.cssText = '';
        pane.style.background = '';
        return;
    }

    const [w, h] = size;
    const scale = Math.min(1, (pane.clientWidth - DEVICE_PAD) / w, (pane.clientHeight - DEVICE_PAD) / h);
    stage.className = 'absolute';
    // content-box so the 1px frame border sits OUTSIDE the device box:
    // the iframe must be exactly w x h or the previewed app sees the
    // wrong viewport width and its breakpoints shift.
    stage.style.cssText = `box-sizing:content-box;left:50%;top:50%;width:${w}px;height:${h}px;` +
        `transform:translate(-50%,-50%) scale(${Math.max(scale, 0.05)});transform-origin:center center;` +
        'border:1px solid var(--nu-rule);border-radius:6px;overflow:hidden;background:#fff;' +
        'box-shadow:0 8px 24px rgba(0,0,0,.18);';
    pane.style.background = 'color-mix(in oklab, var(--nu-rule) 45%, var(--nu-paper))';
}

function setDevice(mode) {
    if (!(mode in DEVICE_SIZES)) mode = 'desktop';
    currentDevice = mode;
    document.cookie = `DEVICE=${mode};path=/`;
    for (const [id, m] of [['devDesktop', 'desktop'], ['devTablet', 'tablet'], ['devMobile', 'mobile']]) {
        document.getElementById(id).classList.toggle('nu-segment-btn-active', m === mode);
    }
    applyDevice();
}

// One observer covers every trigger: window resize, divider drag, and the
// terminal pane opening or being resized.
new ResizeObserver(applyDevice).observe(document.getElementById('rightPane'));

setDevice(getCookie('DEVICE') || 'desktop');

// Resizable divider between iframes
(function() {
    const divider = document.getElementById('divider');
    const container = document.getElementById('iframeContainer');
    const leftFrame = document.getElementById('leftFrame');
    const rightFrame = document.getElementById('rightFrame');
    let isDragging = false;
    // TruACP reports the width its toolbar needs to stay on one row.
    // The CSS only applies that minimum in split view.
    let chatMinWidth = 100;
    window.addEventListener('message', (e) => {
        if (e.source !== leftFrame.contentWindow) return;
        const d = e.data;
        if (!d || d.type !== 'trustant-chat-min-width' || !Number.isFinite(d.px)) return;
        chatMinWidth = Math.max(100, Math.ceil(d.px));
        leftFrame.style.setProperty('--chat-min-width', chatMinWidth + 'px');
    });

    divider.addEventListener('mousedown', (e) => {
        isDragging = true;
        e.preventDefault();
        // Disable pointer events on iframes while dragging
        leftFrame.style.pointerEvents = 'none';
        rightFrame.style.pointerEvents = 'none';
        document.getElementById('dataPane').style.pointerEvents = 'none';
        divider.classList.add('bg-[color:var(--nu-brand)]');
    });

    document.addEventListener('mousemove', (e) => {
        if (!isDragging) return;
        const rect = container.getBoundingClientRect();
        const dividerWidth = divider.offsetWidth;
        const offset = e.clientX - rect.left;
        const maxWidth = rect.width - dividerWidth - 100;
        const newWidth = Math.min(maxWidth, Math.max(chatMinWidth, offset));
        leftFrame.style.setProperty('--chat-width', newWidth + 'px');
    });

    document.addEventListener('mouseup', () => {
        if (!isDragging) return;
        isDragging = false;
        leftFrame.style.pointerEvents = '';
        rightFrame.style.pointerEvents = '';
        document.getElementById('dataPane').style.pointerEvents = '';
        divider.classList.remove('bg-[color:var(--nu-brand)]');
    });
})();

// Hide the chat without unloading the iframe. On narrow screens the
// same control switches between the one-pane chat and preview views.
const SIDEBAR_HIDDEN_KEY = 'trustant.sidebarHidden';
const singlePane = window.matchMedia('(max-width: 700px)');

function setSidebarHidden(hidden) {
    const leftFrame = document.getElementById('leftFrame');
    const divider = document.getElementById('divider');
    const btn = document.getElementById('sidebarToggleBtn');

    leftFrame.classList.toggle('hidden', hidden);
    divider.classList.toggle('hidden', hidden);

    btn.setAttribute('aria-pressed', hidden ? 'true' : 'false');
    btn.title = hidden ? 'Show chat' : singlePane.matches ? 'Show preview' : 'Hide chat';
    document.getElementById('paneSwitchLabel').textContent = hidden ? 'Chat' : 'Preview';
    btn.setAttribute('aria-label', btn.title);
    btn.classList.toggle('nu-btn-primary', hidden);
    btn.classList.toggle('nu-btn-secondary', !hidden);
}

function toggleSidebar() {
    const hidden = !document.getElementById('leftFrame').classList.contains('hidden');
    setSidebarHidden(hidden);
    localStorage.setItem(SIDEBAR_HIDDEN_KEY, hidden ? '1' : '0');
}

setSidebarHidden(localStorage.getItem(SIDEBAR_HIDDEN_KEY) === '1');
singlePane.addEventListener('change', () => {
    setSidebarHidden(document.getElementById('leftFrame').classList.contains('hidden'));
});

// Terminal pane — xterm.js over the /api/terminal/<name> WebSocket.
// See spec/12-terminal.md. Height persists; visibility does not, because
// closing the pane terminates the shell.
(function() {
    const TERMINAL_HEIGHT_KEY = 'trustant.terminal.height';
    const pane = document.getElementById('terminalPane');
    const host = document.getElementById('terminalHost');
    const paneDivider = document.getElementById('terminalDivider');
    const button = document.getElementById('terminalBtn');
    const body = document.getElementById('workbenchBody');

    let term = null;
    let fit = null;
    let socket = null;
    // xterm (about 0.5 MB) is loaded on the first open, not with the page.
    // A newer open or a close makes an older load's result stale.
    let openGeneration = 0;
    const status = document.getElementById('terminalPaneStatus');

    const storedHeight = parseInt(localStorage.getItem(TERMINAL_HEIGHT_KEY) || '', 10);
    if (!isNaN(storedHeight) && storedHeight >= 80) {
        pane.style.height = storedHeight + 'px';
    }

    function sendResize() {
        if (!fit || !term || !socket || socket.readyState !== WebSocket.OPEN) return;
        try { fit.fit(); } catch (e) { return; }
        socket.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
    }

    function openTerminal() {
        if (!appName) return;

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
        socket = new WebSocket(protocol + '//' + location.host + '/api/terminal/' + encodeURIComponent(appName));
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

    async function startTerminal() {
        const generation = ++openGeneration;
        const stale = () => generation !== openGeneration || pane.classList.contains('hidden');
        if (!window.Terminal) status.textContent = 'Loading terminal…';
        try {
            await window.loadTerminalAssets();
        } catch (error) {
            if (stale()) return;
            console.error('Failed to load terminal:', error);
            status.textContent = 'Could not load the terminal. Close and open it to try again.';
            return;
        }
        if (stale()) return;
        status.textContent = '';
        openTerminal();
        setTimeout(sendResize, 50);
    }

    window.toggleTerminal = function() {
        const opening = pane.classList.contains('hidden');
        pane.classList.toggle('hidden', !opening);
        paneDivider.classList.toggle('hidden', !opening);
        button.classList.toggle('nu-btn-primary', opening);
        button.classList.toggle('nu-btn-secondary', !opening);

        if (opening) {
            startTerminal();
        } else {
            openGeneration++;
            status.textContent = '';
            closeTerminal();
        }
    };

    window.addEventListener('resize', () => {
        if (!pane.classList.contains('hidden')) sendResize();
    });

    // Horizontal drag, mirroring the vertical divider above.
    let isDragging = false;
    paneDivider.addEventListener('mousedown', (e) => {
        isDragging = true;
        e.preventDefault();
        document.getElementById('leftFrame').style.pointerEvents = 'none';
        document.getElementById('rightFrame').style.pointerEvents = 'none';
        document.getElementById('dataPane').style.pointerEvents = 'none';
        paneDivider.classList.add('bg-[color:var(--nu-brand)]');
    });

    document.addEventListener('mousemove', (e) => {
        if (!isDragging) return;
        const rect = body.getBoundingClientRect();
        const minHeight = 80;
        const maxHeight = rect.height - paneDivider.offsetHeight - 100;
        const newHeight = Math.max(minHeight, Math.min(rect.bottom - e.clientY, maxHeight));
        pane.style.height = newHeight + 'px';
    });

    document.addEventListener('mouseup', () => {
        if (!isDragging) return;
        isDragging = false;
        document.getElementById('leftFrame').style.pointerEvents = '';
        document.getElementById('rightFrame').style.pointerEvents = '';
        document.getElementById('dataPane').style.pointerEvents = '';
        paneDivider.classList.remove('bg-[color:var(--nu-brand)]');
        localStorage.setItem(TERMINAL_HEIGHT_KEY, parseInt(pane.style.height, 10) || 260);
        sendResize();
    });

    // Closing the page should not leave a shell attached to a dead socket.
    window.addEventListener('pagehide', closeTerminal);
})();

// Stale-tab guard (spec/4-launch.md). The assistant and preview ports
// are shared by every app, so after another tab launches a different
// app this tab would silently drive that one under this tab's labels.
// Poll the active app and block the page once it differs. With no app
// running at all (server restart, Stop from another tab, the app
// deleted, a bookmark) the frames point at stopped services: cover the
// page too, but lift the notice when this app runs again, because a
// relaunch of the same app clears `current` until it is ready (#239).
(function() {
    if (!appName) return;
    let blocked = false;
    let idleOverlay = null;
    function coverPage(message) {
        const overlay = document.createElement('div');
        overlay.setAttribute('role', 'alertdialog');
        overlay.style.cssText = 'position:fixed;inset:0;z-index:2147483647;display:flex;align-items:center;justify-content:center;background:rgba(0,0,0,.8);color:#fff;font:16px system-ui,sans-serif;text-align:center;padding:24px';
        const box = document.createElement('div');
        box.style.cssText = 'max-width:480px';
        const text = document.createElement('p');
        text.textContent = message;
        const link = document.createElement('a');
        link.href = '/';
        link.textContent = 'Back to the app list';
        link.style.cssText = 'color:#fff;text-decoration:underline';
        box.append(text, link);
        overlay.appendChild(box);
        document.body.appendChild(overlay);
        return overlay;
    }
    async function checkActiveApp() {
        if (blocked) return;
        try {
            const response = await fetch('/api/active-app', { cache: 'no-store' });
            if (!response.ok) return;
            const data = await response.json();
            if (!data.current) {
                if (!idleOverlay) {
                    idleOverlay = coverPage(`No application is running: ${appName} is not open in the workbench. Open it again from the app list.`);
                    idleOverlay.id = 'noActiveAppNotice';
                }
                return;
            }
            if (idleOverlay) {
                idleOverlay.remove();
                idleOverlay = null;
            }
            if (data.current === appName) return;
            blocked = true;
            coverPage(`This tab shows ${appName}, but ${data.current} is now running. Reload from the app list to continue; changes made here would affect ${data.current}.`);
        } catch (e) {
            // Offline or restarting: try again on the next tick.
        }
    }
    checkActiveApp();
    setInterval(checkActiveApp, 5000);
    document.addEventListener('visibilitychange', () => {
        if (!document.hidden) checkActiveApp();
    });
})();

// Env functions
//
// The table logic lives in js/envtable.js, shared with appconfig.html and
// applist.html. This modal is a READ-ONLY view of what the launched app
// received: editing belongs to the app list's Env action, because the
// values can come from the workspace-wide shared pool and a second
// editor here would be a second place to get them wrong.
// No `const envTable` here: register() puts the instance on window, which
// is the binding the table's inline handlers resolve to.
EnvTable.register('envTable', new EnvTable({
    appName: appName,
    tbodyId: 'envTableBody',
    columns: 4,
    readOnly: true,
    onChange: () => updateEnvMissingBanner()
}));

function showEnvModal(options) {
    const opts = options || {};
    document.getElementById('envModal').classList.remove('hidden');
    document.getElementById('envModal').classList.add('flex');
    loadEnvVars(Boolean(opts.highlightMissing));
}

function hideEnvModal() {
    if (envTable.hasUnsavedChanges() &&
        !confirm('You have unsaved changes. Are you sure you want to close?')) {
        return;
    }
    document.getElementById('envModal').classList.add('hidden');
    document.getElementById('envModal').classList.remove('flex');
}

function updateEnvMissingBanner() {
    const banner = document.getElementById('envMissingBanner');
    const missing = envTable.highlightMissing ? envTable.missingNames() : [];

    if (missing.length > 0) {
        banner.textContent = `${missing.length} required variable${missing.length === 1 ? ' has' : 's have'} no value. Fill them in from the app list's Env action.`;
        banner.classList.remove('hidden');
    } else {
        banner.classList.add('hidden');
    }
}

async function loadEnvVars(highlightMissing) {
    document.getElementById('envLoading').classList.remove('hidden');
    document.getElementById('envContent').classList.add('hidden');
    document.getElementById('envError').classList.add('hidden');

    try {
        envTable.highlightMissing = Boolean(highlightMissing);
        await envTable.load();
        document.getElementById('envLoading').classList.add('hidden');
        document.getElementById('envContent').classList.remove('hidden');
    } catch (error) {
        document.getElementById('envLoading').classList.add('hidden');
        document.getElementById('envError').textContent = error.message;
        document.getElementById('envError').classList.remove('hidden');
    }
}

// Skills functions
function showSkillsModal() {
    document.getElementById('skillsModal').classList.remove('hidden');
    document.getElementById('skillsModal').classList.add('flex');
    loadSkills();
}

function hideSkillsModal() {
    document.getElementById('skillsModal').classList.add('hidden');
    document.getElementById('skillsModal').classList.remove('flex');
}

async function loadSkills() {
    document.getElementById('skillsLoading').classList.remove('hidden');
    document.getElementById('skillsContent').classList.add('hidden');
    document.getElementById('skillsEmpty').classList.add('hidden');
    document.getElementById('skillsError').classList.add('hidden');

    try {
        const resp = await fetch(`/api/skills/${encodeURIComponent(appName)}`);
        if (!resp.ok) {
            const text = await resp.text();
            throw new Error(text);
        }
        const data = await resp.json();

        document.getElementById('skillsLoading').classList.add('hidden');

        // Show source and update button
        // The default source is installed from the copy embedded in Trustant,
        // which differs from the GitHub repository of that name: no link.
        const source = data.bundled
            ? '<span>Bundled with Trustant</span>'
            : `<a href="https://github.com/${escapeHtml(data.source)}" target="_blank" rel="noopener noreferrer" class="nu-link">${escapeHtml(data.source)}</a>`;
        const sourceDiv = document.getElementById('skillsSource');
        sourceDiv.innerHTML = `
                    <div class="flex items-center justify-between">
                        <div>
                            <span class="font-medium">Source:</span>
                            ${source}
                        </div>
                        <button onclick="showSkillsUpdateModal()"
                            class="nu-btn nu-btn-secondary nu-btn-compact">
                            Update Skills to Latest
                        </button>
                    </div>
                    <p class="text-xs text-[color:var(--nu-muted)] mt-1">Configure OPS_SKILLS in main window to use your own skill repo.</p>
                `;

        if (!data.skills || data.skills.length === 0) {
            document.getElementById('skillsEmpty').classList.remove('hidden');
            return;
        }

        renderSkillsTabs(data.skills);
    } catch (error) {
        document.getElementById('skillsLoading').classList.add('hidden');
        document.getElementById('skillsError').textContent = error.message;
        document.getElementById('skillsError').classList.remove('hidden');
    }
}

function renderSkillsTabs(skills) {
    const tabsDiv = document.getElementById('skillsTabs');
    const bodyDiv = document.getElementById('skillsBody');
    tabsDiv.innerHTML = '';
    bodyDiv.innerHTML = '';

    skills.forEach((skill, index) => {
        const tab = document.createElement('button');
        tab.textContent = skill.name;
        tab.className = index === 0
            ? 'px-4 py-2 text-sm font-medium border-b-2 border-[color:var(--nu-ink)] text-[color:var(--nu-ink)]'
            : 'px-4 py-2 text-sm font-medium border-b-2 border-transparent text-[color:var(--nu-muted)] hover:text-[color:var(--nu-ink)]';
        tab.onclick = () => selectSkillTab(skills, index);
        tabsDiv.appendChild(tab);
    });

    renderSkillBody(skills[0]);
    document.getElementById('skillsContent').classList.remove('hidden');
}

function selectSkillTab(skills, selectedIndex) {
    const tabs = document.getElementById('skillsTabs').children;
    for (let i = 0; i < tabs.length; i++) {
        tabs[i].className = i === selectedIndex
            ? 'px-4 py-2 text-sm font-medium border-b-2 border-[color:var(--nu-ink)] text-[color:var(--nu-ink)]'
            : 'px-4 py-2 text-sm font-medium border-b-2 border-transparent text-[color:var(--nu-muted)] hover:text-[color:var(--nu-ink)]';
    }
    renderSkillBody(skills[selectedIndex]);
}

function renderSkillBody(skill) {
    const bodyDiv = document.getElementById('skillsBody');
    let html = '';

    // Front matter as key-value table
    if (skill.front_matter && Object.keys(skill.front_matter).length > 0) {
        html += '<table class="nu-table text-sm mb-4">';
        for (const [key, value] of Object.entries(skill.front_matter)) {
            html += `<tr><td class="font-medium text-[color:var(--nu-ink)] w-1/4">${escapeHtml(key)}</td><td class="text-[color:var(--nu-muted)]">${escapeHtml(value)}</td></tr>`;
        }
        html += '</table>';
    }

    bodyDiv.innerHTML = html;

    // Body as rendered markdown. Skills come from the app repository, so
    // the result goes through the allowlist sanitizer.
    if (skill.body) {
        const body = document.createElement('div');
        body.className = 'prose prose-sm max-w-none';
        body.appendChild(TrustantSanitize.sanitizeHtml(marked.parse(skill.body)));
        bodyDiv.appendChild(body);
    }
}

// Skills update functions
function showSkillsUpdateModal() {
    document.getElementById('skillsUpdateSpinner').classList.add('hidden');
    document.getElementById('skillsUpdateTitle').classList.remove('hidden');
    document.getElementById('skillsUpdateMessage').classList.remove('hidden');
    document.getElementById('skillsUpdateConfirmButtons').classList.remove('hidden');
    document.getElementById('skillsUpdateResult').classList.add('hidden');
    document.getElementById('skillsUpdateModal').classList.remove('hidden');
    document.getElementById('skillsUpdateModal').classList.add('flex');
}

function hideSkillsUpdateModal() {
    document.getElementById('skillsUpdateModal').classList.add('hidden');
    document.getElementById('skillsUpdateModal').classList.remove('flex');
}

async function confirmSkillsUpdate() {
    document.getElementById('skillsUpdateSpinner').classList.remove('hidden');
    document.getElementById('skillsUpdateTitle').classList.add('hidden');
    document.getElementById('skillsUpdateMessage').classList.add('hidden');
    document.getElementById('skillsUpdateConfirmButtons').classList.add('hidden');
    const skillsBaseClasses = ' max-h-48 overflow-y-auto text-left text-sm nu-code nu-output p-3 whitespace-pre-wrap';

    try {
        const updateSkills = (confirmSource) => fetch(`/api/skills/${encodeURIComponent(appName)}/update`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(confirmSource ? { confirm_source: confirmSource } : {})
        });
        let resp = await updateSkills();
        let data = await readApiResult(resp);
        // The source comes from the app's .env files, which the agent can edit:
        // a source outside the server allow-list needs explicit approval.
        if (resp.status === 409 && data.requires_confirmation) {
            if (window.confirm(`The skills source "${data.source}" is not on the allow-list.\n\nSkills become instructions for the agent. Install them from this repository?`)) {
                resp = await updateSkills(data.source);
                data = await readApiResult(resp);
            } else {
                data = { error: 'Skills update cancelled: source not confirmed.' };
            }
        }
        document.getElementById('skillsUpdateSpinner').classList.add('hidden');

        if (data.error) {
            document.getElementById('skillsUpdateResultText').textContent = data.error;
            document.getElementById('skillsUpdateResultText').className = 'mb-4 text-[color:var(--nu-danger)]' + skillsBaseClasses;
        } else {
            document.getElementById('skillsUpdateResultText').textContent = 'Skills updated successfully';
            document.getElementById('skillsUpdateResultText').className = 'mb-4 text-[color:var(--nu-success)]' + skillsBaseClasses;
        }
        document.getElementById('skillsUpdateResult').classList.remove('hidden');
    } catch (error) {
        document.getElementById('skillsUpdateSpinner').classList.add('hidden');
        document.getElementById('skillsUpdateResultText').textContent = error.message;
        document.getElementById('skillsUpdateResultText').className = 'mb-4 text-[color:var(--nu-danger)]' + skillsBaseClasses;
        document.getElementById('skillsUpdateResult').classList.remove('hidden');
    }
}

// Memory functions
let memoryJar = null;

function getCodeJar() {
    return new Promise((resolve) => {
        if (window._codeJarReady) { resolve(window._codeJarReady); return; }
        window.addEventListener('codejar-ready', () => resolve(window._codeJarReady), { once: true });
    });
}

async function showMemoryModal() {
    document.getElementById('memoryModal').classList.remove('hidden');
    document.getElementById('memoryModal').classList.add('flex');
    document.getElementById('memoryLoading').classList.remove('hidden');
    document.getElementById('memoryEditorWrap').classList.add('hidden');
    document.getElementById('memoryError').classList.add('hidden');

    try {
        const [resp, CodeJar] = await Promise.all([
            fetch(`/api/memory/${encodeURIComponent(appName)}`),
            getCodeJar()
        ]);
        if (!resp.ok) throw new Error(await resp.text());
        const data = await resp.json();

        const editorEl = document.getElementById('memoryEditor');
        editorEl.textContent = data.content || '';

        memoryJar = CodeJar(editorEl, (el) => {}, { tab: '  ' });

        document.getElementById('memoryLoading').classList.add('hidden');
        document.getElementById('memoryEditorWrap').classList.remove('hidden');
    } catch (error) {
        document.getElementById('memoryLoading').classList.add('hidden');
        document.getElementById('memoryError').textContent = error.message;
        document.getElementById('memoryError').classList.remove('hidden');
    }
}

function hideMemoryModal() {
    if (memoryJar) {
        memoryJar.destroy();
        memoryJar = null;
    }
    document.getElementById('memoryModal').classList.add('hidden');
    document.getElementById('memoryModal').classList.remove('flex');
}

async function saveMemory() {
    const content = memoryJar ? memoryJar.toString() : document.getElementById('memoryEditor').textContent;

    try {
        const resp = await fetch(`/api/memory/${encodeURIComponent(appName)}`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ content })
        });
        if (!resp.ok) throw new Error(await resp.text());
        hideMemoryModal();
    } catch (error) {
        document.getElementById('memoryError').textContent = error.message;
        document.getElementById('memoryError').classList.remove('hidden');
    }
}


// Files viewer (read-only) functions
let filesCurrentContent = '';
let filesCollapsed = new Set();
let filesEntries = [];
// Bumped whenever the content pane changes hands; a response whose
// number is no longer current is stale and must not be shown.
let filesOpenSeq = 0;

function showFilesModal() {
    document.getElementById('filesAppName').textContent = appName;
    document.getElementById('filesModal').classList.remove('hidden');
    document.getElementById('filesModal').classList.add('flex');
    resetFileContentPane();
    loadFileTree();
}

function hideFilesModal() {
    document.getElementById('filesModal').classList.add('hidden');
    document.getElementById('filesModal').classList.remove('flex');
    filesCurrentContent = '';
}

function resetFileContentPane() {
    document.getElementById('filesContent').textContent = '';
    document.getElementById('filesCurrentPath').textContent = 'Select a file';
    delete document.getElementById('filesCurrentPath').dataset.path;
    document.getElementById('filesCopyBtn').classList.add('hidden');
    filesCurrentContent = '';
    filesOpenSeq++;
}

async function loadFileTree() {
    // With a file open, keep the body visible: hiding it would lose the
    // scroll position of the content pane.
    if (!document.getElementById('filesCurrentPath').dataset.path) {
        document.getElementById('filesLoading').classList.remove('hidden');
        document.getElementById('filesBody').classList.add('hidden');
    }
    document.getElementById('filesError').classList.add('hidden');

    try {
        const resp = await fetch(`/api/files/${encodeURIComponent(appName)}`, { cache: 'no-store' });
        if (!resp.ok) throw new Error(await resp.text());
        const data = await resp.json();

        filesEntries = data.files || [];
        // Drop state that points at paths the refresh no longer lists, so a
        // moved or renamed file is not shown under its old name.
        const livePaths = new Set(filesEntries.map(e => e.path));
        for (const p of Array.from(filesCollapsed)) if (!livePaths.has(p)) filesCollapsed.delete(p);
        document.getElementById('filesTruncated').classList.toggle('hidden', !data.truncated);
        renderFileTree();

        // Re-sync the open file: reload it if it still exists, clear it if
        // it was moved or deleted.
        const shownPath = document.getElementById('filesCurrentPath').dataset.path;
        if (shownPath) {
            if (livePaths.has(shownPath)) openFile(shownPath, { refresh: true });
            else resetFileContentPane();
        }

        document.getElementById('filesLoading').classList.add('hidden');
        document.getElementById('filesBody').classList.remove('hidden');
    } catch (error) {
        document.getElementById('filesLoading').classList.add('hidden');
        document.getElementById('filesBody').classList.add('hidden');
        document.getElementById('filesError').textContent = error.message;
        document.getElementById('filesError').classList.remove('hidden');
    }
}

// Build the tree from the flat list. Directories below the root start
// collapsed so a deep project stays readable.
function renderFileTree() {
    const tree = document.getElementById('filesTree');
    tree.textContent = '';

    for (const entry of filesEntries) {
        const parts = entry.path.split('/');
        const depth = parts.length - 1;

        // Hide anything inside a collapsed ancestor.
        let hidden = false;
        for (let i = 1; i <= depth; i++) {
            if (filesCollapsed.has(parts.slice(0, i).join('/'))) { hidden = true; break; }
        }
        if (hidden) continue;

        // A button, so the tree works from the keyboard.
        const row = document.createElement('button');
        row.type = 'button';
        row.className = 'nu-tree-item cursor-pointer truncate';
        row.style.paddingLeft = (depth * 12 + 8) + 'px';
        row.textContent = (entry.dir ? (filesCollapsed.has(entry.path) ? '▸ ' : '▾ ') : '') + parts[parts.length - 1];
        row.title = entry.path;

        if (entry.dir) {
            row.dataset.dir = entry.path;
            row.setAttribute('aria-expanded', String(!filesCollapsed.has(entry.path)));
            row.onclick = () => {
                if (filesCollapsed.has(entry.path)) filesCollapsed.delete(entry.path);
                else filesCollapsed.add(entry.path);
                renderFileTree();
                // The rows are new: keep the focus on the same directory.
                Array.from(tree.children).find(r => r.dataset.dir === entry.path)?.focus();
            };
        } else {
            row.dataset.path = entry.path;
            row.onclick = () => openFile(entry.path);
        }
        tree.appendChild(row);
    }
}

// With refresh, the current content stays on screen, at the same scroll
// position, until the new content arrives.
async function openFile(path, { refresh = false } = {}) {
    const seq = ++filesOpenSeq;
    const copyBtn = document.getElementById('filesCopyBtn');
    const pathEl = document.getElementById('filesCurrentPath');
    const contentEl = document.getElementById('filesContent');
    pathEl.textContent = path;
    pathEl.dataset.path = path;
    const showMessage = (text) => {
        contentEl.textContent = text;
        copyBtn.classList.add('hidden');
        filesCurrentContent = '';
    };
    if (!refresh) showMessage('Loading...');

    // Highlight the selected row.
    for (const row of document.querySelectorAll('#filesTree [data-path]')) {
        row.classList.toggle('nu-tree-item-active', row.dataset.path === path);
    }

    try {
        const resp = await fetch(`/api/files/${encodeURIComponent(appName)}?path=${encodeURIComponent(path)}`, { cache: 'no-store' });
        if (!resp.ok) throw new Error(await resp.text());
        const data = await resp.json();
        // Another file, or a newer load of this one, was started meanwhile.
        if (seq !== filesOpenSeq) return;

        if (data.binary) {
            showMessage('Binary file — not shown.');
            return;
        }

        // Content is always inserted as text, never as HTML. These files
        // are written by the assistant, and this page shares an origin
        // with the config and publish APIs, so rendering them as markup
        // would be an XSS vector. Markdown is shown as its source.
        filesCurrentContent = data.content || '';
        const top = refresh ? contentEl.scrollTop : 0;
        contentEl.textContent = filesCurrentContent;
        contentEl.scrollTop = top;
        copyBtn.classList.remove('hidden');
    } catch (error) {
        if (seq !== filesOpenSeq) return;
        showMessage(error.message);
    }
}

async function copyFileContent() {
    if (!await copyTextToClipboard(filesCurrentContent)) {
        document.getElementById('filesError').textContent =
            'Could not copy to the clipboard.';
        document.getElementById('filesError').classList.remove('hidden');
        return;
    }
    const btn = document.getElementById('filesCopyBtn');
    const original = btn.textContent;
    btn.textContent = 'Copied';
    setTimeout(() => { btn.textContent = original; }, 1200);
}

document.getElementById('filesModal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('filesModal')) hideFilesModal();
});

// Redeploy functions
window.addEventListener('message', (e) => {
    // Only the status pages this page writes into the preview frame. They
    // share its origin; the application shown in the same frame does not.
    if (e.source !== document.getElementById('rightFrame').contentWindow ||
        e.origin !== window.location.origin) return;
    if (e.data === 'redeploy-ok') reloadRightIframe();
    // Sent by the stopped-preview placeholder rendered after a Clean.
    if (e.data === 'redeploy-now') redeploy();
});

function reloadRightIframe() {
    if (!rightURL) return;
    const route = routeCookie();
    const queryStr = getCookie('QUERY') || '';
    const q = queryStr ? '?' + queryStr + '&_t=' + Date.now() : '?_t=' + Date.now();
    const rf = document.getElementById('rightFrame');
    // Redeploy and Clean park a status page in srcdoc, which takes
    // precedence over src — without clearing it first the assignment
    // below is silently ignored and the stale panel stays on screen.
    rf.removeAttribute('srcdoc');
    rf.src = rightURL + route + q + '#' + route;
}

// Toolbar Reload button: plain click reloads the preview iframe only,
// Shift+click upgrades to a full redeploy. The Utils menu exposes both
// actions as separate entries so the modifier is never the only path.
function reloadOrRedeploy(e) {
    if (e && e.shiftKey) redeploy(); else reloadRightIframe();
}

// While Shift is held, the toolbar button previews the action it will
// actually run. The min-width on the button keeps the toolbar stable
// across the label swap.
const RELOAD_ICON = 'M4 4v5h5M20 20v-5h-5M19.418 9A7.999 7.999 0 006.01 5.99L4 8m0 8l2.01 2.01A7.999 7.999 0 0019.418 15';
const REDEPLOY_ICON = 'M15.59 14.37a6 6 0 01-5.84 7.38v-4.8m5.84-2.58a14.98 14.98 0 006.16-12.12A14.98 14.98 0 009.631 8.41m5.96 5.96a14.926 14.926 0 01-5.841 2.58m-.119-8.54a6 6 0 00-7.381 5.84h4.8m2.581-5.84a14.927 14.927 0 00-2.58 5.84m2.699 2.7c-.103.021-.207.041-.311.06a15.09 15.09 0 01-2.448-2.448 14.9 14.9 0 01.06-.312m-2.24 2.39a4.493 4.493 0 00-6.463 0 4.493 4.493 0 006.463 0zm8.1-2.093a4.493 4.493 0 00-.052-6.32 4.493 4.493 0 00-6.32-.052';

function setShiftPreview(down) {
    const label = document.getElementById('reloadBtnLabel');
    const icon = document.getElementById('reloadBtnIcon');
    if (!label || !icon) return;
    label.textContent = down ? 'Redeploy' : 'Reload';
    icon.firstElementChild.setAttribute('d', down ? REDEPLOY_ICON : RELOAD_ICON);
}

window.addEventListener('keydown', (e) => { if (e.key === 'Shift') setShiftPreview(true); });
window.addEventListener('keyup', (e) => { if (e.key === 'Shift') setShiftPreview(false); });
// Reset on blur, otherwise the preview sticks when the user alt-tabs
// away with Shift held and the keyup never arrives.
window.addEventListener('blur', () => setShiftPreview(false));

// Both entry points to a long-running workbench operation are disabled
// together, so neither control can start a second run mid-flight.
function setBusy(busy) {
    for (const id of ['utilsBtn', 'reloadBtn']) {
        const el = document.getElementById(id);
        if (el) el.disabled = busy;
    }
}

// Escapes text for HTML content and double- or single-quoted attributes.
function escapeStatusHTML(value) {
    return String(value == null ? '' : value)
        .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

// The status page Redeploy and Clean write into the preview frame. It
// loads the UI stylesheets (srcdoc resolves relative URLs against this
// page), so it uses the same colour tokens and buttons as the rest of the
// UI. While a run streams, #msg is updated in place.
// tone: 'busy' (spinner), 'ok' or 'error'. actionHTML is trusted markup
// built by the caller; every other value is escaped here.
function statusPage({ tone = 'busy', title = '', note = '', output = '', actionHTML = '' }) {
    const titleClass = tone === 'ok' ? 'status-title status-ok'
        : tone === 'error' ? 'status-title status-error' : 'status-msg';
    return `<!DOCTYPE html><html><head><meta charset="UTF-8">
<link rel="stylesheet" href="tailwind.css"><link rel="stylesheet" href="trustant-ui.css">
<style>
body{display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0}
.status-box{text-align:center;max-width:700px;width:100%;padding:20px;box-sizing:border-box}
.status-spinner{width:40px;height:40px;margin:0 auto 16px;border:4px solid var(--nu-rule);border-top-color:var(--nu-brand);border-radius:50%;animation:status-spin 1s linear infinite}
@keyframes status-spin{to{transform:rotate(360deg)}}
@media (prefers-reduced-motion:reduce){.status-spinner{animation-duration:3s}}
.status-msg{font-size:1.1rem;margin:0 0 16px;color:var(--nu-ink)}
.status-title{font-size:1.2rem;font-weight:600;margin:0 0 16px}
.status-ok{color:var(--nu-success)}
.status-error{color:var(--nu-danger);white-space:pre-wrap;overflow-wrap:anywhere}
.status-note{color:var(--nu-muted);margin:0 0 12px}
.status-output{text-align:left;padding:12px;overflow:auto;font-size:.85rem;max-height:300px;margin:0 0 16px;white-space:pre-wrap}
</style></head><body><div class="status-box">
${tone === 'busy' ? '<div class="status-spinner" aria-hidden="true"></div>' : ''}
<p id="msg" class="${titleClass}" role="status">${escapeStatusHTML(title)}</p>
${output ? `<pre class="nu-code nu-output status-output">${escapeStatusHTML(output)}</pre>` : ''}
${note ? `<p class="status-note">${escapeStatusHTML(note)}</p>` : ''}
${actionHTML}
</div></body></html>`;
}

async function redeploy() {
    setBusy(true);

    // Replace right iframe content with a status page
    const rf = document.getElementById('rightFrame');
    rf.srcdoc = statusPage({ title: 'Redeploying...' });

    // WHY: fetch, not EventSource. With local authentication on,
    // /api/redeploy needs the X-Trustant-CSRF header, which
    // trustant-auth.js adds to fetch but EventSource cannot send; the
    // server then refuses the request before it runs and the status page
    // would spin forever. A refusal must be shown, never left silent.
    const showError = (message) => {
        setBusy(false);
        // A new page, not a change to the current one: an answer that comes
        // before that page has loaded would be lost, and it would keep spinning.
        rf.srcdoc = statusPage({ tone: 'error', title: message });
    };

    const showDone = (data) => {
        setBusy(false);
        const route = routeCookie();
        const queryStr = getCookie('QUERY') || '';
        const q = queryStr ? '?' + queryStr + '&_t=' + Date.now() : '?_t=' + Date.now();
        const iframeUrl = rightURL + route + q + '#' + route;
        // ROUTE and QUERY are cookies a sibling app host can also set:
        // the URL is escaped, or a quote would break out of the attribute
        // in a page that runs with this page's origin.
        rf.srcdoc = statusPage({
            tone: 'ok',
            title: 'Redeploy complete',
            output: data || 'No actions found',
            actionHTML: `<a href="${escapeStatusHTML(iframeUrl)}" target="_self" class="nu-btn nu-btn-primary">OK</a>`
        });
    };

    let finished = false;
    const handleEvent = (event, data) => {
        if (event === 'status') {
            try { rf.contentDocument.getElementById('msg').textContent = data; } catch(ex) {}
        } else if (event === 'error') {
            finished = true;
            showError(data || 'Redeploy failed');
        } else if (event === 'done') {
            finished = true;
            showDone(data);
        }
    };

    try {
        const response = await fetch('/api/redeploy?name=' + encodeURIComponent(appName), {
            headers: { 'Accept': 'text/event-stream' }
        });
        if (!response.ok) {
            let detail = '';
            try { detail = (await response.text()).trim(); } catch(ex) {}
            showError('Redeploy refused (HTTP ' + response.status + ')' + (detail ? ': ' + detail : ''));
            return;
        }
        const reader = response.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';
        const flush = (block) => {
            let event = 'message';
            const data = [];
            for (const line of block.split(/\r?\n/)) {
                if (line.startsWith('event:')) event = line.slice(6).trim();
                else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
            }
            if (event !== 'message' || data.length) handleEvent(event, data.join('\n'));
        };
        for (;;) {
            const { value, done } = await reader.read();
            if (value) buffer += decoder.decode(value, { stream: !done });
            let sep;
            while ((sep = buffer.search(/\r?\n\r?\n/)) >= 0) {
                const block = buffer.slice(0, sep);
                buffer = buffer.slice(sep).replace(/^\r?\n\r?\n/, '');
                flush(block);
            }
            if (done) break;
        }
        if (buffer.trim()) flush(buffer);
        if (!finished) showError('Redeploy ended without a result. Check the server log.');
    } catch(e) {
        showError('Redeploy failed: ' + (e && e.message ? e.message : e));
    }
}

// Clean: runs `ops ide clean` only. It stops the devel watcher and removes
// local build artifacts, so the preview stays down until a redeploy — a
// plain Reload cannot bring it back.
async function cleanWorkbench() {
    setBusy(true);

    const rf = document.getElementById('rightFrame');
    rf.srcdoc = statusPage({ title: 'Cleaning...' });

    try {
        const response = await fetch('/api/clean', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name: appName })
        });
        const data = await response.json().catch(() => ({}));
        const ok = response.ok;
        const title = ok ? (data.message || 'Clean complete') : (data.error || 'Clean failed');
        // Clean stops the dev server, so only a redeploy brings the
        // preview back — offer it inline instead of naming a menu path.
        rf.srcdoc = statusPage({
            tone: ok ? 'ok' : 'error',
            title,
            output: data.output || '',
            note: ok ? 'The preview is stopped. Redeploy to bring it back.' : '',
            actionHTML: ok
                ? `<button onclick="parent.postMessage('redeploy-now','*')" class="nu-btn nu-btn-primary">Redeploy</button>`
                : ''
        });
    } catch (error) {
        rf.srcdoc = statusPage({ tone: 'error', title: error.message });
    } finally {
        setBusy(false);
    }
}

// Credits & Top-up
// The JSON endpoints are reached via the local backend proxies
// (/api/credits, /api/topup) which forward to $AIP_BASE_URL server-side.
// The frontend only needs cfg.register_url to build the top-up iframe URL
// ($AIP_REGISTER_URL/top-up); it does not look at cfg.base_url.
let topupURL = '';
let creditsInterval = null;

function initCredits(registerURL) {
    const trimmed = (registerURL || '').replace(/\/+$/, '');
    topupURL = trimmed ? trimmed + '/top-up' : '';

    document.getElementById('creditsBox').classList.remove('hidden');
    document.getElementById('creditsBox').classList.add('flex');

    refreshCredits();
    creditsInterval = setInterval(refreshCredits, 60000);
}

function stopCreditsInterval() {
    if (creditsInterval) {
        clearInterval(creditsInterval);
        creditsInterval = null;
    }
}

async function refreshCredits() {
    const valueEl = document.getElementById('creditsValue');
    const boxEl = document.getElementById('creditsBox');
    const topupBtn = document.getElementById('topupBtn');
    try {
        const resp = await fetch('/api/credits');
        if (!resp.ok) {
            const text = await resp.text();
            valueEl.textContent = 'Error';
            boxEl.title = text || ('HTTP ' + resp.status);
            return;
        }
        const data = await resp.json();
        boxEl.title = '';
        if (data.credits === null || data.credits === undefined) {
            // Server-side gate disabled: unlimited; hide top-up button.
            valueEl.textContent = '∞';
            topupBtn.classList.add('hidden');
            topupBtn.classList.remove('flex');
        } else {
            valueEl.textContent = String(data.credits);
            topupBtn.classList.remove('hidden');
            topupBtn.classList.add('flex');
        }
    } catch (e) {
        valueEl.textContent = 'Error';
        boxEl.title = e.message || 'fetch failed';
    }
}

function showTopupOverlay() {
    if (!topupURL) {
        showPageNotice('Top-up unavailable: register URL not configured.', 'warning');
        return;
    }
    document.getElementById('topupIframe').src = topupURL;
    const overlay = document.getElementById('topupOverlay');
    overlay.classList.remove('hidden');
    overlay.classList.add('flex');
}

function hideTopupOverlay() {
    const overlay = document.getElementById('topupOverlay');
    // Escape comes here whatever is open: ask for the credits only after a top-up.
    if (overlay.classList.contains('hidden')) return;
    overlay.classList.add('hidden');
    overlay.classList.remove('flex');
    document.getElementById('topupIframe').src = 'about:blank';
    refreshCredits();
}

function cancelTopup() {
    hideTopupOverlay();
}

// Back-compat shims: the Top-up toolbar button and the global Escape
// handler still reference the old modal names.
function showTopupModal() { showTopupOverlay(); }
function hideTopupModal() { hideTopupOverlay(); }

// Listen for completion messages posted by the top-up iframe. When the
// iframe signals done, close the overlay — all top-up UI happens
// inside the iframe, so there is nothing else for the user to do here.
window.addEventListener('message', (event) => {
    const overlay = document.getElementById('topupOverlay');
    if (overlay.classList.contains('hidden')) return;
    if (event.source !== document.getElementById('topupIframe').contentWindow) return;
    const data = event.data;
    if (data && typeof data === 'object' && (data.topup === 'done' || data.credits !== undefined)) {
        hideTopupOverlay();
    }
});

// Check version and expiry
(async function() {
    // Guard: no provider configured -> send user to provider selection
    let cfg = null;
    try {
        const cfgResp = await fetch('/api/configuration');
        cfg = await cfgResp.json();
        if (!cfg || !cfg.provider) {
            window.location.href = 'index.html';
            return;
        }
    } catch (e) {
        window.location.href = 'index.html';
        return;
    }

    if (cfg.provider === 'trustant') {
        initCredits(cfg.register_url);
    }

})();
