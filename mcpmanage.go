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

// What the apps view of the MCP server does to an app (spec/22-mcpserver.md, ported
// from upstream trustant/trustant): its variables, its deletion and its Git Push.
// The user starts them in the view; no tool of the model does.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/github"
	"github.com/trustant/trustant/internal/settings"
)

const mcpAppsURI = "ui://trustant/apps.html"

//go:embed mcpviews/apps.html
var mcpAppsPage string

// Kinds of mcpAppsJob.
const (
	mcpJobVariables = "variables"
	mcpJobDelete    = "delete"
	mcpJobPush      = "push"
)

// mcpAppsJob is the operation the apps view started last. A deletion or a push
// must not end halfway because the host gave up on the call.
var mcpAppsJob = newMCPJob()

// busyWithApp refuses an operation on an app that is being published.
func busyWithApp(app string) error {
	if job := mcpPublish.snapshot(false); job.State == "running" && job.App == app {
		return fmt.Errorf("the %s of %s is still running", job.Kind, app)
	}
	return nil
}

func startAppsJob(app, kind string, run func(context.Context, *mcpJob) (map[string]any, error)) (map[string]any, error) {
	if err := busyWithApp(app); err != nil {
		return nil, err
	}
	if err := mcpAppsJob.start(app, kind, run); err != nil {
		return nil, err
	}
	return map[string]any{"job": mcpAppsJob.snapshot(true)}, nil
}

// ---------------------------------------------------------------------------
// Variables
// ---------------------------------------------------------------------------

type appVariable struct {
	Name      string   `json:"name"`
	Matches   []string `json:"matches"` // shared variables it can take its value from
	Source    string   `json:"source,omitempty"`
	Suggested string   `json:"suggested,omitempty"`
	Pending   bool     `json:"pending"`
	Set       bool     `json:"set"`
	Default   bool     `json:"default,omitempty"` // declared with a default, which may be empty
}

// appVariables lists the variables the app declares, never their values.
func appVariables(ctx context.Context, app string, _ mcpNoArgs) (map[string]any, error) {
	answer, err := callMCPAPI(ctx, http.MethodGet, "/api/imports/"+app, nil)
	if err != nil {
		return nil, err
	}
	var imports struct {
		Resolutions []ImportResolution `json:"resolutions"`
	}
	if err := json.Unmarshal(answer, &imports); err != nil {
		return nil, fmt.Errorf("unexpected variables: %w", err)
	}
	variables := []appVariable{}
	for _, v := range imports.Resolutions {
		variables = append(variables, appVariable{Name: v.Name, Matches: append([]string{}, v.Matches...), Source: v.Source,
			Suggested: v.Suggested, Pending: v.Pending, Set: strings.TrimSpace(v.Value) != "", Default: v.HasDefault})
	}
	return map[string]any{"variables": variables}, nil
}

type appVariablesArgs struct {
	Choices map[string]string `json:"choices"` // variable -> shared variable
	Values  map[string]string `json:"values"`  // variable -> what the user typed
}

func setAppVariables(_ context.Context, app string, in appVariablesArgs) (map[string]any, error) {
	if len(in.Choices)+len(in.Values) == 0 {
		return nil, errors.New("there is nothing to set")
	}
	return startAppsJob(app, mcpJobVariables, func(ctx context.Context, _ *mcpJob) (map[string]any, error) {
		answer, err := callMCPAPI(ctx, http.MethodPost, "/api/imports/"+app, in)
		if err != nil {
			return nil, err
		}
		var saved struct {
			Warning string `json:"warning"` // the rest of the answer has the values
		}
		_ = json.Unmarshal(answer, &saved)
		if app == mcpApp() {
			mcpInit.start(app) // it failed, or would have, on these variables
		}
		return map[string]any{"message": withWarning("The variables are saved.", saved.Warning)}, nil
	})
}

// ---------------------------------------------------------------------------
// Deletion
// ---------------------------------------------------------------------------

type appDeleteArgs struct {
	// Confirm is the name of the app again: the user pressed the second button.
	Confirm    string `json:"confirm"`
	DeleteUser *bool  `json:"delete_user"` // only for an app whose user has no recorded origin
}

// deleteAppFromView deletes the app as the web UI does: its workbench, repository
// and settings here and, when Trustant created it, its OpenServerless user with the
// data. GitHub and production keep what they have.
func deleteAppFromView(_ context.Context, app string, in appDeleteArgs) (map[string]any, error) {
	if in.Confirm != app {
		return nil, errors.New("the deletion was not confirmed")
	}
	return startAppsJob(app, mcpJobDelete, func(ctx context.Context, _ *mcpJob) (map[string]any, error) {
		body := map[string]any{"name": app}
		if in.DeleteUser != nil {
			body["delete_user"] = *in.DeleteUser
		}
		answer, err := callMCPAPI(ctx, http.MethodDelete, "/api/repo", body)
		if err != nil {
			return nil, err
		}
		var deleted struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(answer, &deleted)
		if deleted.Message == "" {
			deleted.Message = "Application deleted, with its OpenServerless user."
		}
		mcpProxies.refresh() // the app's servers stop
		return map[string]any{"message": deleted.Message}, nil
	})
}

// ---------------------------------------------------------------------------
// Git Push
// ---------------------------------------------------------------------------

// pushState is the repository of the app and how Trustant reaches GitHub: with the
// account connected in the web UI or, without one, with its SSH key.
func pushState(ctx context.Context, app string, _ mcpNoArgs) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, github.CommandTimeout)
	defer cancel()
	account := github.ManagedStatus(ctx)
	return map[string]any{"repo": configuredProductionRepo(app), "account": account.Login}, nil
}

type appPushArgs struct {
	Repo    string `json:"repo"`
	Message string `json:"message"`
}

// pushFromView commits the workbench into the app's repository, without deploying,
// and pushes that to GitHub as the web UI's Git Push does.
func pushFromView(_ context.Context, app string, in appPushArgs) (map[string]any, error) {
	repo := strings.TrimSpace(in.Repo)
	if !apprepo.RepoPattern.MatchString(repo) {
		return nil, errors.New("the repository is written as owner/name")
	}
	return startAppsJob(app, mcpJobPush, func(ctx context.Context, job *mcpJob) (map[string]any, error) {
		// An app that was never opened has no workbench, only its repository.
		if _, err := os.Stat(filepath.Join(settings.WorkbenchDir, app, ".git")); err == nil {
			job.progress("Committing the changes...")
			unlock := lockRuntimeLifecycle("Git Push commit " + app)
			err := saveWorkbench(app, strings.TrimSpace(in.Message))
			unlock()
			if err != nil {
				return nil, err
			}
		}
		if _, err := callMCPStream(ctx, "/api/publish/push", map[string]any{"name": app, "repo": repo}, job.event); err != nil {
			return nil, err
		}
		return map[string]any{"message": "Pushed to github.com/" + repo + ".", "url": "https://github.com/" + repo}, nil
	})
}

func registerMCPAppsView(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "apps_progress", Meta: mcpViewOnly(), Annotations: mcpReadOnlyTool(),
		Description: "For the apps view only: the last operation with its output."},
		func(context.Context, mcpNoArgs) (any, error) {
			return mcpStructured{"job": mcpAppsJob.snapshot(true)}, nil
		})
	addMCPView(server, mcpAppsURI, "apps-view", "Apps", "The Trustant apps, shown by apps_list.", mcpViewPage(mcpAppsPage))
}
