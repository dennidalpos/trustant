// Copyright 2025-2026 Nuvolaris Inc
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Trustant MCP App shim (spec/22-mcpserver.md), first in <head> of the page
// app_show builds. In an MCP App host it speaks the ui/* protocol over
// postMessage, sends the app's own fetch() calls to the app_fetch tool and
// replaces the page when Trustant built a new one. Outside a frame it does nothing.
(() => {
  const VERSION = "__TRUSTANT_BUNDLE_VERSION__";
  if (window.__trustant) {
    // The page was replaced by the live reload: the window and the first shim
    // survive, but document.open removed its listeners.
    window.__trustant.attach(VERSION);
    return;
  }
  if (window.parent === window) return;

  const PROTOCOL = "2026-01-26";
  const BASE = "http://app.invalid/";
  // Claude Desktop's Code tab shows the page but refuses its tool calls
  // (anthropics/claude-code#106708).
  const UNSUPPORTED =
    "This view cannot reach Trustant from here: open Trustant from a Chat or Cowork session of Claude Desktop, not the Code tab.";
  const PIECE_MS = 15000;
  // app_version does not wait for the build, so an answer this late is lost.
  const VERSION_MS = 10000;

  let version = VERSION;
  let unsupported = false;

  // --- The sandbox gives the page the origin "null" and the address
  // about:srcdoc, which is no base for a URL: routers throw on it.
  if (location.origin === "null") {
    const RealURL = window.URL;
    const fix = (base) => (String(base) === "null" || /^about:/i.test(String(base)) ? BASE : base);
    const args = (list) => (list.length > 1 && list[1] !== undefined ? [list[0], fix(list[1])] : [list[0]]);
    window.URL = class URL extends RealURL {
      constructor(...list) {
        super(...args(list));
      }
      static canParse(...list) {
        return RealURL.canParse ? RealURL.canParse(...args(list)) : true;
      }
      static parse(...list) {
        try {
          return new window.URL(...list);
        } catch {
          return null;
        }
      }
    };
  }

  // --- The same sandbox refuses localStorage and sessionStorage: reading them
  // throws, and an app that does it while starting draws nothing. They are kept in
  // memory instead, until the view is closed.
  function memoryStorage() {
    const items = new Map();
    const methods = {
      getItem: (key) => items.get(String(key)) ?? null,
      setItem: (key, value) => void items.set(String(key), String(value)),
      removeItem: (key) => void items.delete(String(key)),
      clear: () => items.clear(),
      key: (index) => [...items.keys()][index] ?? null,
      get length() {
        return items.size;
      },
    };
    // Apps also write localStorage.name and list the keys.
    return new Proxy(methods, {
      get: (target, key) => (key in target ? target[key] : items.get(key)),
      set: (target, key, value) => Boolean(items.set(String(key), String(value))),
      has: (target, key) => key in target || items.has(key),
      deleteProperty: (target, key) => items.delete(key) || true,
      ownKeys: () => [...items.keys()],
      getOwnPropertyDescriptor: (target, key) =>
        items.has(key) ? { value: items.get(key), writable: true, enumerable: true, configurable: true } : undefined,
    });
  }
  for (const name of ["localStorage", "sessionStorage"]) {
    try {
      if (window[name]) continue;
    } catch {
      // refused
    }
    Object.defineProperty(window, name, { configurable: true, value: memoryStorage() });
  }

  // --- The frame must never navigate: the host removes it. A srcdoc page
  // resolves relative addresses against its parent, so only fragments are kept.
  for (const name of ["pushState", "replaceState"]) {
    const real = history[name];
    history[name] = function (state, title, url) {
      if (url === undefined || url === null) return real.call(history, state, title);
      const text = String(url);
      const hash = text.indexOf("#");
      const here = location.href.split("#")[0];
      return real.call(history, state, title, hash >= 0 ? here + text.slice(hash) : here);
    };
  }
  // A sandbox without allow-forms drops a submission before its event, so the
  // form gets the event here. Enter in a field clicks the button too.
  function submit(form, submitter) {
    if (!form.noValidate && !submitter?.formNoValidate && !form.reportValidity()) return;
    form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true, submitter }));
  }
  HTMLFormElement.prototype.requestSubmit = function (submitter = null) {
    submit(this, submitter);
  };
  function onClick(event) {
    if (event.defaultPrevented || event.button !== 0) return;
    const button = event.target?.closest?.("button, input");
    if (button?.form && (button.type === "submit" || button.type === "image")) {
      event.preventDefault();
      submit(button.form, button);
      return;
    }
    const link = event.target?.closest?.("a[href]");
    if (!link) return;
    const href = link.getAttribute("href");
    event.preventDefault();
    if (href.startsWith("#")) location.hash = href.slice(1);
    else if (/^(https?:|mailto:)/i.test(href)) request("ui/open-link", { url: href }).catch(() => {});
  }
  function onSubmit(event) {
    if (!event.defaultPrevented) event.preventDefault();
  }

  // --- JSON-RPC with the host ---
  const pending = new Map();
  let sequence = 0;
  const send = (message) => window.parent.postMessage({ jsonrpc: "2.0", ...message }, "*");
  const notify = (method, params = {}) => send({ method, params });
  // A host may lose an answer. With a limit the call is then given up and
  // forgotten, so a late answer finds nothing to do.
  function request(method, params = {}, limit = 0) {
    return new Promise((resolve, reject) => {
      const id = `trustant-${++sequence}`;
      let timer;
      const settle = (done) => (value) => {
        clearTimeout(timer);
        done(value);
      };
      pending.set(id, { resolve: settle(resolve), reject: settle(reject), method });
      if (limit) {
        timer = setTimeout(() => {
          pending.delete(id);
          reject(new Error("no answer from the host"));
        }, limit);
      }
      send({ id, method, params });
    });
  }
  function onMessage(event) {
    const message = event.data;
    if (event.source !== window.parent || message?.jsonrpc !== "2.0" || message.id === undefined || message.id === null) return;
    if (message.method) {
      send({ id: message.id, result: {} }); // ping, ui/resource-teardown
      return;
    }
    const call = pending.get(message.id);
    if (!call) return;
    pending.delete(message.id);
    if (!message.error) {
      call.resolve(message.result);
      return;
    }
    if (call.method === "tools/call" && (message.error.code === -32601 || /IPC not available/i.test(message.error.message || ""))) {
      unsupported = true;
      banner(UNSUPPORTED);
      call.reject(new Error(UNSUPPORTED));
      return;
    }
    call.reject(new Error(message.error.message || "MCP host error"));
  }

  const text = (result) =>
    (result?.content || [])
      .filter((item) => item.type === "text")
      .map((item) => item.text)
      .join("\n");
  async function tool(name, args = {}, limit = 0) {
    await ready;
    if (unsupported) throw new Error(UNSUPPORTED);
    const result = await request("tools/call", { name, arguments: args }, limit);
    if (result?.isError) throw new Error(text(result) || `${name} failed`);
    return result;
  }
  const structured = (result) => result?.structuredContent || JSON.parse(text(result));

  // --- fetch() of the app's own addresses ---
  function toBase64(buffer) {
    const bytes = new Uint8Array(buffer);
    let out = "";
    for (let i = 0; i < bytes.length; i += 0x8000) out += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
    return btoa(out);
  }
  const fromBase64 = (data) => Uint8Array.from(atob(data || ""), (c) => c.charCodeAt(0));

  // localPath is the path of an address the app itself serves, or null.
  function localPath(address) {
    let url;
    try {
      url = new window.URL(address, BASE);
    } catch {
      return null;
    }
    const own = url.origin === new window.URL(BASE).origin || (url.origin === location.origin && url.origin !== "null");
    return own ? url.pathname + url.search : null;
  }

  const realFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const given = input instanceof Request ? input : null;
    const path = localPath(given ? given.url : String(input));
    if (path === null) return realFetch(input, init);
    const method = (init.method || given?.method || "GET").toUpperCase();
    const headers = new Headers(init.headers || given?.headers);
    const args = { method, path };
    try {
      if (method !== "GET" && method !== "HEAD") {
        let body = null;
        if (init.body !== undefined && init.body !== null) {
          const wrapped = new Response(init.body);
          const type = wrapped.headers.get("content-type");
          if (type && !headers.has("content-type")) headers.set("content-type", type);
          body = await wrapped.arrayBuffer();
        } else if (given) {
          body = await given.arrayBuffer();
        }
        if (body?.byteLength) args.body = toBase64(body);
      }
      args.headers = Object.fromEntries(headers);
      const answer = structured(await tool("app_fetch", args));
      const empty = method === "HEAD" || [204, 205, 304].includes(answer.status);
      return new Response(empty ? null : fromBase64(answer.body), {
        status: answer.status,
        statusText: answer.statusText || "",
        headers: answer.headers || {},
      });
    } catch (error) {
      throw new TypeError(`Failed to fetch ${path}: ${error.message}`);
    }
  };

  function banner(message, id = "trustant-banner") {
    if (!document.body || document.getElementById(id)) return;
    const box = document.createElement("div");
    box.id = id;
    box.textContent = message;
    box.style.cssText =
      "position:fixed;left:0;right:0;top:0;z-index:2147483647;padding:8px 12px;" +
      "background:#1f2937;color:#fff;font:13px system-ui,sans-serif;text-align:center";
    document.body.appendChild(box);
  }

  // --- Live reload: megabytes may not fit one tool result, so the page comes in
  // pieces. A piece the host loses is asked again.
  async function piece(offset) {
    for (let left = 2; ; left--) {
      try {
        return await tool("app_bundle", { offset }, PIECE_MS);
      } catch (error) {
        if (unsupported || left === 0) throw error;
      }
    }
  }
  async function loadPage(wanted) {
    let page = "";
    let offset = 0;
    do {
      const result = await piece(offset);
      const { next, version: found } = structured(result);
      if (found !== wanted) return null; // built again meanwhile: the next poll sees it
      page += text(result);
      offset = next;
    } while (offset);
    return page;
  }
  let polling = false;
  async function poll() {
    if (polling || unsupported) return;
    polling = true;
    try {
      // With no limit one lost answer would leave polling set for good.
      const latest = structured(await tool("app_version", {}, VERSION_MS)).version;
      if (latest && latest !== version) {
        const page = await loadPage(latest).catch(() => {
          banner("The app changed: ask the agent to run app_show.");
          return null;
        });
        if (page) {
          version = latest;
          document.open();
          document.write(page);
          document.close();
        }
      }
    } catch {
      // No app, or the host is busy: the next poll tries again.
    } finally {
      polling = false;
    }
  }

  // An app that throws while starting leaves an empty page: say what happened. The
  // message goes if the app draws after all.
  const FAILURE = "trustant-failure";
  let failure = "";
  function onError(event) {
    const error = event.error || event.reason;
    failure ||= String(error?.message || event.message || error || "unknown error");
  }
  function reportFailure() {
    if (!failure || !document.body) return;
    const drawn = [...document.body.children].some((child) => !child.id.startsWith("trustant-") && child.offsetHeight > 0);
    if (drawn) document.getElementById(FAILURE)?.remove();
    else banner(`The app stopped with an error: ${failure}. Ask the agent to fix it.`, FAILURE);
  }

  // Inline hosts size the frame from its content.
  let width = 0;
  let height = 0;
  function reportSize() {
    const root = document.documentElement;
    if (!root || (root.scrollWidth === width && root.scrollHeight === height)) return;
    width = root.scrollWidth;
    height = root.scrollHeight;
    notify("ui/notifications/size-changed", { width, height });
  }

  let timers = [];
  function attach(newVersion) {
    version = newVersion;
    for (const [type, listener] of [
      ["message", onMessage],
      ["click", onClick],
      ["submit", onSubmit],
      ["error", onError],
      ["unhandledrejection", onError],
    ]) {
      window.removeEventListener(type, listener);
      window.addEventListener(type, listener);
    }
    failure = "";
    timers.forEach(clearInterval);
    timers = [setInterval(reportSize, 200), setInterval(reportFailure, 200), setInterval(poll, 2000)];
  }
  window.__trustant = { attach };
  attach(VERSION);

  const ready = request("ui/initialize", {
    protocolVersion: PROTOCOL,
    appInfo: { name: "trustant-app", version: VERSION || "0" },
    appCapabilities: { availableDisplayModes: ["inline", "fullscreen"] },
  }).then(() => notify("ui/notifications/initialized"));
  ready.catch(() => {}); // each tool call reports it
})();
