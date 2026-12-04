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

export interface PendingPermission {
	requestId: string;
	title: string;
	options: { optionId: string; name: string }[];
}

/**
 * Requests waiting for an answer, oldest first; the chat shows the first one.
 *
 * WHY: an agent can ask for several permissions at once. Keeping only the
 * latest one hid the others, and the turn then waited for answers that could
 * no longer be given.
 */
export function enqueuePermission(
	queue: PendingPermission[],
	request: PendingPermission,
): PendingPermission[] {
	return queue.some((entry) => entry.requestId === request.requestId)
		? queue
		: [...queue, request];
}

/** Drop a request that was answered or cancelled. */
export function dequeuePermission(
	queue: PendingPermission[],
	requestId: string,
): PendingPermission[] {
	return queue.filter((entry) => entry.requestId !== requestId);
}
