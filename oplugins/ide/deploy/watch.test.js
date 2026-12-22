/*
 * Licensed to the Apache Software Foundation (ASF) under one
 * or more contributor license agreements.  See the NOTICE file
 * distributed with this work for additional information
 * regarding copyright ownership.  The ASF licenses this file
 * to you under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance
 * with the License.  You may obtain a copy of the License at
 *
 *   http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

// Modified by the Trustant project: see oplugins/TRUSTANT-CHANGES.md.

import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "fs";
import { tmpdir } from "os";
import { join } from "path";
import { checkAndDeploy, shouldDeploy, watcherOptions } from "./watch.js";

describe("development watcher", () => {
  test("waits for generated wrappers to finish multi-write updates", () => {
    expect(watcherOptions.awaitWriteFinish).toEqual({
      stabilityThreshold: 500,
      pollInterval: 100,
    });
  });

  test("deploys files created while devel runs, not only changed ones", () => {
    expect(shouldDeploy("add", "packages/probe/hello.js")).toBe(true);
    expect(shouldDeploy("add", "packages/probe/multi/__main__.py")).toBe(true);
    expect(shouldDeploy("change", "packages/probe/hello.js")).toBe(true);
  });

  test("ignores events and files that are not actions", () => {
    expect(shouldDeploy("unlink", "packages/probe/hello.js")).toBe(false);
    expect(shouldDeploy("addDir", "packages/probe")).toBe(false);
    expect(shouldDeploy("add", "packages/.gitkeep")).toBe(false);
    expect(shouldDeploy("add", "packages/probe/.gitkeep")).toBe(false);
    expect(shouldDeploy("add", "packages/probe/hello.zip")).toBe(false);
    expect(shouldDeploy("add", "packages/probe/multi/node_modules/x/index.js")).toBe(false);
    expect(shouldDeploy("add", "")).toBe(false);
  });
});

describe("deploys of the watcher", () => {
  const saved = { ...process.env };
  const cwd = process.cwd();
  const log = console.log;
  let dir;

  beforeAll(() => {
    dir = realpathSync(mkdtempSync(join(tmpdir(), "watch-test-")));
    for (const action of ["one", "two"]) {
      mkdirSync(join(dir, "packages/shop", action), { recursive: true });
      writeFileSync(join(dir, "packages/shop", action, "requirements.txt"), "");
    }
    // Like the real packaging, `ops ide util action` fails when another one of
    // the same action is running. It logs the source it packages.
    writeFileSync(join(dir, "ops"), `#!/bin/sh
[ "$1 $2 $3" = "ide util action" ] || exit 0
action="\${4#A=}"
lock="$OPS_PWD/lock-\${action#shop/}"
mkdir "$lock" || { echo "overlap $action" >> "$OPS_PWD/log"; exit 17; }
echo "start $action $(cat "$OPS_PWD/packages/$action/__main__.py")" >> "$OPS_PWD/log"
sleep 0.5
echo "end $action" >> "$OPS_PWD/log"
rmdir "$lock"
`);
    chmodSync(join(dir, "ops"), 0o755);
    Object.assign(process.env, { PATH: `${dir}:${saved.PATH}`, OPS_PWD: dir });
    process.chdir(dir);
    console.log = () => {};
  });

  beforeEach(() => {
    writeFileSync(join(dir, "log"), "");
    for (const action of ["one", "two"]) write(action, "v1");
  });

  afterAll(() => {
    console.log = log;
    process.chdir(cwd);
    for (const name of ["PATH", "OPS_PWD"]) {
      if (saved[name] === undefined) delete process.env[name];
      else process.env[name] = saved[name];
    }
    rmSync(dir, { recursive: true });
  });

  const write = (action, text) => writeFileSync(join(dir, "packages/shop", action, "__main__.py"), text);
  const events = () => readFileSync(join(dir, "log"), "utf8").trim().split("\n");
  const until = async (line) => {
    while (!events().includes(line)) await Bun.sleep(10);
  };

  test("groups the files of a new action in one deploy", async () => {
    await Promise.all([
      checkAndDeploy("add", "packages/shop/one/__main__.py"),
      checkAndDeploy("add", "packages/shop/one/requirements.txt"),
    ]);
    expect(events()).toEqual(["start shop/one v1", "end shop/one"]);
  });

  test("deploys a change made during a deploy after it", async () => {
    const first = checkAndDeploy("change", "packages/shop/one/__main__.py");
    await until("start shop/one v1");
    write("one", "v2");
    await Promise.all([first, checkAndDeploy("change", "packages/shop/one/__main__.py")]);
    expect(events()).toEqual(["start shop/one v1", "end shop/one", "start shop/one v2", "end shop/one"]);
  });

  test("a file removed at once does not hide the change of another one", async () => {
    const gone = join(dir, "packages/shop/one/gone.py");
    writeFileSync(gone, "");
    const deploys = [
      checkAndDeploy("add", "packages/shop/one/gone.py"),
      checkAndDeploy("change", "packages/shop/one/__main__.py"),
    ];
    rmSync(gone);
    await Promise.all(deploys);
    expect(events()).toEqual(["start shop/one v1", "end shop/one"]);
  });

  test("deploys different actions in parallel", async () => {
    await Promise.all([
      checkAndDeploy("change", "packages/shop/one/__main__.py"),
      checkAndDeploy("change", "packages/shop/two/__main__.py"),
    ]);
    expect(events().map((line) => line.split(" ")[0])).toEqual(["start", "start", "end", "end"]);
  });
});
