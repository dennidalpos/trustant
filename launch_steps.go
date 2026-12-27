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
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/settings"
)

// The launch steps that the MCP server's init shares with the UI launch
// (handleLaunchGet, mcpinit.go). Callers hold the runtime lifecycle lock and
// have already stopped whatever deploys with the global ops session.

// launchError is a failed launch step; payload is the JSON object the launch API
// answers with.
type launchError struct {
	payload map[string]interface{}
}

func (e *launchError) Error() string { return fmt.Sprint(e.payload["error"]) }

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
// app with unresolved variables. It returns the workbench path, whether skills
// were added and the warning of staleSharedWarning; beforeSkills runs just before
// the skills are added.
func prepareWorkbench(app string, beforeSkills func()) (path string, skillsAdded bool, warning string, err error) {
	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", app)
	// Clone to workbench if not already present
	// Use absolute path so child processes (Vite) resolve watches correctly
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		return "", false, "", launchFailuref("Failed to resolve workbench path: %s", err)
	}
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		log.Printf("Cloning workspace/%s to workbench/%s...", app, app)
		if err := os.MkdirAll(settings.WorkbenchDir, 0755); err != nil {
			return "", false, "", launchFailuref("Failed to create workbench dir: %s", err)
		}
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if output, err := cloneCmd.CombinedOutput(); err != nil {
			return "", false, "", launchFailuref("Failed to clone to workbench: %s", string(output))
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
	failedProducers := refreshSharedPool(app)
	warning = staleSharedWarning(app, failedProducers)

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
		payload := map[string]interface{}{
			"error":       "Missing required environment variables",
			"missing_env": names,
			"imports":     all,
		}
		if failed := missingSharedWarning(app, failedProducers, pending); failed != "" {
			payload["warning"] = failed
		}
		return "", false, "", &launchError{payload: payload}
	}

	beforeSkills()
	return workbenchPath, ensureSkills(app), warning, nil
}

// ensureAppAccount makes sure the OpenServerless user of app exists and that the
// stored password is the one of that user. Only an answer of the cluster that the
// user is not there creates it. ctx is the one of openAccountSession.
func ensureAppAccount(ctx context.Context, app, workbenchPath string, cfg *trustantConfig) error {
	exists, err := checkOpenServerlessUser(ctx, app)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return launchFailure(accountUnchecked(app, "open the app again", err))
	}
	if !exists {
		return createAppAccount(app, workbenchPath, cfg)
	}
	output, err := opsCommand("util", "kubeget", "whiskuser/"+app, ".spec.password").Output()
	if err != nil {
		log.Printf("Could not read the password of the account of %s: %s, output: %s", app, err, commandStderr(err))
		return launchFailure(accountUnchecked(app, "open the app again", err))
	}
	if password := strings.TrimSpace(string(output)); password != "" {
		storeAccountPassword(app, password, cfg)
	}
	return nil
}

// errAddUser is a failed `ops admin adduser`, which can have created the user.
var errAddUser = errors.New("Failed to create user")

// createAppAccount creates the OpenServerless user of app with the password from
// the workbench .env (OPS_PASSWORD), or with the stored one if .env has none. The
// operator finishes the user later. The new user has new credentials, so a session
// of the previous one, which would still look valid, is dropped.
func createAppAccount(app, workbenchPath string, cfg *trustantConfig) error {
	password := parseEnvFile(filepath.Join(workbenchPath, ".env"))["OPS_PASSWORD"]
	if password == "" && cfg.Apps[app] != nil {
		password = cfg.Apps[app].Password
	}
	if password == "" {
		return launchFailure("No password in .env or config for user " + app + ", cannot recreate")
	}
	if developmentSessionActive(app) {
		removeOpsConfig()
	}
	// Before the creation, which can fail after it made the user: the configuration
	// must have the password of the user in any case.
	storeAccountPassword(app, password, cfg)
	log.Printf("User %s not found, creating with password from .env...", app)
	if output, err := addOpsUser(app, app+"@n7s.co", password); err != nil {
		log.Printf("Failed to create user %s: %s, output: %s", app, err, string(output))
		return fmt.Errorf("%w: %s", errAddUser, string(output))
	}
	log.Printf("User %s created successfully", app)
	return nil
}

// storeAccountPassword stores the password of the user of app on the cluster, when
// the configuration has another one, and writes it in the environment files.
func storeAccountPassword(app, password string, cfg *trustantConfig) {
	if cfg.Apps[app] != nil && cfg.Apps[app].Password == password {
		return
	}
	log.Printf("Password mismatch for %s, updating stored password", app)
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		wsCfg.ensureApp(app).Password = password
		return nil
	}); err != nil {
		log.Printf("Warning: failed to update stored password: %s", err)
	} else if err := generateAppEnvFiles(app); err != nil {
		log.Printf("Warning: failed to regenerate .env after password update: %s", err)
	}
}

// accountUnchecked tells the user that the cluster could not be asked for the
// account of app, because of err, and what to do once it can.
func accountUnchecked(app, retry string, err error) string {
	if clusterAccessDenied(err) {
		return fmt.Sprintf("the cluster denied access, so the account of %s could not be checked. Check the kubeconfig of Trustant, which may have expired, then %s", app, retry)
	}
	return fmt.Sprintf("the cluster did not answer, so the account of %s could not be checked. When it answers, %s", app, retry)
}

// retryWithRedeploy deploys the whole app again after a refusal. Commit does not: it
// finds nothing left to save.
const retryWithRedeploy = "open the app and run Utils > Redeploy"

// What to do after the account was created again. It has new service credentials,
// which only a full launch, or the MCP preparation of an app that is not open in
// Edit, writes in .mcp.json, the command line tools and the saved services. Both
// wait for the account.
const (
	reopenForAccount = "If the app is open, leave it with Back. Then click Edit in the application list: it waits for the account and deploys the app"
	selectForAccount = "Call app_select with this app: it waits for the account and deploys the functions. If the app is open in the web UI, the user must leave it with Back first"
)

// openAccountSession is ensureDevelopmentLogin for a command of the user, after
// checking that the account of app is there: a cluster made again under a kept
// workspace has no accounts, while the session of the app still looks valid. retry
// is the advice when the cluster does not answer, pending the one while the operator
// is still creating the account, and missing answers when there is none.
//
// ctx ends only the question to the cluster, never the creation of the account, the
// login or what the caller does next. The web handlers pass context.Background(): a
// browser that closes does not stop the work it asked for.
// Callers must hold the runtime lifecycle lock.
func openAccountSession(ctx context.Context, app, retry, pending string, missing func() error) error {
	exists, err := checkOpenServerlessUser(ctx, app)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New(accountUnchecked(app, retry, err))
	}
	if !exists {
		return missing()
	}
	err = ensureDevelopmentLogin(app)
	if errors.Is(err, errOpsUserNotReady) {
		return fmt.Errorf("the account of %s is still being created. %s", app, pending)
	}
	return err
}

// openDeploySession is openAccountSession for a deploy. A missing account is created
// and the answer is an error at once: the operator needs minutes to finish it, and
// the callers hold the lock. reopen tells the user how to go on with a new account.
func openDeploySession(ctx context.Context, app, retry, reopen string) error {
	return openAccountSession(ctx, app, retry, reopen, func() error {
		workbenchPath, err := canonicalWorkbenchPath(app)
		if err != nil {
			return err
		}
		cfg, err := loadTrustantConfig()
		if err != nil {
			return fmt.Errorf("load configuration: %w", err)
		}
		if err := createAppAccount(app, workbenchPath, cfg); err != nil {
			return accountNotCreated(ctx, app, reopen, err)
		}
		return fmt.Errorf("the account of %s was missing on the cluster and has been created again. %s", app, reopen)
	})
}

// accountNotCreated is the answer to a deploy whose createAppAccount failed with
// err. If the account is there all the same, the next deploy would find it and leave
// the old service passwords in .mcp.json: only reopen writes the new ones.
func accountNotCreated(ctx context.Context, app, reopen string, err error) error {
	failure := fmt.Errorf("the account of %s is missing on the cluster: %w", app, err)
	if !errors.Is(err, errAddUser) {
		return failure
	}
	exists, checkErr := checkOpenServerlessUser(ctx, app)
	switch {
	case checkErr != nil:
		return fmt.Errorf("%s\n\nThe cluster did not say whether the account is there now. %s", strings.TrimSpace(failure.Error()), reopen)
	case exists:
		return fmt.Errorf("the account of %s was missing on the cluster. It is there now, but its creation ended with an error. %s\n\n%w", app, reopen, err)
	}
	return failure
}

// errNoAppAccount is an account that is not there, for what only removes.
var errNoAppAccount = errors.New("there is nothing to remove")

// openUndeploySession is openAccountSession for an operation that removes what is
// deployed: a missing account is errNoAppAccount, and nothing is created.
func openUndeploySession(ctx context.Context, app string) error {
	return openAccountSession(ctx, app, "try again", "Wait a few minutes, then try again", func() error {
		return fmt.Errorf("the account of %s does not exist on the cluster: %w", app, errNoAppAccount)
	})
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
		if errors.Is(err, errOpsUserNotReady) {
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
	output, err := deployWholeApp(workbenchPath)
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
func generateLaunchProjectFiles(workbenchPath string) (*opsconfig.Config, error) {
	// Generate MCP entries and companion CLIs from one post-login snapshot.
	// WHY: service endpoints are an atomic platform contract; two reads can
	// drift when ops refreshes ~/.ops/config.json during launch.
	serviceConfig, err := opsconfig.Load()
	if err != nil {
		log.Printf("Failed to load post-login service configuration: %s", err)
		return nil, launchFailuref("failed to load post-login service configuration: %s", err)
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
