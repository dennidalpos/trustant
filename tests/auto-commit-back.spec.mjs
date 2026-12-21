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

// Opens the workbench with uncommitted changes. `save` answers POST /api/git/save.
async function openDirtyWorkbench(page, save, isClean = () => false) {
  const calls = [];
  await page.context().addCookies([{ name: "NAME", value: "demo", url: origin }]);
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const path = url.pathname;
    if (path === "/api/auth/session") {
      return route.fulfill({ json: { enabled: false } });
    }
    if (path === "/api/configuration") return route.fulfill({ json: { provider: "private" } });
    if (path.startsWith("/api/git/status/")) {
      return route.fulfill({ json: { clean: isClean(), changed: 2, added: 0, deleted: 0 } });
    }
    if (path === "/api/git/save") {
      calls.push("save");
      return save(route);
    }
    if (path === "/api/launch" && route.request().method() === "DELETE") {
      expect(url.searchParams.get("name")).toBe("demo");
      calls.push("launch-delete");
      return route.fulfill({ json: {} });
    }
    // The editor covers itself when no app runs (#239): answer with the open app.
    if (path === "/api/active-app") return route.fulfill({ json: { current: "demo" } });
    if (path.startsWith("/api/")) return route.fulfill({ json: {} });
    if (path === "/applist.html") return route.fulfill({ contentType: "text/html", body: "applist" });
    const contentType = fileTypes[extname(path)];
    if (!contentType) return route.fulfill({ status: 404 });
    return route.fulfill({ path: fileURLToPath(new URL(`.${path}`, assets)), contentType });
  });
  await page.goto(`${origin}/app.html`);
  await expect(page.locator("#gitText")).toHaveText("2 changed");
  return calls;
}

const saved = (route) => route.fulfill({ json: { message: "Committed" } });

test("without the option Back warns and does not commit", async ({ page }) => {
  const calls = await openDirtyWorkbench(page, saved);
  await page.locator("#backBtn").click();
  await expect(page.locator("#unsavedModal")).toBeVisible();
  expect(calls).toEqual([]);
});

test("Commit and go back saves first, then leaves", async ({ page }) => {
  const calls = await openDirtyWorkbench(page, saved);
  await page.locator("#backBtn").click();
  await page.locator("#commitAndBackBtn").click();
  await page.waitForURL("**/applist.html");
  expect(calls).toEqual(["save", "launch-delete"]);
});

test("the stored option makes Back commit without asking", async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("trustant.autoCommitOnBack", "1"));
  const calls = await openDirtyWorkbench(page, saved);
  await page.locator("#backBtn").click();
  await page.waitForURL("**/applist.html");
  expect(calls).toEqual(["save", "launch-delete"]);
});

test("ticking the option in the dialog is remembered", async ({ page }) => {
  await openDirtyWorkbench(page, saved);
  await page.locator("#backBtn").click();
  await page.locator("#unsavedModal .autoCommitToggle").check();
  expect(await page.evaluate(() => localStorage.getItem("trustant.autoCommitOnBack"))).toBe("1");
});

test("a failed commit keeps the workbench open and shows the reason", async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("trustant.autoCommitOnBack", "1"));
  const calls = await openDirtyWorkbench(page, (route) =>
    route.fulfill({ json: { error: "git add failed: locked" } }),
  );
  await page.locator("#backBtn").click();
  await expect(page.locator("#unsavedError")).toContainText("git add failed: locked");
  await expect(page.locator("#unsavedModal")).toBeVisible();
  expect(calls).toEqual(["save"]);
  expect(page.url()).toContain("/app.html");
});

test("a deploy that fails after the commit says the changes are saved and lets the user leave", async ({ page }) => {
  let clean = false;
  let answer = { error: "the changes are saved, but not every function was deployed:\n❌ cannot deploy a.py", saved: "true" };
  const calls = await openDirtyWorkbench(page, (route) => {
    clean = Boolean(answer.saved);
    return route.fulfill({ json: answer });
  }, () => clean);
  const modal = page.locator("#unsavedModal");
  await page.locator("#backBtn").click();
  await page.locator("#commitAndBackBtn").click();
  await expect(page.locator("#unsavedTitle")).toHaveText("Saved, Not Deployed");
  await expect(page.locator("#unsavedError")).toContainText("cannot deploy a.py");
  await expect(modal).not.toContainText("Commit failed");
  await expect(page.locator("#commitAndBackBtn")).toBeHidden();
  await expect(page.locator("#gitText")).toHaveText("No changes");

  // The next warning about new changes offers the commit again.
  await modal.getByRole("button", { name: "Cancel" }).click();
  clean = false;
  await page.locator("#backBtn").click();
  await expect(page.locator("#unsavedTitle")).toHaveText("Uncommitted Changes");
  answer = { error: "git add failed: locked" };
  await page.locator("#commitAndBackBtn").click();
  await expect(page.locator("#unsavedError")).toContainText("Commit failed, nothing was lost: git add failed");

  answer = { error: "ops ide deploy failed", saved: "true" };
  await page.locator("#commitAndBackBtn").click();
  await modal.getByRole("button", { name: "Go back", exact: true }).click();
  await page.waitForURL("**/applist.html");
  expect(calls).toEqual(["save", "save", "save", "launch-delete"]);
});

test("the browser warns before leaving a dirty workbench and stops warning when clean", async ({ page }) => {
  let clean = false;
  const calls = await openDirtyWorkbench(page, saved, () => clean);
  // User activation is required before Chromium will show beforeunload.
  await page.locator("#appName").click();
  const warning = page.waitForEvent("dialog");
  await page.evaluate(() => { setTimeout(() => { location.href = "/applist.html"; }, 0); });
  const dialog = await warning;
  expect(dialog.type()).toBe("beforeunload");
  await dialog.dismiss();
  await expect(page).toHaveURL(`${origin}/app.html`);
  expect(calls).toEqual([]);

  clean = true;
  await page.evaluate(() => refreshGitStatus());
  await expect(page.locator("#gitText")).toHaveText("No changes");
  await page.goto(`${origin}/applist.html`);
  expect(calls).toEqual([]);
});
