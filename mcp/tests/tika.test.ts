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
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import test from "node:test"
import actionAddTika, { TIKA_DEFAULT_URL } from "../src/tools/add-tika.ts"

function resultText(result: { content: { text: string }[] }): string {
  return result.content.map((part) => part.text).join("\n")
}

function inEndpoint(path: string, run: (mainPath: string) => void): void {
  const previous = process.cwd()
  const directory = mkdtempSync(join(tmpdir(), "openserverless-mcp-tika-"))
  try {
    process.chdir(directory)
    const [pkg, name] = path.split("/")
    const dir = join("packages", pkg, name)
    mkdirSync(dir, { recursive: true })
    const mainPath = join(dir, "__main__.py")
    writeFileSync(mainPath, "#--kind python:default\nimport os\nbuilder = []\n## build-context ##\n")
    run(mainPath)
  } finally {
    process.chdir(previous)
    rmSync(directory, { recursive: true, force: true })
  }
}

test("action_add_tika injects the Tika client and TIKA_URL param", () => {
  inEndpoint("v1/docs", (mainPath) => {
    const text = resultText(actionAddTika.handler({ endpoint: "v1/docs" }) as any)
    assert.match(text, /Added Tika to endpoint 'v1\/docs'/)
    assert.match(text, /ctx\.TIKA/)

    const main = readFileSync(mainPath, "utf-8")
    assert.match(main, /#--param TIKA_URL "\$TIKA_URL"/)
    assert.match(main, /def init_tika\(args, ctx\):/)
    assert.match(main, /builder\.append\(init_tika\)/)
    // Tika answers in UTF-8 without declaring it: requests would guess Latin-1
    assert.match(main, /content\.decode\("utf-8", "replace"\)/)
    assert.ok(main.includes(`url = "${TIKA_DEFAULT_URL}"`), "default URL is baked in")
    assert.ok(main.indexOf("## build-context ##") < main.indexOf("init_tika"), "injected after the marker")
  })
})

test("action_add_tika is idempotent", () => {
  inEndpoint("v1/docs", (mainPath) => {
    actionAddTika.handler({ endpoint: "v1/docs" })
    const once = readFileSync(mainPath, "utf-8")
    const text = resultText(actionAddTika.handler({ endpoint: "v1/docs" }) as any)
    assert.match(text, /already configured/)
    assert.equal(readFileSync(mainPath, "utf-8"), once)
  })
})

test("action_add_tika rejects invalid endpoints", () => {
  inEndpoint("v1/docs", () => {
    const text = resultText(actionAddTika.handler({ endpoint: "v1/my_docs" }) as any)
    assert.match(text, /Error/)
  })
})
