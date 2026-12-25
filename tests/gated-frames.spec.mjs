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

// app.html loads the assistant (truacp) and preview (vite) frames through
// openGatedFrame: with local authentication on it trades the login for a
// one-time host token; with authentication off it asks for no token and the
// frame loads the plain URL. The assistant carries the workbench theme in its
// query string (spec/authentication.md and spec/3-app.md).
const origin = "http://trustant.example.test";
const truacp = "http://truacp.example.test";
const vite = "http://vite.example.test";
const assets = new URL("../web/", import.meta.url);
const fileTypes = {
  ".html": "text/html",
  ".css": "text/css",
  ".js": "application/javascript",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
};

async function openApp(page, hostToken, enabled = true) {
  const requested = [];
  await page.context().addCookies([
    { name: "NAME", value: "demo", url: origin },
  ]);
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin === truacp || url.origin === vite) {
      requested.push(url.origin + url.pathname + url.search);
      return route.fulfill({ contentType: "text/html", body: "<html><body>frame</body></html>" });
    }
    if (url.origin !== origin) return route.abort();
    if (url.pathname === "/api/auth/session") {
      return route.fulfill({ json: { enabled, csrf: "csrf-demo", username: "admin" } });
    }
    if (url.pathname === "/api/auth/host-token") {
      const body = route.request().postDataJSON();
      return hostToken(route, body.host);
    }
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
  await page.goto(`${origin}/app.html`);
  return requested;
}

test("each gated frame redeems its own one-time token", async ({ page }) => {
  const requested = await openApp(page, (route, host) =>
    route.fulfill({ json: { path: "/auth/host", token: `token-${host}` } }),
  );
  await expect(page.locator("#leftFrame")).toHaveAttribute("src", /token=token-truacp/);
  await expect(page.locator("#rightFrame")).toHaveAttribute("src", /token=token-vite/);
  const left = new URL(await page.locator("#leftFrame").getAttribute("src"));
  const right = new URL(await page.locator("#rightFrame").getAttribute("src"));
  expect(left.origin).toBe(truacp);
  expect(left.pathname).toBe("/auth/host");
  expect(left.searchParams.get("next")).toBe("/?theme=light");
  expect(right.origin).toBe(vite);
  expect(right.searchParams.get("token")).toBe("token-vite");
  await expect.poll(() => requested.length).toBeGreaterThanOrEqual(2);
});

test("without authentication the frames load the plain URLs and ask no token", async ({ page }) => {
  const asked = [];
  await openApp(page, (route, host) => {
    asked.push(host);
    return route.fulfill({ status: 404, body: "not found" });
  }, false);
  await expect(page.locator("#leftFrame")).toHaveAttribute("src", `${truacp}/?theme=light`);
  const right = await page.locator("#rightFrame").getAttribute("src");
  expect(right.startsWith(`${vite}/`)).toBe(true);
  expect(right).not.toContain("token=");
  expect(asked).toEqual([]);
});

test("a refused token still loads the plain URLs", async ({ page }) => {
  await openApp(page, (route) => route.fulfill({ status: 404, body: "not found" }));
  await expect(page.locator("#leftFrame")).toHaveAttribute("src", `${truacp}/?theme=light`);
});

test("the saved workbench theme reaches the assistant's first URL", async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("trustant-theme", "dark"));
  await openApp(page, (route) => route.fulfill({ status: 404, body: "not found" }), false);
  await expect(page.locator("#leftFrame")).toHaveAttribute("src", `${truacp}/?theme=dark`);
});

test("cookies set by a sibling app cannot move the frames or their tokens", async ({ page }) => {
  // An app on a sibling host can set cookies for the whole domain.
  const hostile = (name, value) => ({
    name, value: encodeURIComponent(value), domain: ".example.test", path: "/",
  });
  await page.context().addCookies([
    hostile("LEFT", "http://evil.test"),
    hostile("RIGHT", "http://evil.test"),
    hostile("ROUTE", "@evil.test/"),
  ]);
  const outside = [];
  page.on("request", (request) => {
    if (new URL(request.url()).hostname === "evil.test") outside.push(request.url());
  });
  await openApp(page, (route, host) =>
    route.fulfill({ json: { path: "/auth/host", token: `token-${host}` } }),
  );
  await expect(page.locator("#leftFrame")).toHaveAttribute("src", /token=token-truacp/);
  await expect(page.locator("#rightFrame")).toHaveAttribute("src", /token=token-vite/);
  const left = new URL(await page.locator("#leftFrame").getAttribute("src"));
  const right = new URL(await page.locator("#rightFrame").getAttribute("src"));
  expect(left.origin).toBe(truacp);
  expect(right.origin).toBe(vite);
  expect(right.searchParams.get("next")).toBe("/@evil.test/");
  expect(outside).toEqual([]);
});

test("a route cookie cannot send the plain preview URL to another site", async ({ page }) => {
  await page.context().addCookies([
    { name: "ROUTE", value: encodeURIComponent("@evil.test/"), domain: ".example.test", path: "/" },
  ]);
  await openApp(page, (route) => route.fulfill({ status: 404, body: "not found" }), false);
  await expect(page.locator("#rightFrame")).toHaveAttribute("src", /^http:\/\/vite\.example\.test\/@evil/);
  await page.evaluate(() => window.reloadRightIframe());
  await expect(page.locator("#rightFrame")).toHaveAttribute("src", /^http:\/\/vite\.example\.test\/@evil.*_t=/);
});
