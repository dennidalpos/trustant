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

// loadEnvFixture moves to a new folder with content as its .env and loads it. The
// process environment and the settings return to what they were after the test.
func loadEnvFixture(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(content, "\n") {
		if key, _, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			t.Setenv(key, "")
		}
	}
	t.Setenv("OPS_SKILLS", "")
	workspace, workbench, ollama := settings.WorkspaceDir, settings.WorkbenchDir, settings.OllamaEndpoint
	register, base, skills := settings.AIPRegisterURL, settings.AIPBaseURL, settings.OpsSkills
	status, license, regolo := settings.StatusURL, settings.EnableLicense, settings.EnableRegolo
	t.Cleanup(func() {
		settings.WorkspaceDir, settings.WorkbenchDir, settings.OllamaEndpoint = workspace, workbench, ollama
		settings.AIPRegisterURL, settings.AIPBaseURL, settings.OpsSkills = register, base, skills
		settings.StatusURL, settings.EnableLicense, settings.EnableRegolo = status, license, regolo
	})
	t.Chdir(dir)
	if err := loadEnv(); err != nil {
		t.Fatal(err)
	}
}

// The scripts source the same .env, so the server must drop the quotes that bash
// drops, and single quotes must stop the expansion.
func TestLoadEnvReadsQuotesLikeBash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	const required = "OLLAMA_ENDPOINT=http://localhost:11434\nAIP_REGISTER_URL=http://register\nAIP_BASE_URL=http://base\n"
	t.Setenv("QUOTE_ROOT", "/srv/dev")
	t.Setenv("QUOTE_QUOTED", `"kept"`)
	cases := []struct {
		name, value, want string
		// bash cannot read the line, or reads it in another way on purpose.
		notBash bool
	}{
		{name: "no quotes", value: `$QUOTE_ROOT/a`, want: "/srv/dev/a"},
		{name: "double quotes", value: `"$QUOTE_ROOT/my apps"`, want: "/srv/dev/my apps"},
		{name: "single quotes", value: `'$QUOTE_ROOT/my apps'`, want: "$QUOTE_ROOT/my apps"},
		{name: "empty double quotes", value: `""`, want: ""},
		{name: "empty single quotes", value: `''`, want: ""},
		{name: "single quote in double quotes", value: `"it's $QUOTE_ROOT"`, want: "it's /srv/dev"},
		{name: "double quotes in single quotes", value: `'say "hi"'`, want: `say "hi"`},
		{name: "only one pair", value: `"'a'"`, want: "'a'"},
		{name: "spaces around", value: `"a"  `, want: "a"},
		{name: "quotes from a variable", value: `$QUOTE_QUOTED`, want: `"kept"`},
		{name: "quote inside", value: `a"b`, want: `a"b`, notBash: true},
		{name: "different quotes", value: `"a'`, want: `"a'`, notBash: true},
		{name: "lone quote", value: `"`, want: `"`, notBash: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadEnvFixture(t, "WORKSPACE_DIR=/w\nWORKBENCH_DIR=/b\n"+required+"QUOTE_VALUE="+tc.value+"\n")
			if got := os.Getenv("QUOTE_VALUE"); got != tc.want {
				t.Errorf("the server reads %s as %q, want %q", tc.value, got, tc.want)
			}
			if tc.notBash {
				return
			}
			out, err := exec.Command("bash", "-c", `. ./.env; printf %s "$QUOTE_VALUE"`).Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("bash reads %s as %q, want %q", tc.value, out, tc.want)
			}
		})
	}
	t.Run("folders", func(t *testing.T) {
		loadEnvFixture(t, "WORKSPACE_DIR=\"$QUOTE_ROOT/workspace\"\nWORKBENCH_DIR='/srv/bench'\n"+required)
		if settings.WorkspaceDir != "/srv/dev/workspace" || settings.WorkbenchDir != "/srv/bench" {
			t.Errorf("folders are %q and %q", settings.WorkspaceDir, settings.WorkbenchDir)
		}
	})
}

// bash drops a comment after a value, so the server must drop it too.
func TestLoadEnvDropsCommentsLikeBash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	const required = "OLLAMA_ENDPOINT=http://localhost:11434\nAIP_REGISTER_URL=http://register\nAIP_BASE_URL=http://base\n"
	t.Setenv("QUOTE_ROOT", "/srv/dev")
	cases := []struct {
		name, value, want string
		// bash reads the line in another way on purpose (see spec/0-preflight.md).
		notBash bool
	}{
		{name: "comment", value: `a # note`, want: "a"},
		{name: "tab before the comment", value: "a\t# note", want: "a"},
		{name: "empty comment", value: `a #`, want: "a"},
		{name: "hash in a word", value: `a#b`, want: "a#b"},
		{name: "hash first", value: `#b`, want: "#b"},
		{name: "only a comment", value: ` # note`, want: ""},
		{name: "hash in double quotes", value: `"a # b"`, want: "a # b"},
		{name: "hash in single quotes", value: `'a # b'`, want: "a # b"},
		{name: "after double quotes", value: `"a b" # note`, want: "a b"},
		{name: "after single quotes", value: `'$QUOTE_ROOT' # it's "here"`, want: "$QUOTE_ROOT"},
		{name: "after a variable", value: `$QUOTE_ROOT # $QUOTE_ROOT`, want: "/srv/dev"},
		{name: "quotes in a word", value: `a" # "b`, want: `a" # "b`, notBash: true},
		{name: "escaped quote", value: `a\"b # note`, want: `a\"b`, notBash: true},
		{name: "escaped quote in quotes", value: `"a\" # b" # note`, want: `a\" # b`, notBash: true},
		{name: "escaped space", value: `a\ #b`, want: `a\ #b`, notBash: true},
		{name: "backslash in single quotes", value: `'a\' # note`, want: `a\`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadEnvFixture(t, "WORKSPACE_DIR=/w\nWORKBENCH_DIR=/b\n"+required+"QUOTE_VALUE="+tc.value+"\n")
			if got := os.Getenv("QUOTE_VALUE"); got != tc.want {
				t.Errorf("the server reads %s as %q, want %q", tc.value, got, tc.want)
			}
			if tc.notBash {
				return
			}
			out, err := exec.Command("bash", "-c", `. ./.env; printf %s "$QUOTE_VALUE"`).Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("bash reads %s as %q, want %q", tc.value, out, tc.want)
			}
		})
	}
}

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
