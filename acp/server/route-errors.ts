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

import {
	extractErrorCode,
	extractErrorMessage,
} from "../src/utils/error-utils";
import { PublicError } from "../src/utils/public-error";

/** Agents can return a whole log as an error message. */
const MAX_MESSAGE_LENGTH = 2000;

export interface RouteError {
	status: number;
	message: string;
}

/**
 * Map a route failure to the answer the browser gets, or null when the error is
 * not meant for users and only a generic message may leave the server.
 */
export function classifyRouteError(
	err: unknown,
	redact: (message: string) => string,
): RouteError | null {
	// Only an Error's own message can reach the client: stringifying any other
	// thrown value could carry a stack trace.
	if (!(err instanceof Error)) return null;

	if (err instanceof PublicError) {
		return { status: err.status, message: clean(err.message, redact) };
	}

	// JSON-RPC codes are negative numbers; Node errors carry a string code and
	// child process failures a positive exit status. The agent wrote this
	// message for its client: sign-in needed, unknown session, model errors.
	const code = extractErrorCode(err);
	if (code !== undefined && code < 0) {
		return {
			status: 502,
			message: clean(extractErrorMessage(err), redact),
		};
	}

	// Client errors: 400 for bad input, 409 for wrong lifecycle state.
	const { message } = err;
	if (/^Bad request:/.test(message)) return { status: 400, message };
	if (/^Forbidden:/.test(message)) return { status: 403, message };
	if (/^Conflict:/.test(message)) return { status: 409, message };
	if (/^Upstream:|^Partial mutation:/.test(message)) {
		return { status: 502, message };
	}
	if (/not initialized|Unknown agent|No live client/.test(message)) {
		return { status: 409, message };
	}
	return null;
}

function clean(message: string, redact: (message: string) => string): string {
	const text = redact(message).trim();
	return text.length > MAX_MESSAGE_LENGTH
		? `${text.slice(0, MAX_MESSAGE_LENGTH)}…`
		: text;
}
