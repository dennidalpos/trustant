# Changelog

All notable changes to Trustant are listed here. The latest release tag is
`trustant_v1.1.4_26.340.2256`.

## Unreleased

### Security

- glob 14.0.9 in the action deployer (GHSA-hp5p-9wvv-f553, GHSA-c2rc-mfgr-7g6v) and
  minimatch 11.0.33 there and in the development tools of `pi-acp`
  (GHSA-p9q2-3w37-w9wr).
- The passwords of an app account are no longer left in
  `oplugins/admin/_user-crd.yaml`, readable by every user of the machine, when
  the account is created; the same goes for CouchDB's in `_api.yaml`. The file
  with the cluster's passwords, `_whisk.yaml`, is private. `run.sh` removes or
  closes the files left by earlier versions.
- The `use-tika` examples read, store and delete only uploaded documents, under
  `docs/`: a key or file name from the request is checked first. Before, an app
  built from them let anyone who could call the action read every file of its
  private S3 bucket. This covers new apps; check existing apps built from the
  recipe.
- The editor derives the addresses of the assistant and preview frames from its
  own address instead of the `LEFT` and `RIGHT` cookies, which are gone. An app
  on a sibling host could replace them and, with local authentication on,
  receive the one-time token that opens the assistant. The `ROUTE` cookie can
  no longer point the preview at another host either.
- Until the Python action runtime ships without an `orjson` affected by
  GHSA-x24x-6cph-g679, GHSA-gxwc-9pfr-x84p and GHSA-8w9h-qcf8-jg86, the
  assistant instructions keep new app code away from it: Milvus collections
  with an explicit schema, no JSON or dynamic fields, and LangSmith tracing
  off. The `use-tika` schema states `enable_dynamic_field=False`. This does not
  update the runtime or the code of existing apps.
- Model discovery (`POST /api/discover-models`) refuses the addresses of cloud
  metadata services when it connects: link-local ones and the known AWS, Google,
  Alibaba, Oracle and Azure addresses outside that range. Before, only a
  link-local address written in the URL was refused, not a host name that
  resolves to one or a redirect to one. Behind an HTTP proxy only the address in
  the URL is checked.
- The Redeploy status page escapes the route and query it puts in the OK link:
  a `ROUTE` cookie set by a sibling app host can no longer inject markup into a
  page that runs with the editor's origin.
- The memory editor and the Skills dialog read `AGENTS.md` and `SKILL.md`
  confined to the workbench, like the file viewer: a symlink the assistant
  plants there can no longer show a file from outside it (`~/.ssh`, the host
  `.env`).
- `GET /api/testmodel` sends a paid chat completion, so it now needs the CSRF
  token (and is refused cross-site with authentication off), like the other
  effectful GETs.
- The terminal accepts a WebSocket upgrade without `Sec-Fetch-Site` only from
  the exact host it was opened on; an app page on a sibling host can no longer
  open a shell.
- The application list escapes every link and handler it builds: a publish
  user or repository URL can no longer inject markup. The server also rejects a
  production `OPS_USER` that is not a DNS label and skips workspace folders
  whose name is not a valid app name.
- The launch popup validates variable names and values like the env editor,
  so a bad answer can no longer break every later `.env` regeneration.
- `/api/version` omits the `ops -info` table and the branch for requests
  without a session when authentication is on.
- The file viewer refuses FIFOs and devices instead of hanging, and the
  development and production `OPS_PASSWORD` are masked in the Env table.
- TruACP filters more credential names (access keys, private keys, PATs) from
  the browser shell, resolves symlinks before its secret-path check, and pi-acp
  no longer crashes on a broken pipe to a dead Pi process.
- `start.sh`, `setup.sh` and the image harden temporary files, verify the
  PostgreSQL apt key fingerprint, write the in-cluster kubeconfig privately and
  replace the `kube-secret` in place; the image workflow no longer keeps Git
  credentials after checkout.
- The image workflow logs in to GHCR only after the npm builds of the full
  image (`build.sh --buildx --stage`, then `--push-staged`), so dependency
  install scripts never run next to the registry write token.
- hono 4.13.28 in `mcp/` (GHSA-fchq-xxfc-3c5m). It comes with the MCP SDK; the
  advisory is about its AWS Lambda adapters, which Trustant does not use.
- The Pi assistant can no longer skip Trustant's MCP rules (such as no direct
  database writes) by calling a server through the `mcp__<server>` tools of
  pi-mcp-adapter 7. They are turned off in `.mcp.json`, from the next launch of
  an app, and the Pi extension refuses them. It also refuses an `mcp` call that
  does not say which server its tool belongs to, such as a bare `execute_sql`.
- Pi's built-in `mcp` and `codemode` extensions are turned off by `setup.sh`, in
  the image too, and stay off when the server restores saved Pi settings. Before,
  only pi-mcp-adapter turned off the first, at its first start. An existing
  installation gets this at the next start of the server or run of `setup.sh`. A
  `+builtin:mcp` or `+builtin:codemode` of yours in Pi's global `settings.json`
  stays in the file but has no effect.
- The Pi assistant no longer loads the Pi extensions of the app it edits, from
  `.pi/extensions` or from `extensions` and `packages` in `.pi/settings.json`. An
  extension that came with a cloned repository, or that the assistant wrote, ran
  inside Pi and could change a call after Trustant's checks, or turn `codemode`
  on again. The skills of the app and your own extensions in Pi's global folder
  are still loaded.

### Added

- Variables can have a default: `NAME=?value` in `.env.dist`, or the new Default
  column of the variables page. An app starts with it and asks nothing; publishing
  asks for the production value with the default typed in. `NAME=?` declares an
  optional variable. Defaults are saved in the repository: no passwords.
- `npm run test:docs-links` checks the relative links and anchors of the
  documentation and the paths named in `docs/maintaining.md`. CI and the check
  scripts run it.
- `docs/maintaining.md`, a guide for maintainers: from the thing to change to
  its files, its spec and its quickest test. The procedure for an external
  Ollama is now only in `docs/ollama.md`; the setup guides keep what is
  specific to each system.
- Trustant is an MCP server: Claude Code, Claude Desktop and Codex can list,
  create, edit, deploy and save apps through `/mcp` and the `trumcp` bridge
  (ported from upstream #266-#322 and adapted). `./start.sh` and `.\start.ps1`
  register it in the agents they find for as long as Trustant runs; `-m` keeps
  it, `-c` removes it and `TRUSTANT_SKIP_MCP=1` leaves the agents alone.
  In an agent with MCP Apps, `app_show` shows the frontend in the conversation
  and `app_publish` opens a view to publish, where license, token and password
  are typed out of the model's sight. The app's own MCP servers are offered as
  `<server>__<tool>`. See `spec/22-mcpserver.md`.
- `TRUSTANT_CLAUDE_DESKTOP_DIRS` names the data folders of a Claude Desktop
  started with `--user-data-dir`, as profile managers do: `trumcp` registers
  and removes itself in their `claude_desktop_config.json` too.
- Data browsers for PostgreSQL, Redis, Milvus and the web and data files of an app
  (ported from upstream #286, #312 and #322 and adapted): the **Data** button of
  the workbench, and `app_workbench` in an agent with MCP Apps, which adds a Code
  tab. PostgreSQL is read-only unless you allow writes. The credentials of the
  services stay in the server. See `spec/23-browsers.md`.
- In an agent with MCP Apps, `apps_list` opens a view to choose and create apps, set
  their variables, push them to GitHub with the credentials Trustant already has,
  and delete them. Only the user can do the last three.
- `setup-ssl.sh` (ported from upstream #309): on a public Ubuntu 22.04+
  server it creates the Cloudflare A records for `<host>` and `*.<host>` when
  missing, gets one Let's Encrypt certificate for both through the DNS-01
  challenge and renews it from root's crontab. The token is read from
  `CLOUDFLARE_API_TOKEN`, so it stays out of the process list; upstream's
  four-argument form still works. See `spec/309-setup-ssl.md`.
- Document, email and database import for RAG apps such as truchat
  (trustable-ai/truchat#2). New action tools: `action_add_tika` (ported from
  upstream #325) extracts text with the cluster's Apache Tika service;
  `action_add_imap` reads a mailbox read-only from `IMAP_HOST`, `IMAP_USER`
  and `IMAP_PASSWORD`; `action_add_database` reads an external PostgreSQL,
  MySQL, SQL Server, Oracle or SQLite database from `<ALIAS>_DB_URL`. New
  skills `use-tika`, `use-imap` and `use-database` cover import into
  PostgreSQL `JSONB` and Milvus BM25 search. MySQL, SQL Server and Oracle use
  `PyMySQL`, `python-tds` and `oracledb` and need a runtime image that ships
  them (`all_26l21r22-snapshot` or later). SQL Server connections use verified
  TLS unless the URL ends with `?encrypt=false`; see `mcp/spec.md`.
- A successful model test in Configure publishes the system's AI endpoint as the
  shared variables `AI_BASE_URL`, `AI_API_KEY` and `AI_CHAT_MODEL` (ported from
  upstream #329). Only an app that declares one of these names receives it, and
  its calls then use the system's provider key.
- The workbench has a persistent dark theme, with Light as the default and a
  toggle in the header. TruACP follows the selected theme.

### Changed

- The default skills are installed in an app that has no skill in
  `.agents/skills`, whatever else `.agents` holds; those of a starter still take
  their place. The confirmation of **Update Skills to Latest** says that it removes
  the starter's skills and yours too.
- The launch and publish popup for imported variables masks a value like the
  rest of the UI: only its last four characters, instead of the first four and
  the last two.
- Every API endpoint that refuses a method names the accepted ones in the
  `Allow` header of its 405 answer; before, only the sign-in ones did.
- Apps get their skills from the copy bundled with Trustant when `OPS_SKILLS`
  is the default `trustable-ai/skills`, instead of cloning that repository,
  which lacks `use-tika`, `use-imap` and `use-database`; other sources are
  still cloned. Existing apps receive them with "Update Skills to Latest".
  The Skills dialog shows "Bundled with Trustant" for this source instead of a
  link to the GitHub repository.
  The assistant instructions now build document search on Tika and Milvus
  BM25 (the `use-tika` recipe) instead of PostgreSQL full-text search.
  `use-tika` also covers answers without an LLM: sentences picked by the terms
  of the question, each with the citation of its own passage. Headings stay
  out of the sentences, also in DOCX files, a placeholder title such as
  "(anonymous)" gives way to the file name, and words that only start alike ("interno",
  "internazionale") no longer count as a match. The Milvus collection is
  created and read with strong consistency, so a document just uploaded is at
  once in the list and in the search, also in a collection created earlier.
  An existing app gets this only when its own code is updated.
- When the model test gets an empty reply, the warning says so, with the
  `finish_reason` and whether the model returned only reasoning text.
- `build.sh` and `hotfix.sh` take their common functions from
  `scripts/build-common.sh`. The versions of staticcheck and govulncheck are in
  `scripts/tool-versions.env`, read by CI and by the check scripts.
- Dependencies updated: Pi 1.10.0 (from 1.8.0), Codex CLI 0.178.0, codex-acp
  2.16.1, Go 1.27.5, `coder/websocket` 1.8.16, Ollama 0.40.22, GitHub CLI
  2.107.0, uv 0.13.16, mcp-s3 1.5.1, ACP SDK 2.15.0,
  TypeScript 6.0.3 in pi-acp, mcp and react-mcp, and Tailwind CSS 4.3.5 (the
  stylesheet is regenerated).
- npm install scripts are approved explicitly: `allowScripts` in each
  `package.json` (`@parcel/watcher`, `esbuild`) and `--allow-scripts` on the
  global installs of `setup.sh`, `acp/setup.sh` and the image (protobufjs,
  esbuild). npm 11 no longer prints install-script
  warnings for them, and they keep running when npm starts blocking unapproved
  scripts.
- Trustant never uses MongoDB (ported from upstream #230): launch generates no
  `mongodb` MCP server and passes no `MONGODB_URI` to the assistant or to
  `ops ide deploy`/`devel`, the image and `setup.sh` no longer install
  `mongodb-mcp-server` (`setup.sh` removes it), the OpenServerless MCP drops
  `action_add_mongodb`, and `pymongo` leaves the Python runtime. The action
  checker rejects any MongoDB client, binding or connection variable, and the
  agent guidance stores document data in PostgreSQL `JSONB` and uses Redis for
  cache, sessions, queues and key-value data. TruACP still filters the MongoDB
  variables and refuses `mongodb-mcp-server`/`mongosh` launches.
- Add App has an **Import from Lovable** button beside New application and From
  a template, always shown, instead of the "Lovable project repo" starter row;
  each form keeps what you typed when you switch (upstream #263).
- The editor loads xterm (about 0.5 MB) only when the terminal opens, through
  the new `web/js/load-resource.js` shared with the application list.
- Clean asks for confirmation: it removes `node_modules` and stops the preview
  until a redeploy.
- The Redeploy and Clean status pages, status dots, progress bars and warning
  boxes use the `--nu-*` colour tokens instead of hard-coded or raw Tailwind
  colours; new tokens `--nu-danger-soft`, `--nu-danger-line`,
  `--nu-signal-soft` and `--nu-signal-line`. Warnings in the import and shared
  pickers move from amber-500 (about 2:1 on white) to `--nu-signal-text`
  (4.5:1).
- `prefers-reduced-motion` turns off transitions and slows the spinners.
- `favicon.ico` (109 KB to 5 KB) and the provider logos (235 KB to 36 KB in
  total) are re-encoded; `legal/REVIEW.md` records the new hashes.
- Decorative icons in the application list are hidden from screen readers.
- Configure shows the context size and maximum output that the provider
  reports for each model (OpenRouter, vLLM, Groq, Mistral, LiteLLM,
  Gemini-style endpoints and Ollama), offers context presets capped at the
  provider maximum and marks whether each value comes from the provider or the
  user. The default limits are no longer saved as custom values, and saved old
  defaults are replaced on the next refresh.
- The first-time Private AI dialog stores only the limits the endpoint reports,
  instead of writing 131072 / 32768 for every model.
- TruACP shows at once that New session is starting: the old transcript is
  hidden behind "Starting a new session…" with a spinner until the server
  answers, and comes back with the error if the start fails.

### Fixed

- In the `app_show` view, an app that uses `localStorage` or `sessionStorage` while
  starting is drawn instead of staying blank: the view keeps them in memory. An
  app that fails while starting shows its error (after upstream 7996d268).
- An account whose creation failed at its last step, the ingress, no longer stays
  without a web address: the next launch or deploy of the app creates it.
- Codex reads the whole `AGENTS.md` of an app: the server adds
  `project_doc_max_bytes = 262144` to Codex's `config.toml` unless it is set
  there. Before, Codex stopped after 32 KB, about half of the instructions
  (ported from upstream d36e1204 and 4b645e4e).
- A start right after the VM boots no longer stops with "kubefwd supervisor exited
  before recording its child PID" while `kubefwd` is still starting, and the
  shutdown of `run.sh` no longer waits for ever for a process it cannot signal
  (ported from upstream fe2889dd).
- A production login that fails for another reason than a refusal, such as a network
  error, says that it could not be completed, and why. Before, every failure said that
  the host did not accept the login, and showed the path of a file of the server.
- A launch that stops because a shared variable has no value says which app could not
  log in to share it, in the window that asks for the variables and in the MCP server.
  Before, only the server log said it.
- When creating a missing account again ends with an error but the account is there,
  Commit, Redeploy and the other deploys say to open the app again. Before, the next
  deploy worked, but the assistant kept the old service passwords.
- When the cluster denies access or the kubeconfig has expired, the check of an account
  says so instead of "the cluster did not answer".
- A cancelled deploy or deletion of the MCP server no longer keeps other operations
  waiting for up to 30 seconds while it asks the cluster for the account.
- On macOS, `start.sh` with an existing VM waits for OpenWhisk before it runs
  `run.sh`, as the first start does. Before, the server could start minutes
  before the cluster answered, for example after `./start.sh -s`.
- The server drops a comment after a value in its `.env` (`X=value # note`), as
  `run.sh` and `setup.sh` do. Before, the comment was part of the value.
- `setup.sh` no longer takes `X=""`, `X=''` or a value that is only a comment in
  an existing `.env` for a set one.
- `start.sh` warns that the workspace is under `/tmp` also when `WORKSPACE_DIR`
  is quoted or followed by a comment.
- `ops trustant doctor` asks Ollama at the URL of `OLLAMA_ENDPOINT` without the
  quotes or the comment of its `.env` line.
- The server drops the quotes around a value in its `.env`, as `run.sh` and
  `setup.sh` do, and takes a value in single quotes literally. Before, the quotes
  stayed in the value, so `WORKSPACE_DIR="$HOME/workspace"` was not the folder it
  names but one inside the folder Trustant runs in, under a folder called `"`
  (or `'`). If you had such quotes, applications can still be there: stop
  Trustant and move them to the real folder.
- "Create App on <license host>" saves the production credentials as soon as the
  user is created, before waiting for the app. Before, when the app was not ready
  within 2 minutes or the browser was closed, nothing was saved, and the retry
  found the user already there and asked for a password nobody had chosen.
- Commit, Revert, Redeploy, the Deploy after a Git Pull and the deploys of the MCP
  server create the OpenServerless account of the app again when the cluster no
  longer has it, for example after the cluster was made again under a kept
  workspace, and say to open the app again, which waits for the account and gives
  the assistant the new service passwords. Before, they failed with "user is not
  ready" or with a deploy error. Undeploy says that there is nothing to remove.
- A cluster that does not answer is no longer taken for one without the account of
  the app: opening an app and those commands say that it did not answer, and
  create nothing.
- Redeploy and Revert check the account and the login before they stop anything: when
  either fails the preview keeps running.
- `app_save` of the MCP server pauses the app open in Edit when it saves another one,
  and gives it its login back when that one's login fails. Before, a file saved
  meanwhile could be deployed to the other app.
- A development login that fails no longer shows the password of the app, in the error
  or in the server log, when the server repeats it.
- Escape in the editor no longer asks for the credits each time it is pressed.
- A click outside the Add App window no longer closes it and loses what was
  typed: only Cancel and Escape close it.
- TruACP templates: a step with a very long answer no longer makes every later
  save of the session fail, which lost the work on resume. An answer over
  2,000,000 characters is saved cut, with a note at its end. A crash or a full
  disk during a save no longer damages the earlier one.
- Git Pull no longer says the remote history diverged when the app only has
  commits the remote lacks: it says there is nothing to pull, with their number.
- The Deploy offered after a Git Pull no longer leaves a changed lock file
  behind, which made the next pull refuse "unsaved changes" that nobody made.
  A lock file you had changed, or whose `package.json` differs, is left alone.
- Share: `.env.shared` is committed also when the app's `.gitignore` has
  `.env.*`, as the starters' does. Before, the Export looked saved but the file
  stayed out of Git and was lost when the checkout was recreated. If the commit
  fails, Share now says so. For an app affected before, save its Export once
  more.
- Share says when the login as the app fails, instead of opening without its
  services. Opening an app that imports values from another one, whose login
  fails, shows a warning that those values may be old; the app still opens.
  Before, neither said anything: `ops ide login` exits with 0 in that case.
- Publish stops at a production login that the host refuses and says to check
  the user and the password. Before, it went on to the deploy and reported
  "Deploy failed".
- After a failed publish, and when the host is not licensed, **Change settings**
  opens the publish form again with the host and the user; the password is typed
  again. Before, the refused values were stored and only Env could change them.
  Closing the "Host not licensed" window also clears the form: the publish form of
  another app could show the host, user and password typed before.
- **Change settings** is also in the variables window that Publish opens: with a
  mistyped host and unresolved imports, the host could be corrected only in Env.
- The "Host not licensed" window no longer says "is not covered by your license"
  after "Your license does not cover".
- Enter in the Route field of the Route & Query dialog closes it: the route was
  applied, but the dialog opened again at once.
- A Redeploy refused at once always shows the reason. The message was sometimes
  lost and the page stayed on "Redeploying...".
- `ops admin deleteuser` no longer exits with an error after deleting a user that
  has no key in `config.json`.
- The variables editor no longer drops a row that has a value and no name while it
  says "Configuration saved": the row is marked, nothing is saved, and the server
  refuses it too. Commit pressed before the variables are loaded, or after the load
  failed, no longer erases them.
- The Shared Variables card in Configure follows the same rule: a row with a value
  and no name was dropped while the card said "Saved N variables". It is now marked,
  nothing is saved until it is corrected, and the server refuses it too.
- The watcher of the app in Edit deploys an action once at a time. Before, the
  two files of a new action started two deploys together and one could fail with
  "File exists". A file saved during a deploy is deployed after it.
- A deploy no longer fails, or ends an unrelated process, because of the
  `deploy.pid` left by a watcher that a stop of the machine interrupted.
- An action with a large file (over about 500 KB compressed) is deployed again at
  every save. Before, only the first zip was built: updating it failed.
- An action with a `requirements.txt` no longer carries three copies of the Python
  interpreter and two of its packages: with one small package the zip goes from
  8.3 MB to 80 KB.
- In development an action with a zip over about 780 KB, such as one with numpy, is
  no longer refused with HTTP 413: the proxy `start.sh` creates on port 8080 has no
  size limit any more. The limit of OpenWhisk, about 37 MB, stays. Run `start.sh`
  again to update the proxy.
- `app_status` of the MCP server says whether the page the app serves is behind
  its sources (`frontend.published`) apart from the one `app_show` builds
  (`frontend.app_show`). What a deploy writes in the app no longer makes either
  look out of date.
- A call to the MCP server that arrives just as the current app becomes ready no
  longer prepares it a second time, with another login, dependency check and
  deploy.
- Creating an app whose OpenServerless user is only partly created no longer leaves
  that user behind, with the name taken: it is deleted when its password is the one
  just generated. Otherwise, or when the cluster does not answer, it stays and the
  log says so.
- Creating an app while the cluster does not answer is refused with 503, and
  nothing is created. Before, a name that could not be checked counted as free, so
  the new app could overwrite the user of another app, password included.
- An assistant service that ends as soon as it starts no longer leaves running the
  processes it had started.
- The launch progress shows "Preparing agent tools..." at every launch, instead of
  going from step 5 to step 7.
- `POST /api/repo` answers `github_account` only with a connected GitHub account.
  Before, it could be empty for a Lovable project with a branch.
- The view of `app_show` no longer stops reloading for good when the host loses
  the answer to one `app_version` call: the call is given up after 10 seconds and
  a later one tries again. In Claude Desktop the open view now follows a change
  made from the chat.
- Commit reports the functions OpenServerless refused, with the reason, instead
  of "committed and deployed successfully": `ops ide deploy` exits with 0 in that
  case. The changes are saved anyway. Revert, the deploy after Git Pull, Redeploy
  and Publish report them too, and opening an app shows them as a warning.
- Going back from the editor no longer says "Commit failed, nothing was lost" when
  the changes were saved and only the deploy failed: the dialog says so and lets
  you leave.
- An action file saved while a Commit, Deploy or Publish runs reaches
  development even when the system clock steps back meanwhile, as it can under
  WSL. Before, the file looked older than the operation and the watcher
  restarted without deploying it.
- The first installation on a new machine no longer stops after "Checking ops bin
  dir and uv" with only "setup.sh failed": a missing `~/.local/bin/uv` is now
  installed. If `setup.sh` stops at a command that explains nothing, it names the
  line and the exit code.
- `setup.sh` installs the pinned uv in `~/.local/bin` when the one there is
  missing or of another version. Before, any uv on PATH, including the older
  one `ops` ships, skipped the install, so a version bump never reached
  existing environments.
- `setup.sh` installs the Go release named by the `toolchain` line of `go.mod`
  with `g` after a toolchain bump. Before, the automatic toolchain download hid
  the old release, and the development build failed with "compile: version
  ... does not match go tool version".
- The file viewer's Refresh reloads the open file, keeping its content and
  scroll position on screen until the new content arrives, and a response for
  a file that is no longer selected, or an older load of the same file, is
  discarded (upstream 07115da9).
- Text written above the Trustant-managed block of an app's `AGENTS.md` is
  kept under "App-local notes" when the block is refreshed, instead of being
  dropped (upstream 6745ffba).
- TruACP templates no longer mark a step Run when nothing ran: a cancelled,
  refused or empty turn fails the step and stops Run all, Run is disabled while
  a turn is live, and the activity bar no longer sticks on "Working" after a
  reconnect (upstream #315).
- The activation log explains a refused connection (expired session, unknown
  app) and stops, instead of showing "Disconnected" while the browser retries.
- An upload over the size limit answers `413` and a malformed form `400`,
  instead of `500`.
- The OpenWhisk invoker pool is sized to the node's memory, both by `run.sh`
  and by the server at startup (also in the release image), so action pods no
  longer wait Pending for minutes after a deploy on an 8 GB node. Set
  `TRUSTANT_INVOKER_POOL_FIT=0` to keep the preset pool. The launch retries the
  login while OpenWhisk answers "Response not yet ready".
- `run.sh` kills a `kubefwd` that ignores the interrupt and removes the
  entries it added to `/etc/hosts`, also after a closed terminal or an unclean
  shutdown.
- `start.sh` unpacks Ollama into a staging directory and retries the extraction,
  so a transient read error no longer leaves a half-installed Ollama that the
  next start accepts.
- `start.sh` removes stale CNI host-port rules again while it waits for
  OpenWhisk, so a fresh install whose k3s restarts itself for the new node IP
  no longer times out on `http://miniops.me`.
- The development loop rebuilds when an embedded prompt in `assets/prompts`
  changes, and a Git index touched by the host no longer makes the build fail.
- Pull, Publish push and the skills update take the runtime lock, and Pull
  refuses to move a branch that changed meanwhile, so a concurrent save is no
  longer overwritten. `ops` commands get time limits (deploy 30 min, others
  5 min) except `ops ide devel`.
- Process-group kills check the group number and ownership, a failed launch
  clears the active-app marker, and Revert reports a failed redeploy.
- Generated commits (ignore file, scaffold, skills) commit only their own
  files instead of the whole index.
- Two GitHub logins can no longer run at once; app creation rolls back when its
  configuration cannot be saved; Provision no longer stores the local password
  for a user that already exists on the target.
- License host checks ignore default ports and a trailing dot; the public
  status check caches failures briefly.
- `ops ide undeploy` keeps the deployment record and fails when a delete
  fails, `--dry-run` deploys nothing, and a failed package deploy no longer
  strands queued artifacts.
- Ctrl-C during the Go tests of `scripts/check.ps1` also ends the processes the
  tests started in WSL and removes their temporary folders.
- `start.sh` rejects unknown options and has `--help`; `build.sh` refuses a
  dirty tree and commits only `opsroot.json` before tagging; `hotfix.sh`
  numbers hotfixes from the remote tags; `run.sh` removes only the kubefwd
  lines from `/etc/hosts` instead of restoring an old copy.

## trustant_v1.1.4_26.340.2256

### Changed

- Outcomes, warnings and errors appear as a notice in the page instead of a
  browser alert, across the UI: the launch warning shows as a banner in the
  editor and the Share picker reports its outcome on the application list.
- The editor tab shows "No application is running" when no app runs, instead
  of an empty editor, and lifts the notice when the app is launched again.

### Fixed

- Starting Trustant terminates the processes left by the previous application
  run; before, preflight could not read the process-group file and left them
  running.
- Removing the last shared variable reports that no shared variables are left,
  instead of "Nothing to save".
- An empty Export no longer logs a failure to stage `.env.shared`.

## trustant_v1.1.4_26.340.1154

### Security

- Deleting an application deletes its OpenServerless user, with its actions
  and data, only when Trustant created that user. A user that already existed
  when the application was created is kept. For applications created before
  this was recorded, the Delete dialog asks.

### Fixed

- Saving the variables of the app open in Edit redeploys its actions with the
  new values. Before, the preview showed them at once, but the actions kept the
  previous values until a Redeploy.

## trustant_v1.1.4_26.339.2115

### Security

- Deleting an application also deletes its actions, packages, triggers and
  rules. Before, they stayed stored, and a new application with the same name
  got them back with their parameters.

## trustant_v1.1.4_26.339.1843

### Fixed

- Undeploy also removes the actions that the watcher of the app in Edit
  deployed, such as an action created after the app was launched.
- An action whose package could not be updated is deployed again at its next
  save; before, it was not deployed until a Redeploy.

## trustant_v1.1.4_26.339.1542

### Fixed

- The watcher of the app in Edit deploys an action or a package created while
  it runs; before, a new file was deployed only after a later save or a
  Redeploy.
- `ops truinst trustant doctor` checks the ingress controller the deployment
  used (Traefik or nginx), and accepts an Ollama outside k3s when the runtime
  gets an answer from it.
- `ops truinst trustant undeploy`, and so `redeploy`, no longer removes Tika,
  which `deploy` does not create.
- `ops truinst trustant deploy` returns once Trustant answers in the pod, so
  `doctor` run right after it no longer fails.

## trustant_v1.1.4_26.339.0403

### Security

- The password of a new application user is never passed on a command line: the
  retry for older `ops` tasks is gone.
- An application that defines a variable the server also has, such as
  `GITHUB_TOKEN`, always receives its own value.

### Changed

- `ops` runs the tasks in `oplugins/` of this repository, in development and in
  the image, instead of the copy it downloads (`OPS_ROOT`).

### Fixed

- Variables containing `$`, quotes, `{{`, ` #`, backslashes or outer blanks reach
  the actions unchanged when Trustant launches, redeploys or publishes an app, and
  the editor no longer warns about them. `ops ide deploy` typed in a terminal can
  still alter them or fail. An app with a value such as `'it's'` or `a{{b` can be
  launched: `ops` failed on it.
- Numbers that would be rewritten, such as `1.10` or a long identifier, reach the
  actions as text; other numbers, booleans and JSON objects keep their type.
- A regular deploy installs the v1.1.4 image of this repository. Before,
  `opsroot.json` named the old v1.0.2 image.

## trustant_v1.1.4_26.338.2345

### Security

- The assistant (TruACP) managed by Trustant listens on 127.0.0.1 only; it no
  longer sends permissive CORS headers and refuses requests and WebSockets of
  another origin. Before, anyone reaching port 4096, or a web page open on the
  same machine, could run shell commands without logging in.
- Application hosts no longer skip the login for `/api/my/` paths containing
  `..` segments.
- **With authentication disabled**, only `localhost`, `nip.io`, `sslip.io`,
  `miniops.me` and the API host domain are served (DNS rebinding). Add other
  domains to `TRUSTANT_ALLOWED_DOMAINS`.
- The login limit holds against parallel requests; the post-login redirect can
  no longer leave the host; `TRUSTANT_AUTH_*` secrets are not passed to the
  assistant, watcher or terminal; the activation poll is refused cross-origin.
- Upload temporary files are removed with authentication on; request and
  upstream response bodies are bounded.
- The image and VM setup verify checksums of the Ollama and mcp-s3 downloads.
- Text of installed skills is sanitized before it is shown, and Git, publish and
  creation output, shared values and model names are shown as text. Before, they
  could run scripts in the Trustant page.
- Registration, top-up and redeploy messages are accepted only from their own
  frame; the host session cookie is no longer forwarded to application actions.
- A Pi process restarted in a resumed session keeps the managed policy and tools,
  and the guardrails check file paths as Pi resolves them (`@.env`, `~`).
- The kubeconfig secret is created without leaving credentials on disk or in the
  process list; image builds stop at a failed download or checksum.
- Logging out, or the end of the session, closes the open terminal, assistant and
  preview connections. Before, a WebSocket stayed usable after the logout.
- Changing the address of a saved Ollama instance removes its API key instead of
  sending it to the new host.
- A `config.json` in an application no longer configures the assistant: it could
  choose the commands and permissions of the agents or stop the assistant from
  starting.
- The operator message on the application list is shown as text, not as HTML.
- Publishing stops on the license's expiry date even if Trustant is not restarted.
- Pi is updated to 1.8.0 and the MongoDB MCP server to 1.14.0, which removes the
  known npm advisories of Pi and the `zod` one of the MongoDB server. The
  development setup and the image install a pinned, verified uv.

### Performance

- Web pages and the assistant bundle are served with an ETag and gzip, so a
  reload no longer downloads every script and stylesheet again.
- Tailwind is precompiled (`npm run build:css`) instead of being compiled in the
  browser on every page.
- `/api/status` is cached for one minute; the application list reads the
  configuration once.

### Fixed

- The assistant shows the reason of known failures (agent not installed, sign-in
  needed, model errors) instead of "Internal server error".
- After resuming a session, "MCP: N servers connected" is no longer added to the
  last answer.
- The models of a saved Ollama instance on this machine (`localhost`) can be read.
- `trustant` and `truacp` are refused as application names: those hosts belong to
  Trustant, so such an application could not be opened.
- The same provider is called **Sovereign AI** everywhere.
- With local authentication on, **Open dev** in the application list opens the
  application already signed in instead of showing "Authentication required"
  and asking for the password again.
- **Deploy target:** Commit, Revert, Redeploy, Undeploy and Git Pull > Deploy
  always act on the development environment of their own application. Before,
  they used the last `ops` login, which after a publish was production.
- **Publish** stops the watcher and preview of the application open in Edit before
  it logs in to production, and restarts them at the end. Before, a file saved
  meanwhile could be deployed to production, and the watcher stayed stopped after
  the publish.
- **Commit, Revert, Undeploy and Git Pull > Deploy** restart the watcher and preview
  of the application open in Edit. Before, the watcher stayed stopped, so later
  edits of actions reached development only after Redeploy. Undeploy, Deploy and
  Share of another application can no longer receive a file saved meanwhile.
- **Utils > Clean** stops the preview, as its message says. Before, the preview kept
  answering while saved actions were no longer deployed.
- The variables editor warns about values that `ops` passes to actions altered,
  such as passwords containing `$` or `"`. The copy of the `ops` deploy task in
  `oplugins/` passes them unchanged; the installed `ops` still uses the upstream one.
- **Commits made by the assistant or in a terminal** are saved by Commit even
  when the files have no changes, and count as work to save when going back.
  `GET /api/git/status` reports them as `ahead`.
- **Shared variables:** editing one no longer corrupts others containing quotes
  or backslashes, Share can no longer erase exports or imports it could not read,
  and "Add from shared" works for Production.
- **Environment editor:** saving no longer freezes the development API host and
  password, turns shared bindings into copies, or cuts values containing quotes.
  The Import tab can be saved again after its variables are resolved, launch asks
  for imports whose producer is gone, and clearing all production values removes
  the generated `.env.production`.
- **New installs keep applications in `$HOME/workspace`** instead of `/tmp`, which
  is emptied at boot. An existing `.env` is not changed: `start.sh` and `run.sh`
  warn and print the steps to move.
- Assistant turns no longer end early while Pi retries or compacts, or hang on
  some Unicode separators and extension commands. Parallel permission requests are
  all shown, and resumed sessions show the user's messages.
- A failed write no longer blocks or truncates the saved session list.
- Terminal: background jobs stop with it and no longer block switching
  applications, pastes up to 1 MB work, and idle terminals survive proxy limits.
- The activation log shows all the output of a command that exits.
- Ollama download errors are reported, long downloads no longer time out while
  progressing, and overlapping saves no longer leave Pi on the older selection.
- A failed skills update keeps the installed skills; the update is pushed to the
  current branch instead of `main`.
- Two simultaneous creations of the same application no longer delete each other's
  repository; a first launch that fails keeps the Lovable conversion for the retry;
  Git operations no longer wait forever for a remote that stops answering.
- Startup and shutdown no longer kill clients of the Trustant ports, such as a
  browser, or a process group recorded before a restart.
- `start.sh`, `setup.sh` and `start.ps1` wait up to 5 minutes when Ubuntu is
  installing updates, instead of failing on the apt lock. Starting again no longer
  uses apt when nginx is already installed.
- `start.sh` completes an interrupted VM setup and restarts Ollama after an
  upgrade; `install` refuses paths with spaces; mcp-s3 is upgraded with its pin.
- Build scripts delete only `trustant_*` tags; `publish.sh` pushes one tag and
  watches the repository of `origin` (`TRUSTANT_PUBLISH_REPO` overrides it).
- Revert and Skills update show server errors instead of an empty dialog, and the
  Share and variables dialogs and the Files tree work from the keyboard.
- The OpenServerless `action_new` tool refuses names that break the generated
  wrapper.

### Removed

- Submodule-era tooling (`switch.sh`, `sync-branch.sh`, `update-tree.sh`, the
  submodule line-ending repair in `start.sh`), `vscode.sh`, the unused
  `splash.png` and the cleanup of old `OPS_BRANCH`/`OPS_REPO` shell blocks.
- **Compatibility with old workspace data:** the `"256K"` string form of a
  model entry (a configuration still using it no longer loads), the singular
  `model_version`, the flat `predefined_env_production` pool (its values are
  dropped on the next save) and non-bare repositories in the app list.

### Changed

- Repository layout: auxiliary scripts moved to `scripts/` (for example
  `./scripts/ssh.sh`, `./scripts/screenshot.sh`, `./scripts/deps.sh`), embedded
  prompts, checkers and templates to `assets/`, the full reference to
  `docs/reference.md` and the upstream comparison to
  `legal/UPSTREAM-COMPARISON.md`. The main entry points stay in the root.

### Added

- An Edit tab left open on app A is blocked with a notice once another tab
  launches app B (`GET /api/active-app`, polled every 5 s), instead of silently
  controlling B's assistant and preview.
- Switching apps waits up to 10 s for a just-closed terminal or finishing turn
  before refusing, and the refusal now says to retry shortly.
- The assistant chat warns when an MCP server is blocked or not connected (which
  tools are missing, why and who must act) and when a turn ends with no reply,
  naming the last failed tool and its output, so a silent turn no longer looks
  like a lost message.
- Ported from the original repository: Add App offers **Lovable project repo**.
  Trustant clones a Lovable (TanStack Start) project, converts the build to a
  plain Vite app in the bare workspace repository and commits a conversion
  notebook that the agent runs once on the first launch
  ([spec/21-lovable.md](spec/21-lovable.md)). The repository field also takes a
  GitHub URL and `@branch`; Lovable is never preselected.
- TruACP runs the working copy `template.md` by itself once when it is started
  with `TRUSTANT_BOOTSTRAP_NOTEBOOK=1` (`POST /api/notebooks/bootstrap` answers
  pending a single time per process); Trustant sets it for a Lovable import.
- Added a [guide to configuring AI and publishing an application](docs/publish-with-ai.md)
  for Private AI, Cloud AI and Sovereign AI.
- The Ollama Instance card detects an Ollama on the host of a WSL or Lima
  environment (default gateway, or `host.lima.internal`), checks that it answers
  and offers it with an **Add** button. It only suggests: the switch stays off
  until you turn it on.
- `OLLAMA_EXTERNAL=1` makes `start.sh` skip installing and enabling the local
  Ollama service, so an Ollama on another machine (for example the Windows
  app under WSL) keeps `localhost:11434`. The default is unchanged.
- CI runs Hadolint (pinned release, checksum verified) and PSScriptAnalyzer 1.25.0;
  a new Playwright spec covers the
  token flow of the gated assistant and preview frames.

### Changed

- UI/UX audit of every page and dialog (desktop and 390 px): orange status text
  now uses a darker `--nu-signal-text` that meets 4.5:1 contrast (setup log,
  Uncommitted Changes and Update Skills dialogs, notices); the Configure form
  fields (Ollama host and port, Git user, Add Model) have labels; the Top up
  dialog has a name; close buttons have a 32 px target; long Private AI
  endpoint URLs wrap in the card; the Grid/List toggle no longer stretches on
  narrow screens.
- Assistant chat: the session history list showed only dates because the rows
  shrank and clipped the titles once there were many sessions; rows now keep
  their height. The Copy and panel close buttons reach the 24 px minimum target
  and the templates hint reads "Add your GitHub token in Configuration to edit
  templates".
- The `trustant-svc` Service exposes only port 8910; TruACP (4096) and Vite
  (5173) are no longer reachable from other pods without the host session gate.
  Takes effect when the manifests are redeployed.
- The app agent rules (`app-agents.md`) now list what the assistant cannot do
  (no edits to `~/.pi/agent/*.json`, no browser, no `.env`, no personal provider
  endpoints) and tell it to stop and report after the same step fails twice.
- Ported from the original repository: the Configure screen lists the models
  pulled by hand on the built-in Ollama (`ollama pull`) next to the catalog, and
  the publish and license messages and the CLI card say TruServerless, with the
  splash heading reading "Trustant Desktop". The 20B size gate is kept.
- Ported from the original repository: Debian 12+ joins Ubuntu 24.04+ as a
  native host (`start.sh`, `setup.sh` and `run.sh` share one check, so `run.sh`
  no longer refuses a Debian host that `start.sh` provisioned; older releases
  are refused, derivatives warn), and `setup.sh` adds the PostgreSQL apt
  repository when the distribution has no `postgresql-client-16` (upstream
  #234, #235).
- Ported from the original repository: the Commit dialog has a
  **Comment (shown on GitHub)** field that becomes the commit message; empty
  keeps `save from trustant` (upstream #231).
- `prep.sh` rewrites the copied kubeconfig to the VM IP, so host-side
  `kubectl` and `ops` on macOS reach the VM's cluster, and fails clearly when
  the key or the server URL is missing (ported from the original repository).
- Removed `setup-trustant-code.sh`, an unused leftover of the OpenCode runtime.

- Switching directly to another app from Edit saves the outgoing app in its
  local repository. A failed save keeps the outgoing app running. The browser
  warns before leaving the editor when it has detected pending changes.
- The OpenCode end-to-end scripts (`tests/e2e_*.sh`, `issue98.spec.mjs`,
  `issue98-session-tree.mjs`), the provider benchmarks built on them and their
  diagrams were removed with the OpenCode runtime; `npm run e2e:*` and
  `test:e2e-providers` no longer exist. See [spec/8-e2e.md](spec/8-e2e.md).
- `oplugins/` (trustable-ai/openserverless-task), `skills/` (trustable-ai/skills)
  and `mcp/` (trustant/openserverless-mcp) are now vendored directories instead
  of Git submodules. Their `LICENSE` and `NOTICE` files are unchanged and their
  differences from the upstream baselines are tracked in
  [legal/VENDORED.md](legal/VENDORED.md).
- `oplugins-truinst/` is vendored too: the gitlink and `.gitmodules` are gone, so
  the repository has no submodules. The baseline is b65d58d (tag
  `vendor/oplugins-truinst-baseline`); the only change is `truacp-ing` forwarding
  to port 8910, so the host session gate applies. `patches/` is removed,
  `publish.sh` no longer pushes a second repository and `images.yml` fetches no
  submodules. The external trustant/oplugins-truinst repository is no longer
  updated from here. Changes are listed line by line in
  [legal/UPSTREAM-COMPARISON.md](legal/UPSTREAM-COMPARISON.md).
- `oplugins/prereq.yml` carries the pinned and verified Linux provisioning tool
  downloads (helm 3.22.1, kubectl 1.33.13, kind 0.33.0, yq 4.54.3).
- `start.sh` and `setup.sh` no longer initialise `mcp` as a submodule and only
  verify that the vendored sources exist; `image/image.sh` stages `mcp/` from
  the working tree and prints a content hash of what it staged.
- `DEPS`, `LICENSE` and `NOTICE` were regenerated: `@tanstack/react-virtual` is
  gone, and React 19.3.1, ACP SDK 2.9.1 and diff 9.0.0 are listed.

### Fixed

- With local authentication on, an app could no longer call another app from
  the browser (centralino to erpdemo): the host gate answered 401 without CORS
  headers. Web actions under `/api/my/` on registered application hosts are
  served without a host session; pages, `vite` and `truacp` stay gated.
- The "turn ended without a reply" notice now quotes the output of the last
  failed shell step. Pi sends bash output only as terminal metadata, which the
  chat ignored, so the excerpt was always empty.
- The assistant's database tools (PostgreSQL, Redis, S3, Milvus, MongoDB) start
  again when a `package.json` with `"type": "module"` sits in the home directory
  or any parent of `~/.local/bin`: `trustant-mcp-launch` is now a `sh` shim that
  runs `trustant-mcp-launch.cjs`, so Node no longer reads the launcher as an ES
  module.
- Utils > Redeploy no longer spins forever with local authentication on: it
  reads the stream with `fetch`, which sends the CSRF header, and shows a
  refusal or an unfinished stream as an error.
- The assistant's redeploy tool works without help: it authenticates to the
  server with an internal credential (`TRUSTANT_INTERNAL_TOKEN`, loopback only,
  redeploy only) and no longer follows the redirect to a `nip.io` name that an
  offline machine cannot resolve. See
  [spec/authentication.md](spec/authentication.md).
- TruACP serves the Trustant favicon on its direct URL.
- Chrome validates the GitHub repository format in the New Application dialog.
- The development proxy preserves S3 request signatures so static files deploy
  to Open Dev.
- A failed model check offers a direct link to change the model or host, and
  displays the provider's error message in plain text.
- Application deletion retries OpenServerless cleanup automatically and can
  finish when some cluster resources were already removed.
- Model configuration rows keep their actions together and use consistently
  sized status badges and buttons. **Hide again** is available after overriding
  a model's size recommendation.
- Tooltip question marks and checkboxes align with the surrounding text and
  match its size.
- Configuration displays the provider and model settings together after loading.
  Long Ollama instance names and addresses fit the panel on narrow screens.
- The app inventory distinguishes status from links, increases link click areas,
  and suppresses the default Welcome banner.
- Inventory and editor dialogs expose labels for their fields. Escape dismisses
  the license and Route dialogs and restores focus to their openers.
- The editor switches between the chat and preview at narrow widths and keeps
  both frames loaded. The frames have names that describe their contents.
- Save & Configure no longer stops with "Ollama hostname is required" when an
  external Ollama instance is active: the hand-typed host check now applies only
  when no saved instance owns the endpoint.
- The Private AI connection test allows up to 180 seconds for cold starts and
  distinguishes timeouts from unreachable endpoints and incomplete responses.
- Configure warns beside the Pi model menu when the saved Private AI model list
  could not be refreshed.

### Security

- With authentication disabled (the default), effectful API calls from another
  site are refused (`Sec-Fetch-Site`, with an Origin fallback), so a visited
  page can no longer deploy, publish or write files through the browser.
- The terminal WebSocket accepts only same-origin pages; behind the
  host-rewriting proxy it checks `X-Forwarded-Host` instead of the routing label
  alone.
- With `TRUSTANT_AUTH_MODE=local`, the Vite preview and registered application
  hosts need a host session like the assistant host; `vite-ing` now goes
  through port 8910. A host opened in its own tab signs in through
  `/auth/host-open`.
- The server bounds header reads and idle connections, caches the address used
  for dotless-host redirects instead of running `hostname -I` per request, and
  accepts only `http`/`https` in `X-Forwarded-Proto`.
- `mcp/`: `zod` 4.6.7 (GHSA-mrhx-c7xc-m3w5) and the Python pins certifi
  2026.10.18, dnspython 2.9.2, langgraph 1.2.14, langgraph-sdk 0.4.6, nltk
  3.10.4, pymongo 4.18.3 and soupsieve 4.0 resolve the open Dependabot alerts
  for those packages. `mcp` typecheck and tests pass on Linux (16/16).
- `oplugins/ide/deploy`: `glob` 14.0.2 with a regenerated `bun.lock` (Bun 1.4.5);
  its test and a `glob()` call pass.

- Git over SSH no longer disables host-key checking: `gitSSHCommand` uses
  `StrictHostKeyChecking=accept-new` with `~/.ssh/known_hosts_trustant`, so a
  host is trusted on first use and a changed key is refused. To accept a
  legitimately rotated key, delete its line from that file.

- The managed `ops ide devel` watcher starts without a shell: `opsDevelCommand`
  sets the working directory instead of interpolating the path into `sh -c`.

- `ops admin adduser` receives the generated password in `OPS_ADMIN_PASSWORD`
  instead of on the command line (`addOpsUser`), so it no longer shows in the
  process list. The vendored `oplugins/admin` accepts it; an older installed
  `ops` is detected by its usage error and retried with the positional form
  until the updated plugin is published (#100).

- `TRUSTANT_AUTH_TRUSTED_PROXIES` (IPs or CIDRs) lets the login rate limiter use
  the client address from `X-Forwarded-For` when the request comes from a listed
  proxy. Unset keeps the transport-peer behaviour.

- The server and `run.sh` warn at startup while authentication is disabled,
  because port 8910 listens on all interfaces over plain HTTP.

- Line injection into the env-style files is closed. `writeEnvFile`,
  `saveSharedEnv` and `writeEnvDistBindings` refuse names, values and patterns
  containing a newline, carriage return or NUL, and `POST /api/appconfig`,
  `POST /api/shared` and `POST /api/imports` answer 400. Variable names in
  `POST /api/appconfig` must now match `[A-Za-z_][A-Za-z0-9_]*`.

### Tests

- Added tests for session key parsing, the session and logout endpoints, host
  name parsing and host-based routing and redirects. Statement coverage of the
  Go package went from 56.5% to 57.2%.

### Known issues

- Local authentication is disabled unless `TRUSTANT_AUTH_MODE=local` is set, and
  the `truacp.*`, `vite.*` and application hosts bypass it; see
  [spec/authentication.md](spec/authentication.md).
