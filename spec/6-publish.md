This file describes the publish APIs.
Put the code in the file `publish.go`

# Publishing authorization

Authorization is an offline, Ed25519-signed **license**, fully specified in [14-license.md](14-license.md). The `api_key` is no longer involved: it keeps its inference and credits role only. The frontend does not gate these calls; every check below runs server-side, before any work is done.

Two gates, both answering **HTTP 402**:

1. `requireValidLicense` runs at the top of `/api/publish/remote` and `/api/publish/provision`. It verifies the stored license's signature and expiry; the license's `hosts` list is not consulted. On failure: `{"error": "License required: <reason>"}`. **Git push (`/api/publish/push`, `/api/publish/force-push`) is not license-gated.**

2. `requireLicensedHost` checks the resolved production `OPS_APIHOST` in `/api/publish/remote` before `ops ide login --mode=production`. In `/api/publish/provision`, it checks the configured license host before the provisioning call. It matches the scheme, host, and port against the license's `hosts` list, with no wildcard matching. On mismatch, it returns `{"error": "Host not licensed: <apihost> is not covered by your license"}`.

The local apihosts (`miniops.me`, `localhost`, `127.0.0.1`, `::1`) skip the **host** gate only; a valid license is still required to publish to them.

There is no `needs_config` fallback for an authorization failure — the user must install a valid license, which the frontend offers through the license modal. The legacy `publishing` flag in the workspace config is removed.

Escape closes the license modal and returns keyboard focus to the control that opened the publish flow.

Git-push authentication itself is unchanged: it comes from the managed personal GitHub account when connected, with the existing SSH key as fallback. When the push popup opens because no production repository is configured and no account is connected, it offers the shared GitHub connect form inline ([github.md](github.md)) so the user authenticates without leaving the flow; the SSH key stays behind a collapsed disclosure. This is presentation only — it changes no authorization gate.

# Progress streaming

All three publish endpoints stream their progress as server-sent events, using
the same wire format and the same shared writer as launch
([4-launch.md](4-launch.md)). The writer lives in `internal/progress`; `total` is
supplied per endpoint rather than fixed.

Streaming is negotiated by the `Accept` header:

- `Accept: text/event-stream` — the response is `text/event-stream` and the
  events below are emitted. The HTTP status is always 200, because the response
  is committed before the outcome is known; the real outcome travels in the
  terminal event.
- anything else — the plain JSON behaviour described per endpoint below, status
  codes included, and no events. The frontend's `needs_config` probe relies on
  this, and a client that cannot stream keeps working unchanged.

Events:

- `event: progress` — `{"stage": N, "total": T, "message": "..."}`
- `event: output` — `{"line": "..."}`, one event per complete line of command
  output, emitted as the command produces it. Partial lines are held until
  their newline arrives, so a line is never split across two events.
- `event: done` / `event: error` — the terminal JSON body, byte-for-byte what
  the non-streaming path would have returned. `error` is chosen exactly when
  the payload carries an `error` key, which preserves the
  `License required:` / `Host not licensed:` prefixes the frontend keys its
  license modal on.

Long-running subprocesses (`ops ide login`, `ops ide deploy`, `npm install`,
`git`) write into a tee that both emits `output` events and accumulates the
text used for the terminal payload's `output` field. They must not use
`CombinedOutput()`, which buffers to the end and is why publishing used to show
nothing until it finished.

**Ordering: decode the request body before upgrading to SSE.** The upgrade
flushes the response headers, and Go's HTTP server stops serving an unread
request body once the response is committed — so a `json.Decode(r.Body)` placed
after the upgrade fails with EOF and every publish reports `Invalid JSON`,
whatever was actually sent. Launch does not hit this because it is a `GET` with
no body. The `Invalid JSON` failure therefore predates the upgrade and is
reported as a plain HTTP 400, not as an SSE event.

**Redaction.** `OPS_PASSWORD` is user-supplied and must never reach the stream.
The production password — whether it arrives with the request or is already
stored in the config — is registered with the writer and replaced with `********`
in every `progress` message, every `output` line, and the terminal payload's
`output` field.

Stages for `/api/publish/push` and `/api/publish/force-push` (total 3):

1. Checking license and repository configuration
2. Configuring production remote
3. Pushing to GitHub

Stages for `/api/publish/remote` (total 6):

1. Checking license and production configuration
2. Preparing workbench
3. Installing dependencies — reported as skipped when there is no
   `package.json` or the workbench already exists
4. Generating environment files
5. Connecting to Trustant Serverless
6. Deploying application

# POST /api/publish/push

Push code to a production GitHub repository.

Request:
`{
  "name": "<app>",
  "repo": "<org/repo>"
}`

Where `repo` is optional (only sent when user provides it from the popup).

1. Validate `name` with the standard name pattern
2. If `repo` is provided, validate it (org/repo format) and save to `apps.<name>.production.OPS_REPO` in workspace config
3. Read `OPS_REPO` from production config. If empty, return `{"needs_config": true}`
4. Check workspace bare repo exists at `<WorkspaceDir>/workspace/<name>`. If not, return error.
5. In the workspace bare repo directory:
   - `git remote remove production` (ignore errors, may not exist)
   - resolve its symbolic default branch and reject an invalid/missing branch;
   - when the managed GitHub account is authenticated, validate `OPS_REPO` and
     add `production` with the sanitized HTTPS clone URL;
   - otherwise add `production` as `git@github.com:<OPS_REPO>.git`;
   - run `git push production <default-branch>` with the isolated managed Git
     environment. SSH fallback also adds
     `GIT_SSH_COMMAND=ssh -i ~/.ssh/id_ed25519 -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=~/.ssh/known_hosts_trustant -o ConnectTimeout=30 -o ServerAliveInterval=30 -o ServerAliveCountMax=4` (built by `gitSSHCommand`; a changed host key is refused).
6. Return `{"output": "..."}` on success, or `{"error": "...", "output": "..."}` on failure

The same transport and default-branch rules apply to
`/api/publish/force-push`. Neither endpoint returns tokens, credential-helper
configuration, or raw `gh` output.

# POST /api/publish/remote

Deploy to a production OpenServerless environment.

Request:
`{
  "name": "<app>",
  "apihost": "<value>",
  "user": "<value>",
  "password": "<value>"
}`

Where `apihost`, `user`, `password` are optional (only sent when user provides them).

After validating the application name, remote publish holds the runtime
lifecycle lock from reading the workspace configuration through deploy. This
serializes it with other remote publishes, launches and shared-variable logins
in the Trustant process. Returning on an error releases the lock.

1. Validate `name` with the standard name pattern
2. If config fields are provided, save them to `apps.<name>.production` as `OPS_APIHOST`, `OPS_USER`, `OPS_PASSWORD`
3. Read all 3 from production config. If any are empty, return `{"needs_config": true}`
3a. Resolve the app's imports for the target host (`pendingProductionImports`,
   see [19-import.md](19-import.md#production-publish)): every `.env.dist`
   binding and development `${{ref}}`, against that host's `shared_production`
   pool. Anything pending blocks the publish before anything touches the
   cluster (and before the licensed-host gate):
   `{"needs_config": true, "pending_imports": [ImportResolution...], "host": "<apihost>"}`.
   The app list opens the import popup in production mode for the host;
   confirming POSTs `/api/imports/<name>?mode=production&host=<apihost>`, which
   records the answers in `apps.<name>.production`, and retries the publish.
   Unlike the launch gate this **blocks**: a launch with a missing value costs a
   broken dev server, a publish with one deploys an app pointed at nothing.
4. Check if workbench exists at `<WorkbenchDir>/<name>`:
   - If missing, clone from `<WorkspaceDir>/workspace/<name>`, run `npm install` if `package.json` exists
5. Generate env files via `generateAppEnvFiles(name)` (always, to ensure `.env.production` is current)
6. Run `ops ide login --mode=production` in the workbench directory through
   `openOpsSession` (see [18-shared.md](18-shared.md) and
   [4-launch.md](4-launch.md)), which removes what an earlier login left and
   requires a session afterwards: the command exits 0 even when the host refuses
   the login. A failed login ends the publish with `Login failed: ...`; nothing is
   resolved or deployed. It says that the host did not accept the login, and asks to
   check the user and the password, only when the output has a refusal of the host
   (401, 403, or the 400 of its login action for an unknown user or a wrong
   password). For any other failure, such as a network error, it says that the login
   could not be completed. Both end with the reason in the output, at most 300
   characters, without the path of `~/.wskprops`.
   The production password is masked in the streamed lines, in `error`, in `output` and in
   the server log
6a. Resolve this app's own `.env.shared` against the production config the login
   just wrote, and store them as `shared_production[<apihost>][<name>]`,
   replacing that app's previous values for the host (`resolveProductionShared`). Only the app being
   published is resolved — a production login is a real operation against a real
   cluster, and sweeping every producer would log into clusters the user never
   asked to touch. Non-fatal.
7. Run `ops ide deploy --mode=production` in the workbench directory, so the deploy loads `.env.production` (the ide plugin reads `.env.<mode>` before `.env`).
   It exits with 0 when OpenServerless refuses a function (`❌` in its output): the
   publish then ends with an error that names those functions with the reason and
   says that the rest of the app is published
8. Return `{"message": "Published successfully", "output": "..."}` on success, or
   `{"error": "...", "output": "..."}` on failure. On success `output` carries
   the accumulated command output (previously discarded), so the modal's
   expandable pane keeps it after the run ends; `message` is the headline.

## The app open in Edit

Step 6 replaces the one global `ops` session with the production one. The watcher
of the app open in Edit (`current`), which need not be the app being published,
would send a file saved during the publish to production. Publish therefore stops
watcher and preview **before step 6** and, after step 7, on success and on failure,
logs that app back in to development, restarts them and waits for the preview port
(120 seconds, multiplied by `TRUSTANT_TIMEOUT_FACTOR`). The rules are the common ones
in [18-shared.md](18-shared.md#the-watcher-of-the-app-in-edit). If they do not stop,
the publish ends with `Nothing was published: ...` before the production login.

With no runtime in Edit only the login is restored; with no `current` app either,
the next deploy logs in for itself
([18-shared.md](18-shared.md#whose-session-a-deploy-uses)).

# POST /api/publish/provision

"Create App on <license host>": creates the app's OpenServerless user on the
license host through the Admin API user-provisioning endpoint
([user_provisioning.md](user_provisioning.md)). Implemented in
[provision.go](../provision.go). Gated by `requireValidLicense`, then
`requireLicensedHost(license_host)`.

Request: `{"name": "<app>", "token": "<optional provisioning token>"}`.

1. Validate `name`; read `license_host`, `license_email`, `provisioning_token`
   from the workspace config ([14-license.md](14-license.md#provisioning-settings)).
   No `license_host` → error.
2. A non-empty `token` is saved as `provisioning_token` first. With no token
   stored, answer `{"needs_token": true, "host": "<license_host>"}` and stop.
3. No `license_email` → error ("set it in Configuration").
4. `POST <license_host>/system/api/v1/users`, `Authorization: Bearer <token>`,
   body `{"user": lower(name), "password": apps.<name>.password, "email":
   license_email, "services": "all"}` — the same user and password as the
   local app. 202 → created; **409 → the user already exists** (`exists: true`,
   continue); 401 → the stored token is **removed** and the answer is
   `{"needs_token": true, "token_invalid": true, "host"}`, so the modal asks for
   it again with a "token was rejected" note; 503 is retried with backoff
   (honouring `Retry-After`, up to 5 attempts) except the "route setup failed"
   partial failure; anything else is an error with the server message.
5. Created (202): save `apps.<name>.production` `OPS_APIHOST` = license host,
   `OPS_USER` = lower(name), `OPS_PASSWORD` = local password, **before**
   waiting, so a timeout or a closed browser does not lose the password of the
   new user. If the save fails, the error says that the user was created but its
   credentials were not saved. A user that already existed (409) never gets the
   local password saved.
6. Poll `<scheme>://<lower(name)>.<license host>` (the literal app name
   prefixed to the license host, scheme and port kept) every 3 s until it
   answers **200**, for at most **2 minutes**; progress message "Waiting for
   app to be provisioned...". Timeout → error; for a created user it says that
   the app was created, its credentials are saved and to try again in a few
   minutes.
7. Ready: for a created user return
   `{"message", "apihost", "user", "password", "exists", "url"}`.
   Already existing (409): its password is not known to be the local one. When
   `apps.<name>.production` already holds credentials for that user on that host
   (normalized), as after a timeout of the creation, they are kept and returned
   with `exists: true`; otherwise the answer is `needs_config: true`,
   `exists: true` with `apihost` and `user` filled and an empty `password`, so
   the form asks for the existing user's password.

Streams progress like the other publish endpoints (3 stages); the token and the
password are registered with `progress.RedactSecrets`.

## Publish form (`web/applist.html`)

- The **Publish** button is disabled until API Host, User and Password are all
  filled.
- When `/api/license` reports a `license_host`, a **Create App on <host>**
  button is shown above the fields.
- Clicking it without a stored token opens an inline panel: "Please add your
  provisioning Token for <host>. To provision an app you have to install the
  Trustant Serverless package on the server pointed by <host> then get the token
  with the command trulicense", a token field and "You can change this token
  later on Configuration". Confirming calls the endpoint with the token.
- During the call the modal shows the progress view. On success the form comes
  back with API Host, User and Password filled and Publish enabled.
- When `exists` is true a warning stays above the buttons: "The user <user>
  already exists on <host>. Publishing will override the existing app."

# Publish progress modal (`web/applist.html`)

Both the publish modal and the git-push modal show the same progress UI while
their request is in flight, replacing the bare spinner caption:

- a labelled progress bar (`publishProgressBar` / `gitPushProgressBar`) with
  `role="progressbar"` and `aria-valuenow`, plus step and percent labels;
- a status line (`publishStatusMessage` / `gitPushStatusMessage`) carrying the
  current step's message from the `progress` event;
- an output disclosure, **collapsed by default**, toggled by a "Show output" /
  "Hide output" button and containing a scrollable monospace pane that appends
  each `output` line and auto-scrolls to the newest. It can be toggled at any
  time, during the run and after it ends, and **auto-expands when a terminal
  `error` arrives**.

The percentage is monotonic — it never moves backwards within a run.

While a publish is in flight the modal is not dismissable: the backdrop-click
handlers close it only when the spinner block is hidden, and the Escape handler
already requires the form or result view to be visible. When the run ends, the
result view replaces the progress block and reports `message` (falling back to
`output`) on success, or `error` plus `output` on failure.

The settings are stored before the login, so the next **Publish** uses them
without showing the form. After a failed publish the result view therefore has a
**Change settings** button (`changePublishSettings`), and so has the license
modal when the host is not licensed. It opens the form again with the host and
user that were typed or, when the publish used the stored ones, with those that
`GET /api/repo` lists. The import popup that a publish opens (step 3a) has the
same button, because a wrong host can end there; the popup opened anywhere else
does not. It opens the form with the stored host and user. The stored password is
never sent to the page: the field is empty and **Publish** stays disabled until the password is typed again. A
failed **Create App** and a missing license do not offer it. **Cancel** changes
nothing. Closing the license modal clears the publish form behind it.

`fetchPublishResponse(url, body, prefix)` mirrors `fetchLaunchResponse`: it
POSTs with `Accept: text/event-stream`, reads the body with
`response.body.getReader()`, parses blocks with the shared `parseStreamEvent`,
and routes `progress`/`output`/`done`/`error`. It returns the plain response
untouched when the server answers with JSON instead, so the non-streaming path
still works.

**Every** publish call site streams, including the entry points
`handlePublishRemote` and `handleGitPush`. Those are not mere `needs_config`
probes: the endpoints do double duty, so once an app is configured the entry
call performs the real publish. Running it as a plain `fetch` made an
already-configured app publish silently, with no progress bar and no output —
and made the modal look different on the second use than on the first. The
entry points therefore open the modal directly in its progress state via
`showPublishProgressModal(prefix, message)` and fall back to the configuration
form only when the terminal payload carries `needs_config`.

On completion the bar is filled against the total the stream actually reported,
not a synthetic `1 of 1`. A `needs_config` outcome leaves the bar where it is,
since nothing was published.
