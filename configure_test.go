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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func TestWorkspaceConfigPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX file permissions")
	}
	originalWorkspace := settings.WorkspaceDir
	settings.WorkspaceDir = t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir = originalWorkspace })
	path := filepath.Join(settings.WorkspaceDir, "trustant.json")

	assertPrivate := func() {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0600 {
			t.Fatalf("workspace configuration mode = %04o, want 0600", mode)
		}
	}
	assertReadable := func(wantProvider string) {
		t.Helper()
		cfg, err := loadWorkspaceConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Provider != wantProvider {
			t.Fatalf("workspace provider = %q, want %q", cfg.Provider, wantProvider)
		}
	}

	assertReadable("")
	if err := saveWorkspaceConfig(&trustantConfig{Provider: "private"}); err != nil {
		t.Fatal(err)
	}
	assertPrivate()
	assertReadable("private")

	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	assertReadable("private")
	assertPrivate()

	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := saveWorkspaceConfig(&trustantConfig{Provider: "ollama"}); err != nil {
		t.Fatal(err)
	}
	assertPrivate()
	assertReadable("ollama")
}

func TestWorkspaceConfigConcurrentUpdates(t *testing.T) {
	isolateSharedWorkspace(t)
	if err := os.MkdirAll(settings.WorkbenchDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := saveWorkspaceConfig(&trustantConfig{Provider: "private", License: "fixture-license"}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.Open(filepath.Join(settings.WorkspaceDir, "trustant.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()

	rejected := errors.New("invalid update")
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.Provider = "rejected"
		return rejected
	}); !errors.Is(err, rejected) {
		t.Fatalf("rejected update returned %v", err)
	}

	const appCount = 16
	appName := func(i int) string { return fmt.Sprintf("fixtureapp%02d", i) }
	for i := range appCount {
		name := appName(i)
		if err := os.MkdirAll(filepath.Join(settings.WorkspaceDir, "workspace", name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	results := make(chan error, appCount+2)
	post := func(path, body string, handle http.HandlerFunc) error {
		rec := httptest.NewRecorder()
		handle(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			return fmt.Errorf("%s: status %d: %s", path, rec.Code, rec.Body)
		}
		return nil
	}
	for i := range appCount {
		go func() {
			name := appName(i)
			<-start
			results <- post("/api/appconfig/"+name, `{"vars":[{"name":"PORT","dev_value":"3000"}]}`, handleAppConfig)
		}()
	}
	go func() {
		<-start
		results <- post("/api/predefined-env", `{"vars":[{"name":"DB","value":"fixture"}]}`, handlePredefinedEnv)
	}()
	go func() {
		<-start
		results <- writeCurrentApp(appName(0))
	}()
	close(start)
	for range appCount + 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}

	cfg, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Provider != "private" || cfg.License != "fixture-license" ||
		cfg.Current != appName(0) || cfg.PredefinedEnv["DB"] != "fixture" {
		t.Error("a workspace setting was lost or a rejected change was saved")
	}
	for i := range appCount {
		name := appName(i)
		if app := cfg.Apps[name]; app == nil || app.Development["PORT"] != "3000" {
			t.Errorf("app update for %s was lost", name)
		}
	}
	var previous trustantConfig
	if err := json.NewDecoder(snapshot).Decode(&previous); err != nil {
		t.Fatal(err)
	}
	if previous.Provider != "private" || previous.Current != "" || len(previous.Apps) != 0 {
		t.Error("a save modified the already-open configuration instead of replacing it")
	}
}

func TestConfigurePiTestFailureLinePreservesOllamaAuthentication(t *testing.T) {
	got := configurePiTestFailureLine(testModelResult{
		AuthRequired: true,
		Warning:      "Unauthorized",
	})
	if got != configureAuthRequiredPrefix+"Unauthorized" {
		t.Fatalf("authentication failure lost its stream marker: %q", got)
	}

	got = configurePiTestFailureLine(testModelResult{Warning: "upstream unavailable"})
	if got != "ERROR: Pi model test failed: upstream unavailable" {
		t.Fatalf("ordinary failure should remain a generic error: %q", got)
	}
}

func TestConfigureStreamsOllamaAuthenticationBeforeWritingPiConfig(t *testing.T) {
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"qwen3.5:cloud"}]}`)
		case "/api/pull":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintln(w, `{"status":"success"}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"Unauthorized"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ollama.Close()

	originalWorkspace, originalEndpoint := settings.WorkspaceDir, settings.OllamaEndpoint
	settings.WorkspaceDir, settings.OllamaEndpoint = t.TempDir(), ollama.URL
	t.Cleanup(func() {
		settings.WorkspaceDir, settings.OllamaEndpoint = originalWorkspace, originalEndpoint
	})
	if err := saveWorkspaceConfig(&trustantConfig{
		Provider: "ollama",
		BaseURL:  "http://localhost:11434/v1",
		APIKey:   "dummy",
		Models: map[string]*ModelLimits{
			"qwen3.5:cloud": {MaxToken: 131072, MaxOutput: 32768},
		},
		Pi:  &piConfig{Default: "qwen3.5:cloud"},
		Git: &GitConfig{},
	}); err != nil {
		t.Fatalf("save test configuration: %s", err)
	}

	response := httptest.NewRecorder()
	handleConfigure(response, httptest.NewRequest(http.MethodGet, "/api/configure", nil))
	body := response.Body.String()
	if !strings.Contains(body, configureAuthRequiredPrefix+"Unauthorized") {
		t.Fatalf("configure stream did not preserve Ollama authentication: %q", body)
	}
	if strings.Contains(body, "ERROR: Pi model test failed") {
		t.Fatalf("Ollama authentication was collapsed into a generic error: %q", body)
	}
}

func TestPostConfigurationWritesPiConfigOnlyAfterSuccessfulProbe(t *testing.T) {
	piDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", piDir)
	origWorkspace := settings.WorkspaceDir
	settings.WorkspaceDir = t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir = origWorkspace })

	answerOK := false
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !answerOK {
			http.Error(w, `{"error":"model not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	t.Cleanup(stub.Close)

	post := func() *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{
			"provider": "trustant",
			"base_url": %q,
			"api_key": "aip_secret",
			"models": {"qwen3-coder:480b": {"maxToken": 131072, "maxOutput": 32768}},
			"pi": {"default": "qwen3-coder:480b"}
		}`, stub.URL)
		req := httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handleConfiguration(rec, req)
		return rec
	}

	if rec := post(); rec.Code != http.StatusOK {
		t.Fatalf("save should succeed when the probe fails, got %d: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(piDir, "models.json")); !os.IsNotExist(err) {
		t.Fatalf("failed probe must not write Pi config, stat err=%v", err)
	}

	answerOK = true
	if rec := post(); rec.Code != http.StatusOK {
		t.Fatalf("save failed: %d: %s", rec.Code, rec.Body)
	}
	for _, name := range []string{"models.json", "settings.json", "auth.json"} {
		if _, err := os.Stat(filepath.Join(piDir, name)); err != nil {
			t.Fatalf("%s not written after successful probe: %s", name, err)
		}
	}
}

func TestApihostFilePathFor(t *testing.T) {
	const home = "/home/dev"
	cases := []struct {
		name          string
		goos          string
		home          string
		appData       string
		xdgConfigHome string
		want          string
	}{
		{
			name: "darwin uses the macOS app support dir",
			goos: "darwin", home: home,
			want: filepath.Join(home, "Library", "Application Support", "Trustant", "apihost"),
		},
		{
			name: "windows uses APPDATA",
			goos: "windows", appData: `C:\Users\dev\AppData\Roaming`,
			want: filepath.Join(`C:\Users\dev\AppData\Roaming`, "Trustant", "apihost"),
		},
		{
			// start.sh writes this file natively on Linux; an empty result here
			// would make the server silently fall back to http://miniops.me.
			name: "linux defaults to ~/.config",
			goos: "linux", home: home,
			want: filepath.Join(home, ".config", "trustant", "apihost"),
		},
		{
			name: "linux honours XDG_CONFIG_HOME",
			goos: "linux", home: home, xdgConfigHome: "/custom/config",
			want: filepath.Join("/custom/config", "trustant", "apihost"),
		},
		{
			name: "linux without a resolvable home has no location",
			goos: "linux",
			want: "",
		},
		{
			name: "windows without APPDATA has no location",
			goos: "windows", home: home,
			want: "",
		},
		{
			name: "unsupported platform has no location",
			goos: "plan9", home: home,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := apihostFilePathFor(tc.goos, tc.home, tc.appData, tc.xdgConfigHome)
			if got != tc.want {
				t.Errorf("apihostFilePathFor(%q) = %q, want %q", tc.goos, got, tc.want)
			}
		})
	}
}

// An active saved Ollama instance owns the endpoint and hides the hand-typed
// host card, so Save & Configure must not demand a hostname from it.
func TestConfigurePageSkipsHostCheckForActiveOllamaInstance(t *testing.T) {
	page := readWebPage(t, "web/configure.html")
	start := strings.Index(page, "function validateOllamaHost()")
	if start < 0 {
		t.Fatal("validateOllamaHost is missing from configure.html")
	}
	body := page[start:]
	if end := strings.Index(body, "function setSaveStatus"); end > 0 {
		body = body[:end]
	}
	guard := strings.Index(body, "if (config.ollama_active) return null;")
	host := strings.Index(body, "ollamaHost')")
	if guard < 0 || host < 0 || guard > host {
		t.Fatal("validateOllamaHost must return early for an active instance before reading the host field")
	}
}

func TestConfigureStopsOnPullError(t *testing.T) {
	for message, want := range map[string]string{
		"file does not exist":                 "ERROR: Failed to pull missing: file does not exist",
		"you must be signed in: unauthorized": configureAuthRequiredPrefix + "you must be signed in: unauthorized",
	} {
		originalWorkspace, originalEndpoint := settings.WorkspaceDir, settings.OllamaEndpoint
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/tags":
				fmt.Fprint(w, `{"models":[]}`)
			case "/api/pull":
				fmt.Fprintf(w, "{\"status\":\"pulling manifest\"}\n{\"error\":%q}\n", message)
			default:
				fmt.Fprint(w, `{"data":[]}`)
			}
		}))
		settings.WorkspaceDir, settings.OllamaEndpoint = t.TempDir(), server.URL
		if err := saveWorkspaceConfig(&trustantConfig{Provider: "ollama", BaseURL: "http://localhost:11434/v1", APIKey: "dummy",
			Models: map[string]*ModelLimits{"missing": {}}, Git: &GitConfig{}}); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		handleConfigure(rec, httptest.NewRequest(http.MethodGet, "/api/configure", nil))
		server.Close()
		settings.WorkspaceDir, settings.OllamaEndpoint = originalWorkspace, originalEndpoint
		if body := rec.Body.String(); !strings.Contains(body, want) || strings.Contains(body, "missing pulled") {
			t.Errorf("stream = %s\nwant %q and no success", body, want)
		}
	}
}

// Two saves in a row: the first selection answers its probe last, and must not
// replace what the second save wrote for Pi.
func TestLateProbeDoesNotOverwriteNewerConfiguration(t *testing.T) {
	originalWorkspace, originalWorkbench := settings.WorkspaceDir, settings.WorkbenchDir
	settings.WorkspaceDir, settings.WorkbenchDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir, settings.WorkbenchDir = originalWorkspace, originalWorkbench })
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)

	started, release := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), `"model":"slow"`) {
			started <- struct{}{}
			<-release
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer server.Close()
	post := func(model string) string {
		rec := httptest.NewRecorder()
		handleConfiguration(rec, httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(fmt.Sprintf(
			`{"provider":"private","base_url":"%s/v1","api_key":"key-%s","models":{"slow":{},"fast":{}},"pi":{"default":"%s"}}`,
			server.URL, model, model))))
		return rec.Body.String()
	}

	slow := make(chan string, 1)
	go func() { slow <- post("slow") }()
	<-started
	fast := post("fast")
	close(release)
	late := <-slow

	if !strings.Contains(fast, `"ok":true`) {
		t.Fatalf("second save = %s", fast)
	}
	if !strings.Contains(late, `"ok":false`) || !strings.Contains(late, errPiConfigSuperseded.Error()) {
		t.Fatalf("late save = %s, want it reported as superseded", late)
	}
	settings, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil || !strings.Contains(string(settings), "fast") || strings.Contains(string(settings), "slow") {
		t.Fatalf("Pi settings = %s (%v), want the second selection", settings, err)
	}
}
