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

// The current app of the MCP server and what prepares it (spec/22-mcpserver.md):
// check out, env, account, login, project files, dependencies, deploy. Unlike a
// launch it starts no TruACP, Pi or Vite, and the app open in Edit stays open.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/settings"
)

// mcpWorkspaceConfig is the "mcp" section of the workspace trustant.json.
type mcpWorkspaceConfig struct {
	CurrentApp string `json:"current_app,omitempty"`
}

var errNoMCPApp = errors.New("there is no current app: call apps_list, then app_select one or app_create a new one")

// mcpAppExists reports whether name is an app of this workspace.
func mcpAppExists(name string) bool {
	return apprepo.NamePattern.MatchString(name) && workspaceRepoExists(filepath.Join(settings.WorkspaceDir, "workspace", name))
}

// mcpApp is the current app, or "" when none was chosen or it was deleted.
func mcpApp() string {
	cfg, err := loadWorkspaceConfig()
	if err != nil || cfg.MCP == nil || !mcpAppExists(cfg.MCP.CurrentApp) {
		return ""
	}
	return cfg.MCP.CurrentApp
}

// mcpAppRoot is the real path of the workbench of app.
func mcpAppRoot(app string) (string, error) {
	if !apprepo.NamePattern.MatchString(app) {
		return "", errNoMCPApp
	}
	root, err := canonicalWorkbenchPath(app)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not checked out", app)
	}
	return root, nil
}

// selectMCPApp makes name the current app and starts preparing it.
func selectMCPApp(name string) (mcpInitState, error) {
	if !mcpAppExists(name) {
		return mcpInitState{}, fmt.Errorf("there is no app named %q: apps_list shows the apps", name)
	}
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		if cfg.MCP != nil && cfg.MCP.CurrentApp == name {
			return errWorkspaceConfigUnchanged
		}
		cfg.MCP = &mcpWorkspaceConfig{CurrentApp: name}
		return nil
	}); err != nil {
		return mcpInitState{}, fmt.Errorf("failed to save the current app: %w", err)
	}
	return mcpInit.start(name), nil
}

// States of mcpInitState.
const (
	mcpIdle         = "idle"
	mcpInitializing = "initializing"
	mcpReady        = "ready"
	mcpFailed       = "failed"
)

type mcpInitState struct {
	State string `json:"state"`
	App   string `json:"app,omitempty"`
	// Message is the step under way or, when ready, what did not work.
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// mcpInitWait is how long a tool call waits for the app to be ready. Agents give
// up on a call after about a minute, so it answers before that.
const mcpInitWait = 45 * time.Second

// mcpInitSteps prepares app and returns a warning for the agent.
type mcpInitSteps func(ctx context.Context, app string, progress func(string)) (string, error)

// mcpInitializer prepares one app at a time in the background.
type mcpInitializer struct {
	steps   mcpInitSteps
	wait    time.Duration
	onReady func() // called after an app became ready

	mu        sync.Mutex
	run       int // the run that counts: an older one is ignored
	cancel    context.CancelFunc
	state     mcpInitState
	workbench os.FileInfo   // the checkout that became ready
	changed   chan struct{} // closed and replaced on every state change
}

var mcpInit = newMCPInitializer(prepareMCPApp)

func newMCPInitializer(steps mcpInitSteps) *mcpInitializer {
	return &mcpInitializer{steps: steps, wait: mcpInitWait, changed: make(chan struct{})}
}

func (m *mcpInitializer) setLocked(state mcpInitState) {
	m.state = state
	close(m.changed)
	m.changed = make(chan struct{})
}

// stateLocked is the state as seen by app, the current app. Another app that was
// prepared, or a checkout deleted since, counts as nothing done.
func (m *mcpInitializer) stateLocked(app string) mcpInitState {
	idle := mcpInitState{State: mcpIdle, App: app}
	if app == "" {
		idle.Message = errNoMCPApp.Error()
		return idle
	}
	if m.state.App != app {
		return idle
	}
	if m.state.State == mcpReady {
		info, err := os.Stat(filepath.Join(settings.WorkbenchDir, app))
		if err != nil || !os.SameFile(info, m.workbench) {
			return idle
		}
	}
	return m.state
}

func (m *mcpInitializer) snapshot() mcpInitState {
	app := mcpApp()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateLocked(app)
}

// start prepares app, unless that is already under way. An app that is ready is
// prepared again: every step can be repeated.
func (m *mcpInitializer) start(app string) mcpInitState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startLocked(app)
}

func (m *mcpInitializer) startLocked(app string) mcpInitState {
	if app == "" || (m.state.App == app && m.state.State == mcpInitializing) {
		return m.stateLocked(app)
	}
	if m.cancel != nil {
		m.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.run++
	run := m.run
	m.cancel = cancel
	m.setLocked(mcpInitState{State: mcpInitializing, App: app, Message: "starting"})
	go func() {
		defer cancel()
		set := func(state mcpInitState) {
			state.App = app
			m.mu.Lock()
			defer m.mu.Unlock()
			if run != m.run {
				return
			}
			if state.State == mcpReady {
				m.workbench, _ = os.Stat(filepath.Join(settings.WorkbenchDir, app))
			}
			m.setLocked(state)
			log.Printf("MCP init of %s: %s %s%s", app, state.State, state.Message, state.Error)
		}
		defer func() {
			if problem := recover(); problem != nil {
				set(mcpInitState{State: mcpFailed, Error: fmt.Sprint(problem)})
			}
		}()
		warning, err := m.steps(ctx, app, func(message string) {
			set(mcpInitState{State: mcpInitializing, Message: message})
		})
		if err != nil {
			set(mcpInitState{State: mcpFailed, Error: err.Error()})
			return
		}
		set(mcpInitState{State: mcpReady, Message: warning})
		if m.onReady != nil {
			m.onReady()
		}
	}()
	return m.state
}

// ready returns the current app once it is prepared. It starts the preparation
// when needed, also after a failure, so a cause the user fixed is picked up by
// the next call.
func (m *mcpInitializer) ready(ctx context.Context) (string, error) {
	app := mcpApp()
	if app == "" {
		return "", errNoMCPApp
	}
	// Under one lock: a preparation that ended in between would run again.
	m.mu.Lock()
	ready := m.stateLocked(app).State == mcpReady
	if !ready {
		m.startLocked(app)
	}
	m.mu.Unlock()
	if ready {
		return app, nil
	}
	deadline := time.NewTimer(m.wait)
	defer deadline.Stop()
	for {
		m.mu.Lock()
		state, changed := m.state, m.changed
		m.mu.Unlock()
		switch {
		case state.App != app:
			return "", fmt.Errorf("the current app is now %s: repeat the call to work on it", state.App)
		case state.State == mcpReady:
			return app, nil
		case state.State == mcpFailed:
			return "", fmt.Errorf("%s is not ready: %s", app, state.Error)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("%s is still initializing (%s): try again in a minute", app, state.Message)
		}
	}
}

// prepareMCPApp runs the launch steps an app needs before its files can be
// edited and its functions deployed. Functions that do not deploy are a warning:
// the agent must be able to open the app to fix them.
func prepareMCPApp(ctx context.Context, app string, progress func(string)) (warning string, err error) {
	progress("waiting for other operations")
	unlock := lockRuntimeLifecycle("MCP init " + app)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return "", err // another app was selected meanwhile
	}

	if managedRuntimeHealthyForApp(app, truacpPort, opsdevelPort) {
		// Open in Edit: its launch did everything else, and its watcher deploys.
		root, err := mcpAppRoot(app)
		if err != nil {
			return "", err
		}
		if err := ensureDevelopmentLogin(app); err != nil {
			return "", err
		}
		if cfg, err := opsconfig.Load(); err == nil {
			err = saveAppServices(app, cfg)
			if err != nil {
				log.Printf("Could not save the services of %s: %s", app, err)
			}
		}
		mcpDeploys.recordAll(app, root)
		progress("checking the dependencies")
		if err := refreshNodeDependencies(ctx, root); err != nil {
			return err.Error(), nil
		}
		return "", nil
	}

	watcher, err := pauseForDeploy("MCP init", app)
	if err != nil {
		return "", err
	}
	defer func() {
		problem := watcher.resume()
		if err != nil {
			err = errors.New(withWarning(err.Error(), problem))
		} else {
			warning = strings.TrimSpace(withWarning(warning, problem))
		}
	}()

	progress("checking out")
	root, _, warning, err := prepareWorkbench(app, func() { progress("setting up the skills") })
	if err != nil {
		if names, ok := launchErrorPayload(err)["missing_env"].([]string); ok {
			failedLogin, _ := launchErrorPayload(err)["warning"].(string)
			problem := fmt.Sprintf("%s: %s. The user sets them in the view apps_list opens, or by opening %s in the Trustant web UI", err, strings.Join(names, ", "), app)
			return "", errors.New(withWarning(problem, failedLogin))
		}
		return "", err
	}
	cfg, err := loadTrustantConfig()
	if err != nil {
		return "", fmt.Errorf("failed to load the configuration: %w", err)
	}
	steps := []struct {
		message string
		run     func() error
	}{
		{"checking the account", func() error { return ensureAppAccount(ctx, app, root, cfg) }},
		{"logging in", func() error {
			return loginLaunchedApp(app, root, func(bool) { progress("waiting for the account to be ready (up to 5 minutes)") })
		}},
		{"generating the project files", func() error {
			_, err := generateLaunchProjectFiles(root)
			return err
		}},
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		progress(step.message)
		if err := step.run(); err != nil {
			return "", err
		}
	}
	progress("checking the dependencies")
	if err := refreshNodeDependencies(ctx, root); err != nil {
		warning = strings.TrimSpace(withWarning(warning, err.Error()))
	}
	if len(listActions(root)) > 0 {
		progress("deploying the functions")
		if output, err := runDeploy(root, "--packages"); err != nil {
			return withWarning("the functions were not all deployed: "+deployFailure(output, err), warning), nil
		}
	}
	mcpDeploys.recordAll(app, root)
	return warning, nil
}

// refreshNodeDependencies runs npm install when package.json or the lock file
// changed after the last one: an agent has no terminal to do it.
func refreshNodeDependencies(ctx context.Context, root string) error {
	manifest, err := os.Stat(filepath.Join(root, "package.json"))
	if err != nil {
		return nil // no Node project
	}
	newest := manifest.ModTime()
	if lock, err := os.Stat(filepath.Join(root, "package-lock.json")); err == nil && lock.ModTime().After(newest) {
		newest = lock.ModTime()
	}
	installed, err := os.Stat(filepath.Join(root, "node_modules", ".package-lock.json"))
	if err == nil && !installed.ModTime().Before(newest) {
		return nil
	}
	cmd := exec.CommandContext(ctx, "npm", "install")
	cmd.Dir = root
	cmd.Env = envsafe.WithoutAuthEnvironment(os.Environ())
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("npm install failed: %w\n%s", err, tailLines(string(output), 30))
	}
	return nil
}

// handleMCPInit serves /api/v1/init with the same bearer as /mcp: POST prepares
// the current app, GET reports how far that is.
func handleMCPInit(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet, http.MethodPost) {
		return
	}
	if !requireMCPBearer(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		httpjson.WriteNoStore(w, http.StatusOK, mcpInit.snapshot())
		return
	}
	httpjson.WriteNoStore(w, http.StatusAccepted, mcpInit.start(mcpApp()))
}
