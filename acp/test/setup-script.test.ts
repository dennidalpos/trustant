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

import { spawnSync } from "child_process";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "fs/promises";
import { tmpdir } from "os";
import { dirname, join } from "path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

describe("pi.version never ships Claude Code", () => {
	it("keeps proprietary Claude packages out of the image install list", async () => {
		// Everything in pi.version is installed by setup.sh and so baked into
		// the published image; Claude Code is installed on demand instead.
		const versions = await readFile(
			join(process.cwd(), "pi.version"),
			"utf8",
		);
		const specs = versions
			.split("\n")
			.map((l) => l.replace(/#.*/, "").trim())
			.filter(Boolean);
		expect(specs.some((s) => s.startsWith("@anthropic-ai/"))).toBe(false);
		expect(specs.some((s) => s.includes("claude-agent-acp"))).toBe(false);
	});
});

describe("setup.sh Pi runtime sources", () => {
	it("verifies upstream Pi and keeps only the pi-acp fork", async () => {
		const setup = await readFile(join(process.cwd(), "setup.sh"), "utf8");
		const versions = await readFile(
			join(process.cwd(), "pi.version"),
			"utf8",
		);
		const integrities = await readFile(
			join(process.cwd(), "pi.integrity"),
			"utf8",
		);

		expect(setup).toContain('PI_ACP_SOURCE_DIR="$SCRIPT_DIR/pi-acp"');
		expect(setup).toContain(
			'PI_ACP_PREBUILT="$SCRIPT_DIR/pi-acp-package.tgz"',
		);
		expect(setup).toContain(
			'npm install -g --force $PREFIX_ARGS "$PI_ACP_PACKAGE"',
		);
		expect(setup).toContain(
			"$INSTALL_PREFIX/lib/node_modules/pi-acp/dist/index.js",
		);
		expect(setup).toContain(
			'cp "$TRUSTANT_EXTENSION_SOURCE" "$LIB_DIR/extensions/trustant-runtime.ts"',
		);
		expect(setup).toContain(
			'"$SCRIPT_DIR/extensions/trustant-runtime.ts"',
		);
		expect(setup).toContain(
			'cp "$TRUSTANT_REQUIREMENTS_SOURCE" "$LIB_DIR/extensions/requirements.txt"',
		);
		expect(setup).toContain('INTEGRITY_FILE="$SCRIPT_DIR/pi.integrity"');
		expect(setup).toContain('npm view "$spec" dist.integrity');
		expect(setup).toContain(
			'actual_integrity=$(npm view "$spec" dist.integrity)',
		);
		expect(setup).not.toContain("callToolWithSessionRecovery");
		expect(setup).not.toContain("PI_MCP_ADAPTER_DIR");
		expect(setup).toContain(
			'node - "$INSTALL_PREFIX/lib/node_modules" "${PI_AI_SPEC##*@}" <<\'PI_AI_RETRY_PATCH\'',
		);
		expect(setup).toContain('const marker = \'"session usage limit",\';');
		expect(setup).toContain(
			'const anchor = \'    "Monthly usage limit reached",\\n\';',
		);
		expect(versions).not.toMatch(/^pi-acp@/m);
		for (const name of [
			"pi-ai",
			"pi-tui",
			"pi-agent-core",
			"pi-coding-agent",
		]) {
			expect(versions).toContain(`@earendil-works/${name}@1.10.0`);
			expect(integrities).toContain(
				`@earendil-works/${name}@1.10.0 sha512-`,
			);
		}
		expect(setup).not.toContain("PI_SOURCE_DIR");
		expect(setup).not.toContain("PI_PREBUILT_DIR");
		expect(setup).not.toContain("PI_LOCAL_RELEASE_USE_CHECKED_IN_MODELS");
	});
});

describe("setup.sh turns off Pi's built-in mcp and codemode", () => {
	const OFF = ["-builtin:mcp", "-builtin:codemode"];
	let root: string;
	let script: string;
	let settingsPath: string;

	const run = () =>
		spawnSync(process.execPath, [script, settingsPath], {
			encoding: "utf8",
		});
	const seed = async (text: string) => {
		await mkdir(dirname(settingsPath), { recursive: true });
		await writeFile(settingsPath, text);
	};
	const settings = async () =>
		JSON.parse(await readFile(settingsPath, "utf8"));

	beforeEach(async () => {
		root = await mkdtemp(join(tmpdir(), "pi-builtins-off-"));
		script = join(root, "builtins.cjs");
		settingsPath = join(root, "agent", "settings.json");
		const setup = await readFile(join(process.cwd(), "setup.sh"), "utf8");
		const match = setup.match(
			/\nnode - "\$\{PI_CODING_AGENT_DIR:-\$HOME\/\.pi\/agent\}\/settings\.json" <<'PI_BUILTINS_OFF'\n([\s\S]*?)\nPI_BUILTINS_OFF\n/,
		);
		if (!match) throw new Error("PI_BUILTINS_OFF heredoc not found");
		await writeFile(script, match[1]);
	});

	afterEach(async () => {
		await rm(root, { recursive: true, force: true });
	});

	it("creates the settings when there are none", async () => {
		const first = run();
		expect(first.status, first.stderr).toBe(0);
		expect(await settings()).toEqual({ extensions: OFF });
	});

	it("keeps the other settings and entries, and a second run changes nothing", async () => {
		await seed(
			JSON.stringify({
				packages: ["npm:pi-mcp-adapter@7.0.1"],
				extensions: ["mine.ts", "-builtin:mcp"],
				theme: "light",
			}),
		);
		const first = run();
		expect(first.status, first.stderr).toBe(0);
		expect(await settings()).toEqual({
			packages: ["npm:pi-mcp-adapter@7.0.1"],
			extensions: ["mine.ts", ...OFF],
			theme: "light",
		});
		const written = await readFile(settingsPath, "utf8");
		expect(run().status).toBe(0);
		expect(await readFile(settingsPath, "utf8")).toBe(written);
	});

	it("keeps an entry that turns one on, and says it has no effect", async () => {
		await seed(JSON.stringify({ extensions: ["+builtin:mcp"] }));
		const first = run();
		expect(first.status, first.stderr).toBe(0);
		expect((await settings()).extensions).toEqual(["+builtin:mcp", ...OFF]);
		expect(first.stdout).toContain('"+builtin:mcp"');
	});

	it.each([
		["malformed JSON", "{ not json"],
		["settings that are not an object", "[]"],
		["extensions that are not a list", '{"extensions":"mine.ts"}'],
	])("fails and leaves the file alone: %s", async (_name, text) => {
		await seed(text);
		const first = run();
		expect(first.status).not.toBe(0);
		expect(first.stderr).toContain(settingsPath);
		expect(await readFile(settingsPath, "utf8")).toBe(text);
	});
});
