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

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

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

// processSession reads the state and session ID of pid from /proc.
func processSession(pid int) (state string, sid int, ok bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, false
	}
	// The command name is in parentheses and may contain spaces and ")".
	_, rest, found := strings.Cut(string(data[strings.LastIndexByte(string(data), ')')+1:]), " ")
	fields := strings.Fields(rest) // state ppid pgrp session ...
	if !found || len(fields) < 4 {
		return "", 0, false
	}
	sid, err = strconv.Atoi(fields[3])
	return fields[0], sid, err == nil
}

// sessionProcesses lists the running processes of session sid. Zombies are left
// out: they hold nothing open and only wait to be reaped. Without /proc it is
// always empty.
func sessionProcesses(sid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if state, session, ok := processSession(pid); ok && session == sid && state != "Z" && state != "X" {
			pids = append(pids, pid)
		}
	}
	return pids
}

// signalSession sends the signals to every process of session sid. The session
// is checked again once the process handle is open, so a PID reused after the
// scan is not signalled.
func signalSession(sid int, signals ...syscall.Signal) {
	for _, pid := range sessionProcesses(sid) {
		process, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		if _, session, ok := processSession(pid); ok && session == sid {
			for _, sig := range signals {
				_ = process.Signal(sig)
			}
		}
		_ = process.Release()
	}
}

// hangupSession tells a session its terminal is gone: SIGHUP, which an
// interactive shell obeys while it ignores SIGTERM, SIGTERM for programs that
// ignore SIGHUP, and SIGCONT so a stopped job receives them.
func hangupSession(sid int) {
	signalSession(sid, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGCONT)
}

// interruptiblePTY returns the PTY master in non-blocking mode, so a deadline
// ends a pending read or write. WHY: the pty package leaves it blocking, and
// then not even Close returns a read while some process holds the other side.
// On any failure the original file is returned.
func interruptiblePTY(ptmx *os.File) *os.File {
	if runtime.GOOS != "linux" {
		return ptmx
	}
	syscall.ForkLock.RLock()
	fd, err := syscall.Dup(int(ptmx.Fd()))
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return ptmx
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		_ = syscall.Close(fd)
		return ptmx
	}
	file := os.NewFile(uintptr(fd), ptmx.Name())
	_ = ptmx.Close()
	return file
}
