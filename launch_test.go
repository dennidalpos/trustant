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
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func initBareRepo(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir repo parent: %s", err)
	}
	cmd := exec.Command("git", "init", "--bare", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %s output=%s", err, string(output))
	}
}

func TestRestoreMissingWorkbenchCheckoutsClonesWithoutOverwritingExisting(t *testing.T) {
	origWorkspace := settings.WorkspaceDir
	origWorkbench := settings.WorkbenchDir
	t.Cleanup(func() {
		settings.WorkspaceDir = origWorkspace
		settings.WorkbenchDir = origWorkbench
	})

	root := t.TempDir()
	settings.WorkspaceDir = filepath.Join(root, "workspace-root")
	settings.WorkbenchDir = filepath.Join(root, "workbench")

	initBareRepo(t, filepath.Join(settings.WorkspaceDir, "workspace", "truk8s"))
	initBareRepo(t, filepath.Join(settings.WorkspaceDir, "workspace", "truold"))

	existing := filepath.Join(settings.WorkbenchDir, "truold")
	if err := os.MkdirAll(existing, 0755); err != nil {
		t.Fatalf("mkdir existing workbench: %s", err)
	}
	if err := os.WriteFile(filepath.Join(existing, "dirty.txt"), []byte("keep me\n"), 0644); err != nil {
		t.Fatalf("write dirty file: %s", err)
	}

	restoreMissingWorkbenchCheckouts()

	if _, err := os.Stat(filepath.Join(settings.WorkbenchDir, "truk8s", ".git")); err != nil {
		t.Fatalf("expected missing workbench to be cloned: %s", err)
	}
	data, err := os.ReadFile(filepath.Join(existing, "dirty.txt"))
	if err != nil {
		t.Fatalf("expected existing workbench to be preserved: %s", err)
	}
	if string(data) != "keep me\n" {
		t.Fatalf("existing workbench was overwritten, got %q", string(data))
	}
}

func TestWskPropsHasSession(t *testing.T) {
	cases := map[string]bool{
		"APIHOST=https://h\nAUTH=u:p\nNAMESPACE=u\n": true,
		"APIHOST=https://h\r\nAUTH=u:p\r\n":          true,
		"APIHOST=https://h\n":                        false,
		"APIHOST=https://h\nAUTH=\n":                 false,
		"":                                           false,
	}
	for in, want := range cases {
		if got := wskPropsHasSession([]byte(in)); got != want {
			t.Errorf("wskPropsHasSession(%q) = %v, want %v", in, got, want)
		}
	}
}
