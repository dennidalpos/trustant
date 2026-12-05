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
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "fs";
import { tmpdir } from "os";
import { join } from "path";
import { parse } from "shell-quote";
import { deployAction } from "./deploy.js";
import { commandArgs } from "./env_utils.js";

const SECRETS = [
  "plain", "ab$Xcd", "a${HOME}b", "a$$b", "p$", "$1", 'a"b', '"quoted"', "a'b", "a\\b", "a\\\\b", "a\\",
  "a b", "a #b", "a;b&c|d", "a*b", "a(b)", "a`id`b", '{"k":"v $HOME"}', "è€",
];

describe("command arguments", () => {
  test("pass a quoted value unchanged", () => {
    for (const K of SECRETS) {
      expect(commandArgs('ops x --k "$K" "${K}" -z', parse, { K })).toEqual(["ops", "x", "--k", K, K, "-z"]);
    }
  });

  // What `ops` does with a parameter: getFormattedJSON of openwhisk-cli.
  const received = (value) => {
    try {
      return JSON.parse(value);
    } catch {
      return JSON.parse(`"${value}"`);
    }
  };

  test("give an action the exact value", () => {
    for (const K of [...SECRETS, "", " a ", "a\tb", "1.10", "1e5", "12345678901234567890", "007"]) {
      for (const flag of ["--param", "-p", "--annotation", "-a"]) {
        const args = commandArgs(`ops x ${flag} K "$K" ${flag} L "\${K}" -z`, parse, { K });
        expect([args[2], args[3], args[5], args[6], args[8]]).toEqual([flag, "K", flag, "L", "-z"]);
        for (const value of [args[4], args[7]]) {
          expect(received(value)).toEqual(K.startsWith("{") ? JSON.parse(K) : K);
        }
      }
    }
  });

  test("keep the type of JSON values and the literals of the source", () => {
    for (const K of ["123", "-1.5", "true", "null", '["a"]', '{"a":{"b":1}}']) {
      expect(commandArgs('ops x --param K "$K"', parse, { K })[4]).toBe(K);
    }
    expect(commandArgs(`ops x --param K '"5"' --param H "http://$H/x"`, parse, { H: "h" }))
      .toEqual(["ops", "x", "--param", "K", '"5"', "--param", "H", '"http://h/x"']);
  });

  test("split an unquoted value only at blanks", () => {
    expect(commandArgs("ops $K end", parse, { K: ' --web "a" $HOME ' })).toEqual(["ops", "--web", '"a"', "$HOME", "end"]);
    expect(commandArgs('ops $K "$K" end', parse, { K: "" })).toEqual(["ops", "", "end"]);
    expect(commandArgs("ops a$K/b", parse, { K: "x$y" })).toEqual(["ops", "ax$y/b"]);
  });

  test("keep the syntax of the command line", () => {
    const env = { K: "v$X" };
    expect(commandArgs(`ops '$K' "it's $K" "{\\"k\\":\\"$K\\"}" \${M:-256}`, parse, env))
      .toEqual(["ops", "$K", "it's v$X", '{"k":"v$X"}', "256"]);
  });
});

describe("deployAction", () => {
  const saved = { ...process.env };
  const cwd = process.cwd();
  let dir;

  beforeAll(() => {
    dir = mkdtempSync(join(tmpdir(), "deploy-test-"));
    mkdirSync(join(dir, "packages/api"), { recursive: true });
    writeFileSync(join(dir, "packages/api/hello.py"), '#--param K "$K"\n');
    writeFileSync(join(dir, "ops"), '#!/bin/sh\nprintf "%s\\n" "$@" >> "$OPS_ARGS"\n[ "$1" != action ] || exit 3\n');
    chmodSync(join(dir, "ops"), 0o755);
    Object.assign(process.env, { PATH: `${dir}:${saved.PATH}`, OPS_PWD: dir, OPS_ARGS: join(dir, "args"), K: 'ab$Xcd"e' });
    process.chdir(dir);
  });

  afterAll(() => {
    process.chdir(cwd);
    for (const name of ["PATH", "OPS_PWD", "OPS_ARGS", "K"]) {
      if (saved[name] === undefined) delete process.env[name];
      else process.env[name] = saved[name];
    }
    rmSync(dir, { recursive: true });
  });

  test("gives ops the whole secret and keeps it out of the log", async () => {
    const lines = [];
    const log = console.log;
    console.log = (...args) => lines.push(args.join(" "));
    try {
      await deployAction("packages/api/hello.py");
    } finally {
      console.log = log;
    }
    expect(readFileSync(join(dir, "args"), "utf8"))
      .toBe('package\nupdate\napi\naction\nupdate\napi/hello\npackages/api/hello.py\n--param\nK\n"ab$Xcd\\"e"\n');
    expect(lines.join("\n")).toContain("command failed (3)");
    expect(lines.join("\n")).not.toContain("ab$Xcd");
  });
});

describe("deployAction state", () => {
  const saved = { ...process.env };
  const cwd = process.cwd();
  let dir;

  beforeAll(() => {
    dir = mkdtempSync(join(tmpdir(), "deploy-state-"));
    mkdirSync(join(dir, "packages/web"), { recursive: true });
    writeFileSync(join(dir, "packages/web/hello.js"), "function main() { return {} }\n");
    writeFileSync(join(dir, "packages/web/other.js"), "function main() { return {} }\n");
    // ops fails `package update` while the file FAIL exists.
    writeFileSync(join(dir, "ops"), '#!/bin/sh\nprintf "%s\n" "$*" >> "$OPS_ARGS"\nif [ "$1" = package ] && [ -e "$OPS_PWD/FAIL" ]; then exit 4; fi\nexit 0\n');
    chmodSync(join(dir, "ops"), 0o755);
    Object.assign(process.env, { PATH: `${dir}:${saved.PATH}`, OPS_PWD: dir, OPS_ARGS: join(dir, "args") });
    process.chdir(dir);
  });

  afterAll(() => {
    process.chdir(cwd);
    for (const name of ["PATH", "OPS_PWD", "OPS_ARGS"]) {
      if (saved[name] === undefined) delete process.env[name];
      else process.env[name] = saved[name];
    }
    rmSync(dir, { recursive: true });
  });

  const quiet = async (fn) => {
    const log = console.log;
    console.log = () => {};
    try {
      return await fn();
    } finally {
      console.log = log;
    }
  };

  test("a failed package update does not block the next deploy of the action", async () => {
    writeFileSync(join(dir, "FAIL"), "");
    await expect(quiet(() => deployAction("packages/web/hello.js"))).rejects.toThrow("command failed (4)");
    rmSync(join(dir, "FAIL"));
    writeFileSync(join(dir, "args"), "");
    await quiet(() => deployAction("packages/web/hello.js"));
    expect(readFileSync(join(dir, "args"), "utf8")).toBe(
      "package update web\naction update web/hello packages/web/hello.js\n");
  });

  test("records each deployed action once for undeploy, keeping the others", async () => {
    mkdirSync(join(dir, ".ops"), { recursive: true });
    writeFileSync(join(dir, ".ops/deployment.json"), JSON.stringify({ packages: ["api"], packageActions: { api: ["x"] } }));
    await quiet(() => deployAction("packages/web/hello.js"));
    await quiet(() => deployAction("packages/web/other.js"));
    await quiet(() => deployAction("packages/web/hello.js"));
    expect(JSON.parse(readFileSync(join(dir, ".ops/deployment.json"), "utf8"))).toEqual({
      packages: ["api", "web"],
      packageActions: { api: ["x"], web: ["hello", "other"] },
    });
  });
});
