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

// Page notice: the outcome or warning of an action, shown as a dismissible
// line in the page instead of alert(). A native dialog holds the page until
// someone answers it and blocks automated browsers (#231, #232, #235).
//
// showPageNotice(message, kind) uses the page's own #pageNotice when it has
// one (the application list places it in the flow); otherwise it creates a
// banner fixed at the top of the viewport, above any open modal. An in-flow
// notice shown while a modal is open floats too, or the scrim would hide it. kind is
// 'success', 'info', 'warning' or 'error' (default 'success'). The message is
// text, never HTML. A new notice replaces the previous one.
//
// showPageNoticeAfterNavigation(message, kind) keeps the notice for the next
// page of this tab, which shows it once on load: for an outcome reported just
// before window.location changes.
(function () {
    const KINDS = ['success', 'info', 'warning', 'error'];
    const CARRY_KEY = 'trustant.pageNotice';

    function noticeBox() {
        let box = document.getElementById('pageNotice');
        if (box) {
            if (!box.dataset.placement) box.dataset.placement = 'inflow';
            return box;
        }
        box = document.createElement('div');
        box.id = 'pageNotice';
        box.dataset.placement = 'floating';
        box.className = 'hidden nu-feedback nu-page-notice-floating items-start gap-3 px-4 py-2 text-sm';
        const text = document.createElement('p');
        text.id = 'pageNoticeText';
        text.className = 'flex-1 whitespace-pre-wrap';
        const close = document.createElement('button');
        close.id = 'pageNoticeClose';
        close.type = 'button';
        close.title = 'Dismiss this message';
        close.setAttribute('aria-label', 'Dismiss message');
        close.className = 'nu-btn nu-btn-secondary shrink-0';
        close.textContent = 'Dismiss';
        close.addEventListener('click', hidePageNotice);
        box.append(text, close);
        document.body.appendChild(box);
        return box;
    }

    function showPageNotice(message, kind) {
        const box = noticeBox();
        const level = KINDS.includes(kind) ? kind : 'success';
        // An error or warning interrupts a screen reader; an outcome waits.
        box.setAttribute('role', level === 'error' || level === 'warning' ? 'alert' : 'status');
        box.setAttribute('aria-live', level === 'error' || level === 'warning' ? 'assertive' : 'polite');
        const modalOpen = !!document.querySelector('.nu-modal-scrim:not(.hidden)');
        box.classList.toggle('nu-page-notice-floating', box.dataset.placement === 'floating' || modalOpen);
        box.classList.remove(...KINDS.map((k) => 'nu-feedback-' + k));
        box.classList.add('nu-feedback-' + level);
        document.getElementById('pageNoticeText').textContent = String(message == null ? '' : message);
        box.classList.remove('hidden');
        box.classList.add('flex');
    }

    function hidePageNotice() {
        const box = document.getElementById('pageNotice');
        if (!box) return;
        box.classList.add('hidden');
        box.classList.remove('flex');
    }

    function showPageNoticeAfterNavigation(message, kind) {
        try {
            sessionStorage.setItem(CARRY_KEY, JSON.stringify({ message: String(message), kind }));
        } catch (_) {
            // Storage unavailable: the next page simply shows nothing.
        }
    }

    function showCarriedNotice() {
        let carried = null;
        try {
            carried = JSON.parse(sessionStorage.getItem(CARRY_KEY) || 'null');
            sessionStorage.removeItem(CARRY_KEY);
        } catch (_) {
            carried = null;
        }
        if (carried && typeof carried.message === 'string' && carried.message) {
            showPageNotice(carried.message, carried.kind);
        }
    }

    window.showPageNotice = showPageNotice;
    window.hidePageNotice = hidePageNotice;
    window.showPageNoticeAfterNavigation = showPageNoticeAfterNavigation;

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', showCarriedNotice);
    } else {
        showCarriedNotice();
    }
})();
