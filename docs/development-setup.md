# Development setup on a new computer

This page lists what a computer needs to develop Trustant: run it, change it
and pass the checks. It names each tool, where its version is pinned and who
installs it. Running Trustant on each system is described in the
[Windows](setup-windows.md), [macOS](setup-macos.md) and
[Ubuntu](setup-ubuntu.md) guides; this page does not repeat them.

Versions are not copied here on purpose. Each one has a single source, named in
the tables, so this page stays correct when a pin changes. [DEPS](../DEPS) lists
the resolved version of every component.

## Two places, two tool sets

```mermaid
flowchart LR
    subgraph Host[Your computer]
        G[Git, editor]
        C[Check tools<br/>Node, Go, Python, PowerShell 7,<br/>linters, Playwright]
    end
    subgraph Env[Ubuntu environment<br/>WSL2 trudev, Lima trudev or the host itself]
        S[setup.sh toolchain<br/>Go, air, Node 24, ops, uv,<br/>Pi, MCP servers, CLI tools]
        K[k3s + OpenServerless<br/>from start.sh]
    end
    Host -- start.ps1 / start.sh --> Env
```

- **The Ubuntu environment** runs Trustant. `start.ps1` (Windows) or
  `start.sh` (macOS, Ubuntu) creates it, and `setup.sh` installs its toolchain.
  You do not install those tools by hand.
- **The host** edits the code and runs the checks
  (`scripts/check.ps1` on Windows, `scripts/check.sh` elsewhere). These tools
  are yours to install. On Ubuntu the host and the environment are the same
  machine.

## Hardware and system

| Requirement | Value |
|---|---|
| Memory, CPUs, disk | 8 GB, 4 CPUs, 50 GB free on the checkout's drive |
| Network | About 3 GB for the serverless package and 1.5 GB for Ollama on the first start |
| Windows | Windows 10 or 11 with WSL2 (`wsl --version`) |
| macOS | Lima (`brew install lima`) |
| Ubuntu | 24.04, a user with passwordless `sudo`, `apt-get` |

## Host tools

Install these on the computer you develop on.

| Tool | Version source | Used for | How to install |
|---|---|---|---|
| Git | any recent | The checkout | `winget install Git.Git` on Windows, the system package elsewhere |
| PowerShell 7 | 7.x | `start.ps1`, `scripts/check.ps1`, PSScriptAnalyzer | `winget install Microsoft.PowerShell`; on macOS and Ubuntu only for lint |
| Node.js and npm | 24 (CI `node-version`) | npm installs, Node tests, lint, Playwright | nodejs.org, `winget install OpenJS.NodeJS`, NodeSource on Ubuntu |
| Go | `toolchain` line of [go.mod](../go.mod) | `go vet`, staticcheck, govulncheck; Go tests in Linux only | go.dev/dl; with `GOTOOLCHAIN=auto` an older Go downloads the pinned one |
| Python | 3.11 or later | TOML validation, `legal/*.py` scripts | python.org or the system package |
| Biome | root [package.json](../package.json) | Lint for JS, TS, HTML, CSS, JSON, YAML | `npm ci` at the root |
| Ruff | [DEPS](../DEPS) (dev tools) | Python lint | `uv tool install ruff==<version>` or the release binary |
| ShellCheck | [DEPS](../DEPS) | Shell lint | Release binary or the package manager |
| Hadolint | [DEPS](../DEPS) | Dockerfile lint | Release binary or the package manager |
| PSScriptAnalyzer | [CONTRIBUTING.md](../CONTRIBUTING.md#lint) | PowerShell lint | `Install-PSResource -Name PSScriptAnalyzer -Version <version> -Scope CurrentUser` |
| staticcheck | [tool-versions.env](../scripts/tool-versions.env) | Go analysis | `go install honnef.co/go/tools/cmd/staticcheck@<version>` |
| govulncheck | [tool-versions.env](../scripts/tool-versions.env) | Go vulnerability scan | `go install golang.org/x/vuln/cmd/govulncheck@<version>` |
| Playwright Chromium | `@playwright/test` in the root [package.json](../package.json) | `npm run test:e2e` | `npx playwright install chromium` after each Playwright update |

The linters must be on `PATH`. `npm run lint` fails, rather than skips, when
one is missing. Release binaries go in any directory on `PATH`, for example the
Go `bin` directory (`go env GOPATH`), which `go install` already uses.

### npm projects

Each project has its own lockfile. Run `npm ci` in every directory you work on:

| Directory | What it is | Checks |
|---|---|---|
| `.` (root) | Lint, UI helper tests, Tailwind build, Playwright | `npm run lint`, `node --test tests/*.test.mjs`, `npm run test:e2e` |
| `acp/` | TruACP server and web client | `npm test`, `npm run build`, `npx tsc --noEmit` |
| `acp/pi-acp/` | ACP adapter for Pi | `npm test`, `npm run build`, `npx eslint .` |
| `mcp/` | OpenServerless MCP server | `npm test`, `npx tsc --noEmit` |
| `react-mcp/` | React MCP server | `npm test`, `npx tsc --noEmit` |

npm 11 warns about dependency install scripts that no `allowScripts` entry
approves, and a later npm release will block them. Each `package.json` approves
the scripts its dependencies need by name (`@parcel/watcher` at the root,
`esbuild` elsewhere): add a dependency with an install script with
`npm approve-scripts --no-allow-scripts-pin <pkg>`. Global installs have no
`package.json`, so `setup.sh`, `acp/setup.sh` and `image/Dockerfile` pass
`--allow-scripts=<pkgs>` instead; update those lists when an install prints
`npm warn install-scripts`.

### Go tests run in Linux only

`go test ./...` is not supported on the Windows host. `scripts/check.ps1`
copies the tracked files into a WSL distribution (`$env:TRUSTANT_WSL_DISTRO`,
or the default one) and runs the suite there, so that distribution needs Go and
`gcc` (for `-race`). The `trudev` distribution created by `start.ps1` has both
after `setup.sh`. The suite also needs the ignored `_build.txt`, which the
development loop writes; the check script creates a placeholder when it is
missing.

The script runs the server tests in three parallel processes. When one fails, its
whole output is printed, followed by the names of the failed tests, also when
the script is redirected to a file: `./scripts/check.ps1 *> check.log`.
Start it from PowerShell, not from Git Bash: there `tar.exe` is the one of Git,
which cannot write to a `C:` path, and the Go step ends with `tar failed`.

Ctrl-C also ends what the tests started in WSL and removes the temporary folder
of the run. Do not end the PowerShell process from the Task Manager instead: the
tests in WSL would go on until they end, for up to 10 minutes.

## What setup.sh installs in the environment

`./start.ps1` or `./start.sh` runs [setup.sh](../setup.sh) inside the
environment; you can run `./setup.sh` again there at any time. It installs or
checks, in order:

| Component | Version source |
|---|---|
| `.env` from [.env.dist](../.env.dist) | First run only; see [spec/0-preflight.md](../spec/0-preflight.md) |
| `ops` CLI and the Trustant task source | The serverless package pinned by [truserverless.txt](../truserverless.txt), or the `n7s.co/get-ops-tru` installer |
| uv | `uv_version` in [image/Dockerfile](../image/Dockerfile) |
| Go (through `g`) and air | `toolchain` in [go.mod](../go.mod); air in [setup.sh](../setup.sh) |
| Node 24 (NodeSource) | [setup.sh](../setup.sh) |
| kubefwd, kubeconfig for the local k3s | [setup.sh](../setup.sh) |
| psql, redis-cli, rclone, lsof | Ubuntu packages (apt; PostgreSQL client 16) |
| milvus-cli, gh | The `uv tool install` list and `GH_VERSION` in [image/Dockerfile](../image/Dockerfile) |
| Pi, Codex and their ACP adapters, Pi extensions | [acp/pi.version](../acp/pi.version), verified against [acp/pi.integrity](../acp/pi.integrity) |
| MCP servers (OpenServerless, React, Redis, Milvus, PostgreSQL, S3) | [image/Dockerfile](../image/Dockerfile) and [setup.sh](../setup.sh) |
| TruACP (built from `acp/`) | The checkout |

[spec/setup.md](../spec/setup.md) is the full contract. `start.sh` installs k3s,
OpenServerless and a CPU Ollama before this; see [spec/start.md](../spec/start.md).

## Accounts and secrets

None of these are stored in the repository.

- **GitHub**: `gh auth login` in the environment, for publishing and
  repository features.
- **AI providers**: keys entered in the Trustant UI or in `.env`; see
  [publish-with-ai.md](publish-with-ai.md).
- **Container registry** (releases only): see [spec/build.md](../spec/build.md).

## Check that a new computer is ready

1. Clone the repository and run `npm ci` at the root and in the npm projects above.
2. Start the environment: `.\start.ps1` on Windows, `./start.sh` on macOS and Ubuntu.
3. Run `./run.sh` in the environment and open the URL it prints.
4. Run the checks on the host: `./scripts/check.ps1` or `./scripts/check.sh`.
   Every row of the final table should read PASS. A SKIP names the missing tool.

## When a pin changes

Change the version at its source (the files named above), then follow
[CONTRIBUTING.md](../CONTRIBUTING.md): regenerate DEPS, LICENSE and NOTICE with
`./scripts/deps.sh`, and update this page only when a tool is added or removed.
