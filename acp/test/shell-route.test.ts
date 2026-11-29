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
import { describe, expect, it, vi } from "vitest";
import { routes, type RouteContext } from "../server/routes";

describe("POST /api/session/shell", () => {
	it("uses the server-owned active-session cwd and ignores request cwd", async () => {
		const activeSessionDirectory = vi.fn(() => process.cwd());
		// The route pipes its result through the host's redaction step. With no
		// host-known secrets that is identity, so the stub returns the value
		// unchanged — but it is asserted below, so the route cannot quietly
		// stop redacting shell output.
		const redactSensitive = vi.fn(<T,>(value: T): T => value);
		const ctx = {
			host: { activeSessionDirectory, redactSensitive },
			store: {},
			config: {},
		} as unknown as RouteContext;

		const result = await routes["POST /api/session/shell"](
			ctx,
			{
				sessionId: "session-current",
				command: process.platform === "win32" ? "cd" : "pwd",
				cwd: "/browser/must/not/control/this",
			} as never,
		);

		expect(activeSessionDirectory).toHaveBeenCalledWith("session-current");
		expect(redactSensitive).toHaveBeenCalledOnce();
		expect(result.exitCode).toBe(0);
		expect(await realpath(result.stdout.trim())).toBe(
			await realpath(process.cwd()),
		);
	});
});
