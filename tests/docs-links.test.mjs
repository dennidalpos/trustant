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


/**
 * Relative links and #anchors in the documentation, and the repository paths
 * named in docs/maintaining.md, must point at something that exists. External
 * URLs are not checked: no network. A file counts when Git lists it (tracked,
 * or new and not ignored) under exactly that name, so that a link to a local
 * ignored file or with the wrong case fails here as it would on GitHub.
 *
 * Run with:  node --test tests/docs-links.test.mjs
 */

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { posix } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const PATHS_PAGE = 'docs/maintaining.md';

// ---- the files of the repository

const listings = new Map();
const entries = (dir) => {
    if (!listings.has(dir)) {
        const path = root + dir;
        listings.set(dir, new Set(existsSync(path) ? readdirSync(path) : []));
    }
    return listings.get(dir);
};
// existsSync ignores case on Windows and macOS; a directory listing does not.
const onDisk = (path) => path.split('/').every((name, i, all) => entries(all.slice(0, i).join('/')).has(name));

const files = new Set(
    execFileSync('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard'],
        { cwd: root, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 })
        .split('\0').filter((path) => path && onDisk(path)),
);
const folders = new Set(['.']);
for (const file of files) {
    for (let dir = posix.dirname(file); !folders.has(dir); dir = posix.dirname(dir)) folders.add(dir);
}
const exists = (path) => files.has(path) || folders.has(path);

const documents = [...files].filter((path) =>
    /^(docs|spec)\/.*\.md$/i.test(path) || /^(README|CONTRIBUTING|AGENTS|CHANGELOG)\.md$/.test(path)).sort();

// ---- Markdown

const blank = (value) => value.replace(/[^\n]/g, ' ');

/** The text with the lines of fenced code blocks emptied; line numbers stay. */
function withoutFences(source) {
    let fence = null;
    return source.split(/\r?\n/).map((line) => {
        const content = line.replace(/^(\s*>)+ ?/, '');
        if (fence) {
            const close = content.match(/^\s*(`{3,}|~{3,})\s*$/);
            if (close && close[1].startsWith(fence)) fence = null;
            return '';
        }
        const open = content.match(/^\s*(?:(?:[-*+]|\d+[.)])\s+)?(`{3,}(?=[^`]*$)|~{3,})/);
        if (!open) return line;
        fence = open[1];
        return '';
    }).join('\n');
}

// A code span cannot reach past the block it starts in.
const BLOCK_END = /\n(?=[ \t]*(?:\n|$|#{1,6}\s|\||[-*+]\s|\d+[.)]\s))/g;

/**
 * Splits off code spans and HTML comments: `text` is the source with both
 * blanked, `spans` the content of every code span with its offset.
 */
function scan(source) {
    const spans = [];
    const parts = [];
    let done = 0;
    const token = /\\[\s\S]|<!--|`+/g;
    for (let match; (match = token.exec(source));) {
        const [found] = match;
        if (found[0] === '\\') continue;
        let end;
        if (found === '<!--') {
            const close = source.indexOf('-->', token.lastIndex);
            if (close < 0) continue;
            end = close + 3;
        } else {
            BLOCK_END.lastIndex = token.lastIndex;
            const limit = BLOCK_END.exec(source)?.index ?? source.length;
            const closing = new RegExp('(?<!`)' + found + '(?!`)', 'g');
            closing.lastIndex = token.lastIndex;
            const close = closing.exec(source);
            if (!close || close.index >= limit) continue;
            spans.push({ index: match.index, content: source.slice(token.lastIndex, close.index) });
            end = closing.lastIndex;
        }
        parts.push(source.slice(done, match.index), blank(source.slice(match.index, end)));
        done = token.lastIndex = end;
    }
    parts.push(source.slice(done));
    return { text: parts.join(''), spans };
}

const lineOf = (text, index) => text.slice(0, index).split('\n').length;

/** Destinations of inline links and images, reference definitions, href and src. */
function linksIn(text) {
    const links = [];
    const add = (index, target) => links.push({ line: lineOf(text, index), target });
    const inline = /\]\(\s*(?:<([^<>\n]*)>|((?:\\.|[^\s()\\]|\((?:\\.|[^\s()\\])*\))*))(?=\s*(?:"[^"]*"|'[^']*'|\([^()]*\))?\s*\))/g;
    for (const match of text.matchAll(inline)) add(match.index, match[1] ?? match[2]);
    const definition = /^ {0,3}\[(?!\^)[^\]\n]+\]:[ \t]*\n?[ \t]*(?:<([^<>\n]*)>|(\S+))/gm;
    for (const match of text.matchAll(definition)) add(match.index, match[1] ?? match[2]);
    for (const tag of text.matchAll(/<(?:a|img|source)\s[^<>]*>/gi)) {
        for (const match of tag[0].matchAll(/\s(?:href|src)\s*=\s*(?:"([^"]*)"|'([^']*)')/gi)) {
            add(tag.index, match[1] ?? match[2]);
        }
    }
    return links;
}

/** The anchor GitHub gives to a heading with this Markdown, before numbering. */
function slug(markdown) {
    const code = [];
    return markdown
        .replace(/(`+)(.+?)\1/g, (_, ticks, content) => `\0${code.push(content) - 1}\0`)
        .replace(/!\[[^\]]*\](\([^)]*\)|\[[^\]]*\])/g, '')
        .replace(/\[([^\]]*)\](\([^)]*\)|\[[^\]]*\])/g, '$1')
        .replace(/<\/?[a-zA-Z][^<>]*>|<!--.*?-->/g, '')
        .replace(/(?<![\p{L}\p{N}])(_{1,3})(?=\S)(.+?)(?<=\S)\1(?![\p{L}\p{N}])/gu, '$2')
        .replace(/&(amp|lt|gt|quot);/g, (_, name) => ({ amp: '&', lt: '<', gt: '>', quot: '"' })[name])
        .replace(/\0(\d+)\0/g, (_, i) => code[i])
        .trim()
        .toLowerCase()
        .replace(/[^\p{L}\p{M}\p{N}\p{Pc} -]/gu, '')
        .replace(/ /g, '-');
}

/** Every #anchor a Markdown file offers: its headings and explicit ids. */
function anchorsIn(source) {
    const unfenced = withoutFences(source);
    const anchors = new Set();
    const used = new Map();
    const heading = (markdown) => {
        const base = slug(markdown);
        let name = base;
        while (used.has(name)) {
            used.set(base, used.get(base) + 1);
            name = `${base}-${used.get(base)}`;
        }
        used.set(name, 0);
        anchors.add(name);
    };
    let paragraph = [];
    for (const raw of unfenced.replace(/<!--[\s\S]*?-->(?![^\n`]*`)/g, blank).split('\n')) {
        const line = raw.replace(/^( {0,3}>)+ ?/, '');
        const atx = line.match(/^ {0,3}#{1,6}(?:[ \t]+(.*?))?[ \t]*$/);
        if (atx) {
            heading((atx[1] ?? '').replace(/(^|[ \t])#+$/, ''));
            paragraph = [];
        } else if (paragraph.length && /^ {0,3}(=+|-+)[ \t]*$/.test(line)) {
            heading(paragraph.join(' '));
            paragraph = [];
        } else if (!line.trim() || /^\s*([-*+]\s|\d+[.)]\s|\||<)/.test(line)) {
            paragraph = [];
        } else {
            paragraph.push(line.trim());
        }
    }
    for (const tag of scan(unfenced).text.matchAll(/<[a-zA-Z][^<>]*>/g)) {
        for (const match of tag[0].matchAll(/\s(?:id|name)\s*=\s*["']([^"']+)["']/g)) anchors.add(match[1]);
    }
    return anchors;
}

// ---- checking

const read = (path) => readFileSync(root + path, 'utf8').replace(/^\uFEFF/, '');
const anchorCache = new Map();
const anchorsOf = (path) => {
    if (!anchorCache.has(path)) anchorCache.set(path, anchorsIn(read(path)));
    return anchorCache.get(path);
};

const decode = (value) => {
    try {
        return decodeURIComponent(value);
    } catch {
        return value;
    }
};

/** Why a link written in `from` is broken, or null. */
function problemWith(from, target) {
    const hash = target.indexOf('#');
    const written = decode((hash < 0 ? target : target.slice(0, hash)).replace(/\?.*$/, ''));
    const anchor = hash < 0 ? '' : decode(target.slice(hash + 1));
    let path = from;
    if (written) {
        path = posix.join(written.startsWith('/') ? '.' : posix.dirname(from), written).replace(/(.)\/$/, '$1');
        if (!exists(path)) return 'no such file in the repository';
        if (written.endsWith('/') && !folders.has(path)) return 'not a folder';
    }
    if (!anchor) return null;
    if (folders.has(path)) path = posix.join(path, 'README.md');
    if (/\.md$/i.test(path)) {
        if (!files.has(path)) return 'no README.md to hold the anchor';
        return anchorsOf(path).has(anchor) ? null : `no heading or id "#${anchor}" in ${path}`;
    }
    return null; // #L10 and other fragments of files that have no headings
}

/** The words of a code span that name a file or folder of the repository. */
function pathsIn(span) {
    const paths = [];
    for (const word of span.match(/(?:<[^<>]*>|[^\s<>'"])+/g) ?? []) {
        const pattern = word.replace(/<[^<>]*>/g, '*').replace(/^\.\//, '');
        if (!/^[\w.*-][\w./*-]*$/.test(pattern) || pattern.startsWith('-') || /^[.*]+\/?$/.test(pattern)) continue;
        if (pattern.includes('/') || /\.(go|m?js|ts|html|css|md|json|ya?ml|sh|ps1|py|txt|toml|dist)$/.test(pattern)) {
            paths.push({ written: word, pattern });
        }
    }
    return paths;
}

/** Whether a path, possibly with * in it, names at least one file or folder. */
function matches(pattern) {
    const wantsFolder = pattern.endsWith('/');
    const path = pattern.replace(/\/$/, '');
    const candidates = wantsFolder ? [...folders] : [...files, ...folders];
    const expression = new RegExp('^' + path.replace(/[.]/g, '\\.').replace(/\*+/g, '[^/]*') + '$');
    return candidates.some((candidate) => expression.test(candidate));
}

test('heading anchors are those of GitHub', () => {
    const anchors = anchorsIn([
        '# The `GET /api/<name>` route, _now_ [linked](x.md)!',
        '## Twice', '## Twice', 'Under a line', '---',
        '```', '# not a heading', '```', '<a id="by-hand"></a>',
    ].join('\n'));
    assert.deepEqual([...anchors],
        ['the-get-apiname-route-now-linked', 'twice', 'twice-1', 'under-a-line', 'by-hand']);
});

test('links in code are not links', () => {
    const source = '[a](one.md) `[b](two.md)` ![c](<t h.png> "t")\n```\n[d](four.md)\n```\n[e]: five.md\n';
    assert.deepEqual(linksIn(scan(withoutFences(source)).text).map((link) => link.target),
        ['one.md', 't h.png', 'five.md']);
});

test('relative links and anchors of the documentation resolve', (t) => {
    const problems = [];
    let links = 0;
    let anchors = 0;
    for (const file of documents) {
        for (const { line, target } of linksIn(scan(withoutFences(read(file))).text)) {
            if (/^([a-z][a-z0-9+.-]*:|\/\/)/i.test(target)) continue;
            links++;
            if (target.includes('#')) anchors++;
            const problem = problemWith(file, target);
            if (problem) problems.push(`${file}:${line}: ${target} - ${problem}`);
        }
    }
    t.diagnostic(`${documents.length} files, ${links} relative links, ${anchors} with an anchor`);
    assert.ok(links > 0 && anchors > 0, 'no links found: the check reads nothing');
    assert.equal(problems.length, 0, `broken links:\n${problems.join('\n')}`);
});

test(`repository paths named in ${PATHS_PAGE} exist`, (t) => {
    const source = withoutFences(read(PATHS_PAGE));
    const problems = [];
    let paths = 0;
    // Links of this page are covered by the test above; these are its code spans.
    for (const { index, content } of scan(source).spans) {
        for (const { written, pattern } of pathsIn(content)) {
            paths++;
            if (!matches(pattern)) {
                problems.push(`${PATHS_PAGE}:${lineOf(source, index)}: ${written} - no such path in the repository`);
            }
        }
    }
    t.diagnostic(`${paths} paths`);
    assert.ok(paths > 0, 'no paths found: the check reads nothing');
    assert.equal(problems.length, 0, `wrong paths:\n${problems.join('\n')}`);
});
