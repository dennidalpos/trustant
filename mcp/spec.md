<!-- Modified by the Trustant project (see legal/VENDORED.md and TRUSTANT-CHANGES.md for the changes). -->
Implement the tools as separate tools in folder tools/

Rule: an action is stored folder `packages/<package>/<name>`, functions is a synonym for action.

Rule: assume the packages referenced by the tools are already available and preinstalled.

Rule: `action-add-secret`, `action-add-s3`, `action-add-redis`, `action-add-postgresql`, `action-add-milvus`, `action-add-tika`, `action-add-imap`, and `action-add-database` are idempotent — if the secret or service is already present in `__main__.py`, skip the injection silently and return a message saying it is already configured.

Rule: application authentication uses Redis-backed opaque sessions. It never
uses JWT, an application signing secret, or an MCP-generated environment value.

Implement the following tools in folder tools/ using this template:

```
import { tool } from "@opencode-ai/plugin"

export default tool({
  description: "<description>",
  args: {
    <arg>: tool.schema.<type>().describe("<arg description>"),
  },
  async execute(args) {
    <tool logic>
    return `<results>`
  },
})
```

Generate each tools as standalone scripts,  avoid separate helpers files, duplicate code if needed.

# tool action-new

This tool creates a new action — public (API endpoint) or private (typically for initializations).

## parameters

Receive an <endpoint> (`name` or `package/name`, defaults to `v1` package) and an optional <public> flag (defaults to `true`). Set `public: false` to create a private action (used for initialization tasks in the `init` package).

- ensure package and name only contain letters, numbers and '-' and start with a letter
- <module> is the name with '-' replaced with '_' (example: 'new-user' becomes 'new_user')
- refuse a new endpoint whose <module> is a Python keyword or a name the wrapper itself uses (`args`, `builder`, `ctx`, `e`, `fn`, `main`, `os`, `traceback`, `types`), because the generated `__main__.py` could not load it

## generation

- create a folder `packages/<package>/<name>`

- write a file `packages/<package>/<name>/__main__.py` with the content (where `<public>` is `true` or `false`):

```
#--kind python:default
#--web <public>
# Note: this timeout is 5 minutes - 10 minutes is max allowed
#--timeout 300000
import types, os, <module>

builder = []
## build-context ##

def main(args):
  try:
    ctx = types.SimpleNamespace()
    for fn in builder: fn(args, ctx)
    return { "body": <module>.main(args, ctx=ctx) }
  except Exception as e:
    import traceback
    traceback.print_exc()
    return {
      "body": {"error": str(e) },
      "statusCode": 500
    }
```

- write a file `packages/<package>/<name>/<module>.py` with the content:

```
def main(args, ctx=None):
  inp = args.get("input", "<module>")
  out = inp
  return out
```

## returns

The resulting `<package>/<name>`. Creation is idempotent: when a compatible
endpoint with `__main__.py` already exists, leave every file unchanged and
return a successful check/no-op result. An existing incomplete path or an
explicit `public` mismatch is a conflict and returns `isError: true`.

# tool action-invoke

This tool invokes an api action.

## parameters

Receive an <endpoint> (`package/action`) and a series of key=value pairs.

## executes

the command `ops invoke <endpoint> -p "<key1>" "<value1>" ... -p "<keyn>" "<valuen>"`

## returns

the json output of the command

# tool action-add-secret

## parameters

Receive an <endpoint> (`name` or `package/name`) and a <secret> name.

## generation

This tool adds a new secret <MY_SECRET> to an endpoint/action/function.

First checks the secret is available in `.env`. If it is absent, return an MCP
error with `isError: true` and do not modify the endpoint.

Trustant-managed runtime variables are not application secrets and must be
rejected even when they exist in `.env`: `OPS_USER`, `OPS_PASSWORD`,
`OPS_APIHOST`, `OPS_REPO`, and `OPS_SKILLS`. In particular, the tool must never
generate `#--param OPS_APIHOST "$OPS_APIHOST"`; `OPS_APIHOST` belongs to the
Trustant/`ops ide` orchestration process, not to action runtime context.

- adds in `__main__.py` after "## build-context ##":

```
#--param <MY_SECRET> "$<MY_SECRET>"
def init_<my_secret>(args, ctx):
  value = args.get("<MY_SECRET>") or os.getenv("<MY_SECRET>")
  if not value:
    raise RuntimeError("Required secret <MY_SECRET> is not configured")
  setattr(ctx, "<MY_SECRET>", value)
builder.append(init_<my_secret>)
```

## returns

Information on the updated context.

# tool secret-status

Receive a secret name and an optional endpoint list. Report only whether the
name exists in `.env` and whether each generated wrapper contains the matching
parameter binding. Never read or return the value.

Application `.env` and `.env.production` files are owned exclusively by the
Trustant user-facing configuration flow. This MCP may perform a value-free
presence check needed to validate a binding, but it must not expose a tool that
creates, edits, imports, synchronizes, regenerates, or automatically populates
either file. Missing variables are MCP errors and must be reported to the user
for configuration through Trustant.

# tool secret-bind

Receive a secret name and a non-empty endpoint list. Validate the secret and
every wrapper before writing anything, then add the same strict `ctx.<SECRET>`
binding to every endpoint. The operation is idempotent and must not leave only
some endpoints configured when validation fails.

# tool secret-unbind

Receive one bound parameter name and a non-empty endpoint list. Validate every
generated wrapper before changing anything, then atomically remove only the
exact binding block produced by the secret tools. Do not read or delete the
value from `.env`. The operation is idempotent and is the supported recovery
path for legacy invalid bindings of Trustant-managed variables such as
`OPS_APIHOST`. When a binding is removed, the tool must instruct the caller to
recreate every changed endpoint with `ops ide undeploy <endpoint>` followed by a
new deploy (`trustant_runtime_redeploy` in a Trustant workbench, where manual
deploys are blocked, `ops ide deploy <endpoint>` elsewhere), because updating an existing OpenWhisk action
without the parameter does not remove the previously deployed binding.
`ops ide clean` is insufficient because it removes only local build artifacts.

# tool auth-setup

Receive three non-empty endpoint lists:

- token endpoints that issue a session, such as login and registration;
- protected endpoints that validate the session, including `me`/session and
  every protected resource;
- logout endpoints that revoke the session.

Validate the complete endpoint set before changing any file, then atomically
apply the same Redis connector as `action-add-redis` to every unique endpoint.
If validation or writing fails, leave or restore every endpoint unchanged.
This tool must never read or write `.env` or `.env.production`.

The result instructs editable action modules to:

- verify password hashes with bcrypt;
- generate a cryptographically random opaque token;
- build a Redis key from `ctx.REDIS_PREFIX` without adding a duplicate
  separator, plus an app-local `session:<token>` suffix;
- store a token-to-identity mapping with a bounded TTL;
- derive identity and authorization only from that server-side record on every
  protected request;
- delete the record on logout;
- return only the opaque token to the browser.

JWT, application signing secrets, browser-supplied user identifiers, and direct
generated-wrapper edits are forbidden alternatives.

# MCP error semantics

Validation failures, missing files, failed child commands, and missing required
secrets return `isError: true`. Human-readable text beginning with `Error:` or
`Warning:` is not a substitute for MCP failure status.

Expected idempotent no-ops, including creating an endpoint that is already
present with compatible visibility, return normal successful results so MCP
clients render them as completed checks rather than failures.

# tool action-add-s3

## parameters

Receive an <endpoint> (`name` or `package/name`).

## generation

This tool adds S3 to the context of an endpoint/action/function, making available:
- `ctx.S3_CLIENT` — the S3 client
- `ctx.S3_DATA` — the S3 data bucket (private)
- `ctx.S3_WEB` — the S3 web bucket (public)
- `ctx.S3_PUBLIC` — the public URL to access S3

The generated credentials are scoped to the configured application buckets.
Action code must never call `ctx.S3_CLIENT.list_buckets()`. Bucket listing,
`head_bucket`, or object listing is not proof of read/write access. A service
read/write check must create a unique temporary key in `ctx.S3_DATA` with
`put_object`, read it with `get_object`, compare the returned body bytes, and
remove it with `delete_object` in a `finally` block. It may report read/write
success only after the comparison succeeds.

- adds in `__main__.py` after "## build-context ##":

```
#--param S3_HOST "$S3_HOST"
#--param S3_PORT "$S3_PORT"
#--param S3_ACCESS_KEY "$S3_ACCESS_KEY"
#--param S3_SECRET_KEY "$S3_SECRET_KEY"
#--param S3_BUCKET_DATA "$S3_BUCKET_DATA"
#--param S3_BUCKET_STATIC "$S3_BUCKET_STATIC"
#--param S3_PUBLIC "$OPSDEV_S3"
import boto3
from botocore.client import Config
def init_s3(args, ctx):
  host = args.get("S3_HOST", os.getenv("S3_HOST"))
  port = args.get("S3_PORT", os.getenv("S3_PORT"))
  url = f"http://{host}:{port}"
  key = args.get("S3_ACCESS_KEY", os.getenv("S3_ACCESS_KEY"))
  sec = args.get("S3_SECRET_KEY", os.getenv("S3_SECRET_KEY"))
  cfg = Config(signature_version='s3v4')
  ctx.S3_CLIENT = boto3.client('s3', region_name='us-east-1', endpoint_url=url, aws_access_key_id=key, aws_secret_access_key=sec, config=cfg)
  ctx.S3_DATA = args.get("S3_BUCKET_DATA", os.getenv("S3_BUCKET_DATA"))
  ctx.S3_WEB = args.get("S3_BUCKET_STATIC", os.getenv("S3_BUCKET_STATIC"))
  ctx.S3_PUBLIC = args.get("S3_PUBLIC", os.getenv("OPSDEV_S3"))
builder.append(init_s3)
```

## returns

Information on the updated context.

# tool action-add-redis

## parameters

Receive an <endpoint> (`name` or `package/name`).

## generation

This tool adds a Redis connection to an endpoint/action/function, making available:
- `ctx.REDIS` — the Redis client
- `ctx.REDIS_PREFIX` — the key prefix

- adds in `__main__.py` after "## build-context ##":

```
#--param REDIS_URL "$REDIS_URL"
#--param REDIS_PREFIX "$REDIS_PREFIX"
import redis
def init_redis(args, ctx):
  ctx.REDIS = redis.from_url(args.get("REDIS_URL", os.getenv("REDIS_URL")), decode_responses=True)
  ctx.REDIS_PREFIX = args.get("REDIS_PREFIX", os.getenv("REDIS_PREFIX"))
builder.append(init_redis)
```

The tool checks `redis` with `action-requirements`; the Python action runtime
ships it, so no endpoint `requirements.txt` is written. Repeated
calls are idempotent and upgrade an existing generated Redis connector to
`decode_responses=True` so action results contain JSON-safe strings rather than
raw bytes.

Authenticated application pages use Redis-backed opaque sessions. After every
login, registration, `me`/session, protected-resource, and logout endpoint
exists, the caller must use `auth-setup` once with the complete endpoint sets;
use `action-add-redis` directly only for unrelated single-endpoint Redis use.
Login or registration creates a cryptographically random opaque token and
stores only its token-to-identity mapping in Redis with a bounded TTL. Every
Redis key must be derived from `ctx.REDIS_PREFIX`; protected endpoints validate
the record and derive identity from it, and logout deletes it. JWT and
application signing secrets are not an alternative to this session contract.

## returns

Information on the updated context.

# tool action-add-postgresql

## parameters

Receive an <endpoint> (`name` or `package/name`).

## generation

This tool adds a PostgreSQL connection to an endpoint/action/function, making available:
- `ctx.POSTGRESQL` — the psycopg connection

- adds in `__main__.py` after "## build-context ##":

```
#--param POSTGRES_URL "$POSTGRES_URL"
import psycopg
def init_postgresql(args, ctx):
  dburl = args.get("POSTGRES_URL", os.getenv("POSTGRES_URL"))
  ctx.POSTGRESQL = psycopg.connect(dburl)
builder.append(init_postgresql)
```

## returns

Information on the updated context.

# tool action-add-milvus

## parameters

Receive an <endpoint> (`name` or `package/name`).

## generation

This tool adds a Milvus vector DB connection to an endpoint/action/function, making available:
- `ctx.MILVUS` — the MilvusClient instance

- adds in `__main__.py` after "## build-context ##":

```
#--param MILVUS_HOST "$MILVUS_HOST"
#--param MILVUS_PORT "$MILVUS_PORT"
#--param MILVUS_DB_NAME "$MILVUS_DB_NAME"
#--param MILVUS_TOKEN "$MILVUS_TOKEN"
from pymilvus import MilvusClient
def init_milvus(args, ctx):
  host = args.get('MILVUS_HOST', os.getenv('MILVUS_HOST'))
  port = args.get('MILVUS_PORT', os.getenv('MILVUS_PORT'))
  uri = f"http://{host}:{port}"
  token = args.get("MILVUS_TOKEN", os.getenv("MILVUS_TOKEN"))
  db_name = args.get("MILVUS_DB_NAME", os.getenv("MILVUS_DB_NAME"))
  ctx.MILVUS = MilvusClient(uri=uri, token=token, db_name=db_name)
builder.append(init_milvus)
```

## returns

Information on the updated context.

# tool action-add-tika

## parameters

Receive an <endpoint> (`name` or `package/name`).

## generation

This tool adds an Apache Tika text-extraction client to an endpoint/action/function, making available:
- `ctx.TIKA` — a client with `extract(data, content_type=None) -> str`, `metadata(data, content_type=None) -> dict`, `version() -> str`; `data` is the raw document bytes
- `ctx.TIKA_URL` — the Tika server URL

Tika is an internal truserverless service with no entry in the platform
config, so the URL defaults to `http://tika:9998` (the in-cluster service).
`TIKA_URL` in the app environment overrides it; an unset or non-URL value
falls back to the default. The client uses only `requests`, which the runtime
ships.

- adds in `__main__.py` after "## build-context ##" the `#--param TIKA_URL "$TIKA_URL"`
  line, a `TikaClient` class (PUT `/tika` for text, PUT `/meta` for metadata,
  GET `/version`) and `init_tika`, appended to `builder`.

## returns

Information on the updated context.

# tool action-add-imap

Added by the Trustant project (trustable-ai/truchat#2).

## parameters

Receive an <endpoint> (`name` or `package/name`).

## generation

First checks, without reading the values, that `IMAP_HOST`, `IMAP_USER` and
`IMAP_PASSWORD` exist in `.env`. If any is absent, return an MCP error naming
the missing keys and do not modify the endpoint. `IMAP_PORT` is optional and
defaults to 993.

The tool adds a read-only IMAP client built only on the Python standard
library (`imaplib` over SSL, `email`), making available:
- `ctx.IMAP` — a client with `folders() -> list[str]`,
  `status(folder="INBOX") -> {messages, uidnext, uidvalidity}`,
  `search(folder="INBOX", since_uid=0, limit=100) -> list[int]` (UIDs above
  `since_uid`, oldest first) and `fetch(folder, uid) -> dict` (`uid`, `folder`,
  `message_id`, `subject`, `from`, `to`, `cc`, `date`, `text`, `html`,
  `attachments` with `filename`, `content_type`, `size`, `data`, and `raw`).

Folders are always selected read-only; the client never deletes, moves or
flags messages. Each call opens and closes its own connection.

- adds in `__main__.py` after "## build-context ##" the `#--param` lines for
  `IMAP_HOST`, `IMAP_PORT`, `IMAP_USER` and `IMAP_PASSWORD`, the `ImapClient`
  class and `init_imap`, appended to `builder`.

## returns

Information on the updated context.

# tool action-add-database

Added by the Trustant project (trustable-ai/truchat#2).

## parameters

Receive an <endpoint> (`name` or `package/name`), an <engine> (`postgresql`,
`mysql`, `sqlserver`, `oracle` or `sqlite`) and an <alias> (lowercase letters,
numbers and underscores, starting with a letter, at most 31 characters).

## generation

This tool connects an action to an external relational database to read and
import its data. The app's own database stays `action-add-postgresql`.

1. The engine's Python driver must be shipped by the action runtime (the
   vendored `requirements.txt`, as for `action-requirements`): `psycopg` for
   postgresql, `PyMySQL` for mysql, `python-tds` for sqlserver, `oracledb` (thin
   mode, no Oracle client) for oracle; sqlite uses the standard library. If
   the driver is not shipped, return an MCP error that lists the engines
   supported now and do not modify the endpoint.
2. `<ALIAS>_DB_URL` must exist in `.env` (value-free presence check). If it is
   absent, return an MCP error and do not modify the endpoint. URL formats:
   `postgresql://user:password@host:5432/db`, `mysql://user:password@host:3306/db`,
   `sqlserver://user:password@host:1433/db`,
   `oracle://user:password@host:1521/service_name`, `sqlite:///path/file.db`.
   SQL Server connections use TLS and verify the server certificate against
   the `certifi` CA bundle, because `python-tds` otherwise sends the password
   without encryption. `?encrypt=false` at the end of the URL turns TLS off,
   for a server on a trusted network without a publicly trusted certificate.
3. Adds in `__main__.py` after "## build-context ##" the
   `#--param <ALIAS>_DB_URL "$<ALIAS>_DB_URL"` line and `init_db_<alias>`,
   appended to `builder`, which checks the URL scheme, connects and sets:
   - `ctx.DB["<alias>"]` — the DB-API connection
   - `ctx.DB_ENGINE["<alias>"]` — the engine name

Several aliases can be added to the same endpoint; the tool is idempotent per
alias.

## runtime drivers

The OpenServerless Python 3.12 runtime (`requirements.txt`, refreshed from
trustable-ai/openserverless-runtimes) ships `psycopg`, `PyMySQL`, `oracledb`
and `python-tds` (with `pyOpenSSL` for TLS), so all five engines are accepted.
`pymssql` is not used because it is LGPL. The last three drivers are in the
runtime since openserverless-runtimes#1 (2026-12-21, first image tag
`all_26l21r22-snapshot`): on a cluster with an older runtime image the tool
accepts the engine but the action fails when it imports the driver.

## returns

Information on the updated context.

# no MongoDB tool

Trustant never uses MongoDB (trustant issue #230). There is no
`action-add-mongodb` tool; document data goes to PostgreSQL `JSONB` via
`action-add-postgresql`, and Redis (`action-add-redis`) covers cache, sessions
and simple key-value data. `pymongo` is removed from the vendored runtime
`requirements.txt`, so `action-requirements` refuses it.

# tool action-requirements

## parameters

Receive an <endpoint> (`name` or `package/name`) and a <library> name.

## generation

The available libraries are the ones installed in the OpenServerless Python 3.12
action runtime, read at runtime from the verbatim copy of its
[requirements.txt](https://raw.githubusercontent.com/trustable-ai/openserverless-runtimes/refs/heads/0.9.0/runtime/python/v3.12/requirements.txt)
vendored at the package root as `requirements.txt`. Every pinned line counts
(direct and transitive), compared by PEP 503-normalized name.

- A library in that list: do nothing and report it as available.
- Any other library: return an error saying it is not available in the runtime
  and must be implemented in code with the standard library and the runtime
  libraries. New requirements are never allowed.

The tool never writes `packages/<package>/<name>/requirements.txt`. A missing
or empty vendored file is a hard error.
