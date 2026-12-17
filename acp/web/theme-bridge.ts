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
 * Lets the embedding Trustant workbench (app.html) pick the chat's theme
 * (trustant/trustant#286).
 *
 * Standalone, the chat follows prefers-color-scheme. Framed by Trustant, the
 * host sends its light/dark choice: `?theme=` in the iframe URL for the first
 * paint, then a `{type: "trustant-theme", theme}` message on load and on every
 * toggle. The choice becomes `data-theme` on <html>, which styles.css maps to
 * the Trustant palette (orange, yellow, azure and blue). Only the parent window is heard;
 * a theme is not sensitive, so the host origin need not be known.
 */

export const THEME_MESSAGE = "trustant-theme";

export type Theme = "light" | "dark";

export function parseTheme(value: unknown): Theme | null {
	return value === "light" || value === "dark" ? value : null;
}

export function applyTheme(doc: Document, theme: Theme): void {
	doc.documentElement.dataset.theme = theme;
}

export function installThemeBridge(win: Window = window): () => void {
	const initial = parseTheme(new URLSearchParams(win.location.search).get("theme"));
	if (initial) applyTheme(win.document, initial);
	if (win.parent === win) return () => {};

	const onMessage = (event: MessageEvent): void => {
		if (event.source !== win.parent) return;
		const data = event.data as { type?: unknown; theme?: unknown } | null;
		if (!data || data.type !== THEME_MESSAGE) return;
		const theme = parseTheme(data.theme);
		if (theme) applyTheme(win.document, theme);
	};
	win.addEventListener("message", onMessage);
	return () => win.removeEventListener("message", onMessage);
}
