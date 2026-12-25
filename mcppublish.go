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

// Publishing from an agent (spec/22-mcpserver.md): app_publish opens a view with
// the steps of the web UI's Publish: license, production host, deploy. The user
// types the license, the provisioning token and the password there. They reach
// Trustant through tools the model does not see, and no answer carries them.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/settings"
)

const (
	mcpPublishURI     = "ui://trustant/publish.html"
	mcpPublishTimeout = 30 * time.Minute
	mcpPublishLines   = 60
	mcpBridgeMark     = "<!--TRUSTANT-BRIDGE-->"
	mcpViewKeyMark    = "__TRUSTANT_VIEW_KEY__"
)

//go:embed mcpviews/publish.html
var mcpPublishPage string

//go:embed mcpviews/bridge.js
var mcpViewBridge string

// ---------------------------------------------------------------------------
// The view key
// ---------------------------------------------------------------------------

// mcpViewKey is in the pages of the views, and the tools that act for the user
// want it. Hosts without MCP Apps list those tools to the model: it must not
// publish or delete because it found one. This is no secret from an agent that reads the
// page on purpose. It follows the token, so a page the host kept stays valid.
func mcpViewKey() (string, error) {
	token, err := mcpTokens.current()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte("publish view:" + token))
	return hex.EncodeToString(sum[:16]), nil
}

func checkMCPViewKey(got string) error {
	want, err := mcpViewKey()
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return errors.New("only a view can do this: open it with app_publish, app_workbench or apps_list, and the user goes on there")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Calling a streaming API
// ---------------------------------------------------------------------------

// apiStream is an apiRecorder for an API that reports its progress (internal/progress):
// it hands every event on and keeps the last answer as the body.
type apiStream struct {
	apiRecorder
	pending []byte
	event   func(kind string, data []byte)
}

func (s *apiStream) Flush() {}

func (s *apiStream) Write(data []byte) (int, error) {
	if s.header.Get("Content-Type") != "text/event-stream" {
		return s.apiRecorder.Write(data)
	}
	s.pending = append(s.pending, data...)
	for {
		event, rest, ok := bytes.Cut(s.pending, []byte("\n\n"))
		if !ok {
			return len(data), nil
		}
		s.pending = rest
		head, payload, _ := strings.Cut(string(event), "\ndata: ")
		switch kind := strings.TrimPrefix(head, "event: "); kind {
		case "done", "error":
			s.body.Reset()
			s.body.WriteString(payload)
		default:
			s.event(kind, []byte(payload))
		}
	}
}

// callMCPStream posts body to a streaming API in process and returns its answer.
func callMCPStream(ctx context.Context, path string, body any, event func(kind string, data []byte)) (map[string]any, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	stream := &apiStream{apiRecorder: apiRecorder{header: http.Header{}}, event: event}
	http.DefaultServeMux.ServeHTTP(stream, req)
	text := bytes.TrimSpace(stream.body.Bytes())
	var answer map[string]any
	if err := json.Unmarshal(text, &answer); err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case len(text) == 0:
			return nil, errors.New("Trustant gave no answer")
		}
		return nil, errors.New(string(text)) // http.Error
	}
	if problem, _ := answer["error"].(string); problem != "" {
		return nil, errors.New(problem)
	}
	return answer, nil
}

// ---------------------------------------------------------------------------
// The job
// ---------------------------------------------------------------------------

// Kinds of mcpPublish.
const (
	mcpJobProvision = "provision"
	mcpJobPublish   = "publish"
)

type mcpJobState struct {
	ID       int            `json:"id"`
	App      string         `json:"app,omitempty"`
	Kind     string         `json:"kind,omitempty"`
	State    string         `json:"state"` // none, running, done, failed
	Stage    int            `json:"stage"`
	Total    int            `json:"total"`
	Message  string         `json:"message,omitempty"`
	Error    string         `json:"error,omitempty"`
	Result   map[string]any `json:"result,omitempty"`
	Finished string         `json:"finished,omitempty"`
	Output   []string       `json:"output,omitempty"`
}

// mcpJob is the operation a view started last. It goes on when the view is closed.
type mcpJob struct {
	mu    sync.Mutex
	state mcpJobState
}

func newMCPJob() *mcpJob { return &mcpJob{state: mcpJobState{State: "none"}} }

// errMCPPublishing is for a deploy that would wait for minutes behind a publish.
var errMCPPublishing = errors.New("the user is publishing an app: nothing can be deployed until it ends, publish_status shows it. Then use action_deploy")

// mcpPublish is the provision or publish of the publish view.
var mcpPublish = newMCPJob()

func (j *mcpJob) snapshot(withOutput bool) mcpJobState {
	j.mu.Lock()
	defer j.mu.Unlock()
	state := j.state
	state.Output = nil
	if withOutput {
		state.Output = append(state.Output, j.state.Output...)
	}
	return state
}

func (j *mcpJob) publishing() bool {
	state := j.snapshot(false)
	return state.State == "running" && state.Kind == mcpJobPublish
}

// start runs an operation on app in the background.
func (j *mcpJob) start(app, kind string, run func(context.Context, *mcpJob) (map[string]any, error)) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.state.State == "running" {
		return fmt.Errorf("the %s of %s is still running", j.state.Kind, j.state.App)
	}
	j.state = mcpJobState{ID: j.state.ID + 1, App: app, Kind: kind, State: "running", Message: "Starting..."}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpPublishTimeout)
		defer cancel()
		var answer map[string]any
		err := errors.New("the operation stopped unexpectedly")
		defer func() {
			if problem := recover(); problem != nil {
				err = fmt.Errorf("the operation stopped unexpectedly: %v", problem)
			}
			j.mu.Lock()
			defer j.mu.Unlock()
			j.state.State, j.state.Finished = "done", time.Now().Format(time.RFC3339)
			if err != nil {
				j.state.State, j.state.Error = "failed", err.Error()
			}
			j.state.Result = publicJobResult(answer)
		}()
		answer, err = run(ctx, j)
	}()
	return nil
}

func (j *mcpJob) progress(message string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state.Message = message
}

func (j *mcpJob) event(kind string, data []byte) {
	var event struct {
		Stage   int    `json:"stage"`
		Total   int    `json:"total"`
		Message string `json:"message"`
		Line    string `json:"line"`
	}
	if json.Unmarshal(data, &event) != nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	switch kind {
	case "progress":
		j.state.Stage, j.state.Total, j.state.Message = event.Stage, event.Total, event.Message
	case "output":
		j.state.Output = append(j.state.Output, event.Line)
		j.state.Output = j.state.Output[max(0, len(j.state.Output)-mcpPublishLines):]
	}
}

// publicJobResult keeps what the view and the agent need from the answer of the
// API. The rest stays out: the password, and the values an import could take.
func publicJobResult(answer map[string]any) map[string]any {
	result := map[string]any{}
	for _, key := range []string{"message", "needs_token", "token_invalid", "needs_config", "host", "apihost", "user", "exists", "url"} {
		if value, ok := answer[key]; ok {
			result[key] = value
		}
	}
	if pending, ok := answer["pending_imports"].([]any); ok && len(pending) > 0 {
		names := []string{}
		for _, item := range pending {
			if row, ok := item.(map[string]any); ok {
				if name, ok := row["name"].(string); ok {
					names = append(names, name)
				}
			}
		}
		result["pending_imports"] = names
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// ---------------------------------------------------------------------------
// Tools and view
// ---------------------------------------------------------------------------

// publishState is what the view needs to choose its step.
func publishState(app string) mcpStructured {
	license := currentLicenseStatus()
	production := map[string]any{"configured": false}
	if cfg, err := loadWorkspaceConfig(); err == nil && cfg.Apps[app] != nil {
		settings := cfg.Apps[app].Production
		host, user, password := settings["OPS_APIHOST"], settings["OPS_USER"], settings["OPS_PASSWORD"] != ""
		production = map[string]any{"apihost": host, "user": user, "password_set": password,
			"configured": host != "" && user != "" && password}
		if address, err := provisionedAppURL(host, user); err == nil && host != "" && user != "" {
			production["url"] = address
		}
	}
	return mcpStructured{"app": app, "license": license, "license_needed": settings.EnableLicense, "production": production}
}

type mcpViewKeyArgs struct {
	Key string `json:"key" jsonschema:"given by the publish view"`
}

type mcpLicenseArgs struct {
	mcpViewKeyArgs
	License string `json:"license" jsonschema:"the license the user typed in the view"`
}

type mcpProvisionArgs struct {
	mcpViewKeyArgs
	Token string `json:"token,omitempty" jsonschema:"the provisioning token the user typed in the view"`
}

type mcpPublishArgs struct {
	mcpViewKeyArgs
	Apihost  string `json:"apihost,omitempty" jsonschema:"production API host"`
	User     string `json:"user,omitempty" jsonschema:"production user"`
	Password string `json:"password,omitempty" jsonschema:"the password the user typed in the view"`
}

func registerMCPPublish(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "app_publish", Meta: mcpViewTool(mcpPublishURI), Annotations: mcpReadOnlyTool(),
		Description: "Open the publish view of the current app, where the user installs the license, chooses the production host and publishes. " +
			"It publishes nothing by itself. Call publish_status for the outcome. In an agent that shows no MCP Apps the user publishes from the Trustant web UI."},
		func(ctx context.Context, _ mcpNoArgs) (any, error) {
			return withMCPApp(ctx, func(app, _ string) (any, error) {
				state := publishState(app)
				state["note"] = "the user completes this in the view: do not ask for a license, a token or a password"
				return state, nil
			})
		})

	addMCPTool(server, &mcp.Tool{Name: "publish_status", Annotations: mcpReadOnlyTool(),
		Description: "The last operation started in the publish view: its state, and the outcome or the error."},
		func(context.Context, mcpNoArgs) (any, error) { return mcpPublish.snapshot(false), nil })

	addMCPTool(server, &mcp.Tool{Name: "publish_state", Meta: mcpViewOnly(), Annotations: mcpReadOnlyTool(),
		Description: "For the publish view only: the license, the production host and the last operation."},
		func(context.Context, mcpNoArgs) (any, error) {
			app := mcpApp()
			if app == "" {
				return nil, errNoMCPApp
			}
			state := publishState(app)
			state["job"] = mcpPublish.snapshot(true)
			return state, nil
		})

	addMCPTool(server, &mcp.Tool{Name: "publish_progress", Meta: mcpViewOnly(), Annotations: mcpReadOnlyTool(),
		Description: "For the publish view only: the last operation with its output."},
		func(context.Context, mcpNoArgs) (any, error) {
			return mcpStructured{"job": mcpPublish.snapshot(true)}, nil
		})

	addMCPTool(server, &mcp.Tool{Name: "license_set", Meta: mcpViewOnly(), Description: "For the publish view only: install a license."},
		func(ctx context.Context, in mcpLicenseArgs) (any, error) {
			if err := checkMCPViewKey(in.Key); err != nil {
				return nil, err
			}
			if _, err := callMCPAPI(ctx, http.MethodPost, "/api/license", map[string]any{"license": in.License}); err != nil {
				return nil, err
			}
			return "installed", nil
		})

	// start runs an operation of the view on the current app, once it is prepared.
	start := func(ctx context.Context, key, kind, path string, body map[string]any) (any, error) {
		if err := checkMCPViewKey(key); err != nil {
			return nil, err
		}
		app, err := mcpInit.ready(ctx)
		if err != nil {
			return nil, err
		}
		body["name"] = app
		if err := mcpPublish.start(app, kind, func(ctx context.Context, job *mcpJob) (map[string]any, error) {
			return callMCPStream(ctx, path, body, job.event)
		}); err != nil {
			return nil, err
		}
		return mcpStructured{"job": mcpPublish.snapshot(true)}, nil
	}

	addMCPTool(server, &mcp.Tool{Name: "publish_provision", Meta: mcpViewOnly(),
		Description: "For the publish view only: create the app on the license host."},
		func(ctx context.Context, in mcpProvisionArgs) (any, error) {
			return start(ctx, in.Key, mcpJobProvision, "/api/publish/provision", map[string]any{"token": in.Token})
		})

	addMCPTool(server, &mcp.Tool{Name: "publish_run", Meta: mcpViewOnly(), Description: "For the publish view only: publish the app."},
		func(ctx context.Context, in mcpPublishArgs) (any, error) {
			return start(ctx, in.Key, mcpJobPublish, "/api/publish/remote",
				map[string]any{"apihost": strings.TrimSpace(in.Apihost), "user": strings.TrimSpace(in.User), "password": in.Password})
		})

	addMCPView(server, mcpPublishURI, "publish-view", "Publish", "Publishing the current app, shown by app_publish.", mcpViewPage(mcpPublishPage))
}
