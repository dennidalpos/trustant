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
	"runtime"
	"strings"
	"sync"
	"time"
)

// piConfig holds the single coding model selected for Pi. Pi has no secondary
// "small model" role, so keeping a second field would create configuration that
// the runtime cannot consume.
type piConfig struct {
	Default string `json:"default"`
}

// ModelLimits is the per-model hint block from /api/v2/status and what we
// persist in trustant.json under the active provider's `models` map.
// All three fields are optional (omitempty); zero values are dropped.
type ModelLimits struct {
	MaxToken         int                `json:"maxToken,omitempty"`
	MaxInput         int                `json:"maxInput,omitempty"`
	MaxOutput        int                `json:"maxOutput,omitempty"`
	Reasoning        *bool              `json:"reasoning,omitempty"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap,omitempty"`
	Enabled          *bool              `json:"enabled,omitempty"`
	Recommended      bool               `json:"recommended,omitempty"`
	Roles            []string           `json:"roles,omitempty"`
	Reason           string             `json:"reason,omitempty"`
	// AllowSmall is the user's explicit "use anyway" for a model below the
	// recommended 20B minimum. It lifts only that size rule: embedding, vision,
	// audio and catalog-disabled models stay blocked because they cannot work.
	AllowSmall bool `json:"allowSmall,omitempty"`
	// LimitsSource records where maxToken/maxOutput came from ("provider" or
	// "user"), so a model refresh can replace a provider value without
	// overwriting one the user typed. Absent means the default applies. Pi
	// never reads it.
	LimitsSource map[string]string `json:"limitsSource,omitempty"`
}

// AppConfig holds per-app configuration within trustant.json
type AppConfig struct {
	Password string `json:"password"`
	// RAGEnabled makes uploads to this app enter its private document store and
	// Milvus BM25 collection. It is app-specific; see spec/3-app.md.
	RAGEnabled bool `json:"rag_enabled,omitempty"`
	// RAGCollectionMayExist is internal cleanup state set before the first
	// Milvus write, so app deletion can remove a collection even if local files
	// were moved or lost after indexing.
	RAGCollectionMayExist bool `json:"rag_collection_may_exist,omitempty"`
	// Templates is the notebook/templates repository inherited from the
	// application starter this app was created from. It overrides the global
	// notebook.repository for this app only; empty means "use the global one".
	// See spec/15-starters.md.
	Templates string `json:"templates,omitempty"`
	// Source records how the app was created; "lovable" for a converted
	// Lovable project (spec/21-lovable.md). Empty for every other source.
	Source string `json:"source,omitempty"`
	// Bootstrap names a template.md the next launch auto-runs once in TruACP;
	// launch clears it after starting TruACP (spec/4-launch.md).
	Bootstrap string `json:"bootstrap,omitempty"`
	// OpenServerlessUser records whether Trustant created the OpenServerless user
	// of the app (userCreated) or found it already there (userAdopted). Deleting
	// the app removes only a user it created. Empty for apps created before it
	// was recorded: deletion then asks. See spec/2-repo.md.
	OpenServerlessUser string            `json:"openserverless_user,omitempty"`
	Development        map[string]string `json:"development"`
	Production         map[string]string `json:"production"`
}

// GitConfig holds git user configuration
type GitConfig struct {
	User  string `json:"user"`
	Email string `json:"email"`
}

// NotebookConfig contains the non-secret GitHub source selected in Configure.
// The write token is stored separately under WorkspaceDir and never serialized
// into trustant.json or returned to the browser.
type NotebookConfig struct {
	Repository string `json:"repository,omitempty"`
	Ref        string `json:"ref,omitempty"`
}

// trustantConfig represents the structure of trustant.json
type trustantConfig struct {
	Provider string `json:"provider,omitempty"`
	// OllamaInstances are named Ollama servers the user can point the "ollama"
	// provider at; OllamaActive is the id of the one in use ("" = the default
	// Ollama of this machine, OLLAMA_ENDPOINT). Workspace-only, like Provider.
	// Their API keys live in stateDir/secrets, never here. See ollama_instances.go.
	OllamaInstances []ollamaInstance `json:"ollama_instances,omitempty"`
	OllamaActive    string           `json:"ollama_active,omitempty"`
	// BaseURL and APIKey are the top-level provider credentials.
	// Ollama: BaseURL="http://localhost:11434/v1", APIKey="dummy".
	// Trustant: posted by the ai-proxy registration iframe.
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key,omitempty"`
	// License is the signed "lic_<payload>.<sig>" token gating git push and
	// production publishing. Workspace-only, like Provider and Apps: the base
	// trustant.json never carries it. See spec/14-license.md.
	License string `json:"license,omitempty"`
	// LicenseHost, LicenseEmail and ProvisioningToken drive "Create App on
	// <host>" in the publish modal. Host and email are filled from the license
	// when one is saved and stay editable on Configure; the token is a secret
	// and never returned to the browser. See spec/6-publish.md.
	LicenseHost       string `json:"license_host,omitempty"`
	LicenseEmail      string `json:"license_email,omitempty"`
	ProvisioningToken string `json:"provisioning_token,omitempty"`
	// ModelVersions is keyed by provider name ("ollama", "trustant", ...) and
	// stores the last per-provider `modelsVersion` value seen from /api/v2/status.
	// On every splash boot and every applist load the frontend compares the
	// live value against this map; only a version mismatch routes the user
	// through configure.html?reselect=1. A different Pi default is a valid user
	// choice and must not be treated as catalog drift.
	ModelVersions map[string]int          `json:"model_versions,omitempty"`
	Models        map[string]*ModelLimits `json:"models,omitempty"`
	Pi            *piConfig               `json:"pi,omitempty"`
	Git           *GitConfig              `json:"git,omitempty"`
	Notebook      *NotebookConfig         `json:"notebook,omitempty"`
	Apps          map[string]*AppConfig   `json:"apps,omitempty"`
	Current       string                  `json:"current,omitempty"`
	// PredefinedEnv is a palette of name/value pairs the user maintains on the
	// Configure page. It is NEVER applied to an application on its own: the only
	// path into an app is the "Use predefined values" button in the
	// missing-variables editor, followed by an explicit save. Nothing here is an
	// input to generateAppEnvFiles or pendingImports — a predefined value that
	// silently satisfied a required key would reach the app without the user ever
	// seeing it. See spec/2a-config.md.
	// PredefinedEnv is the workspace-wide pool the Configure page calls "Shared
	// Variables". It holds two kinds of entry: values the user typed by hand,
	// and values resolved from apps' .env.shared declarations (see shared.go).
	//
	// It is applied to an application ONLY for a variable the app already
	// declares and left empty — never as a source of new variables. An app that
	// does not name a pool variable never sees it. See spec/2a-config.md.
	PredefinedEnv map[string]string `json:"predefined_env,omitempty"`

	// SharedProduction is the production pool: apihost → producing app →
	// secrets. Service credentials on api.nuvolaris.io have nothing to do with
	// those on openserverless.dev — same variable name, different cluster,
	// different secret — so values are kept per host. Ownership is the app key,
	// not a name prefix, so an app's exports are found (and pruned) exactly.
	// Host keys are normalized by sharedHostKey. Written only by a publish
	// (resolveProductionShared). See spec/18-shared.md.
	SharedProduction map[string]map[string]map[string]string `json:"shared_production,omitempty"`

	// RegisterURL is populated at GET-time from the AIP_REGISTER_URL env var
	// (mandatory at startup). It points at the proxy's registration UI; the
	// top-up form lives at <register_url>/top-up. Not persisted.
	RegisterURL string `json:"register_url,omitempty"`
}

func developmentAPIHost() string {
	for _, key := range []string{"OPS_APIHOST", "APIHOST", "TRUSTANT_DEFAULT_APIHOST", "OPERATOR_CONFIG_APIHOST"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			if !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") {
				proto := strings.TrimSpace(os.Getenv("OPERATOR_CONFIG_HOSTPROTOCOL"))
				if proto != "https" {
					proto = "http"
				}
				value = proto + "://" + value
			}
			return strings.TrimRight(value, "/")
		}
	}
	if path := apihostFilePath(); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if value := strings.TrimSpace(string(data)); value != "" {
				return strings.TrimRight(value, "/")
			}
		}
	}
	return "http://miniops.me"
}

// apihostFilePath returns the OS-specific path to the user-level apihost file,
// or "" if the platform has no defined location.
func apihostFilePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return apihostFilePathFor(runtime.GOOS, home,
		os.Getenv("APPDATA"), os.Getenv("XDG_CONFIG_HOME"))
}

// apihostFilePathFor resolves the apihost file location for a given platform.
// Split out from apihostFilePath so the per-OS layout is testable without
// building for each GOOS. Returns "" when the location cannot be determined.
//
// The Linux path is the one start.sh writes on a native host (no Trustant
// macOS app, so no "Application Support" dir); leaving it empty would make the
// server silently ignore the file and fall back to http://miniops.me.
func apihostFilePathFor(goos, home, appData, xdgConfigHome string) string {
	switch goos {
	case "darwin":
		if home == "" {
			return ""
		}
		return filepath.Join(home, "Library", "Application Support", "Trustant", "apihost")
	case "windows":
		appData = strings.TrimSpace(appData)
		if appData == "" {
			return ""
		}
		return filepath.Join(appData, "Trustant", "apihost")
	case "linux":
		if xdg := strings.TrimSpace(xdgConfigHome); xdg != "" {
			return filepath.Join(xdg, "trustant", "apihost")
		}
		if home == "" {
			return ""
		}
		return filepath.Join(home, ".config", "trustant", "apihost")
	default:
		return ""
	}
}

// loadBaseConfig reads the app-root trustant.json (immutable defaults)
func loadBaseConfig() (*trustantConfig, error) {
	data, err := os.ReadFile("trustant.json")
	if err != nil {
		return nil, fmt.Errorf("failed to read base trustant.json: %w", err)
	}
	var cfg trustantConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse base trustant.json: %w", err)
	}
	return &cfg, nil
}

const workspaceConfigMode = 0600

var (
	workspaceConfigMu           sync.Mutex
	errWorkspaceConfigUnchanged = errors.New("workspace configuration unchanged")
)

// updateWorkspaceConfig reads and updates the workspace layer under one lock.
// Callers do external work before or after the callback, and take any runtime
// lifecycle lock before entering this transaction.
func updateWorkspaceConfig(change func(*trustantConfig) error) error {
	workspaceConfigMu.Lock()
	defer workspaceConfigMu.Unlock()

	cfg, err := loadWorkspaceConfig()
	if err != nil {
		return err
	}
	if err := change(cfg); err != nil {
		if errors.Is(err, errWorkspaceConfigUnchanged) {
			return nil
		}
		return err
	}
	return saveWorkspaceConfig(cfg)
}

func (cfg *trustantConfig) ensureApp(name string) *AppConfig {
	if cfg.Apps == nil {
		cfg.Apps = make(map[string]*AppConfig)
	}
	if cfg.Apps[name] == nil {
		cfg.Apps[name] = &AppConfig{}
	}
	return cfg.Apps[name]
}

func (app *AppConfig) ensureProduction() map[string]string {
	if app.Production == nil {
		app.Production = make(map[string]string)
	}
	return app.Production
}

// loadWorkspaceConfig reads the workspace trustant.json and secures older copies.
func loadWorkspaceConfig() (*trustantConfig, error) {
	configPath := filepath.Join(WorkspaceDir, "trustant.json")
	file, err := os.Open(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return &trustantConfig{}, nil
		}
		return nil, fmt.Errorf("failed to read workspace trustant.json: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to inspect workspace trustant.json: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("workspace trustant.json must be a regular file")
	}
	if info.Mode().Perm() != workspaceConfigMode {
		if err := file.Chmod(workspaceConfigMode); err != nil {
			return nil, fmt.Errorf("failed to secure workspace trustant.json: %w", err)
		}
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("failed to read workspace trustant.json: %w", err)
	}
	var cfg trustantConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse workspace trustant.json: %w", err)
	}
	return &cfg, nil
}

// mergeConfigs merges workspace overrides onto base config.
// Non-nil/non-empty workspace fields override base fields.
// Maps are merged key-by-key (workspace keys override base keys).
func mergeConfigs(base, override *trustantConfig) *trustantConfig {
	result := *base // shallow copy

	if override.Provider != "" {
		result.Provider = override.Provider
	}

	if override.OllamaInstances != nil {
		result.OllamaInstances = override.OllamaInstances
	}
	if override.OllamaActive != "" {
		result.OllamaActive = override.OllamaActive
	}

	if override.BaseURL != "" {
		result.BaseURL = override.BaseURL
	}

	if override.APIKey != "" {
		result.APIKey = override.APIKey
	}

	if len(override.ModelVersions) > 0 {
		merged := make(map[string]int)
		for k, v := range base.ModelVersions {
			merged[k] = v
		}
		for k, v := range override.ModelVersions {
			merged[k] = v
		}
		result.ModelVersions = merged
	}

	if len(override.Models) > 0 {
		merged := make(map[string]*ModelLimits)
		for k, v := range base.Models {
			merged[k] = v
		}
		for k, v := range override.Models {
			merged[k] = v
		}
		result.Models = merged
	}

	if override.Pi != nil {
		result.Pi = override.Pi
	}

	if override.Git != nil {
		result.Git = override.Git
	}

	if override.Notebook != nil {
		notebook := NotebookConfig{}
		if base.Notebook != nil {
			notebook = *base.Notebook
		}
		if override.Notebook.Repository != "" {
			notebook.Repository = override.Notebook.Repository
		}
		if override.Notebook.Ref != "" {
			notebook.Ref = override.Notebook.Ref
		}
		result.Notebook = &notebook
	}

	if override.Apps != nil {
		result.Apps = override.Apps
	}

	// Key-by-key, following ModelVersions/Models rather than the whole-map
	// replacement used for Apps: spec/2a-config.md documents maps as merging
	// key-by-key, and a base-supplied default should survive a workspace that
	// defines its own predefined variables.
	if len(override.PredefinedEnv) > 0 {
		merged := make(map[string]string)
		for k, v := range base.PredefinedEnv {
			merged[k] = v
		}
		for k, v := range override.PredefinedEnv {
			merged[k] = v
		}
		result.PredefinedEnv = merged
	}

	// Host by host, then app by app: two installations' bases could each know a
	// different cluster, and neither should erase the other. Within one app the
	// override's map wins whole — a publish replaces an app's secrets, it never
	// merges them.
	if len(override.SharedProduction) > 0 {
		merged := make(map[string]map[string]map[string]string)
		for _, layer := range []map[string]map[string]map[string]string{base.SharedProduction, override.SharedProduction} {
			for host, apps := range layer {
				if merged[host] == nil {
					merged[host] = make(map[string]map[string]string)
				}
				for app, vars := range apps {
					copied := make(map[string]string, len(vars))
					for k, v := range vars {
						copied[k] = v
					}
					merged[host][app] = copied
				}
			}
		}
		result.SharedProduction = merged
	}

	return &result
}

// loadTrustantConfig loads merged config (base + workspace overrides).
// The AIP_REGISTER_URL env var (mandatory at startup) is exposed on the
// returned config as RegisterURL; it is not persisted.
func loadTrustantConfig() (*trustantConfig, error) {
	base, err := loadBaseConfig()
	if err != nil {
		return nil, err
	}
	ws, err := loadWorkspaceConfig()
	if err != nil {
		return nil, err
	}
	cfg := mergeConfigs(base, ws)
	cfg.RegisterURL = AIPRegisterURL
	return cfg, nil
}

// saveWorkspaceConfig writes only the workspace trustant.json
func saveWorkspaceConfig(cfg *trustantConfig) error {
	formatted, err := json.MarshalIndent(cfg, "", "    ")
	if err != nil {
		return fmt.Errorf("failed to format configuration: %w", err)
	}
	configPath := filepath.Join(WorkspaceDir, "trustant.json")
	if err := os.MkdirAll(WorkspaceDir, 0755); err != nil {
		return fmt.Errorf("failed to create workspace dir: %w", err)
	}
	file, err := os.CreateTemp(WorkspaceDir, ".trustant.json.tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create workspace configuration file: %w", err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if err := file.Chmod(workspaceConfigMode); err != nil {
		return fmt.Errorf("failed to secure workspace configuration file: %w", err)
	}
	if _, err := file.Write(formatted); err != nil {
		return fmt.Errorf("failed to write workspace configuration file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close workspace configuration file: %w", err)
	}
	return os.Rename(file.Name(), configPath)
}

const (
	defaultNotebookRepository = "trustable-ai/templates"
	defaultNotebookRef        = "main"
)

func notebookGitHubTokenPath() string {
	return stateDir("secrets", "notebook-github-token")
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
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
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
			client := &http.Client{Timeout: scaledTimeout(15 * time.Second)}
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
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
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
