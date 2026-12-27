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
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/progress"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
)

const (
	// The ingress and proxy contracts name these ports: TruACP on the left pane,
	// Vite on the right one.
	truacpPort        = 4096
	opsdevelPort      = 5173
	localLoopbackHost = "127.0.0.1"
	// WHY: ~/.local/bin contains the generated wrapper itself, so resolving the
	// upstream Milvus CLI through PATH can recurse or follow a stale uv symlink.
	globalMilvusCLIPath = "/usr/local/bin/milvus_cli"
)

// develPreviewPort is where the preview of the app in Edit listens. Tests replace it.
var develPreviewPort = opsdevelPort

var runtimeLifecycleMu sync.Mutex
var workbenchActivityMu sync.RWMutex

// lockRuntimeLifecycle serializes launch, stop, and redeploy operations because
// all applications share TruACP :4096, Vite :5173, and one process-group marker.
// Browser tabs can submit overlapping requests; allowing them to proceed in
// parallel lets a late request mistake the runtime just started by an earlier
// request for an orphan and either kill it or report a false port conflict.
func lockRuntimeLifecycle(operation string) func() {
	log.Printf("Runtime lifecycle: waiting for %s", operation)
	runtimeLifecycleMu.Lock()
	log.Printf("Runtime lifecycle: acquired for %s", operation)
	return func() {
		log.Printf("Runtime lifecycle: released for %s", operation)
		runtimeLifecycleMu.Unlock()
	}
}

// handleLaunchGet handles GET /api/launch/<app>
const launchProgressTotal = 8

func prepareLaunchResponseWriter(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, bool) {
	return progress.PrepareResponseWriter(w, r, launchProgressTotal, "launch progress streaming is not supported")
}

func reportLaunchProgress(w http.ResponseWriter, stage int, message string) {
	progress.Report(w, stage, message)
}

func handleLaunchGet(w http.ResponseWriter, r *http.Request, app string) {
	var ok bool
	w, ok = prepareLaunchResponseWriter(w, r)
	if !ok {
		return
	}
	if _, streaming := w.(*progress.SSEResponseWriter); !streaming {
		w.Header().Set("Content-Type", "application/json")
	}
	progress := func(stage int, message string) { reportLaunchProgress(w, stage, message) }
	fail := func(err error) { json.NewEncoder(w).Encode(launchErrorPayload(err)) }

	progress(1, "Preparing workspace...")
	if err := checkLaunchableApp(app); err != nil {
		fail(err)
		return
	}

	leftPort := truacpPort
	rightPort := opsdevelPort

	// A second tab can reach this point only after the first launch releases the
	// lifecycle lock. Reuse its healthy process group instead of redeploying the
	// same app and treating the legitimate :4096 listener as a port collision.
	if managedRuntimeHealthyForApp(app, leftPort, rightPort) {
		json.NewEncoder(w).Encode(reuseHealthyRuntime(app, leftPort, rightPort))
		return
	}

	// Terminate leftover processes
	releaseActivity, err := saveBeforeAppSwitch(app)
	if err != nil {
		fail(err)
		return
	}
	// Held until the launch has answered, not only while the old runtime stops.
	defer releaseActivity()
	terminateLeftoverProcesses()

	workbenchPath, skillsAdded, sharedWarning, err := prepareWorkbench(app, func() {
		// Skills remain project-local rather than being baked into Pi's global state,
		// so each generated app carries the capabilities appropriate to its repo.
		progress(1, "Setting up agent skills...")
	})
	if err != nil {
		fail(err)
		return
	}
	if err := connectLaunchAccount(app, workbenchPath, progress); err != nil {
		fail(err)
		return
	}
	deployWarning, err := cleanAndDeployLaunch(app, workbenchPath, progress)
	if err != nil {
		fail(err)
		return
	}
	if err := ensureLaunchPortsFree(leftPort, rightPort); err != nil {
		fail(err)
		return
	}
	if err := prepareLaunchTools(workbenchPath, progress); err != nil {
		fail(err)
		return
	}
	runtime, err := prepareLaunchRuntime(app, workbenchPath, r)
	if err != nil {
		fail(err)
		return
	}

	progress(7, "Starting coding services...")
	if err := runtime.startTruACP(leftPort); err != nil {
		fail(err)
		return
	}
	if err := runtime.record(); err != nil {
		fail(err)
		return
	}
	// Every failure below kills the runtime, so the current marker must go with
	// it: left behind, it names an app that is not running, and the next launch
	// or stop would treat the stale state as live.
	launched := false
	defer func() {
		if !launched {
			removeCurrentFile()
		}
	}()
	if err := runtime.startWatcher(rightPort); err != nil {
		fail(err)
		return
	}

	progress(8, "Waiting for services to become ready...")
	if err := runtime.waitReady(leftPort, rightPort, timeouts.Scaled(120*time.Second)); err != nil {
		fail(err)
		return
	}

	// Not earlier: the browser runs the notebook only after a successful launch,
	// so a launch that fails after TruACP started must leave it for the retry.
	if runtime.bootstrap {
		clearAppBootstrapNotebook(app)
	}

	log.Printf("Services for %s started - truacp on port %d, opsdevel on port %d", app, leftPort, rightPort)
	launched = true
	json.NewEncoder(w).Encode(map[string]interface{}{
		"left":         leftPort,
		"right":        rightPort,
		"skills_added": skillsAdded,
		"warning":      strings.TrimSpace(withWarning(withWarning(deployWarning, sharedWarning), viteExposure(rightPort))),
	})
}

// checkLaunchableApp refuses an invalid app name and an app without a repository.
func checkLaunchableApp(app string) error {
	// Validate app name format
	if !apprepo.NamePattern.MatchString(app) {
		return launchFailure("Invalid app name format")
	}

	// Check if workspace folder exists
	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", app)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		return launchFailuref("App folder not found: %s/workspace/%s", settings.WorkspaceDir, app)
	}
	return nil
}

// reuseHealthyRuntime is the launch answer for an app that already runs.
func reuseHealthyRuntime(app string, leftPort, rightPort int) map[string]interface{} {
	log.Printf("Runtime for %s is already healthy; reusing ports %d and %d", app, leftPort, rightPort)
	warning := viteExposure(rightPort)
	// Reusing skips the login of a full launch, and another login may have
	// replaced the session since. Failing would lock the user out of a running
	// editor; Commit and Redeploy log in again before they deploy.
	if err := ensureDevelopmentLogin(app); err != nil {
		warning = strings.TrimSpace(warning + "\n\nThe app is open, but it cannot be deployed yet: " + err.Error())
	}
	return map[string]interface{}{
		"left":         leftPort,
		"right":        rightPort,
		"skills_added": false,
		"warning":      warning,
	}
}

// connectLaunchAccount checks the OpenServerless account of app and logs ops in
// as it (stages 2 and 3).
func connectLaunchAccount(app, workbenchPath string, progress func(stage int, message string)) error {
	progress(2, "Checking application account...")
	// Ensure the OpenWhisk user exists and password is in sync
	log.Printf("Checking OpenWhisk user for %s...", app)
	cfg, err := loadTrustantConfig()
	if err != nil {
		return launchFailuref("Failed to load config: %s", err)
	}
	// Configure owns Pi's global provider/model state. Edit intentionally avoids
	// repairing it here. Keep an API-side guard as well as the applist redirect
	// so a stale/direct browser tab cannot launch an unconfigured Pi runtime.
	if piDefaultModel(cfg) == "" {
		return &launchError{payload: map[string]interface{}{
			"error":          "Pi model is not configured",
			"setup_required": true,
		}}
	}
	if err := ensureAppAccount(context.Background(), app, workbenchPath, cfg); err != nil {
		return err
	}

	progress(3, "Connecting to Trustant Serverless...")
	return loginLaunchedApp(app, workbenchPath, func(pending bool) {
		if pending {
			progress(3, "Waiting for Trustant Serverless to answer (up to 5 minutes)...")
			return
		}
		progress(3, "Waiting for the application account to be ready (up to 5 minutes)...")
	})
}

// cleanAndDeployLaunch removes the previous build and deploys the workbench
// (stages 4 and 5). It returns the warning of deployLaunchedApp.
func cleanAndDeployLaunch(app, workbenchPath string, progress func(stage int, message string)) (warning string, err error) {
	progress(4, "Cleaning previous build...")
	// Run ops ide clean
	log.Printf("Running ops ide clean for %s...", app)
	cleanCmd := opsIDECommand(workbenchPath, "clean")
	if output, err := cleanCmd.CombinedOutput(); err != nil {
		log.Printf("ops ide clean for %s failed: %s, output: %s", app, err, string(output))
		return "", launchFailuref("ops ide clean failed: %s", string(output))
	}
	log.Printf("ops ide clean for %s completed successfully", app)

	progress(5, "Deploying application...")
	return deployLaunchedApp(app, workbenchPath)
}

// ensureLaunchPortsFree checks if ports are free. If a port is held — typically
// by an orphaned truacp/devel from a prior launch whose pgid file is gone, so
// terminateLeftoverProcesses couldn't clean it up — reclaim it by killing
// the listener directly before giving up.
func ensureLaunchPortsFree(leftPort, rightPort int) error {
	if !isPortFree(leftPort) && !reclaimPort(leftPort) {
		return launchFailuref("Port %d (truacp) is not available", leftPort)
	}
	if !isPortFree(rightPort) && !reclaimPort(rightPort) {
		return launchFailuref("Port %d (opsdevel) is not available", rightPort)
	}
	return nil
}

// prepareLaunchTools generates the project files and the CLI tooling of the
// assistant from the services of the login (stage 6).
func prepareLaunchTools(workbenchPath string, progress func(stage int, message string)) error {
	progress(6, "Preparing agent tools...")
	serviceConfig, err := generateLaunchProjectFiles(workbenchPath)
	if err != nil {
		return err
	}
	// Configure the CLI tooling (rclone, psql, redis-cli) that accompanies the
	// MCP servers generated above from ~/.ops/config.json. WHY: these wrappers
	// are one launch contract with the MCP entries; continuing after a required
	// wrapper fails would expose tooling Pi cannot actually use.
	if err := setupServiceToolingFromConfig(serviceConfig); err != nil {
		log.Printf("Service tooling configuration failed: %s", err)
		return launchFailuref("service tooling configuration failed: %s", err)
	}
	return nil
}

// workbenchSwitchWait bounds how long an app switch waits for in-flight shells
// and turns to release workbenchActivityMu. A terminal closed in the browser
// still holds its read lock while the server tears the shell down (SIGTERM,
// up to terminalShutdownGrace, then the websocket close handshake), so an
// immediate switch would otherwise be refused for a few seconds.
var workbenchSwitchWait = terminalShutdownGrace + 7*time.Second

// lockWorkbenchActivity takes the write lock, polling until wait elapses.
// Waiting never blocks new readers, so a long assistant turn is still refused
// once the wait is over.
func lockWorkbenchActivity(wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if workbenchActivityMu.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// saveBeforeAppSwitch runs under the lifecycle lock. Reserve an idle workbench
// until launch finishes so a new assistant turn or shell cannot race teardown.
func saveBeforeAppSwitch(next string) (func(), error) {
	current, err := readCurrentApp()
	switch {
	case os.IsNotExist(err), err == nil && current == next:
		return func() {}, nil
	case err != nil:
		return nil, fmt.Errorf("read the active app: %w", err)
	case !apprepo.NamePattern.MatchString(current):
		return nil, errors.New("invalid active app name")
	case !lockWorkbenchActivity(workbenchSwitchWait):
		return nil, fmt.Errorf("finish the assistant turn and close any open Trustant terminals before switching from %s (a terminal closed just now can take a few seconds to stop: retry shortly)", current)
	}
	if err := saveWorkbench(current, ""); err != nil {
		workbenchActivityMu.Unlock()
		return nil, fmt.Errorf("could not save %s before switching apps: %w", current, err)
	}
	return workbenchActivityMu.Unlock, nil
}

// handleLaunchDelete handles DELETE /api/launch
func handleLaunchDelete(w http.ResponseWriter, r *http.Request) {
	// A tab left open after another tab switches apps may only stop its own app.
	if name := r.URL.Query().Get("name"); name != "" {
		if current, err := readCurrentApp(); err != nil || current != name {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	pgid, err := readPgid()
	if err != nil {
		// No pgid file - nothing running
		w.WriteHeader(http.StatusNoContent)
		return
	}

	log.Printf("Terminating process group %d...", pgid)
	if !killOwnedPgid(pgid) {
		// Stale state: free the runtime's ports rather than kill a group that
		// may now belong to another process.
		reclaimPort(truacpPort)
		reclaimPort(opsdevelPort)
	}

	removePgidFile()
	removeCurrentFile()
	log.Printf("Process group %d stopped and pgid file removed", pgid)

	w.WriteHeader(http.StatusNoContent)
}

// handleUndeploy handles POST /api/undeploy - removes the app's deployed actions
// and packages from OpenServerless via `ops ide undeploy`.
func handleUndeploy(w http.ResponseWriter, r *http.Request) {
	runOpsIdeInWorkbench(w, r, "undeploy", "undeploy completed")
}

// handleClean handles POST /api/clean - removes local build artifacts from the
// workbench via `ops ide clean`. It does not redeploy; the preview stays down
// until the user runs Utils > Redeploy.
func handleClean(w http.ResponseWriter, r *http.Request) {
	runOpsIdeInWorkbench(w, r, "clean", "clean completed")
}

// handleLaunch routes launch API requests
func handleLaunch(w http.ResponseWriter, r *http.Request) {
	// Extract app name from URL path /api/launch/<app>
	app := strings.TrimPrefix(r.URL.Path, "/api/launch/")
	app = strings.TrimPrefix(app, "/api/launch")

	switch r.Method {
	case http.MethodGet:
		if app == "" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"error": "App name is required"})
			return
		}
		unlock := lockRuntimeLifecycle("launch " + app)
		defer unlock()
		handleLaunchGet(w, r, app)
	case http.MethodDelete:
		unlock := lockRuntimeLifecycle("stop")
		defer unlock()
		handleLaunchDelete(w, r)
	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodDelete)
	}
}

// handleActiveApp handles GET /api/active-app and reports which app the
// workbench currently runs. An Edit tab left open on app A polls it: the
// assistant and preview ports (4096/5173) are shared, so once another tab
// launches B the stale tab would otherwise drive B under A's labels.
func handleActiveApp(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}
	current, err := readCurrentApp()
	if err != nil && !os.IsNotExist(err) {
		http.Error(w, "Could not read the active app", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]string{"current": current})
}

// appBootstrapNotebook returns apps.<app>.bootstrap from the workspace config.
func appBootstrapNotebook(app string) string {
	cfg, err := loadWorkspaceConfig()
	if err != nil || cfg.Apps == nil || cfg.Apps[app] == nil {
		return ""
	}
	return cfg.Apps[app].Bootstrap
}

// clearAppBootstrapNotebook makes the bootstrap one-shot: a relaunch must not
// re-run the conversion notebook.
func clearAppBootstrapNotebook(app string) {
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		if cfg.Apps == nil || cfg.Apps[app] == nil {
			return nil
		}
		cfg.Apps[app].Bootstrap = ""
		return nil
	}); err != nil {
		log.Printf("Warning: failed to clear bootstrap for %s: %s", app, err)
	}
}
