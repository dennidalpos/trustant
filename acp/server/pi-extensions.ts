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
 * The Pi extensions a managed app loads: those of Pi's global folder, which the
 * user and setup.sh own. Pi's own discovery stays off for a managed app, because
 * it also reads `.pi/` of the project. WHY: the workbench must be trusted for its
 * `.mcp.json` and skills, and a project extension runs inside Pi after the checks
 * of the managed one: it can change a call already approved.
 */
import { existsSync, readdirSync, readFileSync } from "fs";
import { homedir } from "os";
import { extname, isAbsolute, join, resolve } from "path";

type PiPackage = string | { source?: unknown; extensions?: unknown };

/** The entry point of one extension: a file, or a folder with an index or a Pi manifest. */
function extensionEntry(path: string): string | undefined {
	if ([".ts", ".js"].includes(extname(path))) {
		return existsSync(path) ? path : undefined;
	}
	if (existsSync(join(path, "package.json"))) return path;
	return ["index.ts", "index.js"]
		.map((name) => join(path, name))
		.find((index) => existsSync(index));
}

/** The installed folder of a package of the global settings. */
function packagePath(entry: PiPackage, agentDir: string): string | undefined {
	const source = typeof entry === "string" ? entry : entry?.source;
	if (typeof source !== "string") return undefined;
	const extensions = typeof entry === "string" ? undefined : entry.extensions;
	// An empty list is how `pi config` turns a package's extensions off.
	if (Array.isArray(extensions) && extensions.length === 0) return undefined;
	const npm = /^npm:(@[^/@]+\/[^@]+|[^@]+)/.exec(source);
	const path = npm
		? join(agentDir, "npm", "node_modules", npm[1])
		: globalPath(source, agentDir);
	if (path && existsSync(path)) return path;
	console.warn(
		`[truacp] Pi package not loaded, it is not installed in ${agentDir}: ${source}`,
	);
	return undefined;
}

function globalPath(entry: string, agentDir: string): string {
	if (entry.startsWith("~/")) return join(homedir(), entry.slice(2));
	return isAbsolute(entry) ? entry : resolve(agentDir, entry);
}

export function globalPiExtensionPaths(
	agentDir = process.env.PI_CODING_AGENT_DIR || join(homedir(), ".pi", "agent"),
): string[] {
	const settingsPath = join(agentDir, "settings.json");
	const settings: { packages?: unknown; extensions?: unknown } = existsSync(
		settingsPath,
	)
		? (JSON.parse(readFileSync(settingsPath, "utf8").replace(/^\uFEFF/, "")) ??
			{})
		: {};
	const packages = Array.isArray(settings.packages) ? settings.packages : [];
	const entries = (
		Array.isArray(settings.extensions) ? settings.extensions : []
	).filter((entry): entry is string => typeof entry === "string");
	const folder = join(agentDir, "extensions");
	const found = existsSync(folder)
		? readdirSync(folder).map((name) => join(folder, name))
		: [];
	const off = new Set(
		entries
			.filter((entry) => /^[-!]/.test(entry))
			.map((entry) => globalPath(entry.slice(1), agentDir)),
	);
	const own = [
		// `+`, `-` and `!` entries only turn on or off what is already found.
		...entries
			.filter((entry) => !/^[-+!]/.test(entry))
			.map((entry) => globalPath(entry, agentDir)),
		...found,
	]
		.filter((path) => !off.has(path))
		.map(extensionEntry);
	const paths = [
		...packages.map((entry: PiPackage) => packagePath(entry, agentDir)),
		...own,
	].filter((path): path is string => path !== undefined && !off.has(path));
	return [...new Set(paths)];
}
