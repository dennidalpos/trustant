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
# run.sh — dev loop, run INSIDE the trudev VM (see spec/run.md, spec/setup.md).
#
# The Go app and MCP servers run in the VM host namespace, outside k3s. One
# namespace-wide kubefwd supplies the service-name reachability written by
# `ops ide login`; production pods continue to use native Kubernetes DNS.
# Run ./setup.sh first to provision the toolchain + MCP servers.
#
cd "$(dirname "$0")" || exit 1

# Go embeds _build.txt at compile time. Release builds create it in build.sh,
# while a fresh worktree has no copy because the file is intentionally ignored.
# Generate local metadata before Air starts so development works from a clean
# checkout. Inside Lima/WSL the mounted .git indirection may be unavailable, so
# an explicit override or a truthful development fallback is used there.
write_dev_build_metadata() {
    local version branch stream build worktree
    version="$(cat version.txt 2>/dev/null || printf 'dev')"
    branch="${TRUSTANT_BUILD_BRANCH:-$(git branch --show-current 2>/dev/null || true)}"
    if [[ -z "$branch" ]]; then
        worktree="$(basename "$PWD")"
        case "$worktree" in
            trustable-app-*) branch="${worktree#trustable-app-}" ;;
            *) branch="development" ;;
        esac
    fi
    stream="${TRUSTANT_BUILD_STREAM:-$branch}"
    build="${TRUSTANT_BUILD_TAG:-local_$(date +%y.%j.%H%M)}"
    printf 'Version: %s\nBuild: %s\nBranch: %s\nStream: %s\n' \
        "$version" "$build" "$branch" "$stream" > _build.txt
}

# Keep release metadata when the checkout is exactly the commit that produced
# it: that is how a local run proves the running app matches the tagged build.
# Any other state (untagged HEAD, a different tag, missing _build.txt)
# regenerates.
build_metadata_matches_head_tag() {
    local tag="$1"
    # WHY: an untagged HEAD yields an empty tag, and `grep ""` matches any
    # non-empty file -- without this guard a normal dev checkout would keep
    # stale release metadata forever.
    [[ -n "$tag" ]] || return 1
    [[ -s _build.txt ]] || return 1
    # -F: a tag like v0.4.0 is a literal, not a regex.
    grep -qF "$tag" _build.txt
}

ensure_build_metadata() {
    local tag
    tag="$(git describe --exact-match --tags HEAD 2>/dev/null || true)"
    if build_metadata_matches_head_tag "$tag"; then
        echo "Keeping _build.txt (matches HEAD tag $tag)"
        return 0
    fi
    write_dev_build_metadata
}

# This script is the dev loop and runs on Ubuntu or Debian 12+ only: the trudev
# Lima VM, a WSL2 trudev distro, or a native Ubuntu/Debian host (the same set
# start.sh accepts). The toolchain paths, apt-installed packages and local-k3s
# assumptions below hold nowhere else. Refuse anywhere else, and say what to do
# instead — on macOS/Windows the VM or distro is what provides Linux, so the
# answer there is start.sh/start.ps1, not this script.
# Failing here is clearer than failing midway through the dev loop.
# Prints nothing and succeeds on a supported distro; otherwise prints why not.
os_release_check() {
    [[ -r "${OS_RELEASE:-/etc/os-release}" ]] || return 1
    (
        . "${OS_RELEASE:-/etc/os-release}" 2>/dev/null || exit 1
        case "${ID:-}" in
            ubuntu) exit 0 ;;
            debian)
                [[ -z "${VERSION_ID:-}" || "${VERSION_ID%%.*}" -ge 12 ]] 2>/dev/null && exit 0
                echo "Debian ${VERSION_ID} is too old (need Debian 12+ or Ubuntu 24.04+)."
                exit 1 ;;
        esac
        [[ " ${ID_LIKE:-} " =~ [[:space:]](ubuntu|debian)[[:space:]] ]] && exit 0
        exit 1
    )
}
if ! os_check_msg="$(os_release_check)"; then
    case "$(uname -s)" in
        Darwin)
            echo "run.sh runs on Ubuntu or Debian 12+ only — this is macOS." >&2
            echo "Use ./start.sh: it boots the trudev VM, runs setup.sh and starts the dev loop inside it." >&2
            echo "To restart only the dev loop in a running VM: ./scripts/ssh.sh ./run.sh" >&2
            ;;
        CYGWIN*|MINGW*|MSYS*|Windows_NT)
            echo "run.sh runs on Ubuntu or Debian 12+ only — this is Windows." >&2
            echo "Use .\\start.ps1 from PowerShell: it creates the WSL2 trudev distro and starts the dev loop inside it." >&2
            ;;
        Linux)
            if [[ -n "$os_check_msg" ]]; then
                echo "run.sh: $os_check_msg" >&2
            else
                distro="$(. "${OS_RELEASE:-/etc/os-release}" 2>/dev/null && echo "${PRETTY_NAME:-$ID}")"
                echo "run.sh requires Ubuntu or Debian 12+ — this Linux is ${distro:-unsupported} and is not supported." >&2
            fi
            echo "Use a Debian 12+ or Ubuntu 24.04+ host, or run Trustant in the trudev VM (./start.sh on a supported host)." >&2
            ;;
        *)
            echo "run.sh runs on Ubuntu or Debian 12+ only — this system ($(uname -s)) is not supported." >&2
            echo "Use ./start.sh (macOS/Linux) or .\\start.ps1 (Windows)." >&2
            ;;
    esac
    exit 1
fi

# Replace release or verification metadata before starting Air unless HEAD is
# exactly the tag that metadata was built from. A reused worktree may otherwise
# carry an ignored _build.txt from an earlier, unrelated image build.
ensure_build_metadata

source ./.env

# .env.dist used to put the workspace in /tmp, which Ubuntu and Debian empty at
# boot. An existing .env is the user's, so it is only reported (start.sh too).
warn_tmp_workspace() {
    case "${WORKSPACE_DIR:-}" in
        /tmp | /tmp/*) ;;
        *) return 0 ;;
    esac
    echo "WARNING: WORKSPACE_DIR is $WORKSPACE_DIR, and /tmp is emptied at boot: your applications can be lost."
    echo "To move it, save your applications, stop Trustant and run here:"
    echo "  mkdir -p ~/workspace && cp -a $WORKSPACE_DIR/. ~/workspace/"
    echo "then set in .env:"
    # shellcheck disable=SC2016  # the literal $HOME belongs in .env
    printf '  %s
' 'WORKSPACE_DIR=$HOME/workspace' 'WORKBENCH_DIR=$HOME/workbench'
    echo "The next start restores the checkouts from the workspace."
}
warn_tmp_workspace

# main() builds the auth manager before the Go-side loadEnv reads .env, so the
# TRUSTANT_AUTH_* values sourced above must be in the process environment.
# shellcheck disable=SC2163  # exporting each variable by name is intended
for _auth_var in $(compgen -v TRUSTANT_AUTH_); do export "$_auth_var"; done
unset _auth_var
export TRUSTANT_ALLOWED_DOMAINS="${TRUSTANT_ALLOWED_DOMAINS:-}"

# setup.sh persists the selected user-owned npm prefix, but running this script
# from the same non-interactive shell does not reload ~/.bashrc. Reconstruct the
# setup-owned PATH here so TruACP can spawn the pinned pi-acp and Pi binaries on
# the first run after setup as well as after a fresh login.
command -v npm &>/dev/null \
    || { echo "npm is missing — run ./setup.sh first" >&2; exit 1; }
NPM_GLOBAL_PREFIX="${NPM_CONFIG_PREFIX:-$(npm config get prefix 2>/dev/null || true)}"
if [[ -z "$NPM_GLOBAL_PREFIX" || "$NPM_GLOBAL_PREFIX" != /* ]]; then
    echo "npm global prefix is invalid — run ./setup.sh first" >&2
    exit 1
fi
export NPM_CONFIG_PREFIX="$NPM_GLOBAL_PREFIX"
export PATH="$HOME/.local/bin:$NPM_GLOBAL_PREFIX/bin:$PATH"

# `ops` runs the tasks of this repository, in the app workbenches too, and not
# the copy it downloaded into ~/.ops. WHY only here and not in setup.sh: with
# OPS_ROOT set, ops never downloads its tools (bun, kubectl...).
export OPS_ROOT="$PWD/oplugins"
# Earlier versions left account and cluster passwords readable by every user here.
rm -f "$OPS_ROOT/admin/_user-crd.yaml" "$OPS_ROOT/setup/openserverless/system-api/_api.yaml"
[[ ! -f "$OPS_ROOT/setup/kubernetes/_whisk.yaml" ]] || chmod 600 "$OPS_ROOT/setup/kubernetes/_whisk.yaml"

for runtime_command in pi pi-acp; do
    command -v "$runtime_command" &>/dev/null \
        || { echo "$runtime_command is missing from the configured npm prefix $NPM_GLOBAL_PREFIX — run ./setup.sh first" >&2; exit 1; }
done

# Put the Go dirs on PATH so `go` and `air` are found even in a non-interactive
# shell (Ubuntu's .bashrc returns early when non-interactive, so the PATH lines
# setup.sh appends there never run here). First source g's env if present to get
# GOROOT, then add the toolchain dir (GOROOT/bin) and the go install bin dir.
[ -s "$HOME/.g/env" ] && . "$HOME/.g/env"
add_go_dir() {
    [ -n "$1" ] || return 0
    case ":$PATH:" in *":$1:"*) ;; *) export PATH="$1:$PATH" ;; esac
}
if command -v go &>/dev/null; then
    add_go_dir "$(go env GOROOT)/bin"
    GO_BIN="$(go env GOBIN)"; [ -n "$GO_BIN" ] || GO_BIN="$(go env GOPATH)/bin"
    add_go_dir "$GO_BIN"
else
    # go not yet on PATH — fall back to g's default layout.
    add_go_dir "$HOME/.g/go/bin"
    add_go_dir "$HOME/go/bin"
fi


# 1. terminate all processes listening on ports 8910, 5173, 4096. Listeners only:
# a plain `lsof -i :PORT` also matches clients, e.g. a browser on this machine
# with the Trustant page open.
kill_dev_listeners() {
    local port
    for port in 8910 5173 4096; do
        lsof -nP -tiTCP:"$port" -sTCP:LISTEN | xargs kill 2>/dev/null
    done
}
kill_dev_listeners

# Process handles are initialized before traps so an early readiness failure
# cannot leave kubefwd, Air or ollama behind.
AIR_PID=""
OLLAMA_PID=""
KUBEFWD_PID=""
KUBEFWD_SUDO_PID=""
KUBEFWD_PID_FILE=""
KUBEFWD_LOG=""
KUBEFWD_RUNTIME_DIR=""

# State that must survive this process, so the NEXT run can finish a shutdown
# this one did not (closed terminal, dropped VM session, kill -9 of run.sh):
#   kubefwd.pid    the privileged kubefwd child; removed on a clean shutdown
#   hosts.kubefwd  /etc/hosts as it was before kubefwd added its entries
# (Upstream b1c2772c.)
KUBEFWD_STATE_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/trustant/runtime"
KUBEFWD_SAVED_PID="$KUBEFWD_STATE_DIR/kubefwd.pid"
KUBEFWD_SAVED_HOSTS="$KUBEFWD_STATE_DIR/hosts.kubefwd"
KUBEFWD_KILLED=0

# kill_kubefwd PID — stop one kubefwd for good. SIGINT first: that is what lets
# kubefwd restore /etc/hosts and release its sockets. It does not always obey
# (a recurring hang at shutdown), so after 5 seconds it gets SIGKILL, and
# KUBEFWD_KILLED tells the caller to put /etc/hosts back itself. The comm check
# keeps a recycled PID from the saved file from hitting an unrelated process.
kill_kubefwd() {
    local pid="$1"
    [[ "$pid" =~ ^[0-9]+$ ]] || return 0
    [[ "$(ps -o comm= -p "$pid" 2>/dev/null)" == kubefwd ]] || return 0
    sudo -n kill -INT "$pid" 2>/dev/null || true
    for _ in $(seq 1 50); do
        sudo -n kill -0 "$pid" 2>/dev/null || return 0
        sleep 0.1
    done
    echo "kubefwd $pid ignored SIGINT; killing it (kill -9)"
    sudo -n kill -KILL "$pid" 2>/dev/null || true
    KUBEFWD_KILLED=1
    for _ in $(seq 1 20); do
        sudo -n kill -0 "$pid" 2>/dev/null || return 0
        sleep 0.1
    done
}

# A killed kubefwd leaves its Service names in /etc/hosts, pointing at dead
# loopback addresses. The snapshot taken before it started can be days old, so
# it is never copied back whole: only the lines kubefwd adds are removed, i.e.
# lines absent from the snapshot that map a 127.x address other than 127.0.0.1
# and 127.0.1.1 (kubefwd allocates 127.1.x.y and up). Every other change made
# since the snapshot stays. The file as it was is kept in /etc/hosts.trustant-bak.
restore_hosts() {
    local hosts="${1:-/etc/hosts}" candidate
    [[ -s "$KUBEFWD_SAVED_HOSTS" ]] || return 0
    candidate="$(mktemp)" || return 0
    if ! awk 'NR == FNR { saved[$0] = 1; next }
        !($0 in saved) && $1 ~ /^127\./ && $1 != "127.0.0.1" && $1 != "127.0.1.1" { next }
        { print }' "$KUBEFWD_SAVED_HOSTS" "$hosts" >"$candidate" 2>/dev/null; then
        echo "warning: could not read $hosts; left unchanged" >&2
        rm -f "$candidate"
        return 0
    fi
    if cmp -s "$candidate" "$hosts"; then
        rm -f "$candidate"
        return 0
    fi
    # cp (not mv) keeps the owner, mode and inode of the target file.
    if sudo -n cp "$hosts" "$hosts.trustant-bak" 2>/dev/null \
        && sudo -n cp "$candidate" "$hosts" 2>/dev/null; then
        echo "removed the kubefwd entries from $hosts (previous copy: $hosts.trustant-bak)"
    else
        echo "warning: could not remove the kubefwd entries from $hosts" >&2
    fi
    rm -f "$candidate"
}

# sudo_alive PID — is the sudo supervisor still there? Not `kill -0`: while sudo
# checks its policy it runs with every uid 0, and an unprivileged kill -0 then
# fails although the process exists. Right after the VM boots that lasts longer
# than the 0.1 s between two checks, so a starting kubefwd was taken for dead and
# the cleanup waited for ever on a supervisor it could not signal. bash reaps an
# ended job at once, so its /proc entry goes away with it. (Upstream fe2889dd.)
sudo_alive() { [[ -e "/proc/$1" ]]; }

# stop_kubefwd_supervisor — wait for the sudo supervisor, which ends with its
# child. It is signalled through sudo, because it may not be ours to signal. One
# that stays is left with a warning: the shutdown never waits for ever.
stop_kubefwd_supervisor() {
    [[ -n "$KUBEFWD_SUDO_PID" ]] || return 0
    for _ in $(seq 1 50); do
        sudo_alive "$KUBEFWD_SUDO_PID" || break
        sleep 0.1
    done
    if sudo_alive "$KUBEFWD_SUDO_PID"; then
        sudo -n kill -TERM "$KUBEFWD_SUDO_PID" 2>/dev/null || true
        for _ in $(seq 1 30); do
            sudo_alive "$KUBEFWD_SUDO_PID" || break
            sleep 0.1
        done
    fi
    if sudo_alive "$KUBEFWD_SUDO_PID"; then
        echo "warning: the kubefwd supervisor $KUBEFWD_SUDO_PID is still running" >&2
        disown "$KUBEFWD_SUDO_PID" 2>/dev/null || true # or the last wait blocks on it
    else
        wait "$KUBEFWD_SUDO_PID" 2>/dev/null || true
    fi
}

# 6. wait until ^c and terminate everything
cleanup() {
    echo "Shutting down..."
    if [[ -n "$AIR_PID" ]]; then
        kill "$AIR_PID" 2>/dev/null
    fi
    # Only the server started below: without this the final `wait` would block
    # on it whenever run.sh ends by anything but a terminal Ctrl-C.
    if [[ -n "$OLLAMA_PID" ]]; then
        kill "$OLLAMA_PID" 2>/dev/null
    fi
    # An error before the PID was read: the child may have published it since.
    if [[ ! "$KUBEFWD_PID" =~ ^[0-9]+$ && -n "${KUBEFWD_PID_FILE:-}" ]]; then
        KUBEFWD_PID="$(cat "$KUBEFWD_PID_FILE" 2>/dev/null || true)"
    fi
    if [[ "$KUBEFWD_PID" =~ ^[0-9]+$ ]]; then
        # WHY: $! belongs to sudo, not to the privileged kubefwd child. Signal
        # the recorded child directly so it restores /etc/hosts and releases
        # forwarded sockets before an immediate development restart; one that
        # does not obey is killed and /etc/hosts restored here.
        kill_kubefwd "$KUBEFWD_PID"
        if [[ "$KUBEFWD_KILLED" == 1 ]]; then restore_hosts; fi
        rm -f "$KUBEFWD_SAVED_PID"
    elif [[ -n "$KUBEFWD_SUDO_PID" ]]; then
        # WHY: an error before the child publishes its PID must still release
        # the sudo supervisor instead of making EXIT cleanup wait forever.
        sudo -n kill -INT "$KUBEFWD_SUDO_PID" 2>/dev/null || true
    fi
    stop_kubefwd_supervisor
    kill_dev_listeners
    wait 2>/dev/null
    [[ -z "$KUBEFWD_RUNTIME_DIR" ]] || rm -rf "$KUBEFWD_RUNTIME_DIR"
    echo "Done."
}

# 2. SIGINT/SIGTERM exit through the single EXIT cleanup path, so normal
# failures and Ctrl-C have identical ownership semantics.
trap cleanup EXIT
# HUP too: a closed terminal or dropped VM session must not skip the cleanup.
trap 'exit 130' INT TERM HUP

# 2b. sanity: k3s must be up and the openserverless namespace present. Do NOT call
#     ./start.sh here — that is macOS-only and provisions the VM from the host.
KUBECONFIG_FILE="$HOME/.ops/tmp/kubeconfig"
if [[ ! -f "$KUBECONFIG_FILE" ]]; then
    echo "kubeconfig missing at $KUBECONFIG_FILE — run ./setup.sh first"; exit 1
fi
# Prefer a standalone kubectl; k3s does not always symlink one, so fall back to
# `sudo k3s kubectl` (which reads the root-owned /etc/rancher/k3s/k3s.yaml).
if command -v kubectl &>/dev/null; then
    KUBECTL_CMD=(kubectl)
elif command -v k3s &>/dev/null; then
    KUBECTL_CMD=(sudo -n k3s kubectl)
else
    echo "neither kubectl nor k3s found — is the VM package healthy?"; exit 1
fi
kube() {
    KUBECONFIG="$KUBECONFIG_FILE" "${KUBECTL_CMD[@]}" "$@"
}
# k3s can exit and be restarted by systemd right after provisioning (observed on
# a first WSL2 run: fatal SQL commit, API back in ~10s), so tolerate a short
# outage. A namespace the API reports as NotFound is genuinely absent and fails
# at once; any other error is retried until K3S_READY_TIMEOUT seconds elapse and
# the last kubectl error is then reported.
K3S_READY_TIMEOUT="${K3S_READY_TIMEOUT:-60}"
K3S_READY_INTERVAL="${K3S_READY_INTERVAL:-2}"
k3s_deadline=$((SECONDS + K3S_READY_TIMEOUT))
while :; do
    k3s_status=0
    k3s_out="$(kube get ns openserverless 2>&1)" || k3s_status=$?
    (( k3s_status == 0 )) && break
    if [[ "$k3s_out" == *NotFound* ]]; then
        echo "openserverless namespace missing — is the VM package healthy?" >&2
        echo "last kubectl error: $k3s_out" >&2
        exit 1
    fi
    if (( SECONDS >= k3s_deadline )); then
        echo "k3s not ready after ${K3S_READY_TIMEOUT}s — is the VM package healthy?" >&2
        echo "last kubectl error (exit $k3s_status): $k3s_out" >&2
        exit 1
    fi
    sleep "$K3S_READY_INTERVAL"
done

# A crash or stop of k3s (or of the WSL2 VM) after provisioning leaves the CNI
# hostPort chain of the dead svclb sandbox FIRST in CNI-HOSTPORT-DNAT, which
# DNATs 127.0.0.1:80 to a pod IP that no longer exists while the node address
# keeps working (#93, #97, #101). start.sh prunes it only at provisioning, so
# prune here too; chains of sandboxes that are Ready are left untouched.
prune_stale_hostport_chains() {
    sudo -n bash -s <<'GUEST' || true
command -v k3s >/dev/null 2>&1 || exit 0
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
prune_stale_hostport_chains

# 2b'. Fit the OpenWhisk invoker pool to the node (#260). The slim preset sets
# containerPool.userMemory to 6g, 24 action pods of 256 MiB, but every action pod
# also requests its memory from Kubernetes: on an 8 GB VM the platform's own pods
# leave room for about 21, so after a deploy the extra pods stay Pending until
# older ones end, pod creation takes minutes and blocking calls (the login action
# of `ops ide login` included) answer 202 "Response not yet ready". The pool is
# sized to the allocatable memory minus the requests of every non-action pod
# minus a margin, never above the value the cluster had before Trustant first
# fitted it (kept in an annotation, so a larger VM gets the pool back). The
# operator applies a change by rolling out the controller (about a minute).
# TRUSTANT_INVOKER_POOL_MB sets the pool explicitly; TRUSTANT_INVOKER_POOL_FIT=0
# leaves the cluster as it is. The server repeats this fit at startup
# (internal/invokerpool, #261) for installations without run.sh: keep both in step.
fit_invoker_pool() {
    [[ "${TRUSTANT_INVOKER_POOL_FIT:-1}" == "0" ]] && return 0
    local whisk annotation="trustant.dev/invoker-pool-original" margin="${TRUSTANT_INVOKER_POOL_MARGIN_MB:-512}"
    whisk="$(kube -n openserverless get whisk -o name 2>/dev/null | head -n 1)"
    [[ -n "$whisk" ]] || { echo "invoker pool: no whisk resource, left as it is"; return 0; }
    local current original alloc others
    current="$(kube -n openserverless get "$whisk" -o jsonpath='{.spec.configs.invoker.containerPool.userMemory}' 2>/dev/null)"
    original="$(kube -n openserverless get "$whisk" -o "jsonpath={.metadata.annotations.trustant\.dev/invoker-pool-original}" 2>/dev/null)"
    alloc="$(kube get nodes -o jsonpath='{.items[*].status.allocatable.memory}' 2>/dev/null)"
    others="$(kube get pods -A -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{.metadata.name}{" "}{.status.phase}{" "}{range .spec.containers[*]}{.resources.requests.memory}{","}{end}{"\n"}{end}' 2>/dev/null)"
    local plan
    plan="$(awk -v current="$current" -v original="$original" -v alloc="$alloc" -v margin="$margin" \
        -v explicit="${TRUSTANT_INVOKER_POOL_MB:-}" '
        function mib(v,   n, u) {
            if (v == "") return 0
            n = v; sub(/[A-Za-z]+$/, "", n); u = substr(v, length(n) + 1)
            # Kubernetes quantities: binary Ki/Mi/Gi/Ti, decimal k/M/G, m is milli.
            if (u == "Ki") return n / 1024
            if (u == "Mi") return n
            if (u == "Gi") return n * 1024
            if (u == "Ti") return n * 1048576
            if (u == "k") return n * 1000 / 1048576
            if (u == "M") return n * 1000000 / 1048576
            if (u == "G") return n * 1000000000 / 1048576
            if (u == "m") return n / 1000 / 1048576
            if (u == "") return n / 1048576
            return -1
        }
        # userMemory uses the OpenWhisk unit letters m/g (MiB/GiB).
        function pool(v) { if (v ~ /^[0-9]+[mM]$/) return v + 0; if (v ~ /^[0-9]+[gG]$/) return (v + 0) * 1024; return -1 }
        {
            if ($3 != "Running" && $3 != "Pending") next
            if ($1 == "openserverless" && $2 ~ /^wsk[0-9]*-/) next
            k = split($4, req, ",")
            for (i = 1; i <= k; i++) { r = mib(req[i]); if (r < 0) { bad = 1 } else { used += r } }
        }
        END {
            cur = pool(current)
            if (cur < 0) { print "skip unreadable userMemory \"" current "\""; exit }
            if (explicit != "") {
                if (explicit !~ /^[0-9]+$/ || explicit < 512) { print "skip TRUSTANT_INVOKER_POOL_MB must be a number of MiB, at least 512"; exit }
                want = int(explicit / 256) * 256
            } else {
                if (bad) { print "skip a pod memory request could not be read"; exit }
                if (split(alloc, nodes, " ") != 1 || (a = mib(nodes[1])) <= 0) { print "skip not a single node with a readable allocatable memory"; exit }
                ceiling = pool(original); if (ceiling < 0) ceiling = cur
                want = int((a - used - margin) / 256) * 256
                if (want > ceiling) want = ceiling
                if (want < 1024) want = 1024
            }
            printf "fit %d %d %d %d\n", cur, want, a, used
        }' <<<"$others")"
    case "$plan" in
        skip*) echo "invoker pool: ${plan#skip }, left at ${current:-unknown}"; return 0 ;;
        fit*) ;;
        *) echo "invoker pool: could not size it, left at ${current:-unknown}"; return 0 ;;
    esac
    local cur want node used
    read -r _ cur want node used <<<"$plan"
    local basis="allocatable ${node} MiB, other pods ${used} MiB"
    [[ -n "${TRUSTANT_INVOKER_POOL_MB:-}" ]] && basis="TRUSTANT_INVOKER_POOL_MB"
    if (( want == cur )); then
        echo "invoker pool: ${cur}m already fits (${basis})"
        return 0
    fi
    local patch="{\"spec\":{\"configs\":{\"invoker\":{\"containerPool\":{\"userMemory\":\"${want}m\"}}}}}"
    [[ -n "$original" ]] || patch="{\"metadata\":{\"annotations\":{\"${annotation}\":\"${current}\"}},${patch#\{}"
    if kube -n openserverless patch "$whisk" --type merge -p "$patch" >/dev/null; then
        echo "invoker pool: ${cur}m -> ${want}m (${basis}); the controller restarts to apply it"
    else
        echo "invoker pool: patch to ${want}m failed, left at ${current}" >&2
    fi
}
fit_invoker_pool

# 2c. Start one forwarder for the complete namespace. WHY: separate kubefwd
# processes each allocate their first service to the same loopback address and
# race for ports; trustant-svc is excluded because it would steal 8910/4096/5173.
command -v kubefwd &>/dev/null \
    || { echo "kubefwd is missing — run ./start.sh (macOS or native Linux) or install the pinned version before run.sh" >&2; exit 1; }
FORWARD_PROBE_SERVICE="$(
    kube -n openserverless get services \
        -o custom-columns=NAME:.metadata.name --no-headers 2>/dev/null \
        | awk '$1 != "trustant-svc" { print $1; exit }'
)"
if [[ -z "$FORWARD_PROBE_SERVICE" ]]; then
    echo "no openserverless service is available for kubefwd readiness (trustant-svc is intentionally excluded)" >&2
    exit 1
fi
# WHY: kubefwd holds loopback addresses and /etc/hosts entries. A forwarder left
# by a previous run (closed shell, dropped VM session, a run that died before its
# trap was armed) makes the one spawned below exit within milliseconds, and its
# sudo supervisor is then gone before it can record the child PID -- the
# "kubefwd supervisor exited before recording its child PID" abort. Step 1's lsof
# sweep cannot catch this: kubefwd excludes trustant-svc precisely so it never
# binds 8910/5173/4096.
#
# kill_kubefwd sends SIGINT first, since kubefwd restores /etc/hosts on INT, and
# SIGKILL only to one that ignores it. A saved PID file means the previous run
# never finished its shutdown, so /etc/hosts may still carry its entries even
# when no process is left: restore it then, and after any SIGKILL.
reap_stale_kubefwd() {
    local pids pid unclean=0
    mapfile -t pids < <({ pgrep -x kubefwd; cat "$KUBEFWD_SAVED_PID"; } 2>/dev/null | sort -u)
    [[ -f "$KUBEFWD_SAVED_PID" ]] && unclean=1
    if [[ "${#pids[@]}" -gt 0 ]] && pgrep -x kubefwd >/dev/null 2>&1; then
        echo "Terminating leftover kubefwd process(es) from a previous run..."
    fi
    for pid in "${pids[@]}"; do
        kill_kubefwd "$pid"
    done
    if [[ "$unclean" == 1 || "$KUBEFWD_KILLED" == 1 ]]; then restore_hosts; fi
    KUBEFWD_KILLED=0
    rm -f "$KUBEFWD_SAVED_PID"
    [[ "${#pids[@]}" -gt 0 ]] || return 0
    # Bounded final drain so the spawn below cannot race a forwarder that is
    # still exiting and has not yet released its sockets.
    for _ in $(seq 1 50); do
        pgrep -x kubefwd >/dev/null 2>&1 || return 0
        sleep 0.1
    done
    # Non-fatal: let the readiness path below produce the real diagnostic with
    # its log tail rather than inventing a second way to refuse to start.
    echo "warning: a kubefwd process is still running; startup may fail" >&2
}

reap_stale_kubefwd

# No kubefwd is running now: this is the /etc/hosts a forced kill restores.
mkdir -p "$KUBEFWD_STATE_DIR"
cp /etc/hosts "$KUBEFWD_SAVED_HOSTS"

KUBEFWD_RUNTIME_DIR="$(mktemp -d -t trustant-kubefwd.XXXXXX)"
KUBEFWD_LOG="$KUBEFWD_RUNTIME_DIR/kubefwd.log"
KUBEFWD_PID_FILE="$KUBEFWD_RUNTIME_DIR/kubefwd.pid"
: >"$KUBEFWD_LOG"
# WHY: sudo is only a supervisor here. The root shell records its own PID and
# then execs kubefwd, preserving that PID as the process run.sh must supervise.
# The PID file starts absent inside a private directory: Linux can reject root
# writes to a user-created regular file directly under sticky /tmp.
# shellcheck disable=SC2024  # the log must stay user-owned, so the redirect runs unprivileged
sudo -n sh -c 'printf "%s\n" "$$" >"$1"; shift; exec "$@"' sh \
    "$KUBEFWD_PID_FILE" kubefwd svc \
    -f 'metadata.name!=trustant-svc' \
    --kubeconfig "$KUBECONFIG_FILE" \
    -n openserverless >"$KUBEFWD_LOG" 2>&1 &
KUBEFWD_SUDO_PID=$!

for _ in $(seq 1 50); do
    [[ -s "$KUBEFWD_PID_FILE" ]] && break
    if ! sudo_alive "$KUBEFWD_SUDO_PID"; then
        echo "kubefwd supervisor exited before recording its child PID:" >&2
        tail -n 80 "$KUBEFWD_LOG" >&2
        exit 1
    fi
    sleep 0.1
done
KUBEFWD_PID="$(cat "$KUBEFWD_PID_FILE" 2>/dev/null || true)"
if [[ ! "$KUBEFWD_PID" =~ ^[0-9]+$ ]]; then
    echo "kubefwd did not publish a valid child PID:" >&2
    tail -n 80 "$KUBEFWD_LOG" >&2
    exit 1
fi
# Saved at start, outside the temporary directory, for the next run's reaper.
printf '%s\n' "$KUBEFWD_PID" >"$KUBEFWD_SAVED_PID"

KUBEFWD_READY=false
for _ in $(seq 1 60); do
    if ! sudo -n kill -0 "$KUBEFWD_PID" 2>/dev/null; then
        echo "kubefwd exited before it became ready:" >&2
        tail -n 80 "$KUBEFWD_LOG" >&2
        exit 1
    fi
    if getent ahostsv4 "$FORWARD_PROBE_SERVICE" 2>/dev/null \
        | awk '{print $1}' | grep -q '^127\.'; then
        KUBEFWD_READY=true
        break
    fi
    sleep 1
done
if [[ "$KUBEFWD_READY" != true ]]; then
    echo "kubefwd readiness timed out: ${FORWARD_PROBE_SERVICE} did not resolve to a loopback address" >&2
    tail -n 80 "$KUBEFWD_LOG" >&2
    exit 1
fi
echo "kubefwd ready for namespace openserverless (excluding trustant-svc)"

# 2d. ensure the local (CPU) ollama is serving on :11434 (OLLAMA_ENDPOINT).
#     start.sh installs it in the VM (owned by another user), so probe the port
#     system-wide with `ss` — unprivileged `lsof -i` only sees this user's own
#     sockets and would miss it, spawning a second server that fails to bind.
#     When OLLAMA_ENDPOINT points at another host (e.g. the Windows host's
#     ollama reached from WSL), there is nothing to start locally.
OLLAMA_URL="${OLLAMA_ENDPOINT:-$(grep -m1 '^OLLAMA_ENDPOINT=' .env 2>/dev/null | cut -d= -f2-)}"
case "${OLLAMA_URL:-http://localhost:11434}" in
    http://localhost:*|http://127.0.0.1:*|https://localhost:*|https://127.0.0.1:*)
        if ! ss -ltn 2>/dev/null | grep -q ':11434 '; then
            echo "Starting ollama serve..."
            ollama serve &
            OLLAMA_PID=$!
        fi
        ;;
    *)
        echo "Using remote ollama at ${OLLAMA_URL}; not starting a local one"
        ;;
esac

# Own the roots themselves so empty directories and hidden Trustant state are
# handled without an unmatched `*` warning on the first clean run.
sudo chown -Rf "$(id -u):$(id -g)" "$WORKSPACE_DIR" "$WORKBENCH_DIR"

# 5. Trustant handles Ollama Cloud sign-in from the web UI via
#    /api/ollama-connect. Do not call `ops trustant signin` here: that helper
#    can invoke legacy Docker-based Ollama commands that are not valid for Lima
#    dev environments.
#
# Resolve the host-reachable URL, in order:
#   1. the current.ip start.sh wrote — on a native Linux host this is the LAN
#      address, so the printed URL also works from another machine;
#   2. lima0, the host<->guest interface start.sh sets up in the VM, whose
#      address is what the Mac browser can reach;
#   3. 127.0.0.1, correct for a local-only browser.
SUPPORT_IP_FILE="${XDG_CONFIG_HOME:-$HOME/.config}/trustant/current.ip"
IP="$(cat "$SUPPORT_IP_FILE" 2>/dev/null | tr -d '[:space:]')"
[[ -n "$IP" ]] || IP="$(ip -4 -o addr show lima0 2>/dev/null | awk '{print $4}' | cut -d/ -f1)"
[[ -n "$IP" ]] || IP="127.0.0.1"
GUI_HOST="trustant.${IP}.nip.io"
URL="http://${GUI_HOST}:8910/"

# Air can keep running while the application builds or retries a failed build.
echo "Trustant server: starting (waiting for HTTP on port 8910)"
if [[ "${TRUSTANT_AUTH_MODE:-}" != "local" ]]; then
    echo "WARNING: authentication is disabled; port 8910 serves the terminal, files and deploy APIs over plain HTTP to every host that can reach it. Set TRUSTANT_AUTH_MODE=local (see spec/authentication.md)."
fi
air &
AIR_PID=$!

# Use the real GUI hostname for routing and resolve it locally for this probe.
# Startup should not depend on external DNS or an HTTP proxy.
deadline=$((SECONDS + 60))
while kill -0 "$AIR_PID" 2>/dev/null; do
    if curl --fail --silent --max-time 2 --noproxy '*' \
        --resolve "${GUI_HOST}:8910:127.0.0.1" "${URL}api/version" -o /dev/null; then
        printf '\nTrustant server: ready\nOpen the GUI: %s\n' "$URL"
        break
    fi
    if (( deadline > 0 && SECONDS >= deadline )); then
        printf '\nTrustant server: still waiting for HTTP (60 seconds elapsed)\n'
        printf 'GUI URL when ready: %s\nCheck the Air output for startup errors.\n' "$URL"
        deadline=0
    fi
    sleep 1
done
if ! kill -0 "$AIR_PID" 2>/dev/null; then
    echo "Trustant server: Air exited. Check the startup output above." >&2
    status=0
    wait "$AIR_PID" || status=$?
    exit "$((status == 0 ? 1 : status))"
fi
echo "Interrupt with ^C"
# WSL is restarted from PowerShell; Lima and native Ubuntu from start.sh.
if [[ -n "${WSL_DISTRO_NAME:-}" ]] || grep -qi microsoft /proc/version 2>/dev/null; then
    echo "Use .\\start.ps1 to restart"
else
    echo "Use ./start.sh to restart"
fi
echo ""

# wait until ^c
wait "$AIR_PID"
