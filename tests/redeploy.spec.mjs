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

import { test, expect } from "@playwright/test";
import { extname } from "node:path";
import { fileURLToPath } from "node:url";

const origin = "http://trustant.example.test";
const assets = new URL("../web/", import.meta.url);
const fileTypes = {
  ".html": "text/html",
  ".css": "text/css",
  ".js": "application/javascript",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
};

// Local authentication is on: a session exists and /api/redeploy needs the CSRF
// header that trustant-auth.js adds to fetch (and cannot add to EventSource).
async function openApp(page, redeploy) {
  const seen = [];
  await page.context().addCookies([
    { name: "NAME", value: "demo", url: origin },
  ]);
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === "/api/auth/session") {
      return route.fulfill({ json: { enabled: true, csrf: "csrf-demo", username: "admin" } });
    }
    if (url.pathname === "/api/redeploy") {
      seen.push(route.request().headers());
      return redeploy(route, route.request().headers());
    }
    // A configured provider keeps app.html from sending the user to index.html.
    if (url.pathname === "/api/configuration") {
      return route.fulfill({ json: { provider: "private" } });
    }
    // The editor covers itself when no app runs (#239): answer with the open app.
    if (url.pathname === "/api/active-app") return route.fulfill({ json: { current: "demo" } });
    if (url.pathname.startsWith("/api/")) return route.fulfill({ json: {} });
    const contentType = fileTypes[extname(url.pathname)];
    if (!contentType) return route.fulfill({ status: 404 });
    return route.fulfill({
      path: fileURLToPath(new URL(`.${url.pathname}`, assets)),
      contentType,
    });
  });
  page.on("pageerror", (error) => console.log("pageerror:", error.message));
  await page.goto(`${origin}/app.html`);
  return seen;
}

async function startRedeploy(page) {
  // The same path a user takes: Utils menu, then Redeploy.
  await page.locator("#utilsBtn").click();
  await page.locator("#utilsRedeploy").click();
  return page.frameLocator("#rightFrame");
}

test("redeploy sends the CSRF header and shows the result", async ({ page }) => {
  const seen = await openApp(page, (route, headers) =>
    route.fulfill({
      status: headers["x-trustant-csrf"] === "csrf-demo" ? 200 : 403,
      contentType: "text/event-stream",
      body: "event: status\ndata: Deploying actions...\n\nevent: done\ndata: /guest/v1/users\n\n",
    }),
  );
  const frame = await startRedeploy(page);
  await expect(frame.getByText("Redeploy complete")).toBeVisible();
  await expect(frame.getByText("/guest/v1/users")).toBeVisible();
  expect(seen[0]["x-trustant-csrf"]).toBe("csrf-demo");
  await expect(page.locator("#utilsBtn")).toBeEnabled();
});

test("a refused redeploy is reported instead of spinning forever", async ({ page }) => {
  await openApp(page, (route) =>
    route.fulfill({
      status: 403,
      contentType: "application/json",
      body: JSON.stringify({ error: "invalid CSRF token or request origin" }),
    }),
  );
  const frame = await startRedeploy(page);
  await expect(frame.getByText("Redeploy refused (HTTP 403)")).toBeVisible();
  await expect(frame.getByText("invalid CSRF token")).toBeVisible();
  await expect(page.locator("#utilsBtn")).toBeEnabled();
});

test("a refusal that comes before the status page has loaded is not lost", async ({ page }) => {
  await openApp(page, (route) => route.abort());
  // Answered inside the page, with no network: always ahead of the frame.
  await page.evaluate(() => {
    const realFetch = window.fetch;
    window.fetch = (input, init) => String(input).startsWith("/api/redeploy")
      ? Promise.resolve(new Response("busy", { status: 409 }))
      : realFetch(input, init);
  });
  const frame = await startRedeploy(page);
  await expect(frame.getByText("Redeploy refused (HTTP 409): busy")).toBeVisible();
  await expect(frame.locator(".status-spinner")).toHaveCount(0);
});

test("a stream that ends without a result is reported", async ({ page }) => {
  await openApp(page, (route) =>
    route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: "event: status\ndata: Terminating ops ide devel...\n\n",
    }),
  );
  const frame = await startRedeploy(page);
  await expect(frame.getByText("Redeploy ended without a result")).toBeVisible();
});

test("a server error event is shown in red", async ({ page }) => {
  await openApp(page, (route) =>
    route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: "event: error\ndata: ops ide deploy failed\n\n",
    }),
  );
  const frame = await startRedeploy(page);
  await expect(frame.getByText("ops ide deploy failed")).toBeVisible();
});

test("the status page escapes the route cookie in the OK link", async ({ page }) => {
  // A sibling app host can set ROUTE for the parent domain; a quote in it must
  // not break out of the href in a page that runs with the editor's origin.
  await page.context().addCookies([
    { name: "ROUTE", value: encodeURIComponent('/x"><img src=x onerror="parent.injected=1">'), url: origin },
  ]);
  await openApp(page, (route) =>
    route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: "event: done\ndata: ok\n\n",
    }),
  );
  const frame = await startRedeploy(page);
  await expect(frame.getByText("Redeploy complete")).toBeVisible();
  await expect(frame.locator("img")).toHaveCount(0);
  await expect(frame.getByRole("link", { name: "OK" })).toHaveAttribute("href", /\/x"><img src=x/);
  expect(await page.evaluate(() => window.injected)).toBeUndefined();
});

test("the status page uses the UI colour tokens", async ({ page }) => {
  await openApp(page, (route) =>
    route.fulfill({ status: 200, contentType: "text/event-stream", body: "event: error\ndata: boom\n\n" }),
  );
  const frame = await startRedeploy(page);
  await expect(frame.getByText("boom")).toBeVisible();
  const [msgColor, dangerColor] = await frame.locator("#msg").evaluate((el) => {
    const probe = el.ownerDocument.createElement("span");
    probe.style.color = "var(--nu-danger)";
    el.ownerDocument.body.append(probe);
    return [getComputedStyle(el).color, getComputedStyle(probe).color];
  });
  expect(msgColor).toBe(dangerColor);
});
