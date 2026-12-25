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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func TestCheckSSHKeyPersistsKeyInWorkspace(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not available")
	}

	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	workspace := filepath.Join(tmp, "workspace")
	t.Setenv("HOME", home)
	settings.WorkspaceDir = workspace
	sshKeyAvailable = false

	checkSSHKey()
	if !sshKeyAvailable {
		t.Fatalf("expected ssh key to be available after first check")
	}

	persistentKey := filepath.Join(workspace, ".trustant", "ssh", "id_ed25519")
	persistentPub := persistentKey + ".pub"
	homeKey := filepath.Join(home, ".ssh", "id_ed25519")
	homePub := homeKey + ".pub"
	for _, path := range []string{persistentKey, persistentPub, homeKey, homePub} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected %s to exist: %v", path, err)
		}
	}
	firstPub, err := os.ReadFile(homePub)
	if err != nil {
		t.Fatalf("failed to read public key: %v", err)
	}

	if err := os.RemoveAll(filepath.Join(home, ".ssh")); err != nil {
		t.Fatalf("failed to remove ephemeral ssh dir: %v", err)
	}
	sshKeyAvailable = false
	checkSSHKey()
	if !sshKeyAvailable {
		t.Fatalf("expected ssh key to be available after simulated pod restart")
	}
	secondPub, err := os.ReadFile(homePub)
	if err != nil {
		t.Fatalf("failed to read public key after restart: %v", err)
	}
	if string(firstPub) != string(secondPub) {
		t.Fatalf("public key changed after simulated pod restart")
	}
}

// A browser connected to the port is reported by a plain `lsof -i`, and would
// be killed together with the old server.
func TestKillProcessOnPortSelectsListenersOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	dir := t.TempDir()
	// Reports no process, so nothing is killed.
	if err := os.WriteFile(filepath.Join(dir, "lsof"), []byte("#!/bin/sh\necho \"$@\" > "+dir+"/args\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := killProcessOnPort("4096"); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil || !strings.Contains(string(args), "-tiTCP:4096 -sTCP:LISTEN") {
		t.Fatalf("lsof arguments = %q (%v), want listeners only", args, err)
	}
}

// The pgid file launch writes has the group on the first line and the boot
// marker on the second; preflight must read it the same way and terminate the
// group, or a server restart leaves the previous app's processes running (#234).
func TestCleanupPgidFileReadsTheBootMarkerFormat(t *testing.T) {
	isolateSharedWorkspace(t)
	originalMarker, originalTerminate := bootMarker, terminateProcessGroup
	t.Cleanup(func() { bootMarker, terminateProcessGroup = originalMarker, originalTerminate })
	bootMarker = func() string { return "this boot" }
	var terminated []int
	terminateProcessGroup = func(pgid int) error {
		terminated = append(terminated, pgid)
		return nil
	}

	cases := []struct {
		name    string
		content string
		want    []int
	}{
		{"same boot", "4242\nthis boot", []int{4242}},
		{"before a restart", "4242\nanother boot", nil},
		{"without a marker", "4242\n", []int{4242}},
		{"garbage", "not a number\nthis boot", nil},
	}
	for _, tc := range cases {
		terminated = nil
		if err := os.WriteFile(getPgidFile(), []byte(tc.content), 0644); err != nil {
			t.Fatal(err)
		}
		if err := cleanupPgidFile(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(terminated) != len(tc.want) || (len(tc.want) == 1 && terminated[0] != tc.want[0]) {
			t.Errorf("%s: terminated %v, want %v", tc.name, terminated, tc.want)
		}
		if _, err := os.Stat(getPgidFile()); !os.IsNotExist(err) {
			t.Errorf("%s: pgid file still there: %v", tc.name, err)
		}
	}

	terminated = nil
	if err := cleanupPgidFile(); err != nil || terminated != nil {
		t.Fatalf("no file: %v, terminated %v", err, terminated)
	}
}
