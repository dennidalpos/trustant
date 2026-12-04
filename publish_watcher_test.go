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
	// The child stands for a deploy in progress.
	writeTestFile(t, watcher, `
const fs = require("node:fs");
const { spawn } = require("node:child_process");
const record = () => {
    let session = "none";
    try { session = fs.readFileSync(process.env.HOME + "/.ops/config.json", "utf8"); } catch {}
    fs.appendFileSync(process.env.TEST_SESSIONS, session + "\n");
};
if (process.argv[2] === "child") {
    if (process.env.TEST_IGNORE_SIGTERM) process.on("SIGTERM", () => {});
} else {
    spawn(process.execPath, [__filename, "child"], { stdio: "inherit" });
    require("node:http").createServer((_, res) => res.end("preview"))
        .listen(Number(process.env.TEST_PORT), "127.0.0.1");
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
	leader.SysProcAttr = procGroupAttr()
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	pgid = leader.Process.Pid
	t.Cleanup(func() {
		_ = killProcess(-pgid, syscall.SIGKILL)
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
	originalLicense := EnableLicense
	EnableLicense = false
	t.Cleanup(func() { EnableLicense = originalLicense })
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
			servePublishRemote(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
				`{"name":"demoapp","apihost":"https://prod.example.test","user":"prod","password":"fixture-password"}`)), port)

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
			if group, err := getpgid(pgid); err != nil || group != pgid {
				t.Error("the publish stopped TruACP")
			}
			if up := isPortListening(port); up != (test.failLogin != "editapp") {
				t.Errorf("preview running = %t", up)
			}
		})
	}
}

func TestPackagesChangedSinceIgnoresGeneratedFiles(t *testing.T) {
	root := t.TempDir()
	since := time.Now().Add(-time.Minute)
	if packagesChangedSince(root, since) {
		t.Fatal("an app without packages counts as changed")
	}
	for _, name := range []string{"api/hello.zip", "api/hello/node_modules/x.js", "api/hello/virtualenv/x.py", "api/hello/__pycache__/x.pyc", "api/hello.py.tmp12"} {
		path := filepath.Join(root, "packages", name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, "generated\n")
	}
	if packagesChangedSince(root, since) {
		t.Fatal("generated files count as a change")
	}
	writeTestFile(t, filepath.Join(root, "packages", "api", "hello", "__main__.py"), "source\n")
	if !packagesChangedSince(root, since) {
		t.Fatal("a saved action source was not noticed")
	}
}
