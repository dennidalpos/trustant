Implement an image.sh script

cd to the directory of the script at the beginning

the <image> name is ghcr.io/trustant/trustant

if no arguments: delete the build tags (`trustant_*` and the date-only ones
generated here, never any other tag) and generate one with date +%y.%j.%H%M
otherwise use the first argument as tag

Detects the architecture to build:
- if it is a Mac builds for arm64
- if it is windows builds for amd64
- if it is Linux uses arch to detect the arc to build for

- with `--push` as second argument (passed by `build.sh --buildx`) builds for both
  and pushes; otherwise builds only the local architecture and does not push
- with `--stage` (passed by `build.sh --buildx --stage`) only stages the build
  context, including the host-side npm builds, and leaves it in place; with
  `--push-staged` (passed by `build.sh --buildx --push-staged`) it builds both
  architectures from that staged context and pushes, without running npm. CI
  logs in to the registry between the two, so no registry token exists while
  npm lifecycle scripts run

Selects the container runtime by sourcing `runtime.sh`: Docker when installed,
otherwise nerdctl against the k3s containerd socket in the `k8s.io` namespace,
starting buildkit if needed. Override with `TRUSTANT_CONTAINER_RUNTIME`.

Builds the whole Dockerfile in one pass, passing the target architecture. There
is no base/current split: buildkit cannot resolve `FROM` against an image that
was just loaded into containerd, and the builder's layer cache already avoids
rebuilding unchanged base stages.

The image build stages the vendored `mcp/` sources and builds runtime artifacts
from the vendored `acp/` and `acp/pi-acp/` sources before invoking Docker.

Log the content hashes of the pinned OpenServerless MCP and TruACP
revisions/content for build provenance.

The base image installs the staged TruACP JavaScript bundle and the built
`pi-acp` tarball. Its installer verifies the upstream Pi packages from
[`acp/pi.version`](../acp/pi.version) against
[`acp/pi.integrity`](../acp/pi.integrity) before installing them from npm.

Expected npm warnings in the build log (checked 2026-12-17, task #36):
- `npm warn using --force` comes from `npm cache clean --force` and is harmless.
- `deprecated node-domexception@1.0.0` is pulled transitively by the pinned
  Pi runtime: `@earendil-works/pi-ai@1.10.0` → `@google/genai@3.6.1` →
  `google-auth-library` → `gaxios` → `node-fetch@3` → `fetch-blob` →
  `node-domexception`. Global installs cannot override it, and the Pi pins are
  exact and integrity-checked (`acp/pi.version`, `acp/pi.integrity`), so it is
  accepted until a Pi release drops it.
- `openserverless-mcp` lists its published files in `package.json` (`files`),
  so `npm pack` no longer prints `gitignore-fallback`.
