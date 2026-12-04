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

//go:build windows

package main

import (
	"os"
	"syscall"
)

// Stubs for proc_unix.go. Trustant does not run on Windows; these exist only
// so go build and go vet work there. Every call reports EWINDOWS.

func procGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

func procJoinGroupAttr(int) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

func getpgid(int) (int, error) {
	return 0, syscall.EWINDOWS
}

func killProcess(int, syscall.Signal) error {
	return syscall.EWINDOWS
}

func processSession(int) (string, int, bool) { return "", 0, false }

func sessionProcesses(int) []int { return nil }

func signalSession(int, ...syscall.Signal) {}

func hangupSession(int) {}

func interruptiblePTY(ptmx *os.File) *os.File { return ptmx }
