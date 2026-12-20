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

# mcptest.sh - try the MCP server of the development Trustant (port 8910) by hand
# in the MCP Inspector, through trumcp. Needs Go and npx on this machine. Ctrl-C
# stops it. See spec/22-mcpserver.md.
set -euo pipefail
cd "$(dirname "$0")/../cmd/trumcp"

INSPECTOR="@modelcontextprotocol/inspector@2.17.0"

for tool in go npx; do
  command -v "$tool" >/dev/null 2>&1 || { echo "$tool not found on PATH" >&2; exit 1; }
done
exec npx -y "$INSPECTOR" -- go run . --port "${1:-8910}"
