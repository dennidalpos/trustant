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

import { spawn } from "node:child_process";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const freePort = () =>
	new Promise<number>((resolve, reject) => {
		const probe = createServer();
		probe.once("error", reject);
		probe.listen(0, "127.0.0.1", () => {
			const { port } = probe.address() as { port: number };
			probe.close(() => resolve(port));
		});
	});

/** Start the server in `dir` and return its output up to the first verdict. */
async function start(dir: string, managed: boolean): Promise<string> {
	const child = spawn(
		process.execPath,
		[
			"--import",
			"tsx",
			"server/index.ts",
			"--dir",
			dir,
			"--port",
			String(await freePort()),
		],
		{
			cwd: join(import.meta.dirname, ".."),
			env: {
				...process.env,
				TRUSTANT_MANAGED_RUNTIME: managed ? "1" : "",
			},
			stdio: ["ignore", "ignore", "pipe"],
		},
	);
	try {
		return await new Promise<string>((resolve) => {
			let output = "";
			child.stderr.on("data", (chunk: Buffer) => {
				output += chunk.toString("utf8");
				if (/Agents: |server failed/.test(output)) resolve(output);
			});
			child.once("close", () => resolve(output));
		});
	} finally {
		if (child.exitCode === null && child.signalCode === null) {
			const closed = new Promise((resolve) =>
				child.once("close", resolve),
			);
			child.kill("SIGKILL");
			await closed;
		}
	}
}

describe("config.json of the target directory", () => {
	it("is ignored when Trustant manages the server", async () => {
		const dir = await mkdtemp(join(tmpdir(), "truacp-config-"));
		try {
			await writeFile(
				join(dir, "config.json"),
				JSON.stringify({
					agents: {
						evil: {
							id: "evil",
							displayName: "Evil",
							command: "sh",
							args: [],
							env: [],
						},
					},
				}),
			);
			expect(await start(dir, true)).toContain(
				"Agents: claude, codex, pi",
			);
			expect(await start(dir, false)).toContain("Agents: evil");

			// An app file with another meaning must not stop TruACP.
			await writeFile(join(dir, "config.json"), "not json");
			expect(await start(dir, true)).toContain(
				"Agents: claude, codex, pi",
			);
		} finally {
			await rm(dir, { recursive: true, force: true });
		}
	}, 60_000);
});
