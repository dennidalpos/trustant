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

import { readFileSync } from "node:fs";

// The pages of the MCP server (spec/22-mcpserver.md) in a stand-in for an MCP
// Apps host: a sandboxed frame without an origin, which answers over postMessage.
export const read = (name) => readFileSync(new URL(`../mcpviews/${name}`, import.meta.url), "utf8");
export const inline = (script) => `<script>${script}</script>`;

// openView shows html and answers its tool calls with tools[name](arguments),
// which returns the structured content, a whole result, or throws. opened is the
// data of the tool call that opened the view, for a host that tells it.
export async function openView(page, html, tools, opened = null) {
  const seen = { calls: [], messages: [], links: [] };
  await page.exposeFunction("hostRequest", async ({ method, params }) => {
    if (method === "ui/message") seen.messages.push(params.content[0].text);
    if (method === "ui/open-link") seen.links.push(params.url);
    if (method === "ui/initialize") return { result: { protocolVersion: params.protocolVersion, hostContext: { theme: "dark" } } };
    if (method !== "tools/call") return { result: {} };
    if (params.name !== "app_version") seen.calls.push(params);
    if (!tools[params.name]) return { error: { code: -32601, message: "Method not found" } };
    try {
      const answer = await tools[params.name](params.arguments);
      return { result: answer.content ? answer : { content: [{ type: "text", text: JSON.stringify(answer) }], structuredContent: answer } };
    } catch (error) {
      return { result: { isError: true, content: [{ type: "text", text: error.message }] } };
    }
  });
  await page.route("http://host.example.test/", (route) =>
    route.fulfill({
      contentType: "text/html",
      body: `<iframe sandbox="allow-scripts" style="width:700px;height:900px"></iframe><script>
        const frame = document.querySelector("iframe");
        const opened = ${JSON.stringify(opened)};
        addEventListener("message", async ({ source, data }) => {
          if (source !== frame.contentWindow) return;
          if (data.method === "ui/notifications/initialized" && opened) source.postMessage({ jsonrpc: "2.0", method: "ui/notifications/tool-result", params: { content: [], structuredContent: opened } }, "*");
          if (data.id === undefined || !data.method) return;
          const answer = await hostRequest({ method: data.method, params: data.params });
          source.postMessage({ jsonrpc: "2.0", id: data.id, ...answer }, "*");
        });</script>`,
    }),
  );
  await page.goto("http://host.example.test/");
  await page.locator("iframe").evaluate((frame, source) => {
    frame.srcdoc = source;
  }, html);
  return { seen, view: page.frameLocator("iframe") };
}
