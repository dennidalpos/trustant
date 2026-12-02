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

export interface DiagnosticTurn {
	kind: string;
	id: string;
	title?: string;
	status?: string;
	text?: string;
}

interface McpBlockRule {
	pattern: RegExp;
	reason: string;
	step: string;
}

/**
 * WHY: when Pi's MCP adapter blocks a server, the assistant loses its deploy,
 * secret and action tools but keeps talking, so the user sees a quiet or
 * wasted turn with no hint of the cause. The adapter's own wording is matched
 * here so the editor can say what is blocked and who must act.
 */
const MCP_BLOCK_RULES: McpBlockRule[] = [
	{
		pattern: /blocked by project trust/i,
		reason: "Pi has not trusted this project, so it blocks the project's MCP servers.",
		step: "Relaunch the app from Trustant; if it persists, the project trust decision must be taken outside the chat.",
	},
	{
		pattern: /project server approval required/i,
		reason: "Pi is waiting for approval of the project's MCP servers.",
		step: "Approve the project servers outside the chat, then start a new session (+).",
	},
	{
		pattern:
			/mcp[^\n]{0,80}(not connected|failed to connect|connection (refused|failed)|unavailable)/i,
		reason: "An MCP server did not connect.",
		step: "Check the tool error below, then relaunch the app or start a new session (+).",
	},
];

/** Notice for the first MCP block found in the tool output of this session. */
export function mcpBlockNotice(texts: Iterable<string>): string {
	for (const text of texts) {
		for (const rule of MCP_BLOCK_RULES) {
			if (rule.pattern.test(text)) {
				return `MCP tools are not available: ${rule.reason} The assistant cannot deploy or add secrets until this is fixed. ${rule.step}`;
			}
		}
	}
	return "";
}

const ERROR_EXCERPT_CHARS = 200;

function excerpt(text: string): string {
	const flat = text.replace(/\s+/g, " ").trim();
	return flat.length > ERROR_EXCERPT_CHARS
		? `${flat.slice(0, ERROR_EXCERPT_CHARS)}…`
		: flat;
}

/**
 * WHY: a turn can end without any assistant text (a blocked tool, a model
 * that returned nothing). The chat then looks like the message was lost. The
 * notice says the turn ended silently and shows the last failed tool and its
 * output so the cause is visible without reading logs.
 *
 * Slash commands such as /compact legitimately answer with no text and are
 * skipped, as is a turn that is still running.
 */
export function silentTurnNotice(
	turns: readonly DiagnosticTurn[],
	toolText: ReadonlyMap<string, string>,
	running: boolean,
): string {
	if (running) return "";
	let lastUser = -1;
	for (let i = turns.length - 1; i >= 0; i--) {
		if (turns[i].kind === "user") {
			lastUser = i;
			break;
		}
	}
	if (lastUser < 0) return "";
	if ((turns[lastUser].text ?? "").trim().startsWith("/")) return "";

	const after = turns.slice(lastUser + 1);
	if (after.some((t) => t.kind === "assistant" && (t.text ?? "").trim())) {
		return "";
	}
	if (after.some((t) => t.kind === "shell")) return "";

	const failed = [...after]
		.reverse()
		.find((t) => t.kind === "tool" && (t.status ?? "").toLowerCase() === "failed");
	if (failed) {
		const output = excerpt(toolText.get(failed.id) ?? "");
		return `The assistant ended the turn without a reply. The last failed step was "${failed.title ?? "a tool"}"${output ? `: ${output}` : "."}`;
	}
	return after.some((t) => t.kind === "tool")
		? "The assistant ended the turn without a reply after running tools. Ask it for a summary, or check the steps above."
		: "The assistant ended the turn without a reply and ran no tool. Send the message again or start a new session (+).";
}
