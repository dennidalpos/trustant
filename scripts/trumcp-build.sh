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

# trumcp-build.sh GOOS GOARCH - compile cmd/trumcp, the MCP bridge that runs on
# the host next to the agents, into dist/. start.sh and start.ps1 run it where
# the Go toolchain of setup.sh is: in the VM, the WSL distribution or on Linux.
# See spec/22-mcpserver.md.
set -euo pipefail
cd "$(dirname "$0")/.."

GOOS="${1:?usage: trumcp-build.sh GOOS GOARCH}"
GOARCH="${2:?usage: trumcp-build.sh GOOS GOARCH}"
export GOOS GOARCH CGO_ENABLED=0

# Non-interactive shells do not read the rc files that setup.sh writes.
export PATH="$HOME/.g/go/bin:$HOME/.g/bin:$PATH:/usr/local/go/bin"
command -v go >/dev/null 2>&1 || { echo "go not found (run setup.sh first)" >&2; exit 1; }

ext=""
[[ "$GOOS" != windows ]] || ext=".exe"
out="$PWD/dist/trumcp-$GOOS-$GOARCH$ext"
mkdir -p dist
(cd cmd/trumcp && go build -trimpath -buildvcs=false -o "$out" .)
