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

// Added by the Trustant project: see oplugins/TRUSTANT-CHANGES.md.

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "fs";
import { tmpdir } from "os";
import { dirname, join } from "path";

const run = (cmd, env = {}) => {
  const { exitCode, stdout, stderr } = Bun.spawnSync(cmd, { env: { ...process.env, ...env } });
  return { exitCode, output: stdout.toString() + stderr.toString() };
};

let dir;
beforeAll(() => { dir = mkdtempSync(join(tmpdir(), "scripts-test-")); });
afterAll(() => rmSync(dir, { recursive: true }));

describe("stop.sh", () => {
  const pidfile = () => join(dir, "deploy.pid");
  const stop = (content) => {
    writeFileSync(pidfile(), content);
    const { exitCode } = run(["bash", join(import.meta.dir, "stop.sh"), pidfile()]);
    expect(existsSync(pidfile())).toBe(false);
    return exitCode;
  };

  test("leaves an unrelated process with the recorded number alone", async () => {
    const other = Bun.spawn(["sleep", "30"]);
    try {
      expect(stop(String(other.pid))).toBe(0);
      await Bun.sleep(200);
      expect(other.exitCode).toBe(null);
      expect(other.signalCode).toBe(null);
    } finally {
      other.kill();
    }
  });

  test("ends the deployer", async () => {
    const script = join(dir, "ide/deploy/index.js");
    mkdirSync(dirname(script), { recursive: true });
    writeFileSync(script, 'console.log("up"); setInterval(() => {}, 1000);\n');
    const deployer = Bun.spawn([process.execPath, script, "/app", "-w"], { stdout: "pipe" });
    await deployer.stdout.getReader().read();
    expect(stop(String(deployer.pid))).toBe(0);
    await deployer.exited;
    expect(deployer.signalCode).toBe("SIGTERM");
  });

  test("ignores a file without a process, and a missing one", () => {
    for (const content of ["", "x; exit 7", "-1", "999999999"]) {
      expect(stop(content)).toBe(0);
    }
    expect(run(["bash", join(import.meta.dir, "stop.sh"), pidfile()]).exitCode).toBe(0);
  });
});
