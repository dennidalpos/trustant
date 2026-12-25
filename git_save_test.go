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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/settings"
)

func TestAppSwitchSave(t *testing.T) {
	isolateSharedWorkspace(t)
	const current = "sourceapp"
	const next = "targetapp"
	bare := filepath.Join(settings.WorkspaceDir, "workspace", current)
	workbench := filepath.Join(settings.WorkbenchDir, current)
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(bare), 0755); err != nil {
		t.Fatal(err)
	}
	git(settings.WorkspaceDir, "init", "--bare", "--initial-branch=main", bare)
	git(settings.WorkbenchDir, "clone", bare, workbench)
	git(workbench, "config", "user.name", "Trustant Test")
	git(workbench, "config", "user.email", "trustant@example.test")
	readme := filepath.Join(workbench, "README.md")
	write(readme, "initial\n")
	git(workbench, "add", "README.md")
	git(workbench, "commit", "-m", "initial")
	git(workbench, "push", "origin", "HEAD")
	write(getCurrentFile(), current)
	// A PID above Linux's pid_max keeps launch teardown away from real processes.
	write(getPgidFile(), "2147483647")
	if err := os.Mkdir(filepath.Join(filepath.Dir(bare), next), 0755); err != nil {
		t.Fatal(err)
	}
	launch := func() string {
		rec := httptest.NewRecorder()
		handleLaunch(rec, httptest.NewRequest(http.MethodGet, "/api/launch/"+next, nil))
		return rec.Body.String()
	}
	save := func() {
		t.Helper()
		unlock := lockRuntimeLifecycle("test switch")
		defer unlock()
		release, err := saveBeforeAppSwitch(next)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}

	initial := git(bare, "rev-parse", "HEAD")
	save()
	if head := git(bare, "rev-parse", "HEAD"); head != initial {
		t.Fatalf("clean switch changed bare HEAD: %s", head)
	}
	write(readme, "saved\n")
	write(filepath.Join(workbench, ".mcp.json"), "{}")
	origWait := workbenchSwitchWait
	workbenchSwitchWait = 50 * time.Millisecond
	defer func() { workbenchSwitchWait = origWait }()
	workbenchActivityMu.RLock()
	busy := launch()
	workbenchActivityMu.RUnlock()
	if !strings.Contains(busy, "finish the assistant turn") || git(bare, "rev-parse", "HEAD") != initial {
		t.Fatalf("busy workbench should block launch before saving: %s", busy)
	}
	write(filepath.Join(bare, "refs", "heads", "main.lock"), "")
	if response := launch(); !strings.Contains(response, "could not save sourceapp before switching apps") {
		t.Fatalf("launch must fail when Git cannot persist the commit: %s", response)
	}
	if name, err := readCurrentApp(); err != nil || name != current {
		t.Fatalf("failed save changed the active app: %q, %v", name, err)
	}

	// A tab left open for the target app cannot stop the currently active app.
	rec := httptest.NewRecorder()
	handleLaunch(rec, httptest.NewRequest(http.MethodDelete, "/api/launch?name="+next, nil))
	if name, err := readCurrentApp(); rec.Code != http.StatusNoContent || err != nil || name != current {
		t.Fatalf("stale tab stopped the current app: HTTP %d, current %q, %v", rec.Code, name, err)
	}
	stalePath := makeWorkbench(t, next)
	req := httptest.NewRequest(http.MethodPost, "/api/git/save", strings.NewReader(`{"name":"targetapp"}`))
	rec = httptest.NewRecorder()
	handleGitSave(rec, req)
	if !strings.Contains(rec.Body.String(), "app is no longer active") {
		t.Fatalf("stale tab could commit and deploy: %s", rec.Body.String())
	}
	if err := os.Remove(stalePath); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(bare, "refs", "heads", "main.lock")); err != nil {
		t.Fatal(err)
	}
	// The dummy target fails at clone, after the outgoing app has been saved.
	if response := launch(); !strings.Contains(response, "Failed to clone") {
		t.Fatalf("retry should save and proceed to the target launch: %s", response)
	}
	if got := git(bare, "show", "HEAD:README.md"); got != "saved" {
		t.Fatalf("bare repo did not contain the saved changes: %q", got)
	}
	if got := git(bare, "ls-tree", "--name-only", "HEAD"); got != "README.md" {
		t.Fatalf("unexpected files in bare repo: %q", got)
	}
}

func TestGitSaveGeneratedPathspecsExcludeRuntimeConfig(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.name", "Trustant Test"},
		{"config", "user.email", "trustant@example.test"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %s: %s", strings.Join(args, " "), err, output)
		}
	}
	// The managed block is what keeps generated files out of a save; the legacy
	// opencode.* names stay ignored for repos that predate it.
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("opencode.json\nopencode.md\n"), 0644); err != nil {
		t.Fatalf("write .gitignore: %s", err)
	}
	if _, err := ensureManagedGitignore(dir); err != nil {
		t.Fatalf("ensureManagedGitignore: %s", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0644); err != nil {
		t.Fatalf("write README: %s", err)
	}
	for _, args := range [][]string{{"add", ".gitignore", "README.md"}, {"commit", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %s: %s", strings.Join(args, " "), err, output)
		}
	}

	files := map[string]string{
		"src.ts":                      "export const ready = true\n",
		"AGENTS.md":                   managedAppAgentsContent(),
		".mcp.json":                   `{"mcpServers":{"redis":{"env":{"REDIS_PWD":"secret"}}}}`,
		".openserverless-contract.md": "generated contract\n",
		"opencode.md":                 "generated guidance\n",
		"opencode.json":               `{"provider":{"options":{"apiKey":"secret"}}}`,
		"tsconfig.app.tsbuildinfo":    "compiler state\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %s", name, err)
		}
	}

	// Reproduce the index left behind by the old failing Commit implementation:
	// one ignored generated file and a compiler artifact were already staged.
	prestage := exec.Command("git", "add", "--force", "opencode.json", "tsconfig.app.tsbuildinfo")
	prestage.Dir = dir
	if output, err := prestage.CombinedOutput(); err != nil {
		t.Fatalf("prestage generated files: %s: %s", err, output)
	}

	dryRun := exec.Command("git", gitSaveDryRunAddArgs(dir)...)
	dryRun.Dir = dir
	if output, err := dryRun.CombinedOutput(); err != nil {
		t.Fatalf("git add dry-run: %s: %s", err, output)
	}

	add := exec.Command("git", gitSaveAddArgs(dir)...)
	add.Dir = dir
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %s: %s", err, output)
	}
	resetGenerated := exec.Command("git", gitSaveResetGeneratedArgs(dir)...)
	resetGenerated.Dir = dir
	if output, err := resetGenerated.CombinedOutput(); err != nil {
		t.Fatalf("git reset generated files: %s: %s", err, output)
	}

	status := exec.Command("git", "diff", "--cached", "--name-only")
	status.Dir = dir
	output, err := status.Output()
	if err != nil {
		t.Fatalf("git diff --cached: %s", err)
	}
	if got := strings.TrimSpace(string(output)); got != "src.ts" {
		t.Fatalf("unexpected staged files: %q", got)
	}
	for _, name := range []string{".mcp.json", ".openserverless-contract.md", "opencode.md", "opencode.json", "AGENTS.md", "tsconfig.app.tsbuildinfo"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("generated working file %s should remain: %s", name, err)
		}
	}
}

// Issue #231: the Commit comment becomes the commit message shown on GitHub.
func TestGitSaveCommitMessage(t *testing.T) {
	cases := map[string]string{
		"":                       "save from trustant",
		"   \n\t ":               "save from trustant",
		"  Add login page  ":     "Add login page",
		"Title\r\n\r\nBody line": "Title\n\nBody line",
		"-starts with dash":      "-starts with dash",
	}
	for in, want := range cases {
		if got := gitSaveCommitMessage(in); got != want {
			t.Fatalf("gitSaveCommitMessage(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("é", gitSaveMaxMessage+50)
	if got := []rune(gitSaveCommitMessage(long)); len(got) != gitSaveMaxMessage {
		t.Fatalf("long message not capped: %d runes", len(got))
	}
}
