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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Preserve the historical public port split: TruACP replaces OpenCode on the
	// left pane without changing ingress/proxy contracts; Vite remains on 5173.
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
	return prepareProgressResponseWriter(w, r, launchProgressTotal, "launch progress streaming is not supported")
}

func reportLaunchProgress(w http.ResponseWriter, stage int, message string) {
	reportProgress(w, stage, message)
}

func handleLaunchGet(w http.ResponseWriter, r *http.Request, app string) {
	var ok bool
	w, ok = prepareLaunchResponseWriter(w, r)
	if !ok {
		return
	}
	if _, streaming := w.(*progressSSEResponseWriter); !streaming {
		w.Header().Set("Content-Type", "application/json")
	}

	reportLaunchProgress(w, 1, "Preparing workspace...")

	// Validate app name format
	if !namePattern.MatchString(app) {
		json.NewEncoder(w).Encode(map[string]string{"error": "Invalid app name format"})
		return
	}

	// Check if workspace folder exists
	workspacePath := filepath.Join(WorkspaceDir, "workspace", app)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("App folder not found: %s/workspace/%s", WorkspaceDir, app)})
		return
	}

	// A second tab can reach this point only after the first launch releases the
	// lifecycle lock. Reuse its healthy process group instead of redeploying the
	// same app and treating the legitimate :4096 listener as a port collision.
	if managedRuntimeHealthyForApp(app, truacpPort, opsdevelPort) {
		log.Printf("Runtime for %s is already healthy; reusing ports %d and %d", app, truacpPort, opsdevelPort)
		warning := viteExposure(opsdevelPort)
		// Reusing skips the login below, and another login may have replaced the
		// session since. Failing would lock the user out of a running editor;
		// Commit and Redeploy log in again before they deploy.
		if err := ensureDevelopmentLogin(app); err != nil {
			warning = strings.TrimSpace(warning + "\n\nThe app is open, but it cannot be deployed yet: " + err.Error())
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"left":         truacpPort,
			"right":        opsdevelPort,
			"skills_added": false,
			"warning":      warning,
		})
		return
	}

	// Terminate leftover processes
	releaseActivity, err := saveBeforeAppSwitch(app)
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	defer releaseActivity()
	terminateLeftoverProcesses()

	// Clone to workbench if not already present
	// Use absolute path so child processes (Vite) resolve watches correctly
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to resolve workbench path: %s", err)})
		return
	}
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		log.Printf("Cloning workspace/%s to workbench/%s...", app, app)
		if err := os.MkdirAll(WorkbenchDir, 0755); err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to create workbench dir: %s", err)})
			return
		}
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if output, err := cloneCmd.CombinedOutput(); err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to clone to workbench: %s", string(output))})
			return
		}

		// Generate .env and .env.production from config
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to generate workbench .env: %s", err)
		}

		ensureNodeDependencies(workbenchPath, app)

		log.Printf("Workbench for %s set up successfully", app)
	} else {
		log.Printf("Workbench for %s already exists, reusing", app)
		// On the reuse path, regenerate the .env files to keep them in sync with
		// the current config (spec/4-launch.md). A restored checkout may not yet
		// have node_modules, so install dependencies when package.json exists and
		// node_modules is absent.
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to regenerate workbench .env: %s", err)
		}
		ensureNodeDependencies(workbenchPath, app)
	}

	// Ensure the required folders exist (packages/, web/) after checkout.
	ensureRequiredWorkbenchFolders(workbenchPath)

	// Before any generator runs: .mcp.json and friends must already be ignored
	// when they are written, otherwise they land as untracked files that a
	// later commit picks up and that revert's `git clean -fd` deletes.
	ensureWorkbenchGitignore(workbenchPath)

	// Refresh the shared pool before the gate below: a variable that a producing
	// app's .env.shared can satisfy must not block the launch. Service
	// credentials are regenerated on every ops ide login, so resolving here —
	// rather than only when the picker saves — is what stops a consumer being
	// handed a stale secret. Logs back in as this app afterwards. Non-fatal.
	refreshSharedPool(app)

	// Gate: every variable must end up with a value before the app starts, or it
	// would deploy and fail at runtime. Abort before ops ide login so nothing is
	// touched on the cluster, and hand the frontend the full resolution so it can
	// open the popup: an exact import shows its pool value, a wildcard shows the
	// matching pool names to choose from, and one that matches nothing gets a
	// free-text field. Development values only: production is a publish-time
	// concern. The pool refresh above must have run first, or a variable about to
	// be filled would look unresolved. See spec/19-import.md.
	if pending, err := pendingImports(app); err != nil {
		log.Printf("Warning: failed to resolve imports for %s: %s", app, err)
	} else if len(pending) > 0 {
		all, err := resolveImports(app)
		if err != nil {
			log.Printf("Warning: failed to resolve imports for %s: %s", app, err)
			all = pending
		}
		names := make([]string, 0, len(pending))
		for _, r := range pending {
			names = append(names, r.Name)
		}
		log.Printf("Launch of %s blocked, unresolved variables: %v", app, names)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":       "Missing required environment variables",
			"missing_env": names,
			"imports":     all,
		})
		return
	}

	// Skills remain project-local rather than being baked into Pi's global state,
	// so each generated app carries the capabilities appropriate to its repo.
	reportLaunchProgress(w, 1, "Setting up agent skills...")
	skillsAdded := ensureSkills(app)

	reportLaunchProgress(w, 2, "Checking application account...")
	// Ensure the OpenWhisk user exists and password is in sync
	log.Printf("Checking OpenWhisk user for %s...", app)
	cfg, err := loadTrustantConfig()
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to load config: %s", err)})
		return
	}
	// Configure owns Pi's global provider/model state. Edit intentionally avoids
	// repairing it here. Keep an API-side guard as well as the applist redirect
	// so a stale/direct browser tab cannot launch an unconfigured Pi runtime.
	if piDefaultModel(cfg) == "" {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":          "Pi model is not configured",
			"setup_required": true,
		})
		return
	}
	storedPassword := ""
	if cfg.Apps != nil && cfg.Apps[app] != nil {
		storedPassword = cfg.Apps[app].Password
	}

	kubegetCmd := opsCommand("util", "kubeget", "whiskuser/"+app, ".spec.password")
	kubegetOutput, kubegetErr := kubegetCmd.Output()
	if kubegetErr != nil {
		// User doesn't exist: recreate it using the password from the workbench
		// .env (OPS_PASSWORD), which was (re)generated above. Fall back to the
		// stored config password only if .env has none.
		recreatePassword := parseEnvFile(filepath.Join(workbenchPath, ".env"))["OPS_PASSWORD"]
		if recreatePassword == "" {
			recreatePassword = storedPassword
		}
		if recreatePassword == "" {
			json.NewEncoder(w).Encode(map[string]string{"error": "No password in .env or config for user " + app + ", cannot recreate"})
			return
		}
		log.Printf("User %s not found, creating with password from .env...", app)
		email := app + "@n7s.co"
		if output, err := addOpsUser(app, email, recreatePassword); err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to create user: %s", string(output))})
			return
		}
		log.Printf("User %s created successfully", app)
	} else {
		// User exists, check if password matches
		remotePassword := strings.TrimSpace(string(kubegetOutput))
		if remotePassword != storedPassword && remotePassword != "" {
			log.Printf("Password mismatch for %s, updating stored password", app)
			if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
				wsCfg.ensureApp(app).Password = remotePassword
				return nil
			}); err != nil {
				log.Printf("Warning: failed to update stored password: %s", err)
			} else if err := generateAppEnvFiles(app); err != nil {
				log.Printf("Warning: failed to regenerate .env after password update: %s", err)
			}
		}
	}

	reportLaunchProgress(w, 3, "Connecting to Trustant Serverless...")
	// Run ops ide login (always, even when reusing workbench)
	log.Printf("Running ops ide login for %s...", app)
	// ops ide login merges into the single global ~/.ops/config.json, so a
	// previous app's service blocks would survive and be indistinguishable from
	// this app's — a wrong service binding, not noise. See shared.go.
	removeOpsConfig()
	waiting := func(pending bool) {
		if pending {
			reportLaunchProgress(w, 3, "Waiting for Trustant Serverless to answer (up to 5 minutes)...")
			return
		}
		reportLaunchProgress(w, 3, "Waiting for the application account to be ready (up to 5 minutes)...")
	}
	if output, err := runOpsIDELogin(workbenchPath, app, waiting); err != nil {
		log.Printf("ops ide login for %s failed: %s, output: %s", app, err, string(output))
		message := fmt.Sprintf("ops ide login failed: %s", string(output))
		if opsUserNotReady(output, app) {
			message = fmt.Sprintf("The account for %s is still being created. Wait a few minutes, then open the app again.", app)
		} else if opsLoginPending(output) {
			message = "Trustant Serverless did not answer the login in time. Wait a few minutes, then open the app again."
		}
		json.NewEncoder(w).Encode(map[string]string{"error": message})
		return
	}
	log.Printf("ops ide login for %s completed successfully", app)

	// ops ide login (re)writes ~/.ops/config.json with the app user's service
	// bindings. The project MCP generation below reads that file, so log
	// which service blocks landed — a missing block here is exactly why an MCP
	// server would be skipped or misconfigured (spec/4-launch.md).
	logOpsServiceBlocks(app)
	if err := generateAppEnvFiles(app); err != nil {
		log.Printf("Warning: failed to regenerate .env after ops ide login: %s", err)
	}

	reportLaunchProgress(w, 4, "Cleaning previous build...")
	// Run ops ide clean
	log.Printf("Running ops ide clean for %s...", app)
	cleanCmd := opsIDECommand(workbenchPath, "clean")
	if output, err := cleanCmd.CombinedOutput(); err != nil {
		log.Printf("ops ide clean for %s failed: %s, output: %s", app, err, string(output))
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("ops ide clean failed: %s", string(output))})
		return
	}
	log.Printf("ops ide clean for %s completed successfully", app)

	reportLaunchProgress(w, 5, "Deploying application...")
	// Run ops ide deploy
	log.Printf("Running ops ide deploy for %s...", app)
	deployCmd := opsIDECommand(workbenchPath, "deploy")
	if output, err := deployCmd.CombinedOutput(); err != nil {
		log.Printf("ops ide deploy for %s failed: %s, output: %s", app, err, string(output))
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("ops ide deploy failed: %s", string(output))})
		return
	}
	log.Printf("ops ide deploy for %s completed successfully", app)

	// Detect ports
	leftPort := truacpPort
	rightPort := opsdevelPort

	// Check if ports are free. If a port is held — typically by an orphaned
	// truacp/devel from a prior launch whose pgid file is gone, so
	// terminateLeftoverProcesses couldn't clean it up — reclaim it by killing
	// the listener directly before giving up.
	if !isPortFree(leftPort) && !reclaimPort(leftPort) {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Port %d (truacp) is not available", leftPort)})
		return
	}
	if !isPortFree(rightPort) && !reclaimPort(rightPort) {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Port %d (opsdevel) is not available", rightPort)})
		return
	}

	// Generate MCP entries and companion CLIs from one post-login snapshot.
	// WHY: service endpoints are an atomic platform contract; two reads can
	// drift when ops refreshes ~/.ops/config.json during launch.
	serviceConfig, err := loadOpsConfig()
	if err != nil {
		reportLaunchProgress(w, 6, "Preparing agent tools...")
		log.Printf("Failed to load post-login service configuration: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to load post-login service configuration: %s", err),
		})
		return
	}

	// Generate the project assets consumed by Pi: standard .mcp.json,
	// AGENTS.md, the OpenServerless contract, and local checkers.
	// Provider/model configuration is global under ~/.pi/agent.
	if err := generateProjectAssetsInDir(workbenchPath, buildMCPFromOpsConfig(serviceConfig)); err != nil {
		log.Printf("Failed to generate project assets: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to generate project assets: %s", err),
		})
		return
	}
	// Link CLAUDE.md -> AGENTS.md and .claude -> .agents so every agent shares
	// one configuration. Runs here because AGENTS.md must exist first, and
	// because creating .agents before ensureSkills would suppress skills setup.
	ensureAgentConfigLinks(workbenchPath)
	// Commit the launch-owned content that belongs in the repo: the lock file
	// npm install produced earlier and the freshly written AGENTS.md. Last,
	// because only now are both in their final state.
	commitLaunchProjectFiles(workbenchPath)
	// Configure the CLI tooling (rclone, psql, redis-cli) that accompanies the
	// MCP servers generated above from ~/.ops/config.json. WHY: these wrappers
	// are one launch contract with the MCP entries; continuing after a required
	// wrapper fails would expose tooling Pi cannot actually use.
	if err := setupServiceToolingFromConfig(serviceConfig); err != nil {
		log.Printf("Service tooling configuration failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("service tooling configuration failed: %s", err),
		})
		return
	}
	browserURL, err := browserVisibleDevelopmentURL(r)
	if err != nil {
		log.Printf("Trustant Pi development URL resolution failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to resolve browser-visible development URL: %s", err),
		})
		return
	}
	extensionPath, err := trustantPiExtensionPath()
	if err != nil {
		log.Printf("Trustant Pi extension validation failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to validate Trustant Pi extension: %s", err),
		})
		return
	}
	watcherLogPath, err := opsDevelLogPath(app)
	if err != nil {
		log.Printf("Trustant watcher log path resolution failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to resolve ops ide devel log: %s", err),
		})
		return
	}
	initialWatcherLog, err := openRotatingRuntimeLog(watcherLogPath)
	if err != nil {
		log.Printf("Trustant watcher log initialization failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to initialize ops ide devel log: %s", err),
		})
		return
	}
	// WHY: create and protect the host-owned log before Pi validates the
	// manifest, so managed mode never starts with a declared but absent source.
	fmt.Fprintf(initialWatcherLog, "\n[trustant] preparing ops ide devel for %s at %s\n", app, time.Now().Format(time.RFC3339))
	initialWatcherLog.Close()
	runtimeManifestPath, err := writeTrustantPiRuntimeManifest(app, workbenchPath, browserURL, watcherLogPath)
	if err != nil {
		log.Printf("Trustant Pi runtime manifest generation failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to generate Trustant Pi runtime manifest: %s", err),
		})
		return
	}
	notebookEnv, err := notebookRuntimeEnvironment(app)
	if err != nil {
		log.Printf("Trustant notebook configuration failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to prepare notebook configuration: %s", err),
		})
		return
	}

	reportLaunchProgress(w, 7, "Starting coding services...")
	// Start truacp. It serves its React UI on :4096 and owns the ACP session,
	// spawning pi-acp (and therefore Pi) in the selected workbench directory.
	// Trustant does not bootstrap or rewrite an agent session URL.
	log.Printf("Starting truacp for %s on port %d...", app, leftPort)
	truacpCmd := exec.Command("truacp", "--port", strconv.Itoa(leftPort), "--dir", workbenchPath)
	truacpCmd.Dir = workbenchPath
	truacpCmd.Stdout = os.Stdout
	truacpCmd.Stderr = os.Stderr
	truacpCmd.Env = appServiceRuntimeEnv(os.Environ())
	// Not parsed back from .env: that would trim blanks around a value.
	appEnv, _, err := appEnvValues(app)
	if err != nil {
		log.Printf("Reading the variables of %s failed: %s", app, err)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("failed to read the app variables: %s", err)})
		return
	}
	for key, value := range appEnv {
		// Service bindings are reconstructed from the post-login ops config by
		// appServiceRuntimeEnv; accepting duplicates from .env could select stale
		// credentials after an app switch.
		if isServiceRuntimeEnvKey(key) {
			continue
		}
		truacpCmd.Env = append(truacpCmd.Env, key+"="+value)
	}
	// TruACP also supports standalone use, where its local endpoint form and Pi
	// update notice are appropriate. Append these managed-runtime controls last
	// so neither the inherited environment nor an application .env can override
	// Trustant's ownership of configuration and dependency updates.
	managedEnv := []string{
		"TRUSTANT_MANAGED_RUNTIME=1",
		"TRUSTANT_RUNTIME_CONFIG=" + runtimeManifestPath,
		"TRUSTANT_PI_EXTENSION_PATH=" + extensionPath,
		// Lets the assistant's redeploy tool authenticate to this server
		// without a browser session (see internal_token.go).
		"TRUSTANT_INTERNAL_TOKEN=" + internalToken(),
		"PI_SKIP_VERSION_CHECK=1",
		// Claude Code is not shipped in the image; TruACP installs it on demand
		// once the user accepts Anthropic's terms. Put that install on the
		// persistent workspace volume so it survives a pod restart.
		"TRUACP_CLAUDE_PREFIX=" + stateDir("agents", "claude"),
	}
	managedEnv = append(managedEnv, notebookEnv...)
	// One-shot bootstrap (spec/4-launch.md): an app created with a notebook to
	// run on first launch (the Lovable conversion) asks TruACP to auto-run
	// template.md. Cleared below once the launch has succeeded.
	bootstrap := appBootstrapNotebook(app)
	if bootstrap != "" {
		managedEnv = append(managedEnv, "TRUSTANT_BOOTSTRAP_NOTEBOOK=1")
	}
	truacpCmd.Env = appendEnvironmentOverrides(truacpCmd.Env, managedEnv...)
	// Keep truacp, pi-acp, Pi and ops ide devel in one process group.
	truacpCmd.SysProcAttr = procGroupAttr()

	// Log exactly what we are about to run so failures are visible in the air console.
	if bin, lookErr := exec.LookPath("truacp"); lookErr != nil {
		log.Printf("truacp: WARNING `truacp` not found in PATH: %s", lookErr)
	} else {
		log.Printf("truacp: binary=%s", bin)
	}
	log.Printf("truacp: cmd=`%s`", strings.Join(truacpCmd.Args, " "))
	log.Printf(
		"truacp: dir=%s mcp=%s runtime=%s development=%s appEnvCount=%d",
		workbenchPath,
		filepath.Join(workbenchPath, ".mcp.json"),
		runtimeManifestPath,
		browserURL,
		len(appEnv),
	)

	if err := truacpCmd.Start(); err != nil {
		log.Printf("truacp: FAILED to start: %s", err)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to start truacp: %s", err)})
		return
	}

	log.Printf("truacp: started pid=%d in directory: %s", truacpCmd.Process.Pid, workbenchPath)

	// Get the process group ID
	pgid, err := getpgid(truacpCmd.Process.Pid)
	if err != nil {
		truacpCmd.Process.Kill()
		// Reaped here: nothing else waits for it, and it would stay a zombie.
		_ = truacpCmd.Wait()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to get process group: %s", err)})
		return
	}

	// Check truacp doesn't terminate within 0.5 seconds.
	truacpExited := make(chan error, 1)
	go func() {
		truacpExited <- truacpCmd.Wait()
	}()

	select {
	case err := <-truacpExited:
		// Process exited within 0.5 seconds - this is an error
		errMsg := "truacp exited unexpectedly"
		if err != nil {
			errMsg = fmt.Sprintf("truacp exited with error: %s", err)
		}
		log.Printf("truacp: %s (see truacp stdout/stderr above for the cause)", errMsg)
		json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
		return
	case <-time.After(500 * time.Millisecond):
		// Process is still running - continue
		log.Printf("truacp: pid=%d still alive after 500ms, serving on port %d", truacpCmd.Process.Pid, leftPort)
	}

	// Write pgid and current app name to files
	if err := writePgid(pgid); err != nil {
		killPgid(pgid)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to write pgid file: %s", err)})
		return
	}
	if err := writeCurrentApp(app); err != nil {
		log.Printf("Warning: failed to write current app file: %s", err)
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

	// Start ops ide devel in the same process group
	log.Printf("Starting ops ide devel for %s on port %d...", app, rightPort)
	develLog, err := openRotatingRuntimeLog(watcherLogPath)
	if err != nil {
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to open ops ide devel log: %s", err)})
		return
	}
	fmt.Fprintf(develLog, "[trustant] starting managed watcher at %s\n", time.Now().Format(time.RFC3339))
	develCmd := opsDevelCommand(workbenchPath, false)
	develOutput := io.MultiWriter(os.Stdout, develLog)
	develCmd.Stdout = develOutput
	develCmd.Stderr = develOutput
	// Join the same process group as truacp.
	develCmd.SysProcAttr = procJoinGroupAttr(pgid)

	if err := develCmd.Start(); err != nil {
		fmt.Fprintf(develLog, "[trustant] watcher failed to start: %s\n", err)
		develLog.Close()
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to start ops ide devel: %s", err)})
		return
	}

	// Check ops ide devel doesn't terminate within 0.5 seconds
	develExited := make(chan error, 1)
	go func() {
		waitErr := develCmd.Wait()
		fmt.Fprintf(develLog, "[trustant] watcher exited at %s: %v\n", time.Now().Format(time.RFC3339), waitErr)
		develLog.Close()
		develExited <- waitErr
	}()

	select {
	case err := <-develExited:
		// Process exited within 0.5 seconds - this is an error
		errMsg := "ops ide devel exited unexpectedly"
		if err != nil {
			errMsg = fmt.Sprintf("ops ide devel exited with error: %s", err)
		}
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
		return
	case <-time.After(500 * time.Millisecond):
		// Process is still running - continue
	}

	reportLaunchProgress(w, 8, "Waiting for services to become ready...")
	// Wait for both ports to be listening
	log.Printf("Waiting for ports %d and %d to be listening...", leftPort, rightPort)
	if err := waitForPort(leftPort, scaledTimeout(120*time.Second)); err != nil {
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("truacp failed to start listening: %s", err)})
		return
	}
	if err := waitForPort(rightPort, scaledTimeout(120*time.Second)); err != nil {
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("ops ide devel failed to start listening: %s", err)})
		return
	}

	// Not earlier: the browser runs the notebook only after a successful launch,
	// so a launch that fails after TruACP started must leave it for the retry.
	if bootstrap != "" {
		clearAppBootstrapNotebook(app)
	}

	log.Printf("Services for %s started - truacp on port %d, opsdevel on port %d", app, leftPort, rightPort)
	launched = true
	json.NewEncoder(w).Encode(map[string]interface{}{
		"left":         leftPort,
		"right":        rightPort,
		"skills_added": skillsAdded,
		"warning":      viteExposure(rightPort),
	})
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
	case !namePattern.MatchString(current):
		return nil, errors.New("invalid active app name")
	case !lockWorkbenchActivity(workbenchSwitchWait):
		return nil, fmt.Errorf("finish the assistant turn and close any open Trustant terminals before switching from %s (a terminal closed just now can take a few seconds to stop: retry shortly)", current)
	}
	if err := saveWorkbenchBeforeSwitch(current); err != nil {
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
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleActiveApp handles GET /api/active-app and reports which app the
// workbench currently runs. An Edit tab left open on app A polls it: the
// assistant and preview ports (4096/5173) are shared, so once another tab
// launches B the stale tab would otherwise drive B under A's labels.
func handleActiveApp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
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
