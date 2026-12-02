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
import {
	mcpBlockNotice,
	silentTurnNotice,
	type DiagnosticTurn,
} from "../web/turn-diagnostics";

const user = (text: string, id = "u1"): DiagnosticTurn => ({ kind: "user", id, text });
const assistant = (text: string, id = "a1"): DiagnosticTurn => ({ kind: "assistant", id, text });
const tool = (id: string, title: string, status: string): DiagnosticTurn => ({
	kind: "tool",
	id,
	title,
	status,
});

describe("MCP block notice", () => {
	it("names the project trust block and says who must act", () => {
		const notice = mcpBlockNotice(["server action-new: blocked by project trust"]);
		expect(notice).toContain("MCP tools are not available");
		expect(notice).toContain("trusted");
		expect(notice).toContain("cannot deploy");
	});

	it("recognizes the approval block and a server that did not connect", () => {
		expect(mcpBlockNotice(["project server approval required"])).toContain("approval");
		expect(mcpBlockNotice(["mcp server redeploy failed to connect"])).toContain("did not connect");
	});

	it("stays silent for ordinary output", () => {
		expect(mcpBlockNotice(["ran 3 tests", "mcp connected: 8/8 servers"])).toBe("");
		expect(mcpBlockNotice([])).toBe("");
	});
});

describe("silent turn notice", () => {
	const none = new Map<string, string>();

	it("says nothing while the turn runs or when the assistant answered", () => {
		expect(silentTurnNotice([user("deploy")], none, true)).toBe("");
		expect(silentTurnNotice([user("deploy"), assistant("Done.")], none, false)).toBe("");
	});

	it("reports a turn with no reply and no tool", () => {
		expect(silentTurnNotice([user("deploy")], none, false)).toContain("ran no tool");
	});

	it("shows the last failed tool and its output", () => {
		const turns = [
			user("deploy"),
			tool("t1", "redeploy", "completed"),
			tool("t2", "action-add-secret", "failed"),
		];
		const output = new Map([["t2", "blocked by project trust\nrefused"]]);
		const notice = silentTurnNotice(turns, output, false);
		expect(notice).toContain('"action-add-secret"');
		expect(notice).toContain("blocked by project trust refused");
	});

	it("reports tools that ran without a reply", () => {
		const notice = silentTurnNotice([user("go"), tool("t1", "bash", "completed")], none, false);
		expect(notice).toContain("after running tools");
	});

	it("ignores slash commands, shell turns and an earlier answered prompt", () => {
		expect(silentTurnNotice([user("/compact")], none, false)).toBe("");
		expect(silentTurnNotice([user("ls"), { kind: "shell", id: "s1", text: "ok" }], none, false)).toBe("");
		expect(silentTurnNotice([user("a"), assistant("yes"), user("b", "u2")], none, false)).toContain("ran no tool");
	});

	it("limits the output excerpt", () => {
		const turns = [user("go"), tool("t1", "bash", "failed")];
		const notice = silentTurnNotice(turns, new Map([["t1", "x".repeat(1000)]]), false);
		expect(notice.length).toBeLessThan(400);
	});
});
