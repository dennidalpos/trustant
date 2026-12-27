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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/progress"
	"github.com/trustant/trustant/internal/settings"
)

// handlePublish routes publish requests by URL path
func handlePublish(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodPost) {
		return
	}

	switch r.URL.Path {
	case "/api/publish/push":
		handlePublishPush(w, r)
	case "/api/publish/force-push":
		handlePublishForcePush(w, r)
	case "/api/publish/remote":
		handlePublishRemote(w, r)
	case "/api/publish/provision":
		handlePublishProvision(w, r)
	default:
		http.Error(w, "Not found", http.StatusNotFound)
	}
}

// Publish progress stage counts. Streamed to the UI as `total` so the progress
// bar can size itself. See spec/6-publish.md.
const (
	publishPushProgressTotal   = 3
	publishRemoteProgressTotal = 6
)

// preparePublishResponseWriter upgrades the response to SSE when the client
// asks for it. Requests without `Accept: text/event-stream` — notably the
// needs_config probe — keep the plain JSON behaviour.
func preparePublishResponseWriter(w http.ResponseWriter, r *http.Request, total int) (http.ResponseWriter, bool) {
	writer, ok := progress.PrepareResponseWriter(w, r, total, "publish progress streaming is not supported")
	if !ok {
		return nil, false
	}
	if _, streaming := writer.(*progress.SSEResponseWriter); !streaming {
		writer.Header().Set("Content-Type", "application/json")
	}
	return writer, true
}

// writePublishJSON writes the terminal payload. On the streaming path the
// status code is not written: the SSE response is already committed as 200 and
// the outcome travels in the `done`/`error` event.
func writePublishJSON(w http.ResponseWriter, status int, payload interface{}) {
	if _, streaming := w.(*progress.SSEResponseWriter); !streaming {
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
	}
	json.NewEncoder(w).Encode(payload)
}

// writePublishError reports a request-validation failure. It replaces
// http.Error on the publish paths: once the response has been upgraded to SSE,
// http.Error's plain-text body carries no `data:` line, so the client would see
// the stream end with no terminal event and no reason for the failure.
func writePublishError(w http.ResponseWriter, message string, status int) {
	if _, streaming := w.(*progress.SSEResponseWriter); streaming {
		writePublishJSON(w, status, map[string]string{"error": message})
		return
	}
	http.Error(w, message, status)
}

// handlePublishPush handles POST /api/publish/push
// Pushes code to a production GitHub repository. Not license-gated: only
// publishing to a server needs a license. See spec/14-license.md.
func handlePublishPush(w http.ResponseWriter, r *http.Request) {
	// The body must be decoded before the SSE upgrade: upgrading flushes the
	// response, after which Go's server no longer serves the unread body.
	var req struct {
		Name string `json:"name"`
		Repo string `json:"repo"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	var ok bool
	if w, ok = preparePublishResponseWriter(w, r, publishPushProgressTotal); !ok {
		return
	}
	progress.Report(w, 1, "Checking license and repository configuration...")

	if !apprepo.NamePattern.MatchString(req.Name) {
		writePublishError(w, "Invalid name format", http.StatusBadRequest)
		return
	}

	// The push rewrites the workspace's production remote, which Pull also
	// configures: serialized with it and with Save, no operation pushes
	// or fetches through a remote another one is replacing.
	unlock := lockRuntimeLifecycle("publish push " + req.Name)
	defer unlock()

	var opsRepo string
	if req.Repo != "" {
		if !apprepo.RepoPattern.MatchString(req.Repo) {
			writePublishError(w, "Repo must be in format org/repo", http.StatusBadRequest)
			return
		}
		if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
			wsCfg.ensureApp(req.Name).ensureProduction()["OPS_REPO"] = req.Repo
			return nil
		}); err != nil {
			writePublishError(w, "Failed to save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
		opsRepo = req.Repo
	} else if wsCfg, err := loadWorkspaceConfig(); err == nil {
		if app := wsCfg.Apps[req.Name]; app != nil {
			opsRepo = app.Production["OPS_REPO"]
		}
	}
	if opsRepo == "" {
		writePublishJSON(w, http.StatusOK, map[string]interface{}{"needs_config": true})
		return
	}

	// Use workspace bare repo to push
	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", req.Name)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		writePublishJSON(w, http.StatusBadRequest, map[string]string{
			"error": "App not found in workspace",
		})
		return
	}

	progress.Report(w, 2, "Configuring production remote...")
	var output bytes.Buffer
	branch, err := gitDefaultBranch(workspacePath)
	if err != nil {
		writePublishJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if err := ensureProductionRemoteStreaming(w, workspacePath, opsRepo, &output); err != nil {
		writePublishJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error(), "output": output.String()})
		return
	}
	progress.Report(w, 3, "Pushing to GitHub...")
	if err := runGitCommandStreaming(w, workspacePath, &output, "push", "production", branch); err != nil {
		log.Printf("Git push to production failed: %s", err)
		writePublishJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  err.Error(),
			"output": output.String(),
		})
		return
	}

	writePublishJSON(w, http.StatusOK, map[string]string{
		"output": output.String(),
	})
}

// handlePublishForcePush handles POST /api/publish/force-push
// Force pushes code to the production GitHub repository. Not license-gated.
func handlePublishForcePush(w http.ResponseWriter, r *http.Request) {
	// Decode before upgrading; see handlePublishPush.
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	var ok bool
	if w, ok = preparePublishResponseWriter(w, r, publishPushProgressTotal); !ok {
		return
	}
	progress.Report(w, 1, "Checking license and repository configuration...")

	if !apprepo.NamePattern.MatchString(req.Name) {
		writePublishError(w, "Invalid name format", http.StatusBadRequest)
		return
	}

	// Serialized like handlePublishPush.
	unlock := lockRuntimeLifecycle("publish force-push " + req.Name)
	defer unlock()

	// Load config to get OPS_REPO
	wsCfg, err := loadWorkspaceConfig()
	if err != nil {
		writePublishJSON(w, http.StatusOK, map[string]string{"error": "Failed to load config: " + err.Error()})
		return
	}
	if wsCfg.Apps == nil || wsCfg.Apps[req.Name] == nil || wsCfg.Apps[req.Name].Production == nil {
		writePublishJSON(w, http.StatusOK, map[string]string{"error": "No production config found"})
		return
	}

	opsRepo := wsCfg.Apps[req.Name].Production["OPS_REPO"]
	if opsRepo == "" {
		writePublishJSON(w, http.StatusOK, map[string]string{"error": "No production repository configured"})
		return
	}

	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", req.Name)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		writePublishJSON(w, http.StatusOK, map[string]string{"error": "App not found in workspace"})
		return
	}

	progress.Report(w, 2, "Configuring production remote...")
	var output bytes.Buffer
	branch, err := gitDefaultBranch(workspacePath)
	if err != nil {
		writePublishJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if err := ensureProductionRemoteStreaming(w, workspacePath, opsRepo, &output); err != nil {
		writePublishJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error(), "output": output.String()})
		return
	}
	progress.Report(w, 3, "Pushing to GitHub...")
	if err := runGitCommandStreaming(w, workspacePath, &output, "push", "-f", "production", branch); err != nil {
		log.Printf("Git force push to production failed: %s", err)
		writePublishJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  err.Error(),
			"output": output.String(),
		})
		return
	}

	writePublishJSON(w, http.StatusOK, map[string]string{
		"output": output.String(),
	})
}

// handlePublishRemote handles POST /api/publish/remote
// Deploys to a production OpenServerless environment
func handlePublishRemote(w http.ResponseWriter, r *http.Request) {
	if !requireValidLicense(w) {
		return
	}
	// Decode before upgrading; see handlePublishPush.
	var req struct {
		Name     string `json:"name"`
		ApiHost  string `json:"apihost"`
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	var ok bool
	if w, ok = preparePublishResponseWriter(w, r, publishRemoteProgressTotal); !ok {
		return
	}
	// The production password must never reach the stream, whether it arrives
	// with this request or was already stored in the config below.
	progress.RedactSecrets(w, req.Password)
	progress.Report(w, 1, "Checking license and production configuration...")

	if !apprepo.NamePattern.MatchString(req.Name) {
		writePublishError(w, "Invalid name format", http.StatusBadRequest)
		return
	}

	// Keep the destination settings, workbench env and global ops login together
	// until deploy finishes. Launch and shared-variable login use the same lock.
	unlock := lockRuntimeLifecycle("publish remote " + req.Name)
	defer unlock()
	if r.Context().Err() != nil {
		return
	}

	// The user is stored and later put into the production URL as a hostname
	// label, by the server and by the UI: anything but a valid OpenServerless
	// user name is refused, so no markup or URL syntax can be stored through it.
	if req.User != "" {
		if err := checkOpsUser(req.User); err != nil {
			writePublishError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	var wsCfg *trustantConfig
	if req.ApiHost != "" || req.User != "" || req.Password != "" {
		if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
			prod := cfg.ensureApp(req.Name).ensureProduction()
			if req.ApiHost != "" {
				prod["OPS_APIHOST"] = req.ApiHost
			}
			if req.User != "" {
				prod["OPS_USER"] = req.User
			}
			if req.Password != "" {
				prod["OPS_PASSWORD"] = req.Password
			}
			wsCfg = cfg
			return nil
		}); err != nil {
			writePublishError(w, "Failed to save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
	} else {
		wsCfg, _ = loadWorkspaceConfig()
		if wsCfg == nil {
			wsCfg = &trustantConfig{}
		}
	}

	// Check all required production values are set.
	var prod map[string]string
	if app := wsCfg.Apps[req.Name]; app != nil {
		prod = app.Production
	}
	progress.RedactSecrets(w, prod["OPS_PASSWORD"])
	if prod["OPS_APIHOST"] == "" || prod["OPS_USER"] == "" || prod["OPS_PASSWORD"] == "" {
		writePublishJSON(w, http.StatusOK, map[string]interface{}{"needs_config": true})
		return
	}

	// Every import must resolve on THIS host before anything touches the
	// cluster: .env.dist bindings and development ${{ref}} choices, against the
	// host's production pool. Unlike the development gate a missing value here
	// would deploy an app pointed at nothing. The frontend opens the import
	// popup in production mode for the host; confirming records the choice in
	// apps.<name>.production and retries. A row naming a Producer means that app
	// has to be published to this host first.
	// The MERGED config: the production pool can come from either layer.
	mergedCfg, err := loadTrustantConfig()
	if err != nil {
		mergedCfg = wsCfg
	}
	if pending := pendingProductionImports(mergedCfg, req.Name, prod["OPS_APIHOST"]); len(pending) > 0 {
		names := make([]string, 0, len(pending))
		for _, p := range pending {
			names = append(names, p.Name)
		}
		log.Printf("Publish of %s blocked, unresolved imports on %s: %v", req.Name, prod["OPS_APIHOST"], names)
		writePublishJSON(w, http.StatusOK, map[string]interface{}{
			"needs_config":    true,
			"pending_imports": pending,
			"host":            prod["OPS_APIHOST"],
		})
		return
	}

	// The target apihost must be covered by the license before anything
	// touches the cluster. Local apihosts are always allowed.
	if !requireLicensedHost(w, prod["OPS_APIHOST"]) {
		return
	}

	// Ensure workbench exists
	workbenchPath := filepath.Join(settings.WorkbenchDir, req.Name)
	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", req.Name)

	// Accumulates everything the streamed commands produced, so the terminal
	// payload carries the full output on success as well as on failure.
	var output bytes.Buffer

	progress.Report(w, 2, "Preparing workbench...")
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		// Clone from workspace
		log.Printf("Cloning workbench for %s...", req.Name)
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if err := progress.RunStreamingCommand(w, &output, cloneCmd); err != nil {
			log.Printf("Failed to clone workbench: %s, output: %s", err, output.String())
			writePublishJSON(w, http.StatusInternalServerError, map[string]string{
				"error":  "Failed to clone workbench: " + err.Error(),
				"output": strings.TrimSpace(output.String()),
			})
			return
		}

		// Run npm install if package.json exists
		pkgPath := filepath.Join(workbenchPath, "package.json")
		if _, err := os.Stat(pkgPath); err == nil {
			progress.Report(w, 3, "Installing dependencies...")
			npmCmd := exec.Command("npm", "install")
			npmCmd.Dir = workbenchPath
			if err := progress.RunStreamingCommand(w, &output, npmCmd); err != nil {
				log.Printf("npm install failed: %s, output: %s", err, output.String())
			}
		} else {
			progress.Report(w, 3, "Installing dependencies (skipped, no package.json)...")
		}
	} else {
		progress.Report(w, 3, "Installing dependencies (skipped, workbench present)...")
	}

	// Generate env files (always, to ensure .env.production is current)
	progress.Report(w, 4, "Generating environment files...")
	if err := generateAppEnvFiles(req.Name); err != nil {
		log.Printf("Failed to generate env files: %s", err)
		writePublishJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  "Failed to generate environment files: " + err.Error(),
			"output": strings.TrimSpace(output.String()),
		})
		return
	}

	// The production login replaces the one global ops session. The watcher of
	// the app open in Edit deploys with that session, so it must not run until
	// development is logged in again.
	progress.Report(w, 5, "Connecting to Trustant Serverless...")
	watcher, err := pauseDevelWatcher("publish")
	if err != nil {
		log.Printf("Publish of %s stopped before the production login: %s", req.Name, err)
		writePublishJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  "Nothing was published: " + err.Error(),
			"output": strings.TrimSpace(output.String()),
		})
		return
	}
	publishErr := deployProduction(w, &output, req.Name, workbenchPath, prod["OPS_APIHOST"], prod["OPS_PASSWORD"])
	progress.Report(w, publishRemoteProgressTotal, "Returning to development...")
	watcher.waitReady = true
	warning := watcher.resume()

	// The stream scrubs itself; the plain JSON answer and the log do not, and
	// a refused login may repeat the password.
	text := strings.TrimSpace(maskSecret(output.String(), prod["OPS_PASSWORD"]))
	if publishErr != nil {
		problem := maskSecret(publishErr.Error(), prod["OPS_PASSWORD"])
		log.Printf("Publish of %s failed: %s, output: %s", req.Name, problem, text)
		writePublishJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  withWarning(problem, warning),
			"output": text,
		})
		return
	}
	writePublishJSON(w, http.StatusOK, map[string]string{
		"message": withWarning("Published successfully", warning),
		"output":  text,
	})
}

// deployProduction logs in to the production host of app and deploys its
// workbench there. It leaves the production session open.
func deployProduction(w http.ResponseWriter, output *bytes.Buffer, app, workbenchPath, apihost, password string) error {
	log.Printf("Running ops ide login --mode=production for %s...", app)
	// `ops ide login` exits 0 when the host refuses it: openOpsSession checks.
	before := output.Len()
	if err := openOpsSession(func() error {
		return progress.RunStreamingCommand(w, output, opsIDECommand(workbenchPath, "login", "--mode=production"))
	}); err != nil {
		// Masked first: a reason cut inside the password would show a part of it.
		return productionLoginFailure(maskSecret(output.String()[before:], password), err)
	}

	// The production login just wrote this cluster's service bindings. Resolve
	// THIS app's own .env.shared against them and store the values under this
	// host, so an app that consumes them can be published next. Only this app is
	// resolved: a production login is a real operation against a real cluster,
	// and sweeping every producer would log into clusters the user never asked
	// to touch. Non-fatal — the deploy of this app does not depend on it.
	if _, err := resolveProductionShared(app, apihost); err != nil {
		log.Printf("Warning: failed to resolve production shared values for %s: %s", app, err)
	}

	progress.Report(w, 6, "Deploying application...")
	log.Printf("Running ops ide deploy --mode=production for %s...", app)
	deployCmd := opsIDECommand(workbenchPath, "deploy", "--mode=production")
	before = output.Len()
	if err := progress.RunStreamingCommand(w, output, deployCmd); err != nil {
		return fmt.Errorf("Deploy failed: %w", err)
	}
	if refused := refusedReport(output.String()[before:]); refused != "" {
		return errors.New("The rest of the app is published, but " + refused)
	}
	return nil
}

// opsLoginRefused matches the output of a login that the host answered with a
// refusal of the user: 401 or 403, or the 400 of its login action. Another 400 can
// come from anything in front of the host.
var opsLoginRefused = regexp.MustCompile(`(?s)login failed (?:\(40[13]\)|with status code 40[13]\b|\(400\): .*(?:password mismatch|no user .* found))`)

// productionLoginFailure tells the user why the production login failed with err:
// output is what it printed, with the password masked.
func productionLoginFailure(output string, err error) error {
	reason := loginProblem(output, err)
	if opsLoginRefused.MatchString(output) {
		return fmt.Errorf("Login failed: the production host did not accept the login, check the user and the password: %s", reason)
	}
	return fmt.Errorf("Login failed: the login to the production host could not be completed: %s", reason)
}

// loginProblem is the part of the output of a failed `ops ide login` that says why,
// on one line: from the first "error:" on, or the last line and err. Lines with the
// path of the properties file of the server are left out.
func loginProblem(output string, err error) string {
	const limit = 300 // a proxy can answer with a whole page
	path := wskPropsPath()
	var lines []string
	start := -1
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, ".wskprops") || path != "" && strings.Contains(line, path) {
			continue
		}
		if problem, found := strings.CutPrefix(line, "error:"); found && start < 0 {
			start, line = len(lines), strings.TrimSpace(problem)
		}
		lines = append(lines, line)
	}
	reason := err.Error()
	if start >= 0 {
		reason = strings.Join(lines[start:], " ")
	} else if len(lines) > 0 {
		reason = fmt.Sprintf("%s (%s)", lines[len(lines)-1], err)
	}
	if runes := []rune(reason); len(runes) > limit {
		reason = string(runes[:limit]) + "..."
	}
	return reason
}

// opsUserPattern is an OpenServerless user name: a DNS label (the user is the
// first label of its apps' hostnames), so lowercase letters, digits and '-'.
var opsUserPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func checkOpsUser(user string) error {
	if !opsUserPattern.MatchString(user) {
		return fmt.Errorf("invalid user %q: use lowercase letters, digits and '-'", user)
	}
	return nil
}
