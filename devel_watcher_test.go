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

// Process groups and PTYs exist only on Unix, where Trustant runs.
// Process groups exist only on Unix, where Trustant runs.

//go:build !windows

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/settings"
)

// startFakeEditRuntime opens app in Edit: a TruACP group leader and the watcher
// started by the fake `ops ide devel`. The watcher serves the preview port and
// keeps recording the session a deploy of its own would use.
func startFakeEditRuntime(t *testing.T, app string) (port, pgid int, sessions string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is required for the TruACP and watcher fixtures")
	}
	root := t.TempDir()
	watcher := filepath.Join(root, "ide", "deploy", "index.js")
	if err := os.MkdirAll(filepath.Dir(watcher), 0755); err != nil {
		t.Fatal(err)
	}
	// As in the real one, the preview is a child that outlives the watcher. Both
	// record the session: the child also stands for a deploy in progress.
	writeTestFile(t, watcher, `
const fs = require("node:fs");
const { spawn } = require("node:child_process");
const record = () => {
    let session = "none";
    try { session = fs.readFileSync(process.env.HOME + "/.ops/config.json", "utf8"); } catch {}
    fs.appendFileSync(process.env.TEST_SESSIONS, session + "\n");
};
if (process.argv[2] === "vite") {
    if (process.env.TEST_IGNORE_SIGTERM) process.on("SIGTERM", () => {});
    require("node:http").createServer((_, res) => res.end("preview"))
        .listen(Number(process.env.TEST_PORT), "127.0.0.1");
} else {
    fs.mkdirSync(process.env.HOME + "/.ops/tmp", { recursive: true });
    fs.writeFileSync(process.env.HOME + "/.ops/tmp/deploy.pid", String(process.pid));
    spawn(process.execPath, [__filename, "vite"], { stdio: "inherit" });
}
setInterval(record, 10);
`)
	leaderScript := filepath.Join(root, "truacp.cjs")
	writeTestFile(t, leaderScript, "setInterval(() => {}, 1000);\n")

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	originalPort := develPreviewPort
	develPreviewPort = port
	t.Cleanup(func() { develPreviewPort = originalPort })
	sessions = filepath.Join(root, "sessions.log")
	t.Setenv("TEST_NODE", node)
	t.Setenv("TEST_WATCHER", watcher)
	t.Setenv("TEST_PORT", strconv.Itoa(port))
	t.Setenv("TEST_SESSIONS", sessions)

	path, err := canonicalWorkbenchPath(app)
	if err != nil {
		t.Fatal(err)
	}
	leader := exec.Command(node, leaderScript)
	leader.Dir = path
	leader.SysProcAttr = proc.GroupAttr()
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	pgid = leader.Process.Pid
	t.Cleanup(func() {
		_ = proc.Kill(-pgid, syscall.SIGKILL)
		_ = leader.Wait()
	})
	if err := writePgid(pgid); err != nil {
		t.Fatal(err)
	}
	if err := writeCurrentApp(app); err != nil {
		t.Fatal(err)
	}
	if err := restartDevelWatcher(app, path, pgid, true); err != nil {
		t.Fatal(err)
	}
	if err := waitForPort(port, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	return port, pgid, sessions
}

// A file saved during a publish must not be deployed to production by the
// watcher of the app open in Edit, whichever app is being published.
func TestPublishPausesTheWatcherOfTheAppInEdit(t *testing.T) {
	originalLicense := settings.EnableLicense
	settings.EnableLicense = false
	t.Cleanup(func() { settings.EnableLicense = originalLicense })
	const restarted = "login editapp@http://dev.example.test\nstart ide devel"
	const deployed = "prod@https://prod.example.test ide deploy --mode=production\n"
	for _, test := range []struct {
		name, failLogin string
		editDuring      bool
		wantLog         string
		wantResult      string
	}{
		{name: "success", wantLog: deployed + restarted + " --fast\n", wantResult: `"message":"Published successfully"`},
		{name: "edited meanwhile", editDuring: true, wantLog: deployed + restarted + "\n", wantResult: `"message":"Published successfully"`},
		{name: "production login fails", failLogin: "prod", wantLog: restarted + " --fast\n", wantResult: "Login failed"},
		{name: "development login fails", failLogin: "editapp", wantLog: deployed, wantResult: "The preview of editapp did not restart"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog := installFakeOpsSession(t)
			makeWorkbench(t, "demoapp")
			editPath := makeWorkbench(t, "editapp")
			action := filepath.Join(editPath, "packages", "api", "hello.py")
			if err := os.MkdirAll(filepath.Dir(action), 0755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, action, "old\n")
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(action, old, old); err != nil {
				t.Fatal(err)
			}
			setDevelopmentSession(t, "editapp")
			if test.name == "success" {
				t.Setenv("TEST_IGNORE_SIGTERM", "1")
			}
			port, pgid, sessions := startFakeEditRuntime(t, "editapp")
			fakeWatcherPid(t, "")
			t.Setenv("FAIL_LOGIN_USER", test.failLogin)
			// Long enough for a watcher left running to notice the session.
			hook := "sleep 0.3"
			if test.editDuring {
				hook += "; touch '" + action + "'"
			}
			t.Setenv("DEPLOY_HOOK", hook)
			if err := os.Remove(opsLog); err != nil {
				t.Fatal(err)
			}

			rec := httptest.NewRecorder()
			handlePublishRemote(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
				`{"name":"demoapp","apihost":"https://prod.example.test","user":"prod","password":"fixture-password"}`)))

			if !strings.Contains(rec.Body.String(), test.wantResult) {
				t.Errorf("result = %s, want %s", rec.Body, test.wantResult)
			}
			log := strings.TrimPrefix(readOpsLog(t, opsLog), "login prod@https://prod.example.test\n")
			if log != test.wantLog {
				t.Errorf("ops commands:\n%swant:\n%s", log, test.wantLog)
			}
			if seen, err := os.ReadFile(sessions); err != nil || !strings.Contains(string(seen), "editapp") || strings.Contains(string(seen), "prod.example.test") {
				t.Errorf("the watcher ran with the production session (read error %v)", err)
			}
			if group, err := proc.Getpgid(pgid); err != nil || group != pgid {
				t.Error("the publish stopped TruACP")
			}
			if up := isPortListening(port); up != (test.failLogin != "editapp") {
				t.Errorf("preview running = %t", up)
			}
		})
	}
}

// fakeWatcherPid waits for the fixture watcher to record itself. A restart does
// not always remove the file, and on a busy machine the new watcher is late:
// previous is the pid it must replace, or "".
func fakeWatcherPid(t *testing.T, previous string) string {
	t.Helper()
	pid := ""
	path := filepath.Join(os.Getenv("HOME"), ".ops", "tmp", "deploy.pid")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			if pid = string(data); pid != previous {
				break
			}
		}
	}
	return pid
}

// Every `ops ide` command terminates the watcher, and a login as another app
// turns its deploys to that app. Neither may outlast the operation.
func TestOperationsKeepTheWatcherOfTheAppInEdit(t *testing.T) {
	const (
		dev     = "@http://dev.example.test"
		fast    = "start ide devel --fast\n"
		full    = "start ide devel\n"
		own     = "editapp" + dev + " ide "
		other   = "login demoapp" + dev + "\n"
		demo    = "demoapp" + dev + " ide "
		backTo  = "login editapp" + dev + "\n"
		editing = `{"name":"editapp","cmd":"checkout ."}`
		card    = `{"name":"demoapp"}`
	)
	shareTree := func(app string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { handleSharedTree(w, app) }
	}
	for _, test := range []struct {
		name       string
		handler    http.HandlerFunc
		body       string
		editDuring bool
		clockBack  bool // the clock steps back before that edit
		wantLog    string
		stays      bool // the watcher is not restarted
		down       bool // the watcher stays stopped
	}{
		{name: "commit", handler: handleGitSave, body: editing, wantLog: own + "clean\n" + own + "deploy\n" + fast},
		{name: "commit, edited meanwhile", handler: handleGitSave, body: editing, editDuring: true, wantLog: own + "clean\n" + own + "deploy\n" + full},
		{name: "commit, edited after the clock stepped back", handler: handleGitSave, body: editing, editDuring: true, clockBack: true, wantLog: own + "clean\n" + own + "deploy\n" + full},
		{name: "revert", handler: handleGit, body: editing, wantLog: own + "clean\n" + own + "deploy\n" + fast},
		{name: "own git deploy", handler: handleGitDeploy, body: editing, wantLog: own + "clean\n" + own + "deploy\n" + fast},
		{name: "own undeploy", handler: handleUndeploy, body: editing, editDuring: true, wantLog: own + "undeploy\n" + fast},
		{name: "own clean", handler: handleClean, body: editing, wantLog: own + "clean\n", down: true},
		{name: "own share", handler: shareTree("editapp"), wantLog: backTo, stays: true},
		{name: "git deploy", handler: handleGitDeploy, body: card, wantLog: other + demo + "clean\n" + demo + "deploy\n" + backTo + fast},
		{name: "undeploy, edited meanwhile", handler: handleUndeploy, body: card, editDuring: true, wantLog: other + demo + "undeploy\n" + backTo + full},
		{name: "clean", handler: handleClean, body: card, wantLog: own + "clean\n" + fast},
		{name: "share", handler: shareTree("demoapp"), wantLog: other + backTo + fast},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog := installFakeOpsSession(t)
			makeWorkbench(t, "demoapp")
			_, editPath := makeSavedApp(t, "editapp")
			action := filepath.Join(editPath, "packages", "api", "hello.py")
			if err := os.MkdirAll(filepath.Dir(action), 0755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, action, "old\n")
			gitRun(t, editPath, "add", "-A")
			gitRun(t, editPath, "commit", "-m", "action")
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(action, old, old); err != nil {
				t.Fatal(err)
			}
			setDevelopmentSession(t, "editapp")
			port, pgid, sessions := startFakeEditRuntime(t, "editapp")
			before := fakeWatcherPid(t, "")
			// Long enough for a watcher left running to notice the session.
			hook := "sleep 0.2"
			if test.editDuring {
				hook += "; touch '" + action + "'"
			}
			if test.clockBack {
				hook += "; touch -t 200101010000 '" + action + "'"
			}
			t.Setenv("DEPLOY_HOOK", hook)
			if err := os.Remove(opsLog); err != nil {
				t.Fatal(err)
			}

			rec := postJSON(test.handler, test.body)
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"error"`) || strings.Contains(rec.Body.String(), "did not restart") {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
			}
			if log := readOpsLog(t, opsLog); log != test.wantLog {
				t.Errorf("ops commands:\n%swant:\n%s", log, test.wantLog)
			}
			if seen, err := os.ReadFile(sessions); err != nil || strings.Contains(string(seen), "demoapp") {
				t.Errorf("the watcher ran with the session of another app (read error %v)", err)
			}
			if group, err := proc.Getpgid(pgid); err != nil || group != pgid {
				t.Error("TruACP was stopped")
			}
			if test.down {
				if err := waitForPortFree(port, 10*time.Second); err != nil {
					t.Errorf("the preview outlived the operation: %s", err)
				}
				return
			}
			previous := before
			if test.stays {
				previous = ""
			}
			after := fakeWatcherPid(t, previous)
			pid, err := strconv.Atoi(after)
			if err != nil || !processInGroup(pid, pgid) || (after == before) != test.stays {
				t.Errorf("watcher pid %q, before %q", after, before)
			}
			if err := waitForPort(port, 10*time.Second); err != nil {
				t.Errorf("preview: %s", err)
			}
		})
	}
}

// The watcher gets the app variables when it starts, and the tasks then skip
// .env: a value saved for the app in Edit must restart it, with a full deploy so
// the actions already deployed get the value too. Nothing else is restarted.
func TestSavingVariablesRedeploysTheWatcherOfTheAppInEdit(t *testing.T) {
	appConfig := func(app string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { handlePostAppConfig(w, r, app, "") }
	}
	imports := func(app string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { handleImportsSave(w, r, app) }
	}
	const full = "start ide devel GREETING=new\n"
	for _, test := range []struct {
		name     string
		env      string
		handler  http.HandlerFunc
		body     string
		wantLog  string
		restarts bool
	}{
		{name: "development value", handler: appConfig("editapp"), body: `{"vars":[{"name":"GREETING","dev_value":"new"}]}`, wantLog: full, restarts: true},
		{name: "import answered", handler: imports("editapp"), body: `{"bindings":[{"name":"IMPORTED","pattern":""}],"values":{"IMPORTED":"new"}}`, env: "IMPORTED", wantLog: "start ide devel IMPORTED=new\n", restarts: true},
		{name: "production value only", handler: appConfig("editapp"), body: `{"vars":[{"name":"GREETING","dev_value":"old"},{"name":"TARGET","prod_value":"p"}]}`},
		{name: "another app", handler: appConfig("demoapp"), body: `{"vars":[{"name":"GREETING","dev_value":"new"}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog := installFakeOpsSession(t)
			makeWorkbench(t, "demoapp")
			makeWorkbench(t, "editapp")
			if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
				cfg.ensureApp("editapp").Development = map[string]string{"GREETING": "old"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			setDevelopmentSession(t, "editapp")
			if test.env == "" {
				test.env = "GREETING"
			}
			t.Setenv("TEST_ENV_NAME", test.env)
			port, pgid, _ := startFakeEditRuntime(t, "editapp")
			before := fakeWatcherPid(t, "")
			if err := os.Remove(opsLog); err != nil {
				t.Fatal(err)
			}

			rec := postJSON(test.handler, test.body)
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "warning") {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
			}
			if log := readOpsLog(t, opsLog); log != test.wantLog {
				t.Errorf("ops commands:\n%swant:\n%s", log, test.wantLog)
			}
			if group, err := proc.Getpgid(pgid); err != nil || group != pgid {
				t.Error("TruACP was stopped")
			}
			previous := before
			if !test.restarts {
				previous = ""
			}
			after := fakeWatcherPid(t, previous)
			if pid, err := strconv.Atoi(after); err != nil || !processInGroup(pid, pgid) || (after != before) != test.restarts {
				t.Errorf("watcher pid %q, before %q", after, before)
			}
			if err := waitForPort(port, 10*time.Second); err != nil {
				t.Errorf("preview: %s", err)
			}
		})
	}
}

func TestActionSourcesIgnoreGeneratedFiles(t *testing.T) {
	root := t.TempDir()
	before := readActionSources(root)
	if before.changed(readActionSources(root)) {
		t.Fatal("an app without packages counts as changed")
	}
	for _, name := range []string{"api/hello.zip", "api/hello/node_modules/x.js", "api/hello/virtualenv/x.py", "api/hello/__pycache__/x.pyc", "api/hello.py.tmp12", "api/hello/bun.lock"} {
		path := filepath.Join(root, "packages", name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, "generated\n")
	}
	if before.changed(readActionSources(root)) {
		t.Fatal("generated files count as a change")
	}
	writeTestFile(t, filepath.Join(root, "packages", "api", "hello", "__main__.py"), "source\n")
	if !before.changed(readActionSources(root)) {
		t.Fatal("a saved action source was not noticed")
	}
}

// The clock can step back during an operation: a file saved then carries a time
// before the start of the operation, or even before its previous version.
func TestActionSourcesNoticeASaveAfterTheClockStepsBack(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "packages", "api", "hello.py")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, "old\n")
	before := readActionSources(root)
	writeTestFile(t, path, "new\n")
	earlier := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, earlier, earlier); err != nil {
		t.Fatal(err)
	}
	if !before.changed(readActionSources(root)) {
		t.Fatal("a source saved with an earlier time was not noticed")
	}

	before = readActionSources(root)
	if before.modifiedAfter(time.Now().Add(-develChangeMargin)) {
		t.Fatal("an old source counts as just saved")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if before.changed(readActionSources(root)) {
		t.Fatal("a removed source asks for a deploy")
	}
}
