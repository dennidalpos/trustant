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
import { extname } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";
import { inline, openView, read } from "./mcp-host.mjs";

// The workbench and apps views (spec/22-mcpserver.md) and the Data panel of the
// web workbench, which shows the same page (spec/23-browsers.md).
const page_ = (name) => read(name).replace("<!--TRUSTANT-BRIDGE-->", inline(read("bridge.js").replace("__TRUSTANT_VIEW_KEY__", "the-key")));
const base64 = (text) => Buffer.from(text).toString("base64");
const browsers = [
  { id: "postgres", title: "PostgreSQL", available: true },
  { id: "redis", title: "Redis", available: true },
  { id: "milvus", title: "Milvus", available: false, reason: "Milvus is not enabled for this app" },
  { id: "web", title: "Web files", available: true },
  { id: "data", title: "Data files", available: true },
];

// functions answers view_call, and app_workbench opens the view on tab.
const app = "demoapp";
const workbench = (functions) => ({
  view_call: ({ key, app: target, name, arguments: args }) => {
    if (key !== "the-key") throw new Error("no key");
    if (target !== app) throw new Error(`called on ${target}`);
    if (!functions[name]) throw new Error(`unexpected ${name}`);
    return functions[name](args);
  },
});
const named = (seen, name) => seen.calls.filter((call) => call.arguments?.name === name).map((call) => call.arguments.arguments);

test("the PostgreSQL browser shows tables, sorts and confirms a write", async ({ page }) => {
  const columns = [{ name: "id", type: "int4" }, { name: "note", type: "text" }];
  const { seen, view } = await openView(page, page_("workbench.html"), workbench({
    pg_schema: () => ({ tables: [{ schema: "public", name: "orders", kind: "table", rows: "2" }] }),
    pg_rows: ({ offset }) => ({ columns, rows: [["1", null], ["2", "<b>x</b>"]], offset }),
    pg_columns: () => ({ columns: [{ name: "id", type: "integer", nullable: false, default: null, primary_key: true }] }),
    pg_query: ({ sql, write }) => {
      if (!write && /update/i.test(sql)) throw new Error("read-only");
      return { columns: [], rows: [], command: "UPDATE 2", elapsed_ms: 3, committed: write };
    },
  }), { app, tab: "postgres", browsers });
  await expect(view.getByRole("tab", { name: "PostgreSQL" })).toHaveAttribute("aria-selected", "true");
  await view.getByRole("button", { name: /orders/ }).click();
  await expect(view.getByText("NULL")).toBeVisible();
  await expect(view.getByText("<b>x</b>")).toBeVisible();
  await view.getByRole("button", { name: "note", exact: true }).click();
  await expect(view.getByRole("button", { name: "note ↑" })).toBeVisible();
  await view.getByRole("button", { name: "note ↑" }).click();
  await expect(view.getByRole("button", { name: "note ↓" })).toBeVisible();
  expect(named(seen, "pg_rows").at(-1)).toMatchObject({ order: "note", desc: true });
  await view.getByRole("button", { name: "Columns" }).click();
  await expect(view.getByText("primary")).toBeVisible();

  await view.getByRole("button", { name: "SQL" }).click();
  await view.getByRole("textbox", { name: "SQL" }).fill("update orders set note = ''");
  await view.getByRole("textbox", { name: "SQL" }).press("Control+Enter");
  await expect(view.getByRole("alert")).toContainText("read-only");
  await view.getByLabel("Allow writes").check();
  await view.getByRole("button", { name: "Run" }).click();
  await view.getByRole("button", { name: "Cancel" }).click();
  expect(named(seen, "pg_query")).toHaveLength(1);
  await view.getByRole("button", { name: "Run" }).click();
  await view.locator("#yes").click();
  await expect(view.getByText("UPDATE 2 · 3 ms · saved")).toBeVisible();

  await view.getByRole("tab", { name: "Milvus" }).click();
  await expect(view.getByRole("tabpanel")).toHaveText("Milvus is not enabled for this app");
});

test("the Redis browser edits, creates and deletes a key", async ({ page }) => {
  const keys = { "user:1": "Ada" };
  const { seen, view } = await openView(page, page_("workbench.html"), workbench({
    redis_scan: () => ({ prefix: "demoapp:", keys: Object.keys(keys).map((key) => ({ key, type: "string", ttl_ms: -1 })), cursor: "0", done: true }),
    redis_get: ({ key }) => ({ key, type: "string", ttl_ms: -1, length: keys[key].length, value: keys[key], truncated: false }),
    redis_set: ({ key, value }) => { keys[key] = value; return {}; },
    redis_del: ({ key }) => { delete keys[key]; return {}; },
  }), { app, tab: "redis", browsers });
  await view.getByRole("button", { name: /user:1/ }).click();
  await view.getByLabel("Value").fill("Grace");
  await view.getByRole("button", { name: "Save" }).click();
  await expect(view.getByRole("status")).toContainText("Saved.");
  expect(named(seen, "redis_set")).toEqual([{ key: "user:1", value: "Grace" }]);

  await view.getByRole("button", { name: "New key" }).click();
  await view.getByLabel("Key", { exact: true }).fill("demoapp:user:2"); // the prefix is typed too
  await view.getByLabel("Value").fill("Linus");
  await view.getByRole("button", { name: "Create" }).click();
  await expect(view.getByRole("heading", { name: "user:2" })).toBeVisible();
  expect(named(seen, "redis_set").at(-1)).toEqual({ key: "user:2", value: "Linus", ttl: 0, create: true });

  await view.getByRole("button", { name: "Delete" }).click();
  expect(named(seen, "redis_del")).toHaveLength(0);
  await view.locator("#yes").click();
  await expect(view.getByText("Deleted user:2.")).toBeVisible();
  await expect(view.getByRole("button", { name: /user:2/ })).toHaveCount(0);
});

test("the file browser reads an object in parts, uploads and deletes", async ({ page }) => {
  const pixel = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==", "base64");
  const objects = { "docs/logo.png": [pixel, "image/png"], "docs/a.txt": [Buffer.from("perché"), "text/plain"] };
  const { seen, view } = await openView(page, page_("workbench.html"), workbench({
    s3_list: ({ prefix }) => prefix
      ? { folders: [], objects: Object.entries(objects).map(([key, [data]]) => ({ key, size: data.length })) }
      : { folders: ["docs/"], objects: [] },
    s3_read: ({ key, offset }) => {
      const [data, type] = objects[key];
      return { offset, size: data.length, content_type: type, data: data.subarray(offset, offset + 40).toString("base64") };
    },
    s3_upload: ({ key, data }) => { objects[key] = [Buffer.from(data, "base64"), "text/plain"]; return {}; },
    s3_delete: ({ key }) => { delete objects[key]; return {}; },
  }), { app, tab: "data", browsers });
  await view.getByRole("button", { name: "docs/" }).click();
  await view.getByRole("button", { name: /logo\.png/ }).click();
  await expect.poll(() => view.getByAltText("docs/logo.png").evaluate((image) => image.naturalWidth)).toBe(1);
  await view.getByRole("button", { name: /a\.txt/ }).click();
  await expect(view.getByText("perché")).toBeVisible();

  await view.locator('input[type="file"]').setInputFiles({ name: "b.txt", mimeType: "text/plain", buffer: Buffer.from("new") });
  await view.locator("#yes").click();
  await expect(view.getByRole("status")).toContainText("Uploaded 1 file.");
  expect(named(seen, "s3_upload")).toEqual([{ bucket: "data", key: "docs/b.txt", data: base64("new"), content_type: "text/plain" }]);
  await view.getByRole("button", { name: /b\.txt/ }).click();
  await view.getByRole("button", { name: "Delete" }).click();
  await view.locator("#yes").click();
  await expect(view.getByText("Deleted docs/b.txt.")).toBeVisible();
});

test("the API and Code tabs call a function and save a file", async ({ page }) => {
  let failing = true;
  const { seen, view } = await openView(page, page_("workbench.html"), workbench({
    api_list: () => {
      if (failing) { failing = false; throw new Error("not checked out"); }
      return { functions: [{ action: "v1/hello", url: "http://demoapp.example.test/api/my/v1/hello" }] };
    },
    api_fetch: () => ({ status: 200, statusText: "OK", headers: { "content-type": "application/json" }, body: base64('{"ok":true}') }),
    code_list: ({ path }) => ({ files: path ? [{ path: "packages/a.py", size: 3 }] : [{ path: "packages", dir: true }, { path: ".mcp.json", size: 2 }] }),
    code_read: ({ path }) => ({ path, text: "a\r\nb", read_only: path === ".mcp.json" }),
    code_write: () => ({ message: "Saved packages/a.py.", problem: "the deploy failed" }),
  }), { app, tab: "api", browsers });
  await expect(view.getByRole("alert")).toHaveText("not checked out");
  await view.getByRole("tab", { name: "API" }).click();
  await view.getByRole("button", { name: "v1/hello" }).click();
  await view.getByLabel("Method").selectOption("POST");
  await view.getByLabel("Path and query after the function").fill("?x=1");
  await view.getByLabel("Body").fill('{"a":1}');
  await view.getByRole("button", { name: "Call" }).click();
  await expect(view.getByText('"ok": true')).toBeVisible();
  expect(named(seen, "api_fetch")).toEqual([{ method: "POST", path: "/api/my/v1/hello?x=1", headers: { "Content-Type": "application/json" }, body: base64('{"a":1}') }]);

  await view.getByRole("tab", { name: "Code" }).click();
  await view.getByRole("button", { name: ".mcp.json" }).click();
  await expect(view.getByText("Managed by Trustant")).toBeVisible();
  await view.getByRole("button", { name: "▸ packages" }).click();
  await view.getByRole("button", { name: "a.py" }).click();
  await view.getByLabel("packages/a.py").fill("a\nc");
  await view.getByRole("button", { name: "New file" }).click();
  await view.getByRole("button", { name: "Cancel" }).click(); // there is an unsaved change
  await view.getByRole("button", { name: "Save" }).click();
  await expect(view.getByRole("alert")).toContainText("the deploy failed");
  expect(named(seen, "code_write")).toEqual([{ path: "packages/a.py", content: "a\r\nc" }]);
});

test("the apps view chooses, sets variables, pushes and deletes with a second step", async ({ page }) => {
  let apps = [
    { name: "demoapp", repo: "o/one", current: true, openserverless_user: "created" },
    { name: "oldapp", repo: "", current: false, openserverless_user: "" },
  ];
  let job = { id: 0, state: "none" };
  const start = (kind, app, result) => {
    job = { id: job.id + 1, kind, app, state: "running", stage: 1, total: 3, message: "Working" };
    const started = { job: { ...job } };
    job = { ...job, state: "done", ...result };
    return started;
  };
  const functions = {
    app_variables: () => ({ variables: [
      { name: "API_KEY", matches: ["SHARED_KEY"], suggested: "SHARED_KEY", pending: true, set: false },
      { name: "MODEL", matches: [], pending: false, set: true },
      { name: "NOTE", matches: [], pending: false, set: false, default: true },
    ] }),
    app_variables_set: (_, app) => start("variables", app, { result: { message: "The variables are saved." } }),
    push_state: () => ({ repo: "o/one", account: "" }),
    push_run: (_, app) => start("push", app, { state: "failed", error: "rejected (fetch first)" }),
    app_delete: (_, app) => { apps = apps.filter((a) => a.name !== app); return start("delete", app, { result: { message: "Application deleted." } }); },
  };
  const { seen, view } = await openView(page, page_("apps.html"), {
    apps_list: () => ({ apps, current: apps.find((app) => app.current)?.name || "" }),
    apps_progress: () => ({ job }),
    app_select: ({ name }) => { apps = apps.map((app) => ({ ...app, current: app.name === name })); return {}; },
    view_call: ({ app, name, arguments: args }) => functions[name](args, app),
  });
  await view.getByRole("button", { name: "Variables demoapp" }).click();
  await expect(view.getByText("NOTE (optional)")).toBeVisible();
  await view.getByLabel("Value of MODEL").fill("m1");
  await view.getByRole("button", { name: "Save" }).click();
  await expect(view.getByText("The variables are saved.")).toBeVisible();
  expect(named(seen, "app_variables_set")).toEqual([{ choices: { API_KEY: "SHARED_KEY" }, values: { MODEL: "m1" } }]);

  await view.getByRole("button", { name: "Git Push demoapp" }).click();
  await expect(view.getByText("with the SSH key of Trustant")).toBeVisible();
  await view.getByRole("button", { name: "Commit and push" }).click();
  await expect(view.getByText("rejected (fetch first)")).toBeVisible();
  await expect.poll(() => seen.messages.at(-1)).toBe("Git Push of demoapp: failed: rejected (fetch first)");

  await view.getByRole("button", { name: "Use oldapp" }).click();
  await expect(view.getByRole("button", { name: "Use demoapp" })).toBeVisible();
  await view.getByRole("button", { name: "Delete demoapp" }).click();
  await expect(view.getByText("and its OpenServerless user with its functions")).toBeVisible();
  await expect(view.getByLabel("Delete its OpenServerless user too")).toBeHidden();
  await view.getByRole("button", { name: "Cancel" }).click();
  await view.getByRole("button", { name: "Delete oldapp" }).click();
  await view.getByLabel("Delete its OpenServerless user too").check();
  expect(named(seen, "app_delete")).toHaveLength(0);
  await view.getByRole("button", { name: "Delete the app" }).click();
  await expect(view.getByText("Application deleted.")).toBeVisible();
  await expect(view.getByRole("button", { name: "Delete oldapp" })).toHaveCount(0);
  expect(named(seen, "app_delete")).toEqual([{ confirm: "oldapp", delete_user: true }]);
});

test("the Data panel of the workbench shows the page for the open app", async ({ page }) => {
  const origin = "http://trustant.test";
  const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".png": "image/png", ".svg": "image/svg+xml", ".ico": "image/x-icon" };
  const calls = [];
  await page.context().addCookies([{ name: "NAME", value: "demoapp", url: origin }]);
  await page.route("**/*", (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === "/api/browse/view") {
      const go = readFileSync(new URL("../browse.go", import.meta.url), "utf8");
      const policy = [...go.slice(go.indexOf("browseViewCSP = ")).split("\n)")[0].matchAll(/"([^"]*)"/g)].map((part) => part[1]).join("");
      return route.fulfill({ contentType: "text/html", headers: { "Content-Security-Policy": policy }, body: page_("workbench.html") });
    }
    if (url.pathname === "/api/browse/call") {
      const call = route.request().postDataJSON();
      calls.push(call);
      const answers = {
        services: { result: { browsers } },
        pg_schema: { result: { tables: [{ schema: "public", name: "orders", kind: "table", rows: "2" }] } },
        redis_scan: { error: "Redis: LOADING" },
      };
      return route.fulfill({ json: answers[call.name] || {} });
    }
    if (url.pathname === "/api/auth/session") return route.fulfill({ json: { enabled: false } });
    if (url.pathname === "/api/active-app") return route.fulfill({ json: { current: "demoapp" } });
    if (url.pathname.startsWith("/api/git/status/")) return route.fulfill({ json: { clean: true, changed: 0, added: 0, deleted: 0 } });
    if (url.pathname === "/api/configuration") {
      return route.fulfill({ json: { provider: "private", base_url: "http://model.test/v1", models: { m: {} }, pi: { default: "m" } } });
    }
    if (url.pathname.startsWith("/api/")) return route.fulfill({ json: {} });
    return route.fulfill({ path: fileURLToPath(new URL(`../web${url.pathname}`, import.meta.url)), contentType: types[extname(url.pathname)] });
  });
  await page.goto(`${origin}/app.html`);
  const toggle = page.getByRole("button", { name: "Data", exact: true });
  await toggle.click();
  const view = page.frameLocator('iframe[title="Data"]');
  await expect(view.getByRole("button", { name: /orders/ })).toBeVisible();
  await expect(view.getByRole("tab", { name: "Code" })).toHaveCount(0);
  await view.getByRole("tab", { name: "Redis" }).click();
  await expect(view.getByRole("alert")).toHaveText("Redis: LOADING");
  expect(new Set(calls.map((call) => call.app))).toEqual(new Set(["demoapp"]));

  const theme = () => view.locator("html").evaluate((html) => html.dataset.theme);
  const before = await theme();
  await page.locator("#themeBtn").click();
  await expect.poll(theme).not.toBe(before);

  await toggle.click();
  await expect(page.locator("#dataPane")).toBeHidden();
  await toggle.click();
  await expect(view.getByRole("tab", { name: "Redis" })).toHaveAttribute("aria-selected", "true");
});
