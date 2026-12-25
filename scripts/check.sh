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

# check.sh - runs the project checks in one go on Linux (the Ubuntu
# environment, WSL) and macOS, then prints one PASS/FAIL/SKIP line per step.
# On Windows use scripts/check.ps1, which runs the Go tests in WSL.
# See CONTRIBUTING.md and spec/8-e2e.md.
#
#   ./scripts/check.sh          everything: gofmt, go vet (Linux, Windows,
#                               macOS), staticcheck, govulncheck, Go tests with
#                               -race -shuffle=on, npm run lint, the UI helper
#                               tests and the Playwright E2E specs
#   ./scripts/check.sh --quick  no Playwright, no govulncheck (network), Go
#                               tests without -race
#
# A step whose tool is missing is reported as SKIP with the reason; a failing
# step does not stop the others. Exit status: 0 when nothing failed, 1 otherwise.
# When _build.txt (embedded by main.go, ignored by Git) is missing, a
# placeholder is written for the run and removed at the end.

set -u
cd "$(dirname "$0")/.." || exit 1

quick=0
for arg in "$@"; do
    case "$arg" in
        --quick | -q) quick=1 ;;
        -h | --help)
            sed -n '17,32p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "check.sh: unknown option $arg (see --help)" >&2
            exit 2
            ;;
    esac
done

# gofmt and the lint pick their files from Git; a copy without .git would
# check nothing and still pass.
if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    echo "check.sh: run it in a Git checkout (git ls-files lists the files to check)" >&2
    exit 2
fi

# The pinned analyzer versions, named in the SKIP messages.
STATICCHECK_VERSION='' GOVULNCHECK_VERSION=''
# shellcheck source=scripts/tool-versions.env
. scripts/tool-versions.env
unknown='<version in scripts/tool-versions.env>'

names=()
results=()
times=()
notes=()

record() { # name result seconds note
    names+=("$1")
    results+=("$2")
    times+=("$3")
    notes+=("$4")
}

# step NAME COMMAND... runs the command, shows its output, records the result.
step() {
    local name=$1 start rc
    shift
    printf '\n--- %s ---\n' "$name"
    start=$SECONDS
    "$@"
    rc=$?
    if [ "$rc" -eq 0 ]; then
        record "$name" PASS $((SECONDS - start)) ""
    else
        record "$name" FAIL $((SECONDS - start)) "exit $rc"
    fi
}

skip() { # name reason
    printf '\n--- %s ---\nSKIP: %s\n' "$1" "$2"
    record "$1" SKIP 0 "$2"
}

have() { command -v "$1" >/dev/null 2>&1; }

gobin=""
if have go; then
    gobin="$(go env GOPATH)/bin"
fi
tool() { # name: the tool on PATH or in $(go env GOPATH)/bin
    if have "$1"; then
        command -v "$1"
    elif [ -n "$gobin" ] && [ -x "$gobin/$1" ]; then
        echo "$gobin/$1"
    fi
}

if [ ! -e _build.txt ]; then
    printf 'Version: check\n' >_build.txt
    trap 'rm -f _build.txt' EXIT
fi

# The packages of the server. Not ./...: acp/pi-acp/node_modules holds a Go
# package. cmd/trumcp is its own Go module, with one package.
server_packages=(. ./internal/...)

go_fmt() {
    local unformatted
    unformatted=$(git ls-files -z '*.go' | xargs -0 gofmt -l)
    [ -z "$unformatted" ] && return 0
    echo "gofmt needed:"
    echo "$unformatted"
    return 1
}

go_vet() {
    local goos rc=0
    for goos in linux windows darwin; do
        echo "GOOS=$goos go vet"
        GOOS=$goos CGO_ENABLED=0 go vet "${server_packages[@]}" || rc=1
        GOOS=$goos CGO_ENABLED=0 go -C cmd/trumcp vet . || rc=1
    done
    return "$rc"
}

go_staticcheck() {
    local goos rc=0
    for goos in linux windows darwin; do
        echo "GOOS=$goos staticcheck"
        GOOS=$goos "$1" "${server_packages[@]}" || rc=1
        (cd cmd/trumcp && GOOS=$goos "$1" .) || rc=1
    done
    return "$rc"
}

go_vulncheck() {
    local rc=0
    "$1" "${server_packages[@]}" || rc=1
    (cd cmd/trumcp && "$1" .) || rc=1
    return "$rc"
}

go_test() { # the server, then trumcp, which is its own Go module
    local rc=0 flags=(-count=1 -shuffle=on)
    if [ "$quick" -eq 0 ]; then
        flags+=(-race)
        local -x CGO_ENABLED=1
    fi
    go test "${flags[@]}" "${server_packages[@]}" || rc=1
    go -C cmd/trumcp test "${flags[@]}" . || rc=1
    return "$rc"
}

node_tests() {
    local script rc=0
    for script in $(node -e 'for (const name of Object.keys(require("./package.json").scripts)) if (/^test:/.test(name) && name !== "test:e2e") console.log(name)'); do
        echo "npm run $script"
        npm run --silent "$script" || rc=1
    done
    return "$rc"
}

if have go && have git; then
    step "gofmt" go_fmt
    step "go vet" go_vet
    staticcheck=$(tool staticcheck)
    if [ -n "$staticcheck" ]; then
        step "staticcheck" go_staticcheck "$staticcheck"
    else
        skip "staticcheck" "not installed (go install honnef.co/go/tools/cmd/staticcheck@${STATICCHECK_VERSION:-$unknown})"
    fi
    govulncheck=$(tool govulncheck)
    if [ "$quick" -eq 1 ]; then
        skip "govulncheck" "--quick"
    elif [ -n "$govulncheck" ]; then
        step "govulncheck" go_vulncheck "$govulncheck"
    else
        skip "govulncheck" "not installed (go install golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION:-$unknown})"
    fi
    if [ "$quick" -eq 0 ] && ! have gcc && ! have cc; then
        skip "go test" "-race needs a C compiler (install gcc, or use --quick)"
    else
        step "go test" go_test
    fi
else
    skip "Go" "go or git not found"
fi

if have node && have npm; then
    if [ -d node_modules/@biomejs/biome ]; then
        step "npm run lint" npm run --silent lint
    else
        skip "npm run lint" "run npm ci first"
    fi
    step "node tests" node_tests
    if [ "$quick" -eq 1 ]; then
        skip "Playwright" "--quick"
    elif [ -d node_modules/@playwright/test ]; then
        step "Playwright" npm run --silent test:e2e
    else
        skip "Playwright" "run npm ci and npx playwright install chromium-headless-shell"
    fi
else
    skip "Node" "node or npm not found"
fi

failed=0
printf '\n%-14s %-6s %6s  %s\n' "Check" "Result" "Time" "Note"
for i in "${!names[@]}"; do
    printf '%-14s %-6s %5ss  %s\n' "${names[$i]}" "${results[$i]}" "${times[$i]}" "${notes[$i]}"
    [ "${results[$i]}" = FAIL ] && failed=1
done
exit $failed
