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

import { z } from "zod"
import { parseEndpoint, injectConnector, error, status, defineTool, endpointArg } from "../lib.ts"
import { hasEnvSecret } from "../secrets.ts"
import { normalizeRequirement, runtimeLibraries } from "./requirements.ts"

export const DATABASE_ENGINES = ["postgresql", "mysql", "sqlserver", "oracle", "sqlite"] as const
export type DatabaseEngine = (typeof DATABASE_ENGINES)[number]

/**
 * Python driver of each engine. null means the standard library (sqlite3).
 * WHY: actions may only use what the action runtime ships, so an engine is
 * refused when the vendored requirements.txt does not list its driver. The
 * runtime ships python-tds for SQL Server because pymssql is LGPL (see spec.md).
 */
export const DATABASE_DRIVERS: Record<DatabaseEngine, string | null> = {
  postgresql: "psycopg",
  mysql: "PyMySQL",
  sqlserver: "python-tds",
  oracle: "oracledb",
  sqlite: null,
}

/** Placeholder style of each driver's cursor.execute(), for the agent. */
const PARAMSTYLE: Record<DatabaseEngine, string> = {
  postgresql: "%s",
  mysql: "%s",
  sqlserver: "%s",
  oracle: ":1, :2 (or :name)",
  sqlite: "?",
}

const ALIAS = /^[a-z][a-z0-9_]{0,30}$/

/** .env key holding the connection URL of an alias. */
export function databaseUrlEnv(alias: string): string {
  return `${alias.toUpperCase()}_DB_URL`
}

/** Python statements (indented 2) that set `conn` from `url`. */
function connectCode(engine: DatabaseEngine): string {
  switch (engine) {
    case "postgresql":
      return `  import psycopg
  if not url.startswith(("postgresql://", "postgres://")):
    raise RuntimeError("database URL must start with postgresql://")
  conn = psycopg.connect(url)`
    case "mysql":
      return `  import pymysql
  u = urlsplit(url)
  if u.scheme != "mysql":
    raise RuntimeError("database URL must start with mysql://")
  conn = pymysql.connect(host=u.hostname, port=u.port or 3306, user=unquote(u.username or ""), password=unquote(u.password or ""), database=unquote(u.path.lstrip("/")) or None, charset="utf8mb4")`
    case "sqlserver":
      // WHY: python-tds sends everything, password included, in clear unless it
      // gets a CA file, so TLS is on unless the URL turns it off explicitly.
      return `  import certifi
  import pytds
  from urllib.parse import parse_qs
  u = urlsplit(url)
  if u.scheme != "sqlserver":
    raise RuntimeError("database URL must start with sqlserver://")
  encrypt = parse_qs(u.query).get("encrypt", ["true"])[-1].lower()
  if encrypt not in ("true", "false"):
    raise RuntimeError("encrypt in the database URL must be true or false")
  cafile = certifi.where() if encrypt == "true" else None
  conn = pytds.connect(dsn=u.hostname, port=u.port or 1433, user=unquote(u.username or ""), password=unquote(u.password or ""), database=unquote(u.path.lstrip("/")), cafile=cafile)`
    case "oracle":
      return `  import oracledb
  u = urlsplit(url)
  if u.scheme != "oracle":
    raise RuntimeError("database URL must start with oracle://")
  conn = oracledb.connect(user=unquote(u.username or ""), password=unquote(u.password or ""), dsn=f"{u.hostname}:{u.port or 1521}/{unquote(u.path.lstrip('/'))}")`
    case "sqlite":
      return `  import sqlite3
  if not url.startswith("sqlite://"):
    raise RuntimeError("database URL must start with sqlite://")
  path = url[len("sqlite://"):]
  conn = sqlite3.connect(path)`
  }
}

export default defineTool({
  name: "action_add_database",
  config: {
    description:
      "Add a connection to a remote (external) relational database to an endpoint's context, to read and import its data. Provides ctx.DB[alias] (a DB-API connection) and ctx.DB_ENGINE[alias]. engine is postgresql, mysql, sqlserver, oracle or sqlite. The connection URL must exist in .env as <ALIAS>_DB_URL (for example CRM_DB_URL=mysql://user:password@host:3306/crm); the value is never read or returned. Several aliases can be added to the same endpoint. For the app's own PostgreSQL use action_add_postgresql instead.",
    inputSchema: {
      endpoint: endpointArg,
      engine: z.enum(DATABASE_ENGINES).describe("Database engine: postgresql, mysql, sqlserver, oracle or sqlite"),
      alias: z
        .string()
        .trim()
        .describe("Short lowercase name of the database (letters, numbers, underscores; e.g. 'crm'). The URL is read from <ALIAS>_DB_URL in .env."),
    },
  },
  handler({ endpoint, engine, alias }) {
    let ep
    try {
      ep = parseEndpoint(endpoint)
    } catch (e) {
      return error(`Error: ${(e as Error).message}`)
    }
    const name = alias.trim()
    if (!ALIAS.test(name)) {
      return error(`Error: invalid alias '${name}'. Use lowercase letters, numbers and underscores, starting with a letter (e.g. 'crm').`)
    }
    if (!(DATABASE_ENGINES as readonly string[]).includes(engine)) {
      return error(`Error: unknown engine '${engine}'. Use one of: ${DATABASE_ENGINES.join(", ")}.`)
    }

    const driver = DATABASE_DRIVERS[engine]
    if (driver && !runtimeLibraries().includes(normalizeRequirement(driver))) {
      return error(
        `Error: the ${engine} driver '${driver}' is not shipped by the OpenServerless Python action runtime yet, so ${engine} databases cannot be used; no endpoint was changed. Supported now: ${DATABASE_ENGINES.filter((e) => {
          const d = DATABASE_DRIVERS[e]
          return !d || runtimeLibraries().includes(normalizeRequirement(d))
        }).join(", ")}. Tell the user the runtime must add '${driver}' first.`,
      )
    }

    const env = databaseUrlEnv(name)
    if (!hasEnvSecret(env)) {
      return error(
        `Error: ${env} is not configured in .env; no endpoint was changed. Ask the user to set ${env} to the ${engine} connection URL in the Trustant configuration.`,
      )
    }

    const injection = `
#--param ${env} "$${env}"
def init_db_${name}(args, ctx):
  from urllib.parse import urlsplit, unquote
  url = args.get("${env}") or os.getenv("${env}")
  if not url:
    raise RuntimeError("Required secret ${env} is not configured")
${connectCode(engine)}
  if not hasattr(ctx, "DB"):
    ctx.DB = {}
    ctx.DB_ENGINE = {}
  ctx.DB["${name}"] = conn
  ctx.DB_ENGINE["${name}"] = "${engine}"
builder.append(init_db_${name})`

    return status(
      injectConnector({
        endpoint: ep,
        label: `Database '${name}' (${engine})`,
        guard: `def init_db_${name}(`,
        injection,
        available:
          `  ctx.DB["${name}"] — DB-API connection to the ${engine} database (query placeholders: ${PARAMSTYLE[engine]})\n  ctx.DB_ENGINE["${name}"] — "${engine}"\n\nRead only: run SELECT queries, fetch with cursor.fetchmany() in batches, and never change the remote schema or data. Copy what you import into the app's PostgreSQL (JSONB) or Milvus.\n\nVerification contract:\n  Run a trivial query (SELECT 1${engine === "oracle" ? " FROM dual" : ""}) and list the tables; never return credentials or the URL.`,
      }),
    )
  },
})
