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

import { mkdtemp, realpath, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import {
	executeShellCommand,
	isSensitiveEnvName,
} from "../server/shell-executor";

const temporaryDirectories: string[] = [];
const isWindows = process.platform === "win32";

afterEach(async () => {
	await Promise.all(
		temporaryDirectories.splice(0).map((dir) =>
			rm(dir, { recursive: true, force: true }),
		),
	);
});

describe("server shell executor", () => {
	it("runs in the requested cwd", async () => {
		const cwd = await mkdtemp(join(tmpdir(), "truacp-shell-"));
		temporaryDirectories.push(cwd);

		const result = await executeShellCommand({
			command: isWindows ? "cd" : "pwd",
			cwd,
		});

		expect(await realpath(result.stdout.trim())).toBe(await realpath(cwd));
		expect(result.exitCode).toBe(0);
	});

	it("captures stdout, stderr, and a nonzero exit without rejecting", async () => {
		const result = await executeShellCommand({
			command: isWindows
				? "echo stdout&echo stderr>&2&exit /b 7"
				: "printf stdout; printf stderr >&2; exit 7",
			cwd: process.cwd(),
		});

		expect(result.stdout.trimEnd()).toBe("stdout");
		expect(result.stderr.trimEnd()).toBe("stderr");
		expect(result.exitCode).toBe(7);
		expect(result.timedOut).toBe(false);
	});

	it("bounds runtime and captured output", async () => {
		const timed = await executeShellCommand({
			command: isWindows ? "for /L %i in (1,1,1000000) do @rem" : "sleep 1",
			cwd: process.cwd(),
			timeoutMs: 25,
		});
		expect(timed.timedOut).toBe(true);

		const capped = await executeShellCommand({
			command: isWindows ? "echo 1234567890" : "printf 1234567890",
			cwd: process.cwd(),
			maxOutputBytes: 5,
		});
		expect(capped.stdout).toBe("12345");
		expect(capped.truncated).toBe(true);
	});

	it("recognises cloud and forge credential names, not runtime variables", () => {
		for (const name of [
			"OPENAI_API_KEY",
			"AWS_ACCESS_KEY_ID",
			"AWS_SECRET_ACCESS_KEY",
			"S3_ACCESS_KEY",
			"S3_SECRET_KEY",
			"SSH_PRIVATE_KEY",
			"GH_PAT",
			"GITHUB_TOKEN",
			"STRIPE_KEY",
			"MINIO_KEY_ID",
			"GPG_PASSPHRASE",
		]) {
			expect(isSensitiveEnvName(name), name).toBe(true);
		}
		for (const name of [
			"PATH",
			"PATHEXT",
			"HOME",
			"KEYMAP",
			"PATTERN",
			"NODE_ENV",
			"OPS_APIHOST",
		]) {
			expect(isSensitiveEnvName(name), name).toBe(false);
		}
	});

	it("does not inherit credential-named host variables", async () => {
		const previous = process.env.TRUSTANT_SHELL_TEST_SECRET;
		process.env.TRUSTANT_SHELL_TEST_SECRET = "must-not-cross";
		try {
			const result = await executeShellCommand({
				command: isWindows
					? "if defined TRUSTANT_SHELL_TEST_SECRET (echo present) else (echo absent)"
					: 'if [ "${TRUSTANT_SHELL_TEST_SECRET+x}" ]; then printf present; else printf absent; fi',
				cwd: process.cwd(),
			});
			expect(result.exitCode).toBe(0);
			expect(result.stdout.trimEnd()).toBe("absent");
		} finally {
			if (previous === undefined) {
				delete process.env.TRUSTANT_SHELL_TEST_SECRET;
			} else {
				process.env.TRUSTANT_SHELL_TEST_SECRET = previous;
			}
		}
	});
});
