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

// The app's own MCP servers (postgres, redis, milvus, s3, openserverless, react)
// on /mcp (spec/22-mcpserver.md). Trustant starts them from the private config
// the launch writes (writeManagedMCPConfigs) and registers every tool as
// <server>__<tool>, so their credentials stay on this host.
//
// The tools seen once are kept in a file. Until their server runs they stay
// listed and answer with an error: some agents (Codex) read the list only once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/buildinfo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/proc"
)

const (
	// The openserverless server runs through tsx, which starts slowly.
	mcpProxyStart = 90 * time.Second
	// A server that is down is started again by a request, but not by each one.
	mcpProxyRetry = time.Minute
	// The last protocol with the plain initialize. The SDK's default first sends
	// server/discover, which the Python servers reject with a long error.
	mcpProxyProtocol = "2025-11-25"
)

type mcpServerEntry struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
}

// mcpProxied is one server of the app. Without a session it is down.
type mcpProxied struct {
	entry   mcpServerEntry
	session *mcp.ClientSession
	cmd     *exec.Cmd
	problem string    // why it is down
	tried   time.Time // when it was started last
}

type mcpProxyManager struct {
	start func(ctx context.Context, root, name string, entry mcpServerEntry) (*mcp.ClientSession, *exec.Cmd, error)
	cache func() (string, error)

	syncing sync.Mutex // one synchronization at a time

	mu      sync.Mutex
	server  *mcp.Server
	app     string
	config  time.Time // of the private config the servers come from
	servers map[string]*mcpProxied
	listed  map[string][]string // the registered tools of each server
}

var mcpProxies = newMCPProxyManager()

func newMCPProxyManager() *mcpProxyManager {
	return &mcpProxyManager{start: startMCPProxied, cache: mcpProxyCachePath,
		servers: map[string]*mcpProxied{}, listed: map[string][]string{}}
}

func mcpProxyCachePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "trustant", "runtime", "mcp-tools.json"), nil
}

// attach registers the tools known from earlier runs on server.
func (m *mcpProxyManager) attach(server *mcp.Server) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.server = server
	m.listed = map[string][]string{}
	for name, tools := range m.loadCache() {
		m.registerLocked(name, tools)
	}
}

// trumcp answers a list of the tools without asking Trustant, so an app that
// became ready starts its servers without waiting for a request.
func init() {
	mcpInit.onReady = func() {
		mcpProxies.syncing.Lock()
		defer mcpProxies.syncing.Unlock()
		mcpProxies.sync()
	}
}

// refresh brings the servers in line with the current app in the background, at
// every /mcp request: one that ended starts again.
func (m *mcpProxyManager) refresh() {
	if !m.syncing.TryLock() {
		return
	}
	go func() {
		defer m.syncing.Unlock()
		m.sync()
	}()
}

func (m *mcpProxyManager) sync() {
	app, root, ok := readyMCPApp()
	if !ok {
		app = ""
	}
	path, modified := "", time.Time{}
	if ok {
		var err error
		if path, err = managedMCPConfigPath(root); err == nil {
			if info, err := os.Stat(path); err == nil {
				modified = info.ModTime()
			}
		}
	}

	m.mu.Lock()
	changed := app != m.app || !modified.Equal(m.config)
	m.mu.Unlock()
	if changed {
		m.stop()
		entries := map[string]mcpServerEntry{}
		if app != "" {
			entries = readMCPProxyConfig(path)
			if err := isolateMCPRuntime(app, root, path, entries); err != nil {
				log.Printf("MCP servers of %s: %s", app, err)
			}
		}
		m.mu.Lock()
		m.app, m.config = app, modified
		for name, entry := range entries {
			m.servers[name] = &mcpProxied{entry: entry, problem: "starting"}
		}
		if app != "" {
			// Tools of servers this app does not have would only mislead.
			for name, tools := range m.listed {
				if _, ok := entries[name]; !ok {
					m.server.RemoveTools(tools...)
					delete(m.listed, name)
				}
			}
			cache := m.loadCache()
			for name := range entries {
				if m.listed[name] == nil {
					m.registerLocked(name, cache[name])
				}
			}
		}
		m.mu.Unlock()
	}

	var wait sync.WaitGroup
	m.mu.Lock()
	for name, proxied := range m.servers {
		if proxied.session == nil && time.Since(proxied.tried) >= mcpProxyRetry {
			proxied.tried = time.Now()
			wait.Go(func() { m.run(root, name, proxied) })
		}
	}
	m.mu.Unlock()
	wait.Wait()
}

// run starts one server and registers its tools.
func (m *mcpProxyManager) run(root, name string, proxied *mcpProxied) {
	ctx, cancel := context.WithTimeout(context.Background(), mcpProxyStart)
	defer cancel()
	session, cmd, err := m.start(ctx, root, name, proxied.entry)
	var tools []*mcp.Tool
	if err == nil {
		for tool, listErr := range session.Tools(ctx, nil) {
			if listErr != nil {
				err = fmt.Errorf("listing the tools: %w", listErr)
				closeMCPProxied(session, cmd)
				break
			}
			tools = append(tools, tool)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		proxied.problem = err.Error()
		log.Printf("MCP server %s of %s did not start: %s", name, m.app, err)
		return
	}
	proxied.session, proxied.cmd, proxied.problem = session, cmd, ""
	m.registerLocked(name, tools)
	m.saveCache(name, tools)
	go func() {
		_ = session.Wait()
		m.mu.Lock()
		stopped := proxied.session == session
		if stopped { // by itself: stop clears it first
			proxied.session, proxied.problem = nil, "the server stopped"
		}
		m.mu.Unlock()
		if stopped {
			closeMCPProxied(session, cmd)
		}
	}()
}

// stop ends every server. Their tools stay listed.
func (m *mcpProxyManager) stop() {
	m.mu.Lock()
	stopped := m.servers
	m.servers = map[string]*mcpProxied{}
	m.app, m.config = "", time.Time{}
	type running struct {
		session *mcp.ClientSession
		cmd     *exec.Cmd
	}
	open := []running{}
	for _, proxied := range stopped {
		if proxied.session != nil {
			open = append(open, running{proxied.session, proxied.cmd})
			proxied.session = nil
		}
	}
	m.mu.Unlock()
	var wait sync.WaitGroup
	for _, one := range open {
		wait.Go(func() { closeMCPProxied(one.session, one.cmd) })
	}
	wait.Wait()
}

// status is what app_status says about the servers.
func (m *mcpProxyManager) status() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := map[string]string{}
	for name, proxied := range m.servers {
		if proxied.session != nil {
			status[name] = fmt.Sprintf("ok (%d tools)", len(m.listed[name]))
		} else {
			status[name] = proxied.problem
		}
	}
	return status
}

// ---------------------------------------------------------------------------
// Tools
// ---------------------------------------------------------------------------

var mcpProxyUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// mcpProxyToolName is <server>__<tool> with what agents accept in a tool name.
func mcpProxyToolName(server, tool string) string {
	name := mcpProxyUnsafe.ReplaceAllString(server, "_") + "__" + mcpProxyUnsafe.ReplaceAllString(tool, "_")
	return name[:min(len(name), 64)]
}

// registerLocked replaces the listed tools of a server.
func (m *mcpProxyManager) registerLocked(name string, tools []*mcp.Tool) {
	names := []string{}
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		registered := &mcp.Tool{Name: mcpProxyToolName(name, tool.Name), Title: tool.Title,
			Description: "[" + name + "] " + tool.Description, InputSchema: tool.InputSchema, Annotations: tool.Annotations}
		if err := addMCPProxyTool(m.server, registered, m.forward(name, tool.Name)); err != nil {
			log.Printf("MCP server %s: tool %s left out: %s", name, tool.Name, err)
			continue
		}
		names = append(names, registered.Name)
	}
	gone := slices.DeleteFunc(slices.Clone(m.listed[name]), func(old string) bool { return slices.Contains(names, old) })
	if len(gone) > 0 {
		m.server.RemoveTools(gone...)
	}
	m.listed[name] = names
}

// addMCPProxyTool returns as an error what the SDK panics on: a schema that is
// not one of an object.
func addMCPProxyTool(server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandler) (err error) {
	defer func() {
		if problem := recover(); problem != nil {
			err = fmt.Errorf("%v", problem)
		}
	}()
	server.AddTool(tool, handler)
	return nil
}

func (m *mcpProxyManager) forward(name, tool string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if _, err := mcpInit.ready(ctx); err != nil {
			return mcpFailure(err), nil
		}
		m.mu.Lock()
		var session *mcp.ClientSession
		problem := "starting"
		if proxied := m.servers[name]; proxied != nil {
			session, problem = proxied.session, proxied.problem
		}
		m.mu.Unlock()
		if session == nil {
			return mcpFailure(fmt.Errorf("the %s MCP server of the app is not available (%s): try again in a minute, app_status shows it", name, problem)), nil
		}
		params := &mcp.CallToolParams{Name: tool}
		if len(req.Params.Arguments) > 0 {
			params.Arguments = req.Params.Arguments
		}
		result, err := session.CallTool(ctx, params)
		if err != nil {
			return mcpFailure(fmt.Errorf("%s: %w", name, err)), nil
		}
		return result, nil
	}
}

func (m *mcpProxyManager) loadCache() map[string][]*mcp.Tool {
	tools := map[string][]*mcp.Tool{}
	path, err := m.cache()
	if err != nil {
		return tools
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return tools
	}
	if err := json.Unmarshal(data, &tools); err != nil {
		log.Printf("ignoring %s: %s", path, err)
		return map[string][]*mcp.Tool{}
	}
	return tools
}

func (m *mcpProxyManager) saveCache(name string, tools []*mcp.Tool) {
	path, err := m.cache()
	if err == nil {
		cache := m.loadCache()
		cache[name] = tools
		err = writeJSONAtomic(path, cache, 0o600)
	}
	if err != nil {
		log.Printf("the MCP tool list was not saved: %s", err)
	}
}

// ---------------------------------------------------------------------------
// Starting a server
// ---------------------------------------------------------------------------

// readMCPProxyConfig reads the private config of an app, without the servers its
// Vite dev server hosts (Agentic React): none runs here.
func readMCPProxyConfig(path string) map[string]mcpServerEntry {
	var config struct {
		Servers map[string]mcpServerEntry `json:"mcpServers"`
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &config)
	}
	if err != nil {
		log.Printf("no MCP servers of the app: %s", err)
	}
	maps.DeleteFunc(config.Servers, func(_ string, entry mcpServerEntry) bool {
		address, err := url.Parse(entry.URL)
		return entry.URL != "" && (err != nil || address.Port() == "5173")
	})
	return config.Servers
}

// isolateMCPRuntime gives the servers that read TRUSTANT_RUNTIME_CONFIG a manifest
// of this app. The one of the launch names the app open in Edit, and the React
// server refuses to work on another.
func isolateMCPRuntime(app, root, config string, entries map[string]mcpServerEntry) error {
	const variable = "TRUSTANT_RUNTIME_CONFIG"
	manifest := filepath.Join(filepath.Dir(config), "mcp-runtime.json")
	for _, entry := range entries {
		if entry.Env[variable] != "" {
			entry.Env[variable] = manifest
		}
	}
	return writeJSONAtomic(manifest, trustantPiRuntimeManifest{
		Version: trustantPiRuntimeManifestVersion,
		Workbenches: []trustantPiRuntimeWorkbench{{
			App: app, Workspace: root, RequiredMCPServers: slices.Sorted(maps.Keys(entries)), MCPConfig: config,
		}},
	}, 0o600)
}

func startMCPProxied(ctx context.Context, root, name string, entry mcpServerEntry) (*mcp.ClientSession, *exec.Cmd, error) {
	var transport mcp.Transport
	var cmd *exec.Cmd
	switch {
	case entry.URL != "":
		transport = &mcp.StreamableClientTransport{Endpoint: entry.URL}
	case entry.Command != "":
		cmd = exec.Command(entry.Command, entry.Args...)
		cmd.Dir = root
		cmd.Env = envsafe.WithoutAuthEnvironment(os.Environ())
		for key, value := range entry.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		cmd.Stderr = &mcpProxyLog{name: name}
		cmd.SysProcAttr = proc.GroupAttr()
		transport = &mcp.CommandTransport{Command: cmd, TerminateDuration: 3 * time.Second}
	default:
		return nil, nil, errors.New("it has neither a command nor a URL")
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "trustant", Version: buildinfo.Version}, nil)
	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: mcpProxyProtocol})
	if err != nil {
		killMCPProxied(cmd)
		return nil, nil, err
	}
	return session, cmd, nil
}

func closeMCPProxied(session *mcp.ClientSession, cmd *exec.Cmd) {
	_ = session.Close()
	killMCPProxied(cmd)
}

// killMCPProxied ends what the server started and left behind: npx and tsx run
// the real program as a child.
func killMCPProxied(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = proc.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// mcpProxyLog copies what a server writes to stderr to the Trustant log, by lines.
type mcpProxyLog struct {
	name string
	rest string
}

func (l *mcpProxyLog) Write(data []byte) (int, error) {
	lines := strings.Split(l.rest+string(data), "\n")
	l.rest = lines[len(lines)-1]
	for _, line := range lines[:len(lines)-1] {
		log.Printf("MCP server %s: %s", l.name, strings.TrimRight(line, "\r"))
	}
	return len(data), nil
}
