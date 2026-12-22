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
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "fs";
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

describe("build-zip.sh", () => {
  let env, action, zip;
  const build = () => run(["bash", join(import.meta.dir, "../util/build-zip.sh"), action, zip], env);
  const names = () => run(["unzip", "-Z1", zip]).output.trim().split("\n").filter((name) => !name.endsWith("/")).sort();
  const add = (name, content = "x") => {
    mkdirSync(dirname(join(action, name)), { recursive: true });
    writeFileSync(join(action, name), content);
  };

  beforeAll(() => {
    const real = ["7zz", "7z", "7za"].map((name) => Bun.which(name)).find(Boolean);
    if (!real) throw new Error("7-Zip is needed: 7zz, 7z or 7za");
    // Not every version fails to update an archive with a large file as 7zz
    // 24.07 of prereq.yml does.
    const bin = join(dir, "bin");
    mkdirSync(bin);
    writeFileSync(join(bin, "7zz"), `#!/bin/sh\n[ ! -e "$2" ] || { echo E_NOTIMPL; exit 2; }\nexec "${real}" "$@"\n`);
    chmodSync(join(bin, "7zz"), 0o755);
    env = { PATH: `${bin}:${process.env.PATH}` };
    action = join(dir, "packages/api/big");
    zip = `${action}.zip`;
  });

  test("builds the archive again at every save", () => {
    add("__main__.py");
    add("old.py");
    add("model.bin", crypto.getRandomValues(new Uint8Array(65536)));
    expect(build()).toEqual({ exitCode: 0, output: "" });
    expect(names()).toEqual(["__main__.py", "model.bin", "old.py"]);
    rmSync(join(action, "old.py"));
    add("new.py");
    expect(build()).toEqual({ exitCode: 0, output: "" });
    expect(names()).toEqual(["__main__.py", "model.bin", "new.py"]);
  });

  test("packs the environment once and without its interpreter", () => {
    add("requirements.txt", "idna\n");
    add("virtualenv/bin/activate_this.py");
    add("virtualenv/lib/python3.12/site-packages/idna/core.py");
    symlinkSync("lib", join(action, "virtualenv/lib64"));
    symlinkSync(process.execPath, join(action, "virtualenv/bin/python"));
    symlinkSync("python", join(action, "virtualenv/bin/python3"));
    symlinkSync("python", join(action, "virtualenv/bin/python3.12"));
    expect(build().exitCode).toBe(0);
    expect(names()).toEqual([
      "__main__.py", "model.bin", "new.py",
      "virtualenv/bin/activate_this.py", "virtualenv/lib/python3.12/site-packages/idna/core.py",
    ]);
  });

  test("packs node_modules", () => {
    add("node_modules/left/index.js");
    expect(build().exitCode).toBe(0);
    expect(names()).toContain("node_modules/left/index.js");
  });
});
