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

import { describe, expect, it } from "vitest";
import { installThemeBridge, parseTheme, THEME_MESSAGE } from "../web/theme-bridge";

/** The Trustant workbench picks the chat's theme; nobody else may. */

type Listener = (event: MessageEvent) => void;

function fakeWin(search = "", framed = true) {
	const listeners: Listener[] = [];
	const parent = {} as Window;
	const win = {
		location: { search },
		document: { documentElement: { dataset: {} as Record<string, string> } },
		addEventListener: (_: string, fn: Listener) => listeners.push(fn),
		removeEventListener: (_: string, fn: Listener) => listeners.splice(listeners.indexOf(fn), 1),
	} as unknown as Window & { document: { documentElement: { dataset: Record<string, string> } } };
	(win as { parent: Window }).parent = framed ? parent : win;
	const send = (data: unknown, source: unknown = parent) =>
		listeners.forEach((fn) => fn({ data, source } as MessageEvent));
	return { win, send, listeners, theme: () => win.document.documentElement.dataset.theme };
}

describe("theme bridge", () => {
	it("accepts only light and dark", () => {
		expect(parseTheme("dark")).toBe("dark");
		expect(parseTheme("light")).toBe("light");
		expect(parseTheme("blue")).toBeNull();
		expect(parseTheme(undefined)).toBeNull();
	});

	it("applies ?theme= before any message, for the first paint", () => {
		const f = fakeWin("?theme=dark");
		installThemeBridge(f.win);
		expect(f.theme()).toBe("dark");
	});

	it("follows the parent's theme messages", () => {
		const f = fakeWin();
		installThemeBridge(f.win);
		expect(f.theme()).toBeUndefined();
		f.send({ type: THEME_MESSAGE, theme: "dark" });
		expect(f.theme()).toBe("dark");
		f.send({ type: THEME_MESSAGE, theme: "light" });
		expect(f.theme()).toBe("light");
	});

	it("ignores other windows, other messages and unknown themes", () => {
		const f = fakeWin("?theme=light");
		installThemeBridge(f.win);
		f.send({ type: THEME_MESSAGE, theme: "dark" }, {});
		f.send({ type: "something-else", theme: "dark" });
		f.send({ type: THEME_MESSAGE, theme: "neon" });
		f.send(null);
		expect(f.theme()).toBe("light");
	});

	it("does not listen when not framed, and can be removed", () => {
		const alone = fakeWin("", false);
		installThemeBridge(alone.win);
		expect(alone.listeners).toHaveLength(0);
		const f = fakeWin();
		const stop = installThemeBridge(f.win);
		stop();
		expect(f.listeners).toHaveLength(0);
	});
});
