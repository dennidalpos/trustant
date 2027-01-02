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
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
)

const (
	defaultNotebookRepository = "trustable-ai/templates"
	defaultNotebookRef        = "main"
)

func notebookGitHubTokenPath() string {
	return settings.StateDir("secrets", "notebook-github-token")
}

func readNotebookGitHubToken() (string, error) {
	data, err := os.ReadFile(notebookGitHubTokenPath())
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to read notebook GitHub token: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

func validateNotebookGitHubTokenUpdate(token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", nil
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return "", fmt.Errorf("notebook GitHub token cannot contain whitespace")
	}
	return token, nil
}

func updateNotebookGitHubToken(token string, clear bool) error {
	path := notebookGitHubTokenPath()
	if clear {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to clear notebook GitHub token: %w", err)
		}
		return nil
	}
	token, err := validateNotebookGitHubTokenUpdate(token)
	if err != nil {
		return err
	}
	if token == "" {
		return nil
	}
	secretDir := filepath.Dir(path)
	if err := os.MkdirAll(secretDir, 0700); err != nil {
		return fmt.Errorf("failed to create notebook secret directory: %w", err)
	}
	if err := os.Chmod(secretDir, 0700); err != nil {
		return fmt.Errorf("failed to protect notebook secret directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		return fmt.Errorf("failed to save notebook GitHub token: %w", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		return fmt.Errorf("failed to protect notebook GitHub token: %w", err)
	}
	return nil
}

func isNotebookRepositorySegment(value string) bool {
	if value == "" || len(value) > 100 {
		return false
	}
	for index, char := range value {
		alphaNumeric := char >= 'a' && char <= 'z' ||
			char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9'
		if index == 0 || index == len(value)-1 {
			if !alphaNumeric {
				return false
			}
			continue
		}
		if !alphaNumeric && char != '.' && char != '_' && char != '-' {
			return false
		}
	}
	return true
}

func normalizeNotebookRepository(value string) (string, error) {
	value = strings.TrimSpace(value)
	lower := strings.ToLower(value)
	for _, prefix := range []string{"https://github.com/", "http://github.com/"} {
		if strings.HasPrefix(lower, prefix) {
			value = value[len(prefix):]
			break
		}
	}
	if strings.Contains(value, "://") {
		return "", fmt.Errorf("notebook source must use github.com")
	}
	value = strings.Trim(strings.TrimSuffix(value, ".git"), "/")
	parts := strings.Split(value, "/")
	if len(parts) != 2 ||
		!isNotebookRepositorySegment(parts[0]) ||
		!isNotebookRepositorySegment(parts[1]) {
		return "", fmt.Errorf("notebook source must be owner/repository or a GitHub repository URL")
	}
	return parts[0] + "/" + parts[1], nil
}

func normalizeNotebookRef(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = defaultNotebookRef
	}
	if len(value) > 200 ||
		strings.HasPrefix(value, "/") ||
		strings.HasSuffix(value, "/") ||
		strings.Contains(value, "..") ||
		strings.Contains(value, "\\") {
		return "", fmt.Errorf("invalid notebook branch/ref")
	}
	hasAlphaNumeric := false
	for _, char := range value {
		alphaNumeric := char >= 'a' && char <= 'z' ||
			char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9'
		if alphaNumeric {
			hasAlphaNumeric = true
			continue
		}
		if char != '.' && char != '_' && char != '/' && char != '-' {
			return "", fmt.Errorf("invalid notebook branch/ref")
		}
	}
	if !hasAlphaNumeric {
		return "", fmt.Errorf("invalid notebook branch/ref")
	}
	return value, nil
}

func normalizeNotebookConfig(cfg *trustantConfig) error {
	if cfg.Notebook == nil {
		cfg.Notebook = &NotebookConfig{
			Repository: defaultNotebookRepository,
			Ref:        defaultNotebookRef,
		}
	}
	repository, err := normalizeNotebookRepository(cfg.Notebook.Repository)
	if err != nil {
		return err
	}
	ref, err := normalizeNotebookRef(cfg.Notebook.Ref)
	if err != nil {
		return err
	}
	cfg.Notebook.Repository = repository
	cfg.Notebook.Ref = ref
	return nil
}

// notebookRuntimeEnvironment resolves the notebook source for a launched app.
// An app created from a starter carries that starter's templates repository in
// apps.<name>.templates, which takes precedence over the global
// notebook.repository. Pass an empty app name for the global value.
func notebookRuntimeEnvironment(app string) ([]string, error) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		return nil, err
	}
	if err := normalizeNotebookConfig(cfg); err != nil {
		return nil, err
	}
	repository := cfg.Notebook.Repository
	if app != "" && cfg.Apps != nil {
		if appCfg := cfg.Apps[app]; appCfg != nil && strings.TrimSpace(appCfg.Templates) != "" {
			// Already normalized when stored; ignore a value that somehow is not.
			if normalized, err := normalizeNotebookRepository(appCfg.Templates); err == nil {
				repository = normalized
			} else {
				log.Printf("Warning: app %s has an invalid templates repository %q, using the global default", app, appCfg.Templates)
			}
		}
	}
	token, err := readNotebookGitHubToken()
	if err != nil {
		return nil, err
	}
	return []string{
		"NOTEBOOK_GITHUB_REPOSITORY=" + repository,
		"NOTEBOOK_GITHUB_REF=" + cfg.Notebook.Ref,
		"NOTEBOOK_GITHUB_TOKEN=" + token,
	}, nil
}

func configurationPayload(cfg *trustantConfig) (map[string]interface{}, error) {
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return nil, err
	}
	notebook, _ := payload["notebook"].(map[string]interface{})
	if notebook == nil {
		notebook = map[string]interface{}{}
	}
	token, err := readNotebookGitHubToken()
	if err != nil {
		return nil, err
	}
	notebook["has_token"] = token != ""
	payload["notebook"] = notebook
	// The browser never needs these: other endpoints own them and a POST
	// keeps the stored values.
	for _, key := range browserHiddenConfigKeys {
		delete(payload, key)
	}
	if isSecretAPIKey(cfg.APIKey) {
		payload["api_key"] = maskedAPIKey
	}
	return payload, nil
}

// maskedAPIKey stands for the stored api_key in browser traffic. Posted back
// unchanged, it means "keep the stored key".
const maskedAPIKey = "********"

// browserHiddenConfigKeys are the trustant.json keys carrying secrets that
// GET /api/configuration leaves out.
var browserHiddenConfigKeys = []string{"apps", "predefined_env", "shared_production", "license", "provisioning_token"}

// isSecretAPIKey excludes the empty key and the "dummy" placeholder of Ollama
// and of keyless endpoints, which the UI shows and compares.
func isSecretAPIKey(key string) bool {
	return key != "" && key != "dummy"
}

// storedAPIKey resolves a masked key sent back by the browser. It is only
// released for the endpoint it was saved with: otherwise anyone reaching the
// API could have it sent to a URL of their choice.
func storedAPIKey(baseURL string) (string, error) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		return "", err
	}
	trim := func(value string) string { return strings.TrimRight(strings.TrimSpace(value), "/") }
	if trim(baseURL) != trim(cfg.BaseURL) {
		return "", errors.New("enter the API key again: the stored one belongs to another base_url")
	}
	return cfg.APIKey, nil
}

// handleConfigure handles GET /api/configure - pulls models and materializes Pi's global config, streaming progress.
func handleConfigure(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	// Set up streaming response
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	sendMsg := func(msg string) {
		fmt.Fprintf(w, "%s\n", msg)
		flusher.Flush()
	}

	// Load trustant.json config first so we can branch on provider.
	cfg, err := loadTrustantConfig()
	if err != nil {
		sendMsg("ERROR: " + err.Error())
		return
	}

	// Provider must already be chosen (handled by the splash flow). Do not
	// prompt for provider here; just refuse to configure if it's missing.
	if cfg.Provider == "" {
		sendMsg("ERROR: provider not set; choose a provider on the splash page first")
		return
	}

	// Configure git user (provider-independent). Run from $HOME so git does not
	// discover the process CWD's .git — in a submodule checkout that .git points
	// at a parent gitdir that may be absent, making even `git config --global`
	// fail with exit 128.
	if cfg.Git != nil {
		gitConfigGlobal := func(key, val string) error {
			// "--" keeps a value that starts with a dash from being read as an option.
			c := exec.Command("git", "config", "--global", "--", key, val)
			if home, err := os.UserHomeDir(); err == nil {
				c.Dir = home
			}
			return c.Run()
		}
		if cfg.Git.User != "" {
			if err := gitConfigGlobal("user.name", cfg.Git.User); err != nil {
				sendMsg("ERROR: failed to set git user.name: " + err.Error())
			} else {
				sendMsg("OK: git user.name set to " + cfg.Git.User)
			}
		}
		if cfg.Git.Email != "" {
			if err := gitConfigGlobal("user.email", cfg.Git.Email); err != nil {
				sendMsg("ERROR: failed to set git user.email: " + err.Error())
			} else {
				sendMsg("OK: git user.email set to " + cfg.Git.Email)
			}
		}
	}

	if cfg.Provider == "trustant" || cfg.Provider == "private" {
		if cfg.Provider == "private" {
			// A user-supplied OpenAI-compatible endpoint must not go through
			// the Ollama connectivity check and model-pull loop.
			sendMsg("OK: Skipping Ollama setup (Private AI)")
		} else {
			sendMsg("OK: Skipping Ollama setup (Sovereign AI)")
		}
	} else {
		ollamaRoot, isOwnHost := resolveOllamaRoot(cfg)

		// Step 1: Check connectivity with retries by hitting the OpenAI-
		// compatible /v1/models endpoint. This matches the Test button and
		// works against any OpenAI-compatible server (Ollama, vLLM, etc.).
		probe := strings.TrimRight(ollamaRoot, "/") + "/v1/models"
		sendMsg("Checking Ollama connection at " + probe + "...")
		ollamaOK := false
		maxAttempts := 12 // 2 minutes at 10-second intervals
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			client := &http.Client{Timeout: timeouts.Scaled(15 * time.Second)}
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, probe, nil)
			if err != nil {
				sendMsg("ERROR: " + err.Error())
				return
			}
			resp, err := client.Do(req)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					sendMsg("OK: Ollama is running")
					ollamaOK = true
					break
				}
			}
			if attempt < maxAttempts {
				sendMsg(fmt.Sprintf("Attempt %d/%d: Cannot reach Ollama at %s - retrying in 10 seconds...", attempt, maxAttempts, probe))
				select {
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Second):
				}
			} else {
				sendMsg(fmt.Sprintf("ERROR: Cannot connect to Ollama at %s after 2 minutes. Please check that Ollama is running and try again.", probe))
			}
		}
		if !ollamaOK {
			return
		}

		// Step 2: Pull each model — only for internal Ollama. When the user
		// points at their own host, the models were discovered there via
		// /api/tags and are already present; pulling them again would be
		// redundant and slow.
		if isOwnHost {
			sendMsg("OK: Skipping model pull (using your own Ollama host — models are already installed there)")
		} else {
			// Pull only what is missing. The models are already present after
			// the first configuration, and this loop reruns on every provider
			// re-selection, every retry after a sign-in, and every catalog
			// version bump, on a path the user watches.
			// A /api/tags failure fails open (pull everything) so an
			// unexpected endpoint keeps the previous behaviour.
			installed, tagsErr := installedOllamaModels(ollamaRoot)
			if tagsErr != nil {
				sendMsg("OK: Could not list installed models (" + tagsErr.Error() + ") — pulling all")
			}
			for modelName := range cfg.Models {
				if installed[modelName] || installed[normalizeOllamaModelName(modelName)] {
					sendMsg("OK: " + modelName + " already installed")
					log.Printf("  - ✓ %s already installed", modelName)
					continue
				}
				sendMsg("Pulling model " + modelName)
				log.Printf("  - Pulling %s...", modelName)

				if err := pullOllamaModel(r.Context(), ollamaRoot, modelName); err != nil {
					log.Printf("  - %s not pulled: %s", modelName, err)
					// Keep the marker that opens the Ollama Cloud sign-in.
					if isOllamaSigninRequired(err.Error()) {
						sendMsg(configureAuthRequiredPrefix + err.Error())
					} else {
						sendMsg("ERROR: Failed to pull " + modelName + ": " + err.Error())
					}
					return
				}
				sendMsg("OK: " + modelName + " pulled")
				log.Printf("  - ✓ %s pulled", modelName)
			}
		}
	}

	// Provider-choice setup also enters through this streamed endpoint. Probe
	// after any Ollama pull, then write the same Pi-native files as POST
	// /api/configuration. This prevents a failed provider choice from replacing
	// a previously working global Pi configuration. Authentication failures use
	// a distinct stream marker: treating them as generic ERROR lines prevents
	// the browser from opening the managed Ollama Cloud sign-in flow.
	if piDefaultModel(cfg) != "" {
		testedKey := piSelectionKey(cfg)
		test := runTestModel(cfg)
		if !test.OK {
			sendMsg(configurePiTestFailureLine(test))
			return
		}
		if err := writeProbedPiConfig(testedKey); err != nil {
			sendMsg("ERROR: Failed to write Pi configuration: " + err.Error())
			return
		}
		sendMsg("OK: Pi global configuration written")
	} else {
		sendMsg("OK: Models ready; choose the Pi model in Configure")
	}

	sendMsg("DONE")
}

const configureAuthRequiredPrefix = "AUTH_REQUIRED: "

// configurePiTestFailureLine preserves the structured authentication outcome
// across /api/configure's text stream. The splash page can then pause, complete
// `ollama signin`, and rerun this same gate so Pi config is written only after
// the selected cloud model is genuinely usable.
func configurePiTestFailureLine(test testModelResult) string {
	msg := test.Error
	if msg == "" {
		msg = test.Warning
	}
	if msg == "" {
		msg = "connection test failed"
	}
	if test.AuthRequired {
		return configureAuthRequiredPrefix + msg
	}
	return "ERROR: Pi model test failed: " + msg
}

// handleConfiguration handles GET and POST /api/configuration
func handleConfiguration(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleGetConfiguration(w, r)
	case http.MethodPost:
		handlePostConfiguration(w, r)
	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

// handleGetConfiguration returns the merged configuration (base + workspace overrides)
func handleGetConfiguration(w http.ResponseWriter, _ *http.Request) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		http.Error(w, "Failed to read configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := normalizeNotebookConfig(cfg); err != nil {
		http.Error(w, "Invalid notebook configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	mergeLocalOllamaModels(cfg)
	payload, err := configurationPayload(cfg)
	if err != nil {
		http.Error(w, "Failed to prepare configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(payload)
}

// handlePostConfiguration saves the provided configuration to workspace trustant.json
func handlePostConfiguration(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var cfg trustantConfig
	if err := json.Unmarshal(body, &cfg); err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	var notebookInput struct {
		Notebook struct {
			GitHubToken string `json:"github_token"`
			ClearToken  bool   `json:"clear_token"`
		} `json:"notebook"`
	}
	if err := json.Unmarshal(body, &notebookInput); err != nil {
		http.Error(w, "Invalid notebook configuration: "+err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := validateNotebookGitHubTokenUpdate(notebookInput.Notebook.GitHubToken); err != nil {
		http.Error(w, "Invalid notebook configuration: "+err.Error(), http.StatusBadRequest)
		return
	}

	if cfg.APIKey == maskedAPIKey {
		key, err := storedAPIKey(cfg.BaseURL)
		if err != nil {
			http.Error(w, "Invalid configuration: "+err.Error(), http.StatusBadRequest)
			return
		}
		cfg.APIKey = key
	}

	var validationError string
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		// These fields belong to the application, runtime, shared-variable
		// and license handlers. The configuration form may echo stale values.
		cfg.Apps = wsCfg.Apps
		cfg.Current = wsCfg.Current
		cfg.MCP = wsCfg.MCP
		cfg.PredefinedEnv = wsCfg.PredefinedEnv
		cfg.SharedProduction = wsCfg.SharedProduction
		cfg.OllamaInstances = wsCfg.OllamaInstances
		cfg.OllamaActive = wsCfg.OllamaActive
		cfg.License = wsCfg.License
		cfg.LicenseHost = wsCfg.LicenseHost
		cfg.LicenseEmail = wsCfg.LicenseEmail
		cfg.ProvisioningToken = wsCfg.ProvisioningToken
		cfg.RegisterURL = ""
		if cfg.Git == nil {
			cfg.Git = wsCfg.Git
		}
		if cfg.Notebook == nil {
			cfg.Notebook = wsCfg.Notebook
		}
		if err := normalizeNotebookConfig(&cfg); err != nil {
			validationError = "Invalid notebook configuration: " + err.Error()
			return err
		}
		// A catalog re-seed posts only status.ollama: keep the models installed
		// on the built-in Ollama so they are not dropped.
		mergeLocalOllamaModels(&cfg)
		if err := validatePiModelSelection(&cfg); err != nil {
			validationError = "Invalid model selection: " + err.Error()
			return err
		}
		*wsCfg = cfg
		return nil
	}); err != nil {
		if validationError != "" {
			http.Error(w, validationError, http.StatusBadRequest)
			return
		}
		http.Error(w, "Failed to save configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := updateNotebookGitHubToken(
		notebookInput.Notebook.GitHubToken,
		notebookInput.Notebook.ClearToken,
	); err != nil {
		http.Error(w, "Failed to save notebook credentials: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Regenerate per-app .env files.
	regenerateAllAppEnvFiles()

	// Project assets are generated per app at launch. Reload the merged config
	// for the connectivity probe and Pi's global native configuration.
	merged, mergedErr := loadTrustantConfig()
	if mergedErr != nil {
		http.Error(w, "Failed to reload merged configuration: "+mergedErr.Error(), http.StatusInternalServerError)
		return
	}

	// Connectivity probe. Failures are reported as testmodel.ok=false (HTTP 200)
	// and do not overwrite a previously working Pi configuration.
	testedKey := piSelectionKey(merged)
	test := runTestModel(merged)
	if test.OK {
		if err := writeProbedPiConfig(testedKey); errors.Is(err, errPiConfigSuperseded) {
			test = testModelResult{Error: err.Error()}
		} else if err != nil {
			http.Error(w, "Failed to write Pi configuration: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	result := map[string]interface{}{"ok": test.OK}
	if !test.OK {
		msg := test.Error
		if msg == "" {
			msg = test.Warning
		}
		if msg == "" {
			msg = "connection test failed"
		}
		result["error"] = msg
		if test.AuthRequired {
			result["auth_required"] = true
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":    "saved",
		"testmodel": result,
	})
}

// handleAppConfig handles GET and POST /api/appconfig/<name>
func handleAppConfig(w http.ResponseWriter, r *http.Request) {

	name := strings.TrimPrefix(r.URL.Path, "/api/appconfig/")
	name = strings.TrimPrefix(name, "/api/appconfig")
	if name == "" || !apprepo.NamePattern.MatchString(name) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}

	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", name)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		// Logged because this branch returns before anything else runs: a save
		// that 404s here is otherwise invisible in the server log, which is what
		// made a failed app creation look like a broken config editor.
		log.Printf("appconfig %s: app not found at %s", name, workspacePath)
		http.Error(w, "App not found", http.StatusNotFound)
		return
	}

	switch r.Method {
	case http.MethodGet:
		handleGetAppConfig(w, r, name, workspacePath)
	case http.MethodPost:
		handlePostAppConfig(w, r, name, workspacePath)
	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func handleGetAppConfig(w http.ResponseWriter, _ *http.Request, name, _ string) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		http.Error(w, "Failed to load config: "+err.Error(), http.StatusInternalServerError)
		return
	}

	appCfg := cfg.Apps[name]
	if appCfg == nil {
		appCfg = &AppConfig{
			Development: make(map[string]string),
			Production:  make(map[string]string),
		}
	}
	if appCfg.Development == nil {
		appCfg.Development = make(map[string]string)
	}
	if appCfg.Production == nil {
		appCfg.Production = make(map[string]string)
	}

	fixedKeys := []string{"OPS_APIHOST", "OPS_USER", "OPS_PASSWORD", "OPS_REPO", "OPS_SKILLS"}
	var vars []EnvVar

	// Fixed rows (readonly)
	vars = append(vars, EnvVar{Name: "OPS_USER", DevValue: name, ProdValue: appCfg.Production["OPS_USER"], Readonly: true})
	vars = append(vars, EnvVar{Name: "OPS_PASSWORD", DevValue: appCfg.Password, ProdValue: appCfg.Production["OPS_PASSWORD"], Readonly: true})
	vars = append(vars, EnvVar{Name: "OPS_APIHOST", DevValue: developmentAPIHost(), ProdValue: appCfg.Production["OPS_APIHOST"], Readonly: true})
	vars = append(vars, EnvVar{Name: "OPS_REPO", DevValue: apprepo.GetAppRepo(name), ProdValue: appCfg.Production["OPS_REPO"], Readonly: true})
	vars = append(vars, EnvVar{Name: "OPS_SKILLS", DevValue: settings.OpsSkills, ProdValue: appCfg.Production["OPS_SKILLS"], Readonly: true})

	// Custom vars (per-app development/production only: there is no global env
	// section, and predefined_env only resolves declared imports, it adds no rows)
	seen := make(map[string]bool)
	for _, k := range fixedKeys {
		seen[k] = true
	}

	for k := range appCfg.Development {
		if !seen[k] && !isServiceRuntimeEnvKey(k) {
			vars = append(vars, EnvVar{
				Name:      k,
				DevValue:  appCfg.Development[k],
				ProdValue: appCfg.Production[k],
			})
			seen[k] = true
		}
	}
	for k := range appCfg.Production {
		if !seen[k] && !isServiceRuntimeEnvKey(k) {
			vars = append(vars, EnvVar{
				Name:      k,
				DevValue:  appCfg.Development[k],
				ProdValue: appCfg.Production[k],
			})
			seen[k] = true
		}
	}

	// Imported variables. A row already present is annotated in place rather
	// than duplicated: the user resolved it once, and the editor must offer the
	// pull-down to re-point it, not a second row for the same name.
	for _, b := range readAppEnvDistBindings(name) {
		if isEnvDistFixedKey(b.Name) || isServiceRuntimeEnvKey(b.Name) {
			continue
		}
		res := resolveOneImport(b, appCfg.Development, cfg.PredefinedEnv)
		var defaultValue *string
		if b.HasDefault { // the app's own variable, not an import
			defaultValue = &b.Default
		}
		if seen[b.Name] {
			for i := range vars {
				if vars[i].Name == b.Name {
					vars[i].Imported = !b.HasDefault
					vars[i].DefaultValue = defaultValue
					vars[i].Source = res.Source
					vars[i].Matches = res.Matches
					// The stored value may be a ${{NAME}} reference, which is
					// storage, not something to show: the editor renders the
					// value the app will actually get.
					if res.Source != "" {
						vars[i].DevValue = res.Value
					}
					break
				}
			}
			continue
		}
		vars = append(vars, EnvVar{
			Name:         b.Name,
			DevValue:     res.Value,
			ProdValue:    appCfg.Production[b.Name],
			DefaultValue: defaultValue,
			Imported:     !b.HasDefault,
			Source:       res.Source,
			Matches:      res.Matches,
		})
		seen[b.Name] = true
	}

	// The production column of an import gets its own pull-down, fed by the
	// production host's pool. Without a production apihost there is no pool.
	prodHost := strings.TrimSpace(appCfg.Production["OPS_APIHOST"])
	if sharedHostKey(prodHost) != "" {
		for _, res := range resolveProductionImportsFrom(cfg, name, prodHost) {
			for i := range vars {
				if vars[i].Name != res.Name {
					continue
				}
				vars[i].ProdSource = res.Source
				vars[i].ProdMatches = res.Matches
				if res.Source != "" && vars[i].ProdMatches == nil {
					vars[i].ProdMatches = []string{res.Source}
				}
				// Show what production will get, never the ${{…}} storage.
				if res.Source != "" {
					vars[i].ProdValue = res.Value
				}
				break
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(AppEnvConfig{
		Vars:             vars,
		LocalEnv:         nil,
		ProdHost:         prodHost,
		DefaultsEditable: envDefaultsEditable(name),
	})
}

func handlePostAppConfig(w http.ResponseWriter, r *http.Request, name, _ string) {
	var req struct {
		Vars []EnvVar `json:"vars"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// A value without a name cannot be stored, and dropping it would lose what
	// the user typed.
	for i, v := range req.Vars {
		typed := v.DevValue + v.ProdValue
		if v.DefaultValue != nil {
			typed += *v.DefaultValue
		}
		if strings.TrimSpace(v.Name) == "" && strings.TrimSpace(typed) != "" {
			httpjson.WriteError(w, http.StatusBadRequest, namelessVariableError(i))
			return
		}
	}

	// Imports are declared in .env.dist, not here: an import row arrives with the
	// value the pool gave it, and an unresolved one legitimately has none.
	bindings := readAppEnvDistBindings(name)
	importNames := make(map[string]bool)
	for _, b := range bindings {
		importNames[b.Name] = !b.HasDefault
	}
	oldDefaults := envDefaults(bindings)
	defaultChanges, err := envDefaultChanges(req.Vars, oldDefaults, importNames)
	if err != nil {
		httpjson.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	base, baseErr := loadBaseConfig()
	var productionCleared, developmentChanged bool
	var validationError string
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		// An imported row arrives carrying the value its pool entry resolved to, not
		// the ${{X}} reference that is stored. Writing that copy back would cut the
		// link to the producer, so a value equal to its resolution keeps whatever
		// was stored before (the reference, or nothing for a followed dev choice).
		devResolved, prodResolved := map[string]string{}, map[string]string{}
		var oldDev, oldProd map[string]string
		if app := wsCfg.Apps[name]; app != nil {
			oldDev, oldProd = app.Development, app.Production
		}
		if baseErr == nil {
			cfg := mergeConfigs(base, wsCfg)
			dev := map[string]string{}
			if a := cfg.Apps[name]; a != nil && a.Development != nil {
				dev = a.Development
			}
			for _, b := range bindings {
				// A suggested candidate is displayed too, and saving the table
				// does not confirm it.
				if res := resolveOneImport(b, dev, cfg.PredefinedEnv); res.Source != "" || res.Suggested != "" {
					devResolved[b.Name] = res.Value
				}
			}
			if a := cfg.Apps[name]; a != nil {
				if host := a.Production["OPS_APIHOST"]; sharedHostKey(host) != "" {
					for _, res := range resolveProductionImportsFrom(cfg, name, host) {
						if res.Source != "" {
							prodResolved[res.Name] = res.Value
						}
					}
				}
			}
		}

		unedited := func(loaded *string, value string) bool { return loaded != nil && *loaded == value }
		isRef := func(value string) bool { _, ok := importRefTarget(value); return ok }

		devVars := make(map[string]string)
		prodVars := make(map[string]string)
		for _, v := range req.Vars {
			imported := importNames[v.Name] || isRef(oldDev[v.Name])
			if r, ok := devResolved[v.Name]; ok && v.DevValue == r || imported && unedited(v.DevLoaded, v.DevValue) {
				v.DevValue = oldDev[v.Name]
			}
			if r, ok := prodResolved[v.Name]; ok && v.ProdValue == r ||
				(imported || isRef(oldProd[v.Name])) && unedited(v.ProdLoaded, v.ProdValue) {
				v.ProdValue = oldProd[v.Name]
			}
			if strings.TrimSpace(v.Name) == "" { // no value either: an empty row
				continue
			}
			if isServiceRuntimeEnvKey(v.Name) {
				continue
			}
			// The server computes the development value of the fixed keys; the
			// editor only echoes it. Their production value is the user's.
			if isEnvDistFixedKey(v.Name) {
				v.DevValue = ""
				if strings.TrimSpace(v.ProdValue) == "" {
					continue
				}
				// The production user becomes a hostname label in the UI and
				// in the deploy: only a valid user name may be stored. A value
				// saved before this check is left alone until it is edited.
				if v.Name == "OPS_USER" && v.ProdValue != oldProd[v.Name] {
					if err := checkOpsUser(v.ProdValue); err != nil {
						validationError = err.Error()
						return err
					}
				}
			}
			if err := envsafe.CheckEnvName(v.Name); err != nil {
				validationError = err.Error()
				return err
			}
			for _, value := range []string{v.DevValue, v.ProdValue} {
				if err := envsafe.CheckEnvField("value of "+v.Name, value); err != nil {
					validationError = err.Error()
					return err
				}
			}
			// A variable with a default is never without a development value.
			value, hasDefault := oldDefaults[v.Name]
			if change, ok := defaultChanges[v.Name]; ok {
				if hasDefault = change != nil; hasDefault {
					value = *change
				}
			}
			if hasDefault && strings.TrimSpace(v.DevValue) == "" {
				if v.DevValue = value; value == "" && strings.TrimSpace(v.ProdValue) == "" {
					continue // optional, and left empty
				}
			}
			// The env editor holds only variables that have a value. A blank one is
			// not an under-specified variable to be carried along: it belongs in
			// .env.dist, edited in the Import tab, where the pool can fill it. The two
			// files are disjoint and this is the half that enforces it
			// (spec/19-import.md).
			if strings.TrimSpace(v.DevValue) == "" && strings.TrimSpace(v.ProdValue) == "" {
				if importNames[v.Name] {
					continue
				}
				validationError = fmt.Sprintf("%q has no value. Give it one, or declare it in the Import tab to take its value from a shared variable.", v.Name)
				return errors.New(validationError)
			}
			if v.DevValue != "" {
				devVars[v.Name] = v.DevValue
			}
			if v.ProdValue != "" {
				prodVars[v.Name] = v.ProdValue
			}
		}

		// Every row is good: only now something is written.
		if err := setEnvDistDefaults(name, defaultChanges); err != nil {
			validationError = err.Error()
			return err
		}
		app := wsCfg.ensureApp(name)
		productionCleared = len(app.Production) > 0 && len(prodVars) == 0
		developmentChanged = !maps.Equal(app.Development, devVars)
		app.Development = devVars
		app.Production = prodVars
		return nil
	}); err != nil {
		if validationError != "" {
			httpjson.WriteError(w, http.StatusBadRequest, validationError)
			return
		}
		http.Error(w, "Failed to save: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// With no production value left generateAppEnvFiles writes no
	// .env.production, which would leave the previous credentials on disk. Only
	// here: an app that never had values may carry a file of its own.
	if productionCleared {
		if err := os.Remove(filepath.Join(settings.WorkbenchDir, name, ".env.production")); err != nil && !os.IsNotExist(err) {
			log.Printf("Warning: failed to remove .env.production for %s: %s", name, err)
		}
	}

	// Regenerate .env files from config
	if err := generateAppEnvFiles(name); err != nil {
		log.Printf("Warning: failed to regenerate .env for %s: %s", name, err)
	}

	result := map[string]string{"status": "saved"}
	// The watcher deploys with the development values only.
	if developmentChanged {
		if warning := redeployWithNewVariables(name); warning != "" {
			result["warning"] = warning
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
