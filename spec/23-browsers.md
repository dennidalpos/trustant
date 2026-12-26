# Data browsers

The user of an app looks at the data of its services, and changes it: PostgreSQL,
Redis, Milvus and the two S3 buckets. The design comes from upstream
`trustant/trustant` (#286, #312, #322), adapted to this fork.

One page, `mcpviews/workbench.html`, has two hosts:

```mermaid
flowchart LR
    P["mcpviews/workbench.html<br/>sandboxed frame"]
    P -- "view_call" --> M["/mcp<br/>agent with MCP Apps"]
    P -- "postMessage" --> V["web/js/viewhost.js<br/>Data panel of the workbench"]
    V --> B["POST /api/browse/call"]
    M --> F["viewCalls<br/>browse.go"]
    B --> F
    F --> S["services of the app"]
```

Implemented by `browse.go` (services, functions, routes), the clients of the
services in `internal/databrowse` (`postgres.go`, `redis.go`, `milvus.go`, `s3.go`)
and `web/js/viewhost.js`. The view of the MCP server is in
[22-mcpserver.md](22-mcpserver.md#the-workbench).

## Services of the app

`~/.ops/config.json` holds the services of whichever app logged in last. After the
login of a launch or of the MCP server, Trustant copies them to
`~/.config/trustant/runtime/<app>/services.json`, mode 0600, and the browsers read
only that. An app that was never launched has no browser until it is. Deleting the
app removes the file.

The credentials stay in the server: no answer has one, nor does an error of a
service or an address that does not parse.

## Routes of the web workbench

| Path | Method | What it does |
|---|---|---|
| `/api/browse/view` | `GET` | the page, with a policy that allows no network and an opaque origin |
| `/api/browse/call` | `POST {app, name, arguments}` | `{result}`, or `{error}` when the service refuses |

An unknown function answers 400, an unknown app 404. Only the data browsers and the
API tab are served: files, variables, deletion and Git Push have their own pages
in the web UI.

The [Data button](3-app.md#data) opens the page in a frame with
`sandbox="allow-scripts allow-forms allow-popups allow-downloads"`, never
`allow-same-origin`. `viewhost.js` answers that frame only, always for the app the
workbench was opened with, and opens only `http(s)` links.

## PostgreSQL

Tables and views with their estimated rows; rows in pages of 100, sorted by a
column; columns; one SQL statement at a time.

- Every statement runs in a transaction that is read-only and rolled back, unless
  the user ticks **Allow writes** and confirms. This guards against a slip; it does
  not limit what the app's database user can do.
- Limits: 15 seconds, 500 rows, 2 KB per value, 512 KB per answer. A read that
  passes them is cancelled in the database, a write is never.
- The driver is [pgx](https://github.com/jackc/pgx), only its `pgconn` package: one
  connection for each call, no pool. Login is SCRAM-SHA-256, MD5 or none; a server
  that wants the password in clear text is refused. `sslmode` works as in libpq:
  without it TLS is used when the server has it.
- The address of the app may only name the server, the login, the database and the
  `sslmode`, `channel_binding`, `connect_timeout` and `application_name` options:
  others, such as `servicefile`, can read files of the machine and are refused.
- `COPY` is refused: its data does not come as rows.

## Redis

Keys of the app by pattern, with type and expiry; values of every type in pages;
edit a string, create one, set the expiry, delete.

- Every key is under the app's prefix: the page sends it without, the server
  always adds it. A prefix without a final `:` or with `*?[]\` disables the
  browser. Only the commands in `browseRedisCommands` are sent.
- OpenServerless refuses `SCAN` to the user of an app. The list then comes from the
  administrator, whose password is read from the cluster at each call and never
  kept. That connection can only `SCAN`, and keys outside the prefix are dropped.
  Without it the list is empty with the reason, and a key opens by its name.
- An edit keeps the expiry and fails if the key is gone; a new key never replaces
  one.
- Limits: 256 KB per value, 512 KB per answer. A cut value says so and cannot be
  edited.

## Milvus

Collections with rows and state. The rows are the count Milvus reports, which
leaves out entities not yet flushed: a collection just filled can show 0 while
its entities are listed and found. Entities with a filter and chosen fields, at most
100 at a time; the schema; delete by filter, which cannot be empty. Vectors show
their first 8 numbers. Integers over 2^53, as the ids Milvus makes, are sent as text:
JavaScript would round them, and a filter with a rounded id hits nothing or another
entity.

## Web and data files

The bucket the app serves and its private one, by folder: preview of text and
images, download, upload, delete. The page names `web` or `data`, never a bucket.

- A file is read in pieces of 256 KB, because agents refuse results of megabytes.
- An upload has at most 5 MB. For larger files use the Terminal.
- SVG is shown as text.

## Tests

`browse_test.go` and the tests of `internal/databrowse` use servers that imitate the
services; `tests/mcp-workbench.spec.mjs` runs the page in both hosts.
