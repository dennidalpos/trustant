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

import { mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
	consumeBootstrapNotebook,
	resetBootstrapNotebookForTests,
	saveLocalTemplate,
} from "../server/notebook-local";
import { routes, type RouteContext } from "../server/routes";

async function workbench(withTemplate: boolean): Promise<string> {
	const dir = await mkdtemp(join(tmpdir(), "truacp-bootstrap-"));
	if (withTemplate) {
		await saveLocalTemplate(dir, {
			name: "lovable-conversion",
			repo: "",
			file: "template.md",
			edited: false,
			extra: {},
		}, ["Step one", "Step two"]);
	}
	return dir;
}

describe("first-launch notebook bootstrap", () => {
	beforeEach(() => resetBootstrapNotebookForTests());

	it("answers true once when the flag is set and a working copy exists", async () => {
		const dir = await workbench(true);
		const env = { TRUSTANT_BOOTSTRAP_NOTEBOOK: "1" } as NodeJS.ProcessEnv;
		expect(await consumeBootstrapNotebook(dir, env)).toBe(true);
		expect(await consumeBootstrapNotebook(dir, env)).toBe(false);
	});

	it("never runs without the flag", async () => {
		const dir = await workbench(true);
		expect(await consumeBootstrapNotebook(dir, {} as NodeJS.ProcessEnv)).toBe(false);
		expect(
			await consumeBootstrapNotebook(dir, {
				TRUSTANT_BOOTSTRAP_NOTEBOOK: "0",
			} as NodeJS.ProcessEnv),
		).toBe(false);
	});

	it("keeps the flag pending until a working copy exists", async () => {
		const dir = await workbench(false);
		const env = { TRUSTANT_BOOTSTRAP_NOTEBOOK: "1" } as NodeJS.ProcessEnv;
		expect(await consumeBootstrapNotebook(dir, env)).toBe(false);
		await saveLocalTemplate(dir, {
			name: "n",
			repo: "",
			file: "template.md",
			edited: false,
			extra: {},
		}, ["Only step"]);
		expect(await consumeBootstrapNotebook(dir, env)).toBe(true);
	});

	it("is exposed as a route that answers pending once", async () => {
		const dir = await workbench(true);
		const ctx = {
			host: { projectDir: vi.fn(() => dir) },
			store: {},
			config: {},
		} as unknown as RouteContext;
		vi.stubEnv("TRUSTANT_BOOTSTRAP_NOTEBOOK", "1");
		try {
			const handler = routes["POST /api/notebooks/bootstrap"] as (
				ctx: RouteContext,
			) => Promise<{ pending: boolean }>;
			expect(await handler(ctx)).toEqual({ pending: true });
			expect(await handler(ctx)).toEqual({ pending: false });
		} finally {
			vi.unstubAllEnvs();
		}
	});
});
