# setup.sh — install, build, install

`setup.sh` is the one-shot bootstrap for the standalone ACP client. It runs three
ordered phases:

1. **Install components** — coding agents and ACP adapters globally via npm,
   then Pi extensions through `pi install` so Pi actually registers them. The
   package list and pins live in [pi.version](pi.version); the four upstream Pi
   artifacts are additionally locked by [pi.integrity](pi.integrity).
2. **Build** — *only if there is a `package.json` in the current directory*:
   builds `dist-web/` (the web UI) and `dist-bin/truacp.cjs` (the server bundle).
3. **Install** — copies the bundle to `~/.local/lib/truacp` and writes the
   launcher scripts to `~/.local/bin`. Runs whenever a bundle is present, whether
   phase 2 just built it or it shipped prebuilt.

```bash
./setup.sh          # or: sh setup.sh
```

It is portable POSIX `sh` — no bashisms, no arrays — so a Dockerfile can `COPY`
it and `RUN` it under the default `/bin/sh`. `node` and `npm` are assumed to be
on PATH; this script installs agents, never a runtime.

## Self-contained deployment

`setup.sh` needs **no source tree from this repo**. Given this portable runtime
payload:

```
setup.sh
pi.version
pi.integrity
pi-acp-package.tgz
extensions/trustant-runtime.ts
extensions/requirements.txt
dist-bin/truacp.cjs
```

it installs a complete, working `truacp` into `~/.local/bin` — no `package.json`,
no `node_modules`, no secondary installer, and no network access beyond npm for
the agents. That is what makes it dropable into a Docker layer:

```dockerfile
COPY setup.sh pi.version pi.integrity pi-acp-package.tgz ./
COPY extensions/trustant-runtime.ts extensions/requirements.txt extensions/
COPY dist-bin/truacp.cjs dist-bin/
RUN sh setup.sh
```

With no `package.json` the build phase is skipped, and phase 3 installs the
prebuilt bundle directly. The bundle is looked for next to the script first
(`<script dir>/dist-bin/truacp.cjs`, then `<script dir>/truacp.cjs`) and then in
the current directory, so both the portable payload and a source checkout work.

`setup.sh` is intentionally the only installer. `npm run build` only creates the
bundle, which prevents build hosts from being modified and guarantees that VM
and image installs use the same launcher implementation.

## Phase 1 — components

The adapters are what [config.json](config.json) actually spawns (`npx -y
<adapter>`); installing them globally makes launches instant and lets them work
offline. Each adapter drives an underlying CLI that must also be on PATH.

| Agent | Package(s) | CLI on PATH |
|---|---|---|
| Codex | `@openai/codex` + `@agentclientprotocol/codex-acp` | `codex` |
| Pi | four lockstep `@earendil-works/pi-*` packages + Trustant `pi-acp` fork | `pi` |

Claude Code is **not** installed by `setup.sh`: it is proprietary and this script
also builds the published image. TruACP installs it on demand into
`$TRUACP_CLAUDE_PREFIX` after the user accepts Anthropic's Commercial Terms
(see [SPEC.md](SPEC.md) §10d); its pins live in `server/claude-version.ts`.

Pi additionally gets two extensions to the `pi` CLI (not ACP adapters),
registered by `pi install` rather than only copied by global npm:
`pi-mcp-adapter` for MCP server support, and `pi-web-access` for web search, URL
fetching, repo cloning, and PDF/video extraction. `pi-web-access` needs a search
provider key (OpenAI, Brave, Tavily, Exa, …) configured in Pi before its tools
work — this script installs the package but sets no credentials.

The pinned `pi-mcp-adapter@7.0.1` needs no source transform: it recovers from
an expired Streamable HTTP session natively (checked in #65 with a synthetic
MCP server restarted between two calls). The gateway tool `mcp` also accepts
`action` (for example installing a server by URL); the managed Trustant
extension blocks those inputs because MCP servers are host-managed.
Version 7 also skips unapproved project servers in RPC sessions, and the managed
workbench declares its servers in the project `.mcp.json`; the host therefore
sets `mcpProjectServers: "allow"` in the typed `piLaunch` metadata and pi-acp
passes `--mcp-project-servers allow` to Pi (checked in #65 with a synthetic MCP
server in a TruACP session).
Pi admits project servers only while it reports the project as trusted, and a
workbench with project `.agents/skills` (or `.pi` resources) needs a trust
decision that a headless RPC session cannot ask for; without one the servers
were reported as blocked by project trust (#95). The managed Trustant extension
therefore answers Pi's `project_trust` event with `yes` (`remember: false`, so
nothing is written to Pi's trust store) only for a folder inside the workbench
declared by the host manifest. Any other folder stays `undecided`, follows Pi's
normal policy and keeps blocking project MCP servers.
Version 7 also declares one `mcp__<server>` tool per server and finds a bare tool
name on any server. Both would skip the MCP rules of the managed extension, so
the host writes `settings.namespaceProxyTools: false` in `.mcp.json` and the
extension refuses `mcp__*` calls outside an approved `mcp` call and `mcp` calls
that name no server. Repeat this check, with calls that must be refused, for a
new adapter pin.

Pi 1.x has its own MCP client and `codemode`, two built-in extensions. After
registering the packages, `setup.sh` adds `-builtin:mcp` and `-builtin:codemode`
to `extensions` in `${PI_CODING_AGENT_DIR:-~/.pi/agent}/settings.json`, so both
are off before the first start of Pi and do not depend on the adapter, which
writes only the first and only when it starts. This is a second barrier behind
the rules above. Every other setting and entry stays, and a second run changes
nothing. A `+builtin:mcp` or `+builtin:codemode` of the user also stays, but has
no effect, because in Pi the `-` entry wins; setup prints a note. When the file
is not valid JSON, or `extensions` is not a list, setup stops and leaves it as
it is. In Pi an entry of the project's `.pi/settings.json` wins over the global
one, so in a managed app TruACP also turns extension discovery off and names the
global extensions itself (see [SPEC.md](SPEC.md)).

Upstream Pi AI (1.8.0 through 1.10.0) treats any failed turn mentioning 429 as transient, and
Pi restarts it up to `settings.retry.maxRetries` times. Ollama Cloud uses HTTP
429 with "session usage limit" when the session quota is exhausted
(trustant/trustant#206), so `setup.sh` adds that wording to the non-retryable
limit patterns in `dist/utils/retry.js` of every installed
`@earendil-works/pi-ai` copy at the pinned version. Other 429 responses are
still retried. The transform is idempotent, leaves other versions untouched, and
fails setup unless its anchor appears exactly once.

For Codex, `@zed-industries/codex-acp` is deprecated in favour of the
`@agentclientprotocol` scope.

### The version manifest (`pi.version`)

**Every package and version lives in [pi.version](pi.version) — none are
hardcoded in `setup.sh`.** Each line is a literal npm install spec,
`<module>@<version>`; `#` comments and blank lines are ignored:

```
# Codex — CLI + ACP adapter
@openai/codex@0.178.0
@agentclientprotocol/codex-acp@2.16.1
...
@earendil-works/pi-ai@1.10.0
@earendil-works/pi-tui@1.10.0
@earendil-works/pi-agent-core@1.10.0
@earendil-works/pi-coding-agent@1.10.0
```

`setup.sh` reads the file, passes CLI/ACP specs to `npm install -g`, and registers
the two Pi extension specs as `npm:<package>@<version>` with `pi install`.
Update the reviewed integrity in `pi.integrity` when changing a Codex or Pi
runtime pin.

The upstream Pi package set is a single reviewed release. Before installation,
`setup.sh` compares `npm view <spec> dist.integrity` with the checked-in SHA-512
value in `pi.integrity`; any missing entry, unexpected spec, or mismatch aborts
the setup. npm then verifies the downloaded artifact using registry integrity.
Trustant no longer builds, packages, or initializes a `pi` source fork.

**Every entry must carry a version.** An unpinned spec would silently resolve to
latest and break build reproducibility, so the script treats it as an error and
aborts rather than falling back. A scoped name without a version
(`@openai/codex`) is correctly detected as unpinned — the leading `@`
of the scope is not mistaken for a version separator. A missing, empty, or
comment-only manifest likewise aborts.

The file is read relative to the *script's* directory rather than the current
one, so the pins apply in runtime-only mode too (see below).

Preflight: the script exits non-zero if `node` or `npm` is missing, then prints
the resolved versions. Install goes into npm's global prefix when
`<prefix>/lib/node_modules` is writable, otherwise into `--prefix "$HOME/.local"`
(bins land in `~/.local/bin`) so `npm install -g` never needs `sudo`. It warns
when `~/.local/bin` is not already on PATH. A single `npm install -g --force`
covers CLI and ACP packages. Pi extensions are skipped when the exact pinned
source is already present in `pi list`, keeping re-runs idempotent; the
compatibility transform is still checked and applied so existing VMs receive
the recovery fix. The installer runs `npm ci`, `npm run build`, and `npm pack`
in the vendored `pi-acp/` source directory during a checkout install. In an
image install it uses the staged `pi-acp-package.tgz`.

The managed runtime extension owns Trustant-specific execution policy. Its
`message_update` hook detects four repeated normalized 32-word windows inside
one assistant response, calls upstream Pi's `ctx.abort()` for that active run,
and replaces the finalized assistant message with an explicit error. Detection
resets for every assistant response and deliberately imposes no global
provider-step or turn budget, so healthy long-running sessions remain valid.

## Phases 2 and 3 — build and install

The two phases are gated independently, which is what allows the portable
deployment above:

| In the working directory | Phase 2 (build) | Phase 3 (install) |
|---|---|---|
| `package.json` + sources | builds the bundle | installs what it built |
| prebuilt `dist-bin/truacp.cjs` only | skipped | installs the prebuilt bundle |
| neither | skipped | skipped — agents only, exit 0 |

The build check uses the *current* directory. From the Trustant root, run
`(cd acp && ./setup.sh)` to build in the TruACP source directory.
The bundle lookup prefers the
*script's* directory (`<script dir>/dist-bin/truacp.cjs`, then
`<script dir>/truacp.cjs`) before the current one, so a copied-out three-file set
installs correctly no matter where it is invoked from. With neither sources nor a
bundle, the script exits 0 after phase 1 — the runtime-only mode for image layers
that need the agents but not the server.

With a `package.json` present, phase 2 runs `npm ci` (falling back to `npm
install`), then `npm run build:web` and `npm run build:server`. Phase 3 then
installs, producing:

| Path | What |
|---|---|
| `~/.local/lib/truacp/truacp.cjs` | the bundled server, web UI embedded |
| `~/.local/bin/truacp` | launcher shell script |
| `~/.local/bin/trustant-acp` | the same launcher, long name |

**The launchers are portable shell scripts, not compiled binaries.** Each is a
four-line `#!/bin/sh` wrapper that does `exec node <bundle> "$@"`, forwarding all
flags (`--port`, `--dir`, `--config`, …). They are architecture-independent, so
the same file works wherever `node` is on PATH — which is what lets the Trustant
Docker image install them without shipping a platform-specific executable. The
only checked build artifact is `dist-bin/truacp.cjs`; launchers exist only in
the installation prefix generated by `setup.sh`.

Note that esbuild's own executable is platform-specific, so phase 2 must use
dependencies installed for the machine performing the build. Development setup
builds inside `trudev`; `image.sh` installs dependencies and builds on its host,
then stages the portable JavaScript bundle.

`set -eu` is in effect, so any failing step aborts the script.

## What it does *not* do

API keys are not handled here. Set them in `.env` (copy from
[.env.example](.env.example)): `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`,
`PI_API_KEY`.

## Next steps

```bash
truacp --port 4096 --dir /path/to/app     # the installed launcher
npm run serve                             # or run from source
```

## Where it runs

Anywhere `node`/`npm` are on PATH — the host machine, inside the `trudev` Lima
VM, or a Docker build layer.
