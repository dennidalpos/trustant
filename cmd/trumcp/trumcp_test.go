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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fake is a Trustant server: token API, current, MCP, app list and Vite.
type fake struct {
	mu     sync.Mutex
	token  string
	refuse bool
	puts   atomic.Int32
	calls  atomic.Int32
	noAuto bool
	drops  atomic.Int32 // /mcp connections to cut
	core   atomic.Bool  // list coreTools
	mcps   atomic.Pointer[http.Handler]
	ln     net.Listener
	srv    atomic.Pointer[mcp.Server]
	subs   chan string
}

func (f *fake) newMCP() {
	schema := map[string]any{"type": "object"}
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, &mcp.ServerOptions{Instructions: "fake instructions",
		SubscribeHandler: func(_ context.Context, r *mcp.SubscribeRequest) error {
			select {
			case f.subs <- r.Params.URI:
			default:
			}
			return nil
		},
		UnsubscribeHandler: func(context.Context, *mcp.UnsubscribeRequest) error { return nil }})
	f.srv.Store(s)
	s.AddTool(&mcp.Tool{Name: "show", InputSchema: schema, Meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://t/app.html"}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "shown"}}}, nil
		})
	s.AddResource(&mcp.Resource{URI: "ui://t/app.html", Name: "view", MIMEType: "text/html;profile=mcp-app"},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "ui://t/app.html", MIMEType: "text/html;profile=mcp-app", Text: "<html>"}}}, nil
		})
	s.AddTool(&mcp.Tool{Name: "echo", InputSchema: schema}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f.calls.Add(1)
		if tok := r.Params.GetProgressToken(); tok != nil {
			r.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: tok, Progress: 1, Message: "half"})
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(r.Params.Arguments)}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "die", InputSchema: schema}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f.calls.Add(1)
		return nil, fmt.Errorf("tool refused")
	})
	s.AddResource(&mcp.Resource{URI: "trustant://x", Name: "x"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "trustant://x", Text: "res"}}}, nil
	})
	s.AddPrompt(&mcp.Prompt{Name: "p"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Description: "prompt"}, nil
	})
	if f.core.Load() {
		for _, name := range coreTools {
			s.AddTool(&mcp.Tool{Name: name, InputSchema: schema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
			})
		}
	}
	var h http.Handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	f.mcps.Store(&h)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	token, refuse := f.token, f.refuse
	f.mu.Unlock()
	authed := r.Header.Get("Authorization") == "Bearer "+token
	host, _, _ := strings.Cut(r.Host, ":")
	if r.URL.Path == "/mcp" && f.drops.Add(-1) >= 0 {
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			c.Close()
		}
		return
	}
	switch {
	case host != trustantHost:
		http.Error(w, "bad host "+r.Host, 400)
	case r.URL.Path == "/api/v1/token" && r.Method == "PUT":
		f.puts.Add(1)
		if refuse {
			w.WriteHeader(401)
			return
		}
		var b struct{ Token string }
		json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.token = b.Token
		f.mu.Unlock()
		f.newMCP() // like the server: sessions are closed
		w.Write([]byte(`{"ok":true}`))
	case r.URL.Path == "/api/v1/token":
		fmt.Fprintf(w, `{"set":true,"fingerprint":%q}`, fingerprint(token))
	case r.URL.Path == "/api/v1/init":
		if f.noAuto {
			w.WriteHeader(404)
			return
		}
		if !authed {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"state":"initializing"}`))
	case r.URL.Path == "/mcp":
		if !authed {
			w.WriteHeader(401)
			return
		}
		(*f.mcps.Load()).ServeHTTP(w, r)
	case r.URL.Path == "/redirect":
		http.Redirect(w, r, "http://"+r.Host+"/next", http.StatusFound)
	default:
		fmt.Fprintf(w, "trustant %s", r.URL.Path)
	}
}

func startFake(t *testing.T) (*fake, *vm) {
	t.Helper()
	f := &fake{token: strings.Repeat("s", 40), subs: make(chan string, 4)}
	f.newMCP()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.ln = ln
	srv := &http.Server{Handler: f}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f, testVM(t, ln.Addr().(*net.TCPAddr).Port)
}

func testVM(t *testing.T, port int) *vm {
	t.Helper()
	v := newVM(port)
	v.dir, v.goos = t.TempDir(), "linux"
	if err := os.WriteFile(filepath.Join(v.dir, "current.ip"), []byte("127.0.0.1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return v
}

// agent runs the bridge in memory and returns a client connected to it.
func agent(t *testing.T, v *vm, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ct, st := mcp.NewInMemoryTransports()
	ended := make(chan struct{})
	go func() { serveOn(ctx, v, st); close(ended) }()
	s, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, opts).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); cancel(); <-ended })
	return s
}

func call(t *testing.T, s *mcp.ClientSession, name string) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"k": 1}})
	if err != nil {
		return nil, err.Error()
	}
	return res, res.Content[0].(*mcp.TextContent).Text
}

func TestSupportDir(t *testing.T) {
	for _, c := range [][5]string{
		{"darwin", "/h", "", "", "/h/Library/Application Support/Trustant"},
		{"windows", "/h", "/ad", "", "/ad/Trustant"},
		{"linux", "/h", "", "", "/h/.config/trustant"},
		{"linux", "/h", "", "/x", "/x/trustant"},
	} {
		if got := filepath.ToSlash(supportDirFor(c[0], c[1], c[2], c[3])); got != c[4] {
			t.Errorf("%v: got %s", c, got)
		}
	}
}

func TestDesktopConfig(t *testing.T) {
	appData, local := t.TempDir(), t.TempDir()
	classic := filepath.Join(appData, "Claude", "claude_desktop_config.json")
	// No Claude Desktop at all: the classic path, as before.
	if got := desktopConfigFor("windows", "", appData, local, ""); got != classic {
		t.Error(got)
	}
	// The Store build: its package names the config under Claude-Data.
	os.MkdirAll(filepath.Join(local, "Packages", "Claude_pzs8sxrjxfjjc"), 0755)
	store := filepath.Join(local, "Claude-Data", "claude_pzs8sxrjxfjjc", "claude_desktop_config.json")
	if got := desktopConfigFor("windows", "", appData, local, ""); got != store {
		t.Error(got)
	}
	// Only its data folder left: still the Store path.
	os.RemoveAll(filepath.Join(local, "Packages"))
	os.MkdirAll(filepath.Dir(store), 0755)
	if got := desktopConfigFor("windows", "", appData, local, ""); got != store {
		t.Error(got)
	}
	// The classic file, when present, wins.
	os.MkdirAll(filepath.Dir(classic), 0755)
	os.WriteFile(classic, []byte("{}"), 0644)
	if got := desktopConfigFor("windows", "", appData, local, ""); got != classic {
		t.Error(got)
	}
	if got := filepath.ToSlash(desktopConfigFor("linux", "/h", "", "", "")); got != "/h/.config/Claude/claude_desktop_config.json" {
		t.Error(got)
	}
	if got := filepath.ToSlash(desktopConfigFor("darwin", "/h", "", "", "")); got != "/h/Library/Application Support/Claude/claude_desktop_config.json" {
		t.Error(got)
	}
}

func TestArgs(t *testing.T) {
	o, err := parseArgs(nil, io.Discard)
	if err != nil || o.port != 80 || o.registering() {
		t.Fatalf("defaults: %+v %v", o, err)
	}
	o, err = parseArgs([]string{"-c", "--claude-desktop", "-x", "--port", "8910"}, io.Discard)
	if err != nil || !o.claude || !o.desktop || !o.code || o.port != 8910 {
		t.Fatalf("%+v %v", o, err)
	}
	o, err = parseArgs([]string{"-C", "-D", "-X", "-l"}, io.Discard)
	if err != nil || !o.unClaude || !o.unDesktop || !o.unCode || !o.list || o.claude || !o.registering() {
		t.Fatalf("%+v %v", o, err)
	}
	if o, _ = parseArgs([]string{"--clean"}, io.Discard); !o.unClaude || !o.unDesktop || !o.unCode || o.claude {
		t.Fatalf("--clean: %+v", o)
	}
	if o, _ = parseArgs([]string{"--clean", "-x"}, io.Discard); o.unClaude || !o.unCode || o.code {
		t.Fatalf("--clean -x: %+v", o)
	}
	if o, _ = parseArgs([]string{"--all"}, io.Discard); !o.claude || !o.desktop || !o.code {
		t.Fatalf("--all: %+v", o)
	}
	if o, _ = parseArgs([]string{"-l"}, io.Discard); !o.list || o.registering() {
		t.Fatalf("-l: %+v", o)
	}
	for _, bad := range [][]string{{"start"}, {"--nope"}, {"--port", "0"}, {"-c", "-C"}, {"--up", "-X"}, {"--up", "-l"}} {
		if _, err := parseArgs(bad, io.Discard); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if got := newVM(80).base(); got != "http://trustant.miniops.me" {
		t.Error(got)
	}
}

func TestHealthErrors(t *testing.T) {
	expect := func(name string, v *vm, want string) {
		t.Helper()
		if err := v.check(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	v := testVM(t, 1)
	v.dir = t.TempDir()
	expect("missing", v, "never started")
	v.goos = "windows"
	if ip, err := v.ip(); ip != "localhost" || err != nil {
		t.Errorf("windows fallback: %s %v", ip, err)
	}
	v = testVM(t, 1)
	os.WriteFile(filepath.Join(v.dir, "current.ip"), []byte("what"), 0644)
	expect("corrupt", v, "does not hold an IP")

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	expect("refused", testVM(t, port), "nothing listens on port "+strconv.Itoa(port))

	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	u, _ := url.Parse(s.URL)
	port, _ = strconv.Atoi(u.Port())
	expect("not trustant", testVM(t, port), "not deployed")

	f, v := startFake(t)
	f.refuse = true
	expect("token refused", v, "local login")
	if v.bearer() != "" {
		t.Error("a refused token must not be used")
	}

	_, v = startFake(t)
	os.WriteFile(filepath.Join(v.dir, "token.mcp"), []byte("short"), 0600)
	expect("bad token", v, "valid token")
}

func TestTokenConcurrentCreation(t *testing.T) {
	dir := t.TempDir()
	got := make([]string, 20)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i], _ = loadToken(dir) }()
	}
	wg.Wait()
	for _, g := range got {
		if g == "" || g != got[0] {
			t.Fatalf("tokens differ: %v", got)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "token.mcp")); runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Errorf("mode %v", st.Mode())
	}
}

func TestPutOnlyOnMismatch(t *testing.T) {
	f, v := startFake(t)
	for range 3 {
		if err := v.check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.puts.Load(); n != 1 {
		t.Errorf("%d PUTs, want 1", n)
	}
}

func TestBridgeForwards(t *testing.T) {
	_, v := startFake(t)
	progress := make(chan string, 1)
	s := agent(t, v, &mcp.ClientOptions{ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
		progress <- fmt.Sprint(r.Params.ProgressToken, r.Params.Message)
	}})
	if in := s.InitializeResult().Instructions; in != localNote+"fake instructions" {
		t.Errorf("instructions %q", in)
	}
	if ic := s.InitializeResult().ServerInfo.Icons; len(ic) != 1 || !strings.HasPrefix(ic[0].Source, "data:image/png;base64,iVBOR") {
		t.Errorf("server icon %v", ic)
	}
	p := &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"k": 1}}
	p.SetProgressToken("mine")
	res, err := s.CallTool(context.Background(), p)
	if err != nil || res.Content[0].(*mcp.TextContent).Text != `{"k":1}` {
		t.Fatalf("%+v %v", res, err)
	}
	select {
	case got := <-progress:
		if got != "minehalf" {
			t.Errorf("progress %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("no progress")
	}
	if _, msg := call(t, s, "die"); !strings.Contains(msg, "tool refused") {
		t.Errorf("protocol error lost: %s", msg)
	}
	r, err := s.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "trustant://x"})
	if err != nil || r.Contents[0].Text != "res" {
		t.Errorf("%v %v", r, err)
	}
	g, err := s.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "p"})
	if err != nil || g.Description != "prompt" {
		t.Errorf("%v %v", g, err)
	}
	res, text := call(t, s, statusTool)
	if res.IsError || !strings.Contains(text, `"available": true`) {
		t.Error(text)
	}
}

func TestSessionLossAndTokenChange(t *testing.T) {
	f, v := startFake(t)
	s := agent(t, v, nil)
	call(t, s, "echo")
	f.newMCP() // Trustant restarted
	if _, text := call(t, s, "echo"); text != `{"k":1}` {
		t.Fatalf("after session loss: %s", text)
	}
	f.mu.Lock()
	f.token = strings.Repeat("o", 40)
	f.mu.Unlock()
	if _, text := call(t, s, "echo"); text != `{"k":1}` {
		t.Fatalf("after token change: %s", text)
	}
	if n := f.calls.Load(); n != 3 {
		t.Errorf("%d calls reached the tool, want 3", n)
	}
}

func TestOfflineThenOnline(t *testing.T) {
	old := retryInterval
	retryInterval = 50 * time.Millisecond
	t.Cleanup(func() { retryInterval = old })
	f, v := startFake(t)
	ipFile := filepath.Join(v.dir, "current.ip")
	os.Remove(ipFile)
	os.WriteFile(filepath.Join(v.dir, "mcp-tools-client.json"),
		[]byte(`[{"name":"cached","inputSchema":{"type":"object"}},{"name":"broken"}]`), 0600)
	s := agent(t, v, nil)
	res, text := call(t, s, "cached")
	if res == nil || !res.IsError || !strings.Contains(text, "never started") {
		t.Fatalf("offline call: %s", text)
	}
	if _, text := call(t, s, statusTool); !strings.Contains(text, `"available": false`) {
		t.Error(text)
	}
	os.WriteFile(ipFile, []byte("127.0.0.1"), 0644)
	deadline := time.Now().Add(10 * time.Second)
	for {
		l, err := s.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		names := ""
		for _, x := range l.Tools {
			names += x.Name + " "
		}
		if strings.Contains(names, "echo") && !strings.Contains(names, "cached") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never came online: %s", names)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, text := call(t, s, "echo"); text != `{"k":1}` || f.calls.Load() != 1 {
		t.Error(text)
	}
	// Gone again: no hang, a clear error.
	os.Remove(ipFile)
	if res, text := call(t, s, "echo"); res == nil || !res.IsError || f.calls.Load() != 1 {
		t.Error(text)
	}
}

func TestNoRetryWhenMaybeProcessed(t *testing.T) {
	f, v := startFake(t)
	s := agent(t, v, nil)
	var hits atomic.Int32
	inner := f.mcps.Load()
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "tools/call") {
			hits.Add(1)
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		(*inner).ServeHTTP(w, r)
	})
	f.mcps.Store(&h)
	res, text := call(t, s, "echo")
	if res == nil || !res.IsError || !strings.Contains(text, "may or may not") || hits.Load() != 1 {
		t.Errorf("hits %d: %s", hits.Load(), text)
	}
}

func TestStdoutCarriesOnlyProtocol(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "trumcp.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	home := t.TempDir()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "APPDATA="+home)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	var msg map[string]any
	if err := json.NewDecoder(out).Decode(&msg); err != nil || msg["result"] == nil {
		t.Errorf("first stdout message: %v %v", msg, err)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("stdin EOF must end the process cleanly: %v", err)
	}
}

func TestRegister(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("PATH", home+":/bin:/usr/bin")
	t.Setenv(desktopDirsEnv, "")
	os.WriteFile(filepath.Join(home, "claude"), []byte("#!/bin/sh\necho \"$@\" >> "+home+"/claude.log\n"), 0755)
	dp, cp := desktopConfig(), codexConfig()
	os.MkdirAll(filepath.Dir(dp), 0755)
	os.MkdirAll(filepath.Dir(cp), 0755)
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	// No config file: registration fails and creates none (#320).
	if err := registerAs(options{claude: true, desktop: true, code: true, port: 80}, "/x"); err == nil ||
		!strings.Contains(err.Error(), "Claude Code") || !strings.Contains(err.Error(), "Claude Desktop") || !strings.Contains(err.Error(), "Codex") {
		t.Errorf("missing configs must fail: %v", err)
	}
	for _, p := range []string{dp, cp, claudeCodeConfig()} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s created", p)
		}
	}
	if err := registerAs(options{unDesktop: true, unCode: true, port: 80}, ""); err != nil {
		t.Errorf("deregistering without config: %v", err)
	}
	all, _ := parseArgs([]string{"--all"}, io.Discard)
	if err := registerAs(all, "/x"); err != nil || len(all.agents()) != 0 {
		t.Errorf("--all must skip the agents that are not installed: %v %v", err, all.agents())
	}
	if code := up(context.Background(), options{up: true, all: true, claude: true, port: 1}, nil, io.Discard, registerAs0); code != 0 {
		t.Errorf("--up --all without agents: %d", code)
	}
	os.WriteFile(claudeCodeConfig(), []byte(`{"mcpServers":{"other":{"command":"o"}}}`), 0644)
	// Every other server stays, also one the user named after Trustant.
	os.WriteFile(dp, []byte(`{"keep":1,"mcpServers":{"other":{"command":"o","env":{"K":"<v>"}},"trustant":{"command":"npx"},"trustant-desktop":{"command":"/old/trumcp"}}}`), 0644)
	codexOther := "model = \"m\"\n\n[mcp_servers.trustant]\nurl = \"http://127.0.0.1:8912/mcp\"\n\n[mcp_servers.other]\ncommand = \"o\"\n"
	os.WriteFile(cp, []byte(codexOther+"\n[mcp_servers.trustant-desktop.env]\nX = \"1\"\n"), 0644)

	for range 2 { // idempotent
		if err := registerAs(options{claude: true, desktop: true, code: true, port: 8910}, "/opt/tru mcp"); err != nil {
			t.Fatal(err)
		}
	}
	if l := read(home + "/claude.log"); !strings.Contains(l, "mcp add --scope user trustant-desktop -- /opt/tru mcp --port 8910") || strings.Contains(l, "user trustant\n") {
		t.Error(l)
	}
	desktopServers := func() map[string]any {
		t.Helper()
		var cfg struct {
			Keep    int            `json:"keep"`
			Servers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(read(dp)), &cfg); err != nil || cfg.Keep != 1 {
			t.Fatalf("%v %+v", err, cfg)
		}
		return cfg.Servers
	}
	others := map[string]any{
		"other":    map[string]any{"command": "o", "env": map[string]any{"K": "<v>"}},
		"trustant": map[string]any{"command": "npx"},
	}
	registered := maps.Clone(others)
	registered["trustant-desktop"] = map[string]any{"command": "/opt/tru mcp", "args": []any{"--port", "8910"}}
	if got := desktopServers(); !reflect.DeepEqual(got, registered) {
		t.Errorf("Claude Desktop: %v", got)
	}
	if b, err := os.Stat(dp + ".bak"); err != nil || b.Mode().Perm() != 0600 {
		t.Errorf("backup: %v %v", b, err)
	}
	if c := read(cp); !strings.HasPrefix(c, codexOther) || strings.Count(c, "[mcp_servers.trustant-desktop]") != 1 ||
		strings.Contains(c, "trustant-desktop.env") || !strings.Contains(c, `args = ["--port","8910"]`) {
		t.Error(c)
	}
	registerAs(options{code: true, port: 80}, "/opt/x")
	if c := read(cp); !strings.Contains(c, "args = []") {
		t.Error(c)
	}
	var lst strings.Builder
	listRegistrations(&lst)
	if l := lst.String(); !strings.Contains(l, "Codex           trustant-desktop -> /opt/x (") || !strings.Contains(l, `trustant-desktop -> /opt/tru mcp --port 8910`) || !strings.Contains(l, "Claude Code     not registered") {
		t.Error(l) // the claude stub does not write ~/.claude.json
	}
	if err := registerAs(options{unCode: true, port: 80}, ""); err != nil {
		t.Fatal(err)
	}
	if c := read(cp); c != codexOther {
		t.Errorf("Codex after removal: %q", c)
	}
	if !strings.Contains(read(dp), "trustant-desktop") {
		t.Error("--clean -x must leave the others")
	}
	if err := registerAs(options{unClaude: true, unDesktop: true, unCode: true, port: 80}, ""); err != nil {
		t.Fatal(err)
	}
	if got := desktopServers(); !reflect.DeepEqual(got, others) {
		t.Errorf("Claude Desktop after removal: %v", got)
	}
	os.WriteFile(dp, []byte("{bad"), 0644)
	if err := registerAs(options{desktop: true, port: 80}, "/x"); err == nil || read(dp) != "{bad" {
		t.Error("invalid JSON must be refused and left untouched")
	}
	t.Setenv("PATH", t.TempDir())
	if err := registerAs(options{claude: true, port: 80}, "/x"); err == nil {
		t.Error("-c without claude must fail")
	}
	if !isGoRun("/tmp/go-build123/b001/exe/trumcp") || isGoRun("/usr/local/bin/trumcp") {
		t.Error("isGoRun")
	}
}

func TestDesktopProfiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "appdata"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	root := filepath.Join(home, "profiles")
	config := func(profile string) string {
		return filepath.Join(root, profile, "claude-desktop", desktopConfigName)
	}
	write := func(p, content string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(p), 0755)
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	const other = `{"keep":1,"mcpServers":{"other":{"command":"o"}}}`
	std, a, b, bad, single := desktopConfig(), config("a"), config("b"), config("bad"), filepath.Join(home, "single", desktopConfigName)
	for _, p := range []string{a, b, single} {
		write(p, other)
	}
	empty := filepath.Join(root, "empty", "claude-desktop")
	os.MkdirAll(empty, 0755)
	servers := func(p string) string {
		t.Helper()
		var cfg struct {
			Keep    int            `json:"keep"`
			Servers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(read(p)), &cfg); err != nil || cfg.Keep != 1 {
			t.Fatalf("%s: %v %+v", p, err, cfg)
		}
		return strings.Join(slices.Sorted(maps.Keys(cfg.Servers)), " ")
	}

	// Without the variable there is only the standard file.
	t.Setenv(desktopDirsEnv, "")
	if paths, problems := desktopConfigs(); !reflect.DeepEqual(paths, []string{std}) || problems != nil {
		t.Fatalf("%v %v", paths, problems)
	}
	add := options{desktop: true, port: 80}
	if err := registerAs(add, "/x"); err == nil || !strings.Contains(err.Error(), std+" not found") {
		t.Errorf("no config at all: %v", err)
	}

	list := func(entries ...string) string { return strings.Join(entries, string(os.PathListSeparator)) }
	nothing, malformed := filepath.Join(root, "none*"), filepath.Join(root, "[")
	t.Setenv(desktopDirsEnv, list(
		" "+filepath.Join(root, "*", "claude-desktop")+" ", "", filepath.Dir(a), single, filepath.Dir(std), empty, nothing, malformed))
	paths, problems := desktopConfigs()
	if want := []string{std, a, b, single}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths: %v", paths)
	}
	// The standard folder, the empty one and the two bad patterns name no file.
	if len(problems) != 4 || !strings.HasPrefix(problems[3], malformed) {
		t.Errorf("problems: %v", problems)
	}

	// The standard file missing, profiles present.
	all, _ := parseArgs([]string{"--all"}, io.Discard)
	if got := all.agents(); len(got) != 1 || got[0].name != "Claude Desktop" {
		t.Errorf("agents: %v", got)
	}
	for _, o := range []options{add, {all: true, desktop: true, port: 80}} {
		if err := registerAs(o, "/x"); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{a, b, single} {
		if got := servers(p); got != "other trustant-desktop" {
			t.Errorf("%s: %s", p, got)
		}
		if read(p+".bak") == "" {
			t.Errorf("%s: no backup", p)
		}
	}
	for _, p := range []string{std, filepath.Join(empty, desktopConfigName)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s created", p)
		}
	}
	var lst strings.Builder
	listRegistrations(&lst)
	for _, want := range []string{"no config (" + std, "(" + a + ")", "(" + b + ")", "(" + single + ")"} {
		if !strings.Contains(lst.String(), want) {
			t.Errorf("-l misses %q:\n%s", want, lst.String())
		}
	}

	// One invalid file is left as it is and does not stop the others.
	write(std, other)
	write(bad, "{bad")
	err := registerAs(add, "/x")
	var p partial
	if !errors.As(err, &p) || !strings.Contains(err.Error(), bad) || read(bad) != "{bad" || servers(std) != "other trustant-desktop" {
		t.Errorf("one bad file: %v", err)
	}
	if err := registerAs(options{unDesktop: true, port: 80}, ""); err == nil || read(bad) != "{bad" {
		t.Errorf("removal with a bad file: %v", err)
	}
	for _, p := range []string{std, a, b, single} {
		if got := servers(p); got != "other" {
			t.Errorf("%s after removal: %s", p, got)
		}
	}

	// Every file failing is not a partial success.
	t.Setenv(desktopDirsEnv, filepath.Dir(bad))
	write(std, "{bad")
	if err := registerAs(add, "/x"); err == nil || errors.As(err, &p) {
		t.Errorf("all bad: %v", err)
	}
}

func TestInitMissingOnServer(t *testing.T) {
	f, v := startFake(t)
	f.noAuto = true
	s := agent(t, v, nil)
	if _, text := call(t, s, statusTool); !strings.Contains(text, `"available": true`) || strings.Contains(text, `"init"`) {
		t.Error(text)
	}
}

// Every module here must be pinned as in ../../go.mod, which legal/deps.py reads.
func TestModulesMatchMain(t *testing.T) {
	mods := func(p string) map[string]string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "require "))
			if len(f) >= 2 && strings.HasPrefix(f[1], "v") {
				m[f[0]] = f[1]
			}
		}
		return m
	}
	main := mods("../../go.mod")
	for k, v := range mods("go.mod") {
		if main[k] != v {
			t.Errorf("%s: %s here, %q in ../../go.mod", k, v, main[k])
		}
	}
}

func TestBridgeAppView(t *testing.T) {
	f, v := startFake(t)
	updated := make(chan string, 1)
	s := agent(t, v, &mcp.ClientOptions{ResourceUpdatedHandler: func(_ context.Context, r *mcp.ResourceUpdatedNotificationRequest) {
		updated <- r.Params.URI
	}})
	ctx := context.Background()
	var meta any
	for tool, err := range s.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "show" {
			meta = tool.Meta["ui"]
		}
	}
	if m, _ := meta.(map[string]any); m["resourceUri"] != "ui://t/app.html" {
		t.Fatalf("tool _meta not passed through: %v", meta)
	}
	res, err := s.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ui://t/app.html"})
	if err != nil || res.Contents[0].MIMEType != "text/html;profile=mcp-app" {
		t.Fatalf("%v %+v", err, res)
	}
	if !s.InitializeResult().Capabilities.Resources.Subscribe {
		t.Fatal("subscribe not advertised")
	}
	if err := s.Subscribe(ctx, &mcp.SubscribeParams{URI: "ui://t/app.html"}); err != nil {
		t.Fatal(err)
	}
	select {
	case u := <-f.subs:
		if u != "ui://t/app.html" {
			t.Fatal(u)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not subscribed upstream")
	}
	// The SDK records a subscription only after the handler that signalled
	// f.subs returns, so an update sent at once can reach nobody: resend.
	deadline := time.After(5 * time.Second)
	for {
		f.srv.Load().ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: "ui://t/app.html"})
		select {
		case u := <-updated:
			if u != "ui://t/app.html" {
				t.Fatal(u)
			}
			return
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatal("resources/updated not relayed")
		}
	}
}

func TestUp(t *testing.T) {
	for _, d := range []*time.Duration{&upServerWait, &upFlap} {
		old := *d
		t.Cleanup(func() { *d = old })
		*d = 300 * time.Millisecond
	}
	oldPoll := upPoll
	t.Cleanup(func() { upPoll, quiet = oldPoll, false })
	upPoll = 5 * time.Millisecond
	run := func(f *fake, v *vm, o options) (int, string, []string) {
		if f != nil {
			f.newMCP()
		}
		var out bytes.Buffer
		var reg []string
		code := up(context.Background(), o, v, &out, func(o options) error {
			if o.code {
				return errors.New("Codex: broken")
			}
			reg = append(reg, fmt.Sprintf("%v%v:%d", o.claude, o.desktop, o.port))
			return nil
		})
		return code, out.String(), reg
	}
	all := options{claude: true, desktop: true, code: true, port: 8910}

	f, v := startFake(t)
	f.core.Store(true)
	code, out, reg := run(f, v, all)
	if code != 0 || len(reg) != 2 || reg[0] != "truefalse:8910" || reg[1] != "falsetrue:8910" {
		t.Fatalf("code=%d reg=%v\n%s", code, reg, out)
	}
	for _, want := range []string{"MCP server ready", "registered as trustant-desktop in Claude Code, Claude Desktop\r\n", "Codex: broken"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}

	// Connections cut once Trustant answered are tried again, for a while.
	f.drops.Store(2)
	if code, out, reg := run(f, v, all); code != 0 || len(reg) != 2 || f.drops.Load() >= 0 {
		t.Fatalf("flapping: code=%d reg=%v drops=%d\n%s", code, reg, f.drops.Load(), out)
	}
	f.drops.Store(1 << 20)
	if code, out, reg := run(f, v, all); code != 1 || len(reg) != 0 || !strings.Contains(out, "not registered") {
		t.Fatalf("down for good: code=%d reg=%v\n%s", code, reg, out)
	}
	f.drops.Store(0)

	f.core.Store(false)
	if code, out, reg := run(f, v, all); code != 1 || len(reg) != 0 || !strings.Contains(out, "tools missing: apps_list") {
		t.Errorf("tools missing: code=%d reg=%v\n%s", code, reg, out)
	}
	if code, out, reg := run(nil, testVM(t, 1), all); code != 1 || len(reg) != 0 || !strings.Contains(out, "not registered") {
		t.Errorf("unreachable: code=%d\n%s", code, out)
	}
	f.core.Store(true)
	if code, out, _ := run(f, v, options{port: 8910}); code != 1 || !strings.Contains(out, "in no agent") {
		t.Errorf("no agent: code=%d\n%s", code, out)
	}

	// Registered in some config files only: said, and the agent still listed.
	var said bytes.Buffer
	code = up(context.Background(), options{desktop: true, port: 8910}, v, &said, func(options) error {
		return partial{errors.Join(errors.New("first broken"), errors.New("second broken"))}
	})
	if out := said.String(); code != 0 || !strings.Contains(out, "⚠ first broken\r\n⚠ second broken\r\n") ||
		!strings.Contains(out, "in Claude Desktop (not in every config file)") {
		t.Errorf("partial: code=%d\n%s", code, out)
	}

	o, err := parseArgs([]string{"--up", "-c"}, io.Discard)
	if err != nil || !o.up || !o.claude {
		t.Errorf("--up: %+v %v", o, err)
	}
	if _, err := parseArgs([]string{"--up", "--clean"}, io.Discard); err == nil {
		t.Error("--up --clean accepted")
	}
}

func registerAs0(options) error { return errors.New("must not register") }

func TestClaudeBinFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix layout")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	if _, err := claudeBin(); err == nil {
		t.Error("no claude anywhere must fail")
	}
	bin := filepath.Join(home, ".local", "bin", "claude")
	os.MkdirAll(filepath.Dir(bin), 0755)
	os.WriteFile(bin, []byte("#!/bin/sh\n"), 0755)
	if got, err := claudeBin(); err != nil || got != bin {
		t.Errorf("fallback: %q %v", got, err)
	}
}
