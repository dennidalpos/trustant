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

/*
 * The host of the Data panel (spec/23-browsers.md): it shows the page of the MCP
 * workbench view in a frame without an origin, and answers the calls the page
 * makes over postMessage. The app is the one the workbench page was opened for:
 * another tab can change the NAME cookie meanwhile.
 */
(function () {
	"use strict";

	function mount(container, app, theme) {
		const frame = document.createElement("iframe");
		frame.title = "Data";
		frame.className = "w-full h-full";
		// Never allow-same-origin: the page must not reach the session.
		frame.setAttribute("sandbox", "allow-scripts allow-forms allow-popups allow-downloads");
		const post = (message) => frame.contentWindow?.postMessage({ jsonrpc: "2.0", ...message }, "*");

		async function browse(name, args) {
			const response = await fetch("/api/browse/call", {
				method: "POST",
				headers: { "Content-Type": "application/json" },
				body: JSON.stringify({ app, name, arguments: args }),
			});
			const text = await response.text();
			let answer;
			try {
				answer = JSON.parse(text);
			} catch {
				answer = { error: text.trim() || `HTTP ${response.status}` };
			}
			if (answer.error || !response.ok) throw new Error(answer.error || `HTTP ${response.status}`);
			return answer.result;
		}

		// call answers a tool as the MCP server does: app_workbench says what the
		// page can show, view_call runs one of its functions.
		async function call(name, args = {}) {
			try {
				if (name === "app_workbench") {
					const { browsers } = await browse("services");
					return { content: [], structuredContent: { app, browsers, tab: "postgres", panel: true } };
				}
				if (name !== "view_call") throw new Error(`Unknown tool ${name}`);
				return { content: [], structuredContent: await browse(args.name, args.arguments) };
			} catch (error) {
				return { isError: true, content: [{ type: "text", text: error.message }] };
			}
		}

		const requests = {
			"ui/initialize": ({ protocolVersion }) => ({
				protocolVersion,
				hostInfo: { name: "trustant-workbench", version: "1" },
				hostCapabilities: {},
				hostContext: { theme: theme() },
			}),
			"tools/call": ({ name, arguments: args }) => call(name, args),
		};

		async function onMessage(event) {
			const message = event.data;
			if (!frame.contentWindow || event.source !== frame.contentWindow || message?.jsonrpc !== "2.0") return;
			if (message.method === "ui/notifications/initialized") {
				post({ method: "ui/notifications/tool-result", params: await call("app_workbench") });
			}
			if (message.id === undefined || !message.method) return;
			const answer = Object.hasOwn(requests, message.method) ? requests[message.method] : null;
			if (!answer) return post({ id: message.id, error: { code: -32601, message: "Method not found" } });
			try {
				post({ id: message.id, result: await answer(message.params || {}) });
			} catch (error) {
				post({ id: message.id, error: { code: -32603, message: error.message } });
			}
		}

		window.addEventListener("message", onMessage);
		frame.src = "/api/browse/view";
		container.replaceChildren(frame);
		return {
			setTheme: () => post({ method: "ui/notifications/host-context-changed", params: { theme: theme() } }),
		};
	}

	window.TrustantViewHost = { mount };
})();
