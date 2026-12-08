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

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestOpsDevelLogIsPrivateAndOutsideWorkbench(t *testing.T) {
	root := t.TempDir()
	trustantRuntimeLogRootOverride = filepath.Join(root, "runtime")
	t.Cleanup(func() { trustantRuntimeLogRootOverride = "" })

	path, err := opsDevelLogPath("example")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	writer, err := openRotatingRuntimeLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("watcher ready\n")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("watcher log mode = %o, want 600", info.Mode().Perm())
	}
	directoryInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0700 {
		t.Fatalf("watcher log directory mode = %o, want 700", directoryInfo.Mode().Perm())
	}
}

func TestOpsDevelLogRotatesAtBoundedSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime", "example", "ops-ide-devel.log")
	writer, err := openRotatingRuntimeLog(path)
	if err != nil {
		t.Fatal(err)
	}
	writer.maxBytes = 64
	if _, err := writer.Write(bytes.Repeat([]byte("a"), 48)); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(bytes.Repeat([]byte("b"), 48)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if len(current) > 64 || len(previous) > 64 {
		t.Fatalf("rotated logs exceed bound: current=%d previous=%d", len(current), len(previous))
	}
}

// A rotation that fails after closing the old file must not leave the writer
// on a closed handle: once the cause is gone, writes reach the log again.
func TestOpsDevelLogRecoversFromFailedRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops-ide-devel.log")
	writer, err := openRotatingRuntimeLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.maxBytes = 16

	// A non-empty directory where the previous generation goes: the removal
	// in rotateLocked fails after the current file was closed.
	blocker := filepath.Join(path+".1", "keep")
	if err := os.MkdirAll(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("abcdefgh")); err == nil {
		t.Fatal("rotation should have failed")
	}
	if err := os.RemoveAll(path + ".1"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("ok")); err != nil {
		t.Fatalf("write after the failed rotation: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("ok")) {
		t.Fatalf("log = %q (%v), want the new write", data, err)
	}
}
