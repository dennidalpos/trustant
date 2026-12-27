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
# start.sh — bring up a Trustant development environment. Two hosts, one script,
# selected by `uname -s` (see spec/start.md):
#
#   macOS  — provisions a local Trustant VM with Lima and wires it up so the
#            rest of the tooling (ssh.sh, setup.sh, build.sh, publish.sh) finds
#            it exactly where the macOS app would put it:
#            ~/Library/Application Support/Trustant/.
#   Linux  — no VM. Ubuntu/Debian already IS the environment, so the same
#            initialization runs directly on this host: install the Trustant
#            .deb when absent (a different installed version is purged after
#            confirmation), then ollama/kubefwd/gh, the k3s host-rewrite
#            proxy, the support files, and setup.sh.
#
# Plain run:   macOS boots a plain Ubuntu VM (vz), then installs the Trustant
#              .deb (k3s + helpers) inside it, installs a CPU-only ollama host
#              (localhost:11434, pinned to the image's OLLAMA_VERSION), ensures
#              gh via apt in-VM, writes the VM ip/apihost/ssh key to the
#              Trustant support dir, runs setup.sh in-VM, and finally runs
#              ./run.sh in the VM (foreground — Ctrl-C stops the dev server).
#              OLLAMA_EXTERNAL=1 skips the ollama install/enable (an
#              Ollama elsewhere owns localhost:11434, e.g. the Windows app).
#              Linux does the same minus everything that only makes sense
#              against a VM, and finishes with ./run.sh on this host (-n or -v
#              stop before it).
#   ./start.sh
#
# VS Code:     opens this folder in the VM over Remote-SSH instead of running
#              run.sh. Accepted and ignored on Linux, where the sources are
#              already local.
#   ./start.sh -v
#
# Neither:     same as a plain run, but finishes without run.sh or VS Code.
#   ./start.sh -n
#
# MCP server:  a plain run also registers the MCP server of this Trustant in
#              Claude Code, Claude Desktop and Codex, when installed, for as long
#              as ./run.sh runs (spec/22-mcpserver.md). -m provisions like -n and
#              leaves it registered; -c removes it. TRUSTANT_SKIP_MCP=1 makes a
#              plain run leave the agents alone.
#   ./start.sh -m
#   ./start.sh -c
#
# Stop:        stops the VM without deleting it, so a later ./start.sh restarts
#              it (no reinstall). macOS only.
#   ./start.sh -s
#
# Teardown:    stops and deletes the VM. macOS only.
#   ./start.sh -k
#
# The ~4GB package is downloaded+cached on the HOST (under dist/) before the
# VM boots, then copied in and installed over `limactl shell`. Installing this
# way — rather than as a Lima `provision` script — avoids limactl start's ~10min
# readiness timeout, and caching on the host makes re-runs skip the download.
# The VM itself lives in ./data/lima (LIMA_HOME).
# On Linux the same cached .deb is copied into /tmp, installed straight into
# this machine with sudo, and the /tmp copy removed.
#
# The ~1.5GB ollama release tarball is cached in dist/ the same way and for the
# same reason: dist/ outlives the VM, so `./start.sh -k && ./start.sh` reinstalls
# both from disk instead of re-downloading ~5.5GB.
#
set -euo pipefail

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; NC='\033[0m'
ok()   { echo -e "${GREEN}✓ $1${NC}"; }
warn() { echo -e "${YELLOW}⚠ $1${NC}"; }
fail() { echo -e "${RED}✗ $1${NC}"; exit 1; }

usage() {
  cat <<'USAGE'
Usage: ./start.sh [-n | -v | -m | -c | -s | -k | -h]

  (none)  provision (or resume) the environment, then run ./run.sh and register
          the MCP server in the agents found until it ends
  -n      provision, then stop without run.sh or VS Code
  -v      provision, then open VS Code over Remote-SSH (macOS; Linux: as -n)
  -m      as -n, and register the MCP server in the agents found, to stay
  -c      remove the MCP server from the agents, and trumcp
  -s      stop the Lima VM without deleting it (macOS only)
  -k      stop and delete the Lima VM (macOS only)
  -h      print this help (also --help)
USAGE
}

# Validate the arguments before anything is provisioned: an unknown option or
# a typo must not fall through to a full start.
case "${1:-}" in
  ""|-n|-v|-m|-c|-s|-k) ;;
  -h|--help) usage; exit 0 ;;
  *) usage >&2; fail "unknown option: $1" ;;
esac
if (( $# > 1 )); then
  usage >&2
  fail "too many arguments: $*"
fi

# --- remove the MCP server: ./start.sh -c ------------------------------------
# trumcp runs on this host, next to the agents; no VM is needed to remove it.
TRUMCP_BIN="$HOME/.local/bin/trumcp"
if [[ "${1:-}" == "-c" ]]; then
  if [[ ! -x "$TRUMCP_BIN" ]]; then
    warn "$TRUMCP_BIN not found: nothing to remove"
    exit 0
  fi
  "$TRUMCP_BIN" --clean || fail "the MCP server was not removed everywhere; $TRUMCP_BIN is kept"
  rm -f "$TRUMCP_BIN"
  ok "MCP server removed from the agents, $TRUMCP_BIN deleted"
  exit 0
fi

cd "$(dirname "$0")"
# shellcheck source=scripts/apt.sh
source ./scripts/apt.sh

# Host dispatch. macOS runs the Lima path; Ubuntu/Debian runs everything
# natively. Any other OS is unsupported — the whole flow is apt/dpkg-based.
NATIVE_LINUX=false
case "$(uname -s)" in
  Darwin) ;;
  Linux)  NATIVE_LINUX=true ;;
  *) fail "start.sh supports macOS (Lima VM) and Ubuntu Linux, not $(uname -s)" ;;
esac

VM_NAME="trudev"
# The macOS app's support dir is a fixed Apple location; on Linux there is no
# such app, so the same two files (current.ip, apihost) live under XDG config.
# app_config.go's apihostFilePath() resolves the identical path per OS.
if $NATIVE_LINUX; then
  SUPPORT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/trustant"
else
  SUPPORT_DIR="$HOME/Library/Application Support/Trustant"
fi
# The VM lives in this checkout, under data/lima, not in ~/.lima: LIMA_HOME
# moves Lima's whole home (instances and _config), and every limactl call below
# inherits it. A VM left in ~/.lima by an older start.sh is ignored, not moved.
# shellcheck disable=SC2155  # the exact export form is asserted by start_script_test.go
export LIMA_HOME="$(pwd)/data/lima"
LIMA_KEY="$LIMA_HOME/_config/user"           # shared identity limactl ssh uses
# The cluster package is published on pub.trustant.ai under a fixed naming
# scheme, truserverless_<version>_<arch>.deb, so the URL is built directly from
# the pinned version and the host arch — there is no index to resolve.
TRUSERVERLESS_BASE_URL="https://pub.trustant.ai/truserverless"
# truserverless.txt pins WHICH package version gets installed, so it is a hard
# pin: unlike TRUSTANT_VERSION below there is no "unknown" fallback, because an
# empty value here would silently install something other than what the repo
# declares. A missing or bogus pin must fail loudly instead.
TRUSERVERLESS_VERSION="$(head -n1 truserverless.txt 2>/dev/null | tr -d '[:space:]')"
[[ -n "$TRUSERVERLESS_VERSION" ]] \
  || fail "truserverless.txt not found or empty — it must pin the Trustant Serverless package version (e.g. 0.1.0+f1553b)"
# The release identity lives in version.txt (tagged form, e.g. v0.4.0) and is the
# single source shared with build.sh/hotfix.sh/run.sh. It identifies the Trustant
# APP release and is unrelated to TRUSERVERLESS_VERSION above, which identifies
# the cluster package — the two version files are deliberately separate. The
# numeric form is used, so strip the leading "v".
TRUSTANT_VERSION="$(head -n1 version.txt 2>/dev/null | tr -d '[:space:]')"
TRUSTANT_VERSION="${TRUSTANT_VERSION#v}"
if [[ -z "$TRUSTANT_VERSION" ]]; then
  TRUSTANT_VERSION="unknown"
  warn "version.txt not found or empty"
fi
DIST_DIR="dist"                              # host-side cache (.deb + ollama tarball)

# CPU-only ollama is installed as a host process in the VM (localhost:11434); the
# app mostly uses cloud models. Defaults to the image's version (the ARG line in
# image/Dockerfile) so the VM matches the container — set OLLAMA_VERSION here or
# in the environment to override it. The ~1.5GB release tarball is cached on the
# HOST under dist/ (like the .deb), so destroying and recreating the VM installs
# from disk instead of downloading again; changing the version below just names a
# different cache entry and downloads that one once.
OLLAMA_VERSION="${OLLAMA_VERSION:-$(grep -m1 '^ARG OLLAMA_VERSION=' image/Dockerfile 2>/dev/null | cut -d= -f2 | tr -d ' ')}"
# The tarball is verified against the SHA-256 pinned next to that ARG line;
# overriding the version also requires OLLAMA_SHA256 with the digest of the
# tarball for this architecture.
OLLAMA_IMAGE_VERSION="$(grep -m1 '^ARG OLLAMA_VERSION=' image/Dockerfile 2>/dev/null | cut -d= -f2 | tr -d ' ')"
OLLAMA_SHA_AMD64="$(grep -m1 '^ARG OLLAMA_SHA_AMD64=' image/Dockerfile 2>/dev/null | cut -d= -f2 | tr -d ' ')"
OLLAMA_SHA_ARM64="$(grep -m1 '^ARG OLLAMA_SHA_ARM64=' image/Dockerfile 2>/dev/null | cut -d= -f2 | tr -d ' ')"
GH_VERSION="$(grep -m1 '^ARG GH_VERSION=' image/Dockerfile 2>/dev/null | cut -d= -f2 | tr -d ' ')"

# Keep the release identity and both supported archive digests in source so a
# clean VM never depends on a mutable "latest" asset.
KUBEFWD_VERSION="1.25.18"
KUBEFWD_SHA_AMD64="457988d3b8fb3b39889b680e44be3b3804c0ae739602361110a94643168975b9"
KUBEFWD_SHA_ARM64="69773325ea72b2eff410aad34437f5277c920961f437ad84ed7d154538260574"

# The current macOS user + the folder start.sh runs from. Both are mirrored into
# the VM: a guest user with the same name and UID owns a virtiofs mount of this
# folder at the same path, so files edited in the VM keep the host's ownership.
HOST_USER="$(id -un)"
HOST_UID="$(id -u)"
MOUNT_DIR="$(pwd)"
ENV_FILE="$MOUNT_DIR/.env"
ENV_DIST_FILE="$MOUNT_DIR/.env.dist"

# mcp, acp and its pi-acp are vendored in this repository. Test the leaves
# explicitly so an incomplete checkout cannot reach the VM setup with a partial
# runtime source tree.
check_runtime_sources() {
  [[ -f "$MOUNT_DIR/mcp/package.json" ]] || fail "mcp source is unavailable (vendored in this repository)"
  [[ -f "$MOUNT_DIR/acp/package.json" ]] || fail "acp source is unavailable (vendored in this repository)"
  [[ -f "$MOUNT_DIR/acp/pi-acp/package.json" ]] || fail "vendored pi-acp source is unavailable"
  ok "runtime sources are available"
}

# The provisioning payloads below are plain Ubuntu bash and identical on both
# hosts — the only difference is WHERE they run. These two wrappers are that
# difference, so every payload heredoc stays host-agnostic.
#
#   run_privileged VAR=val ... <<'GUEST'   — as root, in the VM (macOS) or here (Linux)
#   run_guest      <cmd> [args...]         — as the normal user, same choice
#
# Payloads install packages with apt_get (scripts/apt.sh), which is sent along with
# them. APT_QUIET is for what calls apt by itself, such as the Ollama installer:
# these blocks run with no pty, so apt's needrestart hook would print its
# "Restarting services..." report with bare LFs (a staircase whenever the host tty
# is raw) — besides being pointless on a fresh machine.
APT_QUIET=(DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 NEEDRESTART_MODE=a)
run_privileged() {
  local payload
  payload="$(declare -f apt_get; cat)"
  set -- "${APT_QUIET[@]}" APT_LOCK_TIMEOUT="${APT_LOCK_TIMEOUT:-300}" "$@"
  if $NATIVE_LINUX; then
    sudo -n env "$@" bash -euo pipefail -s <<<"$payload"
  else
    limactl shell "$VM_NAME" sudo env "$@" bash -euo pipefail -s <<<"$payload"
  fi
}

# Defensive: a provisioning child that leaves the terminal in a raw mode would
# garble everything after it, run.sh included. No-op without a terminal.
# When start.sh runs from a terminal, any
# `limactl shell` that inherits it runs `ssh -t` and switches the host tty to
# raw; an ssh that dies uncleanly leaves it raw and every later line
# staircases. Non-interactive calls therefore read </dev/null, and only
# setup.sh and run.sh keep the terminal, with restore_tty before and after.
restore_tty() {
  [[ -t 0 ]] && stty sane 2>/dev/null || true
}
# On Ctrl-C/TERM restore the tty too; the EXIT traps below still run.
trap 'restore_tty; exit 130' INT TERM

# ^C during limactl start leaves Lima's detached hostagent booting the VM.
# Shut it down; a VM created by this run is deleted, since the next run would
# otherwise take the existing-VM path and skip provisioning. See issue #220.
start_vm() {
  local on_abort="$1"; shift
  # shellcheck disable=SC2064  # $on_abort is expanded now on purpose
  trap "start_vm_abort $on_abort" INT TERM
  restore_tty
  local rc=0
  limactl start "$@" || rc=$?
  trap 'restore_tty; exit 130' INT TERM
  restore_tty
  return $rc
}

start_vm_abort() {
  trap - INT TERM
  restore_tty
  echo; warn "interrupted — shutting down VM '$VM_NAME'"
  limactl stop -f "$VM_NAME" >/dev/null 2>&1 || true
  if [[ "$1" == delete ]]; then
    limactl delete -f "$VM_NAME" >/dev/null 2>&1 || true
  fi
  exit 130
}

run_guest() {
  if $NATIVE_LINUX; then
    "$@"
  else
    limactl shell "$VM_NAME" "$@"
  fi
}

# Ensure the k3s API serving cert covers the host-reachable lima0 IP, so any
# host-side kubeconfig using that address verifies. The in-VM setup keeps its
# local 127.0.0.1 endpoint; this SAN is only for host-side `kubectl`/`ops`.
# Idempotent: only regenerates the cert when the IP isn't a SAN yet.
ensure_tls_san() {
  local IP="$1"
  echo "--- Ensuring k3s API cert covers $IP ---"
  run_privileged IP="$IP" <<'GUEST'
# Already a SAN on the live cert? then nothing to do.
if echo | openssl s_client -connect "127.0.0.1:6443" 2>/dev/null \
     | openssl x509 -noout -text 2>/dev/null \
     | grep -q "IP Address:${IP}\b"; then
  echo "cert already covers ${IP}"
  exit 0
fi
mkdir -p /etc/rancher/k3s
# Merge the SAN into any existing tls-san config (don't clobber other entries).
if [ -f /etc/rancher/k3s/config.yaml ] && grep -q '^tls-san:' /etc/rancher/k3s/config.yaml; then
  grep -qF "- ${IP}" /etc/rancher/k3s/config.yaml || \
    sed -i "/^tls-san:/a\\  - ${IP}" /etc/rancher/k3s/config.yaml
else
  printf 'tls-san:\n  - %s\n' "${IP}" >> /etc/rancher/k3s/config.yaml
fi
# Force k3s to reissue the serving cert with the new SAN: drop the dynamic-cert
# state and the on-disk serving cert so k3s regenerates both on restart.
rm -f /var/lib/rancher/k3s/server/tls/dynamic-cert.json \
      /var/lib/rancher/k3s/server/tls/serving-kube-apiserver.crt \
      /var/lib/rancher/k3s/server/tls/serving-kube-apiserver.key
systemctl restart k3s
# Wait for the API to come back.
for _ in $(seq 1 30); do
  k3s kubectl get --raw='/readyz' >/dev/null 2>&1 && break
  sleep 2
done
echo "cert now covers ${IP}"
GUEST
  ok "k3s API cert covers $IP"
}

# Deploy (idempotently) an nginx reverse proxy into k3s that captures requests
# addressed to the VM by IP and rewrites the Host header onto the *.miniops.me
# names traefik's ingresses actually match. Reachable from the host at:
#   http://<ip>:8080                    -> Host: miniops.me
#   http://<label>.<ip>.nip.io:8080     -> Host: <label>.miniops.me
# The S3 alias bypasses Traefik so the signed Host reaches SeaweedFS unchanged.
# Other requests go to Traefik's ClusterIP. Port 8080 is outside the package's
# :80/:443/:6443 firewall DROP.
apply_reverse_proxy() {
  local IP="$1"
  local ipre="${IP//./\\.}"   # dotted IP escaped for the nginx regex
  echo "--- Deploying host-rewrite reverse proxy into k3s ---"
  run_privileged IP="$IP" IPRE="$ipre" <<'GUEST'
# Resolve traefik's ClusterIP:port (the upstream we proxy to).
TRAEFIK_IP="$(k3s kubectl get svc -n kube-system traefik -o jsonpath='{.spec.clusterIP}')"
[ -n "$TRAEFIK_IP" ] || { echo "traefik ClusterIP not found" >&2; exit 1; }

# nginx maps the incoming Host to the miniops.me name traefik expects:
#   <ip> / <ip>.nip.io                 -> miniops.me
#   <label>.<ip>.nip.io                -> <label>.miniops.me
# The default (anything else) is passed through unchanged.
k3s kubectl apply -f - <<YAML
apiVersion: v1
kind: ConfigMap
metadata:
  name: apihost-proxy
  namespace: openserverless
data:
  nginx.conf: |
    user nginx;
    worker_processes auto;
    events { worker_connections 1024; }
    http {
      resolver 10.43.0.10 valid=30s;
      map \$host \$upstream_host {
        default                                      \$host;
        s3.${IP}.nip.io                              \$http_host;
        "~^(?:www\\.)?${IPRE}(?::\\d+)?\$"            miniops.me;
        "~^(?:www\\.)?${IPRE}\\.nip\\.io(?::\\d+)?\$" miniops.me;
        "~^(?<label>[^.]+)\\.${IPRE}\\.nip\\.io(?::\\d+)?\$" \${label}.miniops.me;
      }
      map \$host \$upstream_endpoint {
        default             ${TRAEFIK_IP}:80;
        s3.${IP}.nip.io      seaweedfs.openserverless.svc.cluster.local:9000;
      }
      server {
        listen 8080;
        # As in scripts/proxy.sh: the Nginx default of 1 MiB refused, with HTTP
        # 413, the zip of an action over about 780 KB. OpenWhisk has its own limit.
        client_max_body_size 0;
        location / {
          proxy_http_version 1.1;
          proxy_set_header Host \$upstream_host;
          proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
          proxy_set_header X-Forwarded-Proto \$scheme;
          # Traefik overwrites X-Forwarded-Host with the rewritten Host.
          proxy_set_header X-Trustant-Client-Host \$http_host;
          # TruACP streams session updates over /ws. HTTP/1.1 alone does not
          # preserve an Upgrade across this extra Lima proxy hop, so forwarding
          # the browser headers is required to avoid turning /ws into a 404 GET.
          proxy_set_header Upgrade \$http_upgrade;
          proxy_set_header Connection "upgrade";
          proxy_buffering off;
          proxy_request_buffering off;
          proxy_read_timeout 600s;
          proxy_send_timeout 600s;
          proxy_pass http://\$upstream_endpoint;
        }
      }
    }
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: apihost-proxy
  namespace: openserverless
spec:
  replicas: 1
  selector:
    matchLabels: { app: apihost-proxy }
  template:
    metadata:
      labels: { app: apihost-proxy }
    spec:
      containers:
        - name: nginx
          image: nginx:1.27-alpine
          ports: [{ containerPort: 8080 }]
          volumeMounts:
            - name: conf
              mountPath: /etc/nginx/nginx.conf
              subPath: nginx.conf
      volumes:
        - name: conf
          configMap: { name: apihost-proxy }
---
apiVersion: v1
kind: Service
metadata:
  name: apihost-proxy
  namespace: openserverless
spec:
  type: LoadBalancer
  selector: { app: apihost-proxy }
  ports:
    - name: http
      port: 8080
      targetPort: 8080
YAML

# Roll the deployment so a changed ConfigMap (new IP) is picked up.
k3s kubectl -n openserverless rollout restart deploy/apihost-proxy

# WSL can leave the old pod wedged in Terminating — its sandbox teardown never
# completes against that kernel — and `rollout status` then sits on
#   Waiting for deployment "apihost-proxy" rollout to finish:
#   1 old replicas are pending termination...
# until it times out, which under `set -e` aborts the whole run at a step that is
# otherwise idempotent. Drop the pods outright (the Deployment recreates them) so
# the wait only ever tracks a fresh ReplicaSet. --ignore-not-found keeps this a
# no-op on a first install, where there is no pod yet.
k3s kubectl -n openserverless delete pod -l app=apihost-proxy \
  --force --grace-period=0 --ignore-not-found

k3s kubectl -n openserverless rollout status deploy/apihost-proxy --timeout=300s
echo "reverse proxy deployed (upstream traefik ${TRAEFIK_IP}:80)"
GUEST
  ok "reverse proxy listening on :8080"
}

# SHA-256 of a file; macOS has shasum, Linux sha256sum.
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

# verify_ollama_file <file> <expected>: a mismatch deletes the file and stops.
verify_ollama_file() {
  local actual
  actual="$(sha256_of "$1")"
  [[ "$actual" == "$2" ]] && return 0
  rm -f "$1"
  fail "ollama tarball checksum mismatch for $1 (expected $2, got ${actual:-nothing}); the file was deleted"
}

# Resolve + cache the ollama release tarball for the guest arch into dist/,
# downloading it only when the cache entry is absent. Cached and downloaded
# files are both verified against the pinned SHA-256. Sets the global
# OLLAMA_TARBALL, left empty when no tarball could be obtained: ensure_ollama
# then succeeds only if the pinned version is already installed. There is no
# fallback to the upstream install script, which cannot be verified.
#
# WHY this is cached at all: upstream's install.sh always re-downloads ~1.5GB and
# offers no local-artifact option, so `./start.sh -k && ./start.sh` used to pay
# for the whole thing again. dist/ lives on the host — outside the VM's lifetime
# — so a recreated VM reuses it, exactly as it does for the ~4GB .deb.
ensure_ollama_tarball() {
  OLLAMA_TARBALL=""
  [[ -n "${OLLAMA_VERSION:-}" ]] ||
    fail "OLLAMA_VERSION is empty — check the ARG line in image/Dockerfile"

  local ARCH SHA URL FILE TMP
  # The guest runs the host arch (vz on macOS, this machine on Linux/WSL).
  case "$(uname -m)" in
    arm64|aarch64) ARCH=arm64; SHA="${OLLAMA_SHA_ARM64:-}" ;;
    x86_64|amd64)  ARCH=amd64; SHA="${OLLAMA_SHA_AMD64:-}" ;;
    *) fail "unsupported ollama architecture: $(uname -m)" ;;
  esac
  [[ "$OLLAMA_VERSION" == "${OLLAMA_IMAGE_VERSION:-}" ]] || SHA=""
  SHA="${OLLAMA_SHA256:-$SHA}"
  [[ -n "$SHA" ]] ||
    fail "no pinned SHA-256 for ollama ${OLLAMA_VERSION} (${ARCH}) — set OLLAMA_SHA256"

  FILE="${DIST_DIR}/ollama-${OLLAMA_VERSION}-linux-${ARCH}.tar.zst"
  mkdir -p "$DIST_DIR"

  if [[ -s "$FILE" ]]; then
    verify_ollama_file "$FILE" "$SHA"
    OLLAMA_TARBALL="$FILE"
    ok "Using cached ollama tarball: $FILE"
    return 0
  fi

  URL="https://github.com/ollama/ollama/releases/download/v${OLLAMA_VERSION}/ollama-linux-${ARCH}.tar.zst"
  echo "--- Downloading ollama ${OLLAMA_VERSION} (~1.5GB) -> $FILE ---"
  # Download to a temp file then move into place, so an interrupted download
  # never leaves a truncated cache entry that later runs would trust.
  TMP="${FILE}.part"
  if ! curl -fL --retry 3 -o "$TMP" "$URL"; then
    rm -f "$TMP"
    warn "ollama download failed — continuing only if ${OLLAMA_VERSION} is already installed"
    return 0
  fi
  verify_ollama_file "$TMP" "$SHA"
  mv "$TMP" "$FILE"
  OLLAMA_TARBALL="$FILE"
  ok "Downloaded $FILE"
}

# Install ollama as a host process, pinned to OLLAMA_VERSION, and enable its
# service so it serves on localhost:11434 (the app's OLLAMA_ENDPOINT).
# In the VM this is necessarily CPU-only — Apple's vz gives the Linux guest no
# GPU passthrough — which is fine since the app mostly uses cloud models.
# Idempotent: skips the install when ollama is already present at the pinned version.
#
# Installs from the host-cached tarball (ensure_ollama_tarball) when there is
# one, so a rebuilt VM never re-downloads. The extraction and the systemd unit
# below reproduce what upstream's install.sh does for this case. Without a
# verified tarball it only accepts an already installed pinned version.
ensure_ollama() {
  # OLLAMA_EXTERNAL=1: Ollama runs elsewhere (e.g. the Windows app) and owns
  # localhost:11434. Do not install or enable the local service — on WSL the
  # relay would otherwise forward 127.0.0.1:11434 to the distro's Ollama.
  if [[ "${OLLAMA_EXTERNAL:-}" == "1" ]]; then
    ok "OLLAMA_EXTERNAL=1 — leaving the local ollama service alone"
    return 0
  fi
  if $NATIVE_LINUX; then
    echo "--- Ensuring ollama on this host (localhost:11434) ---"
  else
    echo "--- Ensuring CPU ollama in the VM (localhost:11434) ---"
  fi

  # Check before ensure_ollama_tarball, so an installed ollama costs no ~1.5GB
  # download (upstream 6c93647a, issue #302). Same test as the guest script
  # below. Unlike upstream this skips only the download: the guest script still
  # runs and makes sure the service answers on localhost:11434.
  OLLAMA_TARBALL=""
  if ! run_privileged OLLAMA_VERSION="${OLLAMA_VERSION:-}" <<'GUEST'
have="$(command -v ollama >/dev/null 2>&1 && ollama --version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1 || true)"
[ -n "$have" ] && [ -f /etc/systemd/system/ollama.service ] && { [ -z "$OLLAMA_VERSION" ] || [ "$have" = "$OLLAMA_VERSION" ]; }
GUEST
  then
    ensure_ollama_tarball
  fi

  # The guest sees the worktree at the same path it has on the host, so the
  # cache entry needs no copy — pass its path straight through.
  run_privileged \
    OLLAMA_VERSION="${OLLAMA_VERSION:-}" \
    OLLAMA_TARBALL="${OLLAMA_TARBALL:+$MOUNT_DIR/$OLLAMA_TARBALL}" \
    <<'GUEST' || fail "ollama is not installed or not serving on localhost:11434 (see above)"
have="$(command -v ollama >/dev/null 2>&1 && ollama --version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1 || true)"
# "Installed" means the whole install, not just a bin/ollama that reports its
# version: the unit is the last file written, by this script and by upstream's
# install.sh alike, so without it a previous install did not finish (upstream
# c5e98d7b).
if [ -n "$have" ] && [ -f /etc/systemd/system/ollama.service ] && { [ -z "$OLLAMA_VERSION" ] || [ "$have" = "$OLLAMA_VERSION" ]; }; then
  echo "ollama already installed (${have})"
elif [ -n "$OLLAMA_TARBALL" ] && [ -s "$OLLAMA_TARBALL" ]; then
  echo "installing ollama ${OLLAMA_VERSION} from the host cache"
  command -v zstd >/dev/null 2>&1 || {
    apt_get update -qq && apt_get install -y -qq zstd
  }
  # Extract into a staging dir on the same filesystem and move into place only
  # once the whole archive is out. Reading the tarball off the mount fails
  # transiently on WSL (drvfs: "zstd: error 37 : Read error"), and extracting
  # straight into /usr/local then left a bin/ollama without its lib/ollama,
  # which the version check above accepted on the next start. So: retried, and
  # a failed attempt leaves /usr/local exactly as it was.
  attempt=1
  while :; do
    staging="$(mktemp -d /usr/local/.ollama-XXXXXX)"
    if zstd -d -c -f "$OLLAMA_TARBALL" | tar -xf - -C "$staging" && [ -x "$staging/bin/ollama" ]; then
      break
    fi
    rm -rf "$staging"
    if [ "$attempt" -ge 3 ]; then
      echo "could not extract $OLLAMA_TARBALL after $attempt attempts" >&2
      exit 1
    fi
    echo "extracting the ollama tarball failed (attempt $attempt of 3), retrying in 5s" >&2
    attempt=$((attempt + 1))
    sleep 5
  done
  # Same layout upstream installs: bin/ollama + lib/ollama/* under /usr/local,
  # with the stale lib/ollama removed first so an upgrade cannot mix versions.
  install -o0 -g0 -m755 -d /usr/local/bin /usr/local/lib
  rm -rf /usr/local/lib/ollama
  if [ -d "$staging/lib/ollama" ]; then mv "$staging/lib/ollama" /usr/local/lib/ollama; fi
  mv -f "$staging/bin/ollama" /usr/local/bin/ollama
  rm -rf "$staging"

  # The service account and unit upstream's install.sh would have created.
  id ollama >/dev/null 2>&1 || useradd -r -s /bin/false -U -m -d /usr/share/ollama ollama
  cat >/etc/systemd/system/ollama.service <<'UNIT'
[Unit]
Description=Ollama Service
After=network-online.target

[Service]
ExecStart=/usr/local/bin/ollama serve
User=ollama
Group=ollama
Restart=always
RestartSec=3
Environment="PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

[Install]
WantedBy=default.target
UNIT
  systemctl daemon-reload
  # `enable --now` below leaves a running service alone, so after an upgrade the
  # old binary would keep serving until the next boot.
  systemctl restart ollama 2>/dev/null || true
else
  echo "no verified ollama ${OLLAMA_VERSION} tarball and that version is not installed." >&2
  echo "Re-run with network access, or put the tarball in dist/, or set OLLAMA_EXTERNAL=1." >&2
  exit 1
fi
# Make sure the service is up on 127.0.0.1:11434. Without systemd as init (a
# WSL distro without systemd=true) there is no service to start; run.sh starts
# `ollama serve` itself there, so only a systemd host is checked and must
# answer, instead of reporting success for a service that never came up.
if [ -d /run/systemd/system ]; then
  systemctl enable --now ollama 2>/dev/null || true
  up=false
  for _ in $(seq 1 30); do
    if curl -fsS --max-time 2 http://127.0.0.1:11434/api/version >/dev/null 2>&1; then
      up=true
      break
    fi
    sleep 1
  done
  if [ "$up" != true ]; then
    echo "ollama did not answer on 127.0.0.1:11434 within 30s; last service log:" >&2
    journalctl -u ollama -n 30 --no-pager >&2 || true
    exit 1
  fi
else
  echo "no systemd: the ollama service is not started here (run.sh starts ollama serve)"
fi
GUEST
  if $NATIVE_LINUX; then
    ok "ollama serving on localhost:11434"
  else
    ok "ollama serving on localhost:11434 in the VM"
  fi
}

# Install the exact Linux kubefwd consumed by repository-root run.sh. WHY:
# Trustant and its MCP children execute outside k3s in development, while
# production runs inside a pod; a checked release binary gives the development
# host temporary service reachability without mutating its permanent resolver
# configuration.
ensure_kubefwd() {
  if $NATIVE_LINUX; then
    echo "--- Ensuring kubefwd ${KUBEFWD_VERSION} on this host ---"
  else
    echo "--- Ensuring kubefwd ${KUBEFWD_VERSION} in the VM ---"
  fi
  run_privileged \
    KUBEFWD_VERSION="$KUBEFWD_VERSION" \
    KUBEFWD_SHA_AMD64="$KUBEFWD_SHA_AMD64" \
    KUBEFWD_SHA_ARM64="$KUBEFWD_SHA_ARM64" \
    <<'GUEST'
installed_version="$(
  /usr/local/bin/kubefwd version 2>/dev/null \
    | grep -oE 'v?[0-9]+\.[0-9]+\.[0-9]+' | head -1 | sed 's/^v//' || true
)"
if [ "$installed_version" = "$KUBEFWD_VERSION" ]; then
  echo "kubefwd ${installed_version} already installed"
  exit 0
fi

case "$(uname -m)" in
  x86_64|amd64)
    archive_arch="x86_64"
    expected_sha="$KUBEFWD_SHA_AMD64"
    ;;
  aarch64|arm64)
    archive_arch="arm64"
    expected_sha="$KUBEFWD_SHA_ARM64"
    ;;
  *)
    echo "unsupported kubefwd architecture: $(uname -m)" >&2
    exit 1
    ;;
esac

tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT
archive="$tmp_dir/kubefwd.tar.gz"
url="https://github.com/txn2/kubefwd/releases/download/v${KUBEFWD_VERSION}/kubefwd_Linux_${archive_arch}.tar.gz"
curl -fsSL --retry 3 -o "$archive" "$url"
printf '%s  %s\n' "$expected_sha" "$archive" | sha256sum -c -
tar -C "$tmp_dir" -xzf "$archive"
[ -x "$tmp_dir/kubefwd" ] || {
  echo "kubefwd archive did not contain an executable" >&2
  exit 1
}

# Install then rename on the same filesystem so an interrupted update cannot
# leave /usr/local/bin/kubefwd partially written.
install -m 0755 "$tmp_dir/kubefwd" "/usr/local/bin/.kubefwd-${KUBEFWD_VERSION}.tmp"
mv -f "/usr/local/bin/.kubefwd-${KUBEFWD_VERSION}.tmp" /usr/local/bin/kubefwd
installed_version="$(
  /usr/local/bin/kubefwd version 2>/dev/null \
    | grep -oE 'v?[0-9]+\.[0-9]+\.[0-9]+' | head -1 | sed 's/^v//' || true
)"
[ "$installed_version" = "$KUBEFWD_VERSION" ] || {
  echo "kubefwd validation failed: expected ${KUBEFWD_VERSION}, got ${installed_version:-unknown}" >&2
  exit 1
}
GUEST
  ok "kubefwd ${KUBEFWD_VERSION} installed at /usr/local/bin/kubefwd"
}

# Bootstrap gh with apt during provisioning so a fresh environment has the CLI
# even before setup.sh applies the pinned runtime convergence.
ensure_gh_apt() {
  if $NATIVE_LINUX; then
    echo "--- Ensuring GitHub CLI via apt on this host ---"
  else
    echo "--- Ensuring GitHub CLI via apt in the VM ---"
  fi
  run_privileged <<'GUEST'
if dpkg-query -W -f='${Status}' gh 2>/dev/null | grep -q 'install ok installed'; then
  echo "gh apt package already installed"
  exit 0
fi
# Some distro archives do not carry gh: use GitHub's own apt repository.
type -p wget >/dev/null || { apt_get update -qq && apt_get install -y -qq wget; }
mkdir -p -m 755 /etc/apt/keyrings
out="$(mktemp)"
wget -nv -O "$out" https://cli.github.com/packages/githubcli-archive-keyring.gpg
install -m 0644 "$out" /etc/apt/keyrings/githubcli-archive-keyring.gpg
rm -f "$out"
mkdir -p -m 755 /etc/apt/sources.list.d
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
  > /etc/apt/sources.list.d/github-cli.list
apt_get update -qq
apt_get install -y -qq gh
GUEST
  if $NATIVE_LINUX; then
    ok "GitHub CLI apt package is installed"
  else
    ok "GitHub CLI apt package is installed in the VM"
  fi
}

# jq is installed during provisioning — not only because the tooling reads JSON,
# but because wait_for_openwhisk below parses /api/info with it and must not be
# the thing that discovers jq is missing.
ensure_jq() {
  if $NATIVE_LINUX; then
    echo "--- Ensuring jq via apt on this host ---"
  else
    echo "--- Ensuring jq via apt in the VM ---"
  fi
  run_privileged <<'GUEST'
if command -v jq >/dev/null 2>&1; then
  echo "jq already installed ($(jq --version 2>/dev/null))"
  exit 0
fi
apt_get update -qq
apt_get install -y -qq jq
GUEST
  if $NATIVE_LINUX; then
    ok "jq is installed"
  else
    ok "jq is installed in the VM"
  fi
}

# Install the host-rewrite proxy catch-all with ./scripts/proxy.sh (see
# spec/17-proxy.md) rather than `ops truinst proxy install`, so the configuration
# lives in this repo and is reviewable here. It installs nginx with apt-get and
# serves :8911, rewriting Host to <label>.miniops.me for the upstream.
#
# Must still run AFTER setup.sh, which supplies the toolchain and kubeconfig the
# surrounding steps depend on. Idempotent — the site file is regenerated in full
# on every run.
#
# Fatal on failure: without the catch-all the app is unreachable through the
# reverse proxy, and a warning here would only defer that confusion to the user.
ensure_openserverless_proxy() {
  local where=" in the VM"
  if $NATIVE_LINUX; then where=""; fi
  echo "--- Installing the host-rewrite proxy catch-all${where} ---"
  # `bash ./scripts/proxy.sh` rather than `./scripts/proxy.sh`: on WSL the exec bit of a
  # Windows-hosted file depends on the automount options, so a checkout can
  # present the script as non-executable however git records its mode.
  if $NATIVE_LINUX; then
    bash ./scripts/proxy.sh || fail "proxy.sh failed"
  else
    # Same invocation style as the setup.sh call: as the mirrored user, in the
    # mounted repo dir, so the script is the worktree's own copy.
    limactl shell --workdir "$MOUNT_DIR" "$VM_NAME" bash ./scripts/proxy.sh </dev/null \
      || fail "proxy.sh failed in the VM"
  fi
  ok "host-rewrite proxy catch-all installed"
}

# Loopback :80 reaches traefik through the CNI hostPort chain of the svclb pod.
# When k3s is stopped or crashes (package install, WSL2 VM stop), CNI never
# removes the chain of the dead sandbox. The stale chain stays FIRST in
# CNI-HOSTPORT-DNAT and DNATs 127.0.0.1:80 to a pod IP that no longer exists,
# while the node address, served by kube-proxy, keeps working (#93, reproduced
# on a clean WSL2 install: loopback refused for 10+ minutes). Drop every
# hostPort chain whose sandbox is not Ready; the live chain is left untouched.
prune_stale_hostport_chains() {
  run_privileged <<'GUEST'
live="$(k3s crictl pods --state ready -q --no-trunc 2>/dev/null || true)"
[ -n "$live" ] || exit 0
iptables -t nat -S CNI-HOSTPORT-DNAT 2>/dev/null | grep -E '^-A CNI-HOSTPORT-DNAT .*id: ' | while IFS= read -r rule; do
  id="$(sed -n 's/.*id: \\"\([0-9a-f]\{64\}\)\\".*/\1/p' <<<"$rule")"
  chain="$(grep -oE 'CNI-DN-[0-9a-f]+' <<<"$rule" | head -1)"
  [ -n "$id" ] && [ -n "$chain" ] || continue
  grep -qx "$id" <<<"$live" && continue
  echo "removing stale hostPort chain $chain (sandbox $id)"
  eval "iptables -t nat -D CNI-HOSTPORT-DNAT ${rule#-A CNI-HOSTPORT-DNAT }"
  iptables -t nat -F "$chain" 2>/dev/null || true
  iptables -t nat -X "$chain" 2>/dev/null || true
done || true
GUEST
}

# A ready k3s API and a present openserverless namespace do not mean OpenWhisk serves
# requests yet — the controller comes up minutes later. Block here until the
# apihost is actually usable, in two stages, so the failure says which one lost:
#   1. http://miniops.me answers at all (traefik + ingress are wired)
#   2. http://miniops.me/api/info reports description "OpenWhisk" (the controller
#      itself is serving, not just some other backend behind the same ingress)
# Runs where the cluster is: inside the VM on macOS, on this host on Linux.
wait_for_openwhisk() {
  local where=" in the VM"
  if $NATIVE_LINUX; then where=""; fi
  prune_stale_hostport_chains
  run_privileged <<'GUEST'
grep -qE '\bminiops\.me\b' /etc/hosts || echo "127.0.0.1 miniops.me" >> /etc/hosts
GUEST
  echo "--- Waiting for OpenWhisk on http://miniops.me${where} ---"
  # Stage 1 runs in 15 rounds of 10 probes (x4s = 10 minutes), pruning again
  # between rounds. On a fresh install the package's preloaded cluster was
  # built with another node IP: k3s exits on purpose once it sees the change
  # and systemd restarts it, skipping the CNI teardown, so stale hostPort rules
  # can appear after the prune above, ahead of the new pods' rules (upstream
  # #294). The prune is idempotent and leaves live sandboxes alone.
  local round=0 up=false
  while [ "$round" -lt 15 ]; do
    round=$((round + 1))
    if run_guest bash -euo pipefail -s <<'GUEST'
for _ in $(seq 1 10); do
  if curl --resolve miniops.me:80:127.0.0.1 -fsS -m 5 -o /dev/null http://miniops.me; then exit 0; fi
  sleep 4
done
exit 1
GUEST
    then up=true; break; fi
    if [ "$round" -lt 15 ]; then prune_stale_hostport_chains; fi
  done
  $up || fail "http://miniops.me never answered${where}"
  echo "http://miniops.me is answering"
  run_guest bash -euo pipefail -s <<'GUEST'
TRIES=150      # x4s = 10 minutes
DELAY=4

ready=0
for _ in $(seq 1 $TRIES); do
  desc="$(curl --resolve miniops.me:80:127.0.0.1 -fsS -m 5 http://miniops.me/api/info 2>/dev/null | jq -r .description 2>/dev/null || true)"
  if [ "$desc" = "OpenWhisk" ]; then ready=1; break; fi
  sleep $DELAY
done
[ "$ready" = 1 ] || {
  echo "http://miniops.me/api/info never reported description OpenWhisk (last: ${desc:-none})" >&2
  exit 1
}
GUEST
  ok "OpenWhisk is serving on http://miniops.me${where}"
}

# setup.sh enforces the pinned gh runtime version from image/Dockerfile. start.sh
# must fail before declaring the environment ready when gh is missing or drifted.
ensure_gh() {
  if $NATIVE_LINUX; then
    echo "--- Verifying GitHub CLI ---"
  else
    echo "--- Verifying GitHub CLI in the VM ---"
  fi
  run_privileged GH_VERSION="${GH_VERSION:-}" <<'GUEST'
command -v gh >/dev/null 2>&1 || {
  echo "gh is missing after setup.sh" >&2
  exit 1
}
if [ -n "${GH_VERSION:-}" ]; then
  have="$(gh --version 2>/dev/null | awk 'NR==1{print $3}' || true)"
  [ "$have" = "$GH_VERSION" ] || {
    echo "gh version mismatch: expected ${GH_VERSION}, got ${have:-unknown}" >&2
    exit 1
  }
fi
GUEST
  local where=" in the VM"
  if $NATIVE_LINUX; then where=""; fi
  if [[ -n "${GH_VERSION:-}" ]]; then
    ok "GitHub CLI ${GH_VERSION} available${where}"
  else
    ok "GitHub CLI available${where}"
  fi
}

# .env.dist used to put the workspace in /tmp, which Ubuntu and Debian empty at
# boot: every application would be lost. An existing .env is the user's, so it is
# only reported, never rewritten. run.sh repeats the warning where it runs.
warn_tmp_workspace() {
  # The value may be quoted and followed by a comment, as run.sh reads it.
  local end='([[:space:]]*$|[[:space:]]+#)'
  grep -qE "^[[:space:]]*WORKSPACE_DIR=(/tmp(/|$end)|\"/tmp(/|\"$end)|'/tmp(/|'$end))" "$ENV_FILE" || return 0
  local where="on this host"
  if ! $NATIVE_LINUX; then where="in the VM (./scripts/ssh.sh)"; fi
  warn "WORKSPACE_DIR in .env is under /tmp, which is emptied at boot: your applications can be lost."
  echo "    To move it, save your applications, stop Trustant and run $where:"
  echo '      mkdir -p ~/workspace && cp -a /tmp/workspace/. ~/workspace/'
  echo "    (use your own path if it is not /tmp/workspace), then set in .env:"
  echo '      WORKSPACE_DIR=$HOME/workspace'
  echo '      WORKBENCH_DIR=$HOME/workbench'
  echo "    The next start restores the checkouts from the workspace."
}

# Seed .env from .env.dist when absent, so the file exists before anything reads
# it. Never overwrite an existing .env — it holds the user's real credentials.
#
# A straight copy: .env.dist ships no <placeholder> values, so the result already
# satisfies setup.sh step 1, which hard-fails on any value still in that shape.
# Should a placeholder ever be reintroduced there, the check below names it
# rather than letting setup.sh abort mid-run.
ensure_env_file() {
  echo "--- Checking .env ---"
  if [[ -f "$ENV_FILE" ]]; then
    ok ".env already present at $ENV_FILE"
    warn_tmp_workspace
    return 0
  fi
  [[ -f "$ENV_DIST_FILE" ]] || fail ".env.dist not found at $ENV_DIST_FILE — cannot seed .env"

  cp "$ENV_DIST_FILE" "$ENV_FILE" || fail "could not write $ENV_FILE"
  ok "created .env from .env.dist"

  # Anything <placeholder>-shaped would abort setup.sh; surface it now.
  if grep -qE '^[A-Za-z_][A-Za-z0-9_]*=<.*>$' "$ENV_FILE"; then
    warn "set these values in .env before continuing:"
    grep -nE '^[A-Za-z_][A-Za-z0-9_]*=<.*>$' "$ENV_FILE" | sed 's/^/    /'
  fi
}

# Refresh host-visible VM connection metadata and SSH access files.
refresh_support_files() {
  echo "--- Reading VM IP ---"
  local IP
  IP="$(limactl shell "$VM_NAME" hostname -I </dev/null 2>/dev/null | tr ' ' '\n' \
          | grep -E '^192\.168\.252\.' | head -1 || true)"
  if [[ -z "$IP" ]]; then
    # Fallback: address on the lima0 interface, whatever its subnet.
    IP="$(limactl shell "$VM_NAME" bash -c \
      "ip -4 -o addr show lima0 2>/dev/null | awk '{print \$4}' | cut -d/ -f1" </dev/null 2>/dev/null || true)"
  fi
  [[ -n "$IP" ]] || fail "could not determine host-reachable VM IP"
  ok "VM IP: $IP"

  echo "--- Writing Trustant support files ---"
  mkdir -p "$SUPPORT_DIR"

  printf '%s' "$IP" > "$SUPPORT_DIR/current.ip"
  ok "wrote current.ip -> $IP"

  # Point the apihost through the host-rewrite proxy (:8080), not bare <ip>:80.
  # A plain http://<ip>/api/info would send Host: <ip>, which traefik doesn't
  # match (404). Via <ip>.nip.io:8080 the proxy rewrites Host -> miniops.me, and
  # subdomains derived from this base (e.g. <x>.<ip>.nip.io:8080) also route.
  local APIHOST="http://${IP}.nip.io:8080"
  printf '%s' "$APIHOST" > "$SUPPORT_DIR/apihost"
  ok "wrote apihost -> $APIHOST"

  [[ -f "$LIMA_KEY" ]] || fail "Lima identity not found at $LIMA_KEY"
  cp "$LIMA_KEY" "$SUPPORT_DIR/id_ed25519"
  chmod 0600 "$SUPPORT_DIR/id_ed25519"
  [[ -f "$LIMA_KEY.pub" ]] && cp "$LIMA_KEY.pub" "$SUPPORT_DIR/id_ed25519.pub"
  ok "copied Lima key -> id_ed25519"

  echo "Checking ssh to $USER@$IP (one quick try, 10s)..."
  if probe_ssh "$IP" 10; then
    ok "ssh reaches $USER@$IP"
  else
    warn "ssh could not connect yet (key auth may need a moment)"
  fi

  ensure_guest_user
  ensure_ssh_config "$IP"
}

# Can we run a command in the VM over plain ssh, with the identity that was just
# copied into the support dir?
#
# This deliberately does NOT go through ./scripts/ssh.sh. That script is the user-facing
# wrapper: it takes no command and always `exec bash`, so calling it here opened
# an interactive shell and blocked the rest of the start — `./start.sh -v` never
# reached the step that opens VS Code, and the user was left in a VM shell.
#
# It also does not go through run_guest/limactl, because what needs proving is
# specifically that *ssh* works with *that identity*: it is the path VS Code
# Remote-SSH takes, and limactl would succeed even when ssh could not connect.
#
# BatchMode keeps a missing or unauthorized key a failure instead of a password
# prompt that would hang an unattended start.
#
# The whole attempt is bounded by $2 seconds (default 30), not just the TCP
# connect: when systemd-logind is wedged in the guest, sshd accepts the
# connection and authenticates, then pam_systemd stalls the session forever —
# ConnectTimeout never fires and an unbounded probe hangs the start (#178).
probe_ssh() {
  local IP="$1" secs="${2:-30}"
  run_bounded "$secs" ssh -n -i "$SUPPORT_DIR/id_ed25519" \
      -o BatchMode=yes -o StrictHostKeyChecking=no \
      -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 \
      -o ServerAliveInterval=2 -o ServerAliveCountMax=3 \
      "$USER@$IP" true >/dev/null 2>&1
}

# Run "$@", killing it after $1 seconds. macOS has no coreutils `timeout`.
# Returns the command's exit status, or non-zero when it was killed.
run_bounded() {
  local secs="$1"; shift
  "$@" &
  local pid=$!
  ( sleep "$secs"; kill "$pid" 2>/dev/null ) >/dev/null 2>&1 &
  local watcher=$!
  local rc=0
  wait "$pid" || rc=$?
  kill "$watcher" 2>/dev/null || true
  wait "$watcher" 2>/dev/null || true
  return "$rc"
}

# Three bounded ssh attempts against $1, each printed as it happens.
ssh_attempts() {
  local IP="$1" n
  for n in 1 2 3; do
    echo "  attempt $n/3: ssh $USER@$IP true (giving up after 30s)..."
    if probe_ssh "$IP" 30; then
      return 0
    fi
    echo "  attempt $n/3: no answer"
  done
  return 1
}

# Ubuntu 24.04's systemd-logind (255.4) can wedge on a stale pidfd: every ssh
# login then stalls in pam_systemd ("Failed to create session: Connection timed
# out") while `limactl shell` keeps working over its ControlMaster connection.
# Detect that through limactl and restart logind. Never fails the start itself.
#
# limactl may itself need a fresh ssh login, which a wedged logind stalls for
# ~25s, so the bounds are generous, and success is judged by re-checking logind
# rather than by the restart's exit status.
logind_answers() {
  run_bounded 60 limactl shell "$VM_NAME" sudo timeout 5 loginctl list-sessions >/dev/null 2>&1
}

heal_logind() {
  echo "--- Checking systemd-logind in the VM (a wedged logind stalls every ssh login; up to 60s) ---"
  if logind_answers; then
    echo "  systemd-logind answers — it is not the cause"
    return 0
  fi
  warn "systemd-logind is not answering — restarting it (sudo systemctl restart systemd-logind, up to 90s)"
  run_bounded 90 limactl shell "$VM_NAME" sudo systemctl restart systemd-logind >/dev/null 2>&1 || true
  echo "  re-checking systemd-logind after the restart..."
  if logind_answers; then
    ok "systemd-logind restarted and answering"
  else
    warn "systemd-logind still not answering after the restart"
  fi
}

# Print what is known about why ssh is failing, then fail the start.
ssh_diagnostic() {
  local IP="$1"
  echo "--- SSH diagnostic ---"
  echo "  target:      $USER@$IP  (identity: $SUPPORT_DIR/id_ed25519)"
  echo "  VM status:   $(limactl list --format '{{.Status}}' "$VM_NAME" 2>/dev/null || echo unknown)"
  if nc -z -G 5 "$IP" 22 >/dev/null 2>&1; then
    echo "  port 22:     open (sshd accepts connections — the stall is after login)"
  else
    echo "  port 22:     NOT reachable (wrong IP, VM network down, or sshd not running)"
  fi
  if logind_answers; then
    echo "  logind:      answering"
  else
    echo "  logind:      NOT answering (even after a restart)"
  fi
  echo "  last sshd/pam errors in the VM:"
  run_bounded 30 limactl shell "$VM_NAME" sudo journalctl -b --no-pager -n 200 2>/dev/null \
    | grep -E 'sshd|pam_systemd' | tail -5 | sed 's/^/    /' || true
  echo "  try:         ./start.sh -s && ./start.sh -v   (reboot the VM)"
  echo "  or:          ./start.sh -k && ./start.sh      (rebuild it from scratch)"
  fail "ssh could not reach the VM at $IP — see the diagnostic above"
}

# Wait until a command can be executed in the VM over ssh, so VS Code
# Remote-SSH opens against a ready endpoint instead of racing the guest boot or
# hanging on a wedged logind. Three bounded attempts; on failure restart logind
# and try three more; then print a diagnostic and fail.
wait_for_ssh_ready() {
  local IP
  IP="$(cat "$SUPPORT_DIR/current.ip")"
  echo "--- Waiting for SSH on $USER@$IP (3 attempts, 30s each) ---"
  if ssh_attempts "$IP"; then
    ok "SSH is ready"
    return 0
  fi
  warn "ssh did not answer after 3 attempts"
  heal_logind
  echo "--- Retrying SSH on $USER@$IP after the self-heal (3 attempts, 30s each) ---"
  if ssh_attempts "$IP"; then
    ok "SSH is ready (after restarting systemd-logind)"
    return 0
  fi
  ssh_diagnostic "$IP"
}

# Read the host-reachable IP from the running VM and write the Trustant support
# files. Used both by the fresh-install path and when the VM already exists.
finish() {
  refresh_support_files
  local IP APIHOST
  IP="$(cat "$SUPPORT_DIR/current.ip")"
  APIHOST="$(cat "$SUPPORT_DIR/apihost")"
  ensure_ollama
  ensure_kubefwd
  ensure_gh_apt
  ensure_jq
  ensure_tls_san "$IP"
  apply_reverse_proxy "$IP"

  # setup.sh step 7 curls the apihost, so OpenWhisk must already be serving
  # before it runs — not merely k3s being up.
  wait_for_openwhisk

  # Provision the in-VM toolchain (ops/go/air/uv/node/pi + MCP servers) by
  # running setup.sh INSIDE the VM as the mirrored current user, in this repo dir
  # (Lima mounts it at the same path). Idempotent — re-runs just verify.
  restore_tty
  echo "--- Running setup.sh in the VM as $HOST_USER ---"
  limactl shell --workdir "$MOUNT_DIR" "$VM_NAME" bash ./setup.sh \
    || { restore_tty; fail "setup.sh failed in the VM"; }
  restore_tty
  ok "setup.sh completed"
  ensure_openserverless_proxy
  ensure_gh

  echo
  echo -e "${GREEN}=== Trustant VM ready ===${NC}"
  echo "  apihost:      $APIHOST"
  echo "  host-rewrite: http://<label>.$IP.nip.io:8080  ->  <label>.miniops.me"
  echo "  ssh:          ./scripts/ssh.sh   |   ssh $HOST_USER@$IP   |   ssh trudev"
  echo "  next:         ./run.sh in the VM, started below (./start.sh -n to skip)"
  echo "  vscode:       ./start.sh -v (opens this folder over Remote-SSH instead)"
  echo "  ollama:       http://localhost:11434  (CPU, in-VM)"
  echo "  mount:        $MOUNT_DIR  (owned by $HOST_USER in the VM)"
  echo "  stop:         ./start.sh -s   (keep the VM; restart with ./start.sh)"
  echo "  destroy:      ./start.sh -k"

  if [[ "$OPEN_VSCODE" == 1 ]]; then wait_for_ssh_ready; open_vscode; fi
  if [[ "$MCP_KEEP" == 1 ]]; then mcp_register; fi
  if [[ "$RUN_APP" == 1 ]]; then run_in_vm; fi
}

# Native-Linux counterpart of finish(). Same ordering and the same shared
# helpers, minus everything that only exists to bridge a Mac to a VM: no Lima
# boot, no virtiofs mount, no mirrored guest user, no ssh key or ~/.ssh/config,
# no VS Code Remote-SSH.
finish_native() {
  # preflight_native and ensure_gh_apt already ran at the top level — see the
  # block near the end of this file. They are idempotent, but a linear
  # provisioning script should call them once, where the ordering is visible.
  check_runtime_sources

  # Install the cluster only when it is absent; otherwise just confirm it runs.
  # A mismatched version was already purged by check_truserverless_version.
  local installed
  installed="$(installed_truserverless_version)"
  if [[ -n "$installed" ]]; then
    ok "Trustant Serverless package $installed already installed"
  else
    ensure_deb   # sets DEB_FILE
    install_package_native
  fi
  wait_for_local_k3s

  refresh_support_files_native
  local IP APIHOST
  IP="$(cat "$SUPPORT_DIR/current.ip")"
  APIHOST="$(cat "$SUPPORT_DIR/apihost")"

  ensure_ollama
  ensure_kubefwd
  ensure_jq
  ensure_tls_san "$IP"
  apply_reverse_proxy "$IP"

  # setup.sh step 7 curls the apihost, so OpenWhisk must already be serving
  # before it runs — not merely k3s being up.
  wait_for_openwhisk

  # Provision the toolchain (ops/go/air/uv/node/pi + MCP servers). Same script
  # the VM path runs, just invoked directly. Idempotent — re-runs just verify.
  restore_tty
  echo "--- Running setup.sh as $(id -un) ---"
  bash ./setup.sh || { restore_tty; fail "setup.sh failed"; }
  restore_tty
  ok "setup.sh completed"
  ensure_openserverless_proxy
  ensure_gh

  echo
  echo -e "${GREEN}=== Trustant environment ready ===${NC}"
  echo "  apihost:      $APIHOST"
  echo "  host-rewrite: http://<label>.$IP.nip.io:8080  ->  <label>.miniops.me"
  echo "  ollama:       http://localhost:11434"
  # There is no Remote-SSH hop on a native host: the sources are right here, so
  # the "connect" step is just opening this directory. Print the command rather
  # than failing when `code` is not on PATH — it is not required on this path.
  if command -v code >/dev/null 2>&1; then
    echo "  vscode:       code $MOUNT_DIR"
  else
    echo "  vscode:       'code' not on PATH — open this folder with:  code $MOUNT_DIR"
    echo "                (VS Code: Command Palette > Shell Command: Install 'code' command in PATH)"
  fi

  # Finish by starting the dev loop, the same way the VM path finishes with
  # run_in_vm — setup.sh has just run above, so the toolchain is in place. This
  # stays in the foreground: run.sh owns kubefwd and `air`, so Ctrl-C here is how
  # you stop the dev server. `./start.sh -n` (or -v) stops before this point.
  if [[ "$RUN_APP" == 1 ]]; then
    restore_tty
    echo "--- Running ./run.sh as $(id -un) ---"
    echo "Press Control-C to stop. Use ./start.sh to start again."
    local rc=0
    mcp_up
    bash ./run.sh || rc=$?
    mcp_down
    return "$rc"
  else
    if [[ "$MCP_KEEP" == 1 ]]; then mcp_register; fi
    echo "  next:         ./run.sh"
  fi
}

# Resolve + cache the .deb for the host arch into dist/, downloading if absent.
# Sets the global DEB_FILE. The deb arch matches the HOST arch (the VM runs the
# host arch under vz): arm64 on Apple Silicon, amd64 on Intel.
#
# The version installed is pinned by truserverless.txt (TRUSERVERLESS_VERSION)
# and names the file on pub.trustant.ai, so what lands on the machine is
# reproducible — a given checkout always installs the same package.
ensure_deb() {
  local DEB_ARCH TMP_DEB HOST_ARCH DEB_URL
  # On Linux the package is installed by dpkg on THIS machine, so ask dpkg which
  # architecture it will accept — that is what governs `apt-get install`, and it
  # is authoritative on a multiarch host where uname reports the kernel's arch.
  # macOS has no dpkg (the .deb is installed inside the VM), so fall back to
  # uname -m there; the VM runs the host arch under vz.
  if $NATIVE_LINUX; then
    HOST_ARCH="$(dpkg --print-architecture 2>/dev/null || true)"
    [[ -n "$HOST_ARCH" ]] || fail "dpkg --print-architecture failed — is this a Debian/Ubuntu host?"
  else
    HOST_ARCH="$(uname -m)"
  fi
  case "$HOST_ARCH" in
    arm64|aarch64) DEB_ARCH=arm64 ;;
    x86_64|amd64)  DEB_ARCH=amd64 ;;
    *) fail "unsupported host arch: $HOST_ARCH" ;;
  esac
  ok "package architecture: $DEB_ARCH (detected: $HOST_ARCH)"

  DEB_FILE="${DIST_DIR}/truserverless_${TRUSERVERLESS_VERSION}_${DEB_ARCH}.deb"
  mkdir -p "$DIST_DIR"
  if [[ -s "$DEB_FILE" ]]; then
    ok "Using cached package: $DEB_FILE"
    return 0
  fi

  DEB_URL="${TRUSERVERLESS_BASE_URL}/truserverless_${TRUSERVERLESS_VERSION}_${DEB_ARCH}.deb"

  echo "--- Downloading Trustant Serverless package (~3GB) -> $DEB_FILE ---"
  # Download to a temp file then move into place, so an interrupted download
  # never leaves a truncated cache entry.
  TMP_DEB="${DEB_FILE}.part"
  # Hard pin: a stale or mistyped truserverless.txt 404s here and must fail
  # loudly, never fall back to some other version.
  curl -fL --retry 3 -o "$TMP_DEB" "$DEB_URL" \
    || { rm -f "$TMP_DEB"; fail "Trustant Serverless version '$TRUSERVERLESS_VERSION' ($DEB_ARCH) could not be downloaded.
    Requested by: truserverless.txt
    URL:          $DEB_URL"; }
  mv "$TMP_DEB" "$DEB_FILE"
  ok "Downloaded $DEB_FILE"
}

# Copy the cached .deb into the running VM and install it (k3s + helpers), set
# the netplan route so the firewall DROP lands on vzNAT, and authorize the Lima
# ssh key for the package-created 'trustant' user. No-op if already installed.
# Requires DEB_FILE (call ensure_deb first) and a running VM.
install_package() {
  echo "--- Copying package into the VM ---"
  limactl copy "$DEB_FILE" "${VM_NAME}:/tmp/truserverless.deb" \
    || fail "failed to copy $DEB_FILE into the VM"

  echo "--- Installing the Trustant Serverless package ---"
  run_privileged <<'GUEST'
if dpkg -l truserverless 2>/dev/null | grep -q '^ii'; then
  echo "truserverless already installed"; exit 0
fi

apt_get update -qq
apt_get install -y -qq iptables

# Make vzNAT (eth0) the primary default route BEFORE installing. The package's
# postinst reads the default-route interface (`ip route show default`, lowest
# metric first) and installs a firewall dropin that DROPs :80/:443/:6443 on it.
# Lima's netplan gives eth0 metric 200 and the host-facing lima0 metric 100, so
# by default the DROP lands on lima0 and blocks the host. Override eth0 to a
# lower metric than lima0 so the DROP lands on the non-host-reachable vzNAT.
cat >/etc/netplan/99-trustant.yaml <<'NET'
network:
  version: 2
  ethernets:
    eth0:
      dhcp4-overrides:
        route-metric: 50
NET
chmod 0600 /etc/netplan/99-trustant.yaml
netplan apply
# Wait for the default route to actually move onto eth0 before installing.
for _ in $(seq 1 10); do
  ip -4 route show default | awk 'NR==1{print $5}' | grep -qx eth0 && break
  sleep 1
done
DEF_IFACE=$(ip -4 route show default | awk 'NR==1{print $5}')
echo "default-route interface is now: ${DEF_IFACE}"
[ "$DEF_IFACE" = eth0 ] || echo "WARNING: default route is $DEF_IFACE, not eth0 — port 80 may be blocked from host" >&2

[ -s /tmp/truserverless.deb ] || { echo "package not found in guest" >&2; exit 1; }
apt_get install -y /tmp/truserverless.deb
rm -f /tmp/truserverless.deb

# ssh.sh reaches the VM as trustant@<ip> with the Lima identity, so authorize
# the Lima pubkey(s) for the package-created 'trustant' user.
install -d -o trustant -g trustant -m 0700 /home/trustant/.ssh
: > /tmp/authkeys
for ak in /home/*/.ssh/authorized_keys; do
  [ "$ak" = /home/trustant/.ssh/authorized_keys ] && continue
  [ -f "$ak" ] && cat "$ak" >> /tmp/authkeys
done
[ -f /home/trustant/.ssh/authorized_keys ] && cat /home/trustant/.ssh/authorized_keys >> /tmp/authkeys
sort -u /tmp/authkeys > /home/trustant/.ssh/authorized_keys
rm -f /tmp/authkeys
chown -R trustant:trustant /home/trustant/.ssh
chmod 0600 /home/trustant/.ssh/authorized_keys
echo "install complete"
GUEST
  ok "Trustant Serverless package installed and ssh key authorized"
}

# Native-Linux counterpart of install_package: install the cached .deb straight
# into THIS machine. Two deliberate carve-outs versus the VM path:
#
#  * No netplan override. The VM needs one only because Lima gives it two
#    interfaces and defaults the route to the host-facing lima0, which would put
#    the package's :80/:443/:6443 firewall DROP between the Mac and k3s. A native
#    host has no such split — its real default route is the correct one to
#    protect, which is exactly what the package's postinst already picks.
#  * No authorized_keys grafting for the package's 'trustant' user. That exists
#    so ssh.sh can reach the VM; nobody ssh's into the machine they are sitting at.
#
# Like the VM path, the cached .deb is copied into /tmp, installed from there
# with sudo and the copy removed (the EXIT trap removes it on failure too).
# Requires DEB_FILE (call ensure_deb first). No-op if already installed.
install_package_native() {
  echo
  warn "About to install the Trustant Serverless package on THIS machine:"
  warn "  package:  $DEB_FILE"
  warn "  installs: k3s + the Trustant service stack, and a firewall dropin"
  warn "            that DROPs :80/:443/:6443 on the default-route interface"
  echo

  DEB_TMP_DIR="$(mktemp -d /tmp/trustant-deb.XXXXXX)" \
    || fail "could not create a temp directory under /tmp"
  trap cleanup_deb EXIT
  # mktemp -d is 0700; apt's _apt sandbox user must be able to read the file.
  chmod 755 "$DEB_TMP_DIR"
  local tmp_deb="$DEB_TMP_DIR/truserverless.deb"
  cp "$DEB_FILE" "$tmp_deb" || fail "could not copy $DEB_FILE to $tmp_deb"
  chmod 644 "$tmp_deb"

  run_privileged DEB_FILE="$tmp_deb" <<'GUEST'
if dpkg -l truserverless 2>/dev/null | grep -q '^ii'; then
  echo "truserverless already installed"; exit 0
fi

apt_get update -qq
apt_get install -y -qq iptables

DEF_IFACE=$(ip -4 route show default | awk 'NR==1{print $5}')
echo "default-route interface: ${DEF_IFACE:-none}"

[ -s "$DEB_FILE" ] || { echo "package not found at $DEB_FILE" >&2; exit 1; }
apt_get install -y "$DEB_FILE"
echo "install complete"
GUEST
  cleanup_deb
  ok "Trustant Serverless package installed on this host"
}

# Remove the /tmp copy of the .deb made by install_package_native. Idempotent.
cleanup_deb() {
  if [[ -n "${DEB_TMP_DIR:-}" ]]; then
    rm -rf "$DEB_TMP_DIR"
    DEB_TMP_DIR=""
  fi
}

# Wait for the local k3s to serve /readyz and for the openserverless namespace to
# exist. A fresh package install needs 60-90s before OpenWhisk is up, and
# setup.sh step 7 curls the apihost, so it must not run against a booting cluster.
wait_for_local_k3s() {
  echo "--- Waiting for local k3s ---"
  # Prefer `k3s kubectl`: it points itself at /etc/rancher/k3s/k3s.yaml. A plain
  # kubectl under `sudo -n` runs as root with no KUBECONFIG and would talk to the
  # default localhost:8080 instead, failing against a perfectly healthy cluster.
  # This runs before setup.sh writes ~/.ops/tmp/kubeconfig, so k3s.yaml is the
  # only kubeconfig that exists yet.
  local kubectl_cmd
  if command -v k3s >/dev/null 2>&1; then
    kubectl_cmd=(sudo -n k3s kubectl)
  elif command -v kubectl >/dev/null 2>&1; then
    kubectl_cmd=(sudo -n kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml)
  else
    fail "neither k3s nor kubectl is installed — the Trustant Serverless package did not install correctly"
  fi

  local ready=false
  for _ in $(seq 1 90); do
    if "${kubectl_cmd[@]}" get --raw='/readyz' >/dev/null 2>&1; then
      ready=true
      break
    fi
    sleep 2
  done
  $ready || {
    echo "last probe: ${kubectl_cmd[*]} get --raw=/readyz" >&2
    "${kubectl_cmd[@]}" get --raw='/readyz' || true
    fail "local k3s API did not become ready (probed with: ${kubectl_cmd[*]})"
  }
  ok "k3s API is ready"

  ready=false
  for _ in $(seq 1 90); do
    if "${kubectl_cmd[@]}" get ns openserverless >/dev/null 2>&1; then
      ready=true
      break
    fi
    sleep 2
  done
  $ready || fail "the openserverless namespace never appeared — is the Trustant Serverless package healthy?"
  ok "openserverless namespace is present"
}

# Resolve the address other machines (and the browser) can reach this host on.
#
# lima0 comes first: this path also runs INSIDE a Lima guest (uname says Linux,
# so the native branch is taken), and there the default route belongs to eth0 —
# the vmnet NAT segment, which the host cannot route back into. lima0 carries a
# second default route at a higher metric, so `route get` always loses to eth0
# and would hand the browser an unreachable 192.168.5.x. Preferring lima0 makes
# the in-guest result agree with refresh_support_files, which greps for exactly
# this subnet on the macOS side.
#
# On bare-metal Linux there is no lima0 and the default-route source is correct.
# Falls back to loopback on a host with no default route, which still serves a
# local-only browser correctly.
native_host_ip() {
  local ip
  ip="$(ip -4 -o addr show lima0 2>/dev/null | awk '{print $4}' | cut -d/ -f1)"
  [[ -n "$ip" ]] || ip="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src") {print $(i+1); exit}}')"
  [[ -n "$ip" ]] || ip="127.0.0.1"
  printf '%s' "$ip"
}

# Native counterpart of refresh_support_files. Writes the same two files the Go
# server and the tooling read, at the XDG location resolved by SUPPORT_DIR.
# There is no id_ed25519: nothing ssh's anywhere on this path.
refresh_support_files_native() {
  echo "--- Writing Trustant support files ---"
  local IP APIHOST
  IP="$(native_host_ip)"
  ok "host IP: $IP"

  mkdir -p "$SUPPORT_DIR"
  printf '%s' "$IP" > "$SUPPORT_DIR/current.ip"
  ok "wrote current.ip -> $IP"

  # Same reasoning as the VM path: a bare http://<ip>/api/info sends Host: <ip>,
  # which traefik does not match. Go through the host-rewrite proxy on :8080.
  APIHOST="http://${IP}.nip.io:8080"
  printf '%s' "$APIHOST" > "$SUPPORT_DIR/apihost"
  ok "wrote apihost -> $APIHOST"
}

# First check on a native Linux host: setup.sh, run.sh, the gh install and the
# package install all run through passwordless sudo, so abort before doing
# anything else when it is not available.
require_sudo() {
  echo "--- Checking sudo rights ---"
  sudo -n true 2>/dev/null \
    || fail "passwordless sudo is required (add: $(id -un) ALL=(ALL) NOPASSWD:ALL to /etc/sudoers.d/)"
  ok "passwordless sudo works"
}

# Installed truserverless version, or empty when it is not installed. The
# package's Version: field equals truserverless.txt (package.sh writes both).
installed_truserverless_version() {
  dpkg-query -W -f='${db:Status-Abbrev} ${Version}' truserverless 2>/dev/null \
    | awk '$1 == "ii" { print $2 }' || true   # not installed: dpkg-query exits 1
}

# Enforce the truserverless.txt pin on an existing native install. Runs right
# after preflight_native, before anything is installed, so answering No leaves
# the host untouched. Purge wipes /var/lib/rancher/k3s, /home/trustant and the
# trustant account (see the package's postrm), i.e. all data — hence the
# default-No prompt, and no removal at all without a terminal.
check_truserverless_version() {
  local installed answer
  installed="$(installed_truserverless_version)"
  [[ -n "$installed" && "$installed" != "$TRUSERVERLESS_VERSION" ]] || return 0
  warn "Installed truserverless $installed, but truserverless.txt pins $TRUSERVERLESS_VERSION"
  echo "I need to uninstall the existing truserverless package"
  echo "WARNING: I am going to remove all data, interrupt if you did not save it yet."
  [[ -t 0 ]] || fail "not a terminal — cannot confirm; purge it with: sudo apt-get purge -y truserverless"
  read -r -p "Continue? [y/N] " answer
  [[ "$answer" =~ ^[Yy] ]] || fail "keeping truserverless $installed — start.sh needs $TRUSERVERLESS_VERSION"
  apt_get purge -y truserverless \
    || fail "failed to purge truserverless $installed"
  ok "Purged truserverless $installed"
}

# Preflight for the native path: everything the rest of the flow assumes.
preflight_native() {
  echo "--- Checking this host ---"
  [[ -r /etc/os-release ]] || fail "cannot identify the Linux distribution: /etc/os-release is missing"
  # shellcheck disable=SC1091
  source /etc/os-release
  # Supported: Debian 12+ and Ubuntu 24.04+ (issue #234). Same check as setup.sh.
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
  ok "distribution: ${PRETTY_NAME:-${ID:-unknown}}"

  # Same source of truth as ensure_deb, so the preflight gate and the package
  # actually selected can never disagree.
  local dpkg_arch
  dpkg_arch="$(dpkg --print-architecture 2>/dev/null || true)"
  [[ -n "$dpkg_arch" ]] || fail "dpkg --print-architecture failed — is this a Debian/Ubuntu host?"
  case "$dpkg_arch" in
    amd64|arm64) ;;
    *) fail "unsupported architecture: $dpkg_arch (expected amd64 or arm64)" ;;
  esac
  ok "architecture: $dpkg_arch"

  # k3s is a systemd service; a container/WSL instance without systemd cannot run it.
  local systemd_state
  systemd_state="$(systemctl is-system-running 2>/dev/null || true)"
  [[ "$systemd_state" != "offline" && -d /run/systemd/system ]] \
    || fail "systemd is not running — k3s cannot be managed on this host"
  ok "systemd is available"
}

# A dedicated host key for passwordless access as the mirrored user. The Lima
# identity would also work, but `code --remote ssh-remote+<user>@<ip>` shells out
# to plain `ssh` with no -i, so the key has to be discoverable from ~/.ssh/config.
# Generated once (no passphrase) and reused across VMs.
HOST_KEY="$HOME/.ssh/id_trudev"

ensure_host_key() {
  [[ -f "$HOST_KEY" ]] && return 0
  echo "--- Generating ssh key for $HOST_USER -> VM ($HOST_KEY) ---"
  mkdir -p "$HOME/.ssh"; chmod 0700 "$HOME/.ssh"
  ssh-keygen -t ed25519 -N '' -C "$HOST_USER@trudev" -f "$HOST_KEY" >/dev/null \
    || fail "ssh-keygen failed"
  ok "generated $HOST_KEY"
}

# Maintain a managed block in ~/.ssh/config so `ssh <user>@<ip>` — and therefore
# VS Code Remote-SSH, which cannot be handed an -i — picks up the key without a
# passphrase prompt. Rewritten on every run because the VM IP can change.
ensure_ssh_config() {
  local IP="$1" CFG="$HOME/.ssh/config"
  local BEGIN="# >>> trustant trudev >>>" END="# <<< trustant trudev <<<"
  touch "$CFG"; chmod 0600 "$CFG"
  # Pre-rebrand block: ssh takes the first matching Host, so a stale one would
  # keep claiming the `trudev` alias with an old IP.
  local OLD_BEGIN="# >>> trustable trudev >>>" OLD_END="# <<< trustable trudev <<<"
  # Drop any previous managed block (current or pre-rebrand), then append the
  # current one.
  awk -v b="$BEGIN" -v e="$END" -v ob="$OLD_BEGIN" -v oe="$OLD_END" '
    $0==b || $0==ob {skip=1} !skip {print} $0==e || $0==oe {skip=0}' "$CFG" > "$CFG.tmp"
  {
    cat "$CFG.tmp"
    echo "$BEGIN"
    printf 'Host %s %s.nip.io trudev\n' "$IP" "$IP"
    printf '  User %s\n' "$HOST_USER"
    printf '  HostName %s\n' "$IP"
    printf '  IdentityFile %s\n' "$HOST_KEY"
    printf '  IdentitiesOnly yes\n'
    printf '  StrictHostKeyChecking no\n'
    printf '  UserKnownHostsFile /dev/null\n'
    echo "$END"
  } > "$CFG"
  rm -f "$CFG.tmp"
  ok "ssh config entry for $HOST_USER@$IP (alias: trudev)"
}

# Mirror the current macOS user into the VM: a guest account with the same name
# and UID, so files under the virtiofs mount (mounted at the same path) keep the
# host's ownership. Give them passwordless sudo and authorize the same Lima key
# so `ssh <host_user>@<ip>` works too. Idempotent — safe to run on every start.
# Skip when the host user is 'trustant' or 'root' (already present in the VM).
ensure_guest_user() {
  [ -n "$HOST_USER" ] || return 0
  case "$HOST_USER" in trustant|root) return 0 ;; esac
  echo "--- Mirroring host user '$HOST_USER' into the VM ---"
  ensure_host_key
  limactl shell "$VM_NAME" sudo HOST_USER="$HOST_USER" HOST_UID="$HOST_UID" \
    HOST_PUBKEY="$(cat "$HOST_KEY.pub")" bash -euo pipefail -s <<'GUEST'
if ! id "$HOST_USER" >/dev/null 2>&1; then
  # Only pin the UID if it isn't already taken by another account.
  if [ -n "${HOST_UID:-}" ] && ! getent passwd "$HOST_UID" >/dev/null 2>&1; then
    useradd -g sudo -m -s /bin/bash -u "$HOST_UID" "$HOST_USER"
  else
    useradd -g sudo -m -s /bin/bash "$HOST_USER"
  fi
  echo "created guest user $HOST_USER ($(id -u "$HOST_USER"))"
fi
printf '%s ALL=(ALL) NOPASSWD:ALL\n' "$HOST_USER" > "/etc/sudoers.d/90-$HOST_USER"
chmod 0440 "/etc/sudoers.d/90-$HOST_USER"

# Resolve the account's REAL home and group from passwd — never assume
# /home/$HOST_USER. Lima may already own the account and give it a suffixed home
# (e.g. /home/<user>.guest, with /home/<user>.linux symlinked to it) to avoid
# colliding with the virtiofs mount. sshd reads authorized_keys from the passwd
# home, so writing to the assumed path silently authorizes nothing and every
# publickey auth fails with "Permission denied (publickey)".
HOME_DIR="$(getent passwd "$HOST_USER" | cut -d: -f6)"
[ -n "$HOME_DIR" ] || { echo "could not resolve home for $HOST_USER" >&2; exit 1; }
HOST_GROUP="$(id -gn "$HOST_USER")"
echo "authorizing keys in ${HOME_DIR}/.ssh (group ${HOST_GROUP})"

install -d -o "$HOST_USER" -g "$HOST_GROUP" -m 0700 "$HOME_DIR/.ssh"
# Authorize the same key(s) trustant trusts, plus the dedicated host key, so
# both `ssh <user>@<ip>` and VS Code Remote-SSH connect without a passphrase.
AK="$HOME_DIR/.ssh/authorized_keys"
: > /tmp/hostkeys
[ -f /home/trustant/.ssh/authorized_keys ] && cat /home/trustant/.ssh/authorized_keys >> /tmp/hostkeys
[ -f "$AK" ] && cat "$AK" >> /tmp/hostkeys
[ -n "${HOST_PUBKEY:-}" ] && printf '%s\n' "$HOST_PUBKEY" >> /tmp/hostkeys
sort -u /tmp/hostkeys > "$AK"
rm -f /tmp/hostkeys
chown "$HOST_USER:$HOST_GROUP" "$AK"
chmod 0600 "$AK"
GUEST
  ok "guest user '$HOST_USER' ready (mount owner)"
}

# True if the truserverless package is installed in the running VM.
package_installed() {
  limactl shell "$VM_NAME" dpkg -l truserverless </dev/null 2>/dev/null | grep -q '^ii'
}

# True when an earlier start was interrupted before the VM was fully provisioned.
# The site enabled by scripts/proxy.sh is the evidence: ensure_openserverless_proxy
# is the last step of finish() that changes the VM, after the package and setup.sh.
# A VM that does not answer is not "unfinished": leave it to wait_for_ssh_ready.
vm_provisioning_unfinished() {
  local answer
  answer="$(limactl shell "$VM_NAME" sh -c \
    'test -e /etc/nginx/sites-enabled/trustant-proxy && echo done || echo unfinished' </dev/null 2>/dev/null || true)"
  [[ "$answer" == "unfinished" ]]
}

# -s and -k are VM lifecycle operations. On a native host there is no VM, and
# they must never be reinterpreted as "stop/destroy this machine's k3s" — refuse
# instead of silently succeeding.
if $NATIVE_LINUX; then
  case "${1:-}" in
    -s|-k) fail "$1 manages the Lima VM and does not apply on a native Linux host" ;;
  esac
else
  command -v limactl >/dev/null 2>&1 || fail "limactl not found (brew install lima)"
  # Lima keeps its unix sockets in the instance dir (serialv.sock is the longest
  # name) and macOS caps a socket path at 103 bytes, so a deep checkout would
  # otherwise die later with an obscure Lima error.
  LIMA_SOCK="$LIMA_HOME/$VM_NAME/serialv.sock"
  (( ${#LIMA_SOCK} <= 103 )) \
    || fail "checkout path too long for Lima sockets (${#LIMA_SOCK} > 103 bytes: $LIMA_SOCK) — move the checkout to a shorter path"
  mkdir -p "$LIMA_HOME"
fi

# --- stop (keep the VM): ./start.sh -s --------------------------------------
if [[ "${1:-}" == "-s" ]]; then
  if limactl list --quiet 2>/dev/null | grep -qx "$VM_NAME"; then
    STATUS="$(limactl list --format '{{.Status}}' "$VM_NAME" 2>/dev/null)"
    if [[ "$STATUS" == "Running" ]]; then
      echo "--- Stopping VM '$VM_NAME' (keeping it) ---"
      limactl stop "$VM_NAME" || fail "failed to stop VM '$VM_NAME'"
      ok "VM '$VM_NAME' stopped — run ./start.sh to restart it (no reinstall)"
    else
      warn "VM '$VM_NAME' is not running ($STATUS) — nothing to do"
    fi
  else
    warn "VM '$VM_NAME' does not exist — nothing to do"
  fi
  exit 0
fi

# --- final step: run.sh in the VM (default) or VS Code (./start.sh -v) -------
# The default finish is `./run.sh` inside the VM, which is what you actually want
# after a start: the dev server up on :8910. `-v` opens VS Code over Remote-SSH
# instead; Remote-SSH shells out to plain `ssh` with no -i, so it relies on the
# managed ~/.ssh/config block (written by ensure_ssh_config on every start) to
# supply the identity. `-n` finishes without doing either.
OPEN_VSCODE=0
RUN_APP=1
MCP_KEEP=0
case "${1:-}" in
  -n) RUN_APP=0; shift ;;
  -m) RUN_APP=0; MCP_KEEP=1; shift ;;
  -v) OPEN_VSCODE=1; RUN_APP=0; shift ;;
  # -s/-k never reach the finish path, so they must not require `code` on PATH.
  -s|-k) RUN_APP=0 ;;
esac
# The native path has no VM to shell into and no Remote-SSH hop (you are already
# on the machine), so -v is accepted and ignored there. RUN_APP is NOT forced
# off: a native Linux start finishes by running ./run.sh directly, the same way
# the VM path finishes by running it inside the VM. `-n` still skips it, and `-v`
# still means "prepare only" here since there is no VS Code hop to take.
if $NATIVE_LINUX; then
  if [[ "$OPEN_VSCODE" == 1 ]]; then RUN_APP=0; fi
  OPEN_VSCODE=0
fi
if [[ "$OPEN_VSCODE" == 1 ]]; then
  command -v code >/dev/null 2>&1 \
    || fail "'code' not found — enable it in VS Code: Shell Command: Install 'code' command in PATH, or run ./start.sh -n"
fi

# Opens VS Code on the mounted folder in the VM. Called at the end of the normal
# start path (which has already booted the VM and written the ssh config).
open_vscode() {
  local IP
  IP="$(cat "$SUPPORT_DIR/current.ip")"
  echo "--- Opening VS Code on $HOST_USER@$IP:$MOUNT_DIR ---"
  code --remote "ssh-remote+$HOST_USER@$IP" "$MOUNT_DIR" \
    || fail "code --remote failed (is the Remote-SSH extension installed?)"
  ok "VS Code opening — first connect installs the remote server, give it a moment"
}

# Runs ./run.sh inside the VM, in the mounted repo dir, as the mirrored user.
# This is the default finish and it stays in the foreground: run.sh owns kubefwd
# and `air`, so Ctrl-C here is how you stop the dev server.
run_in_vm() {
  restore_tty
  echo "--- Running ./run.sh in the VM as $HOST_USER ---"
  echo "Press Control-C to stop. Use ./start.sh to start again."
  local rc=0
  mcp_up
  limactl shell --workdir "$MOUNT_DIR" "$VM_NAME" bash ./run.sh || rc=$?
  restore_tty
  mcp_down
  return "$rc"
}

# --- MCP server (spec/22-mcpserver.md) ----------------------------------------
# trumcp is the program the agents on this host start. It is compiled where the
# Go toolchain is, in the VM or here on Linux, and installed in ~/.local/bin.
# Nothing here is fatal: without it Trustant still runs.
MCP_UP_PID=""

# Builds and installs trumcp. Fails, with a warning, when it cannot.
mcp_install() {
  local goos=linux goarch=amd64 out
  $NATIVE_LINUX || goos=darwin
  case "$(uname -m)" in arm64|aarch64) goarch=arm64 ;; esac
  echo "--- Building the MCP bridge trumcp ($goos/$goarch) ---"
  if $NATIVE_LINUX; then
    bash ./scripts/trumcp-build.sh "$goos" "$goarch" || { warn "trumcp build failed: MCP server not registered"; return 1; }
  else
    limactl shell --workdir "$MOUNT_DIR" "$VM_NAME" bash ./scripts/trumcp-build.sh "$goos" "$goarch" </dev/null \
      || { warn "trumcp build failed in the VM: MCP server not registered"; return 1; }
  fi
  out="$DIST_DIR/trumcp-$goos-$goarch"
  # Renamed into place: a running trumcp keeps its own file.
  if ! { mkdir -p "$(dirname "$TRUMCP_BIN")" && cp "$out" "$TRUMCP_BIN.tmp" \
    && chmod 0755 "$TRUMCP_BIN.tmp" && mv -f "$TRUMCP_BIN.tmp" "$TRUMCP_BIN"; }; then
    warn "could not install $TRUMCP_BIN: MCP server not registered"
    return 1
  fi
}

# ./start.sh -m: registered now, and left there.
mcp_register() {
  mcp_install || return 0
  "$TRUMCP_BIN" --all --port 8910 || warn "the MCP server was not registered everywhere"
  echo "  remove it with ./start.sh -c"
}

# Before run.sh: in the background, wait for the server and register.
mcp_up() {
  [[ "${TRUSTANT_SKIP_MCP:-}" != 1 ]] || return 0
  mcp_install || return 0
  "$TRUMCP_BIN" --up --all --port 8910 </dev/null &
  MCP_UP_PID=$!
  trap 'restore_tty; mcp_down; exit 130' INT TERM HUP
}

# After run.sh: the server is gone, so the agents must not start trumcp.
mcp_down() {
  [[ -n "$MCP_UP_PID" ]] || return 0
  trap '' INT TERM HUP
  kill "$MCP_UP_PID" 2>/dev/null || true
  wait "$MCP_UP_PID" 2>/dev/null || true
  MCP_UP_PID=""
  "$TRUMCP_BIN" --clean || warn "the MCP server was not removed everywhere: run ./start.sh -c"
  trap 'restore_tty; exit 130' INT TERM HUP
}

# --- teardown: ./start.sh -k -----------------------------------------------
if [[ "${1:-}" == "-k" ]]; then
  if limactl list --quiet 2>/dev/null | grep -qx "$VM_NAME"; then
    echo "--- Stopping and deleting VM '$VM_NAME' ---"
    limactl stop -f "$VM_NAME" 2>/dev/null || true
    limactl delete -f "$VM_NAME" || fail "failed to delete VM '$VM_NAME'"
    ok "VM '$VM_NAME' terminated"
  else
    warn "VM '$VM_NAME' does not exist — nothing to do"
  fi
  exit 0
fi

# First steps of a real start on either host. Placed after the -s/-k branches,
# which exit above and must not need a .env to stop or destroy a VM. On a native
# host the sudo check comes first of all; macOS needs no host sudo (everything
# privileged runs inside the VM).
if $NATIVE_LINUX; then require_sudo; fi
ensure_env_file
# On a native Linux host (the path WSL takes) the host IS the target, so `gh`
# is installed here, up front. preflight_native comes first because
# ensure_gh_apt installs through run_privileged, which is the `sudo -n` that
# require_sudo verified — preflight is pure checks, so an unsupported host fails
# before anything is installed. On macOS neither applies: gh comes from brew and
# the VM ensure_gh_apt would target does not exist yet. The truserverless
# version check sits between them: it may ask to purge a mismatched package, and
# a No must leave the host exactly as it was.
if $NATIVE_LINUX; then
  preflight_native
  check_truserverless_version
  ensure_gh_apt
fi

# --- native Linux: no VM, initialize this host directly ----------------------
if $NATIVE_LINUX; then
  finish_native
  exit 0
fi

check_runtime_sources

# If the VM already exists, don't re-provision, unless an earlier start stopped
# halfway. Start it when needed, refresh support files, wait for SSH readiness,
# then open VS Code. Use ./start.sh -k first if you actually want a clean rebuild.
if limactl list --quiet 2>/dev/null | grep -qx "$VM_NAME"; then
  STATUS="$(limactl list --format '{{.Status}}' "$VM_NAME" 2>/dev/null)"
  if [[ "$STATUS" != "Running" ]]; then
    echo "--- VM '$VM_NAME' exists ($STATUS) — starting it ---"
    start_vm stop "$VM_NAME" || fail "failed to start existing VM '$VM_NAME'"
  else
    echo "--- VM '$VM_NAME' already running ---"
  fi
  if vm_provisioning_unfinished; then
    warn "VM '$VM_NAME' was never fully provisioned — completing it now"
    if ! package_installed; then
      ensure_deb   # sets DEB_FILE
      install_package
    fi
    finish
    exit 0
  fi
  refresh_support_files
  wait_for_ssh_ready
  # Existing VM flow intentionally skips setup/provisioning.
  if [[ "$OPEN_VSCODE" == 1 ]]; then open_vscode; fi
  if [[ "$MCP_KEEP" == 1 ]]; then mcp_register; fi
  # A VM that was just started serves OpenWhisk only minutes later.
  if [[ "$RUN_APP" == 1 ]]; then wait_for_openwhisk; run_in_vm; fi
  exit 0
fi

# --- download + cache the .deb on the host -----------------------------------
ensure_deb   # sets DEB_FILE

# --- lima config ------------------------------------------------------------
# vz gives the guest two interfaces:
#   * lima0 (192.168.252.x) — Lima's shared bridge, REACHABLE from the macOS host
#   * eth0  (vzNAT)         — outbound NAT, NOT host-reachable
# The Trustant Serverless .deb installs a firewall dropin that DROPs :80/:443/:6443
# on the DEFAULT-route interface. We therefore force the vzNAT interface to hold the
# default route (see the routefix provision below) so the DROP lands there and
# lima0:80 stays reachable — that lima0 address is what we publish as the apihost.
# A private temp directory holds the config: `mktemp -t ...`.yaml named a file
# mktemp never created (and left the created one behind), so the path was
# predictable and the real temp file leaked.
LIMA_CONFIG_DIR="$(mktemp -d "${TMPDIR:-/tmp}/trustant-lima.XXXXXX")" || fail "could not create a temp directory for the Lima config"
trap 'rm -rf "$LIMA_CONFIG_DIR"' EXIT
LIMA_CONFIG="$LIMA_CONFIG_DIR/trudev.yaml"

# The mount is writable and lands at the same path inside the VM as on the host,
# so a guest user with the host's UID (created in install_package) owns the files.
cat >"$LIMA_CONFIG" <<YAML
vmType: vz
os: Linux
images:
  - location: "https://cloud-images.ubuntu.com/releases/24.04/release/ubuntu-24.04-server-cloudimg-arm64.img"
    arch: "aarch64"
  - location: "https://cloud-images.ubuntu.com/releases/24.04/release/ubuntu-24.04-server-cloudimg-amd64.img"
    arch: "x86_64"
cpus: 4
memory: "8GiB"
# Trustant keeps the full k3s service stack and imports multi-layer development
# images locally; 60 GiB restores headroom over the DiskPressure-prone 40 GiB
# default without imposing the larger 100 GiB allocation on every new VM.
disk: "60GiB"
networks:
  - vzNAT: true
# k3s brings its own containerd. Lima's (default: rootless, user) would apt
# install uidmap/fuse3/dbus-user-session at boot, after which Ubuntu 24.04's
# systemd-logind (255.4-1ubuntu8.17) can spin on a stale pidfd: every ssh/sudo
# login then waits 120s and limactl start times out after 10 minutes.
containerd:
  system: false
  user: false
mountType: virtiofs
mounts:
  - location: "${MOUNT_DIR}"
    mountPoint: "${MOUNT_DIR}"
    writable: true
ssh:
  loadDotSSHPubKeys: false
YAML

# --- create + start (fast: no heavy install here) --------------------------
echo "--- Booting Trustant VM ---"
start_vm delete --name "$VM_NAME" --tty=false "$LIMA_CONFIG" \
  || fail "limactl start failed"
ok "VM '$VM_NAME' booted"

# Install the package (copy the cached .deb in + apt install), then read the IP
# and write the support files.
install_package
finish
