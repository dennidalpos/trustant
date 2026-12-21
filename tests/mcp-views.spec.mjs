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
import { expect, test } from "@playwright/test";

// The pages of the MCP server (spec/22-mcpserver.md) in a stand-in for an MCP
// Apps host: a sandboxed frame without an origin, which answers over postMessage.
const read = (name) => readFileSync(new URL(`../mcpviews/${name}`, import.meta.url), "utf8");
const inline = (script) => `<script>${script}</script>`;

// openView shows html and answers its tool calls with tools[name](arguments),
// which returns the structured content, a whole result, or throws.
async function openView(page, html, tools) {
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
        addEventListener("message", async ({ source, data }) => {
          if (source !== frame.contentWindow || data.id === undefined || !data.method) return;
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

const appPage = (version, body) =>
  `<!doctype html><html><head>${inline(read("shim.js").replace("__TRUSTANT_BUNDLE_VERSION__", version))}</head><body>${body}</body></html>`;

test("the app page fetches through the host and stays in its frame", async ({ page }) => {
  const { seen, view } = await openView(
    page,
    appPage(
      "v1",
      `<a href="/away">away</a> <a href="https://example.test/x">out</a> <a href="#part">part</a><form action="/x"><input name="q" value="1" aria-label="q"><button>send</button></form><p id="sent"></p>
      <p id="out"></p><script type="module">
        document.querySelector("form").onsubmit = (event) => { document.getElementById("sent").append(event.submitter.textContent + new FormData(event.target).get("q")); };
        history.pushState({}, "", "/route");
        const form = new FormData(); form.set("a", "città");
        const got = await fetch("/api/my/v1/hello?x=1", { method: "POST", body: form });
        const plain = await fetch(new Request(new URL("/api/my/v1/list", location.href)));
        document.getElementById("out").textContent = [got.status, got.headers.get("x-a"), await got.text(), (await plain.json()).ok].join(" ");
      </script>`,
    ),
    {
      app_version: () => ({ version: "v1" }),
      app_fetch: ({ path }) =>
        path.endsWith("list")
          ? { status: 200, headers: {}, body: Buffer.from('{"ok":true}').toString("base64") }
          : { status: 201, headers: { "x-a": "b" }, body: Buffer.from("perché").toString("base64") },
    },
  );
  await expect(view.locator("#out")).toHaveText("201 b perché true");
  const [post, get] = seen.calls.map((call) => call.arguments);
  expect(post).toMatchObject({ method: "POST", path: "/api/my/v1/hello?x=1" });
  expect(post.headers["content-type"]).toContain("multipart/form-data; boundary=");
  expect(Buffer.from(post.body, "base64").toString()).toContain("città");
  expect(get).toMatchObject({ method: "GET", path: "/api/my/v1/list" });

  await view.getByText("away").click();
  await view.getByText("part").click();
  await view.getByText("send", { exact: true }).click();
  await view.getByLabel("q").press("Enter");
  await expect(view.locator("#sent")).toHaveText("send1send1");
  await view.getByText("out", { exact: true }).click();
  await expect.poll(() => seen.links).toEqual(["https://example.test/x"]);
  await expect(view.locator("#out")).toHaveText("201 b perché true");
});

test("the app page replaces itself when Trustant built another one", async ({ page }) => {
  let latest = "v1";
  const next = appPage("v2", '<p id="out">second</p><script>fetch("/api/my/v1/a").then((r) => { document.title = r.status; document.getElementById("out").append(" " + r.status); });</script>');
  const { seen, view } = await openView(page, appPage("v1", '<p id="out">first</p>'), {
    app_version: () => ({ version: latest }),
    app_fetch: () => ({ status: 202, headers: {}, body: "" }),
    app_bundle: ({ offset }) => {
      const end = Math.min(offset + 5000, next.length);
      return { content: [{ type: "text", text: next.slice(offset, end) }], structuredContent: { version: "v2", next: end < next.length ? end : 0 } };
    },
  });
  await expect(view.locator("#out")).toHaveText("first");
  latest = "v2";
  await expect(view.locator("#out")).toHaveText("second 202");
  const pieces = seen.calls.filter((call) => call.name === "app_bundle").length;
  expect(pieces).toBeGreaterThan(1);
  await page.waitForTimeout(2500); // one more poll: it is not loaded again
  expect(seen.calls.filter((call) => call.name === "app_bundle").length).toBe(pieces);
});

test("a host that refuses tool calls is explained", async ({ page }) => {
  const { view } = await openView(page, appPage("v1", "<p>app</p>"), {});
  await expect(view.locator("#trustant-banner")).toContainText("cannot reach Trustant from here");
});

function publishPage() {
  return read("publish.html").replace("<!--TRUSTANT-BRIDGE-->", inline(read("bridge.js").replace("__TRUSTANT_VIEW_KEY__", "k3y")));
}

test("the publish view goes from the license to the published app", async ({ page }) => {
  let job = { id: 0, state: "none", stage: 0, total: 0 };
  let license = { valid: false, present: false };
  let production = { configured: false };
  const started = (kind, result) => {
    job = { id: job.id + 1, app: "demoapp", kind, state: "running", stage: 2, total: 6, message: "Deploying", output: ["line one"] };
    setTimeout(() => {
      job = { ...job, state: "done", result };
    }, 300);
    return { job };
  };
  const { seen, view } = await openView(page, publishPage(), {
    publish_state: () => ({ app: "demoapp", license, license_needed: true, production, job }),
    publish_progress: () => ({ job }),
    license_set: ({ license: text }) => {
      if (text !== "lic_good") throw new Error("Invalid license: bad signature");
      license = { valid: true, present: true, sub: "ACME", license_host: "https://prod.example.test" };
      return { license };
    },
    publish_provision: ({ token }) => {
      if (token !== "tok-good") return started("provision", { needs_token: true, token_invalid: true });
      production = { configured: true, apihost: "https://prod.example.test", user: "demoapp", url: "https://demoapp.prod.example.test" };
      return started("provision", { message: "Created" });
    },
    publish_run: () => started("publish", { message: "Published successfully" }),
  });
  await expect(view.locator("html")).toHaveAttribute("data-theme", "dark");
  await expect(view.locator("#target")).toBeHidden();
  await view.locator("#licenseValue").fill("lic_bad");
  await view.getByRole("button", { name: "Install license" }).click();
  await expect(view.locator("#licenseError")).toContainText("bad signature");
  await view.locator("#licenseValue").fill("lic_good");
  await view.getByRole("button", { name: "Install license" }).click();
  await expect(view.locator("#publish")).toBeHidden();

  await view.getByRole("button", { name: "Create app on prod.example.test" }).click();
  await view.locator("#token").fill("tok-bad");
  await view.getByRole("button", { name: "Create app", exact: true }).click();
  await expect(view.locator("#tokenText")).toContainText("refused");
  await view.locator("#token").fill("tok-good");
  await view.getByRole("button", { name: "Create app", exact: true }).click();
  await expect(view.locator("#jobResult")).toHaveText("Created");

  await view.getByRole("button", { name: "Publish", exact: true }).click();
  await expect(view.locator("#jobResult")).toHaveText("Published successfully");
  await expect(view.locator("#jobOutput")).toHaveText("line one");
  await expect.poll(() => seen.messages).toEqual(["I published demoapp at https://demoapp.prod.example.test: Published successfully"]);
  await view.locator("#jobLink").click();
  await expect.poll(() => seen.links).toEqual(["https://demoapp.prod.example.test"]);
  for (const call of seen.calls.filter(({ name }) => /^(license_set|publish_provision|publish_run)$/.test(name))) {
    expect(call.arguments.key).toBe("k3y");
  }
});

test("the publish view asks for the host it lacks and reports a failure", async ({ page }) => {
  let job = { id: 4, app: "demoapp", kind: "publish", state: "failed", error: "an old failure", stage: 0, total: 0 };
  const { seen, view } = await openView(page, publishPage(), {
    publish_state: () => ({ app: "demoapp", license: { valid: false }, license_needed: false, production: { configured: false }, job }),
    publish_progress: () => ({ job }),
    publish_run: () => {
      job = { ...job, id: 5, error: "Host not reachable" };
      return { job };
    },
  });
  await expect(view.locator("#jobResult")).toHaveText("an old failure");
  await expect(view.locator("#license")).toBeHidden();
  await view.getByRole("button", { name: "Enter host, user and password" }).click();
  await view.getByRole("button", { name: "Publish", exact: true }).click();
  await expect(view.locator("#problem")).toContainText("Fill in the host");
  await view.locator("#apihost").fill("https://prod.example.test");
  await view.locator("#user").fill("demoapp");
  await view.locator("#password").fill("pw");
  await view.getByRole("button", { name: "Publish", exact: true }).click();
  await expect(view.locator("#jobResult")).toHaveText("Host not reachable");
  await expect.poll(() => seen.messages).toEqual(["Publishing demoapp failed: Host not reachable"]);
  expect(seen.calls.find((call) => call.name === "publish_run").arguments).toEqual({ apihost: "https://prod.example.test", user: "demoapp", password: "pw", key: "k3y" });
});
