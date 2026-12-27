# Repository-root `setup.sh`

This specification defines the repository-root `setup.sh`. The script recreates,
inside a supported Ubuntu development
target, the same environment that `image/Dockerfile` builds, so that `./run.sh`
can be run with all MCP servers and references ready. Supported targets are the
Ubuntu `trudev` Lima VM created by `./start.sh`, a native Debian 12+ or Ubuntu
24.04+ host initialized by the same `./start.sh` (see [start.md](start.md)), and
Ubuntu on WSL — each with local k3s, passwordless sudo, and systemd enabled.
At startup setup.sh repeats start.sh's distribution check (Debian 12+ or Ubuntu
24.04+, from `/etc/os-release`; issue #234) and aborts on anything older.

setup.sh runs INSIDE the VM, as the mirrored guest user (the macOS user that
`start.sh` recreated in the VM with the same UID + passwordless sudo). `start.sh`
invokes it automatically after provisioning (`limactl shell --workdir "$PWD"
trudev ./setup.sh`), so the normal flow is just `./start.sh` on the host; you can
also run it manually via `./scripts/ssh.sh ./setup.sh` or from a login shell in the VM
(`limactl shell trudev`). It is idempotent — re-runs just verify. The repo is
virtiofs-mounted at its host path and is writable by this user.

`start.sh` allocates 60 GiB to a new `trudev` instance. This is the minimum
supported development capacity for the local k3s service images, containerd
snapshots, and repeated Trustant image imports without the known 40 GiB
DiskPressure failure. Existing larger instances are left unchanged.

On WSL, run `setup.sh` manually as the Linux development user. The repository
should live in the WSL Linux filesystem, and `/etc/rancher/k3s/k3s.yaml` must
describe the k3s running in that same WSL instance. WSL remains an Ubuntu
local-k3s target, but service forwarding must be supplied explicitly with the
same pinned `kubefwd` used by `trudev`; repository setup must not rewrite the
Windows or Linux resolver configuration.

Under WSL, `setup.sh` removes the `/mnt/<drive>` entries from its own `PATH`
and warns. A distribution that appends the Windows `PATH` (the WSL default,
which `start.ps1` disables) would otherwise provision the Windows `npm`, `node`
and `go`, rewriting the Windows user's npm configuration.

Runtime tools are installed for the local user. npm global packages use the
setup-owned user prefix (default `~/.npm-global`), while uv tools, wrappers, and
the TruACP launcher remain under `~/.local/bin` and
`~/.local/lib/truacp`; Pi state remains under `~/.pi/agent`. The pinned
upstream Milvus CLI is a system prerequisite under `/opt/uv/tools` with entry
points in `/usr/local/bin`; `~/.local/bin/milvus_cli` belongs exclusively to
Trustant's per-app wrapper. `sudo` is otherwise limited to system packages and
system prerequisites (the guest user has passwordless sudo). npm global
installation never uses `sudo`. This mirrors the Dockerfile's per-user
(`trustant`) stages while keeping the wrapper boundary identical in Lima and
the image.

When I say add to the PATH, persist it for the bash login shell (the VM is
Ubuntu). Write the canonical PATH line to **both `~/.profile` and `~/.bashrc`**:
Ubuntu's stock `~/.bashrc` returns early for non-interactive shells, so a line
appended only there is dead code under `bash -lc` and `ssh <host> <cmd>` — the
failure mode where `pi`/`claude`/`codex` are installed yet "not found".
`~/.profile` is read by login shells regardless of interactivity; `~/.bashrc`
keeps the same ordering for interactive non-login shells.

If a check fails, abort and warn the user. A command that ends the script
without a check of its own is reported as `setup.sh stopped unexpectedly at line
N of FILE (exit CODE)`, without the command, which could be a line of `.env`. A
probe for something a new machine does not have yet must lead to its
installation, never end the script.

0. Read from image/Dockerfile the variables in the format

ARG <VARIABLE>=<VALUE>

and set the env vars

- OLLAMA_VERSION
- MILVUS_MCP_REPO
- MILVUS_MCP_REF

1. Ensure a proper .env exists, then load it.

There are three env sources: `.env.dist` (the portable template), `image/env`
(baked into the container image: HOME=/home/trustant, workspace under it, AIP at
api.nuvolaris.io), and the .env we generate here (the image layout, but rooted at
the guest user's own $HOME).

- If .env is ABSENT, create it from the .env.dist key set with in-VM values:
  - WORKSPACE_DIR=$HOME/workspace
  - WORKBENCH_DIR=$HOME/workbench          (absolute, under the guest $HOME, as in
    .env.dist, so the checks below and run.sh hold regardless of cwd)
  - OLLAMA_ENDPOINT=http://localhost:11434
  - OPENAI_BASE_URL=http://localhost:11434/v1
  - OPENAI_API_KEY=dummy
  - AIP_REGISTER_URL=https://api.nuvolaris.io/_register
  - AIP_BASE_URL=https://api.nuvolaris.io/api/v2/
    Use the PROD api.nuvolaris.io endpoints, NOT .env.dist's localhost:8080: the
    ai-proxy is not part of the local k3s cluster and nothing serves it on
    localhost:8080 in the VM. Both image/env and the repo's in-VM .env use
    api.nuvolaris.io. (A user running a local ai-proxy can override afterwards.)
  - GIT_USER=TrustantUser
  - GIT_EMAIL=noreply@example.com
- If .env is PRESENT, do NOT overwrite it — validate it as before: every key in
  .env.dist must be set (no empty value, no leftover <placeholder>), warn/abort on
  any missing. A value is read as the shell reads it: the last line of a key
  counts, and nothing, `""`, `''` or `<placeholder>` (quoted or not), alone or
  before a comment, is not set (see [0-preflight.md](0-preflight.md)).
- Then `mkdir -p "$WORKSPACE_DIR"` and `mkdir -p "$WORKBENCH_DIR"`, load .env with
  the bash loop, and confirm both dirs exist (they now will).

2. check ops is in the path and that it resolves the Trustant task source

Check the current PATH first, then `~/.local/bin` for an existing `ops`. If it is
absent, download `https://n7s.co/get-ops-tru` over HTTPS and run it only after a
successful, nonempty download. Setup reports download and installer failures
separately. Add `~/.ops/linux-<arch>/bin` to PATH for the tools `ops` installs.

Use `get-ops-tru`, NOT `get-ops`. They are different installers: `get-ops`
resolves `apache/openserverless-task` and the Apache CLI build, while
`get-ops-tru` resolves `trustable-ai/openserverless-task` and the Trustant CLI
build. Installing the wrong one is how a machine ends up on the upstream fork.

Do NOT export OPS_REPO or OPS_BRANCH around the install. The source is wired
into the binary; both variables are obsolete and still override that default, so
setting them is what silently points ops at the wrong fork.

Then assert `ops -info` reports

OPS_REPO: https://github.com/trustable-ai/openserverless-task

and fail otherwise. The check is against the wired-in source, not against a
Dockerfile ARG. Fail with the same remediation when OPS_REPO or OPS_BRANCH is
found set in the environment at all — that is the exact misconfiguration this
guards, and it would otherwise make the assertion above pass or fail for the
wrong reason.

The downloaded tasks only serve the installation; the server runs the copy in
`oplugins/` ([start.md](start.md)).

3. Add to the path ~/.ops/linux-<arch>/bin (<arch> from dpkg --print-architecture:
arm64/amd64) and ensure the pinned uv. When `~/.local/bin/uv` is missing or
reports another version, install it for the user:

curl -fsSL https://astral.sh/uv/0.13.16/install.sh, run with UV_INSTALL_DIR="$HOME/.local/bin" INSTALLER_NO_MODIFY_PATH=1

The script is downloaded in full and run only if its SHA-256 is
`dfc0f16c69c46a5c94a153d6f77c36705a272dbb98b0ec6ce5dcfc0d6bf3742a`; it installs uv
0.13.16 and checks the SHA-256 of the archive. `image/Dockerfile` installs the
same version: update version and hash in both files together.

Only `~/.local/bin/uv` is checked: `ops` ships an older uv of its own in
`~/.ops/linux-<arch>/bin` (`oplugins/prereq.yml`), which stays untouched, and
any uv on PATH would otherwise hide a version bump. `~/.local/bin` is then put
first on PATH, and setup fails unless the uv found on PATH reports the pinned
version. On a new machine the file does not exist: that is the normal case.

4. if g is not in the path, install it — even when another `go` (apt,
/usr/local/go) is already on the path; g's toolchain is prepended so it wins:

curl -fsSL https://raw.githubusercontent.com/voidint/g/v1.8.0/install.sh

The script is downloaded in full and run only if its SHA-256 is
`64ea76acb557bbf77bbd2b0a14aacebe24a45a9c5d2a3f11c5d3aa42299d6cdf` (tag v1.8.0,
which installs g 1.8.0); update tag and hash together.

Source `~/.g/env` first when it already exists, restoring both `~/.g/bin` and
the active Go toolchain to `PATH`, then activate the Go release named by the `toolchain` directive in `go.mod`
(falling back to the `go` directive when there is no `toolchain` line).
Repeated setup runs must not reinstall `g` or report it missing merely because
a non-interactive Lima/WSL shell did not inherit its environment.

add the Go install bin dir to the PATH (GOBIN if set, else `go env GOPATH`/bin),
then install air (go install github.com/air-verse/air@v1.67.4)

then install license-eye, the Apache skywalking-eyes license-header tool, at a
pinned version (go install
github.com/apache/skywalking-eyes/cmd/license-eye@v0.9.0). Setup checks the
installed Go module version and installs the pin when it differs. It enforces the AGPL
headers declared in `.licenserc.yaml`: `license-eye header check` reports files
missing a header, `license-eye header fix` adds one. The version is pinned
rather than `@latest` because the header recognition pattern changes between
releases, which would rewrite files that already carry a valid header.

5. if npm is not on the path, install Node 24 via NodeSource (matching the
Dockerfile; node may already be present from the VM package):

Setup does not run the NodeSource `setup_24.x` script. It downloads
`https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key`, accepts it only if
its fingerprint is `6F71F525282841EEDAF851B42F59B5F99B1BE0B4`, stores it in
`/etc/apt/keyrings/nodesource.gpg`, writes
`deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_24.x nodistro main`
to `/etc/apt/sources.list.d/nodesource.list`, then runs `apt-get update` and
`apt-get install -y nodejs`. `gnupg` is installed first when `gpg` is missing.

After npm is available and before any global npm installation, repository-root
`setup.sh` owns one npm-prefix policy:

- use `NPM_CONFIG_PREFIX` when explicitly supplied and compatible;
- otherwise preserve the current `npm config get prefix` when it is an absolute,
  writable directory owned by the current user;
- otherwise default to `$HOME/.npm-global`;
- create `<prefix>/bin` and `<prefix>/lib/node_modules` without sudo;
- export `NPM_CONFIG_PREFIX=<prefix>` and prepend `<prefix>/bin` to the current
  setup process PATH;
- persist the prefix with `npm config set ... --location=user`;
- persist the PATH through the canonical PATH line written to both `~/.profile`
  and `~/.bashrc`. Repeated setup runs must not duplicate that line in either
  file.

An explicitly configured prefix that is relative, owned by another user, or
not writable without privilege is incompatible and falls back with a warning to
`$HOME/.npm-global`. `acp/setup.sh` consumes this exported/configured
prefix; it does not own another persistent default in the repository-root flow.
The image build remains reproducible: it invokes the same nested installer as
the image build user and uses that build context's writable npm prefix.

## OpenServerless shell prompt

`setup.sh` installs the OpenServerless `~/.bash_aliases` (prompt and aliases)
only inside the Trustant VMs: the WSL distribution named `trudev`
(`WSL_DISTRO_NAME=trudev`) or the Lima guest (`/mnt/lima-cidata` present and a
hostname containing `trudev`). On a native Ubuntu host it leaves
`~/.bash_aliases` untouched.

6. ensure $HOME/.local/bin is the first entry in the path and warn if not. The
selected npm `<prefix>/bin` must also be present before npm-installed commands
are verified.

7. check you can reach OpenWhisk.

locate the <apihost>:

- first reading the env variables OPS_APIHOST/APIHOST/TRUSTANT_DEFAULT_APIHOST if
  defined (prefer whatever the in-VM ops is already configured with — the package
  may set OPS_APIHOST)
- otherwise use http://miniops.me

Inside the VM you talk to traefik on :80 directly, which matches the *.miniops.me
ingress hosts. Do NOT use the host-side <ip>.nip.io:8080 reverse proxy from
start.sh — that exists to serve the macOS host, not the VM.

verify curl -sL <apihost>/api/info | jq .description returns OpenWhisk

8. Select the Kubernetes client and extract the kubeconfig for ops from the
LOCAL k3s (no ssh, no IP rewrite — `127.0.0.1` in k3s.yaml is already correct
inside Lima or WSL).

Prefer a standalone `kubectl` when present; otherwise use the client guaranteed
by the Trustant package as `k3s kubectl`. Abort with a clear error if neither
exists. All subsequent commands must use that selected client with
`KUBECONFIG=~/.ops/tmp/kubeconfig`; do not invoke an assumed standalone
`kubectl` directly.

mkdir -p ~/.ops/tmp
sudo cat /etc/rancher/k3s/k3s.yaml > ~/.ops/tmp/kubeconfig
chmod 600 ~/.ops/tmp/kubeconfig

Only do this if ~/.ops/tmp/kubeconfig is missing or invalid (the package may
already have wired ops). sudo is passwordless for the guest user.

After writing the file, wait for `/readyz` and show the real client/API error if
the local cluster does not become ready. Do not hide a missing executable or
connection error behind a generic CoreDNS message.

After kubeconfig is valid, do not modify resolver configuration or restart
resolver services. Processes outside the cluster reach service names through
the single namespace-wide `kubefwd` process owned by repository-root `run.sh`.
The `trudev` and native-Linux provisioning paths both install the pinned
forwarder through repository-root `start.sh`; WSL must provide that same
executable before `run.sh` starts.

9. check you have administrative power
ensuring `ops admin listuser` does not return error

10. check the CLI tools the image ships are available; install any that are
missing (apt via passwordless sudo, the pinned upstream Milvus CLI via uv):

- psql       (postgresql-client-16). When the distribution has no candidate
  for it (Debian 12 ships only 15), setup.sh first adds the PostgreSQL apt repo
  idempotently: the key `ACCC4CF8.asc` into
  `/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc` and
  `/etc/apt/sources.list.d/pgdg.list` with
  `deb [signed-by=…] https://apt.postgresql.org/pub/repos/apt <VERSION_CODENAME>-pgdg main`,
  installing `curl ca-certificates` if missing. Ubuntu 24.04 needs no repo.
- redis-cli  (redis-tools)
- rclone
- lsof, required by Trustant's orphaned TruACP/Vite listener recovery
- milvus-cli 1.2.1, installed globally with its upstream entry points under
  `/usr/local/bin`
- GitHub CLI 2.107.0, installed from the official Linux tarball under
  `/usr/local/bin/gh`

(uv itself was ensured in step 3. There is no `/opt/homebrew` in the VM.
`~/.local/bin/milvus_cli` is reserved for the configured Trustant wrapper
generated at app launch; setup must not place the upstream executable there.)

The GitHub CLI release is owned by `GH_VERSION`, `GH_SHA_AMD64`, and
`GH_SHA_ARM64` in `image/Dockerfile`. Setup reads those exact values, selects
only amd64/arm64, verifies the archive SHA-256 before extraction, and rejects a
different installed version instead of accepting a floating distro package.
The CLI is only a runtime dependency at this stage: setup does not authenticate
an account and never reads a developer machine's normal `~/.config/gh`.

11. Install the pinned Pi coding-agent toolchain.

- Read literal npm install specifications from `acp/pi.version`,
  ignoring comments and blank lines.
- Reject any entry without an explicit version separator; setup must never
  resolve a floating Pi CLI or extension.
- Install the complete list globally under the selected user-owned npm prefix
  and verify the upstream Pi CLI plus the other provided agent CLIs (`pi`,
  `claude`, and `codex`) are on `PATH`.

Do not install OpenCode, use `https://opencode.ai/install`, or replace the
checked-in Trustant ACP adapter with a public unpinned package.

12. install in ~/.local/bin the mcp servers for openserverless, redis,
milvus, postgres, and s3 (never MongoDB, issue #230) using the same procedure in image/Dockerfile
(do not use `/opt/uv/*` vars and install everything for the local user).

The python-based mcp servers (postgres, redis, milvus) are installed with uv,
pointing the tool bin dir to ~/.local/bin:

```
for tool in \
    postgres-mcp==0.3.0 --with 'mcp<2' --overrides <(echo pglast==7.21) \
    redis-mcp-server==0.5.1 --with 'mcp<2' \
    git+https://github.com/trustable-ai/mcp-server-milvus.git@a7e624f3057a0d739528bca3ed92504943224ceb --with 'mcp<2' ;
do
    env UV_TOOL_BIN_DIR="$HOME/.local/bin" uv tool install --python 3.12 $tool
done
```

`postgres-mcp`, `redis-mcp-server`, and `mcp-server-milvus` must all be
constrained to the 1.x MCP SDK. They declare an open (or absent) upper bound
(`mcp[cli]>=1.5.0` / `>=1.9.4`) but still import `mcp.server.fastmcp`, which mcp
2.x renamed to `mcp.server.mcpserver`. Unconstrained, uv resolves mcp 2.x and
each server dies at import; the launcher sees only the stdio pipe close and
reports `-32000: Connection closed`, which surfaces to the user as a silent
"7/9 servers connected".

Pin the interpreter to 3.12 for the same class of reason: `postgres-mcp`
requires `pglast==7.2.0`, which publishes no cp313 wheel, so a host whose
default interpreter has moved to 3.13 silently resolves an incompatible pglast
and fails with `cannot import name 'parse_sql' from 'pglast'`.

`postgres-mcp==0.3.0` hard-pins `pglast==7.2.0`, but pglast 7.0–7.19 were
deleted from PyPI, so that pin is unresolvable. Install it with a uv overrides
file containing `pglast==7.21` (same 7.x / PG17 API; `postgres_mcp` imports and
`parse_sql` works). Drop the override once a postgres-mcp release no longer pins
a deleted pglast (issue #24).

Because uv identifies tools by package name, an environment already holding the
unconstrained resolution stays "already installed" and never re-resolves against
these constraints; install both with `--force`.

After installing, verify each uv-managed Python MCP server can be imported
(`<uv tool dir>/<tool>/bin/python -c "import <module>"` for `postgres_mcp`,
`src.main`, and `mcp_server_milvus`) and fail setup when one does not. An
import-time break is otherwise invisible at setup time and only appears later as
a reduced server count inside the agent runtime.

Install the checked-in `image/redis-mcp` as
`~/.local/bin/trustant-redis-mcp` after the pinned upstream Redis server.
Launch selects this Trustant wrapper and passes the application prefix only
through the private managed MCP environment. The wrapper must fail closed on
an absent/invalid prefix or an unreviewed tool and must match the production
image byte-for-byte.

The Milvus MCP source and commit are declared by
`MILVUS_MCP_REPO`/`MILVUS_MCP_REF` in `image/Dockerfile` and consumed by both
the image and this development setup. Use the Trustant fork at the exact
checked-in commit; never install its floating `main` or fall back directly to
the `zilliztech` upstream URL. On an existing VM, inspect uv's
`mcp-server-milvus/uv-receipt.toml`; if either repository or revision differs,
force-reinstall the pinned specification and verify the resulting receipt.
Package-name-only “already installed” output is not sufficient evidence because
it can leave an executable created from the previous upstream source.

Package the vendored repository `mcp/` directory and install that tarball with
npm (global, under the selected user-owned npm prefix), then remove the MongoDB
MCP server an older setup may have installed: Trustant never uses MongoDB
(ported from upstream trustant/trustant#230), and a missing package is not an
error:

```
pack_dir=$(mktemp -d)
(cd mcp && npm pack --pack-destination "$pack_dir")
npm install -g --allow-scripts=esbuild tsx@4.23.16 "$pack_dir"/openserverless-mcp-*.tgz
npm uninstall -g mongodb-mcp-server || true
```

`--allow-scripts` approves, by name, the one dependency install script of this
install (esbuild under tsx), so npm 11 prints no `npm warn install-scripts`
notice for it; update the list when an install prints that notice again (see
docs/development-setup.md). The `npm warn using --force` line comes from the
deliberate `--force` of the pi toolchain install.

Do not install OpenServerless MCP directly from GitHub in development: that
would overwrite Trustant's checked-out protocol-error, secret, and connector
fixes whenever `run.sh` recreates the environment. Verify that the installed
source contains the local `secret-unbind` registration.

The VM development packages also include `python3-pytest` and
`python3-dotenv`, matching generated application tests without requiring the
assistant to modify the system Python environment during a session.

Pack `react-mcp/` and install the resulting `trustant-react-mcp` package
plus `tsx` under the selected npm prefix. The React MCP is a read-only deterministic
validator and is separate from optional Agentic React. Setup must verify that the
managed MCP command resolves on PATH before completing.

The S3 MCP is downloaded as a release binary and installed behind the repo's
Python wrapper (image/mcp-s3), exactly as the Dockerfile does: the release binary
becomes mcp-s3-real, and the wrapper is installed as mcp-s3 (it blocks the
list_buckets tools and normalizes empty bucket lists, delegating to the adjacent
mcp-s3-real in the local bin directory). The installed version and checksum are
recorded in `.mcp-s3-real.pin` next to it, and the download is skipped only when
that file matches the current pin, so a version bump reaches existing machines:

```
export VER=1.3.0 ARCH="$(uname -m | sed -e s/x86_64/amd64/ -e s/aarch64/arm64/)" OS="$(uname -s | tr A-Z a-z)"
# version and checksum: the MCP_S3_* ARGs of image/Dockerfile
curl -fsSL -o "$ARCHIVE" https://github.com/txn2/mcp-s3/releases/download/v${MCP_S3_VERSION}/mcp-s3_${MCP_S3_VERSION}_${OS}_${ARCH}.tar.gz
echo "${MCP_S3_SHA}  ${ARCHIVE}" | sha256sum -c -
tar -C "$HOME/.local/bin" -xzf "$ARCHIVE" mcp-s3
mv "$HOME/.local/bin/mcp-s3" "$HOME/.local/bin/mcp-s3-real"
install -m 0755 image/mcp-s3 "$HOME/.local/bin/mcp-s3"
```

The Go server writes each app's `.mcp.json` referencing these servers by command
name (mcp-s3, postgres-mcp, trustant-redis-mcp, mcp-server-milvus,
openserverless-mcp), so "MCP ready" means all of them resolve
on the guest's PATH.

13. Build and install TruACP/Pi from the vendored `acp/` directory.

From the repository root, run `(cd acp && ./setup.sh)`. The installer verifies
and installs the pinned Pi runtime packages from npm, builds the vendored
`acp/pi-acp/` adapter, builds the TruACP bundle, and creates
`~/.local/bin/truacp`. Verify
that `pi`, `pi-acp`, and `truacp` resolve from the guest PATH. Do not install an
OpenCode runtime or `@opencode-ai/plugin`: issue #51 is a hard Pi cutover.
The installer registers the pinned `pi-mcp-adapter` without patching it: the
pinned version recovers an expired Streamable HTTP session natively, and a new
pin must repeat that check.
It then adds `-builtin:mcp` and `-builtin:codemode` to `extensions` in Pi's global
`settings.json`, keeping every other setting and entry (see [pi.md](pi.md)). A
file that is not valid JSON, or whose `extensions` is not a list, is a setup
failure and is left as it is.
After the global install, setup also adds `"session usage limit"` to the
non-retryable limit patterns of every `@earendil-works/pi-ai` copy at the pinned
version, so an exhausted Ollama Cloud session (HTTP 429, issue #206) is not
retried while other 429 responses still are. The transform is idempotent and a
missing or duplicated anchor is a setup failure.
The same setup installs the reviewed issue #57 extension at
`~/.local/lib/truacp/extensions/trustant-runtime.ts`. A missing extension is
a setup failure because managed Trustant must not start an unguarded Pi
session. Standalone TruACP does not load this extension unless the host selects
it through the typed launch contract.

This is the "references ready" prerequisite. Ensure the persisted PATH (written
to both `~/.profile` and `~/.bashrc`, see above) matches the image ordering,
including the selected npm prefix bin and the Go bin dir (GOBIN/GOPATH-bin), so
a fresh login shell finds npm-installed commands and air. Because a user can invoke `run.sh` immediately after `setup.sh` from the
same shell, `run.sh` must also recover the persisted npm prefix itself, prepend
`~/.local/bin:<npm-prefix>/bin`, and fail before launch unless both `pi` and
`pi-acp` resolve:

~/.local/bin:<npm-prefix>/bin:~/.ops/linux-<arch>/bin:<go-bin>:/usr/local/bin:/usr/bin:/bin

Note (no action needed): per-app `AGENTS.md`, `.openserverless-contract.md`,
and `.mcp.json` are written at launch by the Go binary, which also links
`CLAUDE.md` to `AGENTS.md` and `.claude` to `.agents`. There is no
project-local `opencode.md`. Skills come from
OPS_SKILLS (default `trustable-ai/skills`, installed at launch by `skills.go` from the bundled `skills/` copy; other sources are cloned);
setup does nothing for these, but they are covered when an app is launched.

## Upstream Pi setup contract (#71)

Clean `trudev` setup uses the upstream Pi package pins from `acp/pi.version`
and verifies their registry integrity against `acp/pi.integrity`.
