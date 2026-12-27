# Build Scripts

`build.sh` is the entrypoint for building the full Trustant image, on both the
macOS Trustant VM and the Linux k3s server. There is no separate server script:
the host is detected from the presence of
`~/Library/Application Support/Trustant/id_ed25519` and `current.ip`.
`hotfix.sh` is the fast path for changes that do not need the expensive image
stages rebuilt — see [Hotfix builds](#hotfix-builds).

Both scripts take the same modes. **A bare invocation prints help and builds
nothing**, so neither can start a 20-minute build or a cluster rollout by
accident:

| Mode | `build.sh` | `hotfix.sh` |
|---|---|---|
| *(no args)* | help, plus the current tag and a `git push origin <tag>` hint | same, keyed on the `-<n>` tag shape |
| `--build [--no-deploy]` | full image, ship, `ops truinst trustant redeploy` | thin layer, ship, StatefulSet patch + rollout |
| `--buildx` | both arches, multiarch build, push to the registry (CI) | same, thin layer |
| `--tag` | tag + `opsroot.json` + commit; builds nothing | tag only; builds nothing |

`--no-deploy` is an optional **second** argument to `--build`: build the image
and stop, shipping nothing and deploying nothing. It is rejected with a usage
error on `--tag` (which builds nothing) and `--buildx` (which never deploys)
rather than silently ignored. `TRUSTANT_BUILD_SKIP_DEPLOY=1` remains honoured
for compatibility but is no longer the documented form.

`host_arch` and `write_build_txt` are shared: both scripts source
`scripts/build-common.sh`, which only defines them. `write_build_txt` takes the
tag and writes the `Version`, `Build`, `Branch` and `Stream` lines of
`_build.txt`; the version is `version.txt` unless the caller passes one, as
`build.sh` does with the value it read at start.

`build.sh --build`, on every host:

1. refuses a working tree with uncommitted changes (the tag must describe a
   committed tree), then computes the tag
2. **writes the image tag into `oplugins-truinst/opsroot.json`** via `jq`
  (`config.images.trustant`), together with the version as
  `config.version.trustant` (the legacy `config.trustant` block is dropped):
  `version.txt` must match
  `v<major>.<minor>(<letters>|.)<patch>` (else the build fails before any tag
  is touched) and is stored normalized to `v<major>.<minor>.<patch>`, e.g.
  `v1.0beta1` → `v1.0.1`; the image tag keeps the raw value. Then it
  commits **only `opsroot.json`** (author from `GIT_USER`/`GIT_EMAIL` in `.env`
  when set, passed per command and never written to the Git config), so the
  deployment plugin always records the image just built; a failed commit fails
  the build. Only then does it **delete every existing build tag**, create the
  new one on the build commit, and write `_build.txt`
3. builds the Go binary for the **host architecture** (a single-arch local image
   never uses the other binary; `--buildx` is where both are built)
4. builds the container image through `image/image.sh`
5. makes the image reachable by the cluster
6. deploys with `ops truinst trustant redeploy`
7. prints the URL of the deployed UI. Nothing in this step can fail the build.
   - **real cluster**: `<scheme>://trustant.<domain>/`, from the cluster's
     `apihost` annotation — the host the plugin's ingress uses
   - **dev cluster** (apihost `miniops.me`, which resolves to `127.0.0.1`, or
     apihost unreadable): `http://trustant.<ip>.nip.io:8080/`, the host-rewrite
     proxy `start.sh` deploys. `<ip>` is the first of: the Mac support dir's
     `current.ip`, the XDG `current.ip`, the `lima0` interface (never `eth0`,
     Lima's NAT-only address). With no `<ip>` it falls back to the apihost URL.

Only step 5 differs by host. On the macOS VM the cluster lives inside the VM
and cannot see the local image store, so the image is exported and piped over
ssh into the VM's containerd (preceded by `ops truinst trustant undeploy` and
`k3s ctr images prune --all`, which frees the old image so the VM's small disk
can reclaim it). On the k3s server, an image built by nerdctl is already in the
`k8s.io` namespace the kubelet reads and nothing is done; if Docker built it,
it is imported with `save ... | sudo -n k3s ctr images import -`.

Deployment is always `ops truinst trustant redeploy`, which is `undeploy` +
`deploy`; `deploy` reads the image from `opsroot.json`. The StatefulSet is
never patched directly with `kubectl set image`. `deploy` returns once Trustant
answers on port 8910 of `trustant-0` (at most 15 minutes): the pod is ready
minutes before its start script launches the services. `undeploy` removes only
what `deploy` creates; Tika belongs to the installer, which runs the `tika` task.

`ops truinst trustant doctor` checks the runtime: the workspace owner, the pod,
the service, the ingresses, the ingress controller the `ingress` task wrote them
for (Traefik, or nginx with the installer's catch-all), Ollama (the k3s service
`openserverless/ollama`, or else an answer at the `OLLAMA_ENDPOINT` of the
runtime, read from its `.env` without sourcing it: the last line, less a comment,
quotes and spaces; variables in it are not expanded) and the absence of the k3s HTTP/HTTPS block.

`--no-deploy` stops after the image build, leaving the tag, `_build.txt` and the
`opsroot.json` update in place.

`build.sh --buildx` is the CI path. It takes the tag from `GITHUB_REF`, and
**never tags, commits or writes `opsroot.json`**: CI runs on a detached checkout
of an already-pushed tag, so creating a tag there is meaningless and a commit
would be orphaned. It writes `_build.txt`, compiles both arches, stages
`trustant.json` and the legal texts and calls `image/image.sh "$TAG" --push`.
CI runs it in two halves around the registry login: `build.sh --buildx --stage`
does all of the above but calls `image/image.sh "$TAG" --stage`, which stages
the build context (including the host-side `npm ci` in `acp/` and
`acp/pi-acp/`) and leaves it in `image/`; `build.sh --buildx --push-staged`
compiles nothing and calls `image/image.sh "$TAG" --push-staged`, which checks
the staged context, builds both arches and pushes. So no registry credential is
on disk while third-party npm lifecycle scripts run. A plain `--buildx` still
does both in one go for a developer machine.

`image/image.sh` decides between a local single-arch build and a multiarch
registry push from that explicit `--push` (or `--push-staged`) argument, not by
sniffing `GITHUB_ACTIONS`: the caller knows which it wants. `--stage` needs the
tag and keeps the context; every other mode removes it on exit, also on
failure.

Note that updating `opsroot.json` only records the tag in the working tree.
`oplugins-truinst/` is a normal directory of this repository (formerly a
release-repository gitlink), so the file ships with the commit that `publish.sh`
pushes; there is no separate plugin-repo push and no `patches/` directory. The
`truacp-ing` and `vite-ing` ingresses forward to port 8910 so the Trustant server
checks the host session (spec/authentication.md) instead of exposing TruACP on
4096 and Vite on 5173 directly; that
change lives directly in `oplugins-truinst/trustant/{ingress.md,nginx.yaml,traefik.yaml}`.

## Container runtime

The build scripts source `image/runtime.sh`, which selects the container
runtime once so both scripts agree on binary, socket and namespace. Docker
is preferred when installed; otherwise `nerdctl` is used, addressed at k3s'
containerd socket (`/run/k3s/containerd/containerd.sock`) in the `k8s.io`
namespace, starting `buildkit.service` if its socket is missing. Override with
`TRUSTANT_CONTAINER_RUNTIME=docker|nerdctl`; the socket and namespace are
overridable with `TRUSTANT_CONTAINERD_ADDRESS` and
`TRUSTANT_CONTAINERD_NAMESPACE`. Multi-platform builds use `docker buildx`,
while nerdctl takes `--platform` on plain `build`.

`image/image.sh` builds the whole of `image/Dockerfile` in a single pass. There
is no base/current split: the former hash-tagged base image plus `FROM base`
layer only worked under Docker, whose builder shares Docker's image store.
buildkit — which nerdctl drives — resolves `FROM` against its own cache and the
registry only, so it could not see a base image that had just been loaded into
containerd. The builder's layer cache already keeps unchanged base stages from
being rebuilt, so the split bought nothing that cache does not.

It stages `openserverless-mcp` from the vendored
`mcp/` directory, the local deterministic React MCP source, and the
TruACP runtime artifacts:
`setup.sh`, `pi.version`, `pi.integrity`, `dist-bin/truacp.cjs`,
`pi-acp-package.tgz`, `extensions/trustant-runtime.ts`, and
`extensions/requirements.txt`. The host builds the TruACP bundle and installs
dependencies, tests, builds, and packs the adapter from `acp/pi-acp/`.
It also stages the tracked files of `oplugins/`, the `ops` tasks that the image
runs (`OPS_ROOT`, see [start.md](start.md)).
The complete sources and `node_modules` must never enter the Docker build context
or an image layer. The staged runtime identities and content hashes are logged
for provenance; because they are part of the build context, any runtime or
adapter change invalidates the builder's layer cache and
rebuilds the affected stages.

The issue #57 extension is a separately loaded, versioned runtime artifact. It
must be staged beside the matching TruACP bundle and pinned `pi-acp` package.
The image must not restore the former `trustant-guardrails.ts` placeholder or
claim policy capabilities beyond those documented in
[trustant-pi-runtime.md](trustant-pi-runtime.md).

TruACP lives in this repository under `acp/` (with its pi-acp adapter under
`acp/pi-acp/`); it is no longer a Git submodule, so the repository commit pins
it. Trustant builds must consume that checked-out revision and must not download a floating TruACP source archive or
depend on another developer worktree. The host build produces the portable
JavaScript bundle. The Docker build runs the staged `setup.sh` to install that
bundle and the upstream npm Pi packages pinned by
`acp/pi.version` after verifying them against `acp/pi.integrity`. OpenCode is not
built or installed.

The Lima `setup.sh` development path mirrors the image: it builds the checked-out
TruACP source, installs the pinned Pi toolchain, builds the same nested
`pi-acp` fork, and packages the local OpenServerless/React MCP sources. It
installs the Milvus MCP from the exact
`MILVUS_MCP_REPO`/`MILVUS_MCP_REF` declared in `image/Dockerfile`; the checked-in
source is the `trustable-ai/mcp-server-milvus` fork and must not float or silently
fall back to the upstream repository. It must not install floating OpenCode,
public npm `pi-acp`, or OpenServerless MCP
sources, modify the VM DNS configuration, write
`systemd-resolved` drop-ins, or restart systemd services. Resolver policy is
owned by the prepared VM/k3s environment rather than repository setup. The
development setup verifies uv's installed Milvus MCP receipt and replaces a
same-name tool installed from an older source instead of accepting
package-name-only “already installed” output. The
upstream Milvus CLI is pinned and installed globally under `/usr/local/bin`;
`~/.local/bin/milvus_cli` remains reserved for the per-app configured wrapper.
Both environments install `lsof` explicitly because the shared TruACP/Vite
lifecycle uses it to reclaim listeners left without a valid process-group
marker; image behavior must not depend on an undeclared base-package accident.

Both environments also install the official GitHub CLI from the pinned
`GH_VERSION=2.107.0` Linux archive. The Dockerfile owns checked-in SHA-256 values
for amd64 and arm64; both the image and repository-root setup verify the
matching checksum before installing `/usr/local/bin/gh`. Builds never resolve a
floating GitHub CLI release or copy a host developer's GitHub configuration.

## Go directive and toolchain

`go.mod` declares `go 1.27` (language minimum) and `toolchain go1.27.5` (exact
release). CI reads both through `go-version-file`, which prefers the `toolchain`
line, and `setup.sh` installs the `toolchain` release. The `ops` builder in
`image/Dockerfile` pins `golang:1.27.5` with `GOTOOLCHAIN=local`; it builds the
OpenServerless CLI fork, not this module, so move it together with the
`toolchain` line. Native ARM64 execution is not verified by this decision.

The image builds its `ops` binary for Linux AMD64 and ARM64 from the Trustant
OpenServerless CLI fork. The Dockerfile pins the Go builder, verifies the fork
source archive, and verifies the module files after the go-git update. The
image also patches `ops` to leave the installed version marker intact when a
prerequisite installer fails. The binary embeds the Trustant task repository
and branch. Its task definitions
verify the Linux downloads of kubectl, kind, yq and Helm with architecture-specific
SHA-256 checksums before installing them.

The Ollama and mcp-s3 release archives are verified against the SHA-256 values
declared as `ARG`s in `image/Dockerfile`; update them together with the version.

The Ollama loader supplies the `ollama` binary, its CPU libraries, and the
`llama-server` executable to the runtime stage. Ollama starts that executable
when it loads a model.

Both environments install the same Trustant-owned Redis MCP stdio wrapper:
`image/redis-mcp` becomes `trustant-redis-mcp`, while the pinned upstream
`redis-mcp-server==0.5.1` remains its child process. The wrapper is part of the
image source context and clean VM setup payload; no build may substitute a
cached developer copy or bypass its fail-closed per-application namespace
policy.

Managed account state is runtime data under
`$WORKSPACE_DIR/.trustant/github`, not an image layer. The directory is on the
durable workspace mount in the pod and in `trudev`, so authentication survives
supported restarts while remaining isolated from the normal host account.

For the macOS Lima flow, `start.sh` only verifies the vendored `mcp/` sources on the host.
The TruACP and `pi-acp` source trees are already part of the Trustant checkout. A
worktree's `.git` file may point outside the single mounted directory, so
`setup.sh` consumes ordinary mounted files and must never require guest access
to the Git metadata that file points to. The same `setup.sh` supports Ubuntu under
Lima and WSL with local k3s without requiring guest access to Git metadata or
changing guest system services.

New `trudev` instances use a 60 GiB virtual disk. The local k3s service stack,
containerd snapshots, and repeated Trustant image imports exceed the safe
kubelet eviction margin of the former 40 GiB disk during normal development.
Existing instances may be enlarged further in place and are not reduced by
`start.sh`; recreating one must not regress to the smaller allocation.

`start.sh` also creates the `apihost-proxy` on port 8080, in the Lima VM and on
native Ubuntu and WSL2. It rewrites browser-visible `<label>.<ip>.nip.io` hosts
to the corresponding `<label>.miniops.me` host before forwarding to the
in-cluster Traefik service. This additional Nginx hop must forward WebSocket
`Upgrade` and `Connection` headers, disable request/response buffering, set no
limit on the request body ([18-shared.md](18-shared.md)), and use bounded
600-second proxy timeouts. Otherwise TruACP's `/ws` handshake becomes an
ordinary HTTP request, the UI stays idle even though Pi completes the prompt,
and `/ws` returns 404 instead of `101 Switching Protocols`.

`start.sh` also installs the pinned official Linux `kubefwd` archive in
`trudev`, selecting amd64 or arm64 and verifying a checked-in SHA-256 before
placing it at `/usr/local/bin/kubefwd`. Repository-root `run.sh` owns exactly
one namespace-wide forwarder for `openserverless`, excludes `trustant-svc`, waits
for bounded readiness, and cleans it with the normal development process trap.
This is a VM-host process only: production pods use native Kubernetes Service
DNS and never start `kubefwd`.

`run.sh` must also work from a fresh worktree where the ignored `_build.txt`
does not exist. Before starting Air it writes local development build metadata;
the macOS wrapper records the real host worktree branch, while direct Linux/WSL
runs use `TRUSTANT_BUILD_BRANCH` when supplied and otherwise report the
`development` fallback. It skips that regeneration only when HEAD is exactly on
a tag whose name already appears in `_build.txt`, so a run from the tagged
commit keeps -- and reports -- the release metadata it was built with (see
[run.md](run.md)). Release metadata remains owned by the build scripts.

## Build tags

A build tag is disposable: it marks the working tree that produced one image and
is superseded by the next build. So `build.sh`, `hotfix.sh` and `image/image.sh`
delete **every** existing build tag (`trustant_*`; `image.sh` also the date-only
tags it generates itself) before creating theirs, and the repo carries exactly
one. Every other local tag is left alone: the `vendor/*-baseline` tags keep the
former submodule commits reachable and `legal/upstream_compare.py` reads them.
A `TRUSTANT_BUILD_TAG` without the `trustant_` prefix is therefore neither
replaced by the next build nor picked up by `publish.sh`.

The deletion must be written as:

```bash
git tag -l "${KEY}_*" | xargs -r git tag -d
```

Not as `git tag -d "$(git tag)"`. The quoted command substitution passes the
whole list as a **single argument** with embedded newlines, so git reports
`tag 'a\nb\nc' not found` and a trailing `|| true` swallows the non-zero exit —
the script prints its usual output while deleting nothing, and tags accumulate on
every build (69 had built up before this was spotted). `xargs` splits on newlines,
and `-r` skips the call when there is nothing to delete, which keeps the first
build in a fresh clone from failing. `build_script_test.go` asserts the correct
form and rejects the quoted-substitution spelling.

This is not housekeeping. `.github/workflows/images.yml` triggers on
`push: tags: ['*_*_*']`, so each stale build tag that reaches the remote starts
its own container build: with 47 such tags present, one `git push --tags` queues
47 builds. `publish.sh` therefore pushes only the `$TAG` it selected (the most
recent `trustant_*`), never `--tags`, and the single-tag invariant above is
tested rather than left to the comment in the script.

Deleting local tags does not delete remote ones — `git push --tags` never
removes anything, so a tag that has already reached the remote stays until it is
explicitly deleted with `git push origin :refs/tags/<name>`. Deletion itself does
not trigger CI, which keys on tag creation. Tags that cannot match `*_*_*`
(`v0.3.14`, `v0.3.4-beta`, the old date-only ones) are inert and are kept as
release markers.

Build environment:

- `TRUSTANT_IMAGE`: image repository, default
  `ghcr.io/trustant/trustant`.
- `TRUSTANT_BUILD_TAG`: explicit image tag. If omitted, the tag is
  `<key>_<version>_<yy.jjj.HHMM>`.
- `TRUSTANT_HOTFIX_TAG`: explicit hotfix tag for `hotfix.sh --buildx`,
  overriding `GITHUB_REF`.
- `TRUSTANT_BUILD_SKIP_DEPLOY=1`: legacy equivalent of `--no-deploy`, still
  honoured but no longer the documented form.
- `TRUSTANT_MAC_SUPPORT_DIR`: location of the macOS Trustant VM credentials,
  default `~/Library/Application Support/Trustant`. Its presence is what
  selects the VM shipping path.

Publishing environment:

- `TRUSTANT_PUBLISH_BRANCH`: branch ref updated by `publish.sh`, defaulting to
  the current branch. Release branches can publish to `main` with
  `TRUSTANT_PUBLISH_BRANCH=main ./publish.sh`.
- `TRUSTANT_PUBLISH_REPO`: `<owner>/<repo>` whose Actions runs `publish.sh`
  watches, defaulting to the repository of the `origin` push URL (https, `ssh://`
  and `git@host:owner/repo` forms). Resolved before anything is pushed.

  `publish.sh` pushes once (HEAD and the build tag). `oplugins-truinst/` is part of this
  repository, so it no longer commits or pushes a second repository; a push to
  any other plugin repo requires explicit user authorization first.
Every build updates `oplugins-truinst/opsroot.json`, so the deployment plugin and
the running cluster always agree on which image was built. Recording the tag is
in the working tree; it is published with the commit that `publish.sh` pushes.

## Hotfix builds

Both `--build` and `--buildx` also stage `LICENSE`, `NOTICE` and `DEPS` with
`cp -v LICENSE NOTICE DEPS image/` (gitignored copies, like `image/trustant.json`);
`image/Dockerfile` copies them to `/usr/share/doc/trustant/`. See
[20-legal.md](20-legal.md).

`hotfix.sh` layers five sets of files onto the image already recorded in
`oplugins-truinst/opsroot.json` via `FROM <that image>`:

| Source (context `image/`) | Destination | Owner |
|---|---|---|
| `bin/trustant-$TARGETARCH` | `/usr/local/bin/trustant` | root |
| `start.sh` | `/usr/local/bin/start.sh` | root |
| `env` | `/home/trustant/.env` | `trustant:trustant` |
| `trustant.json` | `/home/trustant/trustant.json` | `trustant:trustant` |
| `LICENSE`, `NOTICE`, `DEPS` | `/usr/share/doc/trustant/` | root |

That set covers a Go change, a container entrypoint fix, a flag flip in `.env`
(e.g. adding the hidden `ENABLE_LICENSE` / `ENABLE_REGOLO` overrides) and a base-config change — none of which
need the MCP/TruACP stages rebuilt. Everything `image/image.sh` does before its
first `docker build` line (vendored source checks, `npm ci`/`build` for
TruACP in `acp/`, `npm ci` / `npm test` / `npm run build` / `npm pack` for the
adapter in `acp/pi-acp/`, three staged MCP context dirs, ~20 minutes) is skipped.

The ownership split mirrors `image/Dockerfile` and is not cosmetic: root-owned
files in `/home/trustant` break the running app, which writes there.
Destinations are absolute because `WORKDIR` is set after the COPYs.
`image/trustant.json` and the legal texts are gitignored and generated, so the
build stages them with `cp trustant.json image/trustant.json` and
`cp -v LICENSE NOTICE DEPS image/` first; `image/env` and `image/start.sh`
are tracked. The generated Dockerfile must use the **dot** name
`image/Dockerfile.hotfix` — `.gitignore` ignores `image/Dockerfile.*` but not the
dash form, so a crashed run would otherwise leave an untracked file that fails
the next clean-tree check. It is removed on every exit path by a trap.

`ARG TARGETARCH` is redeclared in the generated file because ARGs are
stage-scoped; BuildKit populates it per platform, which is what selects
`trustant-amd64` vs `trustant-arm64` from a single context. `ENTRYPOINT
["tini", "--"]` is inherited from the base image and must not be redeclared.

### Hotfix tags

A hotfix tag is `<base>-<n>`, where `<base>` is the tag from `opsroot.json` with
any existing `-<n>` **stripped**, so hotfixes chain off the original base rather
than nesting into `...2118-1-1`.

The suffix is `-<n>` and not `+<n>` because the OCI tag grammar is
`[A-Za-z0-9_][A-Za-z0-9._-]{0,127}`: a `+` would produce an unpullable
`ghcr.io/...:tag+1`.

The base tag is read as `${ref##*:}`, **not** `awk -F: '{print $2}'`, which
returns the port for a registry like `localhost:5000/img:tag`.

`<n>` is counted from the **remote**:

```bash
git ls-remote --tags origin "refs/tags/${BASE}" "refs/tags/${BASE}-*"
```

`<n>` is the highest numeric suffix among `refs/tags/${BASE}-<n>` plus one: the
base tag itself is not counted, and a gap left by a deleted hotfix tag cannot
cause a collision. `ls-remote` runs on its own, so an unreachable remote is
reported instead of ending the script silently, and the base tag must already
be on the remote (a hotfix layers onto a published build).

Local counting cannot work: `build.sh` deletes every local build tag on each build, so
a local count is always 1 and every hotfix would collide on `-1`. Because the
count is remote-derived and `--tag` does not push, running it twice yields the
same tag.

`--tag` requires a clean working tree: a hotfix tag must describe a committed
tree.

### Rollout, and why it is not `redeploy`

`hotfix.sh` **never writes `opsroot.json` and never commits.** opsroot therefore
keeps pointing at the base, which is what lets the next hotfix chain off it —
and it is also why the rollout cannot go through the deployment plugin:
`ops truinst trustant redeploy` resolves the image from `opsroot.json` and would
roll out the *base*, not the hotfix. Making redeploy work would mean dirtying
`oplugins-truinst/opsroot.json` on every hotfix.

So `--build` patches the StatefulSet directly:

```bash
kubectl -n openserverless set image statefulset/trustant trustant="$IMAGE:$TAG"
kubectl -n openserverless rollout status statefulset/trustant --timeout=600s
```

This is a **scoped exception** to the rule above that the StatefulSet is never
patched directly with `kubectl set image`. That rule governs the release path and
stays true there.

**The patch is not durable.** The next `ops truinst trustant redeploy`, or any
`deploy` from the plugin, reverts the StatefulSet to the opsroot image. A hotfix
is a live patch, not a release; shipping one for real is still `build.sh --build`
plus `publish.sh`. `hotfix.sh` says so in its own output.

Shipping the image reuses `build.sh`'s host split, with one difference: there is
**no** `undeploy` and **no** `ctr images prune --all`. `build.sh` prunes to
reclaim disk before a full image lands, but pruning would evict the very base
image the hotfix layers on. If k3s is unreachable the script reports the built
image and exits 0 — building without a cluster is a supported outcome.

`_build.txt` is written **before** compiling, carrying the full `-<n>` tag on its
`Build:` line. `main.go` embeds that file at compile time, so writing it
afterwards would bake the *base* build string into a hotfix binary and leave no
way to tell from `/api/version` whether the hotfix is actually running.

### Publishing a hotfix

`publish.sh` reports whether it is watching a hotfix or a full image, and on a
hotfix tag it exits before the closing message about `opsroot.json`:
`hotfix.sh` never writes `opsroot.json`, so there is nothing to promote and
`opsroot.json` keeps pointing at the base image. `publish.sh` has no
`oplugins-truinst` step at all (it is a directory of this repository).

`publish.sh` pushes the selected tag by name, so one publish starts one CI build.
The scripts' help output recommends `git push origin <tag>` for the same reason.

## CI

`.github/workflows/images.yml` compiles nothing. It classifies the pushed tag and
calls one of the two scripts:

```yaml
- name: Stage full image
  if: steps.tag.outputs.hotfix == 'false'
  run: bash ./build.sh --buildx --stage

- name: Log in to GHCR
  uses: docker/login-action@...

- name: Build hotfix image
  if: steps.tag.outputs.hotfix == 'true'
  run: bash ./hotfix.sh --buildx

- name: Build full image
  if: steps.tag.outputs.hotfix == 'false'
  run: bash ./build.sh --buildx --push-staged
```

The login comes after the staging step on purpose: staging runs `npm ci`, and
any dependency's lifecycle script could read `~/.docker/config.json`, where the
login writes the `packages: write` token. The hotfix path runs no npm on the
host (only `go build` and a thin `FROM` layer), so it simply builds after the
login.

The classification happens in a step, not in `on:`, because the
`push: tags: ['*_*_*']` filter matches both `..._2118` and `..._2118-1` and GHA
globs have no `[0-9]` character classes.

The checkout needs no `submodules:` option: `opsroot.json` lives in
`oplugins-truinst/`, a tracked directory of this repository, so the hotfix path
resolves its base image from the plain checkout and **no PAT is involved**. The
repository has no submodules; `mcp/`, `oplugins/`, `skills/` and
`oplugins-truinst/` are vendored.

The GHCR login uses that same `GITHUB_TOKEN`: the image publishes to
`ghcr.io/trustant/trustant`, the org that owns this repo, so the `packages:
write` permission the job already declares is sufficient.

Compilation lives in the scripts rather than the workflow so CI and a developer
machine produce the image the same way.

## Upstream Pi image payload (#71)

The Docker layer uses the staged ACP installer to verify the integrity of the
upstream Pi packages before installing them from npm. The only Pi-related
tarball staged by `image/image.sh` is the built `pi-acp` adapter.

Notebook support adds no runtime package or image secret. Its React UI, parser,
server GitHub client, and session sidecar code are imported by the existing
truacp web/server entrypoints and therefore travel in the normal embedded
bundle. `NOTEBOOK_GITHUB_TOKEN`, when configured, is supplied only to the
running server process; it is never baked into an image layer or staged
artifact.
