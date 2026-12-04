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
import { classifyRouteError } from "../server/route-errors";
import { redactSensitiveText } from "../server/redaction";
import { PublicError } from "../src/utils/public-error";

const classify = (err: unknown) =>
	classifyRouteError(err, (message) =>
		redactSensitiveText(message, ["s3cret-value"]),
	);

describe("classifyRouteError", () => {
	it("passes messages written for the user", () => {
		expect(
			classify(new PublicError("Claude Code is not installed.", 409)),
		).toEqual({ status: 409, message: "Claude Code is not installed." });
	});

	it("passes the agent's own JSON-RPC errors as an upstream failure", () => {
		const err = Object.assign(new Error("Internal error"), {
			code: -32603,
			data: { details: "Model overloaded" },
		});
		expect(classify(err)).toEqual({
			status: 502,
			message: "Model overloaded",
		});
		expect(
			classify(
				Object.assign(new Error("Authentication required"), {
					code: -32000,
				}),
			),
		).toEqual({ status: 502, message: "Authentication required" });
	});

	it("redacts secrets and caps the length", () => {
		expect(
			classify(new PublicError("bad key s3cret-value token=abc"))
				?.message,
		).toBe("bad key [REDACTED] token=[REDACTED]");
		expect(
			classify(new PublicError("x".repeat(5000)))?.message.length,
		).toBeLessThan(2100);
	});

	it("keeps the statuses of the classified prefixes", () => {
		for (const [message, status] of [
			["Bad request: invalid JSON body", 400],
			["Forbidden: outside the project", 403],
			["Conflict: changed on disk", 409],
			["Upstream: GitHub answered 500", 502],
			['Unknown agent "x"', 409],
		] as const) {
			expect(classify(new Error(message))).toEqual({ status, message });
		}
	});

	it("hides every other failure", () => {
		expect(classify(new Error("ENOENT: /home/user/private"))).toBeNull();
		expect(
			classify(
				Object.assign(new Error("spawn failed"), { code: "ENOENT" }),
			),
		).toBeNull();
		expect(
			classify(
				Object.assign(new Error("Command failed: npm"), { code: 1 }),
			),
		).toBeNull();
		expect(classify("a thrown string")).toBeNull();
	});
});
