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

import { mkdir, mkdtemp, rm, writeFile } from "fs/promises";
import { tmpdir } from "os";
import { join } from "path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { globalPiExtensionPaths } from "../server/pi-extensions";

describe("Pi extensions of a managed app", () => {
	let agentDir: string;
	const put = async (path: string, text = "") => {
		await mkdir(join(agentDir, path, ".."), { recursive: true });
		await writeFile(join(agentDir, path), text);
		return join(agentDir, path);
	};
	const settings = (value: unknown) =>
		put("settings.json", JSON.stringify(value));

	beforeEach(async () => {
		agentDir = await mkdtemp(join(tmpdir(), "pi-extensions-"));
	});
	afterEach(async () => {
		vi.restoreAllMocks();
		await rm(agentDir, { recursive: true, force: true });
	});

	it("names the installed packages of the global settings", async () => {
		await put("npm/node_modules/pi-mcp-adapter/package.json", "{}");
		await put("npm/node_modules/@scope/tool/package.json", "{}");
		await put("npm/node_modules/turned-off/package.json", "{}");
		await settings({
			packages: [
				"npm:pi-mcp-adapter@7.0.1",
				{ source: "npm:@scope/tool@1.0.0" },
				{ source: "npm:turned-off@1.0.0", extensions: [] },
			],
			extensions: ["-builtin:mcp", "-builtin:codemode"],
		});
		expect(globalPiExtensionPaths(agentDir)).toEqual([
			join(agentDir, "npm", "node_modules", "pi-mcp-adapter"),
			join(agentDir, "npm", "node_modules", "@scope/tool"),
		]);
	});

	it("says which package is missing and goes on", async () => {
		const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
		await settings({ packages: ["npm:absent@1.0.0"] });
		expect(globalPiExtensionPaths(agentDir)).toEqual([]);
		expect(warn.mock.calls.join()).toContain("npm:absent@1.0.0");
	});

	it("keeps the user's own global extensions, without those turned off", async () => {
		const file = await put("extensions/mine.ts");
		const index = await put("extensions/folder/index.ts");
		const elsewhere = await put("elsewhere/other.ts");
		await put("extensions/off.ts");
		await put("extensions/notes.txt");
		await settings({
			extensions: ["elsewhere/other.ts", "-extensions/off.ts"],
		});
		expect(globalPiExtensionPaths(agentDir).sort()).toEqual(
			[file, index, elsewhere].sort(),
		);
	});

	it("finds nothing in an empty folder", () => {
		expect(globalPiExtensionPaths(agentDir)).toEqual([]);
	});
});
