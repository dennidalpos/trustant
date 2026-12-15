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

// Add App offers an "Import from Lovable" mode (#263): a repository field that also takes a
// GitHub URL and @branch, a warning dialog, source "lovable" in POST /api/repo,
// and the import report in the result dialog (spec/21-lovable.md).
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

async function openAddApp(page, onRepo) {
  const created = [];
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    // A configured provider keeps the page from sending the user to index.html.
    if (url.pathname === "/api/configuration") {
      return route.fulfill({ json: { provider: "private", pi: { default: "demo-model" } } });
    }
    if (url.pathname === "/api/starters") {
      return route.fulfill({ json: { starters: [], applications: {} } });
    }
    if (url.pathname === "/api/repo" && route.request().method() === "POST") {
      const body = route.request().postDataJSON();
      created.push(body);
      return onRepo(route, body);
    }
    if (url.pathname === "/api/applist" || url.pathname === "/api/apps") {
      return route.fulfill({ json: [] });
    }
    if (url.pathname.startsWith("/api/")) return route.fulfill({ json: {} });
    const contentType = fileTypes[extname(url.pathname)];
    if (!contentType) return route.fulfill({ status: 404 });
    return route.fulfill({
      path: fileURLToPath(new URL(`.${url.pathname}`, assets)),
      contentType,
    });
  });
  await page.goto(`${origin}/applist.html`);
  await page.waitForLoadState("networkidle");
  await page.evaluate(() => window.showAddModal());
  await page.locator('[data-add-app-mode="lovable"]').waitFor();
  return created;
}

test("the Lovable source takes a URL with a branch and sends source lovable", async ({ page }) => {
  const created = await openAddApp(page, (route) =>
    route.fulfill({
      status: 201,
      json: {
        repo: "someone/my-app",
        source: "lovable",
        report_summary: { applied: ["package.json rewritten"], flagged: ["Supabase kept"] },
      },
    }),
  );
  // The modal opens on New application: with no published starter the form
  // is on "My Application Starter".
  await expect(page.locator("#appName")).toHaveValue("myapp");
  await page.locator('[data-add-app-mode="lovable"]').click();
  await expect(page.locator("#lovableStarterIntro")).toBeVisible();
  await expect(page.locator("#ownStarterIntro")).toBeHidden();
  await page.getByRole("button", { name: "Understood" }).click();

  await expect(page.locator("#appName")).toHaveValue("lovableapp");
  await expect(page.locator("#appRepoHint")).toContainText("Lovable repository");
  await page.locator("#appRepo").fill("https://github.com/someone/my-app@main");
  await expect(page.locator("#appRepo")).toHaveJSProperty("validity.valid", true);
  await page.locator("#appRepo").fill("not a repository");
  await expect(page.locator("#appRepo")).toHaveJSProperty("validity.valid", false);

  await page.locator("#appRepo").fill("https://github.com/someone/my-app@main");
  await page.locator("#addAppForm button[type=submit]").click();
  await expect.poll(() => created.length).toBe(1);
  expect(created[0]).toEqual({
    name: "lovableapp",
    repo: "https://github.com/someone/my-app@main",
    source: "lovable",
  });
  const result = page.locator("#creatingResultText");
  await expect(result).toContainText('Lovable project "lovableapp" imported and converted.');
  await expect(result).toContainText("package.json rewritten");
  await expect(result).toContainText("Flagged:");
  await expect(result).toContainText("Supabase kept");
});

test("a repository that is not a Lovable project is reported, escaped", async ({ page }) => {
  const created = await openAddApp(page, (route) =>
    route.fulfill({
      status: 422,
      contentType: "text/plain",
      body: "Not a Lovable project: <b>no markers</b>",
    }),
  );
  await page.locator('[data-add-app-mode="lovable"]').click();
  await page.getByRole("button", { name: "Understood" }).click();
  await page.locator("#appRepo").fill("someone/plain-app");
  await page.locator("#addAppForm button[type=submit]").click();
  await expect.poll(() => created.length).toBe(1);
  const result = page.locator("#creatingResultText");
  await expect(result).toContainText("Failed to add application: Not a Lovable project: <b>no markers</b>");
  await expect(result.locator("b")).toHaveCount(0);
});
