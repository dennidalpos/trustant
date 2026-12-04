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

# shellcheck shell=bash
#
# apt_get ARGS... - apt-get as root (through sudo when needed) that waits while
# another program, such as Ubuntu's unattended upgrades, holds an apt lock.
# It gives up after APT_LOCK_TIMEOUT seconds (300). See spec/start.md.
#
# Sourced by setup.sh, start.sh and the other scripts here. start.sh also sends
# the function to its root payloads and start.ps1 to the WSL bootstrap, so it
# uses nothing defined outside and this file stays plain ASCII.
#
# Not `-o DPkg::Lock::Timeout`: it covers the dpkg lock only, and apt-get fails at
# once when the package lists or the downloaded packages are locked.
apt_get() {
  local limit="${APT_LOCK_TIMEOUT:-300}" started=$SECONDS told="" err rc
  # No debconf questions, and no needrestart report: without a pty it prints a
  # CR-less staircase. LC_ALL=C keeps the lock message recognizable.
  local run=(env LC_ALL=C DEBIAN_FRONTEND=noninteractive
    NEEDRESTART_SUSPEND=1 NEEDRESTART_MODE=a apt-get)
  if [ "$(id -u)" != 0 ]; then run=(sudo "${run[@]}"); fi
  # A file and not a pipe: a service started by a package may keep stderr open.
  err="$(mktemp)" || return 1
  while :; do
    rc=0
    "${run[@]}" "$@" 2>"$err" || rc=$?
    if [ "$rc" = 0 ] || ! grep -q 'Could not get lock' "$err"; then break; fi
    if [ $((SECONDS - started)) -ge "$limit" ]; then
      echo "apt is still in use by another program after ${limit}s: let it finish, then run this again" >&2
      break
    fi
    if [ -z "$told" ]; then
      echo "apt is in use by another program (system updates?): waiting up to ${limit}s" >&2
      told=1
    fi
    sleep 3
  done
  cat "$err" >&2
  rm -f "$err"
  return "$rc"
}
