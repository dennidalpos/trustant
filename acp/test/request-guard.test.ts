import { describe, expect, it } from "vitest";
import { isTrustedRequest } from "../server/request-guard";

describe("isTrustedRequest", () => {
	const proxied = {
		host: "127.0.0.1:4096",
		"x-forwarded-host": "truacp.127.0.0.1.nip.io:8910",
	};

	it("accepts the page served through the Trustant proxy", () => {
		expect(
			isTrustedRequest(
				{ ...proxied, origin: "http://truacp.127.0.0.1.nip.io:8910" },
				true,
			),
		).toBe(true);
		expect(
			isTrustedRequest({ ...proxied, "sec-fetch-site": "same-origin" }, true),
		).toBe(true);
	});

	it("accepts a non-browser client on loopback", () => {
		expect(isTrustedRequest({ host: "localhost:4096" }, true)).toBe(true);
	});

	it("refuses another origin", () => {
		expect(
			isTrustedRequest({ ...proxied, origin: "http://evil.example" }, true),
		).toBe(false);
		expect(
			isTrustedRequest({ ...proxied, "sec-fetch-site": "same-site" }, true),
		).toBe(false);
		expect(
			isTrustedRequest(
				{ host: "127.0.0.1:4096", origin: "http://evil.example" },
				true,
			),
		).toBe(false);
		expect(isTrustedRequest({ ...proxied, origin: "null" }, true)).toBe(false);
	});

	it("refuses a rebound name when bound to loopback", () => {
		const rebound = {
			host: "evil.example:4096",
			origin: "http://evil.example:4096",
			"sec-fetch-site": "same-origin",
		};
		expect(isTrustedRequest(rebound, true)).toBe(false);
		expect(isTrustedRequest(rebound, false)).toBe(true);
	});
});
