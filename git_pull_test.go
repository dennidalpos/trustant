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
	"encoding/json"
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

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(output))
	}
	return strings.TrimSpace(string(output))
}

func testCommitFile(t *testing.T, repo, name, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "add", name)
	testGit(t, repo, "commit", "-m", message)
	return testGit(t, repo, "rev-parse", "HEAD")
}

func testRemoteRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	testGit(t, repo, "init", "-b", "main")
	testGit(t, repo, "config", "user.email", "test@example.com")
	testGit(t, repo, "config", "user.name", "Test User")
	testCommitFile(t, repo, "README.md", "initial\n", "initial")
	return repo
}

func testSetWorkspaceDirs(t *testing.T) (string, string) {
	t.Helper()
	origWorkspace := settings.WorkspaceDir
	origWorkbench := settings.WorkbenchDir
	workspace := t.TempDir()
	workbench := t.TempDir()
	settings.WorkspaceDir = workspace
	settings.WorkbenchDir = workbench
	t.Cleanup(func() {
		settings.WorkspaceDir = origWorkspace
		settings.WorkbenchDir = origWorkbench
	})
	if err := os.MkdirAll(filepath.Join(workspace, "workspace"), 0755); err != nil {
		t.Fatal(err)
	}
	return workspace, workbench
}

func testCloneBareWorkspace(t *testing.T, remote, workspace, name string) string {
	t.Helper()
	path := filepath.Join(workspace, "workspace", name)
	testGit(t, "", "clone", "--bare", remote, path)
	return path
}

func testGitPullRequest(t *testing.T, name string) (*httptest.ResponseRecorder, map[string]interface{}) {
	t.Helper()
	body := bytes.NewBufferString(`{"name":"` + name + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/git/pull", body)
	rec := httptest.NewRecorder()
	handleGitPull(rec, req)
	var payload map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON response: %s", rec.Body.String())
	}
	return rec, payload
}

func testGitDeployRequest(t *testing.T, name string) (*httptest.ResponseRecorder, map[string]interface{}) {
	t.Helper()
	body := bytes.NewBufferString(`{"name":"` + name + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/git/deploy", body)
	rec := httptest.NewRecorder()
	handleGitDeploy(rec, req)
	var payload map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON response: %s", rec.Body.String())
	}
	return rec, payload
}

func TestGitPullUpdatesBareWorkspaceFromRemote(t *testing.T) {
	workspace, _ := testSetWorkspaceDirs(t)
	remote := testRemoteRepo(t)
	app := "apppull"
	bare := testCloneBareWorkspace(t, remote, workspace, app)
	remoteHead := testCommitFile(t, remote, "README.md", "remote update\n", "remote update")

	rec, payload := testGitPullRequest(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	if payload["updated"] != true {
		t.Fatalf("expected updated=true, got %#v", payload)
	}
	if got := testGit(t, bare, "rev-parse", "refs/heads/main"); got != remoteHead {
		t.Fatalf("workspace main = %s, want %s", got, remoteHead)
	}
}

func TestGitPullPreservesNonMainDefaultBranch(t *testing.T) {
	workspace, _ := testSetWorkspaceDirs(t)
	remote := t.TempDir()
	testGit(t, remote, "init", "-b", "trunk")
	testGit(t, remote, "config", "user.email", "test@example.com")
	testGit(t, remote, "config", "user.name", "Test User")
	testCommitFile(t, remote, "README.md", "initial\n", "initial")
	app := "trunkapp"
	bare := testCloneBareWorkspace(t, remote, workspace, app)
	remoteHead := testCommitFile(t, remote, "README.md", "trunk update\n", "trunk update")

	rec, payload := testGitPullRequest(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	if got := testGit(t, bare, "symbolic-ref", "--short", "HEAD"); got != "trunk" {
		t.Fatalf("workspace default branch = %s, want trunk", got)
	}
	if got := testGit(t, bare, "rev-parse", "refs/heads/trunk"); got != remoteHead {
		t.Fatalf("workspace trunk = %s, want %s", got, remoteHead)
	}
}

func TestGitPullRejectsDirtyWorkbench(t *testing.T) {
	workspace, workbench := testSetWorkspaceDirs(t)
	remote := testRemoteRepo(t)
	app := "dirtyapp"
	bare := testCloneBareWorkspace(t, remote, workspace, app)
	workbenchPath := filepath.Join(workbench, app)
	testGit(t, "", "clone", bare, workbenchPath)
	if err := os.WriteFile(filepath.Join(workbenchPath, "local.txt"), []byte("dirty\n"), 0644); err != nil {
		t.Fatal(err)
	}
	testCommitFile(t, remote, "README.md", "remote update\n", "remote update")

	rec, payload := testGitPullRequest(t, app)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %#v", rec.Code, payload)
	}
	if !strings.Contains(payload["error"].(string), "unsaved changes") {
		t.Fatalf("unexpected error: %#v", payload)
	}
}

func TestGitPullCleansGeneratedWorkbenchFiles(t *testing.T) {
	workspace, workbench := testSetWorkspaceDirs(t)
	remote := testRemoteRepo(t)
	testCommitFile(t, remote, ".openserverless-contract.md", "tracked\n", "tracked generated file")
	// The contract stays tracked here on purpose: this is a repo created before
	// the managed .gitignore, where Git still reports the generated file as a
	// modification and pull must clean it rather than refuse.
	testCommitFile(t, remote, ".gitignore", managedGitignoreBlock(), "managed gitignore")
	app := "generatedapp"
	bare := testCloneBareWorkspace(t, remote, workspace, app)
	workbenchPath := filepath.Join(workbench, app)
	testGit(t, "", "clone", bare, workbenchPath)
	if err := os.WriteFile(filepath.Join(workbenchPath, ".openserverless-contract.md"), []byte("generated update\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workbenchPath, ".mcp.json"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workbenchPath, "AGENTS.md"), []byte(managedAppAgentsContent()), 0644); err != nil {
		t.Fatal(err)
	}

	rec, payload := testGitPullRequest(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	if status := testGit(t, workbenchPath, "status", "--porcelain"); status != "" {
		t.Fatalf("expected generated files to be cleaned, got status %q", status)
	}
}

func TestGitPullRejectsAgentsWithLocalNotes(t *testing.T) {
	workspace, workbench := testSetWorkspaceDirs(t)
	remote := testRemoteRepo(t)
	app := "agentsnotes"
	bare := testCloneBareWorkspace(t, remote, workspace, app)
	workbenchPath := filepath.Join(workbench, app)
	testGit(t, "", "clone", bare, workbenchPath)
	agents := managedAppAgentsContent() + "\n## App-local notes\n\nkeep this\n"
	if err := os.WriteFile(filepath.Join(workbenchPath, "AGENTS.md"), []byte(agents), 0644); err != nil {
		t.Fatal(err)
	}

	rec, payload := testGitPullRequest(t, app)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %#v", rec.Code, payload)
	}
	if !strings.Contains(payload["output"].(string), "AGENTS.md") {
		t.Fatalf("expected AGENTS.md in dirty output, got %#v", payload)
	}
}

func TestGitPullFastForwardsWorkbenchWithoutDeploy(t *testing.T) {
	workspace, workbench := testSetWorkspaceDirs(t)
	remote := testRemoteRepo(t)
	app := "ffpull"
	bare := testCloneBareWorkspace(t, remote, workspace, app)
	workbenchPath := filepath.Join(workbench, app)
	testGit(t, "", "clone", bare, workbenchPath)
	remoteHead := testCommitFile(t, remote, "README.md", "remote update\n", "remote update")

	binDir := t.TempDir()
	opsLog := filepath.Join(t.TempDir(), "ops.log")
	opsPath := filepath.Join(binDir, "ops")
	if err := os.WriteFile(opsPath, []byte("#!/bin/sh\nprintf '%s\n' \"$*\" >> \"$OPS_LOG\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPS_LOG", opsLog)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	rec, payload := testGitPullRequest(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	if payload["updated"] != true || payload["workbench_updated"] != true {
		t.Fatalf("expected workspace and workbench update, got %#v", payload)
	}
	if got := testGit(t, workbenchPath, "rev-parse", "HEAD"); got != remoteHead {
		t.Fatalf("workbench HEAD = %s, want %s", got, remoteHead)
	}
	if _, err := os.Stat(opsLog); err == nil {
		logData, readErr := os.ReadFile(opsLog)
		if readErr != nil {
			t.Fatal(readErr)
		}
		t.Fatalf("git pull must not run ops commands, got %q", string(logData))
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// testAccountExists begins a fake ops for which the account of every app exists, with
// its three ingresses.
const testAccountExists = "#!/bin/sh\n[ \"$2\" != kubectl ] || { echo \"whiskuser.openserverless.org/app ingress.networking.k8s.io/a ingress.networking.k8s.io/b ingress.networking.k8s.io/c\"; exit 0; }\n"

func TestGitDeployRefreshesOpsOnRequest(t *testing.T) {
	isolateSharedWorkspace(t)
	app := "deployapp"
	makeWorkbench(t, app)
	setDevelopmentSession(t, app)

	binDir := t.TempDir()
	opsLog := filepath.Join(t.TempDir(), "ops.log")
	opsPath := filepath.Join(binDir, "ops")
	if err := os.WriteFile(opsPath, []byte(testAccountExists+"printf '%s\n' \"$*\" >> \"$OPS_LOG\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPS_LOG", opsLog)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	rec, payload := testGitDeployRequest(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	logData, err := os.ReadFile(opsLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(logData)); got != "ide clean\nide deploy" {
		t.Fatalf("expected explicit clean/deploy sequence, got %q", got)
	}
}

// testAheadApp clones an app and saves commits local commits in its repository,
// which the remote never gets.
func testAheadApp(t *testing.T, app string, commits int) (remote, bare, workbenchPath string) {
	t.Helper()
	workspace, workbench := testSetWorkspaceDirs(t)
	remote = testRemoteRepo(t)
	bare = testCloneBareWorkspace(t, remote, workspace, app)
	workbenchPath = filepath.Join(workbench, app)
	testGit(t, "", "clone", bare, workbenchPath)
	testGit(t, workbenchPath, "config", "user.email", "test@example.com")
	testGit(t, workbenchPath, "config", "user.name", "Test User")
	for i := 0; i < commits; i++ {
		testCommitFile(t, workbenchPath, "local.txt", strings.Repeat("local\n", i+1), "local")
	}
	testGit(t, workbenchPath, "push", "origin", "main")
	return remote, bare, workbenchPath
}

func TestGitPullOnlyAheadChangesNothing(t *testing.T) {
	for commits, message := range map[int]string{
		1: "nothing to pull, 1 local commit not on the remote",
		2: "nothing to pull, 2 local commits not on the remote",
	} {
		_, bare, workbenchPath := testAheadApp(t, "aheadapp", commits)
		head := testGit(t, workbenchPath, "rev-parse", "HEAD")

		rec, payload := testGitPullRequest(t, "aheadapp")
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
		}
		if payload["message"] != message || payload["updated"] != false || payload["workbench_updated"] != false {
			t.Fatalf("unexpected answer: %#v", payload)
		}
		if got := testGit(t, bare, "rev-parse", "refs/heads/main"); got != head {
			t.Fatalf("workspace main = %s, want %s", got, head)
		}
		if got := testGit(t, workbenchPath, "rev-parse", "HEAD"); got != head {
			t.Fatalf("workbench HEAD = %s, want %s", got, head)
		}
	}
}

func TestGitPullOnlyAheadUpdatesWorkbench(t *testing.T) {
	_, bare, workbenchPath := testAheadApp(t, "aheadbehind", 1)
	head := testGit(t, workbenchPath, "rev-parse", "HEAD")
	testGit(t, workbenchPath, "reset", "--hard", "HEAD~1")

	rec, payload := testGitPullRequest(t, "aheadbehind")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	want := "workbench updated from the local repository; nothing to pull, 1 local commit not on the remote"
	if payload["message"] != want || payload["updated"] != false || payload["workbench_updated"] != true {
		t.Fatalf("unexpected answer: %#v", payload)
	}
	for _, dir := range []string{bare, workbenchPath} {
		if got := testGit(t, dir, "rev-parse", "HEAD"); got != head {
			t.Fatalf("HEAD of %s = %s, want %s", dir, got, head)
		}
	}
}

func TestGitPullRejectsDivergedHistory(t *testing.T) {
	remote, bare, workbenchPath := testAheadApp(t, "diverged", 1)
	head := testGit(t, workbenchPath, "rev-parse", "HEAD")
	testCommitFile(t, remote, "README.md", "remote update\n", "remote update")

	rec, payload := testGitPullRequest(t, "diverged")
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %#v", rec.Code, payload)
	}
	if payload["error"] != "remote history diverged from the local workspace; pull requires fast-forward" {
		t.Fatalf("unexpected error: %#v", payload)
	}
	if got := testGit(t, bare, "rev-parse", "refs/heads/main"); got != head {
		t.Fatalf("workspace main = %s, want %s", got, head)
	}
}

// testDeployApp is an app open for development whose `ops ide deploy` runs the
// shell commands in deploy, with the given files committed.
func testDeployApp(t *testing.T, app, deploy string, files ...string) (remote, workbenchPath string) {
	t.Helper()
	isolateSharedWorkspace(t)
	setDevelopmentSession(t, app)
	remote = testRemoteRepo(t)
	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(remote, file)), 0755); err != nil {
			t.Fatal(err)
		}
		testCommitFile(t, remote, file, "committed\n", file)
	}
	bare := testCloneBareWorkspace(t, remote, settings.WorkspaceDir, app)
	workbenchPath = filepath.Join(settings.WorkbenchDir, app)
	testGit(t, "", "clone", bare, workbenchPath)

	binDir := t.TempDir()
	script := testAccountExists + "if [ \"$*\" = \"ide deploy\" ]; then\n" + deploy + "\nfi\n"
	if err := os.WriteFile(filepath.Join(binDir, "ops"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return remote, workbenchPath
}

func testAppend(t *testing.T, path, text string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, text...), 0644); err != nil {
		t.Fatal(err)
	}
}

func testContent(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGitDeployRestoresRewrittenLockfiles(t *testing.T) {
	remote, workbenchPath := testDeployApp(t, "lockapp",
		"echo deployed >> bun.lockb\necho deployed >> packages/p/a/bun.lock",
		"package.json", "bun.lockb", "packages/p/a/package.json", "packages/p/a/bun.lock")

	rec, payload := testGitDeployRequest(t, "lockapp")
	if rec.Code != http.StatusOK || payload["message"] != "deployment completed" {
		t.Fatalf("unexpected answer %d: %#v", rec.Code, payload)
	}
	if status := testGit(t, workbenchPath, "status", "--porcelain"); status != "" {
		t.Fatalf("the deploy left the workbench dirty: %q", status)
	}
	testCommitFile(t, remote, "README.md", "remote update\n", "remote update")
	rec, payload = testGitPullRequest(t, "lockapp")
	if rec.Code != http.StatusOK || payload["workbench_updated"] != true {
		t.Fatalf("pull after deploy %d: %#v", rec.Code, payload)
	}
}

func TestGitDeployKeepsUserLockfileChanges(t *testing.T) {
	// modified, staged, untracked and ignored lock files, and one whose
	// package.json changed: each keeps what the user and the deploy wrote.
	lockfiles := []string{"bun.lockb", "bun.lock", "package-lock.json", "packages/p/a/bun.lock", "packages/p/b/bun.lock"}
	_, workbenchPath := testDeployApp(t, "userlock",
		"for f in "+strings.Join(lockfiles, " ")+"; do echo deployed >> $f; done",
		"bun.lockb", "bun.lock", "packages/p/a/package.json", "packages/p/a/bun.lock", "packages/p/b/package.json")
	testAppend(t, filepath.Join(workbenchPath, "bun.lockb"), "user\n")
	testAppend(t, filepath.Join(workbenchPath, "bun.lock"), "user\n")
	testGit(t, workbenchPath, "add", "bun.lock")
	testAppend(t, filepath.Join(workbenchPath, "package-lock.json"), "user\n")
	testAppend(t, filepath.Join(workbenchPath, "packages/p/a/package.json"), "user\n")
	testAppend(t, filepath.Join(workbenchPath, ".git/info/exclude"), "/packages/p/b/bun.lock\n")
	testAppend(t, filepath.Join(workbenchPath, "packages/p/b/bun.lock"), "user\n")

	rec, payload := testGitDeployRequest(t, "userlock")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %#v", rec.Code, payload)
	}
	for file, want := range map[string]string{
		"bun.lockb":             "committed\nuser\ndeployed\n",
		"bun.lock":              "committed\nuser\ndeployed\n",
		"package-lock.json":     "user\ndeployed\n",
		"packages/p/a/bun.lock": "committed\ndeployed\n",
		"packages/p/b/bun.lock": "user\ndeployed\n",
	} {
		if got := testContent(t, filepath.Join(workbenchPath, file)); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
}

func TestGitDeployRestoresLockfileAfterFailure(t *testing.T) {
	_, workbenchPath := testDeployApp(t, "faillock", "echo deployed >> bun.lockb\nexit 1", "bun.lockb")

	rec, payload := testGitDeployRequest(t, "faillock")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %#v", rec.Code, payload)
	}
	if status := testGit(t, workbenchPath, "status", "--porcelain"); status != "" {
		t.Fatalf("the failed deploy left the workbench dirty: %q", status)
	}
}

func TestGitDeployReportsLockfileNotRestored(t *testing.T) {
	testDeployApp(t, "stucklock", "echo deployed >> bun.lockb\ntouch .git/index.lock", "bun.lockb")

	rec, payload := testGitDeployRequest(t, "stucklock")
	message, _ := payload["message"].(string)
	if rec.Code != http.StatusOK || !strings.Contains(message, "bun.lockb, which could not be restored") {
		t.Fatalf("unexpected answer %d: %#v", rec.Code, payload)
	}
}

func TestGitPullUIOffersOptionalDeploy(t *testing.T) {
	page := readWebPage(t, "web/applist.html")
	for _, expected := range []string{
		"Git pull completed. Do you want to deploy too?",
		"fetch('/api/git/deploy'",
		"data.workbench_updated",
	} {
		if !strings.Contains(page, expected) {
			t.Fatalf("Git Pull UI is missing %q", expected)
		}
	}
}

// A remote that accepts the connection and never answers must not hold the
// request, and the lifecycle lock a publish takes, for ever.
func TestGitNetworkCommandIsBounded(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte("#!/bin/sh\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	original := gitNetworkTimeout
	gitNetworkTimeout = 100 * time.Millisecond
	t.Cleanup(func() { gitNetworkTimeout = original })

	started := time.Now()
	var output bytes.Buffer
	if err := runGitCommand(t.TempDir(), &output, "fetch"); err == nil {
		t.Error("a stalled fetch succeeded")
	}
	if _, err := cloneBare("https://example.test/a/b", filepath.Join(t.TempDir(), "b")); err == nil {
		t.Error("a stalled clone succeeded")
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Fatalf("stalled commands took %s", elapsed)
	}
	environment := environmentMap(gitCommand("", "fetch").Env)
	if environment["GIT_HTTP_LOW_SPEED_TIME"] == "" || !strings.Contains(environment["GIT_SSH_COMMAND"], "ServerAliveInterval") {
		t.Fatal("git commands do not detect a stalled transfer")
	}
}

// A pull waits for the runtime lifecycle lock: run while a Save holds it, its
// fast-forward could overwrite the commit being saved.
func TestGitPullWaitsForLifecycleLock(t *testing.T) {
	workspace, _ := testSetWorkspaceDirs(t)
	remote := testRemoteRepo(t)
	app := "lockpull"
	testCloneBareWorkspace(t, remote, workspace, app)
	testCommitFile(t, remote, "README.md", "remote update\n", "remote update")

	unlock := lockRuntimeLifecycle("test holder")
	done := make(chan int, 1)
	go func() {
		rec, _ := testGitPullRequest(t, app)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		unlock()
		t.Fatalf("pull finished (%d) while the lifecycle lock was held", code)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("pull status = %d, want 200", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("pull did not finish after the lock was released")
	}
}

// environmentMap indexes NAME=value entries by name.
func environmentMap(environment []string) map[string]string {
	result := map[string]string{}
	for _, entry := range environment {
		if index := strings.IndexByte(entry, '='); index >= 0 {
			result[entry[:index]] = entry[index+1:]
		}
	}
	return result
}
