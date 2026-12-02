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

/**
 * The API and the WebSocket run shell commands and have no login of their own,
 * so a browser may only reach them from the page this server delivered.
 */

import type { IncomingHttpHeaders } from "http";

const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "[::1]"]);

function first(value: string | string[] | undefined): string {
	return (Array.isArray(value) ? value[0] : (value ?? "")).split(",")[0].trim();
}

function hostnameOf(host: string): string {
	try {
		return new URL(`http://${host}`).hostname;
	} catch {
		return "";
	}
}

/**
 * True when the request may use the API.
 *
 * - `loopbackOnly` (managed runtime): the Host must be a loopback name, which
 *   the Trustant proxy sets. A page that rebinds its own domain to this machine
 *   sends that domain and is refused.
 * - A browser states the relation in Sec-Fetch-Site; over plain HTTP on a remote
 *   name it does not, and the Origin is compared with the name the client used
 *   (X-Forwarded-Host behind a proxy, Host otherwise).
 * - Requests with neither header are non-browser clients.
 */
export function isTrustedRequest(
	headers: IncomingHttpHeaders,
	loopbackOnly: boolean,
): boolean {
	const host = first(headers.host);
	if (loopbackOnly && !LOOPBACK_HOSTS.has(hostnameOf(host))) return false;

	const site = first(headers["sec-fetch-site"]).toLowerCase();
	if (site) return site === "same-origin" || site === "none";

	const origin = first(headers.origin);
	if (!origin) return true;
	let originHost: string;
	try {
		originHost = new URL(origin).hostname;
	} catch {
		return false;
	}
	const used = hostnameOf(first(headers["x-forwarded-host"]) || host);
	return originHost !== "" && originHost === used;
}
