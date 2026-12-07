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

# macos-check.sh - checks the macOS paths of install, start.sh, scripts/ssh.sh and
# scripts/prep.sh on a real Mac, one PASS/FAIL/SKIP line per step, then a summary.
# Hosted CI cannot do this: the arm64 macOS runners are not assigned and no hosted
# macOS runner can boot a Lima VM (docs/ci-environments.md). See spec/start.md.
#
# Runs with the macOS system bash (3.2) on purpose: that is the bash start.sh
# meets there, so nothing here needs a newer one.
#
#   ./scripts/macos-check.sh            quick: no downloads, the VM is not touched
#   ./scripts/macos-check.sh --vm       also ./start.sh -n, support files, ssh.sh,
#                                       prep.sh, run_privileged in the VM, then
#                                       ./start.sh -s and ./start.sh -n again
#   ./scripts/macos-check.sh --fresh    like --vm, after ./start.sh -k (deletes the VM)
#   ./scripts/macos-check.sh --install  also runs ./install into a temporary folder
#                                       (clones this checkout, downloads ~4.5 GB
#                                       unless dist/ already holds the files)
#
# The full output is also written to a log file whose path is printed at the end:
# send that file back with the results.

usage() { sed -n '17,35p' "$0" | sed 's/^# \{0,1\}//'; }

DO_VM=false; DO_FRESH=false; DO_INSTALL=false
while [ $# -gt 0 ]; do
  case "$1" in
    --vm) DO_VM=true ;;
    --fresh) DO_VM=true; DO_FRESH=true ;;
    --install) DO_INSTALL=true ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

cd "$(dirname "$0")/.." || exit 1
REPO="$(pwd)"
STAMP="$(date +%Y%m%d-%H%M%S)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/trustant-macos-check.XXXXXX")" || exit 1
LOG="${TMPDIR:-/tmp}/trustant-macos-check-$STAMP.log"
exec > >(tee -a "$LOG") 2>&1

PASSED=0; FAILED=0; SKIPPED=0; FAILURES=""
pass() { PASSED=$((PASSED + 1)); echo "PASS  $1"; }
fail() { FAILED=$((FAILED + 1)); FAILURES="$FAILURES
  - $1"; echo "FAIL  $1"; [ -n "${2:-}" ] && echo "      $2"; return 0; }
skip() { SKIPPED=$((SKIPPED + 1)); echo "SKIP  $1${2:+ ($2)}"; }
section() { echo; echo "== $1"; }
# check <name> <command...>: PASS when the command succeeds.
check() { local name="$1"; shift; if "$@" >/dev/null 2>&1; then pass "$name"; else fail "$name"; fi; }

SUPPORT_DIR="$HOME/Library/Application Support/Trustant"
export LIMA_HOME="$REPO/data/lima"
VM_NAME="trudev"
SHA_ABC="ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

# Functions copied out of start.sh, so the checks exercise the real code. An
# empty extraction means start.sh changed shape and this script must follow.
extract() { sed -n "/^$1() {/,/^}/p" start.sh; }

# -------------------------------------------------------------------- host
section "Host"
echo "date:  $(date -u '+%Y-%m-%d %H:%M UTC')"
echo "repo:  $REPO ($(git rev-parse --short HEAD 2>/dev/null || echo 'no git'))"
if [ "$(uname -s)" != Darwin ]; then
  echo "This script checks the macOS paths and must run on a Mac (uname -s: $(uname -s))."
  exit 2
fi
sw_vers 2>/dev/null | sed 's/^/       /'
echo "arch:  $(uname -m)"
echo "bash:  $(/bin/bash --version | head -n 1)"
echo "shell bash running this script: $BASH_VERSION"
case "$BASH_VERSION" in
  3.2.*) pass "runs under the system bash 3.2" ;;
  *) skip "runs under the system bash 3.2" "this is bash $BASH_VERSION: run it as /bin/bash $0 to cover 3.2" ;;
esac
case "$(uname -m)" in
  arm64) pass "Apple silicon host (the case CI cannot cover)" ;;
  *) skip "Apple silicon host" "$(uname -m): Intel is already covered by CI" ;;
esac

# ----------------------------------------------------------- prerequisites
section "Prerequisites (install, docs/setup-macos.md)"
check "brew is installed" command -v brew
check "git is installed" command -v git
if command -v limactl >/dev/null 2>&1; then
  pass "limactl is installed ($(limactl --version 2>/dev/null))"
else
  fail "limactl is installed" "brew install lima"
fi
hv="$(sysctl -n kern.hv_support 2>/dev/null)"
if [ "$hv" = 1 ]; then pass "hypervisor support (kern.hv_support=1)"
else fail "hypervisor support" "kern.hv_support=${hv:-unknown}: Lima's vz cannot boot a VM"; fi
mem_kb=$(( $(sysctl -n hw.memsize) / 1024 ))
cpus=$(sysctl -n hw.ncpu)
disk_kb=$(df -Pk "$REPO" | awk 'NR==2{print $4}')
check "at least 8 GB of memory ($((mem_kb / 1048576)) GB)" [ "$mem_kb" -ge 7864320 ]
check "at least 4 CPUs ($cpus)" [ "$cpus" -ge 4 ]
check "at least 50 GB free in the checkout ($((disk_kb / 1048576)) GB)" [ "$disk_kb" -ge 52428800 ]
miniops="$(dscacheutil -q host -a name miniops.me | awk '/^ip_address:/{print $2; exit}')"
if [ "$miniops" = 127.0.0.1 ]; then pass "miniops.me resolves to 127.0.0.1"
else fail "miniops.me resolves to 127.0.0.1" "it resolves to ${miniops:-nothing}"; fi
case "$REPO" in
  *[[:space:]]*) fail "checkout path has no spaces" "$REPO" ;;
  *) pass "checkout path has no spaces" ;;
esac
# Lima's longest socket path is about this long below LIMA_HOME (spec/start.md).
sock="$LIMA_HOME/$VM_NAME/ssh.sock.1234567890123456"
if [ "${#sock}" -le 103 ]; then pass "checkout path short enough for Lima sockets (${#sock}/103)"
else fail "checkout path short enough for Lima sockets" "${#sock} bytes, over 103: move the checkout"; fi

# ------------------------------------------------------------------ syntax
section "Syntax with /bin/bash"
bad=""
for f in install start.sh setup.sh run.sh scripts/*.sh; do
  [ -f "$f" ] || continue
  /bin/bash -n "$f" 2>"$WORK/syntax.err" || bad="$bad $f"
done
if [ -z "$bad" ]; then pass "every script parses with /bin/bash"
else fail "every script parses with /bin/bash" "failed:$bad"; cat "$WORK/syntax.err"; fi

# ------------------------------------------------------- shasum (sha256_of)
section "SHA-256 with shasum (start.sh sha256_of, install)"
sha_fn="$(extract sha256_of)"
if [ -z "$sha_fn" ]; then
  fail "sha256_of found in start.sh"
else
  printf abc > "$WORK/abc"
  # `command -v sha256sum` answers "not found": forces the macOS branch even
  # where a sha256sum is installed (newer macOS, coreutils).
  got="$(/bin/bash -c "$sha_fn"'
    command() { if [ "$1 $2" = "-v sha256sum" ]; then return 1; fi; builtin command "$@"; }
    sha256_of "$1"' _ "$WORK/abc" 2>&1)"
  if [ "$got" = "$SHA_ABC" ]; then pass "sha256_of through shasum -a 256"
  else fail "sha256_of through shasum -a 256" "got: $got"; fi
  if command -v sha256sum >/dev/null 2>&1; then
    got="$(/bin/bash -c "$sha_fn"'
      sha256_of "$1"' _ "$WORK/abc" 2>&1)"
    if [ "$got" = "$SHA_ABC" ]; then pass "sha256_of through sha256sum ($(command -v sha256sum))"
    else fail "sha256_of through sha256sum" "got: $got"; fi
  else
    skip "sha256_of through sha256sum" "no sha256sum on this Mac: start.sh uses shasum"
  fi
fi

# ------------------------------------------- run_privileged, bash 3.2 payload
section "run_privileged payload built by bash 3.2 (declare -f apt_get, #211)"
priv_fn="$(sed -n '/^APT_QUIET=/p' start.sh; extract run_privileged)"
if ! grep -q 'declare -f apt_get' <<<"$priv_fn"; then
  fail "run_privileged found in start.sh"
else
  # The real function, with limactl replaced by a stand-in that drops
  # "shell trudev sudo" and runs the rest here: the payload is built by
  # /bin/bash 3.2 and executed by the same bash, without root and without a VM.
  out="$(/bin/bash -c '
    set -euo pipefail
    source ./scripts/apt.sh
    NATIVE_LINUX=false; VM_NAME=trudev
    limactl() { [ "$1 $2 $3" = "shell trudev sudo" ] || { echo "unexpected limactl $*"; return 1; }; shift 3; "$@"; }
    '"$priv_fn"'
    run_privileged PROBE=ok <<'"'"'GUEST'"'"'
type apt_get >/dev/null
[ "$PROBE" = ok ]
[ "$APT_LOCK_TIMEOUT" = 300 ]
[ "$DEBIAN_FRONTEND" = noninteractive ]
echo payload-ok
GUEST
  ' 2>&1)"
  if [ "$out" = payload-ok ]; then pass "payload carries apt_get and the variables"
  else fail "payload carries apt_get and the variables" "$(echo "$out" | tail -n 5)"; fi
  # The text bash 3.2 produces must also parse in the guest's newer bash.
  (source ./scripts/apt.sh; declare -f apt_get) > "$WORK/apt_get.decl"
  check "declare -f apt_get output reparses" /bin/bash -n "$WORK/apt_get.decl"
fi

# ------------------------------------------------- ssh.sh / prep.sh, no VM
section "scripts/ssh.sh and scripts/prep.sh without a VM"
out="$(./scripts/ssh.sh 2>&1)"; rc=$?
if [ $rc = 0 ] && grep -q '^Usage: ./scripts/ssh.sh' <<<"$out"; then pass "ssh.sh with no arguments prints the help"
else fail "ssh.sh with no arguments prints the help" "exit $rc"; fi
out="$(./scripts/ssh.sh -h 2>&1)"; rc=$?
if [ $rc = 0 ] && grep -q -- '-i   image access' <<<"$out"; then pass "ssh.sh -h prints the help"
else fail "ssh.sh -h prints the help" "exit $rc"; fi
if [ -e "$SUPPORT_DIR/id_ed25519" ]; then
  skip "ssh.sh and prep.sh refuse without the support files" "the support files exist (covered by --vm)"
else
  out="$(./scripts/ssh.sh -d true 2>&1)"; rc=$?
  if [ $rc = 1 ] && grep -q 'Trustant installed' <<<"$out"; then pass "ssh.sh refuses without the support files"
  else fail "ssh.sh refuses without the support files" "exit $rc: $out"; fi
  out="$(./scripts/prep.sh 2>&1)"; rc=$?
  if [ $rc = 1 ] && grep -q 'run ./start.sh first' <<<"$out"; then pass "prep.sh refuses without the support files"
  else fail "prep.sh refuses without the support files" "exit $rc: $out"; fi
fi

# ----------------------------------------------------------------- install
if $DO_INSTALL; then
  section "install into a temporary folder"
  target="$WORK/target"; mkdir -p "$target"
  dest="$target/trustant"
  if [ -d dist ] && ls dist/*.deb >/dev/null 2>&1; then
    # A preloaded dist/ next to the checkout is copied in by install (spec/install.md).
    # cp -c clones on APFS, so this copy takes no extra space.
    cp -cR dist "$target/dist" 2>/dev/null || cp -R dist "$target/dist"
    echo "      preloaded dist/ from this checkout"
  fi
  echo "      install log: $WORK/install.log"
  TRUSTANT_DIR="$dest" TRUSTANT_URL="$REPO" /bin/bash ./install </dev/null >"$WORK/install.log" 2>&1
  rc=$?
  if [ $rc = 0 ]; then pass "install exits 0"
  else fail "install exits 0" "exit $rc"; tail -n 20 "$WORK/install.log"; fi
  check "install ends with the ready message" grep -q 'Trustant download is ready' "$WORK/install.log"
  check "install cloned the checkout" [ -f "$dest/start.sh" ]
  check "install wrote .env" [ -f "$dest/.env" ]
  case "$(uname -m)" in arm64) arch=arm64 ;; *) arch=amd64 ;; esac
  if ls "$dest"/dist/truserverless_*_"$arch".deb >/dev/null 2>&1; then
    pass "install cached the serverless package for this arch"
  else fail "install cached the serverless package for this arch"; fi
  if ls "$dest"/dist/ollama-*.tar.zst >/dev/null 2>&1; then pass "install cached and verified the Ollama tarball"
  else fail "install cached and verified the Ollama tarball" "a failed download only warns: see the log"; fi
  out="$(TRUSTANT_DIR="$dest" TRUSTANT_URL="$REPO" /bin/bash ./install </dev/null 2>&1)"; rc=$?
  if [ $rc = 1 ] && grep -q 'already exists' <<<"$out"; then pass "install refuses an existing checkout"
  else fail "install refuses an existing checkout" "exit $rc"; fi
fi

# ---------------------------------------------------------------------- VM
vm_status() { limactl list --format '{{.Status}}' "$VM_NAME" 2>/dev/null; }

if $DO_VM; then
  section "start.sh with the Lima VM"
  if ! command -v limactl >/dev/null 2>&1; then
    fail "VM checks" "limactl is missing"
  else
    if $DO_FRESH; then
      echo "      ./start.sh -k (deletes the VM $VM_NAME)"
      if ./start.sh -k </dev/tty; then pass "start.sh -k deletes the VM"
      else fail "start.sh -k deletes the VM"; fi
      check "no VM left after -k" [ -z "$(vm_status)" ]
    fi
    echo "      ./start.sh -n, log: $WORK/start-n.log (a first start downloads ~4.5 GB and takes a while)"
    start=$SECONDS
    ./start.sh -n </dev/tty >"$WORK/start-n.log" 2>&1; rc=$?
    echo "      took $(( (SECONDS - start) / 60 )) min"
    if [ $rc = 0 ]; then pass "start.sh -n exits 0"
    else fail "start.sh -n exits 0" "exit $rc"; tail -n 30 "$WORK/start-n.log"; fi
    check "VM $VM_NAME is Running" [ "$(vm_status)" = Running ]
    check "the VM lives in data/lima" [ -d "$LIMA_HOME/$VM_NAME" ]
    if grep -qi 'mismatch' "$WORK/start-n.log"; then fail "no checksum mismatch in start.sh's log"
    else pass "no checksum mismatch in start.sh's log"; fi

    section "Support files"
    check "id_ed25519 exists" [ -f "$SUPPORT_DIR/id_ed25519" ]
    IP="$(cat "$SUPPORT_DIR/current.ip" 2>/dev/null)"
    if [[ "$IP" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then pass "current.ip holds an IPv4 address ($IP)"
    else fail "current.ip holds an IPv4 address" "got: ${IP:-nothing}"; fi
    case "$IP" in 192.168.252.*) pass "current.ip is the lima0 address" ;;
      *) fail "current.ip is the lima0 address" "expected 192.168.252.x, got $IP" ;; esac
    APIHOST="$(cat "$SUPPORT_DIR/apihost" 2>/dev/null)"
    check "apihost is http://$IP.nip.io:8080" [ "$APIHOST" = "http://$IP.nip.io:8080" ]
    if curl -fsS --max-time 15 "$APIHOST/api/info" 2>/dev/null | grep -q '"description" *: *"OpenWhisk"'; then
      pass "apihost answers /api/info with OpenWhisk"
    else fail "apihost answers /api/info with OpenWhisk" "OpenWhisk needs 60-90 s after an install: run again"; fi

    section "run_privileged in the VM"
    out="$(/bin/bash -c '
      set -euo pipefail
      source ./scripts/apt.sh
      NATIVE_LINUX=false; VM_NAME='"$VM_NAME"'
      '"$priv_fn"'
      run_privileged PROBE=ok <<'"'"'GUEST'"'"'
type apt_get >/dev/null
[ "$PROBE" = ok ]
[ "$(id -u)" = 0 ]
apt_get -s install jq >/dev/null
echo payload-ok
GUEST
    ' </dev/null 2>&1)"
    if [ "$(echo "$out" | tail -n 1)" = payload-ok ]; then pass "payload from bash 3.2 runs as root in the VM, apt_get included"
    else fail "payload from bash 3.2 runs as root in the VM" "$(echo "$out" | tail -n 5)"; fi

    section "scripts/ssh.sh (the first connection may ask to trust the host key)"
    out="$(./scripts/ssh.sh -d pwd 2>"$WORK/ssh.err" | tr -d '\r')"
    if [ "$(echo "$out" | tail -n 1)" = "$REPO" ]; then pass "ssh.sh -d lands in the same folder in the VM"
    else fail "ssh.sh -d lands in the same folder in the VM" "got: $out $(tail -n 2 "$WORK/ssh.err")"; fi
    out="$(./scripts/ssh.sh -d id -un 2>>"$WORK/ssh.err" | tr -d '\r')"
    check "ssh.sh -d logs in as $(id -un)" [ "$(echo "$out" | tail -n 1)" = "$(id -un)" ]
    out="$(./scripts/ssh.sh -p id -un 2>>"$WORK/ssh.err" | tr -d '\r')"
    check "ssh.sh -p logs in as trustant" [ "$(echo "$out" | tail -n 1)" = trustant ]
    out="$(./scripts/ssh.sh -i hostname 2>>"$WORK/ssh.err" | tr -d '\r')"
    if [ "$(echo "$out" | tail -n 1)" = trustant-0 ]; then pass "ssh.sh -i enters the trustant-0 container"
    else fail "ssh.sh -i enters the trustant-0 container" "got: ${out:-nothing}; is trustant-0 deployed? $(tail -n 2 "$WORK/ssh.err")"; fi

    section "scripts/prep.sh"
    if ./scripts/prep.sh </dev/null; then pass "prep.sh exits 0"; else fail "prep.sh exits 0"; fi
    kc="$HOME/.ops/tmp/kubeconfig"
    check "kubeconfig points to https://$IP:6443" grep -q "server: https://$IP:6443" "$kc"
    check "kubeconfig is mode 600" [ "$(stat -f %Lp "$kc" 2>/dev/null)" = 600 ]
    if command -v kubectl >/dev/null 2>&1; then
      if kubectl --kubeconfig "$kc" --request-timeout=15s get nodes >/dev/null 2>"$WORK/kubectl.err"; then
        pass "kubectl from the Mac reaches k3s (tls-san covers $IP)"
      else fail "kubectl from the Mac reaches k3s" "$(tail -n 2 "$WORK/kubectl.err")"; fi
    else
      skip "kubectl from the Mac reaches k3s" "kubectl is not installed (brew install kubectl)"
    fi

    section "Stop and restart (the Stopped path)"
    if ./start.sh -s </dev/null >"$WORK/start-s.log" 2>&1; then pass "start.sh -s exits 0"
    else fail "start.sh -s exits 0"; tail -n 10 "$WORK/start-s.log"; fi
    check "VM is Stopped" [ "$(vm_status)" = Stopped ]
    ./start.sh -n </dev/tty >"$WORK/start-n2.log" 2>&1; rc=$?
    if [ $rc = 0 ]; then pass "start.sh -n restarts the stopped VM"
    else fail "start.sh -n restarts the stopped VM" "exit $rc"; tail -n 20 "$WORK/start-n2.log"; fi
    check "VM is Running again" [ "$(vm_status)" = Running ]
    if grep -q "exists (Stopped) .* starting it" "$WORK/start-n2.log"       && ! grep -q 'Booting Trustant VM\|never fully provisioned' "$WORK/start-n2.log"; then
      pass "the restart takes the Stopped path (no reinstall)"
    else fail "the restart takes the Stopped path (no reinstall)" "see $WORK/start-n2.log"; fi
  fi
else
  section "start.sh with the Lima VM"
  skip "VM checks" "run with --vm (or --fresh for a clean VM)"
fi
$DO_INSTALL || skip "install checks" "run with --install"

# ---------------------------------------------------------------- summary
section "Summary"
echo "passed $PASSED, failed $FAILED, skipped $SKIPPED"
[ -n "$FAILURES" ] && echo "failed:$FAILURES"
echo "logs:  $WORK"
echo "report: $LOG (send this file back)"
[ "$FAILED" = 0 ]
