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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/runtimelog"
	"github.com/trustant/trustant/internal/settings"
)

func callBrowse(t *testing.T, app, name, arguments string) (code int, answer map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"app":%q,"name":%q,"arguments":%s}`, app, name, arguments)
	handleBrowse(rec, httptest.NewRequest(http.MethodPost, "/api/browse/call", strings.NewReader(body)))
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	return rec.Code, answer
}

func TestAppServicesArePrivateAndPerApp(t *testing.T) {
	isolateSharedWorkspace(t)
	if _, err := loadAppServices("demoapp"); err != errNoAppServices {
		t.Errorf("an app never launched: %v", err)
	}
	cfg := &opsconfig.Config{}
	cfg.Postgres.URL = "postgresql://demoapp:pw@db/demoapp"
	if err := saveAppServices("demoapp", cfg); err != nil {
		t.Fatal(err)
	}
	if got, err := loadAppServices("demoapp"); err != nil || got.Postgres.URL != cfg.Postgres.URL {
		t.Errorf("%v %v", got, err)
	}
	if _, err := loadAppServices("otherapp"); err != errNoAppServices {
		t.Errorf("the services of another app: %v", err)
	}
	if err := saveAppServices("../demoapp", cfg); err == nil {
		t.Error("a name outside the folder was accepted")
	}
	path, _ := appServicesPath("demoapp")
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("%v %v", info, err)
	}
	if err := runtimelog.RemoveDir("demoapp"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("deleting the app leaves its services: %v", err)
	}
}

func TestBrowserStatuses(t *testing.T) {
	isolateSharedWorkspace(t)
	for _, b := range browserStatuses("demoapp") {
		if b.Available || !strings.Contains(b.Reason, "launch it once") {
			t.Errorf("never launched: %+v", b)
		}
	}
	cfg := &opsconfig.Config{}
	cfg.Postgres.URL = "postgresql://demoapp:pw@db/demoapp"
	cfg.Redis.Service, cfg.Redis.Port, cfg.Redis.Prefix = "redis", 6379, "bad*:"
	cfg.S3.Host, cfg.S3.Bucket.Data = "s3", "demoapp-data"
	if err := saveAppServices("demoapp", cfg); err != nil {
		t.Fatal(err)
	}
	available := map[string]bool{}
	for _, b := range browserStatuses("demoapp") {
		available[b.ID] = b.Available
		if b.Available == (b.Reason != "") {
			t.Errorf("%+v", b)
		}
	}
	if got := fmt.Sprint(available); got != "map[data:true milvus:false postgres:true redis:false web:false]" {
		t.Error(got)
	}
}

func TestBrowseRoutes(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	selectTestApp(t, "demoapp")

	rec := httptest.NewRecorder()
	handleBrowse(rec, httptest.NewRequest(http.MethodGet, "/api/browse/view", nil))
	policy := rec.Header().Get("Content-Security-Policy")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "window.TV") || strings.Contains(rec.Body.String(), mcpBridgeMark) {
		t.Errorf("view: HTTP %d", rec.Code)
	}
	if !strings.Contains(policy, "sandbox allow-scripts") || strings.Contains(policy, "allow-same-origin") || !strings.Contains(policy, "default-src 'none'") {
		t.Errorf("policy: %s", policy)
	}
	if key, err := mcpViewKey(); err != nil || strings.Contains(rec.Body.String(), key) {
		t.Error("the panel does not need the key of the MCP views")
	}

	if code, answer := callBrowse(t, "demoapp", "services", "{}"); code != http.StatusOK || answer["result"] == nil {
		t.Errorf("services: %d %v", code, answer)
	}
	if code, answer := callBrowse(t, "demoapp", "pg_schema", "{}"); code != http.StatusOK || !strings.Contains(fmt.Sprint(answer["error"]), "launch it once") {
		t.Errorf("without services: %d %v", code, answer)
	}
	// The panel shows data: the rest belongs to the pages of the web UI.
	for _, name := range []string{"app_delete", "push_run", "app_variables_set", "code_write", "nothing"} {
		if code, _ := callBrowse(t, "demoapp", name, "{}"); code != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d", name, code)
		}
	}
	for _, app := range []string{"otherapp", "../demoapp", ""} {
		if code, _ := callBrowse(t, app, "services", "{}"); code != http.StatusNotFound {
			t.Errorf("app %q: HTTP %d", app, code)
		}
	}
	for target, method := range map[string]string{"/api/browse/view": http.MethodPost, "/api/browse/call": http.MethodGet} {
		rec := httptest.NewRecorder()
		handleBrowse(rec, httptest.NewRequest(method, target, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: HTTP %d", method, target, rec.Code)
		}
	}
}

func TestMCPWorkbench(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	root := selectTestApp(t, "demoapp")
	writeTree(t, root, map[string]string{"src/a.txt": "one", ".env": "OPS_PASSWORD=pw"})
	session := connectMCP(t)
	key, err := mcpViewKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &opsconfig.Config{}
	cfg.Postgres.URL = "postgresql://demoapp:s3cret-pw@127.0.0.1:1/demoapp"
	if err := saveAppServices("demoapp", cfg); err != nil {
		t.Fatal(err)
	}

	text, opened := callMCPData(t, session, "app_workbench", map[string]any{"tab": "postgres"})
	if opened["app"] != "demoapp" || opened["tab"] != "postgres" || strings.Contains(text, "s3cret-pw") {
		t.Errorf("app_workbench: %s", text)
	}
	if _, failed := callMCPTool(t, session, "app_workbench", map[string]any{"tab": "nothing"}); !failed {
		t.Error("an unknown tab was opened")
	}

	call := func(key, app, name string, arguments map[string]any) (string, bool, map[string]any) {
		t.Helper()
		if arguments == nil {
			arguments = map[string]any{}
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "view_call",
			Arguments: map[string]any{"key": key, "app": app, "name": name, "arguments": arguments}})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := result.StructuredContent.(map[string]any)
		return result.Content[0].(*mcp.TextContent).Text, result.IsError, data
	}
	for _, name := range []string{"pg_query", "code_read", "app_delete", "push_run"} {
		if text, failed, _ := call("wrong", "demoapp", name, nil); !failed || !strings.Contains(text, "only a view can do this") {
			t.Errorf("%s without the key: %s", name, text)
		}
	}
	text, _, data := call(key, "demoapp", "code_read", map[string]any{"path": "src/a.txt"})
	if data["text"] != "one" || text != "code_read: done, the data is for the view" {
		t.Errorf("code_read: %s %v", text, data)
	}
	if text, failed, _ := call(key, "demoapp", "code_read", map[string]any{"path": ".env"}); !failed || strings.Contains(text, "OPS_PASSWORD") {
		t.Errorf("a private file: %s", text)
	}
	if _, failed, _ := call(key, "demoapp", "code_write", map[string]any{"path": "src/a.txt", "content": "two"}); failed {
		t.Error("code_write failed")
	}
	if got, _ := os.ReadFile(filepath.Join(root, "src", "a.txt")); string(got) != "two" {
		t.Errorf("the file has %q", got)
	}
	if text, failed, _ := call(key, "demoapp", "pg_schema", nil); !failed || strings.Contains(text, "s3cret-pw") {
		t.Errorf("a service that does not answer: %s", text)
	}
	if _, failed, _ := call(key, "otherapp", "code_list", nil); !failed {
		t.Error("an app that does not exist was read")
	}
}

// ---------------------------------------------------------------------------
// The apps view
// ---------------------------------------------------------------------------

var appsViewRoutes = sync.OnceFunc(func() {
	http.HandleFunc("/api/repo", handleRepo)
	http.HandleFunc("/api/imports/", handleImports)
	http.HandleFunc("/api/publish/push", handlePublish)
})

func setupAppsView(t *testing.T) {
	t.Helper()
	setupMCP(t)
	appsViewRoutes()
	saved := mcpAppsJob
	mcpAppsJob = newMCPJob()
	t.Cleanup(func() { mcpAppsJob = saved })
}

func endOfAppsJob(t *testing.T) mcpJobState {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if job := mcpAppsJob.snapshot(true); job.State != "running" {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatal("the job does not end")
		}
	}
}

func TestDeleteAppFromView(t *testing.T) {
	installFakeOpsSession(t)
	setupAppsView(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.ensureApp("demoapp").OpenServerlessUser = userAdopted
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := deleteAppFromView(t.Context(), "demoapp", appDeleteArgs{Confirm: "other"}); err == nil {
		t.Error("deleted without a confirmation")
	}
	mcpPublish.mu.Lock()
	saved := mcpPublish.state
	mcpPublish.state = mcpJobState{State: "running", Kind: mcpJobPublish, App: "demoapp"}
	mcpPublish.mu.Unlock()
	if _, err := deleteAppFromView(t.Context(), "demoapp", appDeleteArgs{Confirm: "demoapp"}); err == nil {
		t.Error("deleted during a publish")
	}
	mcpPublish.mu.Lock()
	mcpPublish.state = saved
	mcpPublish.mu.Unlock()

	if _, err := deleteAppFromView(t.Context(), "demoapp", appDeleteArgs{Confirm: "demoapp"}); err != nil {
		t.Fatal(err)
	}
	if job := endOfAppsJob(t); job.State != "done" || !strings.Contains(fmt.Sprint(job.Result["message"]), "was kept") {
		t.Errorf("%+v", job)
	}
	for _, path := range []string{bare, workbench} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", path, err)
		}
	}
}

func TestPushFromView(t *testing.T) {
	installFakeOpsSession(t)
	setupAppsView(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	// Git finds the GitHub repository in a folder instead.
	github := filepath.Join(t.TempDir(), "owner", "demo.git")
	gitRun(t, settings.WorkspaceDir, "init", "--bare", "--initial-branch=main", github)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+filepath.ToSlash(filepath.Dir(filepath.Dir(github)))+"/.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "git@github.com:")
	writeTree(t, workbench, map[string]string{"notes.txt": "work\n"})

	if _, err := pushFromView(t.Context(), "demoapp", appPushArgs{Repo: "not a repo"}); err == nil {
		t.Error("an invalid repository was accepted")
	}
	if _, err := pushFromView(t.Context(), "demoapp", appPushArgs{Repo: "owner/demo", Message: "From the view"}); err != nil {
		t.Fatal(err)
	}
	if job := endOfAppsJob(t); job.State != "done" || job.Result["url"] != "https://github.com/owner/demo" {
		t.Fatalf("%+v", job)
	}
	for _, repo := range []string{bare, github} {
		if subject, err := gitOutput(repo, "log", "-1", "--format=%s", "main"); err != nil || subject != "From the view" {
			t.Errorf("%s: %q %v", repo, subject, err)
		}
	}
	if got := configuredProductionRepo("demoapp"); got != "owner/demo" {
		t.Errorf("the repository was not kept: %q", got)
	}
}

// The view tells that a variable has a default, never which one.
func TestAppVariablesDoNotShowTheDefault(t *testing.T) {
	installFakeOpsSession(t)
	setupAppsView(t)
	_, workbench := makeSavedApp(t, "demoapp")
	writeTree(t, workbench, map[string]string{".env.dist": "GREETING=?the-default\nNOTE=?\n"})
	got, err := appVariables(t.Context(), "demoapp", mcpNoArgs{})
	if err != nil {
		t.Fatal(err)
	}
	variables := got["variables"].([]appVariable)
	if len(variables) != 2 || !variables[0].Default || !variables[0].Set || !variables[1].Default || variables[1].Set ||
		variables[0].Pending || variables[1].Pending {
		t.Errorf("%+v", variables)
	}
	if text, _ := json.Marshal(got); strings.Contains(string(text), "the-default") {
		t.Errorf("%s", text)
	}
}

func TestAppVariablesHaveNoValues(t *testing.T) {
	installFakeOpsSession(t)
	setupAppsView(t)
	_, workbench := makeSavedApp(t, "demoapp")
	writeTree(t, workbench, map[string]string{".env.dist": "API_KEY=\n"})
	list := func() (string, bool) {
		t.Helper()
		got, err := appVariables(t.Context(), "demoapp", mcpNoArgs{})
		if err != nil {
			t.Fatal(err)
		}
		variables := got["variables"].([]appVariable)
		if len(variables) != 1 || variables[0].Name != "API_KEY" {
			t.Fatalf("%+v", variables)
		}
		text, _ := json.Marshal(got)
		return string(text), variables[0].Pending
	}
	if _, pending := list(); !pending {
		t.Error("a variable without a value is not pending")
	}
	if _, err := setAppVariables(t.Context(), "demoapp", appVariablesArgs{}); err == nil {
		t.Error("nothing was set")
	}
	if _, err := setAppVariables(t.Context(), "demoapp", appVariablesArgs{Values: map[string]string{"API_KEY": "s3cret-value"}}); err != nil {
		t.Fatal(err)
	}
	job := endOfAppsJob(t)
	if data, _ := json.Marshal(job); job.State != "done" || strings.Contains(string(data), "s3cret-value") {
		t.Errorf("%s", data)
	}
	if text, pending := list(); pending || strings.Contains(text, "s3cret-value") {
		t.Errorf("after the save: %s", text)
	}
}
