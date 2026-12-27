# Where to change things

For a person who maintains Trustant: from the thing you want to change to the
file to open, the specification to read and the quickest test. The
[specifications index](../spec/README.md) lists every spec with all its files
and tests; the [operations runbook](operations.md) covers running and releasing.

## The way of a change

1. Read the spec named below. When code and spec disagree, find out which one is
   wrong before changing either.
2. Change the code, the spec when the behavior changes, and
   [CHANGELOG.md](../CHANGELOG.md) when a user can notice it.
3. Run the quickest test while you work, then every check once:
   `./scripts/check.ps1` (Windows) or `./scripts/check.sh`.
4. Look at [what else to update](#what-else-to-update).

## The web UI

The pages are in `web/`; shared scripts are in `web/js/`. The script of
`web/index.html`, `web/configure.html`, `web/app.html` and `web/applist.html` is
`web/js/<page>-page.js`, a classic script (inline handlers call its functions)
loaded at the end of the body; the smaller pages keep theirs inline. The
development server reads `web/` from the disk, so reload the browser to see a change.

| To change | Open | Read | Quickest test |
|---|---|---|---|
| Splash page, first provider choice | `web/index.html`, `web/js/index-page.js` | [1-index](../spec/1-index.md) | `tests/web-ui-robustness.spec.mjs` |
| Application list and its dialogs | `web/applist.html`, `web/js/applist-page.js` | [1-applist](../spec/1-applist.md) | `tests/applist-labels.test.mjs`, `tests/active-app.spec.mjs` |
| Workbench of an app | `web/app.html`, `web/js/app-page.js` | [3-app](../spec/3-app.md) | `tests/files-viewer.test.mjs`, `tests/auto-commit-back.spec.mjs` |
| Preview frame: route, Reload, Redeploy, Clean | `web/js/app-page.js` | [3-app](../spec/3-app.md) | `tests/redeploy.spec.mjs`, `tests/web-ui-robustness.spec.mjs` |
| Addresses of the assistant and preview frames | `web/js/sibling-origin.js` | [authentication](../spec/authentication.md) | `tests/gated-frames.spec.mjs`, `tests/web-modules.test.mjs` |
| Configure page | `web/configure.html`, `web/js/configure-page.js`, `configure*.go` | [2a-config](../spec/2a-config.md) | `tests/uix02.spec.mjs`, `configure_test.go` |
| Table of an app's variables | `web/js/envtable.js` | [3-app](../spec/3-app.md) | `tests/envtable.test.mjs` |
| Importing and sharing variables | `web/js/bind.js`, `web/js/shared.js`, `bind.go`, `shared.go`, `configure_appenv.go` (resolution) | [19-import](../spec/19-import.md), [18-shared](../spec/18-shared.md) | `tests/import-suggestions.spec.mjs`, `bind_test.go`, `shared_test.go` |
| Escaping of text, masking of secrets | `web/js/text.js` | [1-applist](../spec/1-applist.md#text-helpers) | `tests/web-modules.test.mjs` |
| Messages shown in the page | `web/js/page-notice.js` | [1-applist](../spec/1-applist.md#page-notices-instead-of-native-dialogs) | `tests/web-modules.test.mjs` |
| Colors and components | `web/trustant-ui.css` | [1-applist](../spec/1-applist.md) | `tests/web-modules.test.mjs`, `app_theme_test.go` |
| Guided tour | `web/js/tutorial.js` | [16-tutorial](../spec/16-tutorial.md) | `tests/tutorial-spotlight.test.mjs` |

## The server

The features are Go files in the repository root, one per file or per prefix
(`launch_*.go`, `configure_*.go`). What they share, and the features that need
nothing from them, are packages in `internal/`: a package there never uses the
root. [main.go](../main.go) lists the routes, except those of the sign-in, which
`auth.go` registers.

| To change | Open | Read | Quickest test |
|---|---|---|---|
| Add an API route | `main.go`, then the file of the feature | the spec of the feature | the test of the feature |
| JSON answers, refused methods | `internal/httpjson/` | — | `internal/httpjson/httpjson_test.go` |
| Creating and deleting apps | `repo.go` | [2-repo](../spec/2-repo.md) | `repo_create_test.go`, `repo_link_test.go`, `repo_user_test.go` |
| Launching an app | `launch.go`, `launch_*.go` | [4-launch](../spec/4-launch.md) | `launch_test.go`, `launch_*_test.go` |
| Account of an app, `ops` logins and sessions, errors of a launch | `ops_session.go` | [4-launch](../spec/4-launch.md), [18-shared](../spec/18-shared.md) | `ops_session_test.go`, `app_account_test.go` |
| Running `ops`: time limits, environment, deploy of the whole app | `ops_command.go` | [2a-config](../spec/2a-config.md) | `ops_command_test.go` |
| Save, Pull, Deploy | `git.go`, `git_command.go` (running git) | [5-git](../spec/5-git.md) | `git_save_test.go`, `git_pull_test.go` |
| Publishing | `publish.go`, `provision.go` | [6-publish](../spec/6-publish.md) | `publish_progress_test.go`, `provision_test.go` |
| License checks | `license.go` | [14-license](../spec/14-license.md) | `license_test.go` |
| Sign-in | `auth.go`, `auth_host.go` | [authentication](../spec/authentication.md) | `auth_test.go`, `auth_host_test.go` |
| Host names and routing | `middleware.go` | [17-proxy](../spec/17-proxy.md) | `middleware_test.go`, `client_host_test.go` |
| `trustant.json`: its types, loading, updating | `app_config.go` | [2a-config](../spec/2a-config.md) | `configure_test.go` |
| Reading and writing `.env` and JSON files (the format; what goes in the `.env` of an app is in `configure_appenv.go`) | `env_file.go` | [2a-config](../spec/2a-config.md) | `configure_appenv_test.go` |
| Ollama and models | `configure_models.go`, `ollama_instances.go`, `internal/ollamalocal/` | [2a-config](../spec/2a-config.md) | `configure_models_test.go`, `tests/ollama-instances.test.mjs` |
| Tools for external agents | `mcp*.go`, `mcpviews/`, `cmd/trumcp/` | [22-mcpserver](../spec/22-mcpserver.md) | `mcpserver_test.go`, `tests/mcp-views.spec.mjs` |
| Data browsers | `browse.go`, `internal/databrowse/`, `mcpviews/workbench.html` | [23-browsers](../spec/23-browsers.md) | `browse_test.go`, `tests/mcp-workbench.spec.mjs` |

## The assistant and the generated apps

| To change | Open | Read | Quickest test |
|---|---|---|---|
| What the assistant is told about OpenServerless | `assets/prompts/openserverless-instructions.md` | [openserverless-instructions](../spec/openserverless-instructions.md) | `frontend_guidance_test.go`, `milvus_guidance_test.go` |
| The managed `AGENTS.md` of an app | `assets/prompts/app-agents.md` | [4-launch](../spec/4-launch.md) | `configure_assets_test.go` |
| A bundled skill | `skills/<name>/SKILL.md` | [7-skills](../spec/7-skills.md) | `skills_test.go` |
| Checks the assistant must pass before it finishes | `assets/checkers/` | [completion gate](../spec/application-test-completion-gate.md) | `configure_checker_test.go` |
| Chat interface and agent process | `acp/` | [acp/SPEC.md](../acp/SPEC.md), [pi](../spec/pi.md) | `npm test` in `acp/` |
| Rules on the tool calls of Pi | `acp/extensions/trustant-runtime.ts` | [trustant-pi-runtime](../spec/trustant-pi-runtime.md) | `acp/test/trustant-runtime-extension.test.ts` |
| Which extensions Pi loads in an app | `acp/server/pi-extensions.ts` | [trustant-pi-runtime](../spec/trustant-pi-runtime.md) | `acp/test/pi-extensions.test.ts` |
| Tools that create actions | `mcp/` | [mcp/README.md](../mcp/README.md) | `npm test` in `mcp/` |
| Deploy and watch of actions | `oplugins/ide/deploy/` | [4-launch](../spec/4-launch.md) | `bun test` in that folder |

These files become part of the apps: existing apps get a change only when they
are launched again or their skills are updated.

## Scripts and environment

| To change | Open | Read | Quickest test |
|---|---|---|---|
| Creating the environment | `start.ps1` (Windows), `start.sh` | [start](../spec/start.md) | `start_script_test.go` |
| Tools installed in it | `setup.sh` | [setup](../spec/setup.md) | `setup_test.go` |
| The development loop | `run.sh` | [run](../spec/run.md) | `run_k3s_ready_test.go`, `run_invoker_pool_test.go` |
| Settings in `.env` | `.env.dist`, `preflight.go` | [0-preflight](../spec/0-preflight.md) | `envdist_test.go`, `preflight_test.go` |
| Image, release, hotfix | `build.sh`, `hotfix.sh`, `scripts/build-common.sh`, `image/` | [build](../spec/build.md) | `build_script_test.go`, `dockerfile_test.go` |
| HTTPS certificate of a public host | `setup-ssl.sh` | [309-setup-ssl](../spec/309-setup-ssl.md) | `setup_ssl_script_test.go` |
| Links and paths in the documentation | `docs/`, `spec/`, the root Markdown files | [8-e2e](../spec/8-e2e.md) | `tests/docs-links.test.mjs` |
| Versions of staticcheck and govulncheck | `scripts/tool-versions.env` | [CI environments](ci-environments.md) | `./scripts/check.ps1` or `./scripts/check.sh` |
| CI | `.github/workflows/` | [CI environments](ci-environments.md) | a push, or the workflow run by hand |

## Run one test

| Kind of file | Command, from the repository root |
|---|---|
| `tests/<name>.test.mjs` | `node --test tests/<name>.test.mjs` |
| `tests/<name>.spec.mjs` | `npx playwright test -c tests/playwright.config.mjs <name>` |
| `<name>_test.go` | `go test -run '<TestName>' .` in Linux only (the environment, or WSL) |
| `internal/<package>/<name>_test.go` | `go test -run '<TestName>' ./internal/<package>`, in Linux too |
| `cmd/trumcp/trumcp_test.go` | `go -C cmd/trumcp test .` |

Several Go tests read the pages in `web/` as text. When one fails after a change
to a page, check that the rule it guards still holds before you edit the test.

## What else to update

| When you changed | Also do |
|---|---|
| Classes in a page or in `web/js/` | `npm run build:css`, then commit `web/tailwind.css` |
| A dependency or a pinned version | The steps in [CONTRIBUTING.md](../CONTRIBUTING.md#third-party-licenses) and [CREDITS.md](../CREDITS.md). A Dependabot pull request changes only the lockfile, so these steps are still to do |
| Files in `acp/`, `mcp/`, `oplugins/`, `oplugins-truinst/`, `skills/` | `python legal/vendored_changes.py`, and a reason for each newly modified file in `legal/upstream_compare.py` ([AGENTS.md](../AGENTS.md)) |
| A file moved or removed, or a heading renamed | `npm run test:docs-links`, which lists the links and paths to correct |
| Anything, just before a push | `python legal/upstream_compare.py`, committed alone |
| The files that implement or test a spec | Its row in the [index](../spec/README.md), and here |
