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
	"path/filepath"
	"testing"
)

func TestCodexReadsTheWholeInstructions(t *testing.T) {
	const budget = "project_doc_max_bytes = 262144\n"
	for _, tc := range []struct{ name, before, after string }{
		{"no file", "", budget},
		{"tables", "model = \"x\"\n[mcp_servers.a]\ncommand = \"a\"\n", budget + "model = \"x\"\n[mcp_servers.a]\ncommand = \"a\"\n"},
		{"only a comment", "# project_doc_max_bytes = 1\n", budget + "# project_doc_max_bytes = 1\n"},
		{"set by the user", "model = \"x\"\nproject_doc_max_bytes = 1000\n", "model = \"x\"\nproject_doc_max_bytes = 1000\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "codex")
			path := filepath.Join(home, "config.toml")
			t.Setenv("CODEX_HOME", home)
			if tc.before != "" {
				if err := os.MkdirAll(home, 0700); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, path, tc.before)
			}
			for range 2 { // a second start changes nothing
				ensureCodexReadsInstructions()
				if data, err := os.ReadFile(path); err != nil || string(data) != tc.after {
					t.Fatalf("config.toml = %q, %v; want %q", data, err, tc.after)
				}
			}
		})
	}
}

func TestCodexDefaultHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	ensureCodexReadsInstructions()
	info, err := os.Stat(filepath.Join(home, ".codex", "config.toml"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("~/.codex/config.toml: %v, %v", info, err)
	}
}
