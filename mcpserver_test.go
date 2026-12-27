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
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/settings"
)

var (
	mcpTestToken  = strings.Repeat("a", 40)
	mcpOtherToken = strings.Repeat("b", 40)
)

// setupMCP isolates the state of the MCP server. Preparing an app is instant.
func setupMCP(t *testing.T) {
	t.Helper()
	tokens, initializer, deploys, auth := mcpTokens, mcpInit, mcpDeploys, hostAuth
	t.Cleanup(func() { mcpTokens, mcpInit, mcpDeploys, hostAuth = tokens, initializer, deploys, auth })
	proxies := mcpProxies
	t.Cleanup(func() { stopMCPProxies(); mcpProxies = proxies })
	mcpProxies = newMCPProxyManager()
	mcpTokens = &mcpTokenStore{}
	mcpDeploys = &mcpDeployer{records: map[string]map[string]deployRecord{}}
	mcpInit = newMCPInitializer(func(context.Context, string, func(string)) (string, error) { return "", nil })
	hostAuth = nil
}

// stopMCPProxies waits for the sync a request left in the background: it reads the
// state the end of a test puts back.
func stopMCPProxies() {
	mcpProxies.syncing.Lock()
	defer mcpProxies.syncing.Unlock()
	mcpProxies.stop()
}

func serveMCP(method, target, body, bearer string, handler http.HandlerFunc) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func putMCPToken(token, bearer string) int {
	return serveMCP(http.MethodPut, "/api/v1/token", `{"token":"`+token+`"}`, bearer, handleMCPToken).Code
}

type bearerTransport string

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(req)
}

// connectMCP is an agent connected to /mcp.
func connectMCP(t *testing.T) *mcp.ClientSession {
	t.Helper()
	if code := putMCPToken(mcpTestToken, ""); code != http.StatusOK {
		t.Fatalf("PUT token: HTTP %d", code)
	}
	server := httptest.NewServer(http.HandlerFunc(handleMCP))
	t.Cleanup(server.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: server.URL, HTTPClient: &http.Client{Transport: bearerTransport(mcpTestToken)}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func callMCPTool(t *testing.T, session *mcp.ClientSession, name string, arguments any) (text string, failed bool) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result.Content[0].(*mcp.TextContent).Text, result.IsError
}

// selectTestApp makes app the current one, ready, with a workbench.
func selectTestApp(t *testing.T, app string) (root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(settings.WorkspaceDir, "workspace", app), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, settings.WorkspaceDir, "init", "--bare", "--initial-branch=main", filepath.Join(settings.WorkspaceDir, "workspace", app))
	makeWorkbench(t, app)
	if _, err := selectMCPApp(app); err != nil {
		t.Fatal(err)
	}
	if _, err := mcpInit.ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	root, err := mcpAppRoot(app)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, content)
	}
}

// --- token and endpoint ----------------------------------------------------

func TestMCPTokenStore(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	first, err := mcpTokens.current()
	if err != nil || !mcpTokenPattern.MatchString(first) {
		t.Fatalf("no random token: %q %v", first, err)
	}
	if info, err := os.Stat(mcpTokenPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", info, err)
	}
	if err := os.WriteFile(mcpTokenPath(), []byte(mcpOtherToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(mcpTokenPath(), later, later); err != nil {
		t.Fatal(err)
	}
	if got, _ := mcpTokens.current(); got != mcpOtherToken {
		t.Fatal("an edited token file was not read again")
	}

	rec := serveMCP(http.MethodGet, "/api/v1/token", "", "", handleMCPToken)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), mcpOtherToken) ||
		!strings.Contains(rec.Body.String(), mcpTokenFingerprint(mcpOtherToken)) {
		t.Fatalf("GET token: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{"", "short", strings.Repeat("a", 31), strings.Repeat("a", 257), strings.Repeat("a", 40) + "$"} {
		if code := putMCPToken(bad, ""); code != http.StatusBadRequest {
			t.Errorf("PUT %q: HTTP %d", bad, code)
		}
	}
}

func TestMCPNeedsTheBearerToken(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	if code := putMCPToken(mcpTestToken, ""); code != http.StatusOK {
		t.Fatalf("HTTP %d", code)
	}
	for _, bearer := range []string{"", mcpOtherToken} {
		for target, handler := range map[string]http.HandlerFunc{"/mcp": handleMCP, "/api/v1/init": handleMCPInit} {
			rec := serveMCP(http.MethodPost, target, "{}", bearer, handler)
			if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("%s with %q: HTTP %d", target, bearer, rec.Code)
			}
		}
	}
	rec := serveMCP(http.MethodPost, "/api/v1/init", "", mcpTestToken, handleMCPInit)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "apps_list") {
		t.Errorf("init without an app: %d %s", rec.Code, rec.Body)
	}
}

// With local login on, the paths stay reachable without a browser session but
// only who knows the token, or is signed in, can replace it.
func TestMCPTokenWithLocalLogin(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	hostAuth = testAuthManager()
	mux := http.NewServeMux()
	hostAuth.registerRoutes(mux)
	mux.HandleFunc("/api/v1/token", handleMCPToken)
	mux.HandleFunc("/mcp", handleMCP)
	handler := hostAuth.middleware(mux)
	put := func(token string, edit func(*http.Request)) int {
		req := authRequest(http.MethodPut, "http://trustant.example.test/api/v1/token", []byte(`{"token":"`+token+`"}`))
		req.Header.Del("Origin")
		edit(req)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := put(mcpTestToken, func(*http.Request) {}); code != http.StatusUnauthorized {
		t.Fatalf("anonymous PUT: HTTP %d", code)
	}
	cookie, csrf := loginForTest(t, handler, "admin", "correct horse")
	signedIn := func(r *http.Request) { r.AddCookie(cookie); r.Header.Set("Origin", "http://trustant.example.test") }
	if code := put(mcpTestToken, signedIn); code == http.StatusOK {
		t.Fatal("a session without its CSRF token replaced the token")
	}
	if code := put(mcpTestToken, func(r *http.Request) { signedIn(r); r.Header.Set(authCSRFHeader, csrf) }); code != http.StatusOK {
		t.Fatalf("signed-in PUT: HTTP %d", code)
	}
	if code := put(mcpOtherToken, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+mcpTestToken) }); code != http.StatusOK {
		t.Fatalf("PUT with the current token: HTTP %d", code)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, authRequest(http.MethodPost, "http://trustant.example.test/mcp", []byte("{}")))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("/mcp must ask for its own token: HTTP %d", rec.Code)
	}
}

func TestMCPNewTokenClosesSessions(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	session := connectMCP(t)
	if code := putMCPToken(mcpOtherToken, ""); code != http.StatusOK {
		t.Fatalf("HTTP %d", code)
	}
	server, _ := mcpEndpoint()
	for range server.Sessions() {
		t.Fatal("a session outlived its token")
	}
	if _, err := session.ListTools(t.Context(), nil); err == nil {
		t.Fatal("the old token still works")
	}
}

func TestMCPServerSurface(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	session := connectMCP(t)
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
	}
	slices.Sort(names)
	want := []string{"action_deploy", "action_invoke", "action_list", "app_bundle", "app_create", "app_fetch", "app_publish", "app_save",
		"app_select", "app_show", "app_status", "app_version", "app_workbench", "apps_catalog", "apps_list", "apps_progress", "files_delete", "files_list", "files_read",
		"files_search", "files_write", "license_set", "publish_progress", "publish_provision", "publish_run", "publish_state", "publish_status", "view_call"}
	if !slices.Equal(names, want) {
		t.Errorf("tools %v", names)
	}

	if text, failed := callMCPTool(t, session, "files_list", nil); !failed || !strings.Contains(text, "app_select") {
		t.Errorf("without an app: %s", text)
	}
	root := selectTestApp(t, "demoapp")
	writeTree(t, root, map[string]string{"AGENTS.md": "agents here", ".agents/skills/one/SKILL.md": "skill one"})
	for uri, want := range map[string]string{
		"trustant://instructions/openserverless": openserverlessInstructionsMd,
		"trustant://instructions/contract":       openserverlessContractMd,
		"trustant://instructions/app-agents":     appAgentsMd,
		"trustant://app/agents":                  "agents here",
		"trustant://app/skills/one":              "skill one",
	} {
		result, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
		if err != nil || result.Contents[0].Text != want {
			t.Errorf("%s: %v", uri, err)
		}
	}
	for _, uri := range []string{"trustant://app/skills/none", "trustant://app/skills/..%2F..%2F.env"} {
		if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err == nil {
			t.Errorf("%s was served", uri)
		}
	}
	prompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "build_fullstack_app", Arguments: map[string]string{"goal": "a guest book"}})
	if err != nil || !strings.Contains(prompt.Messages[0].Content.(*mcp.TextContent).Text, "a guest book") {
		t.Errorf("prompt: %v", err)
	}
	if text, _ := callMCPTool(t, session, "app_status", nil); !strings.Contains(text, `"state": "ready"`) {
		t.Errorf("status: %s", text)
	}
}

// --- files -------------------------------------------------------------------

func TestMCPFiles(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	root := selectTestApp(t, "demoapp")
	writeTree(t, root, map[string]string{
		"src/app.ts": "one\ntwo\nthree\n", ".env": "SECRET=needle", ".env.dist": "SECRET=", "packages/v1/.env": "KEY=needle",
		"node_modules/x/index.js": "needle", ".git/config": "needle", "docs/a.md": "a needle here",
	})

	list, err := mcpListFiles(root, mcpListArgs{Recursive: true})
	listed, _ := json.Marshal(list)
	if err != nil || !strings.Contains(string(listed), "src/app.ts") || strings.Contains(string(listed), "node_modules/x") || strings.Contains(string(listed), ".git/config") {
		t.Errorf("list: %v %s", err, listed)
	}
	if text, err := mcpReadFile(root, mcpReadArgs{Path: "src/app.ts", Offset: 2, Limit: 1}); err != nil || text != "two\n" {
		t.Errorf("read lines: %q %v", text, err)
	}
	if text, err := mcpReadFile(root, mcpReadArgs{Path: "src/app.ts", Offset: 99}); err != nil || text != "" {
		t.Errorf("read past the end: %q %v", text, err)
	}
	found, err := mcpSearchFiles(t.Context(), root, mcpSearchArgs{Pattern: "needle"})
	matches := found.(map[string]any)["matches"].([]string)
	if err != nil || !slices.Equal(matches, []string{"docs/a.md:1: a needle here"}) {
		t.Errorf("search: %v %v", err, matches)
	}
	if _, err := mcpSearchFiles(t.Context(), root, mcpSearchArgs{Pattern: "(", Regex: true}); err == nil {
		t.Error("an invalid regex was accepted")
	}

	binary := []byte{0, 1, 2, 255}
	if _, size, err := mcpWriteFile(root, mcpWriteArgs{Path: "public/new/a.bin", Content: base64.StdEncoding.EncodeToString(binary), Base64: true}); err != nil || size != 4 {
		t.Fatalf("write binary: %d %v", size, err)
	}
	if got, err := mcpReadFile(root, mcpReadArgs{Path: "public/new/a.bin"}); err != nil || got.(map[string]any)["base64"] != base64.StdEncoding.EncodeToString(binary) {
		t.Errorf("read binary: %v %v", got, err)
	}
	if _, _, err := mcpWriteFile(root, mcpWriteArgs{Path: "big", Content: strings.Repeat("a", mcpMaxFileSize+1)}); err == nil {
		t.Error("a too large file was written")
	}
	if _, err := mcpDeleteFile(root, mcpDeleteArgs{Path: "public"}); err == nil {
		t.Error("a full folder was deleted without recursive")
	}
	if _, err := mcpDeleteFile(root, mcpDeleteArgs{Path: "public", Recursive: true}); err != nil {
		t.Error(err)
	}
}

func TestMCPFilesAreConfined(t *testing.T) {
	base := isolateSharedWorkspace(t)
	setupMCP(t)
	root := selectTestApp(t, "demoapp")
	outside := filepath.Join(base, "outside")
	writeTree(t, base, map[string]string{"outside/secret.txt": "secret"})
	writeTree(t, root, map[string]string{".env": "KEY=1", ".git/config": "x", "src/a.ts": "a"})
	for name, target := range map[string]string{"out": outside, "git": ".git", "settings": ".env", "dangling": filepath.Join(outside, "new.txt")} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := exec.Command("mkfifo", filepath.Join(root, "pipe")).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v %s", err, output)
	}

	for _, path := range []string{"../outside/secret.txt", outside + "/secret.txt", "out/secret.txt", "src/../../outside/secret.txt",
		".env", ".ENV", "src/.env.local", "settings", ".git/config", "git/config", "pipe", "", "src"} {
		if got, err := mcpReadFile(root, mcpReadArgs{Path: path}); err == nil {
			t.Errorf("read %q: %v", path, got)
		}
	}
	for _, path := range []string{"../x", "out/secret.txt", "out/new/x", "dangling", ".env", ".git/hooks/post-commit", "git/hooks/post-commit",
		"node_modules/x.js", ".mcp.json", "CLAUDE.md", "claude.md", ".claude/settings.json", "settings", "pipe", "", "src"} {
		if _, _, err := mcpWriteFile(root, mcpWriteArgs{Path: path, Content: "x"}); err == nil {
			t.Errorf("wrote %q", path)
		}
	}
	for _, path := range []string{"", ".", "src/..", "../outside", "out/secret.txt", "git/config", ".git", ".env", "AGENTS.md", ".gitignore", "none"} {
		if _, err := mcpDeleteFile(root, mcpDeleteArgs{Path: path, Recursive: true}); err == nil {
			t.Errorf("deleted %q", path)
		}
	}
	for _, path := range []string{"../outside", "out"} {
		if got, err := mcpListFiles(root, mcpListArgs{Path: path}); err == nil {
			t.Errorf("listed %q: %v", path, got)
		}
		if got, err := mcpSearchFiles(t.Context(), root, mcpSearchArgs{Pattern: "secret", Path: path}); err == nil {
			t.Errorf("searched %q: %v", path, got)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(outside, "secret.txt")); string(data) != "secret" {
		t.Error("a file outside the app changed")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Error("a file was created outside the app")
	}
}

func TestMCPWriteKeepsTheManagedBlocks(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	root := selectTestApp(t, "demoapp")
	for name, merge := range map[string]func(string) string{"AGENTS.md": mergeManagedAppAgents, ".gitignore": mergeManagedGitignore} {
		if _, _, err := mcpWriteFile(root, mcpWriteArgs{Path: name, Content: "mine\n"}); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(root, name))
		if string(data) != merge("mine\n") || !strings.Contains(string(data), "mine") {
			t.Errorf("%s: %s", name, data)
		}
	}
}

// --- apps --------------------------------------------------------------------

func TestMCPCurrentApp(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	if _, err := selectMCPApp("missingapp"); err == nil {
		t.Error("a missing app was selected")
	}
	if _, err := selectMCPApp("../outside"); err == nil {
		t.Error("an invalid name was selected")
	}
	selectTestApp(t, "demoapp")
	if mcpApp() != "demoapp" {
		t.Fatalf("current app %q", mcpApp())
	}

	// Saving the settings in the web UI must not lose it.
	rec := httptest.NewRecorder()
	handleConfiguration(rec, httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(`{}`)))
	if mcpApp() != "demoapp" {
		t.Errorf("the settings dropped the current app (HTTP %d)", rec.Code)
	}

	if err := os.RemoveAll(filepath.Join(settings.WorkspaceDir, "workspace", "demoapp")); err != nil {
		t.Fatal(err)
	}
	if mcpApp() != "" {
		t.Error("a deleted app is still current")
	}
}

func TestMCPCreateBody(t *testing.T) {
	startersCache.Lock()
	list, applications, fetched := startersCache.list, startersCache.applications, startersCache.fetchedAt
	startersCache.list = []starter{{Name: "Other", Repo: "some/other", Templates: "some/templates"}}
	startersCache.applications = map[string][]application{"Demo": {{Name: "chat", Title: "Chat App", Repo: "some/chat"}}}
	startersCache.fetchedAt = time.Now()
	startersCache.Unlock()
	t.Cleanup(func() {
		startersCache.Lock()
		startersCache.list, startersCache.applications, startersCache.fetchedAt = list, applications, fetched
		startersCache.Unlock()
	})
	for _, test := range []struct {
		in   mcpCreateArgs
		repo string
	}{
		{mcpCreateArgs{}, mcpDefaultStarter.Repo},
		{mcpCreateArgs{Starter: "other"}, "some/other"},
		{mcpCreateArgs{Starter: "some/other"}, "some/other"},
		{mcpCreateArgs{Template: "chat app"}, "some/chat"},
		{mcpCreateArgs{Template: "none"}, ""},
		{mcpCreateArgs{Starter: "none"}, ""},
		{mcpCreateArgs{Starter: "other", Template: "chat"}, ""},
	} {
		body, err := mcpCreateBody(test.in)
		if (err == nil) != (test.repo != "") || (err == nil && body["repo"] != test.repo) {
			t.Errorf("%+v: %v %v", test.in, body, err)
		}
	}
	if _, err := createMCPApp(t.Context(), mcpCreateArgs{Name: "no"}); err == nil {
		t.Error("an invalid name was accepted")
	}
}

// --- preparing the app -------------------------------------------------------

func TestMCPInit(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	for _, app := range []string{"firstapp", "secondapp"} {
		gitRun(t, settings.WorkspaceDir, "init", "--bare", filepath.Join(settings.WorkspaceDir, "workspace", app))
		makeWorkbench(t, app)
	}
	release := make(chan error)
	mcpInit = newMCPInitializer(func(ctx context.Context, app string, progress func(string)) (string, error) {
		progress("working on " + app)
		select {
		case err := <-release:
			return "a warning", err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	mcpInit.wait = 50 * time.Millisecond

	if _, err := mcpInit.ready(t.Context()); !errors.Is(err, errNoMCPApp) {
		t.Fatalf("no app: %v", err)
	}
	if state, err := selectMCPApp("firstapp"); err != nil || state.State != mcpInitializing {
		t.Fatalf("%+v %v", state, err)
	}
	if _, err := mcpInit.ready(t.Context()); err == nil || !strings.Contains(err.Error(), "still initializing (working on firstapp)") {
		t.Fatalf("a call must not wait forever: %v", err)
	}

	// A failure is reported, and the next call tries again.
	mcpInit.wait = 10 * time.Second
	result := make(chan error, 1)
	wait := func() { go func() { _, err := mcpInit.ready(t.Context()); result <- err }() }
	wait()
	time.Sleep(200 * time.Millisecond) // the call is waiting
	release <- errors.New("no login")
	if err := <-result; err == nil || !strings.Contains(err.Error(), "no login") {
		t.Fatalf("failure: %v", err)
	}
	wait()
	release <- nil
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if state := mcpInit.snapshot(); state.State != mcpReady || state.Message != "a warning" {
		t.Fatalf("%+v", state)
	}

	// A workbench made again is not the one that was prepared.
	if err := os.Rename(filepath.Join(settings.WorkbenchDir, "firstapp"), filepath.Join(settings.WorkbenchDir, "old")); err != nil {
		t.Fatal(err)
	}
	makeWorkbench(t, "firstapp")
	if state := mcpInit.snapshot(); state.State != mcpIdle {
		t.Fatalf("%+v", state)
	}

	// Choosing another app ends the wait for the first one, never with its result.
	mcpInit.start("firstapp")
	wait()
	time.Sleep(200 * time.Millisecond)
	if _, err := selectMCPApp("secondapp"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || !strings.Contains(err.Error(), "secondapp") {
		t.Fatalf("superseded: %v", err)
	}
	release <- nil
	if app, err := mcpInit.ready(t.Context()); err != nil || app != "secondapp" {
		t.Fatalf("%s %v", app, err)
	}
}

// An app is prepared once, also when the preparation ends just as a call looks at
// its state. The calls keep coming while it ends, to meet that moment.
func TestMCPInitReadyPreparesOnce(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	selectTestApp(t, "demoapp")
	for round := range 300 {
		var prepared atomic.Int32
		release := make(chan struct{})
		mcpInit = newMCPInitializer(func(context.Context, string, func(string)) (string, error) {
			prepared.Add(1)
			<-release
			return "", nil
		})
		mcpInit.start("demoapp")
		var calls sync.WaitGroup
		for call := range 32 {
			calls.Go(func() {
				if call == 16 {
					close(release)
				}
				if _, err := mcpInit.ready(t.Context()); err != nil {
					t.Error(err)
				}
			})
		}
		calls.Wait()
		if n := prepared.Load(); n != 1 {
			t.Fatalf("round %d: prepared %d times", round, n)
		}
	}
}

// --- functions ---------------------------------------------------------------

func TestMCPActionPaths(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"packages/v1/hello.py": "", "packages/v1/notes.txt": "", "packages/v1/.hidden.py": "", "packages/v1/multi/__main__.py": "",
		"packages/v1/multi/lib/a.py": "", "packages/v1/empty/lib.py": "", "packages/v2/web.js": "", "packages/top.py": "", "src/a.js": "",
	})
	all := listActions(root)
	if want := []string{"packages/v1/hello.py", "packages/v1/multi", "packages/v2/web.js"}; !slices.Equal(all, want) {
		t.Fatalf("actions %v", all)
	}
	for rel, want := range map[string]string{
		"src/a.js": "", "packages/v1/hello.py": "packages/v1/hello.py", "packages/v1/multi/lib/a.py": "packages/v1/multi",
		"packages/v1/.env": "packages/v1/hello.py packages/v1/multi", "packages/.env": strings.Join(all, " "), "packages/v2": "packages/v2/web.js",
	} {
		if got := strings.Join(affectedActions(all, rel), " "); got != want {
			t.Errorf("%s concerns %q, want %q", rel, got, want)
		}
	}
	for argument, want := range map[string]int{"v1/hello": 1, "packages/v1/hello.py": 1, "v1": 2, "/v1/multi/": 1, "v1/none": 0, "": 0} {
		if got, err := resolveActions(root, argument); len(got) != want || (err == nil) != (want > 0) {
			t.Errorf("%q: %v %v", argument, got, err)
		}
	}
	for _, action := range []string{"packages/v1/a;id.py", "packages/$(id)/a.py", "packages/v1/a b.py", "packages/v1/-rf"} {
		if checkActionNames([]string{action}) == nil {
			t.Errorf("%s would reach a shell", action)
		}
	}
}

func TestMCPWriteDeploysTheFunction(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	setupMCP(t)
	root := selectTestApp(t, "demoapp")
	makeWorkbench(t, "editapp")
	if err := writeCurrentApp("editapp"); err != nil {
		t.Fatal(err)
	}
	setDevelopmentSession(t, "editapp")
	writeTree(t, root, map[string]string{".env": "OPS_USER=demoapp\nOPS_APIHOST=http://dev.example.test\n"})
	session := connectMCP(t)
	const login = "login demoapp@http://dev.example.test\n"
	const back = "login editapp@http://dev.example.test\n"
	step := func(tool string, arguments map[string]any, wantFailed bool, wantText, wantOps string) {
		t.Helper()
		if err := os.RemoveAll(opsLog); err != nil {
			t.Fatal(err)
		}
		text, failed := callMCPTool(t, session, tool, arguments)
		if failed != wantFailed || !strings.Contains(text, wantText) {
			t.Errorf("%s %v: failed=%v %s", tool, arguments, failed, text)
		}
		if got := readOpsLog(t, opsLog); got != wantOps {
			t.Errorf("%s %v ran:\n%swant:\n%s", tool, arguments, got, wantOps)
		}
	}
	deploy := func(action string) string {
		return login + "demoapp@http://dev.example.test ide deploy " + action + "\n" + back
	}

	step("files_write", map[string]any{"path": "src/app.ts", "content": "x"}, false, "wrote src/app.ts", "")
	step("files_write", map[string]any{"path": "packages/v1/hello.py", "content": "x"}, false,
		"deployed v1/hello at http://demoapp.dev.example.test/api/my/v1/hello", deploy("packages/v1/hello.py"))
	step("files_write", map[string]any{"path": "packages/v1/multi/lib.py", "content": "x"}, false, "nothing to deploy yet", "")
	step("files_write", map[string]any{"path": "packages/v1/multi/__main__.py", "content": "x", "deploy": false}, false, "wrote", "")
	step("action_list", nil, false, `"changed_since": true`, "")
	step("action_deploy", map[string]any{"action": "v1/multi"}, false, "deployed v1/multi", deploy("packages/v1/multi"))
	if text, _ := callMCPTool(t, session, "action_list", nil); strings.Contains(text, `"changed_since": true`) {
		t.Errorf("still changed after the deploy: %s", text)
	}

	// The real command prints a refused action and exits with 0.
	t.Setenv("DEPLOY_HOOK", "echo '❌ refused by the server'")
	step("files_write", map[string]any{"path": "packages/v1/hello.py", "content": "y"}, true, "refused by the server", deploy("packages/v1/hello.py"))
	if data, _ := os.ReadFile(filepath.Join(root, "packages/v1/hello.py")); string(data) != "y" {
		t.Error("the file must stay written when its deploy fails")
	}
	t.Setenv("DEPLOY_HOOK", "")

	step("files_delete", map[string]any{"path": "packages/v1/multi/lib.py"}, false, "deployed v1/multi", deploy("packages/v1/multi"))
	step("files_delete", map[string]any{"path": "packages/v1/multi", "recursive": true}, false, "undeployed v1/multi",
		login+"demoapp@http://dev.example.test action delete v1/multi\n"+back)

	t.Setenv("FAIL_LOGIN_USER", "demoapp")
	step("action_deploy", map[string]any{"action": "v1/hello"}, true, "login", back)
}

func TestMCPSave(t *testing.T) {
	installFakeOpsSession(t)
	setupMCP(t)
	_, root := makeSavedApp(t, "demoapp")
	if err := os.Remove(getCurrentFile()); err != nil {
		t.Fatal(err)
	}
	if _, err := selectMCPApp("demoapp"); err != nil {
		t.Fatal(err)
	}
	setDevelopmentSession(t, "demoapp")
	session := connectMCP(t)
	save := func(wantFailed bool, want string) {
		t.Helper()
		if text, failed := callMCPTool(t, session, "app_save", nil); failed != wantFailed || !strings.Contains(text, want) {
			t.Errorf("failed=%v %s", failed, text)
		}
	}
	isDeployed := func(want bool) {
		t.Helper()
		if _, ok := mcpDeploys.get("demoapp", "packages/v1/hello.py"); ok != want {
			t.Errorf("recorded as deployed: %v", ok)
		}
	}
	writeTree(t, root, map[string]string{"packages/v1/hello.py": "one"})
	t.Setenv("DEPLOY_HOOK", "echo '❌ cannot deploy'")
	save(true, "the changes are saved, but not every function was deployed")
	isDeployed(false)
	if clean, ahead := gitStatusOf(t, "demoapp"); !clean || ahead != 0 {
		t.Errorf("not saved: clean=%v ahead=%d", clean, ahead)
	}
	save(false, "nothing to save")
	isDeployed(false)
	t.Setenv("DEPLOY_HOOK", "")
	writeTree(t, root, map[string]string{"packages/v1/hello.py": "two"})
	save(false, "committed and deployed")
	isDeployed(true)
}

// The page the app serves and the one app_show builds are told apart: after a
// save only the second can be behind (#94).
func TestMCPStatusOfTheFrontend(t *testing.T) {
	installFakeOpsSession(t)
	setupMCP(t)
	fakeFrontendBuild(t)
	saved := publishedPages
	publishedPages = &pagePublisher{pages: map[string]publishedPage{}}
	t.Cleanup(func() { publishedPages = saved })
	_, root := makeSavedApp(t, "demoapp")
	if err := os.Remove(getCurrentFile()); err != nil {
		t.Fatal(err)
	}
	if _, err := selectMCPApp("demoapp"); err != nil {
		t.Fatal(err)
	}
	setDevelopmentSession(t, "demoapp")
	session := connectMCP(t)
	expect := func(moment string, wantChanged any, wantStale bool) {
		t.Helper()
		text, failed := callMCPTool(t, session, "app_status", nil)
		var status struct {
			Frontend struct {
				Published map[string]any `json:"published"`
				AppShow   map[string]any `json:"app_show"`
			} `json:"frontend"`
		}
		if err := json.Unmarshal([]byte(text), &status); err != nil || failed {
			t.Fatalf("%s: %v %s", moment, err, text)
		}
		if got := status.Frontend.Published["changed_since"]; got != wantChanged {
			t.Errorf("%s: published changed_since = %v, want %v", moment, got, wantChanged)
		}
		if got := status.Frontend.AppShow["stale"]; got != wantStale {
			t.Errorf("%s: app_show stale = %v, want %v", moment, got, wantStale)
		}
	}
	save := func() {
		t.Helper()
		if text, failed := callMCPTool(t, session, "app_save", nil); failed {
			t.Fatal(text)
		}
	}
	// As the real command, every deploy writes in the app the page it builds and
	// its record.
	writeTree(t, root, map[string]string{"package.json": `{"openserverless":{"deploy":"npm run build"}}`})
	t.Setenv("DEPLOY_HOOK", "sleep 0.05; mkdir -p .ops web && date > .ops/deployment.json && date > web/index.html")

	changeSource(t, root, "src/main.js", "one")
	expect("before any deploy", nil, true)
	save()
	expect("after the save", false, true)
	if text, failed := callMCPTool(t, session, "app_show", nil); failed {
		t.Fatal(text)
	}
	expect("after app_show", false, false)
	changeSource(t, root, "packages/v1/hello.py", "x")
	time.Sleep(20 * time.Millisecond)
	save()
	writeTree(t, root, map[string]string{"AGENTS.md": "x", ".mcp.json": "{}"})
	expect("after the save of a function", false, false)
	changeSource(t, root, "src/main.js", "two")
	expect("after a change", true, true)
	t.Setenv("DEPLOY_HOOK", "exit 1")
	if text, failed := callMCPTool(t, session, "app_save", nil); !failed {
		t.Fatal(text)
	}
	expect("after a failed deploy", true, true)
}

func TestMCPPendingChanges(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	root := selectTestApp(t, "demoapp")
	writeTree(t, root, map[string]string{"packages/v1/one.py": "", "packages/v1/two.py": ""})
	sources := readActionSources(root)
	one, two := "packages/v1/one.py", "packages/v1/two.py"
	if !mcpPendingChanges("demoapp", root, sources, []string{one}) {
		t.Error("the change of two would be lost")
	}
	if mcpPendingChanges("demoapp", root, sources, []string{one, two}) {
		t.Error("nothing is left to deploy")
	}
	mcpDeploys.record("demoapp", root, two)
	if mcpPendingChanges("demoapp", root, sources, []string{one}) {
		t.Error("two was already deployed")
	}
}

func TestMCPInvoke(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.String()
		switch r.URL.Path {
		case "/api/my/v1/redirect":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/api/my/v1/large":
			w.Write(make([]byte, mcpMaxInvokeBody+10))
		default:
			w.Write([]byte("hi"))
		}
	}))
	defer server.Close()
	root := selectTestApp(t, "demoapp")
	writeTree(t, root, map[string]string{".env": "OPS_HOST=" + server.URL + "\n"})

	result, err := invokeAction(t.Context(), "demoapp", mcpInvokeArgs{Action: "v1/hello", Query: "name=Ada&x=1"})
	if err != nil || result.Body != "hi" || got != "GET /api/my/v1/hello?name=Ada&x=1" {
		t.Errorf("%+v %v %s", result, err, got)
	}
	if _, err := invokeAction(t.Context(), "demoapp", mcpInvokeArgs{Action: "packages/v1/hello.py", Body: "{}"}); err != nil || got != "POST /api/my/v1/hello" {
		t.Errorf("%v %s", err, got)
	}
	result, err = invokeAction(t.Context(), "demoapp", mcpInvokeArgs{Action: "v1/redirect"})
	if err != nil || result.Status != http.StatusFound || result.Location != "/elsewhere" {
		t.Errorf("a redirect was followed: %+v %v", result, err)
	}
	result, err = invokeAction(t.Context(), "demoapp", mcpInvokeArgs{Action: "v1/large"})
	if err != nil || !result.Truncated || len(result.Body) != mcpMaxInvokeBody {
		t.Errorf("large body: %v", err)
	}
	for _, in := range []mcpInvokeArgs{{Action: ""}, {Action: "hello"}, {Action: "v1/../../x"}, {Action: "v1/a/b"}, {Action: "v1/hello", Method: "CONNECT"}} {
		if _, err := invokeAction(t.Context(), "demoapp", in); err == nil {
			t.Errorf("%+v was called", in)
		}
	}
}

// The tools prepare an app with the same steps as a launch, without its runtime.
func TestPrepareMCPApp(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	setupMCP(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	if err := os.Remove(getCurrentFile()); err != nil {
		t.Fatal(err)
	}
	writeTree(t, workbench, map[string]string{"packages/v1/hello.py": "def main(args): return {}\n"})
	gitRun(t, workbench, "add", "-A")
	gitRun(t, workbench, "commit", "-m", "function")
	gitRun(t, workbench, "push", "origin", "HEAD")
	if err := os.RemoveAll(workbench); err != nil {
		t.Fatal(err)
	}
	if !mcpAppExists("demoapp") {
		t.Fatalf("%s is not an app", bare)
	}
	steps := []string{}
	// The values demoapp imports from appsuite cannot be refreshed: a warning.
	addSharedApps(t)
	t.Setenv("NO_SESSION_USER", "appsuite")
	warning, err := prepareMCPApp(t.Context(), "demoapp", func(step string) { steps = append(steps, step) })
	t.Logf("steps %v warning %q", steps, warning)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warning, "The values shared by appsuite could not be refreshed") {
		t.Errorf("warning %q", warning)
	}
	if _, err := os.Stat(filepath.Join(workbench, "packages/v1/hello.py")); err != nil {
		t.Error("the app was not checked out")
	}
	if log := readOpsLog(t, opsLog); !strings.Contains(log, "demoapp@http://dev.example.test ide deploy --packages") {
		t.Errorf("ops commands: %s", log)
	}
	if status := actionStatus("demoapp"); len(status) != 1 || status[0].ChangedSince {
		t.Errorf("%+v", status)
	}
	if _, err := os.Stat(getCurrentFile()); err == nil {
		t.Error("the app was opened in Edit")
	}

	// Without an older value the preparation stops, and says which login failed.
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.PredefinedEnv = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = prepareMCPApp(t.Context(), "demoapp", func(string) {})
	if err == nil || !strings.Contains(err.Error(), "variables: DB_USER.") || !strings.Contains(err.Error(), "Trustant could not log in as appsuite, which shares the value of DB_USER.") {
		t.Errorf("error %v", err)
	}
}
