# MCP server

Trustant is also an MCP server: an agent on your computer (Claude Code, Claude
Desktop, Codex) lists, creates and edits Trustant apps, deploys their functions
saves them, shows the frontend and the data in the conversation and publishes,
without the web UI. The design and `cmd/trumcp` come from
upstream `trustant/trustant` (#266, #268, #273-#281, #286, #290-#296, #312, #320, #322),
adapted to this fork; see [Differences from upstream](#differences-from-upstream).

```mermaid
flowchart LR
    A["Agent<br/>(Claude, Codex)"] -- stdio --> T["trumcp<br/>on the same computer"]
    T -- "HTTP + bearer token" --> S["Trustant server<br/>/mcp on :8910"]
    S --> W["workbench of the<br/>current app"]
    S --> O["ops ide deploy"]
```

Implemented by `mcpserver.go` (token, endpoint, resources), `mcpinit.go`
(current app), `mcpapps.go`, `mcpfiles.go`, `mcpdeploy.go` (tools), `mcpapp.go`,
`mcppublish.go`, `mcpworkbench.go` and `mcpmanage.go` ([views](#views), with their
pages in `mcpviews/`), `browse*.go` ([23-browsers.md](23-browsers.md)), `mcpproxy.go`
([the app's own MCP servers](#the-apps-own-mcp-servers)) and
`launch_steps.go` and `ops_session.go` (the steps, the account and the login shared
with [4-launch.md](4-launch.md)). The
protocol is handled by the [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

## Endpoints

| Path | Method | Access |
|---|---|---|
| `/mcp` | MCP streamable HTTP | bearer token |
| `/api/v1/init` | `GET` state, `POST` prepare the current app | bearer token |
| `/api/v1/token` | `GET` fingerprint (8 hex digits of the SHA-256), never the token | open |
| `/api/v1/token` | `PUT {"token": "..."}` replace it | see below |

They are served on the `trustant` host only. Without a valid token the first two
answer 401. The token has 32 to 256 characters of `[A-Za-z0-9_-]` and is stored in
`$WORKSPACE_DIR/.trustant/mcp-token`, mode 0600. Without that file the server
makes a random one, so `/mcp` is never open. An edited file is read again without
a restart. A `PUT` closes every MCP session.

Who may `PUT`:

- **local login off** (the default): whoever reaches the server, as for every
  other API of this host. [Cross-site requests](authentication.md) are refused;
- **local login on**: who sends the current token as bearer, or a signed-in
  browser with its CSRF token. `trumcp` has no browser session, so the user copies
  its token once into the file above; `trumcp` prints both paths.

The token gives what the web UI gives: reading and changing every app, and
running code through its functions. It is not a sandbox.

## The current app

The tools work on one app at a time, the **current app**, stored as
`mcp.current_app` in the workspace `trustant.json`. It is the same for every
connected agent and separate from the app open in the web UI. `app_select` and
`app_create` set it. Without one (none chosen yet, or it was deleted) the other
tools say to call `apps_list`.

The first tool call prepares the app in the background: check out, skills,
account, development login, project files, `npm install` when `package.json` or
the lock file changed, and `ops ide deploy --packages`. No TruACP, Pi or Vite
starts. A call waits up to 45 seconds, then answers that the app is still
initializing and to try again. `app_status` shows the state: `idle`,
`initializing`, `ready` or `failed`. A failed preparation is repeated by the next
call. Calls that arrive together, or just as the preparation ends, share one
preparation. A ready app is prepared again on request: by `app_select`, by a
`POST` to `/api/v1/init` and when its variables are saved in the apps view.
Functions that do not deploy are a warning, so the agent can fix them. So are
[shared values](18-shared.md#when-the-pool-is-refreshed) that could not be
refreshed. A variable without a value ends the preparation: the error names it and,
when the app that shares it could not log in, that app.
When the app is open in the web UI its launch already did this work.

## Tools

| Tool | What it does |
|---|---|
| `apps_list` | apps of the workspace and which one is current; opens the apps view |
| `apps_catalog` | starters and template applications `app_create` can use |
| `app_select` | choose the current app; again, to install new npm dependencies |
| `app_create` | new app from a starter (default `trustable-ai/trureact`) or a template |
| `app_status` | preparation state, OpenServerless host, functions, [frontend](#the-app), the app's MCP servers, git status |
| `app_show` | build the frontend and show it in the conversation |
| `app_publish` | open the publish view |
| `app_workbench` | open the workbench view, on a `tab` if given |
| `publish_status` | outcome of the last operation of the publish view |
| `app_save` | Commit of the web UI: commit, push to the workspace repository, deploy everything |
| `files_list`, `files_read`, `files_search` | read the workbench |
| `files_write`, `files_delete` | change it; under `packages/` also deploy or undeploy |
| `action_list` | functions with URL, last deploy and changes since |
| `action_deploy` | deploy a function or a package |
| `action_invoke` | call a function at `<ops_host>/api/my/<pkg>/<name>` |

Resources: `trustant://instructions/openserverless`,
`trustant://instructions/contract`, `trustant://instructions/app-agents`,
`trustant://app/agents` (the app's `AGENTS.md`) and
`trustant://app/skills/{name}`. Prompt: `build_fullstack_app`.

The variables of an app, Git Push and deletion are in the [apps view](#the-apps),
for the user only. Connecting a GitHub account stays in the web UI.

### Files

- Paths are relative to the app and confined to its workbench, also through
  symlinks and against a symlink swapped in meanwhile.
- `.git`, `.env*`, `.mcp.json`, `node_modules`, `CLAUDE.md`, `.claude`,
  `.acp-data` and `.openserverless-contract.md` are read-only.
- `.env` and `.env.*` files, at any depth, `.git` and `.acp-data` cannot be read or
  searched; `.env.dist`, `.env.shared` and `.env.example` can.
- The managed blocks of `AGENTS.md` and `.gitignore`
  ([13-gitignore.md](13-gitignore.md)) survive every write.
- Limits: 5 MB per write, 1 MB per read (use `offset` and `limit`), 2000 entries,
  200 matches.

### Functions

A function is `packages/<pkg>/<name>.py|.js|.php|.go`, or the folder
`packages/<pkg>/<name>/` with `__main__.py`, `index.js`, `index.php` or `main.go`.

- Writing one runs `ops ide deploy packages/<pkg>/<name>`. When that fails the
  file stays written and the tool reports both. `ops` can refuse a function and
  still exit with 0: `❌` in its output is a failure.
- `deploy: false` writes without deploying.
- Deleting a function runs `ops action delete`, not `ops ide undeploy`, which
  would also empty the app's web bucket.
- Names that a shell would interpret are refused: `ops` pastes them in a script.
- `action_invoke` waits 60 seconds, returns at most 1 MB and follows no redirect.

`ops` has one global session, so these operations take the runtime lifecycle lock
and log in as the current app. If another app is open in the web UI, its preview
is paused and resumed. If the same app is open, its preview restarts after each
deploy. When the account of the app is missing on the cluster, a deploy creates it
again and asks for `app_select`, which waits for it, and a deletion finds nothing to remove
([18-shared.md](18-shared.md#when-the-account-is-missing)).

## Views

Four pages are [MCP Apps](https://modelcontextprotocol.io/extensions/apps)
(protocol 2026-01-26): resources `ui://trustant/app.html`, `publish.html`,
`workbench.html` and `apps.html`, type `text/html;profile=mcp-app`, which the agent
shows in a sandboxed frame. A page reaches Trustant only through tools marked
`visibility: ["app"]`. The agent hides those from the model, but one without MCP
Apps lists them like the others. In such an agent the user sees no page: the app
is in the web UI, and so is the rest.

| Tool, for the views only | What it does |
|---|---|
| `app_version`, `app_bundle` | version of the page, and the page in pieces of 64 KiB |
| `app_fetch` | a request of the page to `<ops_host>/api/my/...` |
| `publish_state`, `publish_progress` | what the publish view shows |
| `license_set`, `publish_provision`, `publish_run` | install the license, create the app on the license host, publish |
| `view_call` | a function of the workbench or apps view, on the app the view shows |
| `apps_progress` | the last operation of the apps view |

### The app

`app_show` runs the app's own Vite build with `mcpviews/vite.config.mjs`, which
only changes the output, into `node_modules/.trustant-mcpapp`. Script, stylesheet
and the files of `public/` the page names become one HTML page. It waits 45
seconds, then says that the build goes on. A build that fails is the error of the
tool, and the page before stays.

`app_status` tells two pages apart under `frontend`:

- `published` is the page the app serves. `app_save` deploys it, like Commit,
  Revert, Redeploy and opening the app in the web UI. `changed_since` says whether
  the sources changed after that deploy began. It is missing while `deployed` says
  that Trustant has not deployed the page since it started.
- `app_show` is the page of the view. A save does not build it: `stale` means that
  the next `app_show` will.

Sources are the files of the app without `packages/`, `node_modules`, the folder
the deploy builds into (`openserverless.upload` of `package.json`, by default
`web`, when `openserverless.deploy` is set), and the documents and dot files of the
root, except `.env*`.

`mcpviews/shim.js`, first in the page, makes it work in the frame:

- `fetch()` of the app's own addresses goes through `app_fetch`: only
  `/api/my/...`, any other path is a 404; 60 seconds, 8 MB, redirects only on the
  same host;
- links open through the agent, routes and forms never leave the frame;
- `localStorage` and `sessionStorage`, which the sandbox refuses, are kept in memory
  until the view is closed: an app that reads them while starting stayed blank;
- an app that fails while starting and draws nothing shows its error, until it draws;
- every 2 seconds it asks `app_version`, which builds again when the sources
  changed, and replaces the page. A host that loses an answer must not stop this:
  `app_version` is given up after 10 seconds and a later poll asks again, a piece
  of `app_bundle` after 15 seconds, at most three times. The other calls have no
  limit of the shim.

Limits: `XMLHttpRequest`, `WebSocket`, cookies and addresses of other sites
do not work there. A file of `public/` over 2 MB, or named by an address the code
composes, is missing: `app_show` lists what it left out for size.

### Publishing

The view does what [Publish](6-publish.md) does, through the same APIs: license
([14-license.md](14-license.md), only when it is required), production host, one
publish at a time. While one runs, `app_save` and the tools that deploy are
refused. An app that needs values of other apps is published from the web UI,
which asks where they come from.

License, token and password are typed in the page. No tool the model sees takes or
returns one: answers carry only named fields of the API's. The three tools that
act, and `view_call`, also want a key that is only in the page, so that a model in
an agent without MCP Apps does not act by itself. The key is not a barrier for a
program that has the token of `/mcp`, which can read the page.

### The workbench

Seven tabs on the current app: its functions (**API**), its files (**Code**) and
the five [data browsers](23-browsers.md). `app_workbench` tells the model only
which of them the app has. What the user sees stays between the page and Trustant:
the text of a `view_call` result, which an agent may show its model, never has the
data, and no answer has a credential of a service.

- **API** calls a function with method, path and query, headers and body, with the
  limits of `app_fetch`.
- **Code** has the limits of [Files](#files): the read-only files open but cannot be
  saved, and saving under `packages/` deploys the function. A function that does not
  deploy leaves the file saved and says why.

### The apps

`apps_list` opens it. The user chooses the current app, creates one and, for each:

| Action | What it does |
|---|---|
| Variables | the variables the app declares ([19-import.md](19-import.md)): take one from the shared pool or type a value. The view shows which are set and which are optional, never a value or a default |
| Git Push | commit the workbench without deploying, then push to an existing GitHub repository as the web UI does, with the account connected there or the SSH key of Trustant. No token is asked |
| Delete | what the web UI deletes ([2-repo.md](2-repo.md)), after a second button. For an app whose OpenServerless user has no recorded origin it asks whether to delete that too |

They run in the background, one at a time: the page asks `apps_progress`, and the
end is told to the agent in one line. An app that is being published is refused.

## The app's own MCP servers

The servers of the current app's `mcp.json` (its database, cache, vector store,
object storage, the scaffolding of functions and the check of the React code) run
beside Trustant, and `/mcp` offers their tools as `<server>__<tool>`.

- They start when the app is ready, and stop when it changes. One that fails or
  ends is started again by the first request after a minute; `app_status` says why.
- They read `mcp-runtime.json`, a manifest of their own, not that of the app open
  in the web UI.
- The server of the app's Vite (port 5173) is left out: here no Vite runs.
- The known tools are kept in `~/.config/trustant/runtime/mcp-tools.json`, so an
  agent that connects early sees them. Those the current app lacks are removed
  once it is ready.
- A function that `openserverless__` changes is deployed with `action_deploy`.

## trumcp

`cmd/trumcp` is the program the agent starts. It is a Go module of its own, so it
builds without the server, with the same SDK versions (checked by a test). It:

- mirrors the tools, resources and prompts of `/mcp` on stdin/stdout, and answers
  from its last known list when Trustant is stopped;
- creates the token, `token.mcp` in the support folder of Trustant
  (`%APPDATA%\Trustant`, `~/Library/Application Support/Trustant`,
  `~/.config/trustant`), mode 0600, and sends it when the fingerprint differs;
- finds the server at the address in `current.ip` of that folder, or `localhost`
  on Windows, on port 80 or `--port N`;
- reconnects by itself, and repeats a call only when it surely did not start.

| Option | Effect |
|---|---|
| `-c`, `-d`, `-x`, `--all` | register in Claude Code, Claude Desktop, Codex, or those installed |
| `-C`, `-D`, `-X`, `--clean` | remove |
| `-l` | show where it is registered |
| `--up` | wait for the server, check it, then register |

It is registered as `trustant-desktop`, only in an agent whose configuration file
exists, and never touches another entry.

A Claude Desktop started with its own `--user-data-dir`, as profile managers do,
reads the `claude_desktop_config.json` in that folder. The variable
`TRUSTANT_CLAUDE_DESKTOP_DIRS` names those folders, in addition to the default
installation; `trumcp` does not look for running instances.

- Entries are separated as in `PATH` (`;` on Windows, `:` elsewhere). Each is a
  data folder or a `claude_desktop_config.json` file, with wildcards, for example
  `C:\Users\me\AppData\Local\Profiles\*\claude-desktop`.
- Only files that exist are written; a file named twice is written once. An entry
  that names none, or a malformed pattern, is a warning when registering.
- `-d`, `-D`, `--all`, `--clean`, `--up` and `-l` work on every file. A file that
  fails is reported and left untouched, and the others are still written.
- Claude Desktop counts as installed when any of the files exists.

`trumcp` reads the variable from its environment: set it where `start.sh` or
`start.ps1` runs, and keep it set to remove the entries.

## Registration at start

`start.sh` and `start.ps1` build `trumcp` where the Go toolchain is
(`scripts/trumcp-build.sh`, into `dist/`) and install it as
`~/.local/bin/trumcp`. On Windows the agents are on the Windows side, so
`start.ps1` does it and not the `start.sh` in the distribution.

- **plain run**: registered once the server answers, removed when `run.sh` ends,
  also with Ctrl-C;
- `-m`: provision, register and finish; the registration stays;
- `-c`: remove it from every agent and delete `trumcp`;
- `-n`, `-v`: agents untouched;
- `TRUSTANT_SKIP_MCP=1`: a plain run leaves the agents untouched.

A failure is a warning: Trustant runs anyway. Agents read their configuration at
start, so restart them to see the server. If the terminal is closed or killed the
registration can stay: `-c` removes it, or the next plain run when it ends.

`scripts/mcptest.sh` opens the MCP Inspector on a running development server.

## Differences from upstream

- No `mcpapp` created by itself: the user chooses the app.
- `trumcp` does not prepare the app when an agent starts, the first tool call
  does; its registration does not depend on an app.
- Entries named `trustant` or `trumcp` in an agent are left alone.
- A function that does not deploy does not stop the preparation.
- The deploy state is kept in memory, not in the workbench.
- App and publishing are two views, not tabs of one workbench. The page is built
  under `node_modules`, so no `.gitignore` changes, and asks for its version
  instead of a subscription to the resource.
- The key of the publish view, and answers reduced to named fields.
- Git Push uses the credentials Trustant already has and asks for no personal token,
  so it neither creates the repository on GitHub nor lists those pushed before.
- One page has the workbench tabs, without frames in the frame; `view_call` is one
  tool instead of one for each function.

## Tests

`mcpserver_test.go`, `mcpviews_test.go`, `browse_test.go` and
`cmd/trumcp/trumcp_test.go`;
`scripts/check.sh` and `scripts/check.ps1` run both modules.
`tests/mcp-views.spec.mjs` and `tests/mcp-workbench.spec.mjs` run the pages in a
stand-in for an MCP Apps host (`tests/mcp-host.mjs`). There the view still
replaces its page after the host never answers one `app_version`.

Tried by hand in a Claude Desktop chat (19.56994.0, Windows, 2026-12-22):

- `app_show` opens the view and the app's calls to its own functions answer;
- a change made from the chat reached the sources, but the open view did not show
  it: it took another `app_show`. The shim then waited for `app_version` with no
  limit. It has one now, and the [live reload](#the-app) works (below); that the
  missing limit was the cause is likely, not proven;
- `app_publish` publishes to a second user of the same cluster with the licence
  check off, and reports a function OpenServerless refuses.

Tried by hand in a Claude Desktop chat (19.56994.1, Windows, 2026-12-23), each
step checked in the app's files and services:

- the open view of `app_show` shows a change made from the chat by itself;
- `app_workbench`: a file of Web files is downloaded, and one is uploaded to Web
  files and to Data files;
- the apps view creates an app, sets a variable and deletes an app with its user.

The bridge log of Claude Desktop had no line for any of these calls: do not take
it as proof that a chat did not reach Trustant.

Earlier the same day a chat was not offered `app_show`. Several Claude Desktop
instances were open and the log of one said `duplicate_device_id`; that this was
the cause is likely, not proven. Two instances were open in the later trial too,
and the views worked.

Tried by hand in the Claude desktop app (Windows, 2026-12-26), checked in the
server log, in the app's repository and on GitHub:

- **Git Push** of the apps view commits the unsaved files and pushes them to an
  existing private repository.

Not verified yet: the licence step, "Create App on <host>" and a publish to a
separate production host.
