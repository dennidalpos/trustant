// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// Context size and max output of the Configure model table: parsing, display,
// the source of each value (provider, custom or default), the presets offered
// in each column and the merge of a model discovery into the saved list
// (spec/2a-config.md "Model limits").
(function () {
    'use strict';

    // Must match piDefaultContextWindow / piDefaultMaxOutput in configure_pi.go:
    // the Go side applies them whenever a model has no value.
    const DEFAULT_CONTEXT = 128000;
    const DEFAULT_MAX_OUTPUT = 32768;
    const FIELDS = ['maxToken', 'maxOutput'];
    // Values earlier versions wrote for every model without asking: Configure
    // saved 128000 / 32768, the first-time Private AI dialog 131072 / 32768.
    const LEGACY_DEFAULTS = { maxToken: [DEFAULT_CONTEXT, 131072], maxOutput: [DEFAULT_MAX_OUTPUT] };

    const CONTEXT_PRESETS = [32768, 65536, 131072, 262144, 524288, 1048576];
    const OUTPUT_PRESETS = [4096, 8192, 16384, 32768, 65536, 131072];

    /**
     * "256K" / "262144" -> 262144. Returns null for empty input, meaning
     * "use the default", and NaN for anything unparsable so callers can
     * tell a cleared field from a typo.
     */
    function parseSizeInput(text) {
        const raw = String(text == null ? '' : text).trim();
        if (!raw) return null;
        const upper = raw.toUpperCase();
        const n = upper.endsWith('K')
            ? parseInt(upper.slice(0, -1), 10) * 1024
            : parseInt(raw, 10);
        if (!Number.isFinite(n) || n <= 0) return NaN;
        return n;
    }

    /**
     * 262144 -> "256K". Only powers-of-two multiples of 1024 are abbreviated:
     * 128000 stays "128000" so it is never mistaken for 128K (131072).
     */
    function formatSize(n) {
        if (!n) return '';
        if (n >= 1024 && n % 1024 === 0) {
            const k = n / 1024;
            if ((k & (k - 1)) === 0) return k + 'K';   // 8K, 32K, 256K, 1024K
        }
        return String(n);
    }

    /** The context window a model gets: maxToken -> maxInput -> default, as buildPiModels. */
    function effectiveContext(entry) {
        if (entry == null) return DEFAULT_CONTEXT;
        return entry.maxToken || entry.maxInput || DEFAULT_CONTEXT;
    }

    function effectiveMaxOutput(entry) {
        if (entry == null) return DEFAULT_MAX_OUTPUT;
        return entry.maxOutput || DEFAULT_MAX_OUTPUT;
    }

    function storedValue(entry, field) {
        if (entry == null) return 0;
        if (field === 'maxToken') return entry.maxToken || entry.maxInput || 0;
        return entry[field] || 0;
    }

    /**
     * Where a shown value comes from: "provider" (reported by the endpoint, or
     * by the catalog of a catalog-backed provider), "custom" (typed by the
     * user, or an older saved value) or "default" (nothing stored).
     */
    function limitSource(entry, field, catalogBacked) {
        if (!storedValue(entry, field)) return 'default';
        const src = entry.limitsSource && entry.limitsSource[field];
        if (src === 'provider') return 'provider';
        if (src === 'user') return 'custom';
        return catalogBacked ? 'provider' : 'custom';
    }

    function sourceText(source) {
        if (source === 'provider') return 'from the provider';
        if (source === 'default') return 'default, not reported by the provider';
        return 'custom';
    }

    /**
     * The largest value the provider supports for a field, when known: the
     * last discovery result first, then a value the provider (or catalog)
     * supplied for this entry. 0 means unknown.
     */
    function providerMax(entry, field, discovered, catalogBacked) {
        const fromDiscovery = discovered && discovered[field];
        if (fromDiscovery > 0) return fromDiscovery;
        return limitSource(entry, field, catalogBacked) === 'provider' ? storedValue(entry, field) : 0;
    }

    function presetList(base, cap, maxLabel) {
        const list = base.filter(n => !cap || n <= cap).map(n => ({ value: formatSize(n), label: '' }));
        if (cap && !base.includes(cap)) list.push({ value: formatSize(cap), label: maxLabel });
        else if (cap) list.find(p => p.value === formatSize(cap)).label = maxLabel;
        return list;
    }

    /** Context presets, capped at the provider maximum when it is known. */
    function contextPresets(max) {
        return presetList(CONTEXT_PRESETS, max > 0 ? max : 0, max > 0 ? 'Provider max (' + max + ')' : '');
    }

    /** Output presets, capped at the provider maximum and at the context window. */
    function outputPresets(max, context) {
        const knownMax = max > 0 ? max : 0;
        const cap = knownMax && context > 0 ? Math.min(knownMax, context) : (knownMax || context || 0);
        if (knownMax && cap === knownMax) return presetList(OUTPUT_PRESETS, cap, 'Provider max (' + max + ')');
        return OUTPUT_PRESETS.filter(n => !cap || n <= cap).map(n => ({ value: formatSize(n), label: '' }));
    }

    /**
     * Merge a discovery result ({models: [...], limits: {id: {maxToken?, maxOutput?}}})
     * into the saved models. A value the user typed stays. A value the provider
     * gave, or an old default written by earlier versions (128000 or 131072 /
     * 32768 with no source), is replaced by what the provider reports now, or removed so
     * the default applies. Other saved values without a source count as the
     * user's.
     */
    function mergeDiscovered(prevModels, names, limits) {
        const prev = prevModels || {};
        const next = {};
        for (const name of names) {
            const entry = prev[name] ? { ...prev[name] } : {};
            const src = { ...(entry.limitsSource || {}) };
            const reported = (limits && limits[name]) || {};
            for (const field of FIELDS) {
                const value = entry[field];
                const replaceable = src[field] === 'provider'
                    || (!src[field] && (value === undefined || LEGACY_DEFAULTS[field].includes(value)));
                if (!replaceable) continue;
                delete entry[field];
                delete src[field];
                if (reported[field] > 0) {
                    entry[field] = reported[field];
                    src[field] = 'provider';
                }
            }
            if (Object.keys(src).length) entry.limitsSource = src;
            else delete entry.limitsSource;
            next[name] = entry;
        }
        return next;
    }

    /** Record a value typed in the table (null clears it back to the default). */
    function setUserLimit(entry, field, n) {
        const src = { ...(entry.limitsSource || {}) };
        if (n === null) {
            delete entry[field];
            delete src[field];
            // maxInput would otherwise keep winning over a cleared maxToken.
            if (field === 'maxToken') delete entry.maxInput;
        } else {
            entry[field] = n;
            src[field] = 'user';
        }
        if (Object.keys(src).length) entry.limitsSource = src;
        else delete entry.limitsSource;
        return entry;
    }

    window.TrustantModelLimits = {
        DEFAULT_CONTEXT,
        DEFAULT_MAX_OUTPUT,
        parseSizeInput,
        formatSize,
        effectiveContext,
        effectiveMaxOutput,
        limitSource,
        sourceText,
        providerMax,
        contextPresets,
        outputPresets,
        mergeDiscovered,
        setUserLimit,
    };
})();
