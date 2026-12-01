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

/** Estimated characters per token, used only to give a rough size of streamed output. */
const CHARS_PER_TOKEN = 4;

/** Quiet time after which "last event" is shown, so normal streaming stays uncluttered. */
export const IDLE_NOTICE_SECONDS = 10;

/**
 * WHY: a slow turn and a stuck turn look the same when only an elapsed clock
 * runs. Output received so far and the time since the last update tell them
 * apart without inventing a completion percentage.
 */
export function formatTurnProgress(input: {
	receivedChars: number;
	idleSeconds: number;
}): string {
	const parts: string[] = [];
	if (input.receivedChars > 0) {
		const tokens = Math.max(
			1,
			Math.round(input.receivedChars / CHARS_PER_TOKEN),
		);
		const size = tokens >= 1000 ? `${(tokens / 1000).toFixed(1)}k` : `${tokens}`;
		parts.push(`~${size} ${tokens === 1 ? "token" : "tokens"} received`);
	}
	if (input.idleSeconds >= IDLE_NOTICE_SECONDS) {
		parts.push(`no update for ${formatQuiet(input.idleSeconds)}`);
	}
	return parts.join(" · ");
}

function formatQuiet(seconds: number): string {
	if (seconds < 60) return `${seconds}s`;
	const minutes = Math.floor(seconds / 60);
	const remainder = seconds % 60;
	return `${minutes}m ${String(remainder).padStart(2, "0")}s`;
}
