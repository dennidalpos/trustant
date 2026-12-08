// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

//go:build linux

package main

import (
	"syscall"
	"unsafe"
)

// waitid(2) constants; the syscall package does not export them.
const (
	waitidPPID   = 1
	waitidExited = 0x4
	waitidNoWait = 0x01000000
)

// waitExitedNoReap blocks until child pid has exited but leaves it a zombie, so
// its PID, and the process group it leads, cannot be reused yet. WHY: a group
// is signalled by number, and once the leader is reaped and the group is empty
// the number may belong to an unrelated process. Signalling between this call
// and the reap is therefore always safe. It reports false when the wait could
// not be done, and then the caller must not signal the group after the reap.
func waitExitedNoReap(pid int) bool {
	var info [16]uint64 // siginfo_t is 128 bytes
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, waitidPPID, uintptr(pid),
			uintptr(unsafe.Pointer(&info[0])), waitidExited|waitidNoWait, 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		return errno == 0
	}
}
