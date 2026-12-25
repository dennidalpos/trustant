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

// The app tools of the MCP server (spec/22-mcpserver.md): list, choose and
// create the app the other tools work on.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/apprepo"
)

// mcpDefaultStarter is what app_create uses without a starter or a template.
var mcpDefaultStarter = starter{
	Name: "React", Repo: "trustable-ai/trureact", Templates: "trustable-ai/trureact-templates",
	Description: "The default starter: a React frontend with OpenServerless functions.",
}

// apiRecorder keeps the answer of an API handler called in process.
type apiRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *apiRecorder) Header() http.Header { return r.header }

func (r *apiRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *apiRecorder) Write(data []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(data)
}

// callMCPAPI calls a Trustant API in process, so that a tool does exactly what
// the web UI does. It returns the JSON answer, or the error the UI would show.
func callMCPAPI(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := &apiRecorder{header: http.Header{}}
	http.DefaultServeMux.ServeHTTP(rec, req)
	answer := bytes.TrimSpace(rec.body.Bytes())
	var failed struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(answer, &failed) // not an object for a list or http.Error
	switch {
	case rec.status == http.StatusNoContent:
		return nil, nil
	case failed.Error != "":
		return nil, errors.New(failed.Error)
	case rec.status >= http.StatusBadRequest:
		return nil, errors.New(string(answer))
	case !json.Valid(answer):
		return nil, fmt.Errorf("unexpected answer of %s", path)
	}
	return answer, nil
}

type mcpAppEntry struct {
	Name    string `json:"name"`
	Repo    string `json:"repo"`
	Current bool   `json:"current"`
	// User is what happens to its OpenServerless user when the app is deleted:
	// "created" by Trustant goes, "adopted" stays, "" is for the user to choose.
	User string `json:"openserverless_user"`
}

func listMCPApps(ctx context.Context) (any, error) {
	answer, err := callMCPAPI(ctx, http.MethodGet, "/api/repo", nil)
	if err != nil {
		return nil, err
	}
	var apps []Application
	if err := json.Unmarshal(answer, &apps); err != nil {
		return nil, fmt.Errorf("unexpected app list: %w", err)
	}
	current := mcpApp()
	entries := make([]mcpAppEntry, 0, len(apps))
	for _, app := range apps {
		entries = append(entries, mcpAppEntry{Name: app.Name, Repo: app.Repo, Current: app.Name == current, User: appUserOwnership(app.Name)})
	}
	out := mcpStructured{"apps": entries, "current": current}
	if current == "" {
		out["note"] = "no app is current: ask the user which one to work on and call app_select, or create one with app_create"
	}
	return out, nil
}

// mcpStarters is the starter index with the default one first, also when the
// index does not list it or cannot be reached.
func mcpStarters(index []starter) []starter {
	isDefault := func(s starter) bool { return strings.EqualFold(s.Repo, mcpDefaultStarter.Repo) }
	first := mcpDefaultStarter
	if i := slices.IndexFunc(index, isDefault); i >= 0 {
		first = index[i]
	}
	return append([]starter{first}, slices.DeleteFunc(slices.Clone(index), isDefault)...)
}

// mcpCreateBody turns the arguments of app_create into what the Add App dialog
// posts to /api/repo.
func mcpCreateBody(in mcpCreateArgs) (map[string]any, error) {
	if in.Starter != "" && in.Template != "" {
		return nil, errors.New("give a starter or a template, not both")
	}
	index, applications, warning := loadStarters()
	is := func(wanted string, names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, wanted) })
	}
	if in.Template != "" {
		for _, group := range applications {
			for _, a := range group {
				if is(in.Template, a.Name, a.Title, a.Repo) {
					return map[string]any{"name": in.Name, "repo": a.Repo}, nil
				}
			}
		}
		return nil, errors.New(withWarning(fmt.Sprintf("no template %q: apps_catalog lists them", in.Template), warning))
	}
	for i, s := range mcpStarters(index) {
		if (in.Starter == "" && i == 0) || (in.Starter != "" && is(in.Starter, s.Name, s.Repo)) {
			return map[string]any{"name": in.Name, "repo": s.Repo, "templates": s.Templates}, nil
		}
	}
	return nil, errors.New(withWarning(fmt.Sprintf("no starter %q: apps_catalog lists them", in.Starter), warning))
}

func createMCPApp(ctx context.Context, in mcpCreateArgs) (any, error) {
	if !apprepo.NamePattern.MatchString(in.Name) {
		return nil, errors.New("the name must be 6-20 letters or digits and start with a letter")
	}
	if mcpAppExists(in.Name) {
		return nil, fmt.Errorf("an app named %q already exists: choose another name, or app_select it", in.Name)
	}
	body, err := mcpCreateBody(in)
	if err != nil {
		return nil, err
	}
	answer, err := callMCPAPI(ctx, http.MethodPost, "/api/repo", body)
	if err != nil {
		return nil, fmt.Errorf("creating %s failed: %w", in.Name, err)
	}
	var created struct {
		Warning    string   `json:"warning"`
		MissingEnv []string `json:"missing_env"`
	}
	_ = json.Unmarshal(answer, &created)
	out := mcpStructured{"created": in.Name, "repo": body["repo"]}
	if created.Warning != "" {
		out["warning"] = created.Warning
	}
	if len(created.MissingEnv) > 0 {
		out["missing_env"] = created.MissingEnv
		out["note"] = "the app needs these variables before it can be prepared: the user sets them in the view apps_list opens, or by opening the app in the Trustant web UI"
	}
	state, err := selectMCPApp(in.Name)
	if err != nil {
		return nil, fmt.Errorf("%s was created, but: %w", in.Name, err)
	}
	out["current"], out["init"] = in.Name, state
	return out, nil
}

type mcpSelectArgs struct {
	Name string `json:"name" jsonschema:"the app to work on, as apps_list shows it"`
}

type mcpCreateArgs struct {
	Name     string `json:"name" jsonschema:"the new app's name: 6-20 letters or digits, starting with a letter"`
	Starter  string `json:"starter,omitempty" jsonschema:"the starter (name or repo) to build from; default trustable-ai/trureact"`
	Template string `json:"template,omitempty" jsonschema:"a template application (name, title or repo) to copy instead of a starter"`
}

func registerMCPAppsTools(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "apps_list", Meta: mcpViewTool(mcpAppsURI), Annotations: mcpReadOnlyTool(),
		Description: "List the Trustant apps and which one is current. Call it first, and ask the user which app to work on when none is current. " +
			"It also opens a view where the user chooses or creates an app, sets its variables, pushes it to GitHub (Git Push) or deletes it: you cannot do the last three."},
		func(ctx context.Context, _ mcpNoArgs) (any, error) { return listMCPApps(ctx) })

	addMCPTool(server, &mcp.Tool{Name: "app_select",
		Description: "Make an existing app the current one and prepare it: every other tool works on it from now on. Select the current app again to install new package.json dependencies."},
		func(_ context.Context, in mcpSelectArgs) (any, error) {
			state, err := selectMCPApp(in.Name)
			if err != nil {
				return nil, err
			}
			return map[string]any{"current": in.Name, "init": state}, nil
		})

	addMCPTool(server, &mcp.Tool{Name: "app_create",
		Description: "Create a new Trustant app from a starter (default trustable-ai/trureact) or by copying a template application, and make it current. Agree on the name with the user."},
		func(ctx context.Context, in mcpCreateArgs) (any, error) { return createMCPApp(ctx, in) })

	addMCPTool(server, &mcp.Tool{Name: "apps_catalog", Annotations: mcpReadOnlyTool(),
		Description: "The starters and template applications app_create can start from."},
		func(context.Context, mcpNoArgs) (any, error) {
			index, applications, warning := loadStarters()
			out := mcpStructured{"starters": mcpStarters(index), "templates": applications}
			if warning != "" {
				out["warning"] = warning
			}
			return out, nil
		})
}
