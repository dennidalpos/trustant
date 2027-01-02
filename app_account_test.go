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

// Process groups exist only on Unix, where Trustant runs.

//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testAccountPassword = "fixture-app-password"

// setAppPassword stores the password of app in the configuration, as its
// creation does.
func setAppPassword(t *testing.T, app, password string) {
	t.Helper()
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.ensureApp(app).Password = password
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func storedAppPassword(t *testing.T, app string) string {
	t.Helper()
	cfg, err := loadTrustantConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Apps[app] == nil {
		return ""
	}
	return cfg.Apps[app].Password
}

// accountCommand is a command of the user that acts on the account of app. run
// returns what the user reads and whether it is an error.
type accountCommand struct {
	name, app string
	run       func(t *testing.T, port int) (answer string, failed bool)
	// prefix introduces the reason. retry is the advice when the cluster does not
	// answer, reopen the one for a new account.
	prefix, retry, reopen string
	// done is what the command runs once the account is there.
	done string
}

func jsonCommand(handler http.HandlerFunc, body string) func(*testing.T, int) (string, bool) {
	return func(t *testing.T, _ int) (string, bool) {
		t.Helper()
		rec := postJSON(handler, body)
		var payload map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %q: %v", rec.Body, err)
		}
		if payload["error"] != "" {
			return payload["error"], true
		}
		return payload["message"], false
	}
}

func mcpCommand(operation func(t *testing.T, root string) (string, error)) func(*testing.T, int) (string, bool) {
	return func(t *testing.T, _ int) (string, bool) {
		t.Helper()
		root, err := canonicalWorkbenchPath("demoapp")
		if err != nil {
			t.Fatal(err)
		}
		report, err := operation(t, root)
		if err != nil {
			return err.Error(), true
		}
		return report, false
	}
}

func redeployCommand(t *testing.T, port int) (string, bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	serveRedeploy(rec, httptest.NewRequest(http.MethodGet, "/api/redeploy?name=editapp", nil), port)
	if _, problem, failed := strings.Cut(rec.Body.String(), "event: error\ndata: "); failed {
		return strings.TrimSpace(problem), true
	}
	return rec.Body.String(), false
}

const (
	testAction   = "packages/api/hello.py"
	editSession  = "editapp@http://dev.example.test "
	demoSession  = "demoapp@http://dev.example.test "
	testRedeploy = "open the app and run Utils > Redeploy"
	testReopen   = "If the app is open, leave it with Back. Then click Edit in the application list: it waits for the account and deploys the app"
	testSelect   = "Call app_select with this app: it waits for the account and deploys the functions. If the app is open in the web UI, the user must leave it with Back first"
)

func deployingCommands() []accountCommand {
	return []accountCommand{
		{name: "commit", app: "editapp", run: jsonCommand(handleGitSave, `{"name":"editapp"}`),
			prefix: "the changes are saved but were not deployed: ", retry: testRedeploy, reopen: testReopen, done: editSession + "ide deploy\n"},
		{name: "revert", app: "editapp", run: jsonCommand(handleGit, `{"name":"editapp","cmd":"checkout ."}`),
			prefix: "the changes are reverted but were not deployed: ", retry: testRedeploy, reopen: testReopen, done: editSession + "ide deploy\n"},
		{name: "redeploy", app: "editapp", run: redeployCommand, retry: "run Redeploy again", reopen: testReopen, done: editSession + "ide deploy\n"},
		{name: "own git deploy", app: "editapp", run: jsonCommand(handleGitDeploy, `{"name":"editapp"}`), retry: testRedeploy, reopen: testReopen, done: editSession + "ide deploy\n"},
		{name: "git deploy", app: "demoapp", run: jsonCommand(handleGitDeploy, `{"name":"demoapp"}`), retry: testRedeploy, reopen: testReopen, done: demoSession + "ide deploy\n"},
		{name: "MCP deploy", app: "demoapp", run: mcpCommand(func(t *testing.T, root string) (string, error) {
			return deployActions(t.Context(), "demoapp", root, []string{testAction})
		}), retry: "deploy again with action_deploy", reopen: testSelect, done: demoSession + "ide deploy " + testAction + "\n"},
		// app_save, whose app can be another one than the app in Edit.
		{name: "MCP save", app: "demoapp", run: mcpCommand(func(t *testing.T, root string) (string, error) {
			unlock := lockRuntimeLifecycle("test save")
			defer unlock()
			answer, _ := commitAndDeploy(root, "demoapp", "")
			if answer["error"] != "" {
				return "", errors.New(answer["error"])
			}
			return answer["message"], nil
		}), prefix: "the changes are saved but were not deployed: ", retry: testRedeploy, reopen: testReopen, done: demoSession + "ide deploy\n"},
	}
}

func removingCommands() []accountCommand {
	return []accountCommand{
		{name: "undeploy", app: "demoapp", run: jsonCommand(handleUndeploy, `{"name":"demoapp"}`), done: demoSession + "ide undeploy\n"},
		{name: "own undeploy", app: "editapp", run: jsonCommand(handleUndeploy, `{"name":"editapp"}`), done: editSession + "ide undeploy\n"},
		{name: "MCP undeploy", app: "demoapp", run: mcpCommand(func(t *testing.T, root string) (string, error) {
			return undeployActions(t.Context(), "demoapp", root, []string{testAction})
		}), done: demoSession + "action delete api/hello\n"},
	}
}

// accountFixture opens editapp in Edit beside demoapp, with a session of editapp
// that looks valid, as the home kept over a new cluster has it.
type accountFixture struct {
	command     accountCommand
	opsLog      string
	port        int
	pgid        int
	workbenches []string
	logged      strings.Builder
}

func newAccountFixture(t *testing.T, command accountCommand) *accountFixture {
	t.Helper()
	f := &accountFixture{command: command, opsLog: installFakeOpsSession(t)}
	writeTestTree := func(root string) {
		if err := os.MkdirAll(filepath.Join(root, "packages", "api"), 0755); err != nil {
			t.Fatal(err)
		}
		action := filepath.Join(root, testAction)
		writeTestFile(t, action, "def main(args): return {}\n")
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(action, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, app := range []string{"demoapp", "editapp"} {
		_, workbench := makeSavedApp(t, app)
		f.workbenches = append(f.workbenches, workbench)
		writeTestTree(workbench)
		gitRun(t, workbench, "add", "-A")
		gitRun(t, workbench, "commit", "-m", "action")
		gitRun(t, workbench, "push", "origin", "HEAD")
		setAppPassword(t, app, testAccountPassword)
		if err := generateAppEnvFiles(app); err != nil {
			t.Fatal(err)
		}
	}
	setDevelopmentSession(t, "editapp")
	f.port, f.pgid, _ = startFakeEditRuntime(t, "editapp")
	fakeWatcherPid(t, "")
	log.SetOutput(&f.logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return f
}

// run changes a file, so that Commit and Revert have something to do, and runs
// the command. It fails when the watcher or the preview does not run at the end, or
// when a command on another app does not give the session back.
func (f *accountFixture) run(t *testing.T, change string) (answer string, failed bool, opsLog string) {
	t.Helper()
	for _, workbench := range f.workbenches {
		writeTestFile(t, filepath.Join(workbench, "README.md"), change+"\n")
	}
	if err := os.RemoveAll(f.opsLog); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	answer, failed = f.command.run(t, f.port)
	if took := time.Since(started); took > time.Minute {
		t.Errorf("%s: the command waited %s for the account", change, took)
	}
	if err := waitForPort(f.port, 10*time.Second); err != nil {
		t.Errorf("%s: preview: %s", change, err)
	}
	if pids, err := findDevelPids(f.pgid); err != nil || len(pids) == 0 {
		t.Errorf("%s: the watcher does not run: %v", change, err)
	}
	if f.command.app != "editapp" && !developmentSessionActive("editapp") {
		t.Errorf("%s: the app in Edit lost its session", change)
	}
	if strings.Contains(answer+f.logged.String(), testAccountPassword) {
		t.Errorf("%s: the password is in the answer or in the log: %s\n%s", change, answer, f.logged.String())
	}
	return answer, failed, readOpsLog(t, f.opsLog)
}

// restarted is what runs for the watcher of the app in Edit after a refusal: a
// command on that app never stopped it.
func (f *accountFixture) restarted(login bool) string {
	switch {
	case f.command.app == "editapp":
		return ""
	case login:
		return "login editapp@http://dev.example.test\nstart ide devel --fast\n"
	}
	return "start ide devel --fast\n"
}

// A cluster made again under a kept home has no accounts, while the session of the
// app still looks valid. The command creates the account and answers at once.
func TestDeployRecreatesAMissingAccount(t *testing.T) {
	for _, command := range deployingCommands() {
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			t.Setenv("MISSING_ACCOUNT", command.app)

			answer, failed, ran := f.run(t, "missing")
			want := command.prefix + "the account of " + command.app + " was missing on the cluster and has been created again. " + command.reopen
			if !failed || answer != want {
				t.Errorf("missing: failed=%t\n%q\nwant\n%q", failed, answer, want)
			}
			if want := "adduser " + command.app + "\n" + f.restarted(false); ran != want {
				t.Errorf("missing: ops commands:\n%swant:\n%s", ran, want)
			}

			// The operator has not finished: no second creation.
			t.Setenv("PENDING_USER", command.app)
			answer, failed, ran = f.run(t, "pending")
			want = command.prefix + "the account of " + command.app + " is still being created. " + command.reopen
			if !failed || answer != want {
				t.Errorf("pending: failed=%t\n%q\nwant\n%q", failed, answer, want)
			}
			if want := f.restarted(true); ran != want {
				t.Errorf("pending: ops commands:\n%swant:\n%s", ran, want)
			}

			// The new account has new credentials: the old session must not be used.
			t.Setenv("PENDING_USER", "")
			answer, failed, ran = f.run(t, "ready")
			login := "login " + command.app + "@http://dev.example.test\n"
			if failed || !strings.HasPrefix(ran, login) || !strings.Contains(ran, command.done) || strings.Contains(ran, "adduser") {
				t.Errorf("ready: failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
		})
	}
}

func TestUndeployCreatesNoAccount(t *testing.T) {
	for _, command := range removingCommands() {
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			t.Setenv("MISSING_ACCOUNT", command.app)
			answer, failed, ran := f.run(t, "missing")
			if want := "the account of " + command.app + " does not exist on the cluster: there is nothing to remove"; failed || answer != want {
				t.Errorf("missing: failed=%t %q, want %q", failed, answer, want)
			}
			if want := f.restarted(false); ran != want {
				t.Errorf("missing: ops commands:\n%swant:\n%s", ran, want)
			}
			t.Setenv("MISSING_ACCOUNT", "")
			if answer, failed, ran := f.run(t, "present"); failed || !strings.Contains(ran, command.done) {
				t.Errorf("present: failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
		})
	}
}

func TestCommandsWithoutAnAnswerOfTheCluster(t *testing.T) {
	for _, command := range append(deployingCommands(), removingCommands()...) {
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			t.Setenv("CLUSTER_DOWN", "1")
			retry := command.retry
			if retry == "" {
				retry = "try again"
			}
			answer, failed, ran := f.run(t, "down")
			want := command.prefix + "the cluster did not answer, so the account of " + command.app + " could not be checked. When it answers, " + retry
			if !failed || answer != want {
				t.Errorf("failed=%t\n%q\nwant\n%q", failed, answer, want)
			}
			if want := f.restarted(false); ran != want {
				t.Errorf("ops commands:\n%swant:\n%s", ran, want)
			}
			if !strings.Contains(f.logged.String(), "connection refused") {
				t.Errorf("the log does not say why:\n%s", f.logged.String())
			}
		})
	}
}

// The next command would find the account and deploy, with the old service
// passwords in .mcp.json: the answer says to open the app again, unless the account
// was not created.
func TestDeployReportsAFailedAccountCreation(t *testing.T) {
	const missing = "the changes are saved but were not deployed: the account of editapp is missing on the cluster: Failed to create user: refused: ********"
	for _, test := range []struct{ fails, want string }{
		{"before", missing},
		{"after", "the changes are saved but were not deployed: the account of editapp was missing on the cluster. It is there now, but its creation ended with an error. " +
			testReopen + "\n\nFailed to create user: refused: ********"},
		{"unknown", missing + "\n\nThe cluster did not say whether the account is there now. " + testReopen},
	} {
		t.Run(test.fails, func(t *testing.T) {
			f := newAccountFixture(t, deployingCommands()[0])
			t.Setenv("MISSING_ACCOUNT", "editapp")
			t.Setenv("ADDUSER_FAILS", test.fails)
			answer, failed, ran := f.run(t, "refused")
			if !failed || strings.TrimSpace(answer) != test.want || ran != "adduser editapp\n" {
				t.Errorf("failed=%t\n%q\nwant\n%q\nops commands:\n%s", failed, answer, test.want, ran)
			}
		})
	}
}

const (
	deniedError   = `Error from server (Forbidden): wsku.nuvolaris.org "x" is forbidden: User "system:fixture" cannot get resource`
	expiredError  = "error: You must be logged in to the server (Unauthorized)"
	deniedAccount = "the cluster denied access, so the account of %s could not be checked. Check the kubeconfig of Trustant, which may have expired, then %s"
)

func TestCommandsWithoutAccessToTheCluster(t *testing.T) {
	for _, command := range []accountCommand{deployingCommands()[0], deployingCommands()[5], removingCommands()[0]} {
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			retry := command.retry
			if retry == "" {
				retry = "try again"
			}
			for _, problem := range []string{deniedError, expiredError} {
				t.Setenv("CLUSTER_ERROR", problem)
				answer, failed, ran := f.run(t, problem)
				if want := command.prefix + fmt.Sprintf(deniedAccount, command.app, retry); !failed || answer != want {
					t.Errorf("failed=%t\n%q\nwant\n%q", failed, answer, want)
				}
				if want := f.restarted(false); ran != want {
					t.Errorf("ops commands:\n%swant:\n%s", ran, want)
				}
				if !strings.Contains(f.logged.String(), problem) {
					t.Errorf("the log does not say why:\n%s", f.logged.String())
				}
			}
		})
	}
}

// A cancelled MCP call must not hold the lifecycle lock for the question to the
// cluster, but what it already changes goes on.
func TestCancelledMCPDeploy(t *testing.T) {
	for _, test := range []struct {
		name  string
		env   map[string]string
		ready string // the file that says when to cancel
		want  string
		ran   string // among the ops commands; "" for none but the watcher
	}{
		{"during the check", map[string]string{"CHECK_HANGS": "1"}, ".checking", context.Canceled.Error(), ""},
		{"during the creation", map[string]string{"MISSING_ACCOUNT": "demoapp", "ADDUSER_HOOK": `touch "$OPS_LOG.ready"; sleep 1`}, ".ready",
			"the account of demoapp was missing on the cluster and has been created again. " + testSelect, "adduser demoapp\n"},
		{"during the deploy", map[string]string{"DEPLOY_HOOK": `touch "$OPS_LOG.ready"; sleep 1`}, ".ready",
			"deployed api/hello", demoSession + "ide deploy " + testAction + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f := newAccountFixture(t, accountCommand{app: "demoapp", run: mcpCommand(func(_ *testing.T, root string) (string, error) {
				return deployActions(ctx, "demoapp", root, []string{testAction})
			})})
			for name, value := range test.env {
				t.Setenv(name, value)
			}
			cancelled := make(chan time.Time, 1)
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(f.opsLog + test.ready); err == nil {
						cancelled <- time.Now()
						cancel()
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			answer, _, ran := f.run(t, "cancelled")
			if took := time.Since(<-cancelled); took > 8*time.Second {
				t.Errorf("the call went on for %s", took)
			}
			if !strings.HasPrefix(answer, test.want) {
				t.Errorf("answer %q, want %q", answer, test.want)
			}
			if test.ran == "" && ran != f.restarted(false) || !strings.Contains(ran, test.ran) {
				t.Errorf("ops commands:\n%s", ran)
			}
		})
	}
}

// The browser can close: what it asked for still ends.
func TestWebCommandsSurviveAClosedBrowser(t *testing.T) {
	closed := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithCancel(r.Context())
			cancel()
			handler(w, r.WithContext(ctx))
		}
	}
	for _, command := range []accountCommand{
		{name: "commit", app: "editapp", run: jsonCommand(closed(handleGitSave), `{"name":"editapp"}`), done: editSession + "ide deploy\n"},
		{name: "revert", app: "editapp", run: jsonCommand(closed(handleGit), `{"name":"editapp","cmd":"checkout ."}`), done: editSession + "ide deploy\n"},
		{name: "git deploy", app: "demoapp", run: jsonCommand(closed(handleGitDeploy), `{"name":"demoapp"}`), done: demoSession + "ide deploy\n"},
		{name: "undeploy", app: "demoapp", run: jsonCommand(closed(handleUndeploy), `{"name":"demoapp"}`), done: demoSession + "ide undeploy\n"},
	} {
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			if answer, failed, ran := f.run(t, "closed"); failed || !strings.Contains(ran, command.done) {
				t.Errorf("failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
		})
	}
}

// `ops ide login` prints the answer of the server, which can repeat the password.
func TestDeployMasksThePasswordOfARefusedLogin(t *testing.T) {
	for _, command := range deployingCommands() {
		if command.app != "demoapp" {
			continue // the session of the app in Edit is kept, without a login
		}
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			t.Setenv("NO_SESSION_USER", "demoapp")
			answer, failed, ran := f.run(t, "refused")
			if !failed || !strings.Contains(answer, "login failed (401): ********") || strings.Contains(ran, "ide deploy") {
				t.Errorf("failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
			path, err := canonicalWorkbenchPath("demoapp")
			if err != nil {
				t.Fatal(err)
			}
			err = loginLaunchedApp("demoapp", path, nil)
			if err == nil || strings.Contains(err.Error()+f.logged.String(), testAccountPassword) {
				t.Errorf("launch: %v", err)
			}
		})
	}
}

// A creation that failed after the user left an account without its ingresses: the
// next deploy creates them, and one that removes does not.
func TestDeployCompletesAnAccountWithoutIngress(t *testing.T) {
	for _, command := range []accountCommand{deployingCommands()[0], deployingCommands()[5]} {
		t.Run(command.name, func(t *testing.T) {
			f := newAccountFixture(t, command)
			t.Setenv("MISSING_INGRESS", command.app)
			created := "ingress deploy U=" + command.app + "\n"
			t.Setenv("INGRESS_FAILS", "1")
			if answer, failed, ran := f.run(t, "refused"); failed || !strings.HasPrefix(ran, created) || !strings.Contains(ran, command.done) {
				t.Errorf("refused: failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
			if !strings.Contains(f.logged.String(), "no ingress class") {
				t.Errorf("the log does not say why:\n%s", f.logged.String())
			}
			t.Setenv("INGRESS_FAILS", "")
			if answer, failed, ran := f.run(t, "created"); failed || !strings.HasPrefix(ran, created) || !strings.Contains(ran, command.done) {
				t.Errorf("created: failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
			if answer, failed, ran := f.run(t, "complete"); failed || strings.Contains(ran, created) {
				t.Errorf("complete: failed=%t %s\nops commands:\n%s", failed, answer, ran)
			}
		})
	}
	f := newAccountFixture(t, removingCommands()[0])
	t.Setenv("MISSING_INGRESS", "demoapp")
	if _, failed, ran := f.run(t, "undeploy"); failed || strings.Contains(ran, "ingress deploy") {
		t.Errorf("undeploy: failed=%t\nops commands:\n%s", failed, ran)
	}
}

// The names asked for must be those of the templates.
func TestAccountIngressesMatchTheTemplates(t *testing.T) {
	for _, file := range []string{"nginx", "traefik"} {
		template, err := os.ReadFile("oplugins/admin/ingress/" + file + "-template.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(template), "kind: Ingress"); n != len(accountIngresses) {
			t.Errorf("%s has %d ingresses, want %d", file, n, len(accountIngresses))
		}
		for _, suffix := range accountIngresses {
			if !strings.Contains(string(template), "name: ${USERNAME}"+suffix+"\n") {
				t.Errorf("%s has no ingress %s", file, suffix)
			}
		}
	}
}

// The launch and the MCP preparation share ensureAppAccount.
func TestEnsureAppAccount(t *testing.T) {
	for _, test := range []struct {
		name                     string
		env                      map[string]string
		envPassword, stored      string
		wantErr, wantOps, wanted string // the stored password at the end
	}{
		{name: "present", stored: "old", wanted: "old"},
		{name: "present with another password", env: map[string]string{"ACCOUNT_PASSWORD": "live"}, stored: "old", wanted: "live"},
		{name: "missing", env: map[string]string{"MISSING_ACCOUNT": "demoapp"}, stored: "old", wanted: "old", wantOps: "adduser demoapp\n"},
		{name: "missing, password only in .env", env: map[string]string{"MISSING_ACCOUNT": "demoapp"}, envPassword: "kept", wanted: "kept", wantOps: "adduser demoapp\n"},
		// It can fail after it created the user: the configuration must agree with .env.
		{name: "failed creation", env: map[string]string{"MISSING_ACCOUNT": "demoapp", "ADDUSER_FAILS": "after"}, envPassword: "kept", wanted: "kept",
			wantOps: "adduser demoapp\n", wantErr: "Failed to create user: refused: ********\n"},
		{name: "without its ingresses", env: map[string]string{"MISSING_INGRESS": "demoapp"}, stored: "old", wanted: "old", wantOps: "ingress deploy U=demoapp\n"},
		{name: "missing without a password", env: map[string]string{"MISSING_ACCOUNT": "demoapp"},
			wantErr: "No password in .env or config for user demoapp, cannot recreate"},
		{name: "cluster down", env: map[string]string{"CLUSTER_DOWN": "1"}, stored: "old", wanted: "old",
			wantErr: "the cluster did not answer, so the account of demoapp could not be checked. When it answers, open the app again"},
		{name: "access denied", env: map[string]string{"CLUSTER_ERROR": deniedError}, stored: "old", wanted: "old",
			wantErr: fmt.Sprintf(deniedAccount, "demoapp", "open the app again")},
		{name: "password not readable", env: map[string]string{"PASSWORD_ERROR": expiredError}, stored: "old", wanted: "old",
			wantErr: fmt.Sprintf(deniedAccount, "demoapp", "open the app again")},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog := installFakeOpsSession(t)
			path := makeWorkbench(t, "demoapp")
			setAppPassword(t, "demoapp", test.stored)
			if test.envPassword != "" {
				writeTestFile(t, filepath.Join(path, ".env"), "OPS_PASSWORD="+test.envPassword+"\n")
			}
			for name, value := range test.env {
				t.Setenv(name, value)
			}
			cfg, err := loadTrustantConfig()
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if err := ensureAppAccount(t.Context(), "demoapp", path, cfg); err != nil {
				got = fmt.Sprint(launchErrorPayload(err)["error"])
			}
			if got != test.wantErr {
				t.Errorf("error %q, want %q", got, test.wantErr)
			}
			if ran := readOpsLog(t, opsLog); ran != test.wantOps {
				t.Errorf("ops commands %q, want %q", ran, test.wantOps)
			}
			if strings.HasPrefix(test.wantOps, "adduser") {
				if used, _ := os.ReadFile(opsLog + ".demoapp"); strings.TrimSpace(string(used)) != test.wanted {
					t.Errorf("created with password %q, want %q", used, test.wanted)
				}
			}
			if stored := storedAppPassword(t, "demoapp"); stored != test.wanted {
				t.Errorf("stored password %q, want %q", stored, test.wanted)
			}
		})
	}
}

// The output reaches the browser and the log.
func TestAddOpsUserMasksThePassword(t *testing.T) {
	installFakeOps(t, `echo "refused: $OPS_ADMIN_PASSWORD"; exit 1`+"\n")
	out, err := addOpsUser("demoapp1", "demoapp1@example.com", "s3cret-pw")
	if err == nil || strings.Contains(string(out), "s3cret-pw") || !strings.Contains(string(out), "refused: ********") {
		t.Fatalf("err=%v output=%q", err, out)
	}
}
