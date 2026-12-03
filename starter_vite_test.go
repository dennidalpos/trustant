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
	"strings"
	"testing"
)

func TestLoopbackViteConfig(t *testing.T) {
	want := `    host: process.env.TRUSTANT_VITE_HOST || "127.0.0.1",`
	for _, in := range []string{`    host: "0.0.0.0",`, `    host: '0.0.0.0',`, `    host: true,`} {
		if got := loopbackViteConfig("server: {\n" + in + "\n}"); got != "server: {\n"+want+"\n}" {
			t.Errorf("%s -> %q", in, got)
		}
	}
	for _, in := range []string{`    host: "127.0.0.1",`, `    allowedHosts: true`, `    // host: "0.0.0.0",`} {
		if got := loopbackViteConfig(in); got != in {
			t.Errorf("%s changed to %q", in, got)
		}
	}
}

func TestIsStarterRepo(t *testing.T) {
	if !isStarterRepo("trustable-ai/trureact") || !isStarterRepo("Trustable-AI/truchat") {
		t.Error("starter not recognised")
	}
	if isStarterRepo("someone/trureact") || isStarterRepo("trustable-ai-fork/trureact") {
		t.Error("foreign repository treated as a starter")
	}
}

func TestBindStarterViteToLoopback(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	src, bare := filepath.Join(root, "src"), filepath.Join(root, "bare")
	run := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return string(out)
	}
	run(root, "init", "-q", "-b", "main", src)
	if err := os.WriteFile(filepath.Join(src, "vite.config.ts"), []byte("server: {\n  host: \"0.0.0.0\",\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run(src, "add", "-A")
	run(src, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-q", "-m", "init")
	run(root, "clone", "-q", "--bare", src, bare)

	for i := 0; i < 2; i++ {
		if err := bindStarterViteToLoopback(bare, "starterapp"); err != nil {
			t.Fatal(err)
		}
	}
	if got := run(bare, "show", "main:vite.config.ts"); !strings.Contains(got, `process.env.TRUSTANT_VITE_HOST || "127.0.0.1"`) {
		t.Errorf("vite.config.ts not rewritten: %s", got)
	}
	if got := strings.TrimSpace(run(bare, "rev-list", "--count", "main")); got != "2" {
		t.Errorf("commits = %s, want 2", got)
	}
}
