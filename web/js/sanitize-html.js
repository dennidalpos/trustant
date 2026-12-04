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

// Allowlist sanitizer for rendered markdown (spec/7-skills.md).
//
// The text comes from application repositories and from the assistant, and the
// pages showing it share an origin with the configuration and publish APIs.
// The HTML is parsed in an inert document, where nothing loads or runs, and a
// new tree is built from the allowed parts only. Nothing is copied by default:
// an element, attribute or link scheme missing from these lists is dropped.
(function (global) {
    'use strict';

    const HTML_NS = 'http://www.w3.org/1999/xhtml';

    // Element -> attributes copied as they are. `href` is checked separately.
    const ALLOWED = {
        a: ['title'], b: [], blockquote: [], br: [], code: [], del: [], em: [],
        h1: [], h2: [], h3: [], h4: [], h5: [], h6: [], hr: [], i: [], kbd: [],
        li: [], ol: ['start'], p: [], pre: [], s: [], strong: [], sub: [], sup: [],
        table: [], tbody: [], td: ['align'], th: ['align'], thead: [], tr: [], ul: []
    };

    // Dropped with everything inside. Any other unknown element loses only its
    // tag: prose such as "git checkout <branch> first" keeps its text.
    const DROP_CONTENT = new Set([
        'script', 'style', 'template', 'noscript', 'iframe', 'frame', 'frameset',
        'object', 'embed', 'form', 'select', 'textarea', 'title', 'audio', 'video'
    ]);

    const SAFE_PROTOCOLS = new Set(['http:', 'https:', 'mailto:']);

    // The URL parser decides, with the rules the browser applies on a click, so
    // "java\nscript:" and similar spellings are seen as what they are.
    function isSafeHref(href) {
        if (typeof href !== 'string') return false;
        try {
            return SAFE_PROTOCOLS.has(new URL(href, 'https://relative.invalid/').protocol);
        } catch (e) {
            return false;
        }
    }

    function copyChildren(from, to, doc) {
        for (const node of Array.from(from.childNodes)) {
            if (node.nodeType === 3) {
                to.appendChild(doc.createTextNode(node.nodeValue));
                continue;
            }
            // Comments, and svg or math content, whose parsing rules differ.
            if (node.nodeType !== 1 || node.namespaceURI !== HTML_NS) continue;
            const name = node.localName;
            if (DROP_CONTENT.has(name)) continue;
            // Task lists and images are shown as text: a remote image would also
            // tell its host who is reading.
            if (name === 'input') {
                if (node.getAttribute('type') === 'checkbox') {
                    to.appendChild(doc.createTextNode(node.hasAttribute('checked') ? '\u2611 ' : '\u2610 '));
                }
                continue;
            }
            if (name === 'img') {
                to.appendChild(doc.createTextNode(node.getAttribute('alt') || ''));
                continue;
            }
            if (!Object.prototype.hasOwnProperty.call(ALLOWED, name)) {
                copyChildren(node, to, doc);
                continue;
            }
            const clean = doc.createElement(name);
            for (const attribute of ALLOWED[name]) {
                if (node.hasAttribute(attribute)) clean.setAttribute(attribute, node.getAttribute(attribute));
            }
            const href = name === 'a' ? node.getAttribute('href') : null;
            if (href !== null && isSafeHref(href)) {
                clean.setAttribute('href', href);
                if (!href.startsWith('#')) {
                    clean.setAttribute('target', '_blank');
                    clean.setAttribute('rel', 'noopener noreferrer');
                }
            }
            copyChildren(node, clean, doc);
            to.appendChild(clean);
        }
    }

    // Returns a DocumentFragment, not a string: serializing and parsing again
    // could read the markup differently the second time.
    function sanitizeHtml(html) {
        const parsed = new DOMParser().parseFromString(String(html), 'text/html');
        const fragment = document.createDocumentFragment();
        copyChildren(parsed.body, fragment, document);
        return fragment;
    }

    global.TrustantSanitize = { sanitizeHtml, isSafeHref };
})(window);
