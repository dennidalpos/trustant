This file describes the api for launching.
Put the code in `launch.go` (the launch handlers) and its feature files in the
same package: `launch_steps.go` (steps shared with the MCP server),
`launch_runtime.go` (starting truacp and the devel watcher),
`launch_ops.go` (MCP servers from the ops config),
`launch_pi.go` (Pi runtime manifest), `launch_services.go` (service tooling
wrappers), `launch_process.go` (current app, lifecycle lock, process groups, ports),
`launch_workbench.go` (workbench folders and checkouts), `launch_watcher.go`
(devel watcher) and `launch_redeploy.go` (redeploy stream). The account of an app and the `ops` logins
are in `ops_session.go`, the `ops` commands in `ops_command.go`.

`<local.prefix>` is `/usr/bin` on Linux and `/opt/homebrew/bin/` on Mac for the
`rclone`, `psql`, and `redis-cli` wrappers. The Milvus implementation has a
separate invariant: the upstream `milvus_cli` entry point is installed
globally at `/usr/local/bin/milvus_cli`, while the Trustant-managed
auto-connect wrapper is a regular executable at `~/.local/bin/milvus_cli`.

# GET /api/launch/<name>

When invoking this api it should check the folder
<workspacedir>/workspace/<name> exists, if not return

```
{ "error": <error> }
```

## serialize the shared runtime lifecycle

Launch, `DELETE /api/launch`, and `/api/redeploy` share one lifecycle lock
because every application uses the same truacp port 4096, opsdevel port 5173,
`pgid`, and `current` files. A second browser tab or repeated Edit click must
wait for the in-flight operation instead of racing its deploy and port checks.

When Edit launches a different app, save the outgoing workbench before
teardown while holding the lifecycle lock. The save requires the default
branch, commits with the same generated-file exclusions as Commit, and
verifies that HEAD reached the local bare app repository. An already committed
but unpersisted HEAD is retried. The outgoing app is neither cleaned nor
redeployed by this save. An active TruACP turn, shell command, open Trustant
terminal, Git failure, or remaining changes after the save abort the switch
before teardown. A terminal or turn that is still shutting down when the switch
starts is waited for up to 10 seconds (`workbenchSwitchWait`) before the switch
is refused, because a terminal closed in the browser keeps its reservation
until the shell is stopped. Other processes that write directly to the
workbench should finish before switching.

`GET /api/active-app` returns `{"current": "<app>"}`. Every Edit tab polls it
every 5 seconds and on becoming visible; a tab whose app differs from `current`
(another tab launched a different app on the shared 4096/5173 ports) is covered
by a blocking notice with a link back to the app list, so it can no longer
drive the other app under its own labels.

An empty `current` means no app runs at all: the server restarted, another tab
stopped the app, the app was deleted, or the editor was opened from a bookmark
with the `NAME` cookie of an earlier launch. The tab checks once on load too
and covers the page with "No application is running: <app> is not open in the
workbench. Open it again from the app list." and the same link, instead of
leaving empty assistant and preview frames. Unlike the other-app notice it is
lifted as soon as `current` names this app again, because a relaunch of the
same app clears `current` until the new runtime is ready (#239).

After acquiring the lock, a duplicate launch of the same application returns
the existing 4096/5173 response without redeploying when all of the following
are true:

- `current` names the requested application;
- `pgid` identifies a live Trustant-owned process group;
- both truacp and opsdevel accept loopback connections.

Do not reuse a runtime based on a listening port alone. If any ownership or
health condition fails, perform the normal teardown/relaunch path so unrelated
or incomplete listeners are reclaimed.

Reuse skips the login of a full launch, so it first makes the global `ops`
session the app's development session again (`ensureDevelopmentLogin`, see
[18-shared.md](18-shared.md#whose-session-a-deploy-uses)). A failure does not
block Edit: it is appended to the response `warning`, and the next Commit or
Redeploy logs in again before deploying.

## terminate leftover processes

If a `<workbenchdir>/pgid` file exists, forcefully terminate the process
group pointed to by that file (same teardown as `DELETE /api/launch`), then
remove the `pgid` file.

The second line of the file is a boot marker (kernel boot id and start time of
PID 1). A file whose marker differs from the current one was written before the
machine, WSL distro or container restarted: its number may now belong to an
unrelated process, so the file is removed and treated as missing. A file
without a marker comes from an older version and is trusted.

If there is **no** `pgid` file but the truacp (4096) or opsdevel (5173) port
is still being listened on, an orphaned process from a previous launch is
holding the port — reclaim each busy port by killing whatever is listening on
it (looked up by port, e.g. via `lsof`), so the later "check ports" step does
not fail spuriously.

Either way, also remove a stale `<workbenchdir>/current` file (a `current`
without a matching running session is left over from a previous launch).

The "check ports" step below applies the same port reclaim as a last-resort
fallback before returning a "port not available" error.

`lsof` is a declared runtime dependency in both the development setup and the
production image; orphan recovery must not depend on it being accidentally
present in one base environment.

## clone to workbench

`<workbenchdir>` is exposed as the stable path used by Trustant and the agent,
normally `/home/trustant/workbench`. It is **ephemeral scratch space** and MUST
NOT survive a pod restart: it MUST NOT point into the persistent workspace
volume (`/home/trustant/workspace/workbench`), and the container entrypoint
guarantees an empty real directory on every start (see
[0-preflight.md](0-preflight.md)).

Uncommitted workbench changes are therefore **lost on restart**. Use **Commit**
or **Commit and go back** to save from Edit. A direct switch to a different
app saves the outgoing workbench before teardown. For Back and browser
navigation, see [3-app.md](3-app.md#back). The bare repositories under
`<workspacedir>/workspace/<name>` live on the persistent volume.

`node_modules/` does not survive either, so the first launch of an app after a
restart re-runs `npm install` and is correspondingly slower. `.agents/skills/`
is likewise regenerated (see [7-skills.md](7-skills.md)); the "non-empty
`.agents` skips setup" rule simply never fires on a fresh workbench.

The agent's recent-project paths keep working because the restore below
recreates `<workbenchdir>/<name>` under the same stable path before any launch,
and truacp is always started with an explicit `--dir`.

At server startup, after stale process cleanup, scan
`<workspacedir>/workspace/*` for valid local git repos. For each app whose
`<workbenchdir>/<name>` checkout is missing, clone the durable workspace repo
back into the workbench and regenerate `.env` files. Do not run `ops ide login`,
`ops ide deploy`, or start Vite/truacp during this restore; the full per-app
runtime setup still happens only when `/api/launch/<name>` is called.

If `<workbenchdir>/<name>` already exists, keep it (continue previous work) and skip to the login step. After a restart it never does, so this restore — not persistence — is how work reappears.

A cloned repo declares what it imports in `.env.dist`. Its defaults (`NAME=?value`) are
stored as development values when the workbench is prepared, before `.env` is written
([19-import.md](19-import.md#defaults)). Nothing else is seeded into the app config: an unresolved import belongs to `.env.dist`, and the env
editor holds only variables that have a value (see
[19-import.md](19-import.md)). Imports the pool can already resolve are written
into `.env` by the generation pass that follows.

## refresh shared variables

After the workbench exists and `.gitignore` is in place, but **before** the
missing-variable check below, refresh the shared pool (`refreshSharedPool`, see
[18-shared.md](18-shared.md)). It logs in as each app that declares a
`.env.shared`, resolves its pointers into `predefined_env`, and logs back in as
the launching app.

Order matters: a variable the refresh is about to satisfy must not block the
launch. Service credentials are regenerated on every `ops ide login`, so
resolving here — rather than only when the Share picker saves — is what stops a
consumer being handed a stale secret. Failure is non-fatal: the previous pool
values stand, and step 3's own login supersedes anything the refresh left behind.
When the login as an app this one imports from fails, `warning` in the launch
response says that its values may be old. If the pool has no value yet, the launch
stops at the next step, and `warning` there names the app that could not log in and
the variables it shares (`missingSharedWarning`).

## resolve every variable

**Every variable must end up with a value before the app starts.** After the
workbench exists and the `.env` files have been regenerated, but **before**
`ops ide login`, resolve the app's variables (`pendingImports`, see
[19-import.md](19-import.md)). One without a value cannot be supplied later — the
app would deploy and fail at runtime.

When anything is still pending, abort with a structured error and no side effects
on the runtime: nothing is created on the cluster, no process group is started.

```json
{
  "error": "Missing required environment variables",
  "missing_env": ["EXT_POSTGRESQLURL"],
  "imports": [
    {"name": "EXT_POSTGRESQLURL", "pattern": "*__POSTGRESDB",
     "matches": ["APPSUITE__POSTGRESDB", "BILLING__POSTGRESDB"], "pending": true},
    {"name": "AI_API_KEY", "value": "sk-…", "pending": false}
  ]
}
```

`warning` is there only when a login of the refresh above failed and left one of
these variables without a value. The popup shows it above the variables.

`imports` carries **every** variable, not only the pending ones, so the popup can
show the whole picture and let the user re-point a binding that already resolves.

HTTP 200 with an `error` field, matching how the rest of the launch handler
reports errors to the streaming client.

The gate applies to **development** values only. Production values are checked
at publish time, not launch.

### The user-visible flow is one step

Launching is a single action from the user's point of view. The missing-variable
check is an interruption inside it, not a second task the user has to start
again:

1. The user presses Launch.
2. The workbench is cloned, `.env` is generated, and the resolution runs.
3. If anything is pending, the launch modal is **replaced in place** by the
   resolution popup, which lists every variable: a wildcard import gets a
   pull-down of the shared variables it matches, one that matches nothing gets a
   free-text field. The user never leaves the page.
4. On Continue, the launch **resumes automatically** — the same launch, continuing
   from where it stopped. No second button, no navigation, no re-press.

The popup is rendered on [applist.html](../web/applist.html) itself
(`web/js/bind.js`, see [19-import.md](19-import.md)). It must not hand off to
another page and must not offer a separate "Launch" button to restart the flow.

Cancelling the popup abandons the launch. Nothing was started on the cluster,
so there is nothing to undo.

The same popup opens right after a clone or import whose variables are not all
resolved, so a new app can be completed before its first launch.

For pending development variables, the popup can fetch
`GET /api/imports/<app>?suggestions=1`. This returns only suggested values.
When Ollama is configured and its model list is reachable, the popup offers its
OpenAI-compatible URL for `AI_BASE_URL` and the installed models for
`AI_CHAT_MODEL`. A different URL leaves the model field available for manual
entry. These fields and `AI_API_KEY` accept a manual value even when a shared
reference is offered. The workspace provider key is never included in the
suggestions response. The publish popup continues to use the target host's
production pool.

Otherwise, clone the workspace into the workbench:

`git clone <workspacedir>/workspace/<name> <workbenchdir>/<name>`

Then set up the workbench:

- Generate `.env` and `.env.production` in `<workbenchdir>/<name>` from the merged config using `generateAppEnvFiles(<name>)`.
The `.env` contains `OPS_USER`, `OPS_PASSWORD`, `OPS_APIHOST` (fixed), global env defaults, and per-app development overrides. The `.env.production` contains per-app production values.
- These are Trustant-owned generated artifacts. Agents and MCP servers may
  not read, create, edit, import, synchronize, or regenerate them; only the
  user-facing Trustant configuration flow changes their source values.
- If `<workbenchdir>/<name>/package.json` exists, run `npm install` in `<workbenchdir>/<name>`

When the workbench already exists (reuse path), also regenerate the `.env` files
to keep them in sync with the current config. If a restored checkout has
`package.json` but no `node_modules`, run `npm install` during launch before the
app runtime starts.

The `package-lock.json` that `npm install` writes is committed later in the
launch, together with `AGENTS.md` — see "commit the launch-owned project files"
below. `node_modules/` itself stays ignored.

## agent project bookkeeping

None. There is no project-identity bookkeeping at launch: no project id
written into the workbench git dir and no agent database to prune.

The only path resolution that remains is `canonicalWorkbenchPath`, which
resolves `<workbenchdir>/<app>` through symlinks (the pod's
`/home/trustant/workbench` may point into the persistent workspace volume) so
truacp is always launched with the same absolute `--dir`.

## manage the .gitignore

Write the Trustant-managed `.gitignore` block and untrack anything an older
version committed, then commit both (see [13-gitignore.md](13-gitignore.md)).

This runs **before** the generators: `.mcp.json` and friends must already be
ignored by the time they are written, or they land as untracked files that a
later commit picks up and that revert's `git clean -fd` deletes.

## skills

Clone/refresh the app's bundled skills into `<workbenchdir>/<name>/.agents/skills/`
(see [7-skills.md](7-skills.md)). Track whether anything was added so it can be
reported in the launch response (`skills_added`). The step is shown inside the
launch progress bar as "Setting up agent skills..."; the UI shows no separate popup.

The `.claude` → `.agents` symlink is created **after** this step, never before:
skills setup is skipped when `.agents` already exists and is non-empty, so
creating the link first would permanently suppress it.

## ensure OpenWhisk user

Make sure the OpenWhisk/whisk user backing this app exists and its password is in
sync before logging in:

- Ask the cluster for the user (`ops util kubectl -- get wsku/<name> --ignore-not-found`,
  at most 30 seconds, `checkOpenServerlessUser` in [ops_session.go](../ops_session.go)). When it does
  not answer, create nothing and return an error that says so. When it answers that
  access is denied, or that the credentials of the kubeconfig are not valid
  (`clusterAccessDenied`), the error says that instead; the output of `kubectl` goes
  only to the log.
- If the user does **not** exist: recreate it using the password from the
  workbench `.env` (`OPS_PASSWORD`, generated above), falling back to the stored
  config password (`apps.<name>.password`) only if `.env` has none, via
  `ops admin adduser <name> <name>@n7s.co --all` with the password in `OPS_ADMIN_PASSWORD` (`addOpsUser`). If neither source
  has a password, return `{ "error": ... }` (cannot recreate). A session of the previous
  user is dropped, because the new one has other credentials. The password used is
  stored first when the config has a different one, because the command can fail after
  it created the user. The password is masked in what it prints.
- If the user **does** exist, read the live password with
  `ops util kubeget whiskuser/<name> .spec.password`; a failed read is an error too. When it
  differs from the stored one,
  adopt the live password: persist it to the workspace config
  (`apps.<name>.password`) and regenerate the `.env` files.

The MCP preparation runs the same step ([22-mcpserver.md](22-mcpserver.md)); choosing
another app meanwhile ends the question to the cluster, not a creation. A launch goes
on when the browser closes. Commit,
Revert, Redeploy, Undeploy and the other deploys of a launched app check the account in
their own way ([18-shared.md](18-shared.md#when-the-account-is-missing)).

## login

Change to `<workbenchdir>/<app>` folder, **delete `~/.ops/config.json`**
(`removeOpsConfig`) and execute `ops ide login`.

The delete is not optional. `ops ide login` merges into that single global file
rather than replacing it, so service blocks from a previous login for a
different app survive and are indistinguishable from this app's own — a wrong
service binding for MCP generation and shared-variable
resolution alike. A missing file is success. See [18-shared.md](18-shared.md).

If it terminates with 0 continue otherwise return error

A zero exit is not proof of a session: the login task skips its inner `ops -login`
failure and still exits 0, after which `ops ide deploy` stops with "please run
ops ide login first". `openOpsSession` therefore deletes `~/.wskprops`
(`WSK_CONFIG_FILE` when set) and `~/.ops/config.json` before the login and
requires non-empty `APIHOST` and `AUTH` in the first afterwards. If they are
missing `runOpsIDELogin` retries once, then returns an error naming the missing
session. The password of the app is masked in the output it returns and logs.

The check of the account also asks for its three ingresses, in the same question.
`adduser` creates them last, so a creation that failed in between leaves an account
without a web address: the launch, and every deploy, then runs
`ops admin ingress deploy U=<name>` (`checkWholeAccount`). A failure is only
logged, because the app works without them, and the next check tries again.

`ops admin adduser` only creates the `whiskuser` resource: the operator finishes
the user later, which right after a deploy can take minutes. While the login
output says `no user <name> found`, `runOpsIDELogin` repeats the login every 10
seconds for up to 5 minutes (exit status ignored, not counted as the retry
above), reporting at stage 3 that it is waiting for the account. If the user is
still missing the launch returns an error asking to open the app again in a few
minutes. The same wait applies when the login output says "Response not yet
ready": the controller answers 202 when the login action outlives its blocking
wait, which happens while the cluster starts action pods slowly right after a
deploy (see `fit_invoker_pool` in [run.md](run.md)). Stage 3 then reports that
it is waiting for Trustant Serverless, and a launch that still gets no answer
returns an error asking to open the app again in a few minutes. Other login
failures return immediately.

After `ops ide login` succeeds, regenerate the app `.env` before `ops ide clean`
and `ops ide deploy`. Login refreshes `~/.ops/config.json` with the current app
service bindings. Service credentials must stay out of the editable `.env`.
MongoDB is never used (issue #230): no `MONGODB_URI` is derived or passed.

## generate the per-app project assets

The generation must happen AFTER `ops ide login` (which refreshes
`~/.ops/config.json`, the source of the MCP servers) and BEFORE truacp is
started.

There is **no per-app agent config file**. `opencode.json` is not written. Pi's
model configuration is global under `~/.pi/agent/` and is produced only by the
configure flow (see [pi.md](pi.md)). Launch does not mutate or repair global Pi
state; users without `pi.default` must complete Configure before opening an app.
Both `applist.html` and the launch API enforce this guard so a stale/direct tab
is routed back to `configure.html?setup=1`.

The server preflight may restore those global JSON files from
`<WorkspaceDir>/.trustant/pi-agent-config/`, or reconstruct a missing initial
snapshot from an already-selected workspace configuration after a pod image
replacement. This happens before serving launch requests and does not make
launch a configuration writer.

What launch writes into `<workbenchdir>/<app>/` is:

- `.mcp.json` — the credential-free standard MCP discovery config
  (`mcpServers` map), built from `~/.ops/config.json` plus the always-present
  managed servers, plus `settings.namespaceProxyTools: false` for the adapter
  (see [pi.md](pi.md)). Pi reads it via the `pi-mcp-adapter` extension. It is
  **fully regenerated** on every launch, so a stale managed value (e.g. an old
  server name is never carried forward and hand-edits are
  discarded. Every entry uses `lifecycle: "eager"` so its initial connection is
  attempted when the Pi session starts;
- `AGENTS.md` — the Trustant-managed instruction block. The long assistant
  guidance is folded into the managed
  block. Existing app-local notes outside the markers are preserved: the
  block always comes first, and text found above it moves under "App-local
  notes", before the notes already there (upstream 6745ffba).
  `CLAUDE.md` is **not** generated: launch links it to `AGENTS.md`
  (see [13-gitignore.md](13-gitignore.md));
- `.openserverless-contract.md` — the short critical action/DB recovery
  contract.

After these files exist, launch writes the credential-free issue #57 runtime
manifest described in [trustant-pi-runtime.md](trustant-pi-runtime.md). Its
required server names come from the exact generated `.mcp.json`, its workspace
is the canonical active checkout, and its browser-visible `browserUrl` is
derived from the incoming `trustant.<domain>[:port]` request by replacing only
the `trustant` label with `vite`. It must not use `OPS_APIHOST`, `localhost`, or
an inferred deployment hostname for that browser-facing field. The separate
`developmentUrl` remains `http://localhost:5173`.
The same version-2 manifest declares the private host-owned
`ops ide devel` log under `~/.config/trustant/runtime/<app>/`. Launch creates
it with mode `0600` before managed Pi starts; app content cannot supply or
modify the path.
After the login, launch copies the app's services to `services.json` in the same
folder, mode `0600`, for the [data browsers](23-browsers.md).
It also declares the private mode-`0600`
`~/.config/trustant/runtime/<app>/mcp.json`. That file contains the complete
process configuration and is never written in the checkout. Credential-bearing
workbench entries use `trustant-mcp-launch <server>`; non-secret server names,
commands, and runtime paths remain inspectable. The launcher selects only the
manifest-matched workbench/server and injects private values directly into the
child process. `~/.local/bin/trustant-mcp-launch` is a `sh` shim that runs the
CommonJS `trustant-mcp-launch.cjs` installed beside it; the `.cjs` extension keeps
the launcher independent of any `"type": "module"` `package.json` in HOME or in
an ancestor directory.

Plus, once per Trustant user in `~/.local/bin`: `check_openserverless_actions.sh`,
`check_trustant_frontend.sh`, and `check_trustant_app.sh`, all executable and
not duplicated into every app repo. The generated app contract tells the agent to
run the OpenServerless checker with the current app path for source-contract
validation. During managed Edit it runs after canonical watcher evidence and
does not act as an archive/deploy gate.

There is no `lsp` configuration: pi has no language-server config surface, so
`typescript-language-server` and `pylsp` are no longer configured or supervised
by Trustant.

The OpenServerless action tools are not written as embedded plugin files; they
are provided by the `openserverless` MCP server wired into `.mcp.json` (see
below).

## commit the launch-owned project files

After the assets are written and `CLAUDE.md`/`.claude` are linked, commit the
launch output that is real repository content rather than ignored generated
state (see [13-gitignore.md](13-gitignore.md)):

- `package-lock.json`, produced by the earlier `npm install`;
- `AGENTS.md`, which must exist in `HEAD` so a revert restores a correct
  managed block instead of deleting the file.

Commit message `trustant: update project files`. Skip when neither file
differs from `HEAD`, so a relaunch adds no empty commit. Staging and commit are
both scoped to these two paths, leaving any work the user staged by hand for
their own Save. Best-effort and non-fatal, and it does **not** push.

Together with the managed `.gitignore`, this is what makes `git status` clean
in the workbench once a launch finishes.

## MCP servers

The private MCP config is emitted in the standard form below. The
credential-free `.mcp.json` uses the same names, but service entries containing
credentials replace their command with
`trustant-mcp-launch <server>` and omit secret arguments/environment. The
implementation may reuse
the established service-config builder internally and translate its entries at
the final write boundary. Launcher-only fields (`enabled`, `timeout`,
`type: "local"`/`"remote"`, command arrays, and `environment`) must never appear
in the written file.

```
{
  "mcpServers": {
    "<name>": { "type": "stdio", "command": "<cmd>", "args": [...], "env": { ... }, "lifecycle": "eager" },
    "<name>": { "type": "http",  "url": "<url>", "lifecycle": "eager" }
}
```

`args` and `env` are omitted when empty. `lifecycle: "eager"` is mandatory for
every generated server; unlike `keep-alive`, it starts the initial connection
without imposing permanent automatic reconnect behavior.

Read <config> values from ~/.ops/config.json and add the mcp servers and command line utils
as follows:

# always add the openserverless MCP server:

This server exposes the OpenServerless action tools (`action_new`, `action_invoke`,
`action_requirements`, and the `action_add_*` connectors) over MCP, replacing the
old embedded `tools/` plugins. It is installed globally in the image as
`openserverless-mcp` from the repository's vendored `mcp/` directory and is added
unconditionally, independent of `~/.ops/config.json`:

```
"openserverless": {
  "type": "stdio",
  "lifecycle": "eager",
  "command": "openserverless-mcp"
}
```

The entry deliberately has no writable persistent-secret-store environment.
Application env values remain owned by the Trustant configuration UI; the
agent reports a missing variable instead of synthesizing or synchronizing it.

The upstream Pi packages and extensions (`pi-mcp-adapter`, `pi-web-access`) are
pinned in [acp/pi.version](../acp/pi.version), one `<module>@<version>` npm
install spec per line. Setup rejects unpinned entries and verifies the Pi
runtime packages against [acp/pi.integrity](../acp/pi.integrity) before installing
them from npm. The ACP adapter comes from the vendored `acp/pi-acp/` fork. Guest
setup builds it from source, and the image installs the tarball built from that
same source.

The runtime image installs `openserverless-mcp` from the vendored local `mcp/` directory,
not from a direct `github:apache/openserverless-mcp` npm reference. The image
build stages that directory into the Docker build context and includes its Git
tree hash in the base-image hash, so changing the MCP sources forces the
base image to rebuild.

# always add the deterministic React MCP server:

This read-only server statically validates the current React/Vite workbench.
It resolves its root exclusively from the version-2 Trustant runtime manifest
and exposes `react_project_inspect`, `react_validate_routes`,
`react_validate_auth_flow`, and aggregate `react_validate`:

```
"react": {
  "type": "stdio",
  "lifecycle": "eager",
  "command": "trustant-react-mcp"
}
```

It is independent from Agentic React. After a frontend mutation, managed Pi
must run aggregate `react_validate` and resolve error findings.

# if the app uses Agentic React add the agentireact MCP server:

Check the app's Vite config — `<workbenchdir>/<app>/vite.config.*` (either
`vite.config.js` or `vite.config.ts`). Enable this server only when executable
config code both imports/references `@agentic-react/vite` and invokes the
plugin as `AgenticReact()`; comments, strings, the obsolete `AgentiReact()`
spelling, a wrong package, or only one of the two conditions are not an opt-in.
When enabled, the running app exposes an MCP endpoint over HTTP at
`http://localhost:5173/mcp` (the co-located `opsdevel` dev server on port
5173). This `localhost` is intentional runtime-local connectivity, not a
browser-visible or configured API host. Add an HTTP MCP server pointing at it:

```
"agentireact": {
  "type": "http",
  "lifecycle": "eager",
  "url": "http://localhost:5173/mcp"
}
```

If no supported Vite config exists or the complete import-plus-invocation
contract is absent, skip this server. Detection occurs when project assets are
regenerated at app launch; installing or removing the plugin during a live
session requires relaunching the app before `.mcp.json` changes.

# if config.s3.host is defined and not empty add:

```
"s3": {
  "type": "stdio",
  "lifecycle": "eager",
  "command": "mcp-s3",
  "env": {
    "S3_ENDPOINT": "http://<config.s3.host>:<config.s3.port>",
    "AWS_ACCESS_KEY_ID": "<config.s3.access.key>",
    "AWS_SECRET_ACCESS_KEY": "<config.s3.secret.key>",
    "S3_CONNECTION_NAME": "default",
    "S3_USE_PATH_STYLE": "true"
  }
}
```

`S3_CONNECTION_NAME=default` is mandatory. `txn2/mcp-s3` otherwise creates a
usable unnamed client but reports zero entries through `s3_list_connections`.
Every MCP process restart reconstructs this one named primary connection from
the private host configuration; no connection state is stored in the
workbench.

and create in ~/.local/bin/rclone the script:

```
#!/bin/bash
export PATH=<local.prefix>
export RCLONE_CONFIG_S3_TYPE=s3
export RCLONE_CONFIG_S3_PROVIDER=SeaweedFS
export RCLONE_CONFIG_S3_ACCESS_KEY_ID='<config.s3.access.key>'
export RCLONE_CONFIG_S3_SECRET_ACCESS_KEY='<config.s3.secret.key>'
export RCLONE_CONFIG_S3_ENDPOINT='http://<config.s3.host>:<config.s3.port>'
export RCLONE_CONFIG_S3_REGION=us-east-1
export RCLONE_CONFIG_WEB_TYPE=alias
export RCLONE_CONFIG_WEB_REMOTE=s3:<config.s3.bucket.static>
export RCLONE_CONFIG_DATA_TYPE=alias
export RCLONE_CONFIG_DATA_REMOTE=s3:<config.s3.bucket.data>
mkdir -p ~/.config/rclone && touch ~/.config/rclone/rclone.conf
exec rclone "$@"
```

# if config.postgres.database is defined and not empty add:

```
"postgres": {
  "type": "stdio",
  "lifecycle": "eager",
  "command": "postgres-mcp",
  "args": ["--access-mode=unrestricted"],
  "env": {
    "DATABASE_URI": "<config.postgres.url>"
  }
}
```

and create ~/.local/bin/psql with the body

```
#!/bin/bash
export PATH=<local.prefix>
exec psql "<config.postgres.url>" "$@"
```

# if config.redis is defined and not empty add:

```
"redis": {
  "type": "stdio",
  "lifecycle": "eager",
  "command": "trustant-redis-mcp",
  "args": [
    "--host", "<config.redis.service>",
    "--port", "<config.redis.port>",
    "--username", "<config.redis.prefix with last char removed>",
    "--password", "<config.redis.password>"
  ],
  "env": {
    "REDIS_USERNAME": "<config.redis.prefix with last char removed>",
    "REDIS_HOST": "<config.redis.service>",
    "REDIS_PORT": "<config.redis.port>",
    "REDIS_PWD": "<config.redis.password>",
    "TRUSTANT_REDIS_PREFIX": "<config.redis.prefix>"
  }
}
```

`trustant-redis-mcp` is a Trustant-owned stdio policy wrapper around the
pinned `redis-mcp-server`. It requires the private application prefix and
qualifies every reviewed key, scan pattern, pub/sub channel, and Redis Query
Engine index argument before forwarding the call. Already-qualified values are
preserved; unqualified or foreign-looking values are nested under the current
application prefix and therefore cannot address another workspace.

The wrapper is fail-closed for tool names not reviewed against
`redis-mcp-server==0.5.1`. It does not advertise or execute the global
`dbsize`, `info`, `client_list`, or `get_indexes` tools because their results
cannot be isolated per application. A rejected call returns an MCP
protocol-level tool failure. This boundary applies equally to Pi, Codex, and
Claude because all three consume the same private managed server definition.
The prefix remains outside generated app env files and model-visible config.

and create in ~/.local/bin/redis-cli like this:

```
#!/bin/bash
export PATH=<local.prefix>
export REDISCLI_AUTH='<config.redis.password>'
exec redis-cli -h '<config.redis.service>' --user '<config.redis.prefix with last char removed>' -p '<config.redis.port>' "$@"
```

The `action-add-redis` / `action_add_redis` connector injects `ctx.REDIS` and
`ctx.REDIS_PREFIX` into action wrappers. Generated app guidance and the checker
must require editable action modules to build every Redis key from
`ctx.REDIS_PREFIX` plus an app-local suffix. Naked Redis keys are invalid
because Nuvolaris Redis ACLs only allow the configured user prefix.
The checker must also fail an editable module that uses `ctx.REDIS` when the
generated wrapper lacks the Redis connector, directing complete authentication
surfaces to `auth_setup` and unrelated single endpoints to `action_add_redis`.

Generated authentication guidance uses Redis-backed opaque sessions. Every
login, registration, `me`/session, protected-resource, and logout action must
be created before one `auth-setup` / `auth_setup` call receives the complete
token, protected/session, and logout endpoint sets. That tool atomically adds
Redis wiring without reading or writing `.env`; `action-add-redis` /
`action_add_redis` remains the single-endpoint connector for unrelated Redis
use. Session tokens are cryptographically random and opaque; the
token-to-identity mapping lives in Redis with a bounded TTL, every key uses
`ctx.REDIS_PREFIX`, and logout deletes the mapping. JWT/application-secret
authentication is not the generated app contract.

# if config.milvus is defined and not empty add:

```
"milvus": {
  "type": "stdio",
  "lifecycle": "eager",
  "command": "mcp-server-milvus",
  "args": ["--milvus-token", "<config.milvus.token>", "--milvus-db", "<config.milvus.db.name>", "--milvus-uri", "http://<config.milvus.host>:<config.milvus.port>"],
  "env": {
    "MILVUS_URI": "http://<config.milvus.host>:<config.milvus.port>"
  }
},
```

and create `~/.local/bin/milvus_cli` as an atomically installed regular
executable rendering this template:

```
#!{{.PythonVenv}}
import sys
from pymilvus import MilvusClient

from milvus_cli.scripts.init_client_cli import get_milvus_cli_obj
from milvus_cli.scripts.milvus_client_cli import runCliPrompt

HOST = "{{.Host}}"
PORT = {{.Port}}
TOKEN = "{{.Token}}"
DB_NAME = "{{.DbName}}"

def auto_connect():
    """Connect to the configured host and database before the REPL starts."""
    uri = HOST if "://" in HOST else f"http://{HOST}:{PORT}"

    # Pass db_name at construction time: switching to a db *after* connecting
    # to `default` can trip PERMISSION_DENIED for db-scoped users.
    params = {"uri": uri}
    if TOKEN:
        params["token"] = TOKEN
    if DB_NAME:
        params["db_name"] = DB_NAME

    obj = get_milvus_cli_obj()
    conn = obj.connection
    try:
        conn.client = MilvusClient(**params)
    except Exception as e:
        print(f"Auto-connect failed: {e}", file=sys.stderr)
        return

    conn.uri = uri
    conn.connection_params = params
    conn._is_connected = True
    if DB_NAME:
        conn.set_current_database(DB_NAME)

    print(f"Connected to {uri}" + (f" (db: {DB_NAME})" if DB_NAME else ""))


if __name__ == "__main__":
    if sys.argv[0].endswith(".exe"):
        sys.argv[0] = sys.argv[0][:-4]
    if "--version" not in sys.argv:
        auto_connect()
    sys.exit(runCliPrompt())

```

with:

{{.PythonVenv}} = interpreter from the first line of the exact global entry
point `/usr/local/bin/milvus_cli`
{{.Host}} = <config.milvus.host>
{{.Port}} = <config.milvus.port>
{{.Token}} = <config.milvus.token>
{{.DbName}} = <config.milvus.db.name>

The generator must never search for `milvus_cli` through
`PATH`: `~/.local/bin` is first and would rediscover the wrapper itself. A
missing or unreadable `/usr/local/bin/milvus_cli` is a launch configuration
error. If `~/.local/bin/milvus_cli` is an existing symlink, replace the link
itself with an atomic rename; never follow it and overwrite the upstream
package-managed target. Wrapper-generation failures are returned by launch
without logging credentials.

# MongoDB is never generated

Trustant never uses MongoDB (ported from upstream trustant/trustant#230). Even
when `~/.ops/config.json` has a `mongodb` block or a top-level `MONGODB_URI`
(the platform still provisions it for `adduser --all`), launch generates **no**
`mongodb` MCP server and passes no `MONGODB_URI` to truacp, `ops ide deploy` or
`ops ide devel`, and neither the runtime image nor `setup.sh` installs
`mongodb-mcp-server` (`setup.sh` uninstalls it when an older setup left it).
Document data goes to PostgreSQL `JSONB`; Redis covers cache, sessions, queues
and simple key-value data. The action checker rejects `pymongo`, `MongoClient`,
`ctx.MONGODB*`, `MONGODB_URI`, `MONGO_*` and `MDB_*CONNECTION_STRING` in action
sources. `mongodb` remains in `credentialBearingMCPServer` and `MONGODB_URI` in
`isServiceRuntimeEnvKey` only so entries and values written by older builds are
still treated as credentials and never propagated. TruACP keeps refusing direct
`mongodb-mcp-server`/`mongosh` launches as defense in depth.

The Trustant runtime image wraps the external `mcp-s3` binary. The real binary
is kept as `/usr/local/bin/mcp-s3-real`, while `/usr/local/bin/mcp-s3` filters
known-invalid bucket-listing tools and normalizes `buckets: null` to `[]`.
The wrapper must relay partial stdio reads immediately: MCP initialization
messages are normally smaller than the relay buffer and must not wait for 8 KiB
or end-of-file before reaching the real server.
This prevents agent sessions from failing on S3 MCP schema validation while
keeping non-bucket-listing S3 diagnostics available.

The image also installs `/usr/local/bin/trustant-redis-mcp`, with the upstream
`redis-mcp-server==0.5.1` left as the private child executable. Repository-root
`setup.sh` installs the same checked-in wrapper under `~/.local/bin`, so the VM
and pod enforce an identical Redis namespace boundary.


## clean

Execute `ops ide clean` in `<workbenchdir>/<app>`.

If it terminates with 0 continue otherwise return error.

## deploy

Execute `ops ide deploy` in `<workbenchdir>/<app>`.

If it terminates with 0 continue otherwise return error.

It also exits with 0 when OpenServerless refuses a function (`❌` in its output).
Launch then continues, so that the app can be corrected, and `warning` in the
response names those functions with the reason, before the warning about
[shared values](#refresh-shared-variables) and the
[preview exposure warning](#preview-exposure-warning) if there are any.

This is the one initial launch-time deploy and occurs before `ops ide devel`
starts. Once launch starts the development watcher, assistants must not invoke
another `ops ide deploy`: the watcher owns live action packaging/deployment and
the managed Pi extension blocks a concurrent deploy command.

## check ports

Assume `truacp` port will be 4096 (this is where truacp listens; `pi-acp`
is its stdio child and does not bind a port).

Assume `opsdevel`  port will be 5173.

Check if ports for `truacp` and `opsdevel` are free,
otherwise return error.

## prepare the agent configuration and environment

Before starting truacp, write the per-app project assets into
`<workbenchdir>/<app>/` as described in "generate the per-app project assets"
above: `.mcp.json`, the managed `AGENTS.md`, and
`.openserverless-contract.md`, plus the three `~/.local/bin` checkers.

There is **no per-app agent config file** to write. Pi's model configuration is
global (`~/.pi/agent/models.json`, `settings.json`, `auth.json`) and is written
only by the configure flow. Launch must not change those files. Do not generate,
symlink, or copy any `opencode.json`.

`AGENTS.md` is the Trustant-managed app-local rules entrypoint (with the long
assistant guidance folded into its managed block). `CLAUDE.md` is a symlink to
it and `.claude` a symlink to `.agents`, so Pi, Codex, and Claude Code read the
same instructions and the same skills. If an app already has `AGENTS.md`,
Trustant updates only its managed block and preserves app-local notes below
it; text written above the block moves below it instead of being dropped. Codex
reads only the first 32768 bytes of these instructions by default, less than the
managed block, so the server, at its start and at launch, adds
`project_doc_max_bytes = 262144` at the top of `config.toml` in Codex's home
(`CODEX_HOME` or `~/.codex`) when the file does not set it (`codex.go`; ported
from upstream d36e1204 and 4b645e4e). The action tools come from the
`openserverless` MCP server, not from an embedded `tools/` folder.

`.mcp.json` is written in credential-free standard `mcpServers` form (see "MCP servers"
above) and contains `openserverless`, `react`, the optional
`agentireact`, and any of `s3`/`postgres`/`redis`/`milvus` whose config
block is present. Pi reads it via the `pi-mcp-adapter` extension. The complete
second file is host-private rather than agent-specific: TruACP translates it to
ACP `mcpServers` for Codex and Claude, while the Pi launcher consumes it without
adding values to model context. All listed servers are generated with eager
lifecycle so the session starts with their real connected/error state.

Before spawning TruACP, launch must also validate the installed issue #57
extension, initialize the private rotating watcher log, and atomically publish
the versioned host manifest. It then appends
`TRUSTANT_MANAGED_RUNTIME=1`, `TRUSTANT_RUNTIME_CONFIG`, and
`TRUSTANT_PI_EXTENSION_PATH` only to the TruACP process environment. Missing
or inconsistent inputs abort launch; these values must never enter generated
application env files or maps. Standalone TruACP does not receive this managed
contract.

Launch also sets `TRUACP_CLAUDE_PREFIX=$WORKSPACE_DIR/.trustant/agents/claude`.
Claude Code is proprietary and is **not** in the image or installed by
`setup.sh`; TruACP installs it there on demand, from npm, only after the user
accepts Anthropic's Commercial Terms (see `acp/SPEC.md` §10d). The prefix is on
the persistent workspace volume so the install survives a pod restart.

The same private process boundary carries
`NOTEBOOK_GITHUB_REPOSITORY`, `NOTEBOOK_GITHUB_REF`, and
`NOTEBOOK_GITHUB_TOKEN`. Repository/ref come from the global Trustant
configuration; the token comes from the mode-`0600` workspace secret written
by Configure. Launch removes inherited or application-supplied values for
these keys before appending the authoritative values, including an explicit
empty token when write access is not configured. None of them is written to an
application `.env`, `.env.production`, app config map, project asset, runtime
manifest, log, or model-visible context.

The companion `rclone`, `psql`, `redis-cli`, and `milvus_cli` wrappers and the
service MCP entries are generated from the same post-login `~/.ops/config.json`
object in one launch. For Redis in particular, the wrapper and MCP must use the
same `service` host and `port`; VM reachability is supplied by the one
namespace-wide `kubefwd` owned by repository-root `run.sh`. The production pod
uses native Kubernetes Service DNS and never starts that VM-only forwarder.

The checker must always reject ZIP files created inside action source
directories and accept generated sibling `.zip` files such as
`packages/v1/contacts.zip`. Outside managed live mode, missing sibling deploy
archives and action source files newer than their archive remain deploy-workflow
errors. With `TRUSTANT_MANAGED_RUNTIME=1`, it deliberately skips those two
archive-state checks because `trustant_runtime_status` and real HTTP behavior
are authoritative; Pi must never inspect or repair ZIP files manually.
It must not flag standard generated `__main__.py` PostgreSQL wiring as business
logic merely because the wrapper imports `psycopg`, reads `POSTGRES_URL`, and
assigns `ctx.POSTGRESQL`.
For setup/seed modules, bulk `INSERT INTO` logic should warn only when no
obvious idempotency guard exists. Explicit seed markers and
`SELECT COUNT(*) FROM ...` checks are accepted as low-noise guards.

The aggregate `check_trustant_app.sh` runs the OpenServerless checker plus
high-confidence frontend checks, including root-relative internal anchors used
with `HashRouter` and passwords placed in request URLs. With `HashRouter`, it
must also reject `Link`, `NavLink`, `Navigate`, or `navigate(...)` targets
beginning with `#/`; router APIs receive logical paths such as `/login` and add
the hash themselves.
It must reject hardcoded `user_id` values in frontend requests and
bearer-authenticated requests that also send a browser-controlled `user_id`;
protected actions derive identity from the validated token/session.
It must also reject a frontend that initializes authenticated state directly
from a cached localStorage user/profile without an observable backend
`me`/session validation. A full reload keeps an explicit loading state,
validates the token and its expiry, and clears cached identity on failure.

### Narrow secret-access guardrail

Launch installs no permission block and no session-enforcement plugin. The
checkers are advisory: they can catch implementation drift after the fact and
cannot block an ordinary code or deploy tool call.

Issue #57 installs a deterministic Pi execution-policy extension on top of the
upstream Pi packages. Launch supplies only the typed manifest and installed extension path;
the `TRUSTANT_PI_EXTENSION` placeholder remains forbidden. See
"Guardrails" in [pi.md](pi.md).

Launch `truacp` (see [the TruACP specification](../acp/SPEC.md) §10a) with the
variables from the workbench `.env` appended to the process environment. TruACP is the standalone
ACP server that serves its own React UI on `:4096`; it spawns `pi-acp` over
stdio, which spawns the `pi` binary. Trustant never execs the agent directly,
and there is no launch-time session bootstrap (truacp creates the ACP session, in
the `--dir` cwd, on the first prompt; SPEC §10e).

**One-shot bootstrap.** When `apps.<app>.bootstrap` is set in the workspace
`trustant.json` (today only `lovable-conversion`, written by a Lovable import:
[21-lovable.md](21-lovable.md)), TruACP is started with
`TRUSTANT_BOOTSTRAP_NOTEBOOK=1`, and the field is cleared when the launch has
succeeded, so a relaunch never re-runs it and a launch that fails later (for
example in the dev server) leaves it for the retry. TruACP then runs the workbench
`template.md` once (`POST /api/notebooks/bootstrap`, [notebook.md](notebook.md)).
This is not a session bootstrap: the session is still created by TruACP on
connect.

Managed notebook environment values are appended after the workbench
environment and are server-authoritative. TruACP exposes only the normalized
source and `hasToken`; the browser cannot override the managed repository/ref
or receive the token.

The Trustant `pi-acp` fork always owns `--mode rpc --no-themes`; a versioned,
typed ACP launch extension may add validated extension/skill/prompt/session
paths as discrete arguments, but never arbitrary argv or shell fragments. Pi's
other command-line switches cannot be injected through the browser request.

## start process group

Let <directory> be the canonical absolute path of `<workbenchdir>/<app>` after
resolving symlinks. Resolving is defensive only: in the pod
`/home/trustant/workbench` is a real directory, never a link into the
persistent volume. truacp is launched with `--dir <directory>`, so the agent's
cwd is this resolved path.

Execute truacp changing to this directory as

```
truacp --port 4096 --dir <directory>
```

with out and err in stdout and stderr.

Get its process group. (Killing this group tears down truacp **and** the
`pi-acp`/`pi` children it spawned.)

Ensure it does not terminate within .5 seconds
If it terminates, kill the whole process group, because what truacp had started
outlives it there, and return error

Write the process group and the boot marker in `<workbenchdir>/pgid`

Write the app name in `<workbenchdir>/current`

Execute `ops ide devel` in <directory> using the same process group as truacp.
Mirror stdout and stderr to the normal Trustant console and the private,
two-generation bounded watcher log declared by the manifest.

Check the command does not terminate within .5 seconds.

If it terminates, kill the whole process group and remove  `<workbenchdir>/pgid`, and return error

Wait that both the processes are up and running and ports are listening: up to
120 seconds per port (multiplied by `TRUSTANT_TIMEOUT_FACTOR`), so a slow computer
is not reported as failed while the dev server is still compiling.

From this point until the app runtime stops, `ops ide devel` is the sole live
deploy owner. Pi reads its redacted authoritative tail through
`trustant_runtime_status`, then runs the action checker once for
source-contract validation and verifies real HTTP routes. Managed live checker
mode ignores sibling ZIP existence/freshness, and the Pi extension blocks
direct shell inspection or polling of `packages/**/*.zip`, masked checker
pipelines, and a second checker call without a relevant source or
OpenServerless-wiring mutation. Pi does not run `ops ide deploy`, another
watcher, repeated checker calls, or infer state from archive paths.

truacp owns all session/cwd state internally, so there is no session POST and no
`X-Opencode-Directory` header. Browser-visible traffic reaches truacp through
the Trustant ingress/proxy path on port 8910: `truacp.<domain>` is a plain
reverse proxy to the pod-local truacp on `:4096` (the middleware no longer
rewrites session/project/directory URLs).

then return:

`{
  "left" : <truacp-port>,
  "right": <opsdevel-port>,
  "skills_added": <true if skills were freshly added this launch>
}`

The app UI iframe loads truacp at `truacp.<domain>/`; no base64-dir/session
URL is constructed anymore.

# DELETE /api/launch

Read the app name from `<workbenchdir>/current`.

Terminate forcefully the process group you started
and written in `<workbenchdir>/pgid`.
Delete the file `<workbenchdir>/pgid`.
Delete the file `<workbenchdir>/current`.

Do NOT remove the `<workbenchdir>/<name>` directory (it persists for reuse on next launch).

# GET /api/redeploy?name=<app>

This endpoint redeploys actions and restarts the `ops ide devel` process without restarting truacp. It streams progress via Server-Sent Events (SSE).

This Trustant-owned endpoint is the safe full-redeploy path because it stops
the watcher before running `ops ide deploy` and restarts it afterward. It is
not equivalent to a Pi shell call that races the active watcher.

The managed Pi extension exposes this same operation as
`trustant_runtime_redeploy`, using the co-located
`http://127.0.0.1:8910/api/redeploy` endpoint. The tool has no browser session:
it sends the internal credential (`X-Trustant-Internal`, from
`TRUSTANT_INTERNAL_TOKEN`) and does not follow redirects, which the server
accepts for a loopback `GET /api/redeploy` only
([authentication.md](authentication.md), "Internal redeploy credential"). A
redirect, `401` or `403` is a tool failure that asks for a relaunch. After one or more successful
OpenServerless `action_new` creations, Pi calls it once after the coherent
action/wiring/source batch and before watcher status, checker, HTTP, or browser
verification. The extension treats an SSE `error`, non-success HTTP response,
timeout, or missing `done` event as a tool failure and keeps redeploy required.
An idempotent `action_new` no-op does not trigger this requirement.

Response content type: `text/event-stream`

The launcher adds `TRUSTANT_INTERNAL_TOKEN=<token>` to the environment of
TruACP among the managed-runtime controls (see
[authentication.md](authentication.md)).

## Validate

- Check `name` query parameter is valid and workbench exists at `<workbenchdir>/<name>`
- Check that a pgid file exists (there must be a running session to redeploy)
- Under the lifecycle lock, confirm that `current` names the requested app
  and the recorded PGID identifies a live TruACP group leader in that app's
  canonical workbench. If ownership cannot be confirmed, send an SSE `error`
  before signaling the watcher or running any `ops` command.
- Check the account of the app and make the global `ops` session its development
  session ([18-shared.md](18-shared.md#when-the-account-is-missing)). If either fails,
  send `event: error` and return: the watcher and the preview were not stopped.

Stream: `event: status` / `data: Checking the application account...`

## Step 1: Terminate ops ide devel

Find and terminate only the `ops ide devel` child process (not the entire process group — truacp must keep running):

- List the running processes of the group with one `ps`, leaving out zombies
- Skip the group leader and match the remaining command lines for `ops ide devel`, its bun watcher (`ide/deploy/index.js`), `vite`, or `5173`; include every descendant of a match, such as a deploy in progress
- Check that each matched process still belongs to the recorded group before signaling it
- Send SIGTERM to the matched devel PIDs, then wait up to 5 seconds for them to exit
- If they don't exit, send SIGKILL to the matched PIDs
- List the group again, because the watcher can start a process in between; if one outlives SIGKILL, send `event: error` and return

Every operation that runs `ops` while an app is in Edit uses the same stop and start
([18-shared.md](18-shared.md#the-watcher-of-the-app-in-edit)).

Stream: `event: status` / `data: Terminating ops ide devel...`

## Step 2: Wait for port 5173 to be free

Poll until port 5173 is no longer listening (timeout: 30 seconds, multiplied by `TRUSTANT_TIMEOUT_FACTOR`). If it doesn't free up, send `event: error` and return.

Stream: `event: status` / `data: Waiting for port 5173 to be free...`

## Step 3: Deploy actions

Execute `ops ide deploy` in `<workbenchdir>/<name>`. If it fails, send `event: error` and return.

When it exits with 0 but OpenServerless refused a function, the steps below still
run, so the preview comes back; then the stream ends with `event: error`, which
names those functions with the reason, instead of `event: done`.

Stream: `event: status` / `data: Deploying actions (ops ide deploy)...`

## Step 4: Get action list

Execute `ops action list` in `<workbenchdir>/<name>` and capture the output.

Stream: `event: status` / `data: Getting action list...`

## Step 5: Start ops ide devel --fast

- Execute `ops ide devel --fast` in `<workbenchdir>/<name>`, joining the existing process group (same `pgid` as truacp)
- Redirect stdout/stderr to os.Stdout/os.Stderr
- Check the command does not terminate within 0.5 seconds; if it does, send `event: error` and return

Stream: `event: status` / `data: Starting dev server (ops ide devel --fast)...`

## Step 6: Wait for dev server to be ready

Send repeated HTTP HEAD requests to `http://127.0.0.1:5173/` every 500ms until the server responds (timeout: 120 seconds, multiplied by `TRUSTANT_TIMEOUT_FACTOR`). If it doesn't respond, send `event: error` and return.

Stream: `event: status` / `data: Waiting for dev server to be ready...`

## Preview exposure warning

The preview's bind address comes from the application's own Vite configuration.
After the dev server listens (and when a healthy runtime is reused), launch asks
`lsof` for the listeners of 5173 (`vite_exposure.go`); when one is not bound to
loopback the launch response carries `warning`. Best effort: without `lsof`
nothing is reported.

The application list does not show `warning` itself: it stores it with the app
name in `sessionStorage` (`trustant.launchWarning`) and opens the editor, which
reads it once and shows it as a dismissible banner above the panes, keeping its
line breaks. A launch without `warning` clears the key, and the editor ignores a
warning stored for another app. A native `alert()` held the navigation until it
was answered and blocked automated browsers.

The published starters (`trustable-ai/*`) ship `host: "0.0.0.0"`. When an app is
created from one, `POST /api/repo` rewrites that value (or `host: true`) in
`vite.config.ts`/`.js` to `process.env.TRUSTANT_VITE_HOST || "127.0.0.1"` and
commits it into the app repository (`starter_vite.go`). Other repositories and
Lovable imports are not touched by this step. Best effort: a failure is logged
and the warning above still applies.

## Done

Send the action list captured in step 4 as the data of the `done` event.

Stream: `event: done` / `data: <output of ops action list>`

## On error

At any step, if an error occurs:

Stream: `event: error` / `data: <error message>`

# POST /api/undeploy

Runs `ops ide undeploy` in `<workbenchdir>/<name>` to remove the application's
deployed actions and packages from OpenServerless. It removes what
`.ops/deployment.json` of the workbench lists: a full deploy writes it, and every
action deployed afterwards, by the watcher or one by one, is added to it. Triggered by the **Undeploy**
button on the application list (see [1-applist.md](1-applist.md)).

Request body: `{"name": "<app>"}`.

Behaviour:

- Validate `<name>` with the same app-name rules used by the other per-app endpoints;
  reject anything else with HTTP 400.
- Reject non-POST with HTTP 405.
- Require `<workbenchdir>/<name>` to exist. When it does not, return HTTP 400 with
  `{"error": "workbench not found - launch the app first"}`. The endpoint never clones
  the workspace — undeploy operates on an already-launched app.
- Acquire the shared runtime lifecycle lock for the duration of the command, so an
  undeploy cannot interleave with a launch, stop, or redeploy of the same runtime.
- Make the global `ops` session the app's development session
  ([18-shared.md](18-shared.md#whose-session-a-deploy-uses)). When the login fails, return
  HTTP 500 with the error and do not undeploy. There is no undeploy of production.
- When the app has no account on the cluster, nothing of it is deployed: create nothing
  and return HTTP 200 with a `message` that says so
  ([18-shared.md](18-shared.md#when-the-account-is-missing)).
- Execute `ops ide undeploy` in the workbench and capture combined output, then log the app
  open in Edit back in when it is a different one and restart its watcher
  ([18-shared.md](18-shared.md#the-watcher-of-the-app-in-edit)).
- On exit code 0 return HTTP 200 `{"message": "undeploy completed", "output": "<output>"}`.
- On failure return HTTP 500 `{"error": "ops ide undeploy failed: <err>", "output": "<output>"}`.

This endpoint is not part of the publishing gate; it does not call
`requireValidLicense`.

# POST /api/clean

Runs `ops ide clean` in `<workbenchdir>/<name>` to remove local build artifacts
(generated virtualenv directories if any exist, `node_modules`, `*.zip`) and stop the devel watcher. **Note:** Assistants must never create virtualenvs in the first place; Python dependencies come exclusively through the `action-requirements` tool. This endpoint is provided for cleanup purposes only. Triggered by the **Clean** entry in the Utils pulldown (see [3-app.md](3-app.md)).

It shares the request/response contract, validation, workbench precondition, and
lifecycle lock of `POST /api/undeploy`, and returns
`{"message": "clean completed", "output": "<output>"}` on success. It only touches local
files, so it does not log in.

It runs `ops ide clean` **only** — it does not deploy afterwards. `ops` terminates
just the process that deploys the actions and leaves its Vite running, so the
handler stops both first. The preview stays down until the user runs
`GET /api/redeploy`; that of another app open in Edit restarts. The `ops ide clean` invocations that are
internal steps of launch, revert, commit, and Git Pull > Deploy are unaffected.

## Launch Progress Streaming

`GET /api/launch/<name>` keeps its JSON response as the default contract. A
client that sends `Accept: text/event-stream` receives Server-Sent Events on
the same lifecycle request and under the same shared lifecycle lock:

- `progress` carries `{stage, total, message}`;
- `done` carries the unchanged successful launch JSON payload;
- `error` carries the unchanged error JSON payload, including
  `setup_required` when present.

The eight monotonic phases are workspace preparation, application-account
validation, OpenServerless login, clean, deploy, agent-tool preparation, coding
service startup, and service readiness. A full launch reports each of them when it
starts, so a failure follows the phase it belongs to. A healthy reusable runtime may report
the readiness phase immediately. Phase numbers identify lifecycle boundaries,
not elapsed-time estimates; the server must not manufacture timer-based
progress. Disconnecting the stream does not create a second lifecycle owner or
bypass the lifecycle lock. See issue #82.

The writer behind this stream lives in `internal/progress` and is shared with
publishing ([6-publish.md](6-publish.md)), which uses the same event names and
payload shapes with its own stage totals. Launch's contract is unchanged by
that sharing: it keeps `launchProgressTotal` = 8 and does not emit the `output`
events publishing adds.
