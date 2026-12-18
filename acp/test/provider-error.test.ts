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
	classifyProviderError,
	classifySendError,
} from "../web/provider-error";

describe("classifyProviderError", () => {
	it("recognises the Ollama session usage limit 429", () => {
		const n = classifyProviderError(
			'429 {"error":"you (user) have reached your session usage limit, upgrade for higher limits"}',
		);
		expect(n?.kind).toBe("usage_limit");
		expect(n?.title).toBe("Ollama session usage limit reached");
		expect(n?.detail).toContain("session usage limit");
	});

	it("recognises other quota errors as a generic usage limit", () => {
		const n = classifyProviderError("insufficient_quota: please top up");
		expect(n?.kind).toBe("usage_limit");
		expect(n?.title).toBe("Provider usage limit reached");
	});

	it.each([
		"fetch failed",
		"connect ECONNREFUSED 127.0.0.1:11434",
		"getaddrinfo ENOTFOUND ollama.example",
		"401 Unauthorized",
		"403 forbidden",
		"Invalid API key provided",
		"Request timed out",
	])("treats %s as not connected", (msg) => {
		expect(classifyProviderError(msg)?.kind).toBe("not_connected");
	});

	it("keeps a plain rate limit or unknown error as other", () => {
		expect(classifyProviderError("429 Too Many Requests")?.kind).toBe(
			"other",
		);
		expect(classifyProviderError("500 boom")?.title).toBe("Provider error");
	});

	it("returns null for an empty message", () => {
		expect(classifyProviderError("   ")).toBeNull();
	});
});

describe("classifySendError", () => {
	it("only surfaces connection, auth and quota failures", () => {
		expect(classifySendError("401 Unauthorized")?.kind).toBe(
			"not_connected",
		);
		expect(classifySendError("session usage limit")?.kind).toBe(
			"usage_limit",
		);
		expect(classifySendError("Session not found")).toBeNull();
	});
});
