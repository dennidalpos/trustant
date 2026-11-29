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

import { realpath } from "node:fs/promises";

const privatePaths = new Set<string>();

export async function registerPrivateRuntimeFiles(...paths: string[]) {
	if (process.platform === "win32") {
		for (const path of await Promise.all(paths.map((path) => realpath(path)))) {
			privatePaths.add(path);
		}
	}
}

export function withPrivateRuntimeFileModes(fs: typeof import("node:fs")) {
	if (process.platform !== "win32") return fs;

	// Windows stat cannot report POSIX group/other permissions. Simulate the
	// host's 0600 files only for these fixtures and keep the real file metadata.
	return {
		...fs,
		statSync: new Proxy(fs.statSync, {
			apply(statSync, receiver, args) {
				const info = Reflect.apply(statSync, receiver, args);
				if (typeof info?.mode === "number" && privatePaths.has(args[0])) {
					info.mode = (info.mode & ~0o777) | 0o600;
				}
				return info;
			},
		}),
	};
}
