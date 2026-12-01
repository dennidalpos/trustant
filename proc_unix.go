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

//go:build !windows

package main

import "syscall"

// Process-group helpers. Trustant runs on Linux, where every managed child is
// started in its own process group so it can be stopped with its descendants.
// proc_windows.go provides stubs only so the package builds and vets on a
// Windows development machine.

func procGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

func procJoinGroupAttr(pgid int) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
}

func getpgid(pid int) (int, error) {
	return syscall.Getpgid(pid)
}

// killProcess sends sig to pid; a negative pid addresses a process group.
func killProcess(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}
