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

//go:build !windows

package main

import (
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/settings"
)

func TestTruACPEnvironmentPrecedence(t *testing.T) {
	isolateSharedWorkspace(t)
	base := []string{"PATH=/bin", "SHARED=os", "PI_SKIP_VERSION_CHECK=os", "TRUSTANT_AUTH_SECRET=hidden", "NOTEBOOK_GITHUB_REF=os"}
	appEnv := map[string]string{
		"SHARED":                   "app",
		"APP_ONLY":                 " kept as it is ",
		"MONGODB_URI":              "legacy",
		"TRUSTANT_MANAGED_RUNTIME": "0",
		"TRUSTANT_RUNTIME_CONFIG":  "app",
		"NOTEBOOK_GITHUB_REF":      "app",
	}
	managed := managedTruACPEnv("/runtime.json", "/extension.ts", []string{"NOTEBOOK_GITHUB_REF=main"}, false)
	env := truacpEnvironment(base, appEnv, managed)

	got := environmentMap(env)
	for name, want := range map[string]string{
		"PATH":                       "/bin",
		"SHARED":                     "app",
		"APP_ONLY":                   " kept as it is ",
		"TRUSTANT_MANAGED_RUNTIME":   "1",
		"TRUSTANT_RUNTIME_CONFIG":    "/runtime.json",
		"TRUSTANT_PI_EXTENSION_PATH": "/extension.ts",
		"TRUSTANT_INTERNAL_TOKEN":    internalToken(),
		"PI_SKIP_VERSION_CHECK":      "1",
		"TRUACP_CLAUDE_PREFIX":       filepath.Join(settings.WorkspaceDir, ".trustant", "agents", "claude"),
		"NOTEBOOK_GITHUB_REF":        "main",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	for _, name := range []string{"MONGODB_URI", "TRUSTANT_AUTH_SECRET", "TRUSTANT_BOOTSTRAP_NOTEBOOK"} {
		if value, ok := got[name]; ok {
			t.Errorf("%s = %q must not reach TruACP", name, value)
		}
	}
	// Last and once: an earlier copy of a managed name is removed, not shadowed.
	if tail := env[len(env)-len(managed):]; !reflect.DeepEqual(tail, managed) {
		t.Errorf("the managed variables are not last: %v", tail)
	}
	if n := strings.Count("\n"+strings.Join(env, "\n"), "\nNOTEBOOK_GITHUB_REF="); n != 1 {
		t.Errorf("NOTEBOOK_GITHUB_REF is there %d times", n)
	}

	withBootstrap := managedTruACPEnv("/runtime.json", "/extension.ts", nil, true)
	if environmentMap(withBootstrap)["TRUSTANT_BOOTSTRAP_NOTEBOOK"] != "1" {
		t.Error("the bootstrap flag is missing")
	}
}

func TestEarlyExit(t *testing.T) {
	exited := make(chan error, 1)
	if got := earlyExit("service", exited); got != "" {
		t.Errorf("running service: %q", got)
	}
	exited <- nil
	if got := earlyExit("service", exited); got != "service exited unexpectedly" {
		t.Errorf("clean exit: %q", got)
	}
	exited <- errors.New("exit status 3")
	if got := earlyExit("service", exited); got != "service exited with error: exit status 3" {
		t.Errorf("failed exit: %q", got)
	}
}

// launchFixture is a prepared runtime of demoapp whose truacp and ops are the
// given shell scripts; truacp is missing when its script is empty.
func launchFixture(t *testing.T, truacp, ops string) *launchedRuntime {
	t.Helper()
	root := isolateSharedWorkspace(t)
	bin := filepath.Join(root, "bin")
	if truacp != "" {
		writeTestFile(t, filepath.Join(bin, "truacp"), "#!/bin/sh\n"+truacp)
	}
	writeTestFile(t, filepath.Join(bin, "ops"), "#!/bin/sh\n"+ops)
	for _, name := range []string{"truacp", "ops"} {
		if err := os.Chmod(filepath.Join(bin, name), 0755); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	// Not the real PATH: a truacp installed there would be started.
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return &launchedRuntime{
		app:            "demoapp",
		workbenchPath:  makeWorkbench(t, "demoapp"),
		watcherLogPath: filepath.Join(root, "log", "ops-ide-devel.log"),
		manifestPath:   "/runtime.json",
	}
}

func startFixtureTruACP(t *testing.T, rt *launchedRuntime) {
	t.Helper()
	if err := rt.startTruACP(4321); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = killPgid(rt.pgid) })
	if !processGroupAlive(rt.pgid) {
		t.Fatal("truacp does not lead a process group")
	}
}

// assertRuntimeStopped checks that the group died and the pgid file is gone.
func assertRuntimeStopped(t *testing.T, rt *launchedRuntime) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for processGroupAlive(rt.pgid) {
		if time.Now().After(deadline) {
			t.Fatal("the process group is still alive")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(getPgidFile()); !os.IsNotExist(err) {
		t.Errorf("the pgid file is still there: %v", err)
	}
}

func wantLaunchError(t *testing.T, err error, prefix string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %q", prefix)
	}
	payload := launchErrorPayload(err)
	if message, _ := payload["error"].(string); !strings.HasPrefix(message, prefix) || len(payload) != 1 {
		t.Fatalf("payload = %v, want only the error %q", payload, prefix)
	}
}

func TestStartTruACPReportsAnEarlyEnd(t *testing.T) {
	wantLaunchError(t, launchFixture(t, "", "").startTruACP(4321), "Failed to start truacp: ")
	wantLaunchError(t, launchFixture(t, "exit 3\n", "").startTruACP(4321), "truacp exited with error: exit status 3")
	wantLaunchError(t, launchFixture(t, "exit 0\n", "").startTruACP(4321), "truacp exited unexpectedly")
	if _, err := os.Stat(getPgidFile()); !os.IsNotExist(err) {
		t.Errorf("a runtime that never ran was recorded: %v", err)
	}
}

// A truacp that ends at once can leave a process it started in its group.
func TestStartTruACPStopsWhatAnEarlyEndLeft(t *testing.T) {
	rt := launchFixture(t, "sleep 60 >/dev/null 2>&1 &\nexit 3\n", "")
	wantLaunchError(t, rt.startTruACP(4321), "truacp exited with error: exit status 3")
	if rt.pgid <= 1 {
		t.Fatalf("pgid = %d", rt.pgid)
	}
	t.Cleanup(func() { _ = killPgid(rt.pgid) })
	assertRuntimeStopped(t, rt)
}

// Stage 6 is reported on every launch, before its work can fail.
func TestPrepareLaunchToolsReportsItsStage(t *testing.T) {
	for _, test := range []struct{ name, config string }{
		{"service configuration unreadable", "{"},
		{"service configuration readable", "{}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateSharedWorkspace(t)
			installFakeOps(t, "exit 1\n")
			writeTestFile(t, filepath.Join(os.Getenv("HOME"), ".ops", "config.json"), test.config)
			var stages []int
			err := prepareLaunchTools(makeWorkbench(t, "demoapp"), func(stage int, _ string) { stages = append(stages, stage) })
			if test.config == "{" && err == nil {
				t.Error("an unreadable service configuration must stop the launch")
			}
			if !reflect.DeepEqual(stages, []int{6}) {
				t.Errorf("stages = %v, want 6 once (error %v)", stages, err)
			}
		})
	}
}

const serveForever = "exec sleep 60\n"

func TestStartTruACPPassesTheBootstrapAndLeavesItSet(t *testing.T) {
	rt := launchFixture(t, `printf '%s|%s' "$*" "$TRUSTANT_BOOTSTRAP_NOTEBOOK" > "$HOME/../truacp.out"`+"\n"+serveForever, "")
	if err := os.MkdirAll(os.Getenv("HOME"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := saveWorkspaceConfig(&trustantConfig{Apps: map[string]*AppConfig{"demoapp": {Bootstrap: lovableBootstrapNotebook}}}); err != nil {
		t.Fatal(err)
	}
	startFixtureTruACP(t, rt)
	want := "--port 4321 --dir " + rt.workbenchPath + "|1"
	// On a busy machine the script may write later than startTruACP returns.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("HOME")), "truacp.out"))
		if err == nil && string(data) == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("truacp ran with %q (%v), want %q", data, err, want)
		}
	}
	if !rt.bootstrap || appBootstrapNotebook("demoapp") == "" {
		t.Error("only a successful launch may clear the bootstrap notebook")
	}
}

func TestRecordStopsTheRuntimeItCannotRecord(t *testing.T) {
	rt := launchFixture(t, serveForever, "")
	startFixtureTruACP(t, rt)
	settings.WorkbenchDir = filepath.Join(settings.WorkbenchDir, "missing")
	wantLaunchError(t, rt.record(), "Failed to write pgid file: ")
	assertRuntimeStopped(t, rt)
}

func TestStartWatcherFailuresStopTheRuntime(t *testing.T) {
	for _, test := range []struct {
		name, ops, want, wantLog string
		prepare                  func(t *testing.T, rt *launchedRuntime)
	}{
		{name: "log", ops: serveForever, want: "Failed to open ops ide devel log: ",
			prepare: func(t *testing.T, rt *launchedRuntime) { writeTestFile(t, filepath.Dir(rt.watcherLogPath), "a file") }},
		{name: "start", want: "Failed to start ops ide devel: ", wantLog: "[trustant] watcher failed to start: ",
			prepare: func(t *testing.T, _ *launchedRuntime) { t.Setenv("PATH", t.TempDir()) }},
		{name: "exit", ops: "echo broken\nexit 4\n", want: "ops ide devel exited with error: exit status 4", wantLog: "broken\n[trustant] watcher exited at "},
	} {
		t.Run(test.name, func(t *testing.T) {
			rt := launchFixture(t, serveForever, test.ops)
			startFixtureTruACP(t, rt)
			if err := rt.record(); err != nil {
				t.Fatal(err)
			}
			if current, err := readCurrentApp(); err != nil || current != "demoapp" {
				t.Fatalf("current app = %q, %v", current, err)
			}
			if test.prepare != nil {
				test.prepare(t, rt)
			}
			wantLaunchError(t, rt.startWatcher(5173), test.want)
			assertRuntimeStopped(t, rt)
			if test.wantLog != "" {
				if log, err := os.ReadFile(rt.watcherLogPath); err != nil || !strings.Contains(string(log), test.wantLog) {
					t.Errorf("watcher log = %q (%v), want %q", log, err, test.wantLog)
				}
			}
		})
	}
}

func TestWaitReady(t *testing.T) {
	listen := func() (int, func()) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return listener.Addr().(*net.TCPAddr).Port, func() { listener.Close() }
	}
	open, closeOpen := listen()
	defer closeOpen()
	closed, closeClosed := listen()
	closeClosed()

	for _, test := range []struct {
		name        string
		left, right int
		want        string
	}{
		{"both listening", open, open, ""},
		{"truacp silent", closed, open, "truacp failed to start listening: "},
		{"watcher silent", open, closed, "ops ide devel failed to start listening: "},
	} {
		t.Run(test.name, func(t *testing.T) {
			rt := launchFixture(t, serveForever, serveForever)
			startFixtureTruACP(t, rt)
			if err := rt.record(); err != nil {
				t.Fatal(err)
			}
			if err := rt.startWatcher(test.right); err != nil {
				t.Fatal(err)
			}
			err := rt.waitReady(test.left, test.right, 300*time.Millisecond)
			if test.want != "" {
				wantLaunchError(t, err, test.want)
				assertRuntimeStopped(t, rt)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if pgid, err := readPgid(); err != nil || pgid != rt.pgid || proc.Kill(-pgid, syscall.Signal(0)) != nil {
				t.Errorf("a ready runtime must stay up and recorded: %d, %v", pgid, err)
			}
		})
	}
}

// Both answers of a launch refused at once: plain JSON and the event stream.
func TestLaunchRefusesAnUnknownApp(t *testing.T) {
	isolateSharedWorkspace(t)
	for app, message := range map[string]string{
		"bad":      "Invalid app name format",
		"demoapp1": "App folder not found: " + settings.WorkspaceDir + "/workspace/demoapp1",
	} {
		plain := httptest.NewRecorder()
		handleLaunchGet(plain, httptest.NewRequest("GET", "/api/launch/"+app, nil), app)
		body := `{"error":"` + message + `"}`
		if plain.Body.String() != body+"\n" || plain.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %q %q, want %s", app, plain.Header().Get("Content-Type"), plain.Body, body)
		}

		request := httptest.NewRequest("GET", "/api/launch/"+app, nil)
		request.Header.Set("Accept", "text/event-stream")
		stream := httptest.NewRecorder()
		handleLaunchGet(stream, request, app)
		want := "event: progress\ndata: {\"message\":\"Preparing workspace...\",\"stage\":1,\"total\":8}\n\nevent: error\ndata: " + body + "\n\n"
		if stream.Body.String() != want {
			t.Errorf("%s stream = %q, want %q", app, stream.Body, want)
		}
	}
}

// Without a model the launch stops before the account and the login, and tells
// the UI to open the configuration.
func TestConnectLaunchAccountNeedsAModel(t *testing.T) {
	isolateSharedWorkspace(t)
	calls := installFakeOps(t, "exit 1\n")
	var stages []int
	err := connectLaunchAccount("demoapp", makeWorkbench(t, "demoapp"), func(stage int, _ string) { stages = append(stages, stage) })
	want := map[string]interface{}{"error": "Pi model is not configured", "setup_required": true}
	if err == nil || !reflect.DeepEqual(launchErrorPayload(err), want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	if !reflect.DeepEqual(stages, []int{2}) {
		t.Errorf("stages = %v, want 2 only", stages)
	}
	if data, err := os.ReadFile(calls); err == nil {
		t.Errorf("ops was called: %s", data)
	}
}
