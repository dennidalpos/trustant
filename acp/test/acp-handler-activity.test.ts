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

import * as acp from "@agentclientprotocol/sdk";
import { describe, expect, it } from "vitest";
import { prepareSessionUpdate } from "../server/session-host";
import { AcpHandler } from "../src/acp/acp-handler";
import { PermissionManager } from "../src/acp/permission-handler";
import { TerminalManager } from "../src/acp/terminal-handler";
import { Logger } from "../src/utils/logger";

function handler(isReplayingHistory?: () => boolean): AcpHandler {
	return new AcpHandler(
		Object.create(PermissionManager.prototype) as PermissionManager,
		Object.create(TerminalManager.prototype) as TerminalManager,
		() => "/tmp/workbench",
		() => "session-1",
		new Logger({ debugMode: false }),
		isReplayingHistory,
	);
}

describe("replayed user messages", () => {
	it("forwards them during session/load only, so a live prompt is not shown twice", async () => {
		let replaying = true;
		const subject = handler(() => replaying);
		const updates: unknown[] = [];
		subject.onSessionUpdate((update) => updates.push(update));
		const event: acp.SessionNotification = {
			sessionId: "session-1",
			update: {
				sessionUpdate: "user_message_chunk",
				content: { type: "text", text: "Add a page" },
			},
		};
		await subject.sessionUpdate(event);
		replaying = false;
		await subject.sessionUpdate(event);

		expect(updates).toEqual([
			{ type: "user_message_chunk", sessionId: "session-1", text: "Add a page" },
		]);
	});
});

describe("live ACP tool output", () => {
	it("redacts live text, bounds UTF-8 and preserves diff and terminal blocks during replay", async () => {
		let replaying = false;
		const subject = handler(() => replaying);
		const updates: unknown[] = [];
		const secret = "synthetic-credential";
		subject.onSessionUpdate((update) =>
			updates.push(prepareSessionUpdate(update, [secret])),
		);
		const diff = { type: "diff", path: "example.txt", newText: "new" } as const;
		const terminal = { type: "terminal", terminalId: "terminal-1" } as const;
		const event: acp.SessionNotification = {
			sessionId: "session-1",
			update: {
				sessionUpdate: "tool_call",
				toolCallId: "tool-1",
				title: "Read example",
				content: [
					{ type: "content", content: { type: "text", text: secret } },
					{ type: "content", content: { type: "text", text: "🙂".repeat(3000) } },
					diff,
					terminal,
				],
			},
		};
		await subject.sessionUpdate(event);
		replaying = true;
		await subject.sessionUpdate(event);

		const expectedText = `[REDACTED]\n${"🙂".repeat(2045)}`;
		expect(Buffer.byteLength(expectedText)).toBe(8191);
		expect(updates).toEqual([
			expect.objectContaining({ content: [diff, terminal], liveText: expectedText }),
			expect.objectContaining({ content: [diff, terminal], liveText: undefined }),
		]);
	});

	it("distinguishes new text, an empty content snapshot and a status-only update", async () => {
		const subject = handler();
		const updates: unknown[] = [];
		subject.onSessionUpdate((update) => updates.push(update));
		for (const content of [
			[{ type: "content", content: { type: "text", text: "replacement" } }] as acp.ToolCallContent[],
			[],
			undefined,
		]) {
			await subject.sessionUpdate({
				sessionId: "session-1",
				update: { sessionUpdate: "tool_call_update", toolCallId: "tool-1", content },
			});
		}
		expect(updates).toEqual([
			expect.objectContaining({ liveText: "replacement" }),
			expect.objectContaining({ liveText: "" }),
			expect.objectContaining({ liveText: undefined }),
		]);
	});
});

describe("AcpHandler bash output", () => {
	it("accumulates terminal_output deltas into liveText until the call ends", async () => {
		const subject = handler();
		const updates: unknown[] = [];
		subject.onSessionUpdate((update) => updates.push(update));
		const send = (status: string, data?: string) =>
			subject.sessionUpdate({
				sessionId: "session-1",
				update: {
					sessionUpdate: "tool_call_update",
					toolCallId: "bash-1",
					status,
					_meta: data ? { terminal_output: { terminal_id: "bash-1", data } } : {},
				} as acp.SessionNotification["update"],
			});
		await send("in_progress", "cat: ");
		await send("failed", "missing: No such file");
		await send("failed");
		expect(updates).toEqual([
			expect.objectContaining({ liveText: "cat: " }),
			expect.objectContaining({ liveText: "cat: missing: No such file" }),
			expect.objectContaining({ liveText: undefined }),
		]);
	});

	it("prefers text content and ignores output while replaying history", async () => {
		let replaying = false;
		const subject = handler(() => replaying);
		const updates: unknown[] = [];
		subject.onSessionUpdate((update) => updates.push(update));
		const base = {
			sessionUpdate: "tool_call_update",
			toolCallId: "bash-2",
			_meta: { terminal_output: { terminal_id: "bash-2", data: "stream" } },
		};
		await subject.sessionUpdate({
			sessionId: "session-1",
			update: {
				...base,
				content: [{ type: "content", content: { type: "text", text: "text" } }],
			} as acp.SessionNotification["update"],
		});
		replaying = true;
		await subject.sessionUpdate({
			sessionId: "session-1",
			update: base as acp.SessionNotification["update"],
		});
		expect(updates).toEqual([
			expect.objectContaining({ liveText: "text" }),
			expect.objectContaining({ liveText: undefined }),
		]);
	});
});

describe("AcpHandler Pi activity metadata", () => {
	it("forwards validated versioned activity without adding chat text", async () => {
		const subject = handler();
		const updates: unknown[] = [];
		subject.onSessionUpdate((update) => updates.push(update));

		// ACP deliberately permits vendor metadata. Cast only at the SDK
		// boundary so the production handler still validates every field.
		const notification = {
			sessionId: "session-1",
			update: {
				sessionUpdate: "session_info_update",
				_meta: {
					piAcp: {
						activity: {
							version: 1,
							state: "running",
							label: "Running browser",
							active: true,
							timestamp: "2026-07-23T12:00:00.000Z",
						},
					},
				},
			},
		} as unknown as acp.SessionNotification;

		await subject.sessionUpdate(notification);

		expect(updates).toEqual([
			{
				type: "session_info_update",
				sessionId: "session-1",
				title: undefined,
				updatedAt: undefined,
				activity: {
					version: 1,
					state: "running",
					label: "Running browser",
					active: true,
					timestamp: "2026-07-23T12:00:00.000Z",
				},
			},
		]);
	});

	it("drops malformed activity metadata", async () => {
		const subject = handler();
		const updates: unknown[] = [];
		subject.onSessionUpdate((update) => updates.push(update));

		await subject.sessionUpdate({
			sessionId: "session-1",
			update: {
				sessionUpdate: "session_info_update",
				_meta: {
					piAcp: {
						activity: {
							version: 99,
							state: "running",
							label: "Untrusted",
							active: "yes",
						},
					},
				},
			},
		} as unknown as acp.SessionNotification);

		expect(updates).toEqual([
			{
				type: "session_info_update",
				sessionId: "session-1",
				title: undefined,
				updatedAt: undefined,
				activity: undefined,
			},
		]);
	});

	it("forwards a validated providerError", async () => {
		const subject = handler();
		const updates: Array<Record<string, unknown>> = [];
		subject.onSessionUpdate((update) =>
			updates.push(update as unknown as Record<string, unknown>),
		);

		await subject.sessionUpdate({
			sessionId: "session-1",
			update: {
				sessionUpdate: "session_info_update",
				_meta: {
					piAcp: {
						providerError: {
							version: 1,
							message: "429 session usage limit",
							timestamp: "2026-12-01T12:00:00.000Z",
						},
					},
				},
			},
		} as unknown as acp.SessionNotification);

		expect(updates[0]?.["providerError"]).toEqual({
			version: 1,
			message: "429 session usage limit",
			timestamp: "2026-12-01T12:00:00.000Z",
		});
	});

	it("drops a malformed providerError", async () => {
		const subject = handler();
		const updates: Array<Record<string, unknown>> = [];
		subject.onSessionUpdate((update) =>
			updates.push(update as unknown as Record<string, unknown>),
		);

		await subject.sessionUpdate({
			sessionId: "session-1",
			update: {
				sessionUpdate: "session_info_update",
				_meta: { piAcp: { providerError: { version: 2, message: 42 } } },
			},
		} as unknown as acp.SessionNotification);

		expect(updates[0]?.["providerError"]).toBeUndefined();
	});
});
