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
	contextNotice,
	formatTurnProgress,
	slowTurnHint,
} from "../web/turn-progress";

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

describe("context and slow turn notices", () => {
	it("warns from 80% of the window and caps at 100%", () => {
		expect(contextNotice(79_000, 100_000)).toBe("");
		expect(contextNotice(80_000, 100_000)).toContain("Context 80% full");
		expect(contextNotice(150_000, 100_000)).toContain("Context 100% full");
		expect(contextNotice(80_000, 100_000)).toContain("/compact");
	});

	it("ignores unknown or invalid usage", () => {
		expect(contextNotice(10, 0)).toBe("");
		expect(contextNotice(-1, 100)).toBe("");
		expect(contextNotice(Number.NaN, 100)).toBe("");
	});

	it("hints at reasoning or model only for slow turns", () => {
		expect(slowTurnHint(119)).toBe("");
		expect(slowTurnHint(120)).toContain("reasoning level");
	});
});
