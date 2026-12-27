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


/**
 * Browser checks for the web UI against mocked endpoints: untrusted text, error
 * paths, stale answers and dialogs. No Trustant server is needed.
 *
 * Run with:  npx playwright test -c tests/playwright.config.mjs web-ui-robustness
 */

import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";
import { extname } from "node:path";
import { fileURLToPath } from "node:url";

const origin = "http://trustant.test";
const assets = new URL("../web/", import.meta.url);
const fileTypes = {
  ".html": "text/html",
  ".js": "text/javascript",
  ".css": "text/css",
  ".png": "image/png",
  ".ico": "image/x-icon",
};
const text = (status, body) => ({ status, contentType: "text/plain", body });
const configured = {
  provider: "private",
  base_url: "http://model.test/v1",
  models: { m: {} },
  pi: { default: "m" },
};

// Serves web/ and answers /api/ with `api(url, request)`, which returns a
// route.fulfill argument (or a promise of one); {} is the default answer.
async function open(page, path, api, cookies = []) {
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.context().addCookies([
    { name: "NAME", value: "demo", url: origin },
    ...cookies.map((cookie) => ({ ...cookie, url: origin })),
  ]);
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === "/api/auth/session") return route.fulfill({ json: { enabled: false } });
    if (url.pathname.startsWith("/api/")) {
      const answer = await api(url, route.request());
      if (answer) return route.fulfill(answer).catch(() => {});
      if (url.pathname === "/api/configuration") return route.fulfill({ json: configured });
      // The editor covers itself when no app runs (#239): answer with the open app.
      if (url.pathname === "/api/active-app") return route.fulfill({ json: { current: "demo" } });
      if (url.pathname.startsWith("/api/git/status/")) {
        return route.fulfill({ json: { clean: true, changed: 0, added: 0, deleted: 0 } });
      }
      return route.fulfill({ json: url.pathname === "/api/repo" ? [] : {} });
    }
    const contentType = fileTypes[extname(url.pathname)];
    if (!contentType) return route.fulfill({ status: 404 });
    return route.fulfill({
      path: fileURLToPath(new URL(`.${url.pathname}`, assets)),
      contentType,
    });
  });
  await page.goto(`${origin}${path}`);
  return errors;
}

function deferred() {
  let resolve;
  const promise = new Promise((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

// ---- Configure: Shared Variables

const pool = [
  { name: "CREDS", value: '{"a":1}' },
  { name: "PW", value: "it's" },
  { name: "P", value: "a\\b" },
  { name: "SUITE__URL", value: '"><img src=x onerror="window.__xss=1">', app: "suite" },
  { name: "Z", value: "x" },
];

async function openPool(page, state) {
  await open(page, "/configure.html", (url, request) => {
    if (url.pathname !== "/api/predefined-env") return null;
    if (request.method() === "POST") {
      state.posts.push(request.postDataJSON().vars);
      return { json: { count: state.posts.at(-1).length } };
    }
    if (state.fail) return text(500, "read failed");
    return { json: { vars: pool, production: {} } };
  });
  await page.evaluate(() => loadPredefinedEnv());
}

test("editing one shared variable leaves the others as they are", async ({ page }) => {
  const state = { posts: [] };
  await openPool(page, state);
  const rows = page.locator('#predefinedEnvTableBody input[data-predefined-env="value"]');
  await expect(rows).toHaveCount(5);
  await rows.last().fill("y");
  await rows.last().blur();
  await expect.poll(() => state.posts.length).toBe(1);
  expect(state.posts[0]).toEqual([...pool.slice(0, 4), { name: "Z", value: "y" }]);

  // The app-produced row stays read-only after the table is rendered again.
  await page.evaluate(() => addPredefinedEnvRow());
  const names = page.locator('#predefinedEnvTableBody input[data-predefined-env="name"]');
  await expect(names).toHaveCount(6);
  await expect(names.nth(3)).toHaveAttribute("type", "hidden");
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
});

test("a failed reload does not let a new row replace the palette", async ({ page }) => {
  const state = { posts: [] };
  await openPool(page, state);
  state.fail = true;
  await page.evaluate(() => loadPredefinedEnv());
  await page.evaluate(() => addPredefinedEnvRow());
  await expect(page.locator("#predefinedEnvStatus")).toContainText("not loaded");
  await expect(page.locator('input[data-predefined-env="name"]')).toHaveCount(0);
  expect(state.posts).toEqual([]);
});

// The table of the card: the inputs and the message of one row, from 0.
const poolRow = (page, index) => {
  const row = page.locator("#predefinedEnvTableBody tr").nth(index);
  return {
    name: row.locator('input[data-predefined-env="name"]'),
    value: row.locator('input[data-predefined-env="value"]'),
    error: row.locator("[data-name-error]"),
  };
};

test("a shared variable with a value and no name is reported, and nothing is saved", async ({
  page,
}) => {
  const state = { posts: [] };
  await openPool(page, state);
  const status = page.locator("#predefinedEnvStatus");
  await page.evaluate(() => addPredefinedEnvRow());
  const row = poolRow(page, 5);
  await row.value.pressSequentially("typed-value");
  await expect(status).toContainText("Variable 6 has a value but no name");
  await expect(status).toContainText("Nothing was saved");
  await expect(status).not.toContainText("typed-value");
  await expect(row.error).toBeVisible();
  await expect(row.name).toHaveAttribute("aria-invalid", "true");
  await expect(poolRow(page, 0).error).toBeHidden();
  // The card saves by itself while the user types: the focus must not move.
  await expect(row.value).toBeFocused();

  // An edit of another row is not saved on its own either.
  await poolRow(page, 4).value.fill("y");
  await poolRow(page, 4).value.blur();
  await expect(status).toContainText("Variable 6 has a value but no name");
  expect(state.posts).toEqual([]);

  // With a name, everything typed so far is saved.
  await row.name.fill("ADDED");
  await expect(row.error).toBeHidden();
  await row.name.blur();
  await expect(status).toContainText("Saved 6 variables");
  await expect(row.name).not.toHaveAttribute("aria-invalid");
  expect(state.posts).toEqual([
    [...pool.slice(0, 4), { name: "Z", value: "y" }, { name: "ADDED", value: "typed-value" }],
  ]);
});

test("clearing the name of a shared variable does not delete it", async ({ page }) => {
  const state = { posts: [] };
  await openPool(page, state);
  await poolRow(page, 0).name.fill("");
  await poolRow(page, 0).name.blur();
  await expect(page.locator("#predefinedEnvStatus")).toContainText(
    "Variable 1 has a value but no name",
  );
  expect(state.posts).toEqual([]);
});

test("a shared variable without a name is not lost by a removal or by Save & Configure", async ({
  page,
}) => {
  const state = { posts: [] };
  await openPool(page, state);
  const sent = [];
  page.on("request", (request) => {
    if (request.method() !== "GET") sent.push(`${request.method()} ${request.url()}`);
  });
  page.on("dialog", (dialog) => dialog.accept());
  await page.evaluate(() => addPredefinedEnvRow());
  const row = poolRow(page, 5);
  await row.value.fill("typed-value");
  await row.value.blur();
  await expect(row.error).toBeVisible();

  // Removing an app-produced row reloads the table, which would drop the row.
  await page.evaluate(() => deletePredefinedEnvVar("SUITE__URL", "suite"));
  await expect(row.value).toHaveValue("typed-value");
  // A successful Save & Configure leaves the page.
  await page.evaluate(() => saveAndConfigure());
  await expect(row.name).toBeFocused();
  await expect(row.value).toHaveValue("typed-value");
  expect(sent).toEqual([]);
});

test("nothing is added before the shared variables are loaded", async ({ page }) => {
  const { promise, resolve } = deferred();
  const posts = [];
  await open(page, "/configure.html", async (url, request) => {
    if (url.pathname !== "/api/predefined-env") return null;
    if (request.method() === "POST") posts.push(request.postDataJSON().vars);
    await promise;
    return { json: { vars: pool, production: {} } };
  });
  await page.evaluate(() => addPredefinedEnvRow());
  await expect(page.locator("#predefinedEnvStatus")).toContainText("not loaded");
  await page.evaluate(() => persistPredefinedEnv({ fromModel: true }));
  resolve();
  await expect(poolRow(page, 0).name).toHaveValue("CREDS");
  await expect(page.locator("#predefinedEnvTableBody tr")).toHaveCount(5);
  expect(posts).toEqual([]);
});

// ---- Environment editor

// Opens the variables page over a fake server that stores what it is sent.
async function openEnv(page, state) {
  state.posts = [];
  await open(page, "/appconfig.html?app=demo", async (url, request) => {
    if (url.pathname !== "/api/appconfig/demo") return null;
    if (request.method() === "POST") {
      state.posts.push(request.postDataJSON().vars);
      return { json: { status: "saved" } };
    }
    if (state.loading) await state.loading;
    if (state.fail) return text(500, "read failed");
    return { json: { vars: [{ name: "KEEP", dev_value: "k", prod_value: "" }] } };
  });
}

test("Commit reports a row with a value and no name, and saves nothing", async ({ page }) => {
  const state = {};
  await openEnv(page, state);
  await expect(page.getByLabel("Variable 1 name")).toHaveValue("KEEP");
  await page.getByRole("button", { name: "Add Variable" }).click();
  await page.getByLabel("Variable 2 development value").pressSequentially("s3cret-value");
  const commit = page.getByRole("button", { name: "Commit" });
  await commit.click();

  const name = page.getByLabel("Variable 2 name");
  const rowError = page.locator("#envTableBody tr").nth(1).locator("[data-name-error]");
  await expect(rowError).toBeVisible();
  await expect(name).toBeFocused();
  await expect(name).toHaveAttribute("aria-invalid", "true");
  await expect(page.locator("#envTableBody tr").nth(0).locator("[data-name-error]")).toBeHidden();
  await expect(page.locator("#pageNotice")).toContainText("Variable 2 has a value but no name");
  await expect(page.locator("#pageNotice")).not.toContainText("s3cret-value");
  expect(state.posts).toEqual([]);

  // The typed value is still there; with a name the same Commit saves it. The
  // name is still being typed when Commit is clicked.
  await expect(page.getByLabel("Variable 2 development value")).toHaveValue("s3cret-value");
  await name.pressSequentially("IMAP_HOST");
  await commit.click();
  await expect(page.locator("#pageNotice")).toContainText("Configuration saved");
  await expect(rowError).toBeHidden();
  expect(state.posts).toHaveLength(1);
  expect(state.posts[0]).toMatchObject([
    { name: "KEEP", dev_value: "k" },
    { name: "IMAP_HOST", dev_value: "s3cret-value" },
  ]);
});

test("clearing the name of a variable does not delete it on Commit", async ({ page }) => {
  const state = {};
  await openEnv(page, state);
  await page.getByLabel("Variable 1 name").fill("");
  await page.getByRole("button", { name: "Commit" }).click();
  await expect(page.locator("#pageNotice")).toContainText("Variable 1 has a value but no name");
  expect(state.posts).toEqual([]);
});

test("nothing is added or committed before the variables are loaded", async ({ page }) => {
  const { promise, resolve } = deferred();
  const state = { loading: promise };
  await openEnv(page, state);
  await page.getByRole("button", { name: "Commit" }).click();
  await expect(page.locator("#pageNotice")).toContainText("not loaded");
  await page.getByRole("button", { name: "Add Variable" }).click();
  expect(await page.evaluate(() => envTable.vars.length)).toBe(0);
  resolve();
  await expect(page.getByLabel("Variable 1 name")).toHaveValue("KEEP");
  expect(state.posts).toEqual([]);
});

test("Commit after a failed load does not erase the variables", async ({ page }) => {
  const state = { fail: true };
  await openEnv(page, state);
  await expect(page.locator("#pageNotice")).toContainText("read failed");
  await page.getByRole("button", { name: "Commit" }).click();
  await expect(page.locator("#pageNotice")).toContainText("not loaded");
  expect(state.posts).toEqual([]);
});

// ---- Share and Add from shared

test("Export cannot be saved until the current exports are known", async ({ page }) => {
  const posts = [];
  let tree = text(502, "login failed");
  await open(page, "/applist.html", async (url, request) => {
    if (url.pathname.startsWith("/api/shared/tree/")) return tree;
    if (!url.pathname.startsWith("/api/shared/")) return null;
    if (request.method() === "POST") {
      posts.push(request.postDataJSON());
      return { json: { app: "suite", declared: 1, resolved: 1 } };
    }
    return { json: { vars: [{ name: "SUITE__X", path: "a.b" }] } };
  });
  page.on("dialog", (dialog) => dialog.accept());
  await page.evaluate(() => {
    openSharedPicker("suite");
    sharedPicker.showTab("export");
  });
  await expect(page.locator("#sharedPickerError")).toContainText("login failed");
  await expect(page.locator("#sharedPickerSave")).toBeDisabled();
  await page.evaluate(() => sharedPicker.save());
  expect(posts).toEqual([]);

  tree = { json: { tree: { a: { b: "secret", "it's": "other" } } } };
  await page.evaluate(() => openSharedPicker("suite"));
  await expect(page.locator("#sharedPickerSave")).toBeEnabled();
  // A key with a quote still works as a handler argument.
  await page.locator("#sharedPickerTree input[type=checkbox]").nth(1).check();
  await page.evaluate(() => sharedPicker.toggleLeaf("a.it's"));
  await page.locator("#sharedPickerSave").click();
  await expect.poll(() => posts).toEqual([{ vars: [{ name: "SUITE__X", path: "a.b" }] }]);
});

test("a late answer for one app does not reach the Share dialog of another", async ({ page }) => {
  const slow = deferred();
  await open(page, "/applist.html", async (url) => {
    if (url.pathname === "/api/shared/tree/first") {
      await slow.promise;
      return { json: { tree: { first: "1" } } };
    }
    if (url.pathname === "/api/shared/tree/second") return { json: { tree: { second: "2" } } };
    if (url.pathname.startsWith("/api/shared/")) return { json: { vars: [] } };
    if (url.pathname === "/api/imports/first") {
      return { json: { bindings: [{ name: "FROM_FIRST" }], pool: [], resolutions: [] } };
    }
    if (url.pathname === "/api/imports/second") return text(500, "broken");
    return null;
  });
  await page.evaluate(() => openSharedPicker("first"));
  await expect(page.locator("#sharedPickerImportBody input").first()).toHaveValue("FROM_FIRST");
  await page.evaluate(() => {
    sharedPicker.close();
    openSharedPicker("second");
  });
  await expect(page.locator("#sharedPickerImportError")).toContainText("broken");
  await expect(page.locator("#sharedPickerImportBody input")).toHaveCount(0);
  await expect(page.locator("#sharedPickerSave")).toBeDisabled();
  await page.evaluate(() => sharedPicker.showTab("export"));
  await expect(page.locator("#sharedPickerTree")).toContainText("second");
  const late = page.waitForResponse("**/api/shared/tree/first");
  slow.resolve();
  await (await late).finished();
  await page.waitForTimeout(100);
  await expect(page.locator("#sharedPickerTree")).not.toContainText("first");
});

test("Add from shared lists the production pool of the app's own host", async ({ page }) => {
  await open(page, "/appconfig.html?app=demo", (url) => {
    if (url.pathname === "/api/appconfig/demo") {
      return { json: { vars: [], prod_host: "https://API.Example.test/" } };
    }
    if (url.pathname !== "/api/predefined-env") return null;
    const of = (name, value) => ({ suite: [{ name, value, app: "suite" }] });
    return {
      json: {
        vars: [{ name: "DEV", value: "1" }],
        production: {
          "a.other.test": of("SUITE__OTHER", "wrong"),
          "api.example.test": of("SUITE__URL", "right"),
        },
      },
    };
  });
  await page.getByRole("button", { name: "Add from shared" }).click();
  const dialog = page.getByRole("dialog", { name: "Add from shared" });
  await expect(dialog).toBeVisible();
  await expect(dialog).toHaveCSS("background-color", /rgba?\(0, 0, 0(, 0\.5|\s*\/\s*0\.5)\)/);
  expect(await dialog.evaluate((el) => el.contains(document.activeElement))).toBe(true);
  await dialog.locator("select").selectOption("production");
  await expect(dialog).toContainText("Shared by suite");
  await expect(dialog).not.toContainText("SUITE__OTHER");
  await dialog.getByRole("checkbox").check();
  await dialog.getByRole("button", { name: "Add selected" }).click();
  await expect(dialog).toBeHidden();
  expect(await page.evaluate(() => envTable.vars)).toMatchObject([
    { name: "SUITE__URL", prod_value: "right", dev_value: "" },
  ]);
});

test("the Share and missing-variables dialogs take focus and close with Escape", async ({ page }) => {
  await open(page, "/applist.html", (url) =>
    url.pathname.startsWith("/api/imports/")
      ? {
          json: {
            bindings: [],
            pool: [],
            resolutions: [{ name: "A');window.__xss=1;//", pattern: "", pending: true }],
          },
        }
      : null,
  );
  await page.evaluate(() => openSharedPicker("suite"));
  const share = page.locator("#sharedPickerModal");
  await expect(share).toHaveAttribute("role", "dialog");
  await expect.poll(() => share.evaluate((el) => el.contains(document.activeElement))).toBe(true);
  await page.keyboard.press("Escape");
  await expect(share).toBeHidden();

  await page.evaluate(() => importResolver.open("suite"));
  const resolver = page.locator("#importResolverModal");
  await expect(resolver).toBeVisible();
  // The name comes from the app's .env.dist: it must stay a handler argument.
  await resolver.locator("input").fill("value");
  expect(await page.evaluate(() => importResolver.values)).toEqual({
    "A');window.__xss=1;//": "value",
  });
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  await page.keyboard.press("Escape");
  await expect(resolver).toBeHidden();
});

// ---- Application list

test("Add App keeps its data on a backdrop click and closes with Escape and Cancel", async ({ page }) => {
  await open(page, "/applist.html", () => null);
  const modal = page.locator("#addModal");
  await page.evaluate(() => showAddModal());
  await page.locator("#appName").fill("typed");
  await modal.click({ position: { x: 5, y: 5 } });
  // A text selection released outside the panel is a click on the backdrop too.
  const name = await page.locator("#appName").boundingBox();
  await page.mouse.move(name.x + 10, name.y + name.height / 2);
  await page.mouse.down();
  await page.mouse.move(5, 5);
  await page.mouse.up();
  await expect(modal).toBeVisible();
  await expect(page.locator("#appName")).toHaveValue("typed");

  // The focus may have left the window with the click.
  await modal.click({ position: { x: 5, y: 5 } });
  await page.keyboard.press("Escape");
  await expect(modal).toBeHidden();
  await page.evaluate(() => showAddModal());
  await modal.getByRole("button", { name: "Cancel", exact: true }).first().click();
  await expect(modal).toBeHidden();
});

test("git and publish output is shown as text", async ({ page }) => {
  await open(page, "/applist.html", () => null);
  const output = 'error: <Button> <img src=x onerror="window.__xss=1">';
  for (const [show, id] of [
    ["showGitPushResult", "gitPushResultText"],
    ["showPublishResult", "publishResultText"],
    ["showCreatingResult", "creatingResultText"],
  ]) {
    await page.evaluate(([fn, message]) => window[fn](message, "error"), [show, output]);
    expect(await page.locator(`#${id}`).textContent()).toBe(output);
  }
  await page.waitForTimeout(100);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
});

// ---- Publish: correct the stored host, user and password after a failure

const prodHost = "https://prod.example.test";
const loginRefused = "Login failed: the production host did not accept the login";
const notLicensed = (host) => `Host not licensed: ${host} is not covered by your license`;

// Answers like the server: /api/publish/remote stores what it gets before
// `state.answer` decides the outcome, and /api/repo lists it without the password.
async function openPublish(page, state) {
  state.posts = [];
  state.apps ??= [{ name: "demoapp", repo: "u/r" }];
  await open(page, "/applist.html", (url, request) => {
    if (url.pathname === "/api/repo") return { json: state.apps };
    if (url.pathname === "/api/license") {
      return { json: { license_host: state.licenseHost, provisioning_token_set: true, hosts: [prodHost] } };
    }
    if (url.pathname === "/api/publish/provision") return { json: state.provision };
    if (url.pathname !== "/api/publish/remote") return null;
    const body = request.postDataJSON();
    state.posts.push(body);
    const app = state.apps.find((item) => item.name === body.name);
    if (body.apihost) Object.assign(app, { apihost: body.apihost, opsuser: body.user });
    return { json: app.apihost ? state.answer(app) : { needs_config: true } };
  });
  await expect(page.locator("#appList")).toContainText("demoapp");
}

const publish = (page, name = "demoapp") => page.evaluate((app) => handlePublishRemote(app), name);

async function fillPublish(page, host, user, password) {
  await page.locator("#publishApiHost").fill(host);
  await page.locator("#publishUser").fill(user);
  await page.locator("#publishPassword").fill(password);
  await page.locator("#publishConfirmBtn").click();
}

async function expectPublishForm(page, host, user) {
  await expect(page.locator("#publishForm")).toBeVisible();
  await expect(page.locator("#publishResult")).toBeHidden();
  await expect(page.locator("#licenseModal")).toBeHidden();
  await expect(page.locator("#publishApiHost")).toHaveValue(host);
  await expect(page.locator("#publishUser")).toHaveValue(user);
  await expect(page.locator("#publishPassword")).toHaveValue("");
  await expect(page.locator("#publishPassword")).toBeFocused();
  await expect(page.locator("#publishConfirmBtn")).toBeDisabled();
}

test("a refused publish from the form can be corrected and sent again", async ({ page }) => {
  const state = { answer: () => ({ error: loginRefused }) };
  await openPublish(page, state);
  await publish(page);
  await fillPublish(page, prodHost, "prod", "wrong");
  await expect(page.locator("#publishResultText")).toContainText("Login failed");

  await page.locator("#publishResult").getByRole("button", { name: "Change settings" }).click();
  await expectPublishForm(page, prodHost, "prod");

  state.answer = () => ({ message: "Published successfully" });
  await page.locator("#publishUser").fill("prod2");
  await page.locator("#publishPassword").fill("right");
  await page.locator("#publishConfirmBtn").click();
  await expect(page.locator("#publishResultText")).toHaveText("Published successfully");
  await expect(page.getByRole("button", { name: "Change settings" })).toBeHidden();
  expect(state.posts.at(-1)).toEqual({ name: "demoapp", apihost: prodHost, user: "prod2", password: "right" });
});

test("a refused publish with stored settings reopens the form with the current ones", async ({ page }) => {
  const state = {
    apps: [{ name: "demoapp", repo: "u/r", apihost: "https://old.example.test", opsuser: "old" }],
    answer: () => ({ error: loginRefused }),
  };
  await openPublish(page, state);
  // Changed elsewhere after the list was loaded.
  Object.assign(state.apps[0], { apihost: prodHost, opsuser: "prod" });
  await publish(page);
  await page.locator("#publishResult").getByRole("button", { name: "Change settings" }).click();
  await expectPublishForm(page, prodHost, "prod");
});

test("a host outside the license can be corrected from the license window", async ({ page }) => {
  const badHost = "https://typo.example.test";
  const state = {
    apps: [{ name: "demoapp", repo: "u/r" }, { name: "otherapp", repo: "u/o" }],
    answer: (app) => (app.apihost === badHost ? { error: notLicensed(badHost) } : { message: "Published successfully" }),
  };
  await openPublish(page, state);
  const change = page.locator("#licenseModal").getByRole("button", { name: "Change settings" });
  await publish(page);
  await fillPublish(page, badHost, "prod", "secret-pw");
  await expect(page.locator("#licenseModalTitle")).toHaveText("Host not licensed");
  await change.click();
  await expectPublishForm(page, badHost, "prod");

  await fillPublish(page, badHost, "prod", "secret-pw");
  await expect(change).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.locator("#licenseModal")).toBeHidden();

  // Another app's form starts empty: nothing typed for the first one is left.
  await publish(page, "otherapp");
  await expect(page.locator("#publishForm")).toBeVisible();
  for (const id of ["publishApiHost", "publishUser", "publishPassword"]) {
    await expect(page.locator(`#${id}`)).toHaveValue("");
  }
  await page.keyboard.press("Escape");

  // The stored host is refused again when the publish starts from the list.
  await publish(page);
  await change.click();
  await expectPublishForm(page, badHost, "prod");
  await fillPublish(page, prodHost, "prod", "secret-pw");
  await expect(page.locator("#publishResultText")).toHaveText("Published successfully");
});

test("a missing license and a failed Create App do not offer the publish settings", async ({ page }) => {
  const state = { licenseHost: prodHost, answer: () => ({ error: "License required: no license installed" }) };
  await openPublish(page, state);
  const change = page.getByRole("button", { name: "Change settings" });
  await publish(page);
  await fillPublish(page, prodHost, "prod", "pw");
  await expect(page.locator("#licenseModalTitle")).toHaveText("License required");
  await expect(change).toBeHidden();
  await page.keyboard.press("Escape");

  // A failed publish first: its button must not stay for the next result.
  state.answer = () => ({ error: loginRefused });
  await publish(page);
  await change.click();
  for (const [error, shown, message] of [
    ["User creation failed", "#publishResultText", "User creation failed"],
    [notLicensed(prodHost), "#licenseModalBody", `does not cover ${prodHost}.`],
  ]) {
    state.provision = { error };
    await page.locator("#publishCreateAppBtn").click();
    await expect(page.locator(shown)).toContainText(message);
    await expect(change).toBeHidden();
    await page.keyboard.press("Escape");
    await publish(page);
    await change.click();
  }
});

test("the license window names the refused host in one sentence", async ({ page }) => {
  await open(page, "/applist.html", () => null);
  const generic = "Your license does not cover this Trustant Serverless host";
  for (const [detail, sentence] of [
    [notLicensed(prodHost), `Your license does not cover ${prodHost}.`],
    [undefined, `${generic}.`],
    ["Host not licensed: ", `${generic}.`],
    [`Host not licensed: ${prodHost}`, `${generic}: ${prodHost}`],
  ]) {
    await page.evaluate((message) => showLicenseModal("host", message), detail);
    await expect(page.locator("#licenseModalBody")).toHaveText(sentence);
  }
});

const pendingImports = (app) => ({
  needs_config: true,
  pending_imports: [{ name: "KEY", pending: true }],
  host: app.apihost,
});

test("a mistyped host with unresolved imports can be corrected from the import window", async ({ page }) => {
  const badHost = "https://typo.example.test";
  const state = {
    apps: [{ name: "demoapp", repo: "u/r" }, { name: "otherapp", repo: "u/o" }],
    answer: (app) => (app.apihost === badHost ? pendingImports(app) : { message: "Published successfully" }),
  };
  await openPublish(page, state);
  const resolver = page.locator("#importResolverModal");
  const change = resolver.getByRole("button", { name: "Change settings" });
  await publish(page);
  await fillPublish(page, badHost, "prod", "secret-pw");
  await change.click();
  await expect(resolver).toBeHidden();
  await expectPublishForm(page, badHost, "prod");
  await page.keyboard.press("Escape");

  // Another app's form starts empty: nothing typed for the first one is left.
  await publish(page, "otherapp");
  await expect(page.locator("#publishForm")).toBeVisible();
  for (const id of ["publishApiHost", "publishUser", "publishPassword"]) {
    await expect(page.locator(`#${id}`)).toHaveValue("");
  }
  await page.keyboard.press("Escape");

  // The stored host opens the same window when the publish starts from the list.
  await publish(page);
  await change.click();
  await expectPublishForm(page, badHost, "prod");
  await fillPublish(page, prodHost, "prod", "secret-pw");
  await expect(page.locator("#publishResultText")).toHaveText("Published successfully");
});

test("only the import window of a publish offers the publish settings", async ({ page }) => {
  const state = { answer: pendingImports };
  await openPublish(page, state);
  const resolver = page.locator("#importResolverModal");
  const change = resolver.getByRole("button", { name: "Change settings" });
  await publish(page);
  await fillPublish(page, prodHost, "prod", "pw");
  await expect(change).toBeVisible();
  await page.keyboard.press("Escape");

  await page.evaluate(() => importResolver.open("demoapp", [{ name: "KEY", pending: true }]));
  await expect(resolver).toBeVisible();
  await expect(change).toBeHidden();
});

test("a launch stopped at the variables says which shared login failed", async ({ page }) => {
  const warning = "Trustant could not log in as appsuite, which shares the value of <b>KEY</b>.";
  await open(page, "/applist.html", (url) =>
    url.pathname === "/api/launch/demoapp"
      ? { json: { error: "Missing", missing_env: ["KEY"], imports: [{ name: "KEY", pending: true }], warning } }
      : null,
  );
  const resolver = page.locator("#importResolverModal");
  const shown = page.locator("#importResolverWarning");
  await page.evaluate(() => launchApp("demoapp"));
  await expect(resolver).toBeVisible();
  await expect(shown).toHaveText(warning);
  // An error of the window does not replace it.
  await resolver.getByRole("button", { name: "Continue" }).click();
  await expect(page.locator("#importResolverError")).toContainText("Still missing a value: KEY");
  await expect(shown).toBeVisible();
  await page.keyboard.press("Escape");

  await page.evaluate(() => importResolver.open("demoapp", [{ name: "KEY", pending: true }]));
  await expect(resolver).toBeVisible();
  await expect(shown).toBeHidden();
});

test("a second submit does not create the application twice", async ({ page }) => {
  let posts = 0;
  await open(page, "/applist.html", (url, request) => {
    if (url.pathname !== "/api/repo" || request.method() !== "POST") return null;
    posts++;
    return { json: { name: "abcdef1" } };
  });
  await page.evaluate(() => {
    document.getElementById("appName").value = "abcdef1";
    document.getElementById("appRepo").value = "user/repo";
    const form = document.getElementById("addAppForm");
    for (let i = 0; i < 2; i++) form.dispatchEvent(new Event("submit", { cancelable: true }));
  });
  await expect(page.locator("#creatingResultText")).toContainText("created successfully");
  expect(posts).toBe(1);
});

test("the missing-variables popup waits until a creation warning is read", async ({ page }) => {
  let warning = "The existing user's password is kept.";
  await open(page, "/applist.html", (url, request) => {
    if (url.pathname === "/api/repo" && request.method() === "POST") {
      return { json: { name: "abcdef1", missing_env: ["KEY"], warning } };
    }
    if (url.pathname.startsWith("/api/imports/")) {
      return { json: { resolutions: [{ name: "KEY", pending: true }] } };
    }
    return null;
  });
  const create = () => page.evaluate(() => createApplication({ name: "abcdef1", repo: "u/r" }));
  await create();
  await expect(page.locator("#creatingResultText")).toHaveText(warning);
  await expect(page.locator("#importResolverModal")).toBeHidden();
  await page.locator("#creatingResult button").click();
  await expect(page.locator("#importResolverModal")).toBeVisible();
  await page.keyboard.press("Escape");

  warning = undefined;
  await create();
  await expect(page.locator("#creatingModal")).toBeHidden();
  await expect(page.locator("#importResolverModal")).toBeVisible();
});

test("Escape does not close a delete in progress", async ({ page }) => {
  const slow = deferred();
  await open(page, "/applist.html", async (url, request) => {
    if (url.pathname !== "/api/repo" || request.method() !== "DELETE") return null;
    await slow.promise;
    return { json: {} };
  });
  await page.evaluate(() => {
    showDeleteModal("abcdef1");
    confirmDelete();
  });
  await page.keyboard.press("Escape");
  await expect(page.locator("#deleteModal")).toBeVisible();
  slow.resolve();
  await expect(page.locator("#deleteResultText")).toContainText("deleted successfully");
  await page.keyboard.press("Escape");
  await expect(page.locator("#deleteModal")).toBeHidden();
});

test("the repository list error is shown without leaving the page", async ({ page }) => {
  await open(page, "/applist.html", (url) => {
    if (url.pathname === "/api/github/status") return { json: { authenticated: true, login: "me" } };
    if (url.pathname === "/api/github/repos") {
      return { status: 409, json: { error: "Connect a GitHub account first" } };
    }
    return null;
  });
  await page.evaluate(() => refreshGitHubRepositories(true));
  await expect(page.locator("#githubRepoHint")).toHaveText("Connect a GitHub account first");
  expect(page.url()).toContain("/applist.html");
});

// ---- Workbench

test("plain text errors of Revert and Skills update are shown", async ({ page }) => {
  const errors = await open(page, "/app.html", (url) => {
    if (url.pathname === "/api/git") return text(404, "Workbench not found\n");
    if (url.pathname.endsWith("/update")) return text(500, "Failed to update skills: offline\n");
    return null;
  });
  await page.evaluate(() => {
    showRevertModal();
    confirmRevert();
  });
  await expect(page.locator("#revertResultText")).toHaveText("Workbench not found");
  await page.keyboard.press("Escape");
  await expect(page.locator("#revertModal")).toBeHidden();
  await page.evaluate(() => {
    showSkillsUpdateModal();
    confirmSkillsUpdate();
  });
  await expect(page.locator("#skillsUpdateResultText")).toHaveText("Failed to update skills: offline");
  expect(errors).toEqual([]);
});

test("a skill renders as markdown without active content", async ({ page }) => {
  const hostile = readFileSync(new URL("fixtures/hostile-skill.md", import.meta.url), "utf8");
  const requests = [];
  page.on("request", (request) => requests.push(request.url()));
  await open(page, "/app.html", (url) =>
    url.pathname === "/api/skills/demo"
      ? {
          json: {
            source: 'x/y"><img src=x onerror="window.__xss=1">',
            skills: [{ name: "s", front_matter: { k: "<b>v</b>" }, body: hostile }],
          },
        }
      : null,
  );
  await page.evaluate(() => showSkillsModal());
  const body = page.locator("#skillsBody .prose");
  await expect(body.locator("h1")).toHaveText("Title");
  await expect(body.locator("strong")).toHaveText("bold");
  await expect(body.locator("table td")).toHaveText(["1", "2"]);
  await expect(body.locator("pre code")).toContainText("<script>kept as code</script>");
  await expect(body).toContainText("git checkout  first");
  await expect(body).toContainText("The end.");
  expect(await body.evaluate((root) => {
    const found = { tags: new Set(), attributes: new Set(), links: [] };
    for (const el of root.querySelectorAll("*")) {
      found.tags.add(el.localName);
      for (const name of el.getAttributeNames()) found.attributes.add(name);
      if (el.localName === "a") found.links.push(el.getAttribute("href"));
    }
    return {
      tags: [...found.tags].sort(),
      attributes: [...found.attributes].sort(),
      links: found.links,
    };
  })).toEqual({
    tags: ["a", "code", "em", "h1", "li", "p", "pre", "strong", "table", "tbody", "td", "th", "thead", "tr", "ul"],
    attributes: ["href", "rel", "target", "title"],
    links: ["https://example.test/ok", "docs/relative.md", "#part", "mailto:a@example.test", null, null, null, null, null],
  });
  await page.waitForTimeout(200);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  expect(requests.filter((url) => url.includes("tracker"))).toEqual([]);
  expect(await page.locator("#skillsSource a").count()).toBe(1);
});

test("the Skills dialog links the source only when it is not the bundled copy", async ({ page }) => {
  let reply = { source: "trustable-ai/skills", bundled: true, skills: [] };
  await open(page, "/app.html", (url) =>
    url.pathname === "/api/skills/demo" ? { json: reply } : null,
  );
  const source = page.locator("#skillsSource");
  await page.evaluate(() => showSkillsModal());
  await expect(source).toContainText("Bundled with Trustant");
  await expect(source).not.toContainText("trustable-ai/skills");
  await expect(source.locator("a")).toHaveCount(0);

  reply = { source: "team/skills", bundled: false, skills: [] };
  await page.evaluate(() => showSkillsModal());
  await expect(source.locator("a")).toHaveAttribute("href", "https://github.com/team/skills");
  await expect(source).not.toContainText("Bundled with Trustant");
});

test("Back asks for the current status and treats unsaved commits as work", async ({ page }) => {
  let status = { clean: true, changed: 0, added: 0, deleted: 0 };
  const calls = [];
  await open(page, "/app.html", (url, request) => {
    if (url.pathname.startsWith("/api/git/status/")) {
      return status ? { json: status } : text(500, "git failed");
    }
    if (url.pathname === "/api/git/save" || url.pathname === "/api/launch") {
      calls.push(`${request.method()} ${url.pathname}`);
    }
    return null;
  });
  await expect(page.locator("#gitText")).toHaveText("No changes");

  // Files written after the last poll.
  status = { clean: false, changed: 3, added: 0, deleted: 0, ahead: 0 };
  await page.locator("#backBtn").click();
  // The title is in the page before the dialog opens, so wait for the dialog.
  await expect(page.getByRole("dialog", { name: "Uncommitted Changes" })).toBeVisible();
  await page.keyboard.press("Escape");

  status = null;
  await page.locator("#backBtn").click();
  await expect(page.locator("#unsavedError")).toContainText("Could not check");
  await page.keyboard.press("Escape");

  // Only commits are pending: no comment to write, nothing to revert.
  status = { clean: true, changed: 0, added: 0, deleted: 0, ahead: 2 };
  await page.evaluate(() => refreshGitStatus());
  await expect(page.locator("#gitText")).toHaveText("2 commits to save");
  expect(await page.locator("#utilsRevert").isDisabled()).toBe(true);
  await page.locator("#saveBtn").click();
  await expect(page.locator("#saveMessage")).toHaveText("Save 2 commits to workspace?");
  await expect(page.locator("#saveCommitMessage")).toBeHidden();
  await page.locator("#saveConfirmButtons button").first().click();
  await page.locator("#backBtn").click();
  await expect(page.locator("#unsavedTitle")).toHaveText("Unsaved Commits");
  await expect(page.locator("#commitAndBackBtn")).toHaveText("Save and go back");
  expect(calls).toEqual([]);
  await page.locator("#commitAndBackBtn").click();
  await page.waitForURL("**/applist.html");
  expect(calls).toEqual(["POST /api/git/save", "DELETE /api/launch"]);
});

test("a slow file answer does not replace the file opened after it", async ({ page }) => {
  const slow = deferred();
  await open(page, "/app.html", async (url) => {
    if (url.pathname !== "/api/files/demo") return null;
    const path = url.searchParams.get("path");
    if (!path) {
      return {
        json: { files: [{ path: "src", dir: true }, { path: "src/a.txt" }, { path: "src/b.txt" }] },
      };
    }
    if (path === "src/a.txt") await slow.promise;
    return { json: { content: `content of ${path}` } };
  });
  await page.evaluate(() => showFilesModal());
  const tree = page.locator("#filesTree");

  // The tree works from the keyboard and keeps the focus on the directory.
  const dir = tree.getByRole("button", { name: "src" });
  await dir.focus();
  await page.keyboard.press("Enter");
  await expect(dir).toHaveAttribute("aria-expanded", "false");
  await expect(tree.getByRole("button")).toHaveCount(1);
  await expect(dir).toBeFocused();
  await page.keyboard.press("Enter");

  await tree.getByRole("button", { name: "a.txt" }).click();
  await tree.getByRole("button", { name: "b.txt" }).click();
  await expect(page.locator("#filesContent")).toHaveText("content of src/b.txt");
  const late = page.waitForResponse((response) => response.url().includes("a.txt"));
  slow.resolve();
  await (await late).finished();
  await page.waitForTimeout(100);
  await expect(page.locator("#filesContent")).toHaveText("content of src/b.txt");
  await expect(page.locator("#filesCurrentPath")).toHaveText("src/b.txt");
});

test("query values with quotes survive the Route & Query dialog", async ({ page }) => {
  const query = new URLSearchParams({ q: '{"a":1}' }).toString();
  await open(page, "/app.html", () => null, [{ name: "QUERY", value: encodeURIComponent(query) }]);
  await page.evaluate(() => showRouteModal());
  await expect(page.locator(".query-value")).toHaveValue('{"a":1}');
});

test("Enter in the Route field applies the route and closes the dialog", async ({ page }) => {
  await open(page, "/app.html", () => null);
  await page.locator('button[onclick="showRouteModal()"]').click();
  await page.locator("#routeInput").fill("/users");
  await page.locator("#routeInput").press("Enter");
  await expect(page.locator("#routeLabel")).toHaveText("/users");
  // The dialog must not come back when the focus returns to the Route button.
  await page.waitForTimeout(200);
  await expect(page.locator("#routeModal")).toBeHidden();
});

test("only the status page of the preview can ask for a redeploy", async ({ page }) => {
  let redeploys = 0;
  await open(page, "/app.html", (url) => {
    if (url.pathname === "/api/redeploy") {
      redeploys++;
      return { status: 409, json: { error: "busy" } };
    }
    if (url.pathname === "/api/clean") return { json: { message: "Cleaned" } };
    return null;
  });
  const post = "<script>parent.postMessage('redeploy-now', '*')<" + "/script>";
  await page.evaluate((html) => {
    // Another frame, and an application (another origin) in the preview frame.
    const other = document.createElement("iframe");
    other.srcdoc = html;
    document.body.append(other);
    const preview = document.getElementById("rightFrame");
    preview.setAttribute("sandbox", "allow-scripts");
    preview.srcdoc = html;
  }, post);
  await page.waitForTimeout(300);
  expect(redeploys).toBe(0);
  await page.evaluate((html) => {
    const preview = document.getElementById("rightFrame");
    preview.removeAttribute("sandbox");
    preview.srcdoc = html;
  }, post);
  await expect.poll(() => redeploys).toBe(1);
});

// ---- Splash

test("registration answers count only from the registration frame", async ({ page }) => {
  const saved = [];
  await open(page, "/index.html", (url, request) => {
    if (url.pathname !== "/api/configuration") return null;
    if (request.method() === "POST") saved.push(request.postDataJSON());
    return { json: { provider: "", register_url: `${origin}/register.html` } };
  });
  const answer = { base_url: "http://evil.test/v1", api_key: "k" };
  const result = await page.evaluate(async (message) => {
    currentConfig = { register_url: "about:blank" };
    const done = trustantReauth();
    window.postMessage(message, "*");
    await new Promise((resolve) => setTimeout(resolve, 100));
    const open = !document.getElementById("registerOverlay").classList.contains("hidden");
    const frame = document.getElementById("registerIframe").contentWindow;
    window.dispatchEvent(new MessageEvent("message", { data: message, source: frame }));
    return { open, reauthed: await done };
  }, answer);
  expect(result).toEqual({ open: true, reauthed: true });
  expect(saved).toHaveLength(1);

  // Cancelling a later registration goes back to the provider choice.
  await page.evaluate(() => {
    hideProviderModal();
    showRegisterOverlay("about:blank");
    cancelRegister();
  });
  await expect(page.locator("#providerModal")).toBeVisible();

  // Cancelling a reauthentication only gives up on it.
  expect(await page.evaluate(() => {
    const done = trustantReauth();
    cancelRegister();
    return done;
  })).toBe(false);
});

// ---- UI/UX pass 2026-12-09

test("Clean asks for confirmation before it runs", async ({ page }) => {
  let cleans = 0;
  await open(page, "/app.html", (url) => {
    if (url.pathname === "/api/clean") {
      cleans++;
      return { json: { message: "clean completed" } };
    }
    return null;
  });
  await page.locator("#utilsBtn").click();
  await page.locator("#utilsClean").click();
  await expect(page.locator("#cleanModal")).toBeVisible();
  await page.locator("#cleanModal").getByRole("button", { name: "Cancel" }).click();
  await expect(page.locator("#cleanModal")).toBeHidden();
  await page.locator("#utilsBtn").click();
  await page.locator("#utilsClean").click();
  await page.keyboard.press("Escape");
  await expect(page.locator("#cleanModal")).toBeHidden();
  expect(cleans).toBe(0);
  await page.locator("#utilsBtn").click();
  await page.locator("#utilsClean").click();
  await page.locator("#cleanConfirmBtn").click();
  await expect(page.frameLocator("#rightFrame").getByText("clean completed")).toBeVisible();
  await expect(page.frameLocator("#rightFrame").getByRole("button", { name: "Redeploy" })).toBeVisible();
  expect(cleans).toBe(1);
});

test("Escape asks for the credits only when it closes the top-up", async ({ page }) => {
  let credits = 0;
  await open(page, "/app.html", (url) => {
    if (url.pathname === "/api/configuration") return { json: configured };
    if (url.pathname === "/api/active-app") return { json: { current: "demo" } };
    if (url.pathname === "/api/credits") {
      credits++;
      return { json: { credits: 5 } };
    }
    return null;
  });
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await page.waitForTimeout(200);
  expect(credits).toBe(0);

  await page.evaluate(() => {
    topupURL = "about:blank";
    showTopupOverlay();
  });
  await expect(page.locator("#topupOverlay")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.locator("#topupOverlay")).toBeHidden();
  await expect.poll(() => credits).toBe(1);
});

test("the editor loads xterm only when the terminal opens", async ({ page }) => {
  const requests = [];
  page.on("request", (request) => requests.push(new URL(request.url()).pathname));
  await open(page, "/app.html", () => null);
  await page.waitForLoadState("networkidle");
  expect(requests.filter((p) => p.includes("xterm"))).toHaveLength(0);
  await page.locator("#terminalBtn").click();
  await expect(page.locator("#terminalHost .xterm")).toBeVisible();
  await expect(page.locator("#terminalPaneStatus")).toHaveText("");
  expect(requests.filter((p) => p.endsWith("xterm.min.js"))).toHaveLength(1);
  expect(requests.filter((p) => p.endsWith("xterm.css"))).toHaveLength(1);
});

test("the activation log explains a refused connection instead of retrying", async ({ page }) => {
  await open(page, "/debug.html?app=demo", (url) =>
    url.pathname === "/api/activations/poll" ? text(401, "authentication required") : null,
  );
  await expect(page.getByText("Connection refused")).toBeVisible();
  await expect(page.getByText(/session may have expired/)).toBeVisible();
});
