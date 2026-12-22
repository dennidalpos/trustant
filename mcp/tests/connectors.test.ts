// Added by the Trustant project (see legal/VENDORED.md and TRUSTANT-CHANGES.md).
// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

import assert from "node:assert/strict"
import { spawnSync } from "node:child_process"
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import test from "node:test"
import actionAddDatabase, { DATABASE_DRIVERS, DATABASE_ENGINES } from "../src/tools/add-database.ts"
import actionAddImap from "../src/tools/add-imap.ts"
import actionAddTika from "../src/tools/add-tika.ts"
import { normalizeRequirement, runtimeLibraries } from "../src/tools/requirements.ts"

const BASE = "#--kind python:default\nimport os\nbuilder = []\n## build-context ##\n"

function resultText(result: { content: { text: string }[] }): string {
  return result.content.map((part) => part.text).join("\n")
}

function inApp(env: string, run: (mainPath: string) => void): void {
  const previous = process.cwd()
  const directory = mkdtempSync(join(tmpdir(), "openserverless-mcp-connectors-"))
  try {
    process.chdir(directory)
    writeFileSync(".env", env)
    const dir = join("packages", "v1", "docs")
    mkdirSync(dir, { recursive: true })
    const mainPath = join(dir, "__main__.py")
    writeFileSync(mainPath, BASE)
    run(mainPath)
  } finally {
    process.chdir(previous)
    rmSync(directory, { recursive: true, force: true })
  }
}

/** A Python interpreter on this machine, if any, to check generated syntax. */
function python(): string | undefined {
  for (const candidate of ["python3", "python"]) {
    const probe = spawnSync(candidate, ["-c", "import sys; print(sys.version_info[0])"], { encoding: "utf-8" })
    if (probe.status === 0 && probe.stdout.trim() === "3") return candidate
  }
  return undefined
}

function assertPythonParses(source: string): void {
  const interpreter = python()
  if (!interpreter) return
  const result = spawnSync(interpreter, ["-c", "import ast, sys; ast.parse(sys.stdin.read())"], { input: source, encoding: "utf-8" })
  assert.equal(result.status, 0, result.stderr)
}

const IMAP_ENV = "IMAP_HOST=mail.example.com\nIMAP_USER=user@example.com\nIMAP_PASSWORD=pw-value-42\n"

test("action_add_imap refuses without the mailbox settings and changes nothing", () => {
  inApp("IMAP_HOST=mail.example.com\n", (mainPath) => {
    const result = actionAddImap.handler({ endpoint: "v1/docs" }) as any
    assert.equal(result.isError, true)
    assert.match(resultText(result), /IMAP_USER, IMAP_PASSWORD not configured/)
    assert.doesNotMatch(resultText(result), /mail\.example\.com/)
    assert.equal(readFileSync(mainPath, "utf-8"), BASE)
  })
})

test("action_add_imap injects a read-only client and is idempotent", () => {
  inApp(IMAP_ENV, (mainPath) => {
    const text = resultText(actionAddImap.handler({ endpoint: "v1/docs" }) as any)
    assert.match(text, /Added IMAP to endpoint 'v1\/docs'/)
    assert.doesNotMatch(text, /pw-value-42|user@example\.com/)

    const main = readFileSync(mainPath, "utf-8")
    for (const name of ["IMAP_HOST", "IMAP_PORT", "IMAP_USER", "IMAP_PASSWORD"]) {
      assert.ok(main.includes(`#--param ${name} "$${name}"`), name)
    }
    assert.match(main, /readonly=True/)
    assert.match(main, /builder\.append\(init_imap\)/)
    assert.doesNotMatch(main, /pw-value-42|user@example\.com/, "values are never copied")
    assertPythonParses(main)

    const again = resultText(actionAddImap.handler({ endpoint: "v1/docs" }) as any)
    assert.match(again, /already configured/)
    assert.equal(readFileSync(mainPath, "utf-8"), main)
  })
})

test("action_add_database wires PostgreSQL and SQLite aliases side by side", () => {
  inApp("CRM_DB_URL=postgresql://u:p@db:5432/crm\nLOCAL_DB_URL=sqlite:///tmp/local.db\n", (mainPath) => {
    const crm = resultText(actionAddDatabase.handler({ endpoint: "v1/docs", engine: "postgresql", alias: "crm" }) as any)
    assert.match(crm, /ctx\.DB\["crm"\]/)
    const local = resultText(actionAddDatabase.handler({ endpoint: "v1/docs", engine: "sqlite", alias: "local" }) as any)
    assert.match(local, /placeholders: \?/)

    const main = readFileSync(mainPath, "utf-8")
    assert.ok(main.includes('#--param CRM_DB_URL "$CRM_DB_URL"'))
    assert.ok(main.includes('#--param LOCAL_DB_URL "$LOCAL_DB_URL"'))
    assert.match(main, /def init_db_crm\(args, ctx\):/)
    assert.match(main, /def init_db_local\(args, ctx\):/)
    assert.doesNotMatch(main, /u:p@db/, "the URL value is never copied")
    assertPythonParses(main)

    const again = resultText(actionAddDatabase.handler({ endpoint: "v1/docs", engine: "postgresql", alias: "crm" }) as any)
    assert.match(again, /already configured/)
    assert.equal(readFileSync(mainPath, "utf-8"), main)
  })
})

test("action_add_database refuses a missing URL, a bad alias and a bad engine", () => {
  inApp("", (mainPath) => {
    const missing = actionAddDatabase.handler({ endpoint: "v1/docs", engine: "sqlite", alias: "crm" }) as any
    assert.equal(missing.isError, true)
    assert.match(resultText(missing), /CRM_DB_URL is not configured/)

    const alias = actionAddDatabase.handler({ endpoint: "v1/docs", engine: "sqlite", alias: "Bad-Name" }) as any
    assert.equal(alias.isError, true)

    const engine = actionAddDatabase.handler({ endpoint: "v1/docs", engine: "db2" as any, alias: "crm" }) as any
    assert.equal(engine.isError, true)
    assert.equal(readFileSync(mainPath, "utf-8"), BASE)
  })
})

test("action_add_database accepts all engines with the vendored runtime drivers", () => {
  for (const engine of DATABASE_ENGINES) {
    const driver = DATABASE_DRIVERS[engine]
    assert.ok(!driver || runtimeLibraries().includes(normalizeRequirement(driver)), engine)
  }
})

test("action_add_database encrypts SQL Server connections unless the URL opts out", (t) => {
  const interpreter = python()
  if (!interpreter) return t.skip("no Python interpreter")
  inApp("ERP_DB_URL=x\n", (mainPath) => {
    actionAddDatabase.handler({ endpoint: "v1/docs", engine: "sqlserver", alias: "erp" })
    const script = `
import json, sys, types
calls = []
sys.modules["certifi"] = types.SimpleNamespace(where=lambda: "/ca.pem")
sys.modules["pytds"] = types.SimpleNamespace(connect=lambda **k: calls.append(k))
scope = {}
exec(open(sys.argv[1], encoding="utf-8").read(), scope)
base = "sqlserver://us%40er:p%3Aw@db.example.com"
for url in (base + "/erp", base + ":1444/erp?encrypt=false"):
  scope["init_db_erp"]({"ERP_DB_URL": url}, types.SimpleNamespace())
try:
  scope["init_db_erp"]({"ERP_DB_URL": base + "/erp?encrypt=maybe"}, types.SimpleNamespace())
except RuntimeError as e:
  calls.append(str(e))
print(json.dumps(calls))
`
    const run = spawnSync(interpreter, ["-c", script, mainPath], { encoding: "utf-8" })
    assert.equal(run.status, 0, run.stderr)
    const login = { dsn: "db.example.com", user: "us@er", password: "p:w", database: "erp" }
    assert.deepEqual(JSON.parse(run.stdout), [
      { ...login, port: 1433, cafile: "/ca.pem" },
      { ...login, port: 1444, cafile: null },
      "encrypt in the database URL must be true or false",
    ])
  })
})

test("action_add_database follows the drivers the action runtime ships", () => {
  const env = "ERP_DB_URL=x\n"
  for (const engine of DATABASE_ENGINES) {
    const driver = DATABASE_DRIVERS[engine]
    const shipped = !driver || runtimeLibraries().includes(normalizeRequirement(driver))
    inApp(env, (mainPath) => {
      const result = actionAddDatabase.handler({ endpoint: "v1/docs", engine, alias: "erp" }) as any
      if (shipped) {
        assert.notEqual(result.isError, true, engine)
        assertPythonParses(readFileSync(mainPath, "utf-8"))
      } else {
        assert.equal(result.isError, true, engine)
        assert.match(resultText(result), /not shipped by the OpenServerless Python action runtime/)
        assert.equal(readFileSync(mainPath, "utf-8"), BASE)
      }
    })
  }
})

test("the Tika, IMAP and database connectors combine in one action", () => {
  inApp(`${IMAP_ENV}CRM_DB_URL=postgresql://u:p@db/crm\n`, (mainPath) => {
    actionAddTika.handler({ endpoint: "v1/docs" })
    actionAddImap.handler({ endpoint: "v1/docs" })
    actionAddDatabase.handler({ endpoint: "v1/docs", engine: "postgresql", alias: "crm" })
    const main = readFileSync(mainPath, "utf-8")
    for (const init of ["init_tika", "init_imap", "init_db_crm"]) {
      assert.match(main, new RegExp(`builder\\.append\\(${init}\\)`))
    }
    assertPythonParses(main)
  })
})
