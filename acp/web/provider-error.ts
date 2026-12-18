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

// WHY: a provider failure reaches the browser only as the provider's raw error
// text (e.g. `429 {"error":"you have reached your session usage limit…"}` or
// `fetch failed`). Users need to know *what* happened and what to do next, so
// the raw text is classified into a few actionable notices; it stays visible
// as detail because the patterns cannot cover every provider wording.

export type ProviderErrorKind = "usage_limit" | "not_connected" | "other";

export interface ProviderNotice {
	kind: ProviderErrorKind;
	title: string;
	hint: string;
	detail: string;
}

const OLLAMA_SESSION_LIMIT = /session usage limit/i;

const USAGE_LIMIT =
	/session usage limit|weekly usage limit|usage limit reached|insufficient_quota|quota exceeded|exceeded your (current )?quota/i;

const NOT_CONNECTED =
	/ECONNREFUSED|ENOTFOUND|EAI_AGAIN|ECONNRESET|ETIMEDOUT|fetch failed|connection refused|connect(ion)? error|timed out|network error|\b40[13]\b|unauthori[sz]ed|forbidden|invalid api key|api key|sign ?in/i;

const CONFIGURE_HINT = "Check the provider in Trustant → Configure.";

/** Classifies a provider error message; returns null for an empty message. */
export function classifyProviderError(message: string): ProviderNotice | null {
	const detail = message.trim();
	if (!detail) return null;

	if (USAGE_LIMIT.test(detail)) {
		return {
			kind: "usage_limit",
			title: OLLAMA_SESSION_LIMIT.test(detail)
				? "Ollama session usage limit reached"
				: "Provider usage limit reached",
			hint: `Wait for the quota to reset, or pick another provider in Trustant → Configure.`,
			detail,
		};
	}
	if (NOT_CONNECTED.test(detail)) {
		return {
			kind: "not_connected",
			title: "Not connected to the provider",
			hint: `The provider could not be reached or rejected the credentials. ${CONFIGURE_HINT}`,
			detail,
		};
	}
	return {
		kind: "other",
		title: "Provider error",
		hint: CONFIGURE_HINT,
		detail,
	};
}

/**
 * Classifies a prompt-send failure. Unlike a provider error event, a send
 * failure can be anything (UI, transport, agent), so only auth and connection
 * problems are turned into a provider notice; anything else returns null and
 * stays in the generic error box.
 */
export function classifySendError(message: string): ProviderNotice | null {
	const notice = classifyProviderError(message);
	return notice && notice.kind !== "other" ? notice : null;
}
