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
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The launch steps that the MCP server's init shares with the UI launch
// (handleLaunchGet, mcpinit.go). Callers hold the runtime lifecycle lock and
// have already stopped whatever deploys with the global ops session.

// launchError is a failed launch step; payload is the JSON object the launch API
// answers with.
type launchError struct {
	payload map[string]interface{}
	cause   error
}

func (e *launchError) Error() string { return fmt.Sprint(e.payload["error"]) }
func (e *launchError) Unwrap() error { return e.cause }

// errServiceConfig marks a post-login ops configuration that cannot be read.
var errServiceConfig = errors.New("service configuration")

func launchFailure(message string) error {
	return &launchError{payload: map[string]interface{}{"error": message}}
}

func launchFailuref(format string, args ...interface{}) error {
	return launchFailure(fmt.Sprintf(format, args...))
}

// launchErrorPayload is what the launch API answers for err.
func launchErrorPayload(err error) map[string]interface{} {
	var failed *launchError
	if errors.As(err, &failed) {
		return failed.payload
	}
	return map[string]interface{}{"error": err.Error()}
}

// prepareWorkbench checks app out, writes its environment files and refuses an
// app with unresolved variables. It returns the workbench path and whether
// skills were added; beforeSkills runs just before they are.
func prepareWorkbench(app string, beforeSkills func()) (string, bool, error) {
	workspacePath := filepath.Join(WorkspaceDir, "workspace", app)
	// Clone to workbench if not already present
	// Use absolute path so child processes (Vite) resolve watches correctly
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		return "", false, launchFailuref("Failed to resolve workbench path: %s", err)
	}
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		log.Printf("Cloning workspace/%s to workbench/%s...", app, app)
		if err := os.MkdirAll(WorkbenchDir, 0755); err != nil {
			return "", false, launchFailuref("Failed to create workbench dir: %s", err)
		}
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if output, err := cloneCmd.CombinedOutput(); err != nil {
			return "", false, launchFailuref("Failed to clone to workbench: %s", string(output))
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
		return "", false, &launchError{payload: map[string]interface{}{
			"error":       "Missing required environment variables",
			"missing_env": names,
			"imports":     all,
		}}
	}

	beforeSkills()
	return workbenchPath, ensureSkills(app), nil
}

// ensureAppAccount makes sure the OpenServerless user of app exists and that the
// stored password is the one of that user.
func ensureAppAccount(app, workbenchPath string, cfg *trustantConfig) error {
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
			return launchFailure("No password in .env or config for user " + app + ", cannot recreate")
		}
		log.Printf("User %s not found, creating with password from .env...", app)
		email := app + "@n7s.co"
		if output, err := addOpsUser(app, email, recreatePassword); err != nil {
			return launchFailuref("Failed to create user: %s", string(output))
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
	return nil
}

// loginLaunchedApp logs ops in as app and refreshes its environment files.
// waiting is runOpsIDELogin's onWait.
func loginLaunchedApp(app, workbenchPath string, waiting func(pending bool)) error {
	// Run ops ide login (always, even when reusing workbench)
	log.Printf("Running ops ide login for %s...", app)
	// ops ide login merges into the single global ~/.ops/config.json, so a
	// previous app's service blocks would survive and be indistinguishable from
	// this app's — a wrong service binding, not noise. See shared.go.
	removeOpsConfig()
	if output, err := runOpsIDELogin(workbenchPath, app, waiting); err != nil {
		log.Printf("ops ide login for %s failed: %s, output: %s", app, err, string(output))
		message := fmt.Sprintf("ops ide login failed: %s", string(output))
		if opsUserNotReady(output, app) {
			message = fmt.Sprintf("The account for %s is still being created. Wait a few minutes, then open the app again.", app)
		} else if opsLoginPending(output) {
			message = "Trustant Serverless did not answer the login in time. Wait a few minutes, then open the app again."
		}
		return launchFailure(message)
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
	return nil
}

// deployLaunchedApp deploys the workbench of a launch. A function OpenServerless
// refuses is the warning, not an error: the app must open to be corrected.
func deployLaunchedApp(app, workbenchPath string) (warning string, err error) {
	log.Printf("Running ops ide deploy for %s...", app)
	output, err := opsIDECommand(workbenchPath, "deploy").CombinedOutput()
	if err != nil {
		log.Printf("ops ide deploy for %s failed: %s, output: %s", app, err, string(output))
		return "", launchFailuref("ops ide deploy failed: %s", string(output))
	}
	if refused := refusedReport(string(output)); refused != "" {
		return "The app is open, but " + refused, nil
	}
	log.Printf("ops ide deploy for %s completed successfully", app)
	return "", nil
}

// generateLaunchProjectFiles writes .mcp.json, AGENTS.md, the contract, the
// checkers and the agent links, commits what belongs in the repository and
// returns the service configuration they were built from.
func generateLaunchProjectFiles(workbenchPath string) (*opsConfig, error) {
	// Generate MCP entries and companion CLIs from one post-login snapshot.
	// WHY: service endpoints are an atomic platform contract; two reads can
	// drift when ops refreshes ~/.ops/config.json during launch.
	serviceConfig, err := loadOpsConfig()
	if err != nil {
		log.Printf("Failed to load post-login service configuration: %s", err)
		return nil, &launchError{payload: map[string]interface{}{"error": fmt.Sprintf("failed to load post-login service configuration: %s", err)}, cause: errServiceConfig}
	}

	// The data browsers of the app use them from here on.
	if err := saveAppServices(filepath.Base(workbenchPath), serviceConfig); err != nil {
		log.Printf("Failed to save the services of the app: %s", err)
	}

	// Generate the project assets consumed by Pi: standard .mcp.json,
	// AGENTS.md, the OpenServerless contract, and local checkers.
	// Provider/model configuration is global under ~/.pi/agent.
	if err := generateProjectAssetsInDir(workbenchPath, buildMCPFromOpsConfig(serviceConfig)); err != nil {
		log.Printf("Failed to generate project assets: %s", err)
		return nil, launchFailuref("failed to generate project assets: %s", err)
	}
	// Link CLAUDE.md -> AGENTS.md and .claude -> .agents so every agent shares
	// one configuration. Runs here because AGENTS.md must exist first, and
	// because creating .agents before ensureSkills would suppress skills setup.
	ensureAgentConfigLinks(workbenchPath)
	// Commit the launch-owned content that belongs in the repo: the lock file
	// npm install produced earlier and the freshly written AGENTS.md. Last,
	// because only now are both in their final state.
	commitLaunchProjectFiles(workbenchPath)
	return serviceConfig, nil
}
