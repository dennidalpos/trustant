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
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func TestWritePiGlobalConfigWritesNativeFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)

	cfg := &trustantConfig{
		Provider: "trustant",
		BaseURL:  "https://api.example.test/v1",
		APIKey:   "aip_secret",
		Models: map[string]*ModelLimits{
			"qwen3-coder:480b": {MaxToken: 131072, MaxOutput: 32768},
			"nomic-embed-text": {Roles: []string{"embedding"}},
		},
		Pi: &piConfig{Default: "qwen3-coder:480b"},
	}
	if err := writePiGlobalConfig(cfg); err != nil {
		t.Fatalf("writePiGlobalConfig: %s", err)
	}

	var models struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			API     string `json:"api"`
			APIKey  string `json:"apiKey"`
			Models  []struct {
				ID               string             `json:"id"`
				ContextWindow    int                `json:"contextWindow"`
				MaxTokens        int                `json:"maxTokens"`
				Reasoning        bool               `json:"reasoning"`
				ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
			} `json:"models"`
		} `json:"providers"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "models.json"))
	if err != nil {
		t.Fatalf("read models.json: %s", err)
	}
	if err := json.Unmarshal(data, &models); err != nil {
		t.Fatalf("parse models.json: %s", err)
	}
	provider := models.Providers[piTrustantProviderName]
	if provider.BaseURL != cfg.BaseURL || provider.API != "openai-completions" || provider.APIKey != piAPIKeyRef {
		t.Fatalf("unexpected Pi provider: %#v", provider)
	}
	if len(provider.Models) != 1 || provider.Models[0].ID != "qwen3-coder:480b" {
		t.Fatalf("non-coding model was not filtered: %#v", provider.Models)
	}
	if provider.Models[0].ContextWindow != 131072 || provider.Models[0].MaxTokens != 32768 {
		t.Fatalf("unexpected model limits: %#v", provider.Models[0])
	}
	if !provider.Models[0].Reasoning {
		t.Fatalf("Sovereign AI coding model did not receive the high-effort baseline: %#v", provider.Models[0])
	}
	if provider.Models[0].ThinkingLevelMap != nil {
		t.Fatalf("xhigh must remain opt-in when the catalog has no level map: %#v", provider.Models[0])
	}

	for _, name := range []string{"models.json", "auth.json"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %s", name, err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s mode = %o, want 600", name, info.Mode().Perm())
		}
	}
	var settings map[string]interface{}
	data, _ = os.ReadFile(filepath.Join(dir, "settings.json"))
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("parse settings.json: %s", err)
	}
	if settings["defaultProvider"] != piTrustantProviderName || settings["defaultModel"] != "qwen3-coder:480b" {
		t.Fatalf("unexpected Pi settings: %#v", settings)
	}
	enabledModels, ok := settings["enabledModels"].([]interface{})
	if !ok || len(enabledModels) != 1 || enabledModels[0] != piTrustantProviderName+"/*" {
		t.Fatalf("Pi model scope must contain only Trustant models: %#v", settings)
	}
	var auth map[string]map[string]string
	data, _ = os.ReadFile(filepath.Join(dir, "auth.json"))
	if err := json.Unmarshal(data, &auth); err != nil {
		t.Fatalf("parse auth.json: %s", err)
	}
	if auth[piTrustantProviderName]["key"] != cfg.APIKey {
		t.Fatalf("Pi auth key was not written")
	}
}

func TestPiGlobalConfigSurvivesPodHomeReplacement(t *testing.T) {
	root := t.TempDir()
	origWorkspace := settings.WorkspaceDir
	settings.WorkspaceDir = filepath.Join(root, "workspace")
	t.Cleanup(func() { settings.WorkspaceDir = origWorkspace })

	cfg := &trustantConfig{
		Provider: "trustant",
		BaseURL:  "https://api.example.test/v1",
		APIKey:   "aip_persistent_secret",
		Models: map[string]*ModelLimits{
			"qwen3-coder-next": {MaxToken: 240000, MaxOutput: 120000},
		},
		Pi: &piConfig{Default: "qwen3-coder-next"},
	}
	if err := saveWorkspaceConfig(cfg); err != nil {
		t.Fatalf("save workspace config: %s", err)
	}

	firstHome := filepath.Join(root, "first-home", ".pi", "agent")
	t.Setenv("PI_CODING_AGENT_DIR", firstHome)
	if err := writePiJSONFile(filepath.Join(firstHome, "settings.json"), map[string]interface{}{
		"packages": []string{"npm:old-image-extension@1.0.0"},
		"theme":    "user-choice",
	}, 0644); err != nil {
		t.Fatalf("seed first image settings: %s", err)
	}
	if err := writePiGlobalConfig(cfg); err != nil {
		t.Fatalf("write initial Pi config: %s", err)
	}

	persistentDir := piPersistentConfigDir()
	for _, file := range piGlobalConfigFiles {
		info, err := os.Stat(filepath.Join(persistentDir, file.name))
		if err != nil {
			t.Fatalf("persistent %s missing: %s", file.name, err)
		}
		if info.Mode().Perm() != file.mode {
			t.Fatalf("persistent %s mode = %o, want %o", file.name, info.Mode().Perm(), file.mode)
		}
	}
	if info, err := os.Stat(persistentDir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("persistent Pi directory must be private, info=%v err=%v", info, err)
	}

	// Simulate a replacement image: its home is fresh and carries a newer
	// package registration, while the workspace volume remains mounted.
	secondHome := filepath.Join(root, "second-home", ".pi", "agent")
	t.Setenv("PI_CODING_AGENT_DIR", secondHome)
	if err := writePiJSONFile(filepath.Join(secondHome, "settings.json"), map[string]interface{}{
		"packages":    []string{"npm:new-image-extension@2.0.0"},
		"runtimeOnly": true,
	}, 0644); err != nil {
		t.Fatalf("seed replacement image settings: %s", err)
	}
	if err := restorePiGlobalConfigAtStartup(); err != nil {
		t.Fatalf("restore Pi config: %s", err)
	}

	settings := readPiJSONFile(filepath.Join(secondHome, "settings.json"))
	if settings["defaultProvider"] != piTrustantProviderName || settings["defaultModel"] != "qwen3-coder-next" {
		t.Fatalf("managed Pi selection was not restored: %#v", settings)
	}
	if settings["theme"] != "user-choice" || settings["runtimeOnly"] != true {
		t.Fatalf("unrelated persisted/runtime settings were not merged: %#v", settings)
	}
	packages, ok := settings["packages"].([]interface{})
	if !ok || len(packages) != 1 || packages[0] != "npm:new-image-extension@2.0.0" {
		t.Fatalf("replacement image package registry must win: %#v", settings["packages"])
	}
	auth := readPiJSONFile(filepath.Join(secondHome, "auth.json"))
	providerAuth, ok := auth[piTrustantProviderName].(map[string]interface{})
	if !ok || providerAuth["key"] != cfg.APIKey {
		t.Fatal("provider credential was not restored into the replacement home")
	}
	if _, err := os.Stat(filepath.Join(secondHome, "models.json")); err != nil {
		t.Fatalf("models.json was not restored: %s", err)
	}
}

func TestPiGlobalConfigBootstrapsSnapshotForExistingWorkspace(t *testing.T) {
	root := t.TempDir()
	origWorkspace := settings.WorkspaceDir
	settings.WorkspaceDir = filepath.Join(root, "workspace")
	t.Cleanup(func() { settings.WorkspaceDir = origWorkspace })

	cfg := &trustantConfig{
		Provider: "trustant",
		BaseURL:  "https://api.example.test/v1",
		APIKey:   "aip_existing_workspace",
		Models: map[string]*ModelLimits{
			"qwen3-coder-next": {MaxToken: 240000, MaxOutput: 120000},
		},
		Pi: &piConfig{Default: "qwen3-coder-next"},
	}
	if err := saveWorkspaceConfig(cfg); err != nil {
		t.Fatalf("save existing workspace config: %s", err)
	}

	freshHome := filepath.Join(root, "fresh-image", ".pi", "agent")
	t.Setenv("PI_CODING_AGENT_DIR", freshHome)
	if err := writePiJSONFile(filepath.Join(freshHome, "settings.json"), map[string]interface{}{
		"packages": []string{"npm:pi-mcp-adapter@7.0.1"},
	}, 0644); err != nil {
		t.Fatalf("seed fresh image settings: %s", err)
	}
	if err := restorePiGlobalConfigAtStartup(); err != nil {
		t.Fatalf("bootstrap Pi config from workspace: %s", err)
	}

	for _, file := range piGlobalConfigFiles {
		if _, err := os.Stat(filepath.Join(freshHome, file.name)); err != nil {
			t.Fatalf("live %s was not bootstrapped: %s", file.name, err)
		}
		if _, err := os.Stat(filepath.Join(piPersistentConfigDir(), file.name)); err != nil {
			t.Fatalf("persistent %s snapshot was not created: %s", file.name, err)
		}
	}
}

// The snapshot of an older workspace must not turn Pi's built-in mcp and codemode
// back on.
func TestPiGlobalConfigRestoreKeepsBuiltinsOff(t *testing.T) {
	const imageSettings = `{"packages":["npm:pi-mcp-adapter@7.0.1"],"extensions":["-builtin:mcp","-builtin:codemode"]}`
	off := []interface{}{"-builtin:mcp", "-builtin:codemode"}
	for _, tc := range []struct {
		name, live, snapshot string
		want                 interface{}
	}{
		{"snapshot without extensions", imageSettings, `{"theme":"light"}`, off},
		{"snapshot with null extensions", imageSettings, `{"theme":"light","extensions":null}`, off},
		{"snapshot with one entry", imageSettings, `{"theme":"light","extensions":["mine.ts","-builtin:mcp"]}`,
			[]interface{}{"mine.ts", "-builtin:mcp", "-builtin:codemode"}},
		{"snapshot with the opposite entry", imageSettings, `{"theme":"light","extensions":["+builtin:mcp"]}`,
			[]interface{}{"+builtin:mcp", "-builtin:mcp", "-builtin:codemode"}},
		{"snapshot with extensions of another type", imageSettings, `{"theme":"light","extensions":"mine.ts"}`, off},
		{"home prepared by an older setup", `{}`, `{"theme":"light"}`, off},
		{"live extensions of another type", `{"extensions":"mine.ts"}`, `{"theme":"light"}`, "mine.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			origWorkspace := settings.WorkspaceDir
			settings.WorkspaceDir = filepath.Join(root, "workspace")
			t.Cleanup(func() { settings.WorkspaceDir = origWorkspace })
			live := filepath.Join(root, "home", ".pi", "agent")
			t.Setenv("PI_CODING_AGENT_DIR", live)
			for dir, content := range map[string]string{live: tc.live, piPersistentConfigDir(): tc.snapshot} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := restorePiGlobalConfigAtStartup(); err != nil {
				t.Fatal(err)
			}
			got := readPiJSONFile(filepath.Join(live, "settings.json"))
			if !reflect.DeepEqual(got["extensions"], tc.want) || got["theme"] != "light" {
				t.Fatalf("restored settings = %v, want extensions %v and the theme of the snapshot", got, tc.want)
			}
		})
	}
}

// Configure writes a new settings.json when the old one is missing or damaged.
func TestWritePiGlobalConfigTurnsBuiltinsOff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	cfg := &trustantConfig{
		Provider: "trustant",
		BaseURL:  "https://api.example.test/v1",
		Models:   map[string]*ModelLimits{"qwen3-coder-next": {MaxToken: 240000}},
		Pi:       &piConfig{Default: "qwen3-coder-next"},
	}
	for range 2 {
		if err := writePiGlobalConfig(cfg); err != nil {
			t.Fatal(err)
		}
		got := readPiJSONFile(filepath.Join(dir, "settings.json"))["extensions"]
		if want := []interface{}{"-builtin:mcp", "-builtin:codemode"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("extensions = %v, want %v", got, want)
		}
	}
}

func TestBuildPiModelsPreservesExplicitReasoningCapabilities(t *testing.T) {
	enabled := true
	disabled := false
	xhigh := "xhigh"
	cfg := &trustantConfig{
		Provider: "ollama",
		Models: map[string]*ModelLimits{
			"custom-reasoning-model": {
				Reasoning: &enabled,
				Roles:     []string{"coding"},
				ThinkingLevelMap: map[string]*string{
					"xhigh":       &xhigh,
					"medium":      nil,
					"unsupported": &xhigh,
				},
			},
			"custom-disabled-model": {
				Reasoning: &disabled,
				Roles:     []string{"coding"},
			},
		},
		Pi: &piConfig{Default: "custom-reasoning-model"},
	}

	models := buildPiModels(cfg)
	byID := make(map[string]map[string]interface{}, len(models))
	for _, model := range models {
		byID[model["id"].(string)] = model
	}

	reasoning := byID["custom-reasoning-model"]
	if reasoning["reasoning"] != true {
		t.Fatalf("explicit reasoning capability was lost: %#v", reasoning)
	}
	levelMap, ok := reasoning["thinkingLevelMap"].(map[string]*string)
	if !ok || levelMap["xhigh"] == nil || *levelMap["xhigh"] != "xhigh" {
		t.Fatalf("explicit xhigh capability was lost: %#v", reasoning)
	}
	if _, present := levelMap["unsupported"]; present {
		t.Fatalf("unknown Pi thinking level was not filtered: %#v", levelMap)
	}
	if value, present := levelMap["medium"]; !present || value != nil {
		t.Fatalf("explicitly unsupported standard level was not preserved: %#v", levelMap)
	}

	nonReasoning := byID["custom-disabled-model"]
	if nonReasoning["reasoning"] != false {
		t.Fatalf("explicit reasoning=false was not preserved: %#v", nonReasoning)
	}
	if _, present := nonReasoning["thinkingLevelMap"]; present {
		t.Fatalf("disabled reasoning model must not carry a level map: %#v", nonReasoning)
	}
}

func TestPiProviderNameForConfigMatchesEndpointOrigin(t *testing.T) {
	tests := []struct {
		name string
		cfg  *trustantConfig
		want string
	}{
		{name: "missing config", cfg: nil, want: piLocalProviderName},
		{
			name: "trustant status catalog",
			cfg:  &trustantConfig{Provider: "trustant"},
			want: piTrustantProviderName,
		},
		{
			name: "embedded ollama status catalog",
			cfg:  &trustantConfig{Provider: "ollama", BaseURL: "http://localhost:11434/v1"},
			want: piOllamaProviderName,
		},
		{
			name: "user supplied ollama host",
			cfg:  &trustantConfig{Provider: "ollama", BaseURL: "http://192.168.1.50:11434/v1"},
			want: piLocalProviderName,
		},
		{
			name: "private user-supplied endpoint",
			cfg:  &trustantConfig{Provider: "private", BaseURL: "http://my-gpu:11434/v1"},
			want: piLocalProviderName,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := piProviderNameForConfig(tt.cfg); got != tt.want {
				t.Fatalf("piProviderNameForConfig() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The unconfigured context window is the regression issue #148 fixes: a
// provider whose catalog carries no size was pinned to 32K. The output budget
// is asserted alongside it because both used to come from one literal, and
// raising the context must not drag the output up with it.
func TestBuildPiModelsDefaultsContextWithoutMovingMaxOutput(t *testing.T) {
	cfg := &trustantConfig{
		Provider: "private",
		Models: map[string]*ModelLimits{
			"no-limits-model": {Roles: []string{"coding"}},
		},
		Pi: &piConfig{Default: "no-limits-model"},
	}

	models := buildPiModels(cfg)
	if len(models) != 1 {
		t.Fatalf("expected one model, got %d", len(models))
	}
	if got := models[0]["contextWindow"]; got != piDefaultContextWindow {
		t.Fatalf("contextWindow = %v, want %d", got, piDefaultContextWindow)
	}
	if got := models[0]["maxTokens"]; got != piDefaultMaxOutput {
		t.Fatalf("maxTokens = %v, want %d", got, piDefaultMaxOutput)
	}
	if piDefaultContextWindow != 128000 || piDefaultMaxOutput != 32768 {
		t.Fatalf("defaults drifted: context=%d output=%d", piDefaultContextWindow, piDefaultMaxOutput)
	}
}

func TestBuildPiModelsResolvesLimitsInPrecedenceOrder(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limits        *ModelLimits
		contextWindow int
		maxTokens     int
	}{
		{
			name:          "maxToken wins over the default",
			limits:        &ModelLimits{MaxToken: 262144, Roles: []string{"coding"}},
			contextWindow: 262144,
			maxTokens:     piDefaultMaxOutput,
		},
		{
			name:          "maxInput is used when maxToken is absent",
			limits:        &ModelLimits{MaxInput: 200000, Roles: []string{"coding"}},
			contextWindow: 200000,
			maxTokens:     piDefaultMaxOutput,
		},
		{
			name:          "maxToken takes precedence over maxInput",
			limits:        &ModelLimits{MaxToken: 262144, MaxInput: 200000, Roles: []string{"coding"}},
			contextWindow: 262144,
			maxTokens:     piDefaultMaxOutput,
		},
		{
			name:          "maxOutput drives maxTokens independently",
			limits:        &ModelLimits{MaxOutput: 8192, Roles: []string{"coding"}},
			contextWindow: piDefaultContextWindow,
			maxTokens:     8192,
		},
		{
			name:          "both limits are carried through together",
			limits:        &ModelLimits{MaxToken: 262144, MaxOutput: 8192, Roles: []string{"coding"}},
			contextWindow: 262144,
			maxTokens:     8192,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &trustantConfig{
				Provider: "private",
				Models:   map[string]*ModelLimits{"model": tc.limits},
				Pi:       &piConfig{Default: "model"},
			}
			models := buildPiModels(cfg)
			if len(models) != 1 {
				t.Fatalf("expected one model, got %d", len(models))
			}
			if got := models[0]["contextWindow"]; got != tc.contextWindow {
				t.Fatalf("contextWindow = %v, want %d", got, tc.contextWindow)
			}
			if got := models[0]["maxTokens"]; got != tc.maxTokens {
				t.Fatalf("maxTokens = %v, want %d", got, tc.maxTokens)
			}
		})
	}
}
