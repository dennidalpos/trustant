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

import { describe, expect, test } from "bun:test";
import { shouldDeploy, watcherOptions } from "./watch.js";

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
