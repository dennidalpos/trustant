#!/usr/bin/env bash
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

# Functions shared by build.sh and hotfix.sh. Source this file from the
# repository root; sourcing only defines them.

host_arch() {
    case "$(uname -m)" in
    x86_64) echo amd64 ;;
    aarch64 | arm64) echo arm64 ;;
    *) uname -m ;;
    esac
}

# write_build_txt TAG [VERSION] - the version defaults to version.txt.
#
# Go embeds _build.txt at compile time (main.go), so this MUST run before
# `go build` -- otherwise the binary reports an older build string (for a
# hotfix, the BASE one) and there is no way to tell from the running UI
# whether the new build is live. buildinfo.Parse reads Branch and Stream; without
# them the UI falls back to the mounted repo's branch. _build.txt is
# gitignored, so writing it cannot dirty the tree.
write_build_txt() {
    local tag="$1" version branch stream
    version="${2:-$(cat version.txt)}"
    branch="${TRUSTANT_BUILD_BRANCH:-$(git branch --show-current 2>/dev/null || true)}"
    branch="${branch:-detached}"
    stream="${TRUSTANT_BUILD_STREAM:-$branch}"
    printf "Version: %s\nBuild: %s\nBranch: %s\nStream: %s\n" \
        "$version" "$tag" "$branch" "$stream" >_build.txt
}
