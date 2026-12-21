// Copyright 2025-2026 Nuvolaris Inc
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// What a Trustant view needs of the MCP Apps protocol (spec/22-mcpserver.md),
// put into the page by the server: window.TV calls tools, tells the agent what
// happened and opens links through the host.
(() => {
  const PROTOCOL = "2026-01-26";
  // Claude Desktop's Code tab shows a view but refuses its tool calls
  // (anthropics/claude-code#106708).
  const UNSUPPORTED =
    "This view does not work here: the program that shows it does not let it call Trustant. " +
    "Open Trustant from a Chat or Cowork session of Claude Desktop, or use the Trustant web UI.";

  const pending = new Map();
  let sequence = 0;
  let unsupported = false;
  const send = (message) => window.parent.postMessage({ jsonrpc: "2.0", ...message }, "*");
  function request(method, params = {}) {
    if (window.parent === window) return Promise.reject(new Error("open this page through the Trustant MCP server"));
    return new Promise((resolve, reject) => {
      const id = `trustant-view-${++sequence}`;
      pending.set(id, { resolve, reject, method });
      send({ id, method, params });
    });
  }
  function applyTheme(context) {
    if (context?.theme === "light" || context?.theme === "dark") document.documentElement.dataset.theme = context.theme;
  }
  window.addEventListener("message", (event) => {
    const message = event.data;
    if (event.source !== window.parent || message?.jsonrpc !== "2.0") return;
    const numbered = message.id !== undefined && message.id !== null;
    if (message.method) {
      if (numbered) send({ id: message.id, result: {} }); // ping, ui/resource-teardown
      else if (message.method === "ui/notifications/host-context-changed") applyTheme(message.params);
      return;
    }
    const call = pending.get(message.id);
    if (!call) return;
    pending.delete(message.id);
    if (!message.error) {
      call.resolve(message.result);
    } else if (call.method === "tools/call" && (message.error.code === -32601 || /IPC not available/i.test(message.error.message || ""))) {
      unsupported = true;
      call.reject(new Error(UNSUPPORTED));
    } else {
      call.reject(new Error(message.error.message || "MCP host error"));
    }
  });

  const ready = request("ui/initialize", {
    protocolVersion: PROTOCOL,
    appInfo: { name: "trustant-view", version: "1" },
    appCapabilities: { availableDisplayModes: ["inline"] },
  }).then((result) => {
    applyTheme(result?.hostContext);
    send({ method: "ui/notifications/initialized", params: {} });
  });
  ready.catch(() => {}); // each call reports it

  // call runs a tool and returns its data.
  async function call(name, args = {}) {
    await ready;
    if (unsupported) throw new Error(UNSUPPORTED);
    const result = await request("tools/call", { name, arguments: args });
    const text = (result?.content || []).map((item) => item.text || "").join("\n");
    if (result?.isError) throw new Error(text || `${name} failed`);
    return result?.structuredContent || text;
  }
  // say writes to the agent as the user. Not every host takes it.
  const say = (text) =>
    ready.then(() => request("ui/message", { role: "user", content: [{ type: "text", text }] })).catch(() => {});
  const open = (url) => ready.then(() => request("ui/open-link", { url })).catch(() => {});

  // A sandbox without allow-forms drops a submission before its event, so a click
  // on the button (Enter in a field makes one too) gives the form the event.
  window.addEventListener("click", (event) => {
    const button = event.target?.closest?.("button, input");
    if (event.defaultPrevented || button?.type !== "submit" || !button.form) return;
    event.preventDefault();
    if (button.form.reportValidity()) button.form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true, submitter: button }));
  });

  let width = 0;
  let height = 0;
  setInterval(() => {
    const root = document.documentElement;
    if (root.scrollWidth === width && root.scrollHeight === height) return;
    width = root.scrollWidth;
    height = root.scrollHeight;
    send({ method: "ui/notifications/size-changed", params: { width, height } });
  }, 300);

  window.TV = { call, say, open, key: "__TRUSTANT_VIEW_KEY__" };
})();
