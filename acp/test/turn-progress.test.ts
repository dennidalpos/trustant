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
import { formatTurnProgress } from "../web/turn-progress";

describe("turn progress", () => {
	it("shows nothing before any output and while updates are fresh", () => {
		expect(formatTurnProgress({ receivedChars: 0, idleSeconds: 3 })).toBe("");
	});

	it("estimates tokens from received characters", () => {
		expect(formatTurnProgress({ receivedChars: 400, idleSeconds: 0 })).toBe(
			"~100 tokens received",
		);
		expect(formatTurnProgress({ receivedChars: 6000, idleSeconds: 0 })).toBe(
			"~1.5k tokens received",
		);
		expect(formatTurnProgress({ receivedChars: 1, idleSeconds: 0 })).toBe(
			"~1 token received",
		);
	});

	it("flags a quiet turn only after the notice threshold", () => {
		expect(formatTurnProgress({ receivedChars: 0, idleSeconds: 9 })).toBe("");
		expect(formatTurnProgress({ receivedChars: 0, idleSeconds: 45 })).toBe(
			"no update for 45s",
		);
		expect(formatTurnProgress({ receivedChars: 0, idleSeconds: 485 })).toBe(
			"no update for 8m 05s",
		);
	});

	it("combines both signals", () => {
		expect(formatTurnProgress({ receivedChars: 800, idleSeconds: 120 })).toBe(
			"~200 tokens received · no update for 2m 00s",
		);
	});
});
