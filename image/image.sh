#!/bin/bash
# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.

# Build and push Docker images for trustable-app
# Usage: ./image.sh [tag] [--push | --stage | --push-staged]
#   (none)         stage the build context and build a host-arch local image
#   --push         stage the build context, build both arches and push
#   --stage        stage the build context only and leave it in place
#   --push-staged  build both arches from a context staged by --stage and push
# WHY the split: staging runs `npm ci` in acp and pi-acp, whose lifecycle
# scripts run with the caller's environment and home. CI runs --stage before it
# logs in to the registry and --push-staged after, so no registry credential
# exists while third-party install scripts run.
set -euo pipefail
cd "$(dirname "$0")"

IMAGE="${TRUSTANT_IMAGE:-ghcr.io/trustant/trustant}"
DOCKERFILE="Dockerfile"
MCP_CONTEXT_DIR="openserverless-mcp"
REACT_CONTEXT_DIR="trustant-react-mcp"
TRUACP_ARTIFACT_DIR="truacp-runtime"
OPLUGINS_CONTEXT_DIR="oplugins"

cleanup() {
    # WHY: every staged local MCP must be ephemeral build context. Leaving the
    # React source behind can make a later image build hash stale local files.
    rm -rf "$MCP_CONTEXT_DIR" "$REACT_CONTEXT_DIR" "$TRUACP_ARTIFACT_DIR" "$OPLUGINS_CONTEXT_DIR"
}

# Determine the tag
TAG="${1:-}"
# WHY an explicit flag rather than sniffing GITHUB_ACTIONS: the caller decides
# whether this is a registry push. build.sh --buildx passes --push; a local
# build.sh --build does not.
PUSH=false
STAGE=true
BUILD=true
case "${2:-}" in
    "") ;;
    --push) PUSH=true ;;
    --stage) BUILD=false ;;
    --push-staged) PUSH=true; STAGE=false ;;
    *) echo "Error: unknown option ${2}" >&2; exit 1 ;;
esac
if [ -z "$TAG" ] && ! $BUILD; then
    echo "Error: --stage needs the tag the later --push-staged will use" >&2
    exit 1
fi
if [ -z "$TAG" ] && ! $STAGE; then
    echo "Error: --push-staged needs a tag" >&2
    exit 1
fi
# --stage leaves the context for --push-staged; every other mode removes it,
# also on failure. The runtime is checked before the long staging.
if $BUILD; then
    trap cleanup EXIT
    # shellcheck source=runtime.sh
    . ./runtime.sh
    detect_runtime
    echo "Using container runtime: $RUNTIME"
    # WHY: multi-platform builds need `docker buildx`, but nerdctl accepts
    # --platform on plain `build` and has no buildx subcommand.
    BUILDX_PREFIX=""
    [ "$RUNTIME" = "docker" ] && BUILDX_PREFIX="buildx"
fi
if [ -z "$TAG" ]; then
    # Replace the existing build tags (build.sh's trustant_* and the date-only
    # ones generated here); every other tag is left alone.
    git tag -l 'trustant_*' '[0-9][0-9].[0-9][0-9][0-9].[0-9][0-9][0-9][0-9]' |
        xargs -r git tag -d
    TAG=$(date +%y.%j.%H%M)
    echo "Generated new tag: $TAG"
    git tag "$TAG"
fi

# Detect architecture(s) to build
detect_platforms() {
    if $PUSH; then
        echo "linux/amd64,linux/arm64"
        return
    fi

    local os
    os="$(uname -s)"
    case "$os" in
        Darwin)
            echo "linux/arm64"
            ;;
        MINGW*|MSYS*|CYGWIN*|Windows_NT)
            echo "linux/amd64"
            ;;
        Linux)
            local arch
            arch="$(uname -m)"
            case "$arch" in
                x86_64)  echo "linux/amd64" ;;
                aarch64) echo "linux/arm64" ;;
                *)       echo "linux/$arch" ;;
            esac
            ;;
        *)
            echo "Error: unsupported OS: $os" >&2
            exit 1
            ;;
    esac
}

# Copies the vendored sources and builds the TruACP artifact into the context
# directories above. Runs host-side npm (see the WHY at the top).
stage_context() {
# WHY: mcp, acp and its pi-acp are vendored in this repository (no submodule
# step), so image builds cannot silently fall back to npm runtimes.

if [ ! -f ../mcp/package.json ]; then
    echo "Error: ../mcp is missing; it is vendored in this repository" >&2
    exit 1
fi

rm -rf "$MCP_CONTEXT_DIR"
mkdir -p "$MCP_CONTEXT_DIR"
tar -C ../mcp --exclude=node_modules --exclude='*.log' -cf - . | tar -x -C "$MCP_CONTEXT_DIR"
MCP_HASH="$(find "$MCP_CONTEXT_DIR" -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -c1-12)"
echo "Using vendored openserverless-mcp source hash: $MCP_HASH"

if [ ! -f ../acp/package.json ]; then
    echo "Error: ../acp is missing; it is vendored in this repository" >&2
    exit 1
fi
TRUACP_REF="$(git -C ../acp rev-parse HEAD)"
echo "Using vendored acp at repository commit: $TRUACP_REF"
# WHY: the managed runtime must package the issue #57 policy extension beside
# the exact TruACP and pi-acp versions that negotiate its typed launch path.
for required in setup.sh pi.version pi.integrity package-lock.json extensions/trustant-runtime.ts extensions/requirements.txt; do
    if [ ! -f "../acp/$required" ]; then
        echo "Error: ../acp/$required is missing." >&2
        exit 1
    fi
done
for required in package.json package-lock.json; do
    if [ ! -f "../acp/pi-acp/$required" ]; then
        echo "Error: nested acp/pi-acp/$required is missing." >&2
        exit 1
    fi
done
# Build outside Docker, then stage only the self-contained JavaScript bundle,
# its pinned agent manifest, the tested pi-acp package, and the sole installer.
# Shipping the remaining source or node_modules in an earlier image layer would
# retain them even after rm and would let Docker and VM installation paths drift
# apart.
(
    cd ../acp
    npm ci
    npm run build
)
if [ ! -s ../acp/dist-bin/truacp.cjs ]; then
    echo "Error: acp build did not produce dist-bin/truacp.cjs" >&2
    exit 1
fi

rm -rf "$TRUACP_ARTIFACT_DIR"
mkdir -p "$TRUACP_ARTIFACT_DIR/dist-bin"
cp ../acp/setup.sh "$TRUACP_ARTIFACT_DIR/setup.sh"
cp ../acp/pi.version "$TRUACP_ARTIFACT_DIR/pi.version"
cp ../acp/pi.integrity "$TRUACP_ARTIFACT_DIR/pi.integrity"
cp ../acp/dist-bin/truacp.cjs "$TRUACP_ARTIFACT_DIR/dist-bin/truacp.cjs"
mkdir -p "$TRUACP_ARTIFACT_DIR/extensions"
cp ../acp/extensions/trustant-runtime.ts "$TRUACP_ARTIFACT_DIR/extensions/trustant-runtime.ts"
cp ../acp/extensions/requirements.txt "$TRUACP_ARTIFACT_DIR/extensions/requirements.txt"
TRUACP_ARTIFACT_ABS="$PWD/$TRUACP_ARTIFACT_DIR"
(
    cd ../acp/pi-acp
    npm ci
    npm test
    npm run build
    npm pack --pack-destination "$TRUACP_ARTIFACT_ABS"
)
set -- "$TRUACP_ARTIFACT_DIR"/pi-acp-*.tgz
if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
    echo "Error: nested pi-acp build did not produce exactly one package archive." >&2
    exit 1
fi
mv "$1" "$TRUACP_ARTIFACT_DIR/pi-acp-package.tgz"

TRUACP_HASH="$(find "$TRUACP_ARTIFACT_DIR" -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -c1-12)"
echo "Using staged TruACP artifact hash: $TRUACP_HASH"

if [ ! -f ../react-mcp/package.json ]; then
    echo "Error: ../react-mcp/package.json is missing." >&2
    exit 1
fi
rm -rf "$REACT_CONTEXT_DIR"
mkdir -p "$REACT_CONTEXT_DIR"
tar -C ../react-mcp --exclude=node_modules --exclude='*.log' -cf - . | tar -x -C "$REACT_CONTEXT_DIR"
REACT_HASH="$(find "$REACT_CONTEXT_DIR" -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -c1-12)"
echo "Using trustant-react-mcp source hash: $REACT_HASH"

# The ops tasks. WHY tracked files only: running the tasks leaves node_modules,
# lock hashes and generated manifests, which can hold credentials, in oplugins/.
rm -rf "$OPLUGINS_CONTEXT_DIR"
mkdir -p "$OPLUGINS_CONTEXT_DIR"
git -C ../oplugins ls-files -z | tar -C ../oplugins --null -T - -cf - | tar -x -C "$OPLUGINS_CONTEXT_DIR"
if [ ! -f "$OPLUGINS_CONTEXT_DIR/opsroot.json" ]; then
    echo "Error: ../oplugins was not staged." >&2
    exit 1
fi
OPLUGINS_HASH="$(find "$OPLUGINS_CONTEXT_DIR" -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -c1-12)"
echo "Using vendored ops tasks source hash: $OPLUGINS_HASH"
}

if $STAGE; then
    stage_context
else
    for dir in "$MCP_CONTEXT_DIR" "$TRUACP_ARTIFACT_DIR" "$REACT_CONTEXT_DIR" "$OPLUGINS_CONTEXT_DIR"; do
        if [ ! -d "$dir" ]; then
            echo "Error: image/$dir is missing; run ./image.sh $TAG --stage first" >&2
            exit 1
        fi
    done
    if [ ! -f "$TRUACP_ARTIFACT_DIR/pi-acp-package.tgz" ] || [ ! -f "$OPLUGINS_CONTEXT_DIR/opsroot.json" ]; then
        echo "Error: the staged context is incomplete; run ./image.sh $TAG --stage again" >&2
        exit 1
    fi
    echo "Using the build context staged by --stage"
fi

if ! $BUILD; then
    echo "Staged the build context for ${IMAGE}:${TAG}; run ./image.sh $TAG --push-staged"
    exit 0
fi

PLATFORMS=$(detect_platforms)
echo "Building for platforms: $PLATFORMS"

# Local arch in Docker's naming, used for TARGETARCH on single-arch builds.
NERDCTL_ARCH="$(uname -m)"
case "$NERDCTL_ARCH" in
    x86_64)        NERDCTL_ARCH="amd64" ;;
    aarch64|arm64) NERDCTL_ARCH="arm64" ;;
esac

# Build the whole Dockerfile in one pass.
# WHY: this used to be split at a separator into a hash-tagged base image plus a
# thin `FROM base` layer, to skip rebuilding the expensive base stages. That
# split only worked under Docker, whose builder shares Docker's image store;
# buildkit (which nerdctl drives) resolves `FROM` against its own cache and the
# registry only, so it could never see the base that had just been built and
# failed with "not found". The builder's own layer cache already makes unchanged
# base stages a no-op, so the split bought nothing that cache does not, and the
# separator is no longer interpreted.
echo "Building image ${IMAGE}:${TAG}..."
if $PUSH; then
    "${RUNTIME_CMD[@]}" $BUILDX_PREFIX build \
        --platform "$PLATFORMS" \
        --tag "${IMAGE}:${TAG}" \
        --file "$DOCKERFILE" \
        --push \
        .
else
    "${RUNTIME_CMD[@]}" build \
        --build-arg "TARGETARCH=${NERDCTL_ARCH}" \
        --tag "${IMAGE}:${TAG}" \
        --file "$DOCKERFILE" \
        .
fi

# Cleanup
cleanup
trap - EXIT

echo "Done: ${IMAGE}:${TAG}"
