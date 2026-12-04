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
import { PermissionManager } from "../src/acp/permission-handler";
import type { SessionUpdate } from "../src/types/session";
import {
	dequeuePermission,
	enqueuePermission,
	type PendingPermission,
} from "../web/permission-queue";

function request(toolCallId: string) {
	return {
		sessionId: "s",
		toolCall: { toolCallId, title: toolCallId },
		options: [{ optionId: "yes", name: "Allow", kind: "allow_once" as const }],
	};
}

/** Follow the updates the way ChatApp does. */
function chat() {
	let queue: PendingPermission[] = [];
	const onSessionUpdate = (u: SessionUpdate) => {
		if (u.type !== "tool_call" && u.type !== "tool_call_update") return;
		const permission = u.permissionRequest;
		if (!permission) return;
		if (permission.isCancelled || permission.selectedOptionId) {
			queue = dequeuePermission(queue, permission.requestId);
		} else if (u.type === "tool_call") {
			queue = enqueuePermission(queue, {
				requestId: permission.requestId,
				title: u.title ?? "",
				options: permission.options,
			});
		}
	};
	return { shown: () => queue[0], size: () => queue.length, onSessionUpdate };
}

describe("permission queue", () => {
	it("shows simultaneous requests one after the other until all are answered", async () => {
		const view = chat();
		const manager = new PermissionManager(view, false);
		const first = manager.request(request("first"));
		const second = manager.request(request("second"));

		expect(view.shown()?.title).toBe("first");
		manager.respond(view.shown()!.requestId, "yes");
		await expect(first).resolves.toMatchObject({ outcome: { optionId: "yes" } });

		expect(view.shown()?.title).toBe("second");
		manager.respond(view.shown()!.requestId, "yes");
		await expect(second).resolves.toMatchObject({ outcome: { optionId: "yes" } });
		expect(view.shown()).toBeUndefined();
	});

	it("is empty after Stop cancelled every request", async () => {
		const view = chat();
		const manager = new PermissionManager(view, false);
		const pending = [manager.request(request("a")), manager.request(request("b"))];
		expect(view.size()).toBe(2);
		manager.cancelAll();
		await Promise.all(pending);
		expect(view.size()).toBe(0);
	});

	it("ignores a request that is already queued", () => {
		const entry: PendingPermission = { requestId: "1", title: "x", options: [] };
		const queue = enqueuePermission([], entry);
		expect(enqueuePermission(queue, entry)).toBe(queue);
	});
});
