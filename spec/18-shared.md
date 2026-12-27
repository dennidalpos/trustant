# Shared service secrets

Implemented in [shared.go](../shared.go) and [web/js/shared.js](../web/js/shared.js);
the lookup in the pool is in [configure_appenv.go](../configure_appenv.go), the
logins are in [ops_session.go](../ops_session.go).

## Why

Every app gets its own OpenServerless user, and `ops ide login` writes that
user's service credentials — postgres, redis, s3, milvus, mongodb — into the
single global `~/.ops/config.json`. The credentials are **regenerated on every
login**, so an app that needs another app's database cannot simply be told the
value once: it goes stale.

This feature lets one app **publish** selected secrets under stable names, and
lets other apps consume them without ever logging in as the producer.

## The five steps

1. The user edits an app's `.env.shared` through the **Share** button on the app
   list — a picker over that app's `~/.ops/config.json`.
2. Saving resolves the pointers and stores the values in the workspace pool,
   `predefined_env`, surfaced on the Configure page as **Shared Variables**.
   The same happens when an app carrying a `.env.shared` is installed, and
   before every launch.
3. Other apps pick the values up from that pool automatically, for a name they
   already declare.
4. The env editor's **Add from shared** button adds a name from the pool.
5. Production values are kept **per apihost** and a publish that needs a value
   the target host does not have is **refused**.

## `.env.shared` — a template of pointers

At the root of the producing app's workbench, in `.env` syntax:

```
<app>__POSTGRES_URL=<.postgres.url>
<app>__S3_KEY=<.s3.access.key>
```

Both halves are placeholders, written with literal angle brackets.

**`<app>` is the literal string, not the app's name.** The producing app is
implied by the repo the file lives in, so the name is never hard-coded and the
file survives a rename, a fork, or an install under a different name. On
resolution it is replaced by the app name **uppercased**: `APPSUITE__POSTGRES_URL`.

**`<.postgres.url>` is a dot-path into `~/.ops/config.json`**, leading dot, in
angle brackets. A value never appears here: the file is committed, exactly like
`.env.dist`, so a real secret would be published. `sharedPathOf` **rejects** a
value not in `<.path>` form rather than using it — a bare value in this file is
a leaked secret, not a pointer.

The double underscore separates the two halves. It is doubled so the producing
app stays machine-recoverable by splitting a resolved name on the **first**
occurrence, even when the app name itself contains an underscore.

Only leaves are shareable. An object node is a group of secrets, not a value,
and stringifying one would put a JSON blob into an env var.

### The app prefix is mandatory

Every variable an app shares must be named `<APPNAME>__<NAME>` once expanded.

**Why it is an error and not a convention.** Resolved values land in one flat,
workspace-wide pool. Two apps that both share `postgres.url` would both want
`POSTGRES_URL`, and one would silently lose — leaving a consumer reading one
app's database credentials while believing they were the other's. The prefix
makes the collision impossible by construction, and makes the pool
self-documenting: `APPSUITE__POSTGRES_URL` names its producer.

Enforcement is at two points, and the refusal is **total** — a submission
containing even one unprefixed name writes nothing. A partial save is exactly
what would put the colliding entry into the pool.

1. The picker flags an offending row as the user types and refuses Save before
   the request leaves the browser.
2. `handleSharedSave` refuses with **400** and
   `Shared variable "X" must start with "APPSUITE__"`. This is the real gate.

A `.env.shared` written by hand can carry an unprefixed name without passing the
save handler. `refreshSharedFrom` **skips** those with a log line rather than
failing — the app must stay installable — but they never enter the pool.

## The pool

`predefined_env` holds two kinds of entry: values the user typed on the
Configure page, and values resolved from apps' `.env.shared`. Ownership is
recoverable from the name (`sharedProducerOf`: a name is app-produced exactly
when its prefix matches an app that exists), so **nothing records it** — there is
no ownership map to keep in sync.

**The pool stores real secrets.** `trustant.json` under `$WORKSPACE_DIR` is
workspace-local and never committed, and this is what lets a consumer read a
value without logging in as the producer. It also makes the pool a **cache, not
a source of record**: `.env.shared` is the durable declaration.

Two folding rules, both in `foldIntoSharedPool`:

- an **app-produced** name is overwritten on refresh — it belongs to its
  producer, and a refresh that could not update it would serve a stale
  credential forever;
- a **hand-typed** name is kept — the palette is the user's.

Values are never logged, only names.

### When the pool is refreshed

- when the Share picker saves (`refreshSharedForApp`);
- when an app is installed (`handlePostRepo`), so another app can consume its
  values without waiting for it to be launched;
- **before every launch** (`refreshSharedPool`, in `handleLaunchGet` before the
  missing-variable gate). Credentials are regenerated on every `ops ide login`,
  so a pool refreshed only on edit would hand a consumer a stale secret and the
  failure would look like an application bug.

One `ops ide login` per producing app, not per variable, then a re-login as the
launching app so its own bindings are what the rest of the launch sees.

Refresh is **never fatal** to a launch: an unresolvable pointer, a missing
service block or a failed login leaves the previous pool value in place and logs
the name of the variable or, for a login, of the app.

A login that leaves no session is a failed login, also when `ops ide login` exits
0 ([4-launch.md](4-launch.md#login)): `opsLoginForApp` checks it with
`openOpsSession`, without waiting or retrying, because a launch logs in as every
producing app in turn. Each caller reports it:

- the Share dialog shows the error (502 from `/api/shared/tree/<app>`), and a save
  answers with a `warning`: the declaration is kept, its values are not resolved;
- a launch, and the preparation of an app for the MCP server, go on with the
  previous values and carry a `warning` that they may be old, naming the producing
  app. Only when the launched app imports from that producer
  (`staleSharedWarning`): otherwise the log is enough. When the pool has no previous
  value, the launch stops at the variables popup, which shows which app could not log
  in and what it shares (`missingSharedWarning`); the MCP server puts the same sentence
  in the error of the preparation;
- the installation of an app only logs it.

The error carries the output of the login, with the app's password masked.

### Leaving the pool

Folding only inserts and overwrites, so refreshing can never make an entry go
away. Two paths remove one, and they are the only two.

**Deleting an application prunes what it shared.** `handleDeleteRepo` calls
`pruneSharedPool(wsCfg, name)`, which removes every entry whose prefix is that
app from `predefined_env`, and deletes `shared_production[<host>][<app>]` for
every host — in the same save that drops `apps.<name>`.

This is not housekeeping. Ownership is derived from the prefix matching an app
that **exists**, so an orphaned entry does not merely linger: it stops being
recognised as app-produced. It becomes editable on the Configure page, is never
refreshed again, counts permanently against `maxPredefinedEnvVars`, and is
**reclaimed as app-produced by any app later created with the same name** —
handing a brand-new application the deleted one's credentials.

Pruning matches on the prefix directly rather than through `sharedProducerOf`,
because at that moment the app may already be gone from `cfg.Apps`, which would
report "not app-produced" for exactly the keys being pruned. Consumers are
already covered: `resolveOneImport` re-pends a `${{NAME}}` reference whose target
has left the pool rather than falling back to a different producer, so those
apps ask at their next launch instead of silently binding elsewhere.

**One entry can be removed by name**, through `DELETE /api/predefined-env`,
whoever produced it. For an app-produced entry the removal is **not durable**:
the producer still declares it in `.env.shared`, so the next refresh brings it
back. The UI says so before removing one and points at the real fix, which is to
remove the declaration from the producer's `.env.shared`. The button exists for
the entries nothing else can clear — a producer that stopped exporting, or one
whose app is gone.

An emptied host map is dropped and an emptied pool set to nil, so the workspace
file stays small.

## Consuming

This is the **import** side, and it has its own document:
[19-import.md](19-import.md). This section covers only how a consumed value
reaches `.env`; the declaration format, wildcard matching and the launch popup
live there.

App B resolves nothing. It declares `APPSUITE__POSTGRES_URL` among its own
variables — through **Add from shared**, or because its `.env.dist` imports it —
and `generateAppEnvFiles` fills any declared variable whose value is **empty**
from the pool.

An import need not name the pool entry literally: `.env.dist` may bind a
variable to a **shape**, `EXT_POSTGRESQLURL=*__POSTGRESDB`, and the user picks
which producer feeds it. That indirection is what lets a consumer keep its own
vocabulary instead of adopting the producer's.

Two rules make this safe:

- **empty-only**: a value the user typed always wins;
- **declared-only**: the pool is never a source of new variables. An app that
  does not name a pool variable never sees it.

This narrows, rather than drops, the rule in
[2a-config.md](2a-config.md) that the palette is never an input to
`generateAppEnvFiles`. `pendingImports` consults the pool for the same reason: a
name the pool can satisfy is not missing, and the launch gate must not block on a
variable that is about to be filled. Ordering matters — the refresh runs before
the gate.

**Add from shared** imports a variable **whole** — the name and the value it has
in the pool, app-produced entries included. After the import the app's row holds
exactly what the original variable holds; an imported row that showed only a name
reads as unset, which is not what the user picked.

The empty-only fill above still applies to every other row: a variable the app
declares but never got a value for is filled from the pool at launch, so a name
added by hand or by an app's `.env.dist` keeps tracking its producer's current
credentials. An imported row carries a value, so it is a snapshot — re-import it
to pick up a rotated credential.

A name the app already declares with a non-empty value is still not overwritten,
and a readonly row is still skipped.

## Production: host → app → secrets

Service credentials on `api.nuvolaris.io` have nothing to do with those on
`openserverless.dev` — same variable name, different cluster, different secret.
A single production pool would hand an app the wrong cluster's credentials, so
production values are stored per host, and within a host per **producing app**,
in `shared_production`:

```json
"shared_production": {
  "api.nuvolaris.io":   { "appsuite": { "APPSUITE__POSTGRES_URL": "postgres://…" } },
  "openserverless.dev": { "appsuite": { "APPSUITE__POSTGRES_URL": "postgres://…" } }
}
```

Host keys are normalized by `sharedHostKey` — lowercased, scheme and trailing
slash stripped — so `https://api.nuvolaris.io/` and `api.nuvolaris.io` are one
pool. This is deliberately **not** license.go's `normalizeAPIHost`, which keeps
the scheme and rejects a schemeless host because a license names hosts exactly.

**Ownership is the map key**, not a name prefix. `pruneSharedPool(app)` deletes
`shared_production[*][app]`; `removeSharedPoolVar(name)` deletes the name under
every host and app. Variable names stay the expanded `APP__NAME`, so a
development reference (`${{APPSUITE__POSTGRES_URL}}`) and a production lookup
use the same key. `productionPool(cfg, host)` is what production imports match
against: its base is every `predefined_env` entry that is **not** app-shaped
(no `APP__` prefix — typed on Configure or from `.env.default`), since such a
value is not tied to a cluster; on top goes the host's `shared_production`
flattened across all apps, and a host value wins on a clash. An `APP__NAME`
entry never falls back to its development value, whether or not its producer
is installed: the same name on another cluster is a different secret.

**Filled by the producer's own publish only.** After
`ops ide login --mode=production`, `resolveProductionShared` resolves the
published app's own `.env.shared` against that cluster and **replaces** that
app's map for that host (`setProductionShared`): a secret the producer stopped
exporting disappears; an app with no `.env.shared` any more is removed from the
host. No other app is logged into: a production login is a real operation
against a real cluster, and sweeping every producer would log into clusters the
user never asked to touch. A value typed by hand for production lives in the
consumer's own `apps.<name>.production`, never in this store; a global
variable reaches production through `productionPool` instead.

The development pool (`predefined_env`) keeps its flat shape.

### The publish gate

Publishing resolves the app's imports against the target host — see
[19-import.md](19-import.md#production-publish). Any pending import stops the
publish at the `needs_config` point, before anything touches the cluster:

```json
{"needs_config": true, "host": "https://openserverless.dev",
 "pending_imports": [{"name": "EXT_URL", "pattern": "*__POSTGRESDB",
   "matches": [], "pending": true, "producer": "appsuite"}]}
```

The frontend opens the import popup in production mode for that host. Ways out:

- correct a mistyped host with **Change settings**, which opens the publish form
  again (see [6-publish.md](6-publish.md));
- choose a shared variable published to that host (pull-down);
- publish the producing app to that host first — `producer` names it when the
  development choice points at an app with nothing on this host;
- type the value by hand, recorded in `apps.<name>.production`. This is the
  escape hatch for a producer that lives on another installation, and it must
  exist or an app could become unpublishable through no fault of its own.

An app never blocks on a reference to its own exports: its own publish resolves
them in the same request.

**Unlike development, this gate blocks.** A launch with a missing value costs a
broken dev server; a publish with one deploys an app pointed at nothing.

## Two rules that must not be skipped

### Serialization

Resolving runs `ops ide login` for another app against the single global
`~/.ops/config.json`. Doing that while an app's launch is mid-flight would hand
that launch the wrong service bindings, so every entry point holds
`lockRuntimeLifecycle`. Remote publish holds it from reading the destination
settings through deploy. Launch, the `/api/shared` endpoints and the
`handlePostRepo` hook use the same lock when they log in to resolve bindings.

### The login starts from a clean file

`ops ide login` **merges** into `~/.ops/config.json` rather than replacing it, so
blocks written by a previous login for a different app survive and are
indistinguishable from this app's own.

This is not cosmetic. A path picked under a stale block resolves on the machine
that authored the `.env.shared` and resolves to **nothing** on a fresh
installation, where the only login that ran is that app's — a declaration that
works for its author and nobody else. The same file drives MCP generation and
shared-variable resolution, so a stale block is a wrong service binding.

`removeOpsConfig()` therefore runs before **every** `ops ide login` call site:

- `runOpsIDELogin` and `opsLoginForApp`
  ([ops_session.go](../ops_session.go)) and `deployProduction`
  ([publish.go](../publish.go)), all through `openOpsSession`

`opsLoginForApp` regenerates the workbench env files with the **full**
`generateAppEnvFiles`, shared values included. It runs when the Share dialog
opens and twice per launch (producer refresh, then the restore login) before the
import gate, so a pool-less variant there left `.env` and `.env.production`
stripped of every import whenever the launch stopped at the popup or the dialog
was opened — nothing on those paths regenerates afterwards.

A missing file is success. Cleaning only the share path would leave launch
repolluting the file for everything else that reads it.

**Consequence, stated plainly:** a failed login now leaves *no* config rather
than a stale one. That is the safer failure — nothing then reads a wrong
binding — but a failed restore leaves the file absent until the next login.

### Whose session a deploy uses

There is one `ops` session, and `ops ide deploy` and `ops ide undeploy` act on
whatever login ran last: production after a publish, another app after its
launch or after its Share dialog. `ensureDevelopmentLogin(app)`
([ops_session.go](../ops_session.go)) therefore runs, under the lifecycle lock, before
every development deploy or undeploy outside a full launch: Commit, revert,
Git Pull > Deploy, Redeploy, Undeploy, and when Edit reuses a running app. It
keeps a session whose `opsdev` user and host in `~/.ops/config.json` and whose
host in `~/.wskprops` already match, so editing does not log in again at every
Commit. Otherwise it logs in, rewriting the env files only when `.env` does not
carry the app's development login, because Vite restarts when they change.

`restoreCurrentDevelopmentLogin()` gives the session back to the app open in Edit
after a publish, after `/api/shared/tree` and `POST /api/shared/<app>`, after the
`handlePostRepo` hook, and after a card action on another app.

### When the account is missing

A cluster made again under a kept workspace has no accounts (`wsku`), while the
session of each app in the home still looks valid. The commands of the user therefore
ask the cluster for the account before they trust the session
(`openDeploySession` and `openUndeploySession` in [ops_session.go](../ops_session.go)),
with one `kubectl` call of at most 30 seconds:

| The account | Commit, Revert, Redeploy, Git Pull > Deploy, deploys of the MCP server | Undeploy, deletion of a function by the MCP server |
|---|---|---|
| exists | login as above, then the deploy | login as above, then the removal |
| exists, but the login does not find it | error: it is still being created, open the app again | error: it is still being created, try again in a few minutes |
| is missing, and its creation fails | error with the output of the command. If the account is there all the same, or the cluster does not say, also: open the app again | - |
| is missing | created again as at launch ([4-launch.md](4-launch.md#ensure-openwhisk-user)); error: it was missing and has been created, open the app again | success: there is nothing to remove. Nothing is created |
| cannot be asked for | error: the cluster did not answer, retry when it does. Nothing is created | the same |
| is refused by the cluster (no permission, expired credentials) | error: the cluster denied access, check the kubeconfig. Nothing is created | the same |

Cancelling a deploy or a deletion of the MCP server ends the question to the cluster,
and with it the operation. It does not stop what comes after: the creation of the
account, the login, the deploy. The commands of the web UI go on when the browser
closes, and `app_save` deploys what it already saved.

They answer at once instead of waiting for the operator, because they hold the
lifecycle lock. Creating the account drops the session of the previous one, which has
other credentials.

The new account also has new passwords for PostgreSQL, Redis, S3 and Milvus, which a
Redeploy does not write in `.mcp.json`, the command line tools and the saved services.
Only a full launch does, and it waits for the account and deploys the app. Opening an
app that still runs reuses its runtime, so the message says to leave the app with
**Back**, which stops it, and to click **Edit**. An agent calls `app_select`, which
prepares the app again unless it is open in Edit: the user must then leave it first.

After a Commit that the cluster did not answer the retry is **Utils > Redeploy**: the
changes are saved, so a second Commit has nothing to do. `ensureDevelopmentLogin`
itself, which also restores the session after another operation, never creates an
account.

### The watcher of the app in Edit

The `ops ide devel` watcher of the app open in Edit deploys every saved file with
that same session, including a file created while it runs (a new action, or the
first one of a new package; files outside a package and dotfiles beside the
actions are skipped), and `ops ide clean`, `deploy` and `undeploy` of any app
terminate it (they kill the process recorded in `~/.ops/tmp/deploy.pid`, if it is
the deployer: the file outlives a stop of the machine, and its number can then
belong to another process, [stop.sh](../oplugins/ide/deploy/stop.sh)).

It runs one deploy at a time for each action: the files saved within 300 ms of
the first one, such as those of a new action, go in one deploy, and a file saved
during a deploy is deployed after it. Different actions still go in parallel
([watch.js](../oplugins/ide/deploy/watch.js)).

The zip of a multi-file action is built again at every deploy, with its
`virtualenv` or `node_modules`
([build-zip.sh](../oplugins/ide/util/build-zip.sh)). The interpreter of the
virtualenv stays out: the runtime uses its own.

OpenWhisk refuses a zip over about 37 MB ("exec larger than allowed"): it gets it as
base64, at most 48 MiB. A call of an action takes at most 1 MiB, HTTP 413 above it.
Both were measured on 2026-12-22. The `apihost-proxy` of [start.sh](../start.sh)
sets no limit of its own (`client_max_body_size 0`): with the Nginx default of 1 MiB
it refused every zip over about 780 KB.

The operations that run `ops` while an app is in Edit take charge of the watcher
(`pausedWatcher` in [launch_watcher.go](../launch_watcher.go)), under the lifecycle lock:

| Operation | Watcher and preview of the app in Edit |
|---|---|
| Publish, of any app | stopped before the production login, restarted after the development one |
| Undeploy, Git Pull > Deploy, Share, creation with a `.env.shared`, or `app_save` and the deploys of the MCP server, of **another** app | stopped before that app's login, restarted after its own |
| Commit, Revert, Undeploy and Git Pull > Deploy of the app itself | the session stays the same: the preview runs until the deploy ends, then both restart |
| Clean of another app | stopped before, restarted at the end |
| Clean of the app itself | stopped before, stay down until Redeploy ([4-launch.md](4-launch.md#post-apiclean)) |
| Share of the app itself | untouched: its login keeps the session and terminates nothing |
| Saving development values of the app itself (`POST /api/appconfig/<name>`, or answers posted to `POST /api/imports/<name>`) | restarted with the full deploy |
| Saving the variables of another app, or only production values | untouched: the next start reads them |

The watcher receives the development variables of the app in its environment
when it starts (`opsIDECommand` in [ops_command.go](../ops_command.go)), and the
tasks then skip `.env`. A value saved while it runs therefore reaches the actions
only through a new watcher, while Vite already reloads `.env`. The full deploy
gives the actions already deployed the new value at once, not only the next file
saved (`redeployWithNewVariables` in [launch_watcher.go](../launch_watcher.go)). A failure leaves
the values saved and returns a `warning` with the advice to run
**Utils > Redeploy**, which the app configuration page and the import popups show.

If the watcher cannot be stopped before a login as another app, the operation
fails before that login. The restart uses `ops ide devel --fast`, which deploys
nothing. When an action source under `packages/` changed since the operation
started, it starts with the full deploy instead, so that edit is not lost. The change
is found by comparing the modification time and size of each source with those read at
the start, not with the clock, which can step back (seen under WSL). When the
watcher was stopped first, the minute before counts too, because stopping it can
interrupt a deploy. After Undeploy of the app itself it is always `--fast`, or the
deploy would put back what was removed.

The watcher never starts without the development login. Failing to log in or to
restart does not change the outcome of the operation: the reason is appended to its
`message`, `error` or `output`, with the advice to run **Utils > Redeploy** (Share and
creation only log it). Only Publish waits for the preview to answer.

## Endpoints

All validate the app name with `apprepo.NamePattern`.

| Route | Method | Purpose |
|---|---|---|
| `/api/shared/tree/<app>` | GET | Log in as the app, return `~/.ops/config.json` as a tree for the picker |
| `/api/shared/<app>` | GET | The app's declarations, in expanded form, so the picker can pre-check them |
| `/api/shared/<app>` | POST | `{"vars":[{"name","path"}]}` — validate, write `.env.shared`, commit it, resolve into the pool |
| `/api/shared` | GET | Every app-produced name with its producing app and path |

`POST` writes the **whole** declaration: a variable the user unchecked is
dropped. The picker therefore pre-loads the app's existing set, or saving one
new variable would silently discard the rest. **Save stays disabled until that
set has been read**, and after a failed read; the same holds for the Import tab
and `.env.dist`. An answer for an application that is no longer the one shown is
ignored.

`.env.shared` is committed by `commitSharedEnv`, mirroring `commitEnvDist`:
scoped pathspec so the user's other dirty files are untouched, no-op when
nothing is staged, never pushes. An Export saved empty removes the file: if the
repository tracked it, the deletion is committed; if it never did, there is
nothing to stage and no `git add` is run.

The starters' `.gitignore` has `.env.*`, so the managed block of
[13-gitignore.md](13-gitignore.md) adds `!.env.shared` back. An app not launched
since that entry was added still has the older block: the file is therefore
staged with `git add -f`, scoped to it.

A failed commit is not success. The file stays written and the pool is still
resolved, and the answer carries a `warning`, together with the resolution one
when both fail. It names the Git step only; Git's output goes to the server log.
Saving again retries. A workbench without `.git` has nothing to commit and is not
an error.

### The tree is not redacted

`opsConfigTree` returns values as they are, minus the `auth` block. The picker
exists precisely so the user can see and choose secrets, in a local file they
already own; the UI masks them on screen with a per-row reveal instead.

## Frontend

**Share** is on the app list, per app, right after **Env** — the pool it writes
into is workspace-wide, and the app.html modal is a glance at what the running
app got, not a second place to edit it. The dialog has **two tabs**: **Import**
(what this app takes from others, [19-import.md](19-import.md)) and **Export**
(what it publishes, this document). Each tab saves its own file, so an edit in
one is never an implicit commit of the other. One `SharedPicker` instance is mounted
and re-pointed by `openSharedPicker(name)` before opening, because the page
lists many apps.

The picker is a two-column modal: the config tree on the left (objects expand,
only leaves are selectable, values masked), the chosen variables on the right as
stacked rows — path above, editable name below.

**An Export save closes the dialog and reports on the app list**, in a
dismissible line above the Applications panel (`showPageNotice`): "<app>: N
variables shared, M resolved into Shared Variables." on success, the response's
`warning` (saved, but not committed or not resolved) in the warning colour. A
save that fails after the dialog has moved on to another app reports there too,
in the error colour, naming the app it was for. None of these is a native `alert()`: it held
the page until answered and blocked automated browsers.

**Add from shared**, with Production selected, lists only the pool of the app's
own production host (`prod_host` of `GET /api/appconfig/<app>`), grouped by
producing app. Without a production host, or without values on it, it says so
instead of offering another cluster's.

**The app.html Env modal is read-only** (`EnvTable` gains a table-level
`readOnly` option): every cell renders as text, no Actions button, and `add`,
`save` and `importEnvText` are inert. Editing belongs to the
app list's Env action.

**Configure** renames the palette card to **Shared Variables** and adds an
environment selector — Development, plus one entry per production host; a
production host lists its rows app by app, each marked "shared by <app>".
App-produced rows render read-only and masked, with a Show toggle; they still
emit hidden inputs, because the save path reads the DOM and a row without inputs
would be dropped from the set it posts. The production view never writes: it is
a different map, and posting its rows would replace the development palette.

**The rename is a label change on the wire.** The config key stays
`predefined_env` and the endpoint stays `/api/predefined-env`; renaming them
would break every existing installation's `trustant.json` for no user-visible
gain. `handlePostPredefinedEnv` carries app-produced keys over verbatim, so a
stale tab cannot drop or rewrite a derived value.
