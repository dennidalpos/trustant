// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// The editor's stale-tab guard (spec/4-launch.md): app.html takes its app from
// the NAME cookie, which outlives a server restart, a Stop from another tab and
// the app itself. With no app running it must say so instead of showing empty
// frames, and lift the notice when the app runs again (#239).

import { test, expect } from "@playwright/test";
import { extname } from "node:path";
import { fileURLToPath } from "node:url";

const origin = "http://trustant.example.test";
const assets = new URL("../web/", import.meta.url);
const fileTypes = { ".html": "text/html", ".css": "text/css", ".js": "application/javascript", ".svg": "image/svg+xml" };

async function openEditor(page, active) {
  await page.context().addCookies([{ name: "NAME", value: "demo", url: origin }]);
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const path = url.pathname;
    if (path === "/api/auth/session") return route.fulfill({ json: { enabled: false } });
    if (path === "/api/configuration") return route.fulfill({ json: { provider: "private" } });
    if (path === "/api/active-app") return route.fulfill({ json: { current: active.current } });
    if (path.startsWith("/api/git/status/")) {
      return route.fulfill({ json: { clean: true, changed: 0, added: 0, deleted: 0 } });
    }
    if (path.startsWith("/api/")) return route.fulfill({ json: {} });
    const contentType = fileTypes[extname(path)];
    if (!contentType) return route.fulfill({ status: 404 });
    return route.fulfill({ path: fileURLToPath(new URL(`.${path}`, assets)), contentType });
  });
  await page.goto(`${origin}/app.html`);
}

// The guard polls every 5 s and on becoming visible; the event skips the wait.
const recheck = (page) => page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));

test("with no app running the editor says so and lifts the notice when the app runs", async ({ page }) => {
  const active = { current: "" };
  await openEditor(page, active);
  const notice = page.locator("#noActiveAppNotice");
  await expect(notice).toBeVisible();
  await expect(notice).toHaveAttribute("role", "alertdialog");
  await expect(notice).toContainText("No application is running: demo is not open in the workbench.");
  await expect(notice.getByRole("link", { name: "Back to the app list" })).toHaveAttribute("href", "/");

  active.current = "demo";
  await recheck(page);
  await expect(notice).toHaveCount(0);
});

test("another app running still blocks the tab for good", async ({ page }) => {
  const active = { current: "" };
  await openEditor(page, active);
  await expect(page.locator("#noActiveAppNotice")).toBeVisible();

  active.current = "other";
  await recheck(page);
  await expect(page.locator("#noActiveAppNotice")).toHaveCount(0);
  const blocked = page.getByRole("alertdialog");
  await expect(blocked).toContainText("This tab shows demo, but other is now running.");

  active.current = "demo";
  await recheck(page);
  await page.waitForTimeout(300);
  await expect(blocked).toBeVisible();
});

test("the running app leaves the editor uncovered", async ({ page }) => {
  await openEditor(page, { current: "demo" });
  await expect(page.locator("#gitText")).toHaveText("No changes");
  await page.waitForTimeout(300);
  await expect(page.getByRole("alertdialog")).toHaveCount(0);
});
