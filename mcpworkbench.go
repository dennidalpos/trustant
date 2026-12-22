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

// The workbench view of the MCP server (spec/22-mcpserver.md): app_workbench opens
// mcpviews/workbench.html, where the user browses the data of the current app
// (browse.go), calls its functions and edits its files.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpWorkbenchURI = "ui://trustant/workbench.html"

//go:embed mcpviews/workbench.html
var workbenchPage string

// viewPage puts the bridge, with the key of the view tools, into a page.
func viewPage(page, key string) string {
	bridge := "<script>" + strings.Replace(mcpViewBridge, mcpViewKeyMark, key, 1) + "</script>"
	return strings.Replace(page, mcpBridgeMark, bridge, 1)
}

// mcpViewPage is viewPage for a view of the MCP server.
func mcpViewPage(page string) func(context.Context) string {
	return func(context.Context) string {
		key, _ := mcpViewKey() // without one the view reports the refusal
		return viewPage(page, key)
	}
}

// ---------------------------------------------------------------------------
// Files
// ---------------------------------------------------------------------------

func codeList(_ context.Context, app string, in mcpListArgs) (map[string]any, error) {
	root, err := mcpAppRoot(app)
	if err != nil {
		return nil, err
	}
	out, err := mcpListFiles(root, in)
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

func codeRead(_ context.Context, app string, in mcpReadArgs) (map[string]any, error) {
	root, err := mcpAppRoot(app)
	if err != nil {
		return nil, err
	}
	out, err := mcpReadFile(root, in)
	if err != nil {
		return nil, err
	}
	if text, ok := out.(string); ok {
		return map[string]any{"path": in.Path, "text": text, "read_only": mcpReadOnly(in.Path)}, nil
	}
	return map[string]any{"path": in.Path, "binary": true, "size": out.(map[string]any)["size"]}, nil
}

func codeWrite(ctx context.Context, app string, in mcpWriteArgs) (map[string]any, error) {
	root, err := mcpAppRoot(app)
	if err != nil {
		return nil, err
	}
	rel, _, err := mcpWriteFile(root, in)
	if err != nil {
		return nil, err
	}
	report, err := deployAfterChange(ctx, app, root, rel)
	return codeChanged("Saved "+rel+".", report, err)
}

func codeDelete(ctx context.Context, app string, in mcpDeleteArgs) (map[string]any, error) {
	root, err := mcpAppRoot(app)
	if err != nil {
		return nil, err
	}
	before := listActions(root)
	rel, err := mcpDeleteFile(root, in)
	if err != nil {
		return nil, err
	}
	report, err := undeployAfterDelete(ctx, app, root, rel, before)
	return codeChanged("Deleted "+rel+".", report, err)
}

// codeChanged is the outcome of a change: the file stays changed when the deploy
// of its function fails.
func codeChanged(done, report string, err error) (map[string]any, error) {
	out := map[string]any{"message": strings.TrimSpace(done + "\n" + report)}
	if err != nil {
		out["problem"] = err.Error()
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Tools and view
// ---------------------------------------------------------------------------

var workbenchTabs = []string{"api", "code", "postgres", "redis", "milvus", "web", "data"}

type mcpWorkbenchArgs struct {
	Tab string `json:"tab,omitempty" jsonschema:"what to open: api, code, postgres, redis, milvus, web (public files) or data (private files)"`
}

type mcpViewCallArgs struct {
	mcpViewKeyArgs
	App       string         `json:"app" jsonschema:"the app the view shows"`
	Name      string         `json:"name" jsonschema:"the function of the view"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"its arguments"`
}

func callFromView(ctx context.Context, in mcpViewCallArgs) (*mcp.CallToolResult, error) {
	if err := checkMCPViewKey(in.Key); err != nil {
		return nil, err
	}
	call, ok := viewCalls[in.Name]
	if !ok {
		return nil, fmt.Errorf("unknown function %q", in.Name)
	}
	if !mcpAppExists(in.App) {
		return nil, fmt.Errorf("there is no app named %q", in.App)
	}
	arguments, err := json.Marshal(in.Arguments)
	if err != nil {
		return nil, err
	}
	out, err := call.run(ctx, in.App, arguments)
	if err != nil {
		return nil, err
	}
	// The text of a result is what a host shows a model.
	result := mcpText(in.Name + ": done, the data is for the view")
	result.StructuredContent = out
	return result, nil
}

func registerMCPWorkbench(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "app_workbench", Meta: mcpViewTool(mcpWorkbenchURI), Annotations: mcpReadOnlyTool(),
		Description: "Open the workbench view of the current app, where the user browses its data (PostgreSQL, Redis, Milvus, web and data files), calls its functions and edits its files. " +
			"It returns only which of them the app has: to read data yourself use the app's own tools. In an agent that shows no MCP Apps the user finds the data under Data in the Trustant web UI."},
		func(ctx context.Context, in mcpWorkbenchArgs) (any, error) {
			tab := in.Tab
			if tab == "" {
				tab = workbenchTabs[0]
			}
			if !slices.Contains(workbenchTabs, tab) {
				return nil, errors.New("tab is one of " + strings.Join(workbenchTabs, ", "))
			}
			return withMCPApp(ctx, func(app, _ string) (any, error) {
				return mcpStructured{"app": app, "tab": tab, "browsers": browserStatuses(app)}, nil
			})
		})

	mcp.AddTool(server, &mcp.Tool{Name: "view_call", Meta: mcpViewOnly(),
		Description: "For the workbench and apps views only: one of their functions."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in mcpViewCallArgs) (*mcp.CallToolResult, any, error) {
			result, err := callFromView(ctx, in)
			if err != nil {
				return mcpFailure(err), nil, nil
			}
			return result, nil, nil
		})

	addMCPView(server, mcpWorkbenchURI, "workbench-view", "Workbench", "The data, functions and files of the current app, shown by app_workbench.", mcpViewPage(workbenchPage))
}
