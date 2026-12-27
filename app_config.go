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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/trustant/trustant/internal/settings"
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
// The write token is stored separately under settings.WorkspaceDir and never serialized
// into trustant.json or returned to the browser.
type NotebookConfig struct {
	Repository string `json:"repository,omitempty"`
	Ref        string `json:"ref,omitempty"`
}

// ollamaInstance is a saved Ollama server. URL is the root without /v1. The
// API key is not part of it: it is kept in settings.StateDir/secrets, so it never
// reaches trustant.json or the browser.
type ollamaInstance struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// mcpWorkspaceConfig is the "mcp" section of the workspace trustant.json.
type mcpWorkspaceConfig struct {
	CurrentApp string `json:"current_app,omitempty"`
}

// trustantConfig represents the structure of trustant.json
type trustantConfig struct {
	Provider string `json:"provider,omitempty"`
	// OllamaInstances are named Ollama servers the user can point the "ollama"
	// provider at; OllamaActive is the id of the one in use ("" = the default
	// Ollama of this machine, OLLAMA_ENDPOINT). Workspace-only, like Provider.
	// Their API keys live in settings.StateDir/secrets, never here. See ollama_instances.go.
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
	// MCP is the state of the MCP server: the app its tools work on, which is not
	// the one open in Edit (Current). Workspace-only. See spec/22-mcpserver.md.
	MCP *mcpWorkspaceConfig `json:"mcp,omitempty"`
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
	configPath := filepath.Join(settings.WorkspaceDir, "trustant.json")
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
	cfg.RegisterURL = settings.AIPRegisterURL
	return cfg, nil
}

// saveWorkspaceConfig writes only the workspace trustant.json
func saveWorkspaceConfig(cfg *trustantConfig) error {
	formatted, err := json.MarshalIndent(cfg, "", "    ")
	if err != nil {
		return fmt.Errorf("failed to format configuration: %w", err)
	}
	configPath := filepath.Join(settings.WorkspaceDir, "trustant.json")
	if err := os.MkdirAll(settings.WorkspaceDir, 0755); err != nil {
		return fmt.Errorf("failed to create workspace dir: %w", err)
	}
	file, err := os.CreateTemp(settings.WorkspaceDir, ".trustant.json.tmp-*")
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
