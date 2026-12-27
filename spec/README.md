# Specifications index

The files in this folder describe intended behavior; code and tests are checked
against them (see [AGENTS.md](../AGENTS.md)). This index maps each spec to the
main files that implement it and the tests that cover it. Go files and Go tests
are in the repository root and in the packages of `internal/`; `tests/` holds the Node and Playwright tests
(`npm run test:*`, `npm run test:e2e`), `acp/test/` the TruACP tests. "—" means
no automated test covers the spec. Run the checks with `scripts/check.sh` or
`scripts/check.ps1` ([8-e2e.md](8-e2e.md)). To start from the thing you want to change, see
[docs/maintaining.md](../docs/maintaining.md).

Numbers are historical, not an order of reading. Two numbers are shared by two
specs each (`1-applist`/`1-index`, `16-screenshot`/`16-tutorial`) and
`2a-config` follows `2-repo`; the files keep their names because many links
point to them.

## Features

| Spec | Topic | Main files | Tests |
|---|---|---|---|
| [0-preflight.md](0-preflight.md) | Environment setup: `.env`, preflight checks | `preflight.go`, `.env.dist`, `start.sh`, `setup.sh`, `run.sh` | `preflight_test.go`, `envdist_test.go`, `start_script_test.go` |
| [1-applist.md](1-applist.md) | Application list page | `web/applist.html`, `web/js/applist-page.js` | `tests/applist-labels.test.mjs`, `tests/active-app.spec.mjs`, `tests/web-ui-robustness.spec.mjs` |
| [1-index.md](1-index.md) | Splash screen page | `web/index.html`, `web/js/index-page.js` | `tests/web-ui-robustness.spec.mjs` |
| [2-repo.md](2-repo.md) | `GET /api/version` and the app repositories | `repo.go`, `ops_session.go` (users) | `repo_version_test.go`, `repo_link_test.go`, `repo_user_test.go`, `repo_create_test.go` |
| [2a-config.md](2a-config.md) | Layered configuration, providers and models | `configure.go` and `configure_*.go` (models, pi, assets, testmodel, appenv, predefined), `app_config.go`, `env_file.go`, `web/configure.html`, `web/js/configure-page.js`, `web/js/ollama-local.js` | `configure_test.go` and `configure_*_test.go`, `configuration_secrets_test.go`, `tests/ollama-local.test.mjs`, `tests/model-limits.test.mjs`, `tests/ollama-instances.test.mjs` |
| [3-app.md](3-app.md) | Application workbench and app configuration pages | `web/app.html`, `web/js/app-page.js`, `web/js/sibling-origin.js`, `web/appconfig.html`, `web/js/envtable.js` | `tests/envtable.test.mjs`, `tests/gated-frames.spec.mjs`, `tests/redeploy.spec.mjs`, `envinject_test.go` |
| [4-launch.md](4-launch.md) | Launching an app, development services | `launch.go` and `launch_*.go` (steps, runtime, ops, pi, services, process, workbench, watcher, redeploy), `ops_session.go`, `ops_command.go`, `vite_exposure.go` | `app_account_test.go`, `launch_test.go`, `launch_ops_test.go`, `launch_bootstrap_test.go`, `launch_lifecycle_test.go`, `launch_path_test.go`, `launch_progress_test.go`, `launch_runtime_test.go`, `launch_tooling_test.go`, `vite_exposure_test.go`, `tests/redeploy.spec.mjs` |
| [5-git.md](5-git.md) | Git save and pull API | `git.go`, `git_command.go` | `git_save_test.go`, `git_pull_test.go`, `gitssh_test.go`, `tests/auto-commit-back.spec.mjs` |
| [6-publish.md](6-publish.md) | Publishing and provisioning | `publish.go`, `provision.go`, `ops_session.go` (login), `internal/progress/` | `publish_imports_test.go`, `publish_progress_test.go`, `provision_test.go`, `internal/progress/progress_test.go` |
| [7-skills.md](7-skills.md) | Initial skill setup and memory | `skills.go`, `memory.go` | `skills_test.go`, `memory_test.go` |
| [8-e2e.md](8-e2e.md) | Test runners and the one-command check | `tests/playwright.config.mjs`, `scripts/check.sh`, `scripts/check.ps1` | the `tests/*.spec.mjs` specs, `tests/docs-links.test.mjs` |
| [11-files.md](11-files.md) | Read-only file viewer | `internal/workfiles/` | `internal/workfiles/files_test.go`, `internal/workfiles/files_fifo_unix_test.go`, `safefile_test.go`, `workbench_symlink_test.go`, `tests/files-viewer.test.mjs` |
| [12-terminal.md](12-terminal.md) | Terminal (PTY over WebSocket) | `terminal.go` | `terminal_test.go`, `tests/inventory-terminal.spec.mjs` |
| [13-gitignore.md](13-gitignore.md) | Managed `.gitignore` and shared agent configuration | `gitignore.go`, `git.go`, `git_command.go` | `gitignore_test.go` |
| [14-license.md](14-license.md) | License and publishing authorization | `license.go`, `publish.go`, `provision.go` | `license_test.go` |
| [15-starters.md](15-starters.md) | Application starters | `starters.go`, `starter_vite.go` | `starters_test.go`, `starter_vite_test.go` |
| [16-screenshot.md](16-screenshot.md) | Screenshot recorder | `scripts/screenshot.sh` | `screenshot_script_test.go` |
| [16-tutorial.md](16-tutorial.md) | Tutorial pulldown | `web/js/tutorial.js`, `acp/web/tour-bridge.ts` | `tests/tutorial-spotlight.test.mjs`, `acp/test/tour-bridge.test.ts` |
| [17-proxy.md](17-proxy.md) | `scripts/proxy.sh` and hostname routing | `scripts/proxy.sh`, `middleware.go` | `proxy_test.go`, `client_host_test.go`, `middleware_test.go` |
| [18-shared.md](18-shared.md) | Shared service secrets | `shared.go`, `configure_appenv.go`, `ops_session.go`, `web/js/shared.js` | `shared_test.go` |
| [19-import.md](19-import.md) | Importing variables from the shared pool | `bind.go`, `configure_appenv.go`, `web/js/bind.js`, `web/js/shared.js` | `bind_test.go`, `tests/import-suggestions.spec.mjs` |
| [20-legal.md](20-legal.md) | DEPS, LICENSE and NOTICE | `legal/deps.py`, `scripts/deps.sh`, `legal.go` | `legal_test.go`, `tests/test_legal_deps.py` |
| [21-lovable.md](21-lovable.md) | Lovable project import | `lovable.go` | `lovable_test.go`, `tests/lovable-source.spec.mjs` |
| [application-test-completion-gate.md](application-test-completion-gate.md) | Completion checks run by the assistant | `assets/checkers/check_trustant_app.sh`, `assets/checkers/check_trustant_frontend.sh`, `assets/checkers/check_openserverless_actions.sh` | `configure_test.go` |
| [authentication.md](authentication.md) | Local administrator authentication | `auth.go`, `auth_host.go`, `crosssite.go`, `middleware.go`, `web/login.html` | `auth_test.go`, `auth_host_test.go`, `auth_proxy_test.go`, `crosssite_test.go`, `login_wait_test.go` |
| [github.md](github.md) | Managed personal GitHub account | `internal/github/`, `web/js/github-account.js` | `internal/github/github_test.go`, `github_account_form_test.go` |
| [notebook.md](notebook.md) | TruACP templates | `acp/server/notebook-github.ts`, `acp/server/notebook-local.ts`, `acp/src/services/notebook.ts` | `acp/test/notebook.test.ts` and the other `acp/test/notebook-*.test.ts`, `notebook_configuration_test.go`, `notebook_security_test.go` |
| [openserverless-instructions.md](openserverless-instructions.md) | Embedded OpenServerless instructions for generated apps | `assets/prompts/openserverless-instructions.md`, `main.go` | — |
| [pi.md](pi.md) | Pi and TruACP runtime | `acp/setup.sh`, `acp/extensions/trustant-runtime.ts`, `image/image.sh` | `truacp_runtime_test.go`, `pi_config_cutover_test.go`, `acp/test/pi-config.test.ts` |
| [trustant-pi-runtime.md](trustant-pi-runtime.md) | Trustant-managed Pi runtime contract | `acp/extensions/trustant-runtime.ts`, `acp/server/pi-extensions.ts`, `acp/setup.sh` | `trustant_pi_runtime_test.go`, `acp/test/trustant-runtime-extension.test.ts`, `acp/test/pi-extensions.test.ts` |
| [status_check.md](status_check.md) | `GET /api/status` | `internal/status/` | `internal/status/status_test.go` |

## Scripts and build

| Spec | Topic | Main files | Tests |
|---|---|---|---|
| [install.md](install.md) | Repository-root `install` | `install` | `start_script_test.go` |
| [start.md](start.md) | `start.sh` and `start.ps1` | `start.sh`, `start.ps1` | `start_script_test.go` |
| [setup.md](setup.md) | `setup.sh` | `setup.sh` | `setup_test.go` |
| [22-mcpserver.md](22-mcpserver.md) | MCP server for external agents: `/mcp`, its token and tools, the `trumcp` bridge and its registration | `mcp*.go`, `mcpviews/`, `launch_steps.go`, `ops_session.go`, `cmd/trumcp` | `mcpserver_test.go`, `mcpviews_test.go`, `browse_test.go`, `cmd/trumcp/trumcp_test.go`, `tests/mcp-views.spec.mjs`, `tests/mcp-workbench.spec.mjs` |
| [23-browsers.md](23-browsers.md) | Data browsers of an app: PostgreSQL, Redis, Milvus, S3, in the MCP view and in the web workbench | `browse.go`, `internal/databrowse/`, `mcpviews/workbench.html`, `web/js/viewhost.js` | `browse_test.go`, `internal/databrowse/*_test.go`, `tests/mcp-workbench.spec.mjs` |
| [309-setup-ssl.md](309-setup-ssl.md) | `setup-ssl.sh`: Cloudflare DNS records and a wildcard Let's Encrypt certificate for a public host | `setup-ssl.sh` | `setup_ssl_script_test.go` |
| [run.md](run.md) | `run.sh` | `run.sh`, `internal/invokerpool/` | `run_invoker_pool_test.go`, `run_k3s_ready_test.go`, `internal/invokerpool/invokerpool_test.go` |
| [build.md](build.md) | Build, hotfix and publish scripts | `build.sh`, `hotfix.sh`, `scripts/build-common.sh`, `publish.sh`, `image/image.sh` | `build_script_test.go`, `dockerfile_test.go` |

## External contracts and plans

| Spec | Topic | Notes |
|---|---|---|
| [credit_check.md](credit_check.md) | Credit endpoints of the ai-proxy | Client contract of an external service; Trustant's side is `credits.go` |
| [user_provisioning.md](user_provisioning.md) | User provisioning through the OPS Admin API | Implemented outside this repository; RBAC in `oplugins/setup/kubernetes/roles/user-provisioning-rbac.yaml` |
| [backlog.md](backlog.md) | Approved improvements not implemented yet | Not current behavior |

Diagrams: [git-pull-flow.svg](git-pull-flow.svg) (5-git),
[trustant-auth-flow.svg](trustant-auth-flow.svg) (authentication).
