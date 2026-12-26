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
	"io"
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

// --- the frontend as an MCP App ----------------------------------------------

func TestInlinePage(t *testing.T) {
	dir := t.TempDir()
	dist, public := filepath.Join(dir, "dist"), filepath.Join(dir, "public")
	writeTree(t, dir, map[string]string{
		"dist/index.html": `<html><head><link rel="icon" href="./logo.png"><meta property="og:image" content="./logo.png"><meta property="og:title" content="T">
<script type="module" crossorigin src="./assets/a.js"></script><link rel="modulepreload" href="./assets/x.js">
<link rel="stylesheet" crossorigin href="./assets/a.css"><script src="https://cdn.example/lib.js"></script></head></html>`,
		"dist/assets/a.js":       `const s="</script>",img="/logo.png",big="/big.bin",tag='<link rel="icon" href="x">';`,
		"dist/assets/a.css":      `body{background:url(../logo.png)}</style>`,
		"dist/assets/font.woff2": "x",
		"public/logo.png":        "\x89PNG\r\n\x1a\n",
		"public/unused.txt":      "u",
		"public/big.bin":         strings.Repeat("x", mcpAppPublicMax+1),
	})
	page, warnings, err := inlinePage(dist, public)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"assets/a.js", "assets/a.css", "modulepreload", `"/logo.png"`, "../logo.png", "./logo.png", "og:image"} {
		if strings.Contains(page, gone) {
			t.Errorf("%s is still there:\n%.600s", gone, page)
		}
	}
	for _, want := range []string{`<script type="module">const s="<\/script>",img="data:image/png;base64,`, `url(data:image/png;base64,`, `<\/style></style>`,
		`src="https://cdn.example/lib.js"`, `"/big.bin"`, "og:title", `tag='<link rel="icon" href="x">'`} {
		if !strings.Contains(page, want) {
			t.Errorf("%s is missing:\n%.600s", want, page)
		}
	}
	if !slices.Equal(warnings, []string{"left out of the page: assets/font.woff2", "too large for the page: public/big.bin"}) {
		t.Errorf("warnings %q", warnings)
	}

	writeTree(t, dir, map[string]string{"dist/index.html": `<script src="../../secret"></script><script src="./none.js"></script>`})
	if page, _, err := inlinePage(dist, public); err == nil {
		t.Errorf("a missing script was accepted: %s", page)
	}
}

func TestInjectShim(t *testing.T) {
	page := injectShim(`<html><head lang="x"><title>a</title></head></html>`, "v123")
	if !strings.HasPrefix(page, `<html><head lang="x"><script>`) || !strings.Contains(page, `const VERSION = "v123"`) || strings.Contains(page, mcpAppVersionMark) {
		t.Errorf("%.200s", page)
	}
	if page := placeholderPage("<b>"); !strings.Contains(page, "&lt;b&gt;") || !strings.Contains(page, `const VERSION = ""`) {
		t.Error("placeholder")
	}
}

// fakeFrontendBuild makes the page from src/main.js. It fails when the file says so.
func fakeFrontendBuild(t *testing.T) *atomic.Int32 {
	t.Helper()
	builds := &atomic.Int32{}
	saved := mcpBundles
	t.Cleanup(func() { mcpBundles = saved })
	mcpBundles = &appBundler{build: func(_ context.Context, root string) (string, []string, error) {
		builds.Add(1)
		source, err := os.ReadFile(filepath.Join(root, "src", "main.js"))
		if err == nil && strings.Contains(string(source), "syntax error") {
			err = errors.New("vite build failed: syntax error")
		}
		return "<html><head></head><body>" + string(source) + "</body></html>", nil, err
	}}
	return builds
}

// changeSource writes a file newer than whatever was built before.
func changeSource(t *testing.T, root, name, content string) {
	t.Helper()
	time.Sleep(20 * time.Millisecond)
	writeTree(t, root, map[string]string{name: content})
}

func TestAppBundler(t *testing.T) {
	root := t.TempDir()
	builds := fakeFrontendBuild(t)
	ensure := func() appBundle {
		t.Helper()
		bundle, err := mcpBundles.ensure(t.Context(), "demoapp", root, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	changeSource(t, root, "src/main.js", "one")
	first := ensure()
	if first.version == "" || !strings.Contains(first.page, "one") || ensure().version != first.version || builds.Load() != 1 {
		t.Fatalf("version %q after %d builds", first.version, builds.Load())
	}
	changeSource(t, root, "packages/v1/hello.py", "x")
	changeSource(t, root, "node_modules/react/index.js", "x")
	changeSource(t, root, "dist/index.html", "x")
	if _, stale := mcpBundles.current("demoapp", root); stale {
		t.Error("functions, dependencies or output made it stale")
	}
	changeSource(t, root, "node_modules/.package-lock.json", "{}")
	if _, stale := mcpBundles.current("demoapp", root); !stale {
		t.Error("an install did not make it stale")
	}
	if ensure().version != first.version || builds.Load() != 2 {
		t.Error("the same page has another version")
	}
	changeSource(t, root, "src/main.js", "syntax error")
	broken := ensure()
	if broken.version != first.version || broken.problem == "" {
		t.Errorf("after a failure: %+v", broken)
	}
	ensure()
	if builds.Load() != 3 {
		t.Error("an unchanged app was built again to fail again")
	}
	changeSource(t, root, "src/main.js", "two")
	if fixed := ensure(); fixed.problem != "" || !strings.Contains(fixed.page, "two") {
		t.Errorf("after the fix: %+v", fixed)
	}
	if _, stale := mcpBundles.current("otherapp", root); !stale {
		t.Error("the page of another app was used")
	}
}

// What a deploy builds is no source, unlike a folder uploaded as it is.
func TestDeployBuildDir(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct{ manifest, want string }{
		{`{"openserverless":{"deploy":"npm run build"}}`, "web"},
		{`{"openserverless":{"deploy":"npm run build","upload":"out/site"}}`, "out/site"},
		{`{"openserverless":{"devel":"npm run dev"}}`, ""},
		{`{}`, ""},
		{`broken`, ""},
	} {
		writeTree(t, root, map[string]string{"package.json": test.manifest})
		want := ""
		if test.want != "" {
			want = filepath.Join(root, filepath.FromSlash(test.want))
		}
		if got := deployBuildDir(root); got != want {
			t.Errorf("%s: %q, want %q", test.manifest, got, want)
		}
	}
}

func TestAppBundlerGivesUpBeforeTheAgent(t *testing.T) {
	root := t.TempDir()
	changeSource(t, root, "src/main.js", "one")
	release := make(chan struct{})
	bundler := &appBundler{build: func(context.Context, string) (string, []string, error) { <-release; return "page", nil, nil }}
	if _, err := bundler.ensure(t.Context(), "demoapp", root, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "still building") {
		t.Errorf("got %v", err)
	}
	close(release)
	if bundle, err := bundler.ensure(t.Context(), "demoapp", root, 5*time.Second); err != nil || bundle.version == "" {
		t.Errorf("the build did not go on: %v", err)
	}
}

func TestChangesFrontend(t *testing.T) {
	for rel, want := range map[string]bool{"src/App.tsx": true, "package.json": true, "index.html": true, "public/a.png": true,
		"packages/v1/x.py": false, "dist/a.js": false, "README.md": false, ".gitignore": false} {
		if changesFrontend(rel) != want {
			t.Errorf("%s: want %v", rel, want)
		}
	}
}

func TestAppFetch(t *testing.T) {
	isolateSharedWorkspace(t)
	var got string
	ops := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.Host + r.URL.RequestURI() + " " + r.Header.Get("Content-Type") + " " + string(body)
		if r.URL.Path == "/api/my/v1/away" {
			http.Redirect(w, r, "http://elsewhere.invalid/", http.StatusFound)
			return
		}
		w.Header().Add("X-Multi", "a")
		w.Header().Add("X-Multi", "b")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte{0, 1, 255})
	}))
	defer ops.Close()
	root := makeWorkbench(t, "demoapp")
	writeTree(t, root, map[string]string{".env": "OPS_HOST=" + ops.URL + "\n"})

	out, err := appFetch(t.Context(), "demoapp", mcpFetchArgs{Method: "post", Path: "/api/my/v1/hello?x=1",
		Headers: map[string]string{"content-type": "application/json", "host": "evil", "Content-Length": "99"},
		Body:    base64.StdEncoding.EncodeToString([]byte(`{"a":1}`))})
	if err != nil {
		t.Fatal(err)
	}
	if want := "POST " + strings.TrimPrefix(ops.URL, "http://") + `/api/my/v1/hello?x=1 application/json {"a":1}`; got != want {
		t.Errorf("sent %q, want %q", got, want)
	}
	headers := out["headers"].(map[string]string)
	if out["status"] != http.StatusCreated || headers["x-multi"] != "a, b" || out["body"] != base64.StdEncoding.EncodeToString([]byte{0, 1, 255}) {
		t.Errorf("%v", out)
	}
	if out, err := appFetch(t.Context(), "demoapp", mcpFetchArgs{Path: "/api/my/v1/away"}); err != nil || out["status"] != http.StatusFound {
		t.Errorf("a redirect to another host: %v %v", out, err)
	}
	got = ""
	for _, path := range []string{"/index.html", "/api/my/../../secret", "/api/other", "/api/my"} {
		if out, err := appFetch(t.Context(), "demoapp", mcpFetchArgs{Path: path}); err != nil || out["status"] != http.StatusNotFound {
			t.Errorf("%s: %v %v", path, out, err)
		}
	}
	for _, path := range []string{"api/my/x", "//evil.example/api/my/x", "http://evil.example/api/my/x"} {
		if _, err := appFetch(t.Context(), "demoapp", mcpFetchArgs{Path: path}); err == nil {
			t.Errorf("%s was accepted", path)
		}
	}
	if got != "" {
		t.Errorf("sent %q", got)
	}
}

func callMCPData(t *testing.T, session *mcp.ClientSession, name string, arguments any) (string, map[string]any) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError {
		t.Fatalf("%s: %s", name, text)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	return text, data
}

func readMCPView(t *testing.T, session *mcp.ClientSession, uri string) string {
	t.Helper()
	result, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatal(err)
	}
	view := result.Contents[0]
	if csp, _ := json.Marshal(view.Meta["ui"]); view.MIMEType != mcpViewMIME || !strings.Contains(string(csp), `"resourceDomains":["data:","blob:"]`) {
		t.Errorf("%s: %s %s", uri, view.MIMEType, csp)
	}
	return view.Text
}

func TestMCPAppView(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	fakeFrontendBuild(t)
	session := connectMCP(t)
	if page := readMCPView(t, session, mcpAppURI); !strings.Contains(page, "not ready yet") {
		t.Errorf("without an app: %.300s", page)
	}
	root := selectTestApp(t, "demoapp")
	changeSource(t, root, "src/main.js", "città 1")
	if text, failed := callMCPTool(t, session, "app_bundle", nil); !failed || !strings.Contains(text, "app_show") {
		t.Errorf("app_bundle before a build: %s", text)
	}
	if text, _ := callMCPData(t, session, "app_show", nil); !strings.Contains(text, `"version"`) {
		t.Errorf("app_show: %s", text)
	}
	page := readMCPView(t, session, mcpAppURI)
	if !strings.Contains(page, "città 1") || !strings.Contains(page, "ui/initialize") {
		t.Errorf("view: %.300s", page)
	}

	saved := mcpAppPiece
	t.Cleanup(func() { mcpAppPiece = saved })
	mcpAppPiece = 101
	joined, offset := "", 0
	for {
		text, data := callMCPData(t, session, "app_bundle", map[string]any{"offset": offset})
		joined += text
		if offset = int(data["next"].(float64)); offset == 0 {
			break
		}
	}
	if joined != page {
		t.Errorf("the pieces are %d bytes, the page %d", len(joined), len(page))
	}
	if _, failed := callMCPTool(t, session, "app_bundle", map[string]any{"offset": len(page) + 1}); !failed {
		t.Error("an offset after the end was accepted")
	}

	_, before := callMCPData(t, session, "app_version", nil)
	if before["version"] == "" || before["stale"] != false {
		t.Errorf("app_version: %v", before)
	}
	time.Sleep(20 * time.Millisecond)
	if text, _ := callMCPData(t, session, "files_write", map[string]any{"path": "src/main.js", "content": "two"}); !strings.Contains(text, mcpAppReminder) {
		t.Errorf("files_write: %s", text)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, after := callMCPData(t, session, "app_version", nil); after["version"] != before["version"] {
			break // what the view polls built it again
		}
		if time.Now().After(deadline) {
			t.Fatal("the change was not built")
		}
	}
	changeSource(t, root, "src/main.js", "syntax error")
	if text, failed := callMCPTool(t, session, "app_show", nil); !failed || !strings.Contains(text, "syntax error") {
		t.Errorf("app_show of a broken frontend: %s", text)
	}
}

// Whatever the model can call takes no secret, and what it could call by mistake
// in a host without MCP Apps wants the key of the view.
func TestMCPViewToolsAreHidden(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	session := connectMCP(t)
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	hidden := []string{}
	for _, tool := range tools.Tools {
		ui, _ := json.Marshal(tool.Meta["ui"])
		schema, _ := json.Marshal(tool.InputSchema)
		secret := false
		for _, name := range []string{`"password"`, `"token"`, `"license"`} {
			secret = secret || strings.Contains(string(schema), name)
		}
		if string(ui) == `{"visibility":["app"]}` {
			hidden = append(hidden, tool.Name)
		} else if secret {
			t.Errorf("the model can give a secret to %s", tool.Name)
		}
	}
	slices.Sort(hidden)
	if want := []string{"app_bundle", "app_fetch", "app_version", "apps_progress", "license_set", "publish_progress", "publish_provision", "publish_run", "publish_state", "view_call"}; !slices.Equal(hidden, want) {
		t.Errorf("hidden: %v", hidden)
	}
	for _, name := range []string{"license_set", "publish_provision", "publish_run"} {
		arguments := map[string]any{"key": "guess"}
		if name == "license_set" {
			arguments["license"] = "lic_x"
		}
		if text, failed := callMCPTool(t, session, name, arguments); !failed || !strings.Contains(text, "app_publish") {
			t.Errorf("%s without the key: %s", name, text)
		}
	}
	key, err := mcpViewKey()
	if err != nil {
		t.Fatal(err)
	}
	if page := readMCPView(t, session, mcpPublishURI); !strings.Contains(page, `key: "`+key+`"`) || strings.Contains(page, mcpBridgeMark) {
		t.Error("the publish view has no bridge or key")
	}
}

// --- publishing ----------------------------------------------------------------

// main registers the routes on the default mux, which the tools call in process.
var publishRoute = sync.OnceFunc(func() { http.HandleFunc("/api/publish/remote", handlePublish) })

func setupMCPPublish(t *testing.T) (session *mcp.ClientSession, call func(name string, arguments map[string]any) mcpJobState) {
	t.Helper()
	setupMCP(t)
	publishRoute()
	saved := mcpPublish
	mcpPublish = newMCPJob()
	t.Cleanup(func() { mcpPublish = saved })
	session = connectMCP(t)
	return session, func(name string, arguments map[string]any) mcpJobState {
		t.Helper()
		key, err := mcpViewKey()
		if err != nil {
			t.Fatal(err)
		}
		arguments["key"] = key
		callMCPData(t, session, name, arguments)
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if job := mcpPublish.snapshot(true); job.State != "running" {
				return job
			}
			if time.Now().After(deadline) {
				t.Fatal("the job does not end")
			}
		}
	}
}

func TestMCPPublish(t *testing.T) {
	installFakeOpsSession(t)
	makeSavedApp(t, "demoapp")
	session, call := setupMCPPublish(t)
	if _, err := selectMCPApp("demoapp"); err != nil {
		t.Fatal(err)
	}
	saved := settings.EnableLicense
	t.Cleanup(func() { settings.EnableLicense = saved })
	settings.EnableLicense = true

	job := call("publish_run", map[string]any{"apihost": "http://miniops.me", "user": "demoapp", "password": "s3cret-pw"})
	if job.State != "failed" || !strings.HasPrefix(job.Error, licenseRequiredPrefix) {
		t.Errorf("without a license: %+v", job)
	}
	settings.EnableLicense = false
	if job := call("publish_run", map[string]any{}); job.State != "done" || job.Result["needs_config"] != true {
		t.Errorf("without a host: %+v", job)
	}
	job = call("publish_run", map[string]any{"apihost": "http://miniops.me", "user": "demoapp", "password": "s3cret-pw"})
	if job.State != "done" || job.Stage != publishRemoteProgressTotal || job.Result["message"] == nil || job.ID != 3 {
		t.Errorf("publish: %+v", job)
	}
	for _, name := range []string{"publish_status", "publish_state", "publish_progress", "app_publish"} {
		if text, _ := callMCPData(t, session, name, nil); strings.Contains(text, "s3cret-pw") {
			t.Errorf("%s shows the password", name)
		}
	}
	if _, state := callMCPData(t, session, "publish_state", nil); state["production"].(map[string]any)["url"] != "http://demoapp.miniops.me" {
		t.Errorf("state: %v", state["production"])
	}
}

func TestMCPPublishRunsOneJob(t *testing.T) {
	isolateSharedWorkspace(t)
	_, _ = setupMCPPublish(t)
	mcpPublish.state = mcpJobState{State: "running", Kind: mcpJobPublish, App: "demoapp"}
	if err := mcpPublish.start("demoapp", mcpJobProvision, nil); err == nil {
		t.Error("a second job started")
	}
	if _, err := inMCPSession(t.Context(), "demoapp", "", nil, openUndeploySession, func() (string, error) { return "", nil }); !errors.Is(err, errMCPPublishing) {
		t.Errorf("a deploy during a publish: %v", err)
	}
}

func TestPublicJobResult(t *testing.T) {
	got, _ := json.Marshal(publicJobResult(map[string]any{"message": "ok", "password": "p", "output": "o",
		"pending_imports": []any{map[string]any{"name": "API_KEY", "value": "v"}}}))
	if string(got) != `{"message":"ok","pending_imports":["API_KEY"]}` {
		t.Errorf("%s", got)
	}
}

// --- the app's own MCP servers ---------------------------------------------------

// setupMCPProxies replaces the start of a server with one in memory. The returned
// map holds the sessions a test can end.
func setupMCPProxies(t *testing.T) (started map[string]*mcp.ServerSession) {
	t.Helper()
	saved := mcpProxies
	t.Cleanup(func() { stopMCPProxies(); mcpProxies = saved })
	t.Setenv("HOME", t.TempDir())
	cache := filepath.Join(t.TempDir(), "tools.json")
	started = map[string]*mcp.ServerSession{}
	var mu sync.Mutex // the servers start together
	proxies := newMCPProxyManager()
	proxies.cache = func() (string, error) { return cache, nil }
	proxies.start = func(ctx context.Context, _, name string, entry mcpServerEntry) (*mcp.ClientSession, *exec.Cmd, error) {
		if entry.Command == "broken" {
			return nil, nil, errors.New("exit status 1")
		}
		server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)
		addMCPTool(server, &mcp.Tool{Name: "say.it", Description: "Says it."}, func(context.Context, mcpNoArgs) (any, error) { return "hello from " + name, nil })
		near, far := mcp.NewInMemoryTransports()
		session, err := server.Connect(ctx, near, nil)
		if err != nil {
			return nil, nil, err
		}
		mu.Lock()
		started[name] = session
		mu.Unlock()
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		remote, err := client.Connect(context.WithoutCancel(ctx), far, nil)
		return remote, nil, err
	}
	proxies.attach(mcp.NewServer(&mcp.Implementation{Name: "trustant", Version: "1"}, nil))
	mcpProxies = proxies
	return started
}

func proxyConfig(t *testing.T, root string, servers map[string]mcpServerEntry) string {
	t.Helper()
	path, err := managedMCPConfigPath(root)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // a new time makes it a new config
	if err := writeJSONAtomic(path, map[string]any{"mcpServers": servers}, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMCPProxies(t *testing.T) {
	isolateSharedWorkspace(t)
	setupMCP(t)
	started := setupMCPProxies(t)
	root := selectTestApp(t, "demoapp")
	call := func(server string) (string, bool) {
		t.Helper()
		result, err := mcpProxies.forward(server, "say.it")(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		return result.Content[0].(*mcp.TextContent).Text, result.IsError
	}
	config := proxyConfig(t, root, map[string]mcpServerEntry{
		"postgres": {Command: "postgres-mcp"}, "redis": {Command: "broken"},
		"react":       {Command: "trustant-react-mcp", Env: map[string]string{"TRUSTANT_RUNTIME_CONFIG": "/launch.json"}},
		"agentireact": {Type: "http", URL: "http://localhost:5173/mcp"},
	})
	mcpProxies.sync()
	status := mcpProxies.status()
	if len(status) != 3 || status["postgres"] != "ok (1 tools)" || status["react"] != "ok (1 tools)" || status["redis"] != "exit status 1" {
		t.Errorf("status %v", status)
	}
	if !slices.Equal(mcpProxies.listed["postgres"], []string{"postgres__say_it"}) {
		t.Errorf("listed %v", mcpProxies.listed)
	}
	if text, failed := call("postgres"); failed || text != "hello from postgres" {
		t.Errorf("postgres: %s", text)
	}
	if text, failed := call("redis"); !failed || !strings.Contains(text, "exit status 1") {
		t.Errorf("redis: %s", text)
	}
	if env := mcpProxies.servers["react"].entry.Env["TRUSTANT_RUNTIME_CONFIG"]; env != filepath.Join(filepath.Dir(config), "mcp-runtime.json") {
		t.Errorf("the React server reads %s", env)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(config), "mcp-runtime.json"))
	if err != nil || !strings.Contains(string(data), root) {
		t.Errorf("runtime manifest: %v %s", err, data)
	}

	// A server that ends is reported, keeps its tools and starts again later.
	_ = started["postgres"].Close()
	for deadline := time.Now().Add(5 * time.Second); mcpProxies.status()["postgres"] != "the server stopped"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("status %v", mcpProxies.status())
		}
	}
	mcpProxies.sync()
	if text, failed := call("postgres"); !failed || len(mcpProxies.listed["postgres"]) != 1 {
		t.Errorf("it started again at once, or lost its tools: %s", text)
	}
	mcpProxies.servers["postgres"].tried = time.Time{}
	mcpProxies.sync()
	if text, failed := call("postgres"); failed {
		t.Errorf("it did not start again: %s", text)
	}

	// Another config: only its servers are listed.
	proxyConfig(t, root, map[string]mcpServerEntry{"react": {Command: "trustant-react-mcp"}})
	mcpProxies.sync()
	if status := mcpProxies.status(); len(status) != 1 || len(mcpProxies.listed) != 1 {
		t.Errorf("status %v listed %v", status, mcpProxies.listed)
	}

	// A new process lists the known tools before any server runs.
	again := newMCPProxyManager()
	again.cache = mcpProxies.cache
	again.attach(mcp.NewServer(&mcp.Implementation{Name: "trustant", Version: "1"}, nil))
	if !slices.Equal(again.listed["postgres"], []string{"postgres__say_it"}) {
		t.Errorf("listed after a restart: %v", again.listed)
	}
}

// The servers start with the app, not with the next request of the agent.
func TestMCPProxiesStartWithTheApp(t *testing.T) {
	isolateSharedWorkspace(t)
	ready := mcpInit.onReady
	setupMCP(t)
	setupMCPProxies(t)
	first := make(chan struct{})
	mcpInit.onReady = func() { close(first) } // the app has no servers yet
	root := selectTestApp(t, "demoapp")
	<-first
	proxyConfig(t, root, map[string]mcpServerEntry{"postgres": {Command: "postgres-mcp"}})
	if ready == nil {
		t.Fatal("nothing starts the servers")
	}
	done := make(chan struct{})
	mcpInit.onReady = func() { ready(); close(done) }
	mcpInit.start("demoapp")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the servers did not start")
	}
	if status := mcpProxies.status(); status["postgres"] != "ok (1 tools)" {
		t.Errorf("status %v", status)
	}
}

// A real child process, with a grandchild: both end.
func TestStartMCPProxied(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	dir := t.TempDir()
	_, _, err := startMCPProxied(ctx, dir, "silent", mcpServerEntry{Command: "sh", Args: []string{"-c", "sleep 60 & echo $! > child; cat >/dev/null; wait"}})
	if err == nil {
		t.Fatal("a server that never answers was accepted")
	}
	data, err := os.ReadFile(filepath.Join(dir, "child"))
	if err != nil {
		t.Fatal(err)
	}
	stat := filepath.Join("/proc", strings.TrimSpace(string(data)), "stat")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if content, err := os.ReadFile(stat); err != nil || strings.Contains(string(content), ") Z ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the grandchild still runs")
		}
	}
	if _, _, err := startMCPProxied(t.Context(), dir, "empty", mcpServerEntry{}); err == nil {
		t.Error("an empty entry was accepted")
	}
}
