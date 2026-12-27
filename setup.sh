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

#
# setup.sh — recreate the image/Dockerfile environment INSIDE the trudev VM.
#
# Runs as the mirrored guest user inside the Ubuntu VM created by ./start.sh
# (invoke via `./scripts/ssh.sh ./setup.sh` or from a login shell: `limactl shell trudev`).
# Everything is installed for the local user (~/.local/bin, ~/.local/lib),
# no /opt/uv/*, no sudo except for system packages (the guest has passwordless
# sudo). See spec/setup.md — that is the source of truth for these steps.
#
set -euo pipefail

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

ok()   { echo -e "${GREEN}✓ $1${NC}"; }
warn() { echo -e "${YELLOW}⚠ $1${NC}"; }
fail() { echo -e "${RED}✗ $1${NC}"; exit 1; }

# A command that ends the script through set -e may print nothing: name the
# place. The command itself is left out, because it could be a line of .env.
# -E covers functions; a subshell is skipped, the command that ran it reports.
unexpected_stop() {
  (( BASH_SUBSHELL )) || echo -e "${RED}✗ setup.sh stopped unexpectedly at line $3 of ${2##*/} (exit $1)${NC}"
}
set -E
trap 'unexpected_stop "$?" "${BASH_SOURCE[0]:-$0}" "$LINENO"' ERR

cd "$(dirname "$0")"
# shellcheck source=scripts/apt.sh
source ./scripts/apt.sh

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)
case "$ARCH" in
  x86_64)        ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) fail "unsupported architecture: $(uname -m) (expected amd64 or arm64)" ;;
esac

[[ "$OS" == "linux" ]] || fail "setup.sh supports Debian 12+ or Ubuntu 24.04+ natively, in Lima, or in WSL, not ${OS}"
[[ -r /etc/os-release ]] || fail "cannot identify the Linux distribution: /etc/os-release is missing"
# shellcheck disable=SC1091
source /etc/os-release
# Supported: Debian 12+ and Ubuntu 24.04+ (issue #234). Same check as
# start.sh's preflight_native.
case "${ID:-}" in
  debian) [[ -z "${VERSION_ID:-}" ]] && warn "Debian testing/sid: ${PRETTY_NAME:-debian} (supported: Debian 12+)"
    [[ -z "${VERSION_ID:-}" || "${VERSION_ID%%.*}" -ge 12 ]] 2>/dev/null \
    || fail "unsupported Linux distribution: ${PRETTY_NAME:-debian} (expected Debian 12+ or Ubuntu 24.04+)" ;;
  ubuntu) [[ "${VERSION_ID%%.*}" -ge 24 ]] 2>/dev/null \
    || fail "unsupported Linux distribution: ${PRETTY_NAME:-ubuntu} (expected Debian 12+ or Ubuntu 24.04+)" ;;
  *) case " ${ID_LIKE:-} " in
       *ubuntu*|*debian*) warn "untested derivative: ${PRETTY_NAME:-${ID:-unknown}} (supported: Debian 12+, Ubuntu 24.04+)" ;;
       *) fail "unsupported Linux distribution: ${PRETTY_NAME:-${ID:-unknown}} (expected Debian 12+ or Ubuntu 24.04+)" ;;
     esac ;;
esac

# A WSL distribution appends the Windows PATH by default. A Windows npm, node or
# go found there would provision the Windows host instead of this distribution
# (npm config set rewrites the user's %USERPROFILE%\.npmrc). start.ps1 disables
# the interop PATH; drop it here for distributions prepared otherwise.
linux_only_path() {
  local entry kept=""
  local -a entries
  IFS=: read -ra entries <<<"$1"
  for entry in "${entries[@]}"; do
    [[ "$entry" =~ ^/mnt/[a-z](/|$) ]] && continue
    kept="${kept:+$kept:}$entry"
  done
  printf '%s' "$kept"
}
if [[ -n "${WSL_DISTRO_NAME:-}" ]]; then
  LINUX_PATH="$(linux_only_path "$PATH")"
  if [[ "$LINUX_PATH" != "$PATH" ]]; then
    warn "ignoring the Windows PATH entries (/mnt/<drive>) during setup"
    export PATH="$LINUX_PATH"
  fi
fi

RC_FILES=("$HOME/.bashrc")

# Snapshot the shell's PATH before add_to_path mutates it, so the ~/.local/bin
# check reflects the user's environment, not our in-process changes.
ORIGINAL_PATH="$PATH"

add_to_path() {
  local dir="$1"
  for rc in "${RC_FILES[@]}"; do
    if ! grep -qF "$dir" "$rc" 2>/dev/null; then
      echo "export PATH=\"$dir:\$PATH\"" >> "$rc"
      ok "Added $dir to $rc"
    fi
  done
  export PATH="$dir:$PATH"
}

# --- 0. Read ARG <VAR>=<VALUE> versions from image/Dockerfile ---
echo "--- Reading versions from image/Dockerfile ---"
[[ -f image/Dockerfile ]] || fail "image/Dockerfile not found"

read_arg() {
  local var="$1"
  grep -m1 "^ARG ${var}=" image/Dockerfile | cut -d'=' -f2- | tr -d ' '
}

# WHY: source identity is owned by the image contract even in development.
# Reading the same pinned fork here keeps clean VM and pod installations equal.
for v in OLLAMA_VERSION MILVUS_MCP_REPO MILVUS_MCP_REF GH_VERSION GH_SHA_AMD64 GH_SHA_ARM64 \
    MCP_S3_VERSION MCP_S3_SHA_AMD64 MCP_S3_SHA_ARM64; do
  val=$(read_arg "$v")
  [[ -n "$val" ]] || fail "ARG $v not found in image/Dockerfile"
  export "$v=$val"
  ok "$v=$val"
done

# --- 1. Ensure a proper .env exists (create if absent), then load it ---
# Three env sources: .env.dist (template), image/env (baked image), and the .env
# we generate here (image layout but rooted at the guest user's own $HOME).
echo "--- Checking .env ---"
[[ -f .env.dist ]] || fail ".env.dist not found"

if [[ ! -f .env ]]; then
  warn ".env not found — creating an in-VM .env"
  cat > .env <<ENV
WORKSPACE_DIR=$HOME/workspace
WORKBENCH_DIR=$HOME/workbench
OPENAI_BASE_URL=http://localhost:11434/v1
OPENAI_API_KEY=dummy
OLLAMA_ENDPOINT=http://localhost:11434
AIP_REGISTER_URL=https://api.nuvolaris.io/_register
AIP_BASE_URL=https://api.nuvolaris.io/api/v2/
GIT_USER=TrustantUser
GIT_EMAIL=noreply@example.com
ENV
  ok "created .env"
else
  # Present: do not overwrite — validate every .env.dist key is set, reading each
  # value as the shell does: the last line wins, and nothing, "" or '', alone or
  # before a comment, is empty.
  empty_re='^(""|'"''"')?([[:space:]]+(#.*)?)?$'
  placeholder_re='^["'"'"']?<.*>["'"'"']?([[:space:]]+(#.*)?)?$'
  while IFS='=' read -r key _; do
    [[ -z "$key" || "$key" =~ ^# ]] && continue
    key=$(echo "$key" | xargs)
    val=$(grep "^${key}=" .env | tail -n1 | cut -d'=' -f2- || true)
    if [[ "$val" =~ $empty_re || "$val" =~ $placeholder_re ]]; then
      fail "Variable $key is not set in .env (still has placeholder or is empty)"
    fi
  done < .env.dist
  ok ".env is present and all variables from .env.dist are set"
fi

set -a
source ./.env
set +a

WORKSPACE_DIR_EXPANDED=$(eval echo "${WORKSPACE_DIR}")
mkdir -p "${WORKSPACE_DIR_EXPANDED}"
[[ -d "${WORKSPACE_DIR_EXPANDED}" ]] || fail "WORKSPACE_DIR '${WORKSPACE_DIR}' could not be created"
ok "WORKSPACE_DIR exists: ${WORKSPACE_DIR_EXPANDED}"

WORKBENCH_DIR_EXPANDED=$(eval echo "${WORKBENCH_DIR}")
mkdir -p "${WORKBENCH_DIR_EXPANDED}"
[[ -d "${WORKBENCH_DIR_EXPANDED}" ]] || fail "WORKBENCH_DIR '${WORKBENCH_DIR}' could not be created"
ok "WORKBENCH_DIR exists: ${WORKBENCH_DIR_EXPANDED}"

# --- 2. Check ops is in PATH and resolves the Trustant task source ---
# ops may already be present from the VM's trustant package.
#
# The task source is wired into the binary: n7s.co/get-ops-tru pins
# trustable-ai/openserverless-task, so nothing needs to declare it. OPS_REPO and
# OPS_BRANCH are obsolete AND still override that default, which is exactly how a
# machine ends up on the upstream fork without any visible error.
echo "--- Checking ops ---"

OPS_SOURCE_EXPECTED="https://github.com/trustable-ai/openserverless-task"
OPS_INSTALL_URL="https://n7s.co/get-ops-tru"

# Fail loudly on a leftover export before looking at anything else: it would make
# the assertion below pass or fail for the wrong reason, and it is the single
# misconfiguration this step exists to catch.
for v in OPS_REPO OPS_BRANCH; do
  if [[ -n "${!v:-}" ]]; then
    warn "$v is set to '${!v}' — it overrides the source wired into ops"
    warn "Remove it from your shell and rc files (~/.profile, ~/.bashrc), then re-run"
    fail "$v must not be set"
  fi
done

# Non-login shells can omit the directory used by the Trustant installer.
if ! command -v ops &>/dev/null && [[ -f "$HOME/.local/bin/ops" && -x "$HOME/.local/bin/ops" ]]; then
  add_to_path "$HOME/.local/bin"
  hash -r
fi

if ! command -v ops &>/dev/null; then
  warn "ops not found in PATH, installing..."
  # Wait for a complete download before running the script.
  ops_installer=$(curl -fsSL --proto '=https' --proto-redir '=https' "$OPS_INSTALL_URL") \
    || fail "could not download the Trustant ops installer from $OPS_INSTALL_URL"
  [[ -n "$ops_installer" ]] || fail "the Trustant ops installer from $OPS_INSTALL_URL is empty"
  bash <<< "$ops_installer" || fail "the Trustant ops installer exited with an error"
  add_to_path "$HOME/.local/bin"
  add_to_path "$HOME/.ops/linux-${ARCH}/bin"
  hash -r
  command -v ops &>/dev/null || fail "ops is not installed"
  ok "ops installed"
fi

OPS_INFO=$(ops -info 2>/dev/null || true)
# Values contain their own colons (OPS_REPO is a URL), so split on the FIRST only.
# `|| true`: a missing key yields an empty value for the messages below, instead of
# ending setup.sh silently through set -e and pipefail.
ops_info_value() { echo "$OPS_INFO" | grep -i "^$1[:=]" | head -1 | cut -d: -f2- | xargs || true; }
OPS_SOURCE_ACTUAL=$(ops_info_value OPS_REPO)

if [[ "$OPS_SOURCE_ACTUAL" != "$OPS_SOURCE_EXPECTED" ]]; then
  warn "ops resolves its task source from '${OPS_SOURCE_ACTUAL:-<unset>}'"
  warn "expected '${OPS_SOURCE_EXPECTED}'"
  warn "Reinstall the Trustant ops from $OPS_INSTALL_URL, then re-run setup.sh"
  fail "ops task source mismatch"
fi
ok "ops resolves the Trustant task source ($OPS_SOURCE_EXPECTED)"

# --- 3. Add ~/.ops/linux-<arch>/bin to PATH and ensure uv ---
echo "--- Checking ops bin dir and uv ---"
add_to_path "$HOME/.ops/linux-${ARCH}/bin"

# WHY pinned: the versioned installer downloads that release and checks the
# SHA-256 of the archive. Keep it in step with image/Dockerfile.
UV_VERSION="0.13.16"
UV_INSTALLER_SHA256="dfc0f16c69c46a5c94a153d6f77c36705a272dbb98b0ec6ce5dcfc0d6bf3742a"
# WHY the version of ~/.local/bin/uv and not of any uv on PATH: ops ships its
# own older uv in ~/.ops/linux-<arch>/bin (oplugins/prereq.yml), and an earlier
# run may have left an older pinned release here. Either one used to satisfy a
# bare `command -v uv`, so a version bump never reached existing machines.
# ~/.local/bin comes first on PATH (step 6); the ops copy is left alone.
UV_LOCAL="$HOME/.local/bin/uv"
# `|| true`: on a new machine the file does not exist yet, which must lead to the
# install below instead of ending setup.sh through set -e and pipefail.
UV_LOCAL_VERSION="$("$UV_LOCAL" --version 2>/dev/null | awk '{print $2}' || true)"
if [[ "$UV_LOCAL_VERSION" != "$UV_VERSION" ]]; then
  warn "installing uv ${UV_VERSION} for the local user (found: ${UV_LOCAL_VERSION:-none})..."
  uv_installer=$(curl -fsSL --proto '=https' --proto-redir '=https' "https://astral.sh/uv/${UV_VERSION}/install.sh") \
    || fail "could not download the uv ${UV_VERSION} installer"
  [[ "$(printf '%s\n' "$uv_installer" | sha256sum | cut -d' ' -f1)" == "$UV_INSTALLER_SHA256" ]] \
    || fail "uv installer checksum mismatch (expected $UV_INSTALLER_SHA256)"
  env UV_INSTALL_DIR="$HOME/.local/bin" INSTALLER_NO_MODIFY_PATH=1 sh <<< "$uv_installer" \
    || fail "uv install failed"
fi
add_to_path "$HOME/.local/bin"
[[ "$(uv --version 2>/dev/null | awk '{print $2}')" == "$UV_VERSION" ]] \
  || fail "uv ${UV_VERSION} is not the uv on PATH ($(command -v uv || echo none))"
ok "uv ${UV_VERSION} is available"

# --- 4. Check Go (install via g if missing), activate version from go.mod, air ---
echo "--- Checking Go ---"
# The `toolchain` directive pins the exact release; the `go` directive is only
# the language minimum (for example 1.27) and cannot be installed by `g`.
GO_VERSION=$(awk '$1=="toolchain"{sub(/^go/,"",$2); print $2; exit}' go.mod)
[[ -n "$GO_VERSION" ]] || GO_VERSION=$(awk '$1=="go"{print $2; exit}' go.mod)

# `g` persists both its own bin directory and the active Go toolchain in this
# file. Non-interactive Lima/WSL shells do not source it automatically, so load
# it before deciding whether either executable must be installed again.
if [[ -s "$HOME/.g/env" ]]; then
  set +u
  # shellcheck disable=SC1090
  source "$HOME/.g/env"
  set -u
fi

# Install g even when some other go (apt, /usr/local/go) is already on PATH:
# g's toolchain is prepended below, so it takes precedence.
if ! command -v g &>/dev/null; then
  warn "g not found, installing g (Go version manager)..."
  # WHY pinned: the v1.8.0 installer downloads the g 1.8.0 release; master moves.
  G_INSTALLER_URL="https://raw.githubusercontent.com/voidint/g/v1.8.0/install.sh"
  G_INSTALLER_SHA256="64ea76acb557bbf77bbd2b0a14aacebe24a45a9c5d2a3f11c5d3aa42299d6cdf"
  g_installer=$(curl -fsSL --proto '=https' --proto-redir '=https' "$G_INSTALLER_URL") \
    || fail "could not download the g installer from $G_INSTALLER_URL"
  [[ "$(printf '%s\n' "$g_installer" | sha256sum | cut -d' ' -f1)" == "$G_INSTALLER_SHA256" ]] \
    || fail "g installer checksum mismatch (expected $G_INSTALLER_SHA256)"
  bash <<< "$g_installer" || fail "g install failed"
  add_to_path "$HOME/.g/bin"
  export GOROOT="$HOME/.g/go"
  add_to_path "$GOROOT/bin"
fi

command -v g &>/dev/null || fail "g not found after installation"

# WHY GOTOOLCHAIN=local: with the default `auto`, an older g-installed go reads
# the `toolchain` line of go.mod, downloads that release into the module cache
# and reports it, so a toolchain bump would never reach g. Air then builds with
# the new go but GOROOT still on g's old release ("compile: version ... does
# not match go tool version").
if ! GOTOOLCHAIN=local go version 2>/dev/null | grep -qF "go${GO_VERSION}"; then
  warn "Activating Go ${GO_VERSION}..."
  g install "$GO_VERSION" || fail "g install ${GO_VERSION} failed"
  g use "$GO_VERSION" || fail "g use ${GO_VERSION} failed"
fi
GOTOOLCHAIN=local go version 2>/dev/null | grep -qF "go${GO_VERSION}" || fail "Go ${GO_VERSION} not active after g use"
ok "Go ${GO_VERSION} is available"

# go install drops binaries in GOBIN if set, else GOPATH/bin. Add that dir to
# PATH (and to the login rc below) so air and other go tools are found.
GO_BIN="$(go env GOBIN)"
[[ -n "$GO_BIN" ]] || GO_BIN="$(go env GOPATH)/bin"
add_to_path "$GO_BIN"

echo "--- Checking air ---"
if ! command -v air &>/dev/null; then
  warn "air not found, installing..."
  go install github.com/air-verse/air@v1.67.4 || fail "go install air failed"
fi
command -v air &>/dev/null || fail "air installation failed"
ok "air is available"

# license-eye (Apache skywalking-eyes) enforces the AGPL headers described by
# .licenserc.yaml: `license-eye header check` reports files missing the header,
# `header fix` adds it. WHY pinned: @latest silently changes the header
# recognition pattern, which would rewrite already-headered files.
LICENSE_EYE_MODULE="github.com/apache/skywalking-eyes"
LICENSE_EYE_VERSION="v0.9.0"
license_eye_version() {
  local bin
  bin="$(command -v license-eye)" || return 0
  go version -m "$bin" | awk -v module="$LICENSE_EYE_MODULE" '$1 == "mod" && $2 == module { print $3 }'
}
echo "--- Checking license-eye ---"
if [[ "$(license_eye_version)" != "$LICENSE_EYE_VERSION" ]]; then
  warn "Installing license-eye ${LICENSE_EYE_VERSION}..."
  go install "${LICENSE_EYE_MODULE}/cmd/license-eye@${LICENSE_EYE_VERSION}" \
    || fail "go install license-eye failed"
  hash -r
fi
[[ "$(license_eye_version)" == "$LICENSE_EYE_VERSION" ]] \
  || fail "license-eye version mismatch: expected ${LICENSE_EYE_VERSION}"
ok "license-eye ${LICENSE_EYE_VERSION} is available"

# --- 5. Install Node 24 via NodeSource if npm is missing (may be from the .deb) ---
echo "--- Checking npm ---"
if ! command -v npm &>/dev/null; then
  warn "npm not found, installing Node 24 via NodeSource..."
  # WHY no setup_24.x script: configure the signed apt repository directly and
  # accept only the NodeSource key with the pinned fingerprint.
  NODESOURCE_KEY_FPR="6F71F525282841EEDAF851B42F59B5F99B1BE0B4"
  if ! command -v gpg &>/dev/null; then
    apt_get install -y gnupg || fail "apt-get install gnupg failed"
  fi
  ns_key=$(mktemp)
  curl -fsSL --proto '=https' --proto-redir '=https' -o "$ns_key" \
    https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key \
    || fail "could not download the NodeSource key"
  gpg --show-keys --with-colons "$ns_key" | grep -q "^fpr:::::::::${NODESOURCE_KEY_FPR}:" \
    || fail "NodeSource key fingerprint mismatch (expected $NODESOURCE_KEY_FPR)"
  sudo install -d -m 0755 /etc/apt/keyrings
  sudo gpg --dearmor --yes -o /etc/apt/keyrings/nodesource.gpg "$ns_key" || fail "NodeSource key import failed"
  rm -f "$ns_key"
  echo "deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_24.x nodistro main" \
    | sudo tee /etc/apt/sources.list.d/nodesource.list >/dev/null
  apt_get update || fail "apt-get update failed"
  apt_get install -y nodejs || fail "apt-get install nodejs failed"
fi
command -v npm &>/dev/null || fail "npm not in PATH after install"
ok "npm is available"

# Repository-root setup owns the persistent npm policy for Lima/WSL. WHY: the
# nested TruACP installer must consume one caller-selected prefix instead of
# independently falling back to a second location and making PATH resolution
# depend on which installer ran first.
NPM_DEFAULT_PREFIX="$HOME/.npm-global"
NPM_CONFIGURED_PREFIX="${NPM_CONFIG_PREFIX:-}"
if [[ -z "$NPM_CONFIGURED_PREFIX" ]]; then
  NPM_CONFIGURED_PREFIX="$(npm config get prefix 2>/dev/null || true)"
fi

npm_prefix_is_compatible() {
  local prefix="$1"
  [[ -n "$prefix" && "$prefix" == /* ]] || return 1
  mkdir -p "$prefix/bin" "$prefix/lib/node_modules" 2>/dev/null || return 1
  [[ "$(stat -c '%u' "$prefix")" == "$(id -u)" ]] || return 1
  [[ -w "$prefix" && -w "$prefix/bin" && -w "$prefix/lib/node_modules" ]]
}

if npm_prefix_is_compatible "$NPM_CONFIGURED_PREFIX"; then
  NPM_GLOBAL_PREFIX="$NPM_CONFIGURED_PREFIX"
else
  if [[ -n "$NPM_CONFIGURED_PREFIX" && "$NPM_CONFIGURED_PREFIX" != "$NPM_DEFAULT_PREFIX" ]]; then
    warn "npm prefix '$NPM_CONFIGURED_PREFIX' is not an absolute user-owned writable directory; using $NPM_DEFAULT_PREFIX"
  fi
  NPM_GLOBAL_PREFIX="$NPM_DEFAULT_PREFIX"
  npm_prefix_is_compatible "$NPM_GLOBAL_PREFIX" \
    || fail "cannot create writable npm prefix $NPM_GLOBAL_PREFIX without sudo"
fi

NPM_GLOBAL_BIN="$NPM_GLOBAL_PREFIX/bin"
export NPM_CONFIG_PREFIX="$NPM_GLOBAL_PREFIX"
npm config set prefix "$NPM_GLOBAL_PREFIX" --location=user \
  || fail "could not persist npm prefix $NPM_GLOBAL_PREFIX"
case ":$PATH:" in
  *":$NPM_GLOBAL_BIN:"*) ;;
  *) export PATH="$NPM_GLOBAL_BIN:$PATH" ;;
esac
hash -r
ok "npm global prefix: $NPM_GLOBAL_PREFIX"

# --- 6. Ensure ~/.local/bin is the first entry in PATH ---
echo "--- Checking ~/.local/bin is first in PATH ---"
LOCAL_BIN="$HOME/.local/bin"
mkdir -p "$LOCAL_BIN"
FIRST_ENTRY="${ORIGINAL_PATH%%:*}"
if [[ "$FIRST_ENTRY" == "$LOCAL_BIN" ]]; then
  ok "$HOME/.local/bin is the first entry in PATH"
else
  warn "$HOME/.local/bin is not the first entry in PATH (first is: ${FIRST_ENTRY})"
  warn "Prepend it by adding to your shell rc: export PATH=\"\$HOME/.local/bin:\$PATH\""
fi

# --- 7. Reach OpenWhisk ---
# Inside the VM you talk to traefik on :80 directly (it matches the *.miniops.me
# ingress hosts). Do NOT use the host-side <ip>.nip.io:8080 reverse proxy.
echo "--- Locating OpenWhisk apihost ---"
if [[ -n "${OPS_APIHOST:-}" ]]; then
  APIHOST="$OPS_APIHOST"
elif [[ -n "${APIHOST:-}" ]]; then
  APIHOST="$APIHOST"
elif [[ -n "${TRUSTANT_DEFAULT_APIHOST:-}" ]]; then
  APIHOST="$TRUSTANT_DEFAULT_APIHOST"
else
  APIHOST="http://miniops.me"
fi
APIHOST="${APIHOST%/}"

echo "Using apihost: $APIHOST"
# The loopback path to traefik (127.0.0.1:80, a CNI hostPort of the k3s svclb
# pod) lags the kube-proxy path used for the node address: after k3s or the WSL2
# VM restarts, the svclb pod is recreated and loopback stays unreachable for
# tens of seconds while the node address already answers (#93). A single probe
# therefore failed on a healthy cluster, so retry for a bounded time and, if it
# still fails, say which path was down.
OPENWHISK_PROBE_TIMEOUT="${OPENWHISK_PROBE_TIMEOUT:-120}"
WHISK_DESC=""
whisk_deadline=$((SECONDS + OPENWHISK_PROBE_TIMEOUT))
while :; do
  WHISK_DESC=$(curl -sL -m 5 "${APIHOST}/api/info" 2>/dev/null | jq -r '.description' 2>/dev/null) || true
  [[ "$WHISK_DESC" == "OpenWhisk" ]] && break
  if (( SECONDS >= whisk_deadline )); then
    whisk_hint=""
    whisk_node_ip="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "src") { print $(i + 1); exit }}' || true)"
    if [[ -n "$whisk_node_ip" ]]; then
      whisk_node_desc=$(curl -sL -m 5 -H "Host: ${APIHOST#*://}" "http://${whisk_node_ip}/api/info" 2>/dev/null | jq -r '.description' 2>/dev/null) || true
      if [[ "$whisk_node_desc" == "OpenWhisk" ]]; then
        whisk_hint=" — OpenWhisk answers on the node address ${whisk_node_ip} but not through ${APIHOST}: the k3s svclb hostPort (loopback :80) is not ready or a stale CNI hostPort chain points at a dead pod (start.sh prunes these), check 'k3s kubectl -n kube-system get pods | grep svclb'"
      fi
    fi
    fail "Cannot reach OpenWhisk at ${APIHOST}/api/info after ${OPENWHISK_PROBE_TIMEOUT}s (got: ${WHISK_DESC:-no response})${whisk_hint}"
  fi
  sleep 3
done
ok "OpenWhisk reachable at ${APIHOST}"

# --- 8. Extract kubeconfig for ops from the LOCAL k3s (no ssh, no IP rewrite) ---
# The 127.0.0.1 in k3s.yaml is already correct inside Lima/WSL. Select either
# standalone kubectl or the client bundled with k3s.
echo "--- Ensuring ops kubeconfig ---"
KUBECONFIG_FILE="$HOME/.ops/tmp/kubeconfig"

if command -v kubectl &>/dev/null; then
  KUBECTL_CMD=(kubectl)
elif command -v k3s &>/dev/null; then
  KUBECTL_CMD=(k3s kubectl)
else
  fail "no Kubernetes client found: install kubectl or the local k3s runtime"
fi
kube() {
  KUBECONFIG="$KUBECONFIG_FILE" "${KUBECTL_CMD[@]}" "$@"
}
ok "Kubernetes client: ${KUBECTL_CMD[*]}"

if kube get --raw='/readyz' &>/dev/null; then
  ok "kubeconfig already valid at $KUBECONFIG_FILE"
else
  mkdir -p "$HOME/.ops/tmp"
  [[ -r /etc/rancher/k3s/k3s.yaml ]] || sudo test -r /etc/rancher/k3s/k3s.yaml \
    || fail "local k3s kubeconfig is not readable at /etc/rancher/k3s/k3s.yaml"
  # shellcheck disable=SC2024  # the kubeconfig copy must be owned by the invoking user
  sudo cat /etc/rancher/k3s/k3s.yaml > "$KUBECONFIG_FILE" || fail "failed to read /etc/rancher/k3s/k3s.yaml"
  chmod 600 "$KUBECONFIG_FILE"
  ok "kubeconfig written to $KUBECONFIG_FILE"
fi

KUBE_READY=false
for _ in $(seq 1 30); do
  if kube get --raw='/readyz' &>/dev/null; then
    KUBE_READY=true
    break
  fi
  sleep 2
done
if [[ "$KUBE_READY" != true ]]; then
  warn "Kubernetes API diagnostic:"
  kube get --raw='/readyz' || true
  fail "local k3s API did not become ready using $KUBECONFIG_FILE"
fi
ok "local k3s API is ready"

# setup.sh validates the local k3s API but must not reconfigure the VM resolver
# or restart systemd services. DNS policy belongs to the VM/k3s image; changing
# it here makes a repository setup unexpectedly mutate the host environment.

# start.sh owns installation for trudev; setup validates the same prerequisite
# explicitly so WSL/local-k3s fails before run.sh can leave a partial dev loop.
KUBEFWD_VERSION="1.25.18"
command -v kubefwd &>/dev/null \
  || fail "kubefwd ${KUBEFWD_VERSION} is required (trudev: run start.sh on macOS; native Linux: run ./start.sh; WSL: install the pinned Linux release)"
KUBEFWD_INSTALLED_VERSION="$(
  kubefwd version 2>/dev/null \
    | grep -oE 'v?[0-9]+\.[0-9]+\.[0-9]+' | head -1 | sed 's/^v//' || true
)"
[[ "$KUBEFWD_INSTALLED_VERSION" == "$KUBEFWD_VERSION" ]] \
  || fail "kubefwd version mismatch: expected ${KUBEFWD_VERSION}, got ${KUBEFWD_INSTALLED_VERSION:-unknown}"
ok "kubefwd ${KUBEFWD_VERSION} is available"

# --- 9. Check admin power ---
echo "--- Checking admin access ---"
ops admin listuser &>/dev/null || fail "No administrative power (ops admin listuser failed)"
ok "Admin access confirmed"

# --- 10. Ensure the image's CLI tools are available (install any missing) ---
# The upstream Milvus CLI lives globally. WHY: ~/.local/bin/milvus_cli is the
# per-app auto-connect wrapper and must never remain a uv-managed symlink.
echo "--- Checking CLI tools (psql, redis-cli, rclone, lsof, milvus-cli, gh) ---"
APT_MISSING=()
command -v psql      &>/dev/null || APT_MISSING+=(postgresql-client-16)
command -v redis-cli &>/dev/null || APT_MISSING+=(redis-tools)
command -v rclone    &>/dev/null || APT_MISSING+=(rclone)
# Port recovery is part of the shared launch lifecycle. WHY: the production
# image and a clean VM must both reclaim an orphaned TruACP/Vite listener rather
# than depend on lsof happening to exist in a developer's base environment.
command -v lsof      &>/dev/null || APT_MISSING+=(lsof)
# Debian 12 ships postgresql-client-15 only: add the PostgreSQL apt repo
# (pgdg) when the distribution has no postgresql-client-16 (issue #234).
ensure_pgdg() {
  local key=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc
  local list=/etc/apt/sources.list.d/pgdg.list
  local line="deb [signed-by=$key] https://apt.postgresql.org/pub/repos/apt ${VERSION_CODENAME:?missing in /etc/os-release}-pgdg main"
  [[ -s "$key" && "$(cat "$list" 2>/dev/null)" == "$line" ]] && return 0
  warn "adding the PostgreSQL apt repo (pgdg) for postgresql-client-16"
  if ! dpkg -s curl ca-certificates &>/dev/null; then
    apt_get install -y curl ca-certificates || fail "apt-get install curl ca-certificates failed"
  fi
  if ! command -v gpg &>/dev/null; then
    apt_get install -y gnupg || fail "apt-get install gnupg failed"
  fi
  # Accept only the PostgreSQL signing key with the pinned fingerprint, as for
  # the NodeSource key: the download lands in a temporary file and becomes the
  # signed-by key only after the check.
  local pgdg_fpr="B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8" tmp_key
  tmp_key="$(mktemp)"
  if ! curl -fsSL --proto '=https' --proto-redir '=https' -o "$tmp_key" \
    https://www.postgresql.org/media/keys/ACCC4CF8.asc; then
    rm -f "$tmp_key"
    fail "download of the pgdg key failed"
  fi
  if ! gpg --show-keys --with-colons "$tmp_key" | grep -q "^fpr:::::::::${pgdg_fpr}:"; then
    rm -f "$tmp_key"
    fail "pgdg key fingerprint mismatch (expected $pgdg_fpr)"
  fi
  sudo install -d /usr/share/postgresql-common/pgdg
  sudo install -m 0644 "$tmp_key" "$key" || { rm -f "$tmp_key"; fail "installing the pgdg key failed"; }
  rm -f "$tmp_key"
  echo "$line" | sudo tee "$list" >/dev/null
  apt_get update -qq || fail "apt-get update failed"
}
if [[ ${#APT_MISSING[@]} -gt 0 ]]; then
  warn "installing missing apt packages: ${APT_MISSING[*]}"
  apt_get update -qq || fail "apt-get update failed"
  if [[ " ${APT_MISSING[*]} " == *" postgresql-client-16 "* ]] \
    && ! apt-cache policy postgresql-client-16 2>/dev/null | grep -q 'Candidate: [0-9]'; then
    ensure_pgdg
  fi
  apt_get install -y "${APT_MISSING[@]}" || fail "apt-get install ${APT_MISSING[*]} failed"
fi
ok "psql, redis-cli, rclone, lsof available"

case "$ARCH" in
  amd64) GH_SHA="$GH_SHA_AMD64" ;;
  arm64) GH_SHA="$GH_SHA_ARM64" ;;
  *) fail "unsupported GitHub CLI architecture: $ARCH" ;;
esac
GH_INSTALLED_VERSION="$(gh --version 2>/dev/null | awk 'NR==1{print $3}' || true)"
if [[ "$GH_INSTALLED_VERSION" != "$GH_VERSION" ]]; then
  warn "installing verified GitHub CLI ${GH_VERSION}..."
  GH_TMP="$(mktemp -d)"
  GH_ARCHIVE="gh_${GH_VERSION}_linux_${ARCH}.tar.gz"
  curl -fsSL -o "$GH_TMP/$GH_ARCHIVE" \
    "https://github.com/cli/cli/releases/download/v${GH_VERSION}/${GH_ARCHIVE}" \
    || fail "GitHub CLI ${GH_VERSION} download failed"
  echo "$GH_SHA  $GH_TMP/$GH_ARCHIVE" | sha256sum -c - \
    || fail "GitHub CLI ${GH_VERSION} checksum verification failed"
  tar -C "$GH_TMP" -xzf "$GH_TMP/$GH_ARCHIVE" \
    || fail "GitHub CLI ${GH_VERSION} extraction failed"
  sudo install -m 0755 "$GH_TMP/gh_${GH_VERSION}_linux_${ARCH}/bin/gh" /usr/local/bin/gh \
    || fail "GitHub CLI ${GH_VERSION} installation failed"
  rm -rf "$GH_TMP"
fi
[[ "$(gh --version 2>/dev/null | awk 'NR==1{print $3}')" == "$GH_VERSION" ]] \
  || fail "GitHub CLI version mismatch after installation"
ok "GitHub CLI ${GH_VERSION} available globally in /usr/local/bin"

MILVUS_CLI_VERSION="1.2.1"
UV_BIN="$(command -v uv)"
MILVUS_CLI_INSTALLED_VERSION="$(
  sudo env UV_TOOL_DIR=/opt/uv/tools "$UV_BIN" tool list 2>/dev/null \
    | awk '$1 == "milvus-cli" { sub(/^v/, "", $2); print $2; exit }' || true
)"
if [[ "$MILVUS_CLI_INSTALLED_VERSION" != "$MILVUS_CLI_VERSION" ]] ||
   [[ ! -x /usr/local/bin/milvus_cli ]]; then
  warn "installing global milvus-cli ${MILVUS_CLI_VERSION}..."
  sudo env \
    UV_TOOL_BIN_DIR=/usr/local/bin \
    UV_TOOL_DIR=/opt/uv/tools \
    UV_CACHE_DIR=/opt/uv/cache \
    UV_PYTHON_PREFERENCE=only-system \
    UV_LINK_MODE=hardlink \
    "$UV_BIN" tool install --force --python /usr/bin/python3 "milvus-cli==${MILVUS_CLI_VERSION}" \
    || fail "global milvus-cli ${MILVUS_CLI_VERSION} install failed"
fi
[[ -x /usr/local/bin/milvus_cli ]] \
  || fail "global milvus_cli entry point missing at /usr/local/bin/milvus_cli"
ok "milvus-cli ${MILVUS_CLI_VERSION} available globally in /usr/local/bin"

# --- 11. Install the pi coding-agent toolchain (pinned by acp/pi.version) ---
# Same pin file the image stages beside the standalone TruACP setup.sh. Format:
# one literal npm install spec per line, `#` comments and blank lines ignored,
# every entry MUST carry a version.
echo "--- Installing the pi coding-agent toolchain ---"
PI_VERSIONS_FILE="acp/pi.version"
[[ -f "$PI_VERSIONS_FILE" ]] || fail "$PI_VERSIONS_FILE not found — it lists the packages to install"
PI_INTEGRITY_FILE="acp/pi.integrity"
[[ -f "$PI_INTEGRITY_FILE" ]] || fail "$PI_INTEGRITY_FILE not found — it pins the reviewed upstream Pi artifacts"

command -v npm &>/dev/null || fail "npm is required to install the pi toolchain"

# Strip comments and surrounding whitespace, drop blank lines.
mapfile -t PI_PACKAGES < <(
  sed -e 's/#.*//' -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' "$PI_VERSIONS_FILE" | grep -v '^$'
)
[[ ${#PI_PACKAGES[@]} -gt 0 ]] || fail "$PI_VERSIONS_FILE lists no packages"

# Every entry must be pinned; an unpinned spec would silently install latest and
# break reproducibility. The leading @ of a scoped name is stripped first so only
# a real version separator counts (`@scope/name` unpinned, `@scope/name@1.2.3` pinned).
for pkg in "${PI_PACKAGES[@]}"; do
  case "${pkg#@}" in
    *@*) ;;
    *) fail "$PI_VERSIONS_FILE: '$pkg' has no version — every entry must be pinned as <module>@<version>" ;;
  esac
done

while IFS= read -r integrity_line; do
  integrity_line="$(sed -e 's/#.*//' -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' <<<"$integrity_line")"
  [[ -n "$integrity_line" ]] || continue
  read -r spec expected_integrity extra <<<"$integrity_line"
  [[ -n "$spec" && -n "$expected_integrity" && -z "$extra" ]] \
    || fail "$PI_INTEGRITY_FILE contains an invalid entry: $integrity_line"
  printf '%s\n' "${PI_PACKAGES[@]}" | grep -Fqx "$spec" \
    || fail "$PI_INTEGRITY_FILE pins $spec, but pi.version does not install it"
  actual_integrity="$(npm view "$spec" dist.integrity)" \
    || fail "could not read registry integrity for $spec"
  [[ "$actual_integrity" == "$expected_integrity" ]] \
    || fail "integrity mismatch for $spec (expected $expected_integrity, received $actual_integrity)"
done <"$PI_INTEGRITY_FILE"

echo "Packages pinned by $PI_VERSIONS_FILE:"
for pkg in "${PI_PACKAGES[@]}"; do
  printf '  %-45s %s\n' "${pkg%@*}" "${pkg##*@}"
done

# Use the setup-owned npm prefix so the selected user location applies to every
# global npm install. --force lets a re-run overwrite bin links left by a
# previously-installed adapter.
# Run from $HOME so npm's git fetch does not stumble into this repo's submodules.
# --allow-scripts approves the dependency install scripts this install runs
# (npm 11 warns about unapproved ones and will later block them); global
# installs have no package.json, so allowScripts cannot record them. Keep each
# list in step with `npm warn install-scripts` after a dependency bump.
( cd "$HOME" && npm install -g --force --prefix "$NPM_GLOBAL_PREFIX" \
    --allow-scripts=protobufjs "${PI_PACKAGES[@]}" ) \
  || fail "npm install of the pi toolchain failed"

hash -r
# pi.version pins the upstream Pi CLI together with the Codex CLI, so both
# commands must exist before setup proceeds to MCP tooling. Claude Code is
# deliberately absent: it is proprietary, so TruACP installs it on demand after
# the user accepts Anthropic's terms (acp/server/claude-install.ts).
command -v pi &>/dev/null || fail "pi not on PATH after install (expected $NPM_GLOBAL_BIN/pi)"
command -v codex &>/dev/null || fail "codex not on PATH after install (expected $NPM_GLOBAL_BIN/codex)"
ok "pi toolchain installed (${#PI_PACKAGES[@]} pinned packages)"

# --- 12. Install MCP servers (openserverless, redis, milvus, postgres, s3) ---
# Mirrors image/Dockerfile but for the local user (~/.local/bin, no /opt/uv/*).
echo "--- Installing MCP servers for local use ---"
MCP_BIN="$HOME/.local/bin"
mkdir -p "$MCP_BIN"

command -v uv &>/dev/null || fail "uv is required to install MCP servers"

# postgres, redis, milvus MCP servers via uv tool (same pins as the Dockerfile)
MILVUS_MCP_SPEC="git+${MILVUS_MCP_REPO}@${MILVUS_MCP_REF}"
MILVUS_MCP_RECEIPT="$(uv tool dir)/mcp-server-milvus/uv-receipt.toml"

# WHY the extra pins below: postgres-mcp, redis-mcp-server, and mcp-server-milvus
# declare an open upper bound on the MCP SDK (`mcp[cli]>=1.5.0` / `>=1.9.4`, or no
# bound at all for the milvus fork), but all three still import
# `mcp.server.fastmcp`, which mcp 2.x renamed to `mcp.server.mcpserver`.
# Left unpinned, uv resolves mcp 2.x and each server dies at import; the agent
# only sees the stdio pipe close and reports `-32000: Connection closed`.
# The interpreter is pinned for the same class of reason: postgres-mcp requires
# pglast==7.2.0, which publishes no cp313 wheel, so a default interpreter that
# has moved on to 3.13 silently yields an incompatible pglast.
# WHY the pglast override: postgres-mcp 0.3.0 pins pglast==7.2.0, but pglast
# 7.0-7.19 were deleted from PyPI, so that pin no longer resolves at all.
# pglast==7.21 keeps the same 7.x (PG17) API postgres-mcp imports. Drop this
# once a postgres-mcp release stops pinning a deleted pglast (issue #24).
UV_PYTHON_PIN=3.12
PGLAST_OVERRIDE="$(mktemp)"
echo 'pglast==7.21' >"$PGLAST_OVERRIDE"
declare -a MCP_TOOL_SPECS=(
  "postgres-mcp==0.3.0|--with|mcp<2|--overrides|$PGLAST_OVERRIDE"
  "redis-mcp-server==0.5.1|--with|mcp<2"
  "$MILVUS_MCP_SPEC|--with|mcp<2"
)
for spec in "${MCP_TOOL_SPECS[@]}"; do
  IFS='|' read -r -a spec_parts <<<"$spec"
  tool="${spec_parts[0]}"
  UV_INSTALL_ARGS=("${spec_parts[@]:1}")
  if [[ "$tool" == "$MILVUS_MCP_SPEC" ]]; then
    if [[ ! -f "$MILVUS_MCP_RECEIPT" ]] ||
       ! grep -Fq "$MILVUS_MCP_REPO" "$MILVUS_MCP_RECEIPT" ||
       ! grep -Fq "$MILVUS_MCP_REF" "$MILVUS_MCP_RECEIPT"; then
      # WHY: uv identifies tools by package name. Without --force, a VM carrying
      # the former upstream install can remain "already installed" after the
      # repository pin changes, even though its executable still resolves.
      UV_INSTALL_ARGS+=(--force)
    fi
  else
    # WHY --force unconditionally: uv treats these as "already installed" by
    # package name, so a VM holding the previously-resolved mcp 2.x environment
    # would never re-resolve against the constraint added above.
    UV_INSTALL_ARGS+=(--force)
  fi
  env \
    UV_TOOL_BIN_DIR="$MCP_BIN" \
    UV_LINK_MODE=hardlink \
    uv tool install --python "$UV_PYTHON_PIN" "${UV_INSTALL_ARGS[@]}" "$tool" \
    || fail "uv tool install $tool failed"
done
rm -f "$PGLAST_OVERRIDE"
grep -Fq "$MILVUS_MCP_REPO" "$MILVUS_MCP_RECEIPT" &&
  grep -Fq "$MILVUS_MCP_REF" "$MILVUS_MCP_RECEIPT" \
  || fail "installed Milvus MCP does not match ${MILVUS_MCP_REPO}@${MILVUS_MCP_REF}"

# OpenServerless MCP server via npm. Package the checked
# out sources so Lima/WSL runs exactly what the image build consumes; no guest
# Git metadata is needed, which also supports host-mounted worktrees.
command -v npm &>/dev/null || fail "npm is required to install the npm MCP servers"
[[ -f mcp/package.json ]] || fail "mcp source is missing (it is vendored in this repository; check the checkout)"
OPENSERVERLESS_MCP_PACK_DIR=$(mktemp -d)
( cd mcp && npm pack --pack-destination "$OPENSERVERLESS_MCP_PACK_DIR" >/dev/null ) \
  || fail "packing local openserverless-mcp failed"
OPENSERVERLESS_MCP_PACKAGE=$(find "$OPENSERVERLESS_MCP_PACK_DIR" -maxdepth 1 -name 'openserverless-mcp-*.tgz' -print -quit)
[[ -n "$OPENSERVERLESS_MCP_PACKAGE" ]] || fail "local openserverless-mcp package was not created"
( cd "$HOME" && npm install -g --prefix "$NPM_GLOBAL_PREFIX" --allow-scripts=esbuild \
    tsx@4.23.16 "$OPENSERVERLESS_MCP_PACKAGE" ) \
  || fail "npm install of openserverless-mcp failed"
# Trustant never uses MongoDB (ported from upstream trustant/trustant#230):
# remove the MCP server older setups installed. Idempotent; a missing package
# is not an error.
( cd "$HOME" && npm uninstall -g --prefix "$NPM_GLOBAL_PREFIX" mongodb-mcp-server >/dev/null 2>&1 ) || true
rm -rf "$OPENSERVERLESS_MCP_PACK_DIR"
grep -qF 'secret-unbind' "$NPM_GLOBAL_PREFIX/lib/node_modules/openserverless-mcp/src/index.ts" \
  || fail "installed openserverless-mcp does not match the checked-out source"

# Install the deterministic React analyzer separately from Agentic React. WHY:
# the latter captures UI selection context and cannot validate router/auth AST
# invariants required before a frontend change is considered done.
[[ -f react-mcp/package.json ]] || fail "react-mcp source is missing"
REACT_MCP_PACK_DIR=$(mktemp -d)
( cd react-mcp && npm pack --pack-destination "$REACT_MCP_PACK_DIR" >/dev/null ) \
  || fail "packing trustant-react-mcp failed"
REACT_MCP_PACKAGE=$(find "$REACT_MCP_PACK_DIR" -maxdepth 1 -name 'trustant-react-mcp-*.tgz' -print -quit)
[[ -n "$REACT_MCP_PACKAGE" ]] || fail "trustant-react-mcp package was not created"
( cd "$HOME" && npm install -g --prefix "$NPM_GLOBAL_PREFIX" --allow-scripts=esbuild \
    tsx@4.23.16 "$REACT_MCP_PACKAGE" ) \
  || fail "installing trustant-react-mcp failed"
rm -rf "$REACT_MCP_PACK_DIR"
command -v trustant-react-mcp &>/dev/null || fail "trustant-react-mcp is not in PATH"

# s3 MCP: the txn2/mcp-s3 release binary behind the repo's Python wrapper (as the
# Dockerfile does): release -> mcp-s3-real, wrapper (image/mcp-s3) -> mcp-s3. The
# wrapper blocks list_buckets tools and normalizes empty bucket lists. The pinned
# release is recorded next to it, so a new pin replaces an installed binary.
case "$ARCH" in
  amd64) MCP_S3_SHA="$MCP_S3_SHA_AMD64" ;;
  arm64) MCP_S3_SHA="$MCP_S3_SHA_ARM64" ;;
  *) fail "unsupported mcp-s3 architecture: $ARCH" ;;
esac
MCP_S3_PIN="$MCP_S3_VERSION $MCP_S3_SHA"
MCP_S3_PIN_FILE="$MCP_BIN/.mcp-s3-real.pin"
if [[ ! -x "$MCP_BIN/mcp-s3-real" || "$(cat "$MCP_S3_PIN_FILE" 2>/dev/null)" != "$MCP_S3_PIN" ]]; then
  MCP_S3_ARCHIVE=$(mktemp)
  curl -fsSL -o "$MCP_S3_ARCHIVE" "https://github.com/txn2/mcp-s3/releases/download/v${MCP_S3_VERSION}/mcp-s3_${MCP_S3_VERSION}_${OS}_${ARCH}.tar.gz" \
    || fail "mcp-s3 download failed"
  echo "${MCP_S3_SHA}  ${MCP_S3_ARCHIVE}" | sha256sum -c - >/dev/null \
    || fail "mcp-s3 checksum mismatch"
  tar -C "$MCP_BIN" -xzf "$MCP_S3_ARCHIVE" mcp-s3 || fail "mcp-s3 extraction failed"
  mv "$MCP_BIN/mcp-s3" "$MCP_BIN/mcp-s3-real" || fail "renaming mcp-s3 -> mcp-s3-real failed"
  rm -f "$MCP_S3_ARCHIVE"
  echo "$MCP_S3_PIN" > "$MCP_S3_PIN_FILE"
fi
install -m 0755 image/mcp-s3 "$MCP_BIN/mcp-s3" || fail "installing mcp-s3 wrapper failed"
install -m 0755 image/redis-mcp "$MCP_BIN/trustant-redis-mcp" \
  || fail "installing Trustant Redis MCP wrapper failed"

# Smoke-check the uv-installed Python MCP servers. WHY: a broken transitive pin
# (see the mcp<2 note above) makes these die at *import*, long before any
# connection is attempted. That failure is otherwise invisible here and only
# surfaces later as a silent "7/9 servers connected" in the agent. Importing
# the module entrypoint exercises the whole import graph without needing live
# service credentials, so this stays valid on a VM with no cluster access.
echo "--- Verifying Python MCP servers can be imported ---"
mcp_probe_log="$(mktemp)"
for probe in "postgres-mcp:postgres_mcp" "redis-mcp-server:src.main" "mcp-server-milvus:mcp_server_milvus"; do
  probe_tool="${probe%%:*}"
  probe_module="${probe#*:}"
  if ! "$(uv tool dir)/${probe_tool}/bin/python" -c "import ${probe_module}" 2>"$mcp_probe_log"; then
    probe_error="$(tail -1 "$mcp_probe_log")"
    rm -f "$mcp_probe_log"
    fail "${probe_tool} fails at import: ${probe_error}"
  fi
done
rm -f "$mcp_probe_log"
ok "postgres, redis and milvus MCP servers import cleanly"

ok "MCP servers (browser, react, openserverless, postgres, redis, milvus, s3) installed in $MCP_BIN"

# --- 13. Build and install truacp (the ACP server that fronts `pi`) ---
# truacp serves its own React UI on :4096 and spawns the `pi` coding agent over
# stdio via the `pi-acp` adapter. Trustant launches it as
# `truacp --port <n> --dir <workbench>` (see spec/4-launch.md,
# acp/SPEC.md §10a). Its setup.sh bundles the server + embedded web UI,
# then installs the launcher at ~/.local/bin/truacp. Development setup builds
# inside the VM so project dependencies match that declared environment; image
# builds separately stage the resulting portable JavaScript bundle.
#
# acp/setup.sh owns this step: it (re)installs the pinned agents and
# integrity-verified upstream Pi packages from pi.version, builds the nested
# Trustant pi-acp fork, then,
# because a package.json is present in the working directory, builds and installs
# the ~/.local/bin/truacp launcher. It MUST be run from inside acp/:
# the build/install phases key off a package.json in the *current* directory, so
# invoking it from here would install the agents and skip the build entirely
# (acp/SPEC.md §10b).
# WHY: NPM_CONFIG_PREFIX is inherited here so the nested installer consumes the
# root policy; configuring another prefix inside the submodule would duplicate
# packages and make clean VM behavior differ from the image workflow.
echo "--- Building truacp ---"
[[ -f acp/package.json && -f acp/pi.version ]] \
  || fail "acp source is missing (it is vendored in this repository; check the checkout)"
[[ -f acp/pi-acp/package.json ]] \
  || fail "vendored pi-acp source is missing (check the checkout)"
[[ -x acp/setup.sh ]] || chmod +x acp/setup.sh
(cd acp && ./setup.sh) || fail "truacp build/install failed"
command -v truacp &>/dev/null || fail "truacp not on PATH after install (expected ~/.local/bin/truacp)"
ok "truacp installed ($(command -v truacp))"

# Ensure the shell PATH matches the image ordering, including BOTH the Go toolchain
# dir (GOROOT/bin — where `go` itself lives, via g) and the Go install bin dir
# (GOBIN/GOPATH-bin — where air lands), so a fresh shell finds `go` AND `air`.
# Omitting GOROOT/bin makes `go` vanish, which in turn hides air.
#
# WHY both files: Ubuntu's stock ~/.bashrc returns early for non-interactive
# shells, so a PATH line appended there is dead code under `bash -lc` (and under
# `ssh <host> <cmd>`) — that is how `pi`/`codex` end up "installed but
# not found". ~/.profile is read by login shells regardless of interactivity, so
# it is the file that actually carries the toolchain. ~/.bashrc keeps the same
# ordering for interactive non-login shells, which never source ~/.profile.
GO_ROOT_BIN="$(go env GOROOT)/bin"
IMAGE_PATH="\$HOME/.local/bin:${NPM_GLOBAL_BIN}:\$HOME/.ops/linux-${ARCH}/bin:${GO_ROOT_BIN}:${GO_BIN}:/usr/local/bin:/usr/bin:/bin"
for shell_rc in "$HOME/.profile" "$HOME/.bashrc"; do
  if ! grep -qF "$IMAGE_PATH" "$shell_rc" 2>/dev/null; then
    echo "export PATH=\"$IMAGE_PATH\"" >> "$shell_rc"
    ok "added image PATH ordering to ${shell_rc/#$HOME/\~}"
  fi
done


# OpenServerless bash aliases/prompt: only inside the Trustant VMs (Lima or WSL
# "trudev"). A native Ubuntu host keeps its own ~/.bash_aliases untouched.
if [[ "${WSL_DISTRO_NAME:-}" == "trudev" ]] || [[ -d /mnt/lima-cidata && "$(hostname)" == *trudev* ]]; then
  # Download to a temporary file and move it into place only on success, so a
  # failed or partial download never truncates an existing ~/.bash_aliases.
  aliases_tmp="$(mktemp)"
  if curl -fsSL --proto '=https' --proto-redir '=https' -o "$aliases_tmp" \
    https://raw.githubusercontent.com/apache/openserverless/refs/heads/0.9.0/bash_aliases \
    && [[ -s "$aliases_tmp" ]]; then
    chmod 0644 "$aliases_tmp"
    mv -f "$aliases_tmp" ~/.bash_aliases
    ok "OpenServerless prompt installed (trudev VM)"
  else
    rm -f "$aliases_tmp"
    warn "could not fetch OpenServerless bash_aliases; ~/.bash_aliases left unchanged"
  fi
else
  ok "native host: ~/.bash_aliases left untouched"
fi


# Note: per-app AGENTS.md / .openserverless-contract.md are written at launch by
# the Go binary, and skills come from OPS_SKILLS (default trustable-ai/skills)
# cloned at launch by skills.go — setup does nothing for these.

echo ""
echo -e "${GREEN}=== Setup complete! ===${NC}"
echo "Restart your shell or run: source ~/.profile"
echo "Then run ./run.sh inside the VM."
