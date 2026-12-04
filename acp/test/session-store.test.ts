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

import { mkdtemp, readFile, readdir, rm, mkdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SessionStore } from "../server/session-store";

const dirs: string[] = [];

afterEach(async () => {
	vi.restoreAllMocks();
	await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true })));
});

async function dataDir(): Promise<string> {
	const dir = await mkdtemp(join(tmpdir(), "session-store-"));
	dirs.push(dir);
	return dir;
}

function info(sessionId: string) {
	return {
		sessionId,
		agentId: "pi",
		cwd: "/workbench/app",
		createdAt: "2026-01-01T00:00:00.000Z",
		updatedAt: "2026-01-01T00:00:00.000Z",
	};
}

describe("session index", () => {
	it("saves again after a failed write", async () => {
		const dir = await dataDir();
		const index = join(dir, "sessions.json");
		const store = new SessionStore(dir);
		// A directory in the index's place makes the write fail on every platform.
		await mkdir(index);
		await expect(store.saveSession(info("one"))).rejects.toThrow();
		await rm(index, { recursive: true });

		await store.saveSession(info("two"));
		expect((await store.getSavedSessions()).map((s) => s.sessionId)).toEqual([
			"two",
		]);
	});

	it("keeps concurrent saves and leaves no temporary file", async () => {
		const dir = await dataDir();
		const store = new SessionStore(dir);
		await Promise.all(["a", "b", "c"].map((id) => store.saveSession(info(id))));
		expect(await store.getSavedSessions()).toHaveLength(3);
		expect(await readdir(dir)).toEqual(["sessions.json"]);
	});

	it("moves a truncated index aside instead of refusing every new session", async () => {
		const dir = await dataDir();
		const index = join(dir, "sessions.json");
		await writeFile(index, '[{"sessionId":"old"');
		const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
		const store = new SessionStore(dir);

		await store.saveSession(info("new"));
		expect((await store.getSavedSessions()).map((s) => s.sessionId)).toEqual([
			"new",
		]);
		expect(await readFile(`${index}.corrupt`, "utf8")).toBe(
			'[{"sessionId":"old"',
		);
		expect(warn).toHaveBeenCalledOnce();
	});
});
