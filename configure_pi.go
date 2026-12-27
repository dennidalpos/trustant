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
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/trustant/trustant/internal/settings"
)

const (
	piLocalProviderName    = "local"
	piOllamaProviderName   = "ollama"
	piTrustantProviderName = "trustant"
	// Pi resolves this reference through auth.json, keeping the real secret out
	// of the model catalog regardless of the selected provider origin.
	piAPIKeyRef = "$OPENAI_API_KEY"
	// Limits used when the catalog reports none. These are two unrelated
	// budgets and are named separately so a future edit cannot move both at
	// once: the context window was raised from 32768 because a provider whose
	// catalog carries no size (own-host OpenAI-compatible endpoints) was being
	// pinned to 32K against a model that usually supports far more, while
	// raising the output budget would over-claim capacity on models that cap
	// lower. Both are user-editable per model in Configure.
	piDefaultContextWindow = 128000
	piDefaultMaxOutput     = 32768
)

// piProviderNameForConfig keeps Pi's provider prefix aligned with the source
// boundary shown to users: status-backed catalogs retain their product name,
// while user-supplied/direct endpoints share the neutral "local" namespace.
func piProviderNameForConfig(cfg *trustantConfig) string {
	if cfg == nil {
		return piLocalProviderName
	}
	switch cfg.Provider {
	case "trustant":
		return piTrustantProviderName
	case "ollama":
		_, ownHost := resolveOllamaRoot(cfg)
		if !ownHost {
			return piOllamaProviderName
		}
	}
	return piLocalProviderName
}

// piAgentDir follows Pi's native directory contract while allowing tests and
// packaged runtimes to relocate the state without inventing another config tree.
func piAgentDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home dir for pi config: %w", err)
	}
	return filepath.Join(home, ".pi", "agent"), nil
}

// readPiJSONFile is deliberately merge-friendly: a fresh or damaged optional
// file is treated as empty, while valid unrelated user-owned keys are preserved.
func readPiJSONFile(path string) map[string]interface{} {
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("Warning: failed to read %s: %s", path, err)
		}
		return make(map[string]interface{})
	}
	parsed := make(map[string]interface{})
	if err := json.Unmarshal(data, &parsed); err != nil {
		log.Printf("Warning: ignoring unparseable %s: %s", path, err)
		return make(map[string]interface{})
	}
	return parsed
}

// writePiJSONFile reapplies the requested mode after every write because Pi's
// auth file contains a real credential whereas settings.json is non-secret.
func writePiJSONFile(path string, content map[string]interface{}, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("failed to create pi config directory: %w", err)
	}
	data, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), mode); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("failed to chmod %s: %w", path, err)
	}
	return nil
}

// piBuiltinsOff are the entries of `extensions` that turn off Pi's own MCP client
// and codemode. acp/setup.sh writes the same ones.
var piBuiltinsOff = []string{"-builtin:mcp", "-builtin:codemode"}

// turnOffPiBuiltins adds the missing entries of piBuiltinsOff to Pi's settings.
// WHY: Trustant's Pi extension checks the calls of pi-mcp-adapter; the built-ins
// are a second way to the MCP servers. In Pi a `-` entry wins over a `+` one, so
// the user's own entries stay. A value that is not a list is left as it is.
func turnOffPiBuiltins(piSettings map[string]interface{}) {
	extensions, isList := piSettings["extensions"].([]interface{})
	if !isList && piSettings["extensions"] != nil {
		log.Printf("Warning: \"extensions\" in Pi's settings.json is not a list: Pi's built-in mcp and codemode were not turned off")
		return
	}
	for _, entry := range piBuiltinsOff {
		if !slices.Contains(extensions, interface{}(entry)) {
			extensions = append(extensions, entry)
		}
	}
	piSettings["extensions"] = extensions
}

type piGlobalConfigFile struct {
	name string
	mode os.FileMode
}

var piGlobalConfigFiles = []piGlobalConfigFile{
	{name: "models.json", mode: 0600},
	{name: "settings.json", mode: 0644},
	{name: "auth.json", mode: 0600},
}

// piPersistentConfigDir keeps only Pi's small managed JSON files on the
// workspace volume. WHY: the npm extension tree is supplied by each image and
// must be allowed to upgrade, while models/auth/settings must survive replacing
// the pod's otherwise ephemeral home directory.
func piPersistentConfigDir() string {
	if strings.TrimSpace(settings.WorkspaceDir) == "" {
		return ""
	}
	return settings.StateDir("pi-agent-config")
}

func readPiJSONFileStrict(path string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parsed := make(map[string]interface{})
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	return parsed, nil
}

// persistPiGlobalConfig snapshots the successfully written live configuration.
// The containing directory is private because auth.json contains the real key.
func persistPiGlobalConfig(liveDir string) error {
	persistentDir := piPersistentConfigDir()
	if persistentDir == "" {
		return nil
	}
	liveAbs, _ := filepath.Abs(liveDir)
	persistentAbs, _ := filepath.Abs(persistentDir)
	if liveAbs == persistentAbs {
		return nil
	}
	if err := os.MkdirAll(persistentDir, 0700); err != nil {
		return fmt.Errorf("failed to create persistent pi config directory: %w", err)
	}
	if err := os.Chmod(persistentDir, 0700); err != nil {
		return fmt.Errorf("failed to secure persistent pi config directory: %w", err)
	}
	for _, file := range piGlobalConfigFiles {
		content, err := readPiJSONFileStrict(filepath.Join(liveDir, file.name))
		if err != nil {
			return fmt.Errorf("failed to snapshot pi %s: %w", file.name, err)
		}
		if err := writePiJSONFile(filepath.Join(persistentDir, file.name), content, file.mode); err != nil {
			return fmt.Errorf("failed to persist pi %s: %w", file.name, err)
		}
	}
	return nil
}

// restorePiGlobalConfigAtStartup overlays the durable JSON snapshot onto the
// fresh image's Pi directory, preserving the image's current package registry.
// On the first upgraded boot there is no snapshot yet, so the already-persisted
// Trustant provider selection is materialized once without changing it or
// performing a new network probe.
func restorePiGlobalConfigAtStartup() error {
	liveDir, err := piAgentDir()
	if err != nil {
		return err
	}
	persistentDir := piPersistentConfigDir()
	restored := 0
	if persistentDir != "" {
		for _, file := range piGlobalConfigFiles {
			persistentPath := filepath.Join(persistentDir, file.name)
			persistent, readErr := readPiJSONFileStrict(persistentPath)
			if readErr != nil {
				if os.IsNotExist(readErr) {
					continue
				}
				log.Printf("Warning: ignoring invalid persistent Pi %s: %s", file.name, readErr)
				continue
			}
			live := readPiJSONFile(filepath.Join(liveDir, file.name))
			imagePackages, imageHasPackages := live["packages"]
			if extensions, found := persistent["extensions"]; found && file.name == "settings.json" {
				if _, isList := extensions.([]interface{}); !isList {
					if extensions != nil {
						log.Printf("Warning: ignoring \"extensions\" of the persistent Pi settings.json: not a list")
					}
					delete(persistent, "extensions")
				}
			}
			for key, value := range persistent {
				live[key] = value
			}
			// setup.sh owns the installed extension set. WHY: a persisted
			// settings file from an older pod must not pin stale image packages.
			if file.name == "settings.json" && imageHasPackages {
				live["packages"] = imagePackages
			}
			if file.name == "settings.json" {
				turnOffPiBuiltins(live)
			}
			if err := writePiJSONFile(filepath.Join(liveDir, file.name), live, file.mode); err != nil {
				return fmt.Errorf("failed to restore pi %s: %w", file.name, err)
			}
			restored++
		}
	}

	cfg, err := loadTrustantConfig()
	if err != nil {
		return fmt.Errorf("failed to load configuration for pi restore: %w", err)
	}
	if piDefaultModel(cfg) != "" {
		// Re-render the selected managed provider so a first upgrade can recover
		// from workspace state and a later image cannot retain stale limits.
		return writePiGlobalConfig(cfg)
	}
	if restored > 0 {
		log.Printf("Restored %d Pi configuration files; no managed default is selected", restored)
	}
	return nil
}

// piDefaultModel reads the only model selector supported by Pi. Legacy
// opencode configuration is intentionally ignored: issue #51 defines a hard
// cutover so first-run recovery happens through Configure instead of migration.
func piDefaultModel(cfg *trustantConfig) string {
	if cfg == nil || cfg.Pi == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Pi.Default)
}

var piThinkingLevels = map[string]struct{}{
	"off": {}, "minimal": {}, "low": {}, "medium": {},
	"high": {}, "xhigh": {}, "max": {},
}

// piReasoningConfig translates only capabilities that Pi can enforce. Trustant
// Cloud supplies the high-effort compatibility baseline; extended levels remain
// model declarations so the UI cannot claim xhigh while Pi clamps it to high.
func piReasoningConfig(provider string, limits *ModelLimits) (bool, map[string]*string) {
	reasoning := provider == piTrustantProviderName
	if limits != nil && limits.Reasoning != nil {
		reasoning = *limits.Reasoning
	}
	if !reasoning || limits == nil || len(limits.ThinkingLevelMap) == 0 {
		return reasoning, nil
	}
	levelMap := make(map[string]*string)
	for level, value := range limits.ThinkingLevelMap {
		if _, allowed := piThinkingLevels[level]; !allowed {
			continue
		}
		levelMap[level] = value
	}
	if len(levelMap) == 0 {
		return reasoning, nil
	}
	return reasoning, levelMap
}

// buildPiModels converts Trustant's catalog into Pi's native shape, retaining
// only coding-capable models and conservative limits when metadata is incomplete.
func buildPiModels(cfg *trustantConfig) []map[string]interface{} {
	ids := make([]string, 0, len(cfg.Models)+1)
	for modelID := range cfg.Models {
		ids = append(ids, modelID)
	}
	defaultModel := piDefaultModel(cfg)
	if defaultModel != "" {
		if _, found := cfg.Models[defaultModel]; !found {
			ids = append(ids, defaultModel)
		}
	}
	sort.Strings(ids)

	models := make([]map[string]interface{}, 0, len(ids))
	for _, modelID := range ids {
		limits := cfg.Models[modelID]
		if ok, reason := modelAllowedForPi(modelID, limits); !ok {
			log.Printf("Skipping Pi model %s: %s", modelID, reason)
			continue
		}
		if limits != nil && limits.AllowSmall {
			log.Printf("Warning: Pi model %s is used despite the recommended minimum size (user override)", modelID)
		}
		contextWindow, maxTokens := piDefaultContextWindow, piDefaultMaxOutput
		if limits != nil {
			if limits.MaxToken > 0 {
				contextWindow = limits.MaxToken
			} else if limits.MaxInput > 0 {
				contextWindow = limits.MaxInput
			}
			if limits.MaxOutput > 0 {
				maxTokens = limits.MaxOutput
			}
		}
		reasoning, thinkingLevelMap := piReasoningConfig(cfg.Provider, limits)
		model := map[string]interface{}{
			"id":            modelID,
			"name":          modelDisplayName(modelID),
			"contextWindow": contextWindow,
			"maxTokens":     maxTokens,
			"reasoning":     reasoning,
		}
		if len(thinkingLevelMap) > 0 {
			model["thinkingLevelMap"] = thinkingLevelMap
		}
		models = append(models, model)
	}
	return models
}

// piBaseURL normalizes every provider to the OpenAI-compatible API consumed by
// Pi; Ollama needs an explicit /v1 suffix while cloud endpoints already include it.
func piBaseURL(cfg *trustantConfig) string {
	if cfg.Provider == "ollama" {
		root, _ := resolveOllamaRoot(cfg)
		return strings.TrimRight(root, "/") + "/v1"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return "http://localhost:11434/v1"
	}
	return baseURL
}

// writePiGlobalConfig materializes Trustant's selected provider in Pi's
// native config. It intentionally preserves unrelated Pi providers/settings.
// Configure owns this global write; app launch only emits project-local assets.
func writePiGlobalConfig(cfg *trustantConfig) error {
	if cfg == nil {
		return fmt.Errorf("configuration not loaded")
	}
	defaultModel := piDefaultModel(cfg)
	if defaultModel == "" {
		return fmt.Errorf("no default coding model selected; open Configure first")
	}
	models := buildPiModels(cfg)
	if len(models) == 0 {
		return fmt.Errorf("no configured model is suitable for Pi")
	}
	providerName := piProviderNameForConfig(cfg)
	dir, err := piAgentDir()
	if err != nil {
		return err
	}

	modelsPath := filepath.Join(dir, "models.json")
	modelsConfig := readPiJSONFile(modelsPath)
	providers, _ := modelsConfig["providers"].(map[string]interface{})
	if providers == nil {
		providers = make(map[string]interface{})
	}
	providers[providerName] = map[string]interface{}{
		"baseUrl": piBaseURL(cfg),
		"api":     "openai-completions",
		// Do not put cfg.APIKey here: models.json is configuration, while the
		// matching secret is written to auth.json below.
		"apiKey": piAPIKeyRef,
		"models": models,
	}
	modelsConfig["providers"] = providers
	if err := writePiJSONFile(modelsPath, modelsConfig, 0600); err != nil {
		return err
	}

	settingsPath := filepath.Join(dir, "settings.json")
	settings := readPiJSONFile(settingsPath)
	settings["defaultProvider"] = providerName
	settings["defaultModel"] = defaultModel
	// Pi knows built-in providers even when Trustant configures only its own.
	// Scope model cycling to the active managed prefix so stale or built-in
	// providers cannot become active through Pi's selector or shortcuts.
	settings["enabledModels"] = []string{providerName + "/*"}
	turnOffPiBuiltins(settings)
	if err := writePiJSONFile(settingsPath, settings, 0644); err != nil {
		return err
	}

	authPath := filepath.Join(dir, "auth.json")
	auth := readPiJSONFile(authPath)
	apiKey := effectiveAPIKey(cfg)
	if apiKey == "" {
		apiKey = "dummy"
	}
	auth[providerName] = map[string]interface{}{"type": "api_key", "key": apiKey}
	if err := writePiJSONFile(authPath, auth, 0600); err != nil {
		return err
	}
	return persistPiGlobalConfig(dir)
}

// aiSharedVariableNames are the shared variables Configure owns: the system's
// own AI endpoint, offered to every app that declares them.
var aiSharedVariableNames = []string{"AI_BASE_URL", "AI_API_KEY", "AI_CHAT_MODEL"}

// syncAISharedVariables publishes the endpoint Pi uses into the shared pool. It
// overwrites: these names are system-owned. cfg is the merged config, but only
// the workspace layer is written, so base defaults are not folded into it.
func syncAISharedVariables(cfg *trustantConfig) error {
	apiKey := effectiveAPIKey(cfg)
	if apiKey == "" {
		apiKey = "dummy"
	}
	values := map[string]string{
		"AI_BASE_URL":   piBaseURL(cfg),
		"AI_API_KEY":    apiKey,
		"AI_CHAT_MODEL": piDefaultModel(cfg),
	}
	changed := false
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		for _, name := range aiSharedVariableNames {
			current, exists := wsCfg.PredefinedEnv[name]
			if exists && current == values[name] {
				continue
			}
			if !exists && len(wsCfg.PredefinedEnv) >= maxPredefinedEnvVars {
				// A full pool must not make a working provider unusable.
				log.Printf("Configure: shared variable %s not set, the pool is at its limit of %d", name, maxPredefinedEnvVars)
				continue
			}
			if wsCfg.PredefinedEnv == nil {
				wsCfg.PredefinedEnv = make(map[string]string)
			}
			wsCfg.PredefinedEnv[name] = values[name]
			changed = true
		}
		if !changed {
			return errWorkspaceConfigUnchanged
		}
		return nil
	}); err != nil {
		return fmt.Errorf("failed to set the AI shared variables: %w", err)
	}
	if changed {
		// An app that declares one of these names reads it from the pool.
		regenerateAllAppEnvFiles()
	}
	return nil
}

// piConfigWriteMu serializes the check and the write of writeProbedPiConfig.
var piConfigWriteMu sync.Mutex

var errPiConfigSuperseded = errors.New("the configuration was changed while it was being tested; save again")

// piSelectionKey identifies what a probe tested. Take it before the probe: the
// key of an Ollama instance is read from its own file.
func piSelectionKey(cfg *trustantConfig) string {
	key, _ := json.Marshal([]string{
		cfg.Provider, piProviderNameForConfig(cfg), piBaseURL(cfg), effectiveAPIKey(cfg), piDefaultModel(cfg),
	})
	return string(key)
}

// writeProbedPiConfig writes Pi's configuration and the AI shared variables
// after a successful probe. A
// probe can take minutes, so the saved configuration is read again: when
// another save replaced the tested selection, the late result must not
// overwrite what that save wrote.
func writeProbedPiConfig(testedKey string) error {
	piConfigWriteMu.Lock()
	defer piConfigWriteMu.Unlock()
	current, err := loadTrustantConfig()
	if err != nil {
		return err
	}
	if piSelectionKey(current) != testedKey {
		return errPiConfigSuperseded
	}
	if err := writePiGlobalConfig(current); err != nil {
		return err
	}
	return syncAISharedVariables(current)
}
