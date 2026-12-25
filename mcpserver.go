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

// The MCP server (spec/22-mcpserver.md, ported from upstream trustant/trustant):
// /mcp on the trustant.<domain> host, through which an external agent edits,
// deploys and saves one app at a time. The bridge that runs next to the agent,
// cmd/trumcp, owns the bearer token. No TruACP, Pi or Vite runs for it.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/buildinfo"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/workfiles"
)

// ---------------------------------------------------------------------------
// Token
// ---------------------------------------------------------------------------

// mcpTokenPattern bounds what PUT /api/v1/token accepts: long enough to be a
// real secret, and limited to characters that survive a shell, a header and a
// JSON string without quoting.
var mcpTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

// mcpTokenStore is the server-side copy of the bearer token. trumcp generates
// the value and PUTs it to /api/v1/token; the server only stores it.
type mcpTokenStore struct {
	mu    sync.Mutex
	token string
	mtime time.Time
}

var mcpTokens = &mcpTokenStore{}

func mcpTokenPath() string { return settings.StateDir("mcp-token") }

// current returns the active token. The file is read again when its time
// changes, so a manual edit takes effect without a restart. Without a file a
// random token is stored, so /mcp is never open: it stays unusable until a
// client PUTs its own value.
func (s *mcpTokenStore) current() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := mcpTokenPath()
	info, err := os.Stat(path)
	switch {
	case err == nil:
		if s.token != "" && info.ModTime().Equal(s.mtime) {
			return s.token, nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if token := strings.TrimSpace(string(data)); mcpTokenPattern.MatchString(token) {
			s.token, s.mtime = token, info.ModTime()
			return token, nil
		}
	case !os.IsNotExist(err):
		return "", err
	}
	token, err := randomToken(rand.Reader, 32)
	if err != nil {
		return "", err
	}
	if err := s.writeLocked(token); err != nil {
		return "", err
	}
	return token, nil
}

func (s *mcpTokenStore) set(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(token)
}

func (s *mcpTokenStore) writeLocked(token string) error {
	path := mcpTokenPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mcp-token-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(token + "\n")
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	s.token, s.mtime = token, info.ModTime()
	return nil
}

func mcpTokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:8]
}

func validMCPBearer(r *http.Request) bool {
	scheme, got, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	want, err := mcpTokens.current()
	return err == nil && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(want)) == 1
}

// requireMCPBearer answers 401 and returns false without a valid token.
func requireMCPBearer(w http.ResponseWriter, r *http.Request) bool {
	if validMCPBearer(r) {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="trustant"`)
	httpjson.WriteNoStore(w, http.StatusUnauthorized, map[string]any{"error": "missing or invalid bearer token (see trumcp)"})
	return false
}

// handleMCPToken serves /api/v1/token.
//
//   - GET returns the fingerprint of the token, never the token.
//   - PUT {"token": "..."} replaces it and closes every MCP session.
//
// The path is public in the auth middleware because trumcp has no browser
// session. With local login off (the default) a PUT is as open as every other
// API of this host, and crossSiteGuard refuses other sites. With local login on
// it needs the current token as bearer, or a UI session with its CSRF token.
func handleMCPToken(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		token, err := mcpTokens.current()
		if err != nil {
			httpjson.WriteNoStore(w, http.StatusInternalServerError, map[string]any{"error": "could not read the MCP token"})
			return
		}
		httpjson.WriteNoStore(w, http.StatusOK, map[string]any{"set": true, "fingerprint": mcpTokenFingerprint(token)})
	case http.MethodPut:
		if !mcpTokenPutAllowed(r) {
			httpjson.WriteNoStore(w, http.StatusUnauthorized, map[string]any{"error": "authentication required: send the current token as bearer"})
			return
		}
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			httpjson.WriteNoStore(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
			return
		}
		if !mcpTokenPattern.MatchString(req.Token) {
			httpjson.WriteNoStore(w, http.StatusBadRequest, map[string]any{"error": "token must be 32-256 characters of [A-Za-z0-9_-]"})
			return
		}
		if err := mcpTokens.set(req.Token); err != nil {
			httpjson.WriteNoStore(w, http.StatusInternalServerError, map[string]any{"error": "could not save the MCP token"})
			return
		}
		closeMCPSessions()
		httpjson.WriteNoStore(w, http.StatusOK, map[string]any{"ok": true})
	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPut)
	}
}

func mcpTokenPutAllowed(r *http.Request) bool {
	if hostAuth == nil || !hostAuth.enabled || validMCPBearer(r) {
		return true
	}
	session := hostAuth.requestSession(r)
	return session != nil && hostAuth.validCSRFRequest(r, session)
}

// ---------------------------------------------------------------------------
// /mcp endpoint
// ---------------------------------------------------------------------------

// mcpSessionTimeout drops the sessions of clients that left without closing.
// trumcp reconnects by itself when an idle one was dropped.
const mcpSessionTimeout = 12 * time.Hour

var mcpEndpoint = sync.OnceValues(func() (*mcp.Server, http.Handler) {
	server := newTrustantMCPServer()
	return server, mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			SessionTimeout: mcpSessionTimeout,
			// The bearer check already defeats DNS rebinding (the page cannot know
			// the token), and this protection would refuse trustant.127.0.0.1.nip.io.
			DisableLocalhostProtection: true,
			// 5 MB of files_write grow when JSON escapes them.
			MaxRequestBodyBytes: maxRequestBody,
		},
	)
})

func closeMCPSessions() {
	server, _ := mcpEndpoint()
	for session := range server.Sessions() {
		session.Close()
	}
}

func handleMCP(w http.ResponseWriter, r *http.Request) {
	if !requireMCPBearer(w, r) {
		return
	}
	_, handler := mcpEndpoint()
	mcpProxies.refresh()
	handler.ServeHTTP(w, r)
}

// ---------------------------------------------------------------------------
// Server definition
// ---------------------------------------------------------------------------

const mcpInstructions = `Trustant hosts full-stack OpenServerless apps. Through this server you build one app at a time, the
current app, in its Trustant workbench. apps_list shows the apps and which one is current; app_select and
app_create (from a starter or a template, apps_catalog lists them) change it. The current app is the same for
every agent connected to this Trustant, and is separate from the app the user has open in the Trustant web UI.
The first tool call on an app prepares it (checked out, logged in, dependencies installed, functions deployed):
it can answer that the app is still initializing, so call again after a while; app_status shows the state.

Layout: packages/<pkg>/<name>.<ext> or packages/<pkg>/<name>/ are the functions (OpenServerless actions),
src/ is the React frontend.

- Edit with files_list / files_read / files_write / files_delete / files_search.
- Writing a function deploys it at once (ops ide deploy packages/<pkg>/<name>) and the result gives its URL
  <ops_host>/api/my/<pkg>/<name>; a failed deploy is an error with the output. Use deploy:false while writing
  several files of one function, then action_deploy. action_list shows the functions, action_invoke tests one.
- app_show builds the frontend and shows it to the user in the conversation; its calls to /api/my/... reach the
  deployed functions. Call it after every change to the frontend. An agent that shows no MCP Apps gets only the
  outcome of the build: then ask the user to open the app in the Trustant web UI.
- Tools named <server>__<tool> are the app's own MCP servers: its database, cache, vector store and object storage,
  the scaffolding of functions (openserverless__) and the check of the React code (react__). A function that
  openserverless__ creates or changes is deployed with action_deploy.
- app_save commits the work and deploys the whole app, as Commit in the web UI does.
- app_workbench opens a view where the user browses the app's data, calls its functions and edits its files.
- app_publish opens a view where the user publishes the app to production; publish_status gives the outcome.
- apps_list opens a view where the user sets the app's variables, pushes it to GitHub or deletes it. Only the
  user does these. Never ask the user for a license, token or password in the conversation.

Before writing code read the resources trustant://instructions/openserverless and
trustant://instructions/contract (or use the build_fullstack_app prompt): they are the rules
every Trustant app must follow. trustant://app/agents is the current app's AGENTS.md.`

// mcpServerIcons is the Trustant logo, as a data URI, that agents show next to
// the server.
func mcpServerIcons() []mcp.Icon {
	svg, err := embeddedWeb.ReadFile("web/trustant-logo.svg")
	if err != nil {
		return nil
	}
	return []mcp.Icon{{Source: "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(svg), MIMEType: "image/svg+xml", Sizes: []string{"any"}}}
}

func newTrustantMCPServer() *mcp.Server {
	version := buildinfo.Version
	if version == "" {
		version = "dev"
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "trustant", Title: "Trustant", Version: version, Icons: mcpServerIcons()},
		&mcp.ServerOptions{Instructions: mcpInstructions})
	registerMCPAppsTools(server)
	registerMCPLifecycleTools(server)
	registerMCPFileTools(server)
	registerMCPActionTools(server)
	registerMCPAppView(server)
	registerMCPPublish(server)
	registerMCPAppsView(server)
	registerMCPWorkbench(server)
	mcpProxies.attach(server)
	registerMCPResources(server)
	return server
}

// mcpStructured is a tool answer that a view reads as data.
type mcpStructured map[string]any

// mcpText is a tool result holding a string, or v as indented JSON.
func mcpText(v any) *mcp.CallToolResult {
	text, ok := v.(string)
	if !ok {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return mcpFailure(err)
		}
		text = string(data)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// mcpFailure reports err to the agent as a failed tool call.
func mcpFailure(err error) *mcp.CallToolResult {
	result := mcpText(err.Error())
	result.IsError = true
	return result
}

// addMCPTool registers a tool whose handler returns what mcpText accepts, or an
// error for the agent to read.
func addMCPTool[In any](server *mcp.Server, tool *mcp.Tool, handler func(context.Context, In) (any, error)) {
	mcp.AddTool(server, tool, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		out, err := handler(ctx, in)
		if err != nil {
			return mcpFailure(err), nil, nil
		}
		result := mcpText(out)
		if data, ok := out.(mcpStructured); ok {
			result.StructuredContent = data
		}
		return result, nil, nil
	})
}

func mcpReadOnlyTool() *mcp.ToolAnnotations { return &mcp.ToolAnnotations{ReadOnlyHint: true} }

// ---------------------------------------------------------------------------
// Lifecycle tools
// ---------------------------------------------------------------------------

type mcpNoArgs struct{}

type mcpSaveArgs struct {
	Message string `json:"message,omitempty" jsonschema:"commit message"`
}

func registerMCPLifecycleTools(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "app_status", Annotations: mcpReadOnlyTool(),
		Description: "Status of the current app: init state, OpenServerless host, its functions with their deploy state, its frontend, its MCP servers and git status. " +
			"In frontend, published is the page the app serves, deployed by app_save, and app_show the one shown in the conversation: stale there only means that app_show would build it again."},
		func(ctx context.Context, _ mcpNoArgs) (any, error) {
			state := mcpInit.snapshot()
			status := map[string]any{"app": state.App, "init": state}
			if state.State != mcpReady {
				return status, nil
			}
			if host, err := opsHost(state.App); err == nil {
				status["ops_host"] = host
			}
			status["actions"] = actionStatus(state.App)
			if root, err := mcpAppRoot(state.App); err == nil {
				status["frontend"] = frontendStatus(state.App, root)
			}
			status["mcp_servers"] = mcpProxies.status()
			if git, err := callMCPAPI(ctx, http.MethodGet, "/api/git/status/"+state.App, nil); err == nil {
				status["git"] = git
			} else {
				status["git"] = map[string]string{"error": err.Error()}
			}
			return status, nil
		})

	addMCPTool(server, &mcp.Tool{Name: "app_save",
		Description: "Commit the current app's changes into its Trustant repository and deploy the whole app (the web UI's Commit), so the UI and publishing see them."},
		func(ctx context.Context, in mcpSaveArgs) (any, error) {
			app, err := mcpInit.ready(ctx)
			if err != nil {
				return nil, err
			}
			message := in.Message
			if message == "" {
				message = "Saved from MCP"
			}
			if mcpPublish.publishing() {
				return nil, errMCPPublishing
			}
			unlock := lockRuntimeLifecycle("MCP save " + app)
			defer unlock()
			root, err := mcpAppRoot(app)
			if err != nil {
				return nil, err
			}
			answer, deployed := commitAndDeploy(root, app, message)
			if problem := answer["error"]; problem != "" {
				return nil, errors.New(problem)
			}
			if deployed {
				mcpDeploys.recordAll(app, root)
			}
			return answer["message"], nil
		})
}

// ---------------------------------------------------------------------------
// Resources and prompt
// ---------------------------------------------------------------------------

var mcpSkillNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

const mcpSkillURI = "trustant://app/skills/"

func markdownResource(uri, text string) *mcp.ReadResourceResult {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: "text/markdown", Text: text}}}
}

// readMCPAppResource reads a file of the current app as the resource uri.
func readMCPAppResource(uri, rel string) (*mcp.ReadResourceResult, error) {
	root, err := mcpAppRoot(mcpApp())
	if err != nil {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	inside, err := resolveMCPPath(root, rel)
	if err != nil || mcpPrivate(inside) {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	data, err := workfiles.ReadWorkbenchFile(root, inside, workfiles.MaxViewableFileSize)
	if err != nil {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	return markdownResource(uri, string(data)), nil
}

func registerMCPResources(server *mcp.Server) {
	for _, r := range []struct{ uri, name, description, text string }{
		{"trustant://instructions/openserverless", "openserverless-instructions", "How to build full-stack OpenServerless apps in Trustant (read first).", openserverlessInstructionsMd},
		{"trustant://instructions/contract", "openserverless-contract", "The source contract every Trustant app must satisfy.", openserverlessContractMd},
		{"trustant://instructions/app-agents", "app-agents", "Agent rules for Trustant apps (the managed AGENTS.md block).", appAgentsMd},
	} {
		server.AddResource(&mcp.Resource{URI: r.uri, Name: r.name, Description: r.description, MIMEType: "text/markdown"},
			func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return markdownResource(r.uri, r.text), nil
			})
	}

	const agentsURI = "trustant://app/agents"
	server.AddResource(&mcp.Resource{URI: agentsURI, Name: "app-agents-md", Description: "The current app's AGENTS.md (managed block plus app-local notes).", MIMEType: "text/markdown"},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return readMCPAppResource(agentsURI, "AGENTS.md")
		})

	server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: mcpSkillURI + "{name}", Name: "app-skill", Description: "A skill of the current app (.agents/skills/<name>/SKILL.md). List them with files_list path=.agents/skills.", MIMEType: "text/markdown"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			name := strings.TrimPrefix(req.Params.URI, mcpSkillURI)
			if !mcpSkillNamePattern.MatchString(name) {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return readMCPAppResource(req.Params.URI, ".agents/skills/"+name+"/SKILL.md")
		})

	server.AddPrompt(&mcp.Prompt{Name: "build_fullstack_app", Description: "Instructions for building a full-stack OpenServerless app with Trustant.",
		Arguments: []*mcp.PromptArgument{{Name: "goal", Description: "what the app should do"}}},
		func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			text := mcpInstructions +
				"\n\n# OpenServerless instructions\n\n" + openserverlessInstructionsMd +
				"\n\n# Source contract\n\n" + openserverlessContractMd
			if goal := req.Params.Arguments["goal"]; goal != "" {
				text += "\n\n# Goal\n\n" + goal + "\n"
			}
			return &mcp.GetPromptResult{
				Description: "Build a full-stack OpenServerless app with Trustant",
				Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}},
			}, nil
		})
}
