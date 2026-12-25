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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
)

func TestModelAllowedForPiBlocksNonAgentModels(t *testing.T) {
	cases := []string{
		"Qwen3-Embedding-8B",
		"myhost/embedding:952mb",
		"myhost/rerank:q8",
		"myhost/tiny:1b",
		"myhost/small:3b",
		"nomic-embed-text:latest",
		"gte-Qwen2",
	}
	for _, model := range cases {
		if ok, reason := modelAllowedForPi(model, nil); ok || reason == "" {
			t.Fatalf("%s should be blocked for Pi, ok=%v reason=%q", model, ok, reason)
		}
	}

	allowed := []string{
		"myhost/coding:30b",
		"qwen3.6:35b",
		"qwen3.6-27b",
		"gpt-oss-20b",
	}
	for _, model := range allowed {
		if ok, reason := modelAllowedForPi(model, nil); !ok {
			t.Fatalf("%s should be allowed for Pi, reason=%q", model, reason)
		}
	}
}

func TestModelAllowedForPiAllowSmallLiftsOnlyTheSizeRules(t *testing.T) {
	override := &ModelLimits{AllowSmall: true}
	for _, model := range []string{"qwen3.5:4b", "qwen3.5:9b", "myhost/tiny:1b", "myhost/small:3b", "flash:e4b"} {
		if ok, reason := modelAllowedForPi(model, nil); ok || reason == "" {
			t.Fatalf("%s should be blocked without the override, ok=%v reason=%q", model, ok, reason)
		}
		if ok, reason := modelAllowedForPi(model, override); !ok {
			t.Fatalf("%s should be allowed with the override, reason=%q", model, reason)
		}
	}

	// The override never revives a model that cannot work as a chat model.
	disabled := false
	for _, tc := range []struct {
		model  string
		limits *ModelLimits
	}{
		{"bge-m3:latest", &ModelLimits{AllowSmall: true}},
		{"nomic-embed-text:latest", &ModelLimits{AllowSmall: true}},
		{"custom-model:4b", &ModelLimits{AllowSmall: true, Roles: []string{"embedding"}}},
		{"custom-model:4b", &ModelLimits{AllowSmall: true, Enabled: &disabled}},
	} {
		if ok, _ := modelAllowedForPi(tc.model, tc.limits); ok {
			t.Fatalf("%s must stay blocked even with the override", tc.model)
		}
	}
}

func TestModelLimitsAllowSmallSurvivesJSON(t *testing.T) {
	var limits ModelLimits
	if err := json.Unmarshal([]byte(`{"maxToken":8192,"allowSmall":true}`), &limits); err != nil || !limits.AllowSmall {
		t.Fatalf("allowSmall not read: %v %+v", err, limits)
	}
	out, err := json.Marshal(&limits)
	if err != nil || !strings.Contains(string(out), `"allowSmall":true`) {
		t.Fatalf("allowSmall not written: %v %s", err, out)
	}
	out, _ = json.Marshal(&ModelLimits{MaxToken: 1})
	if strings.Contains(string(out), "allowSmall") {
		t.Fatalf("an unset override must not be serialized: %s", out)
	}
}

func TestModelAllowedForPiHonorsCatalogMetadata(t *testing.T) {
	disabled := false
	if ok, reason := modelAllowedForPi("qwen3.6-27b", &ModelLimits{
		Enabled: &disabled,
		Reason:  "temporarily unavailable",
	}); ok || reason != "temporarily unavailable" {
		t.Fatalf("disabled catalog model should be blocked with reason, ok=%v reason=%q", ok, reason)
	}

	if ok, reason := modelAllowedForPi("custom-safe-model", &ModelLimits{Roles: []string{"coding"}}); !ok {
		t.Fatalf("coding role should allow model, reason=%q", reason)
	}
	if ok, reason := modelAllowedForPi("custom-vector-model", &ModelLimits{Roles: []string{"embedding"}}); ok || reason == "" {
		t.Fatalf("embedding role should block model, ok=%v reason=%q", ok, reason)
	}
}

func TestValidatePiModelSelectionRejectsDisallowedSelectedModel(t *testing.T) {
	cfg := &trustantConfig{
		Provider: "private",
		Models: map[string]*ModelLimits{
			"myhost/embedding:952mb": {MaxInput: 8192},
			"qwen3.6:35b":            {MaxInput: 131072},
		},
		Pi: &piConfig{Default: "myhost/embedding:952mb"},
	}
	err := validatePiModelSelection(cfg)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("expected disallowed model validation error, got %v", err)
	}
}

func TestValidatePiModelSelectionAllowsDeferredDiscovery(t *testing.T) {
	cfg := &trustantConfig{
		Provider: "private",
		Models:   map[string]*ModelLimits{},
		Pi:       &piConfig{Default: ""},
	}
	if err := validatePiModelSelection(cfg); err != nil {
		t.Fatalf("empty provider-choice config should be allowed before discovery: %s", err)
	}
}

// Private AI discovers models in the splash dialog but leaves pi.default empty
// on purpose — the user picks it on configure.html?setup=1. Models-without-a-
// default must therefore save for this provider, and only this provider.
func TestValidatePiModelSelectionAllowsPrivateDeferredDefault(t *testing.T) {
	models := map[string]*ModelLimits{
		"qwen3-coder:30b": {MaxToken: 131072, MaxOutput: 32768},
	}

	if err := validatePiModelSelection(&trustantConfig{
		Provider: "private",
		Models:   models,
		Pi:       &piConfig{Default: ""},
	}); err != nil {
		t.Fatalf("private endpoint must save before the default is chosen: %s", err)
	}

	if err := validatePiModelSelection(&trustantConfig{
		Provider: "private",
		Models:   models,
		Pi:       &piConfig{Default: "qwen3-coder:30b"},
	}); err != nil {
		t.Fatalf("private endpoint must save once the default is chosen: %s", err)
	}

	if err := validatePiModelSelection(&trustantConfig{
		Provider: "ollama",
		Models:   models,
		Pi:       &piConfig{Default: ""},
	}); err == nil {
		t.Fatal("a non-private provider with models but no default must still be rejected")
	}
}

func TestValidatePiModelSelectionRejectsIncompleteTrustantCatalog(t *testing.T) {
	tests := []struct {
		name string
		cfg  *trustantConfig
	}{
		{
			name: "empty catalog and selection",
			cfg: &trustantConfig{
				Provider: "trustant",
				Models:   map[string]*ModelLimits{},
				Pi:       &piConfig{Default: ""},
			},
		},
		{
			name: "catalog without selection",
			cfg: &trustantConfig{
				Provider: "trustant",
				Models: map[string]*ModelLimits{
					"qwen3-coder-next": {MaxToken: 131072},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validatePiModelSelection(tt.cfg); err == nil {
				t.Fatal("incomplete Trustant catalog must be rejected before it reaches testmodel")
			}
		})
	}
}

func TestTrustantConfigDoesNotMigrateLegacyOpenCodeSelection(t *testing.T) {
	// Issue #51 requires an explicit first-run Pi selection; accepting this old
	// object would hide the cutover and could silently choose the wrong model.
	var cfg trustantConfig
	if err := json.Unmarshal([]byte(`{
		"provider": "trustant",
		"opencode": {"default": "legacy-default", "small": "legacy-small"}
	}`), &cfg); err != nil {
		t.Fatalf("unmarshal legacy configuration: %s", err)
	}
	if cfg.Pi != nil || piDefaultModel(&cfg) != "" {
		t.Fatalf("legacy opencode selection must not populate Pi: %#v", cfg.Pi)
	}
}

// configureOllamaPullFixture stands up a fake Ollama endpoint and a workspace
// configured with the given models, then runs the streamed configure handler.
// It returns the stream body and the models that were actually pulled.
func configureOllamaPullFixture(t *testing.T, tags string, tagsStatus int, models ...string) (string, []string) {
	t.Helper()
	var pulled []string
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tagsStatus)
			fmt.Fprint(w, tags)
		case "/api/pull":
			var body struct {
				Name string `json:"name"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			pulled = append(pulled, body.Name)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintln(w, `{"status":"success"}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ollama.Close()

	originalWorkspace, originalEndpoint := settings.WorkspaceDir, settings.OllamaEndpoint
	settings.WorkspaceDir, settings.OllamaEndpoint = t.TempDir(), ollama.URL
	t.Cleanup(func() {
		settings.WorkspaceDir, settings.OllamaEndpoint = originalWorkspace, originalEndpoint
	})

	limits := map[string]*ModelLimits{}
	for _, m := range models {
		limits[m] = &ModelLimits{MaxToken: 131072, MaxOutput: 32768}
	}
	if err := saveWorkspaceConfig(&trustantConfig{
		Provider: "ollama",
		BaseURL:  "http://localhost:11434/v1",
		APIKey:   "dummy",
		Models:   limits,
		Pi:       &piConfig{Default: models[0]},
		Git:      &GitConfig{},
	}); err != nil {
		t.Fatalf("save test configuration: %s", err)
	}

	response := httptest.NewRecorder()
	handleConfigure(response, httptest.NewRequest(http.MethodGet, "/api/configure", nil))
	return response.Body.String(), pulled
}

func TestConfigurePullsOnlyMissingOllamaModels(t *testing.T) {
	tags := `{"models":[{"name":"present:cloud"}]}`
	body, pulled := configureOllamaPullFixture(t, tags, http.StatusOK, "present:cloud", "missing:cloud")

	if len(pulled) != 1 || pulled[0] != "missing:cloud" {
		t.Fatalf("expected only the missing model to be pulled, got %v", pulled)
	}
	if !strings.Contains(body, "OK: present:cloud already installed") {
		t.Fatalf("installed model was not reported as such: %q", body)
	}
	if !strings.Contains(body, "OK: missing:cloud pulled") {
		t.Fatalf("missing model was not pulled: %q", body)
	}
}

func TestConfigurePullsEverythingWhenTagsUnavailable(t *testing.T) {
	body, pulled := configureOllamaPullFixture(t, `{}`, http.StatusInternalServerError, "one:cloud", "two:cloud")

	if len(pulled) != 2 {
		t.Fatalf("a /api/tags failure must fall back to pulling every model, got %v", pulled)
	}
	if !strings.Contains(body, "Could not list installed models") {
		t.Fatalf("fail-open fallback was not reported: %q", body)
	}
}

func TestConfigureTreatsLatestSuffixAsInstalled(t *testing.T) {
	tags := `{"models":[{"name":"foo:latest"}]}`
	_, pulled := configureOllamaPullFixture(t, tags, http.StatusOK, "foo")

	if len(pulled) != 0 {
		t.Fatalf("a model reported as foo:latest must satisfy a configured \"foo\", got %v", pulled)
	}
}

// The built-in Ollama lists every installed model next to the catalog, so a
// model pulled by hand shows in Configure; a selected instance and an own-host
// Ollama are left to /api/discover-models.
func TestMergeLocalOllamaModels(t *testing.T) {
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"glm-5.3:cloud"},{"name":"deepseek-r1:7b"},{"name":"qwen3:latest"},{"name":"phi4:latest"}]}`)
		case "/api/show":
			var req struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Model != "deepseek-r1:7b" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"model_info":{"general.architecture":"qwen2","qwen2.context_length":131072}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ollama.Close()
	original := settings.OllamaEndpoint
	settings.OllamaEndpoint = ollama.URL
	t.Cleanup(func() { settings.OllamaEndpoint = original })

	cfg := &trustantConfig{
		Provider: "ollama",
		BaseURL:  "http://localhost:11434/v1",
		Models: map[string]*ModelLimits{
			"glm-5.3:cloud": {MaxInput: 200000},
			"qwen3":         {MaxInput: 1},
		},
	}
	mergeLocalOllamaModels(cfg)
	if len(cfg.Models) != 4 {
		t.Fatalf("want 4 models, got %v", cfg.Models)
	}
	if m := cfg.Models["deepseek-r1:7b"]; m == nil || m.MaxToken != 131072 || m.MaxOutput != 0 || m.LimitsSource["maxToken"] != "provider" {
		t.Fatalf("deepseek-r1:7b not merged with its /api/show context: %+v", m)
	}
	if m := cfg.Models["phi4:latest"]; m == nil || m.MaxToken != 0 || m.MaxOutput != 0 || m.LimitsSource != nil {
		t.Fatalf("a model without a reported size must be stored without limits (Pi defaults apply): %+v", m)
	}
	if cfg.Models["glm-5.3:cloud"].MaxInput != 200000 {
		t.Fatalf("catalog limits were overwritten")
	}

	own := &trustantConfig{Provider: "ollama", BaseURL: "http://192.168.1.232:11434/v1", Models: map[string]*ModelLimits{}}
	mergeLocalOllamaModels(own)
	if len(own.Models) != 0 {
		t.Fatalf("own-host config must not be touched: %v", own.Models)
	}
	other := &trustantConfig{Provider: "private", BaseURL: "http://localhost:11434/v1"}
	mergeLocalOllamaModels(other)
	if len(other.Models) != 0 {
		t.Fatalf("a non-Ollama provider must not be touched: %v", other.Models)
	}
}

// Ollama answers /api/pull with 200 and reports later failures in the stream.
func TestPullOllamaModelOutcomes(t *testing.T) {
	cases := []struct{ name, stream, want string }{
		{"success", "{\"status\":\"pulling manifest\"}\n{\"status\":\"success\"}\n", ""},
		{"error in the stream", "{\"status\":\"pulling manifest\"}\n{\"error\":\"file does not exist\"}\n", "file does not exist"},
		{"ended early", "{\"status\":\"pulling manifest\"}\n{\"status\":\"downloading\",\"completed\":10}\n", "before it was complete"},
		{"empty", "", "before it was complete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tc.stream) }))
			defer server.Close()
			err := pullOllamaModel(context.Background(), server.URL, "m")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The limit is on silence: a pull that keeps reporting may take any time.
func TestPullOllamaModelIdleTimeout(t *testing.T) {
	original := ollamaPullIdleTimeout
	ollamaPullIdleTimeout = 400 * time.Millisecond
	t.Cleanup(func() { ollamaPullIdleTimeout = original })
	t.Setenv(timeouts.FactorEnv, "1")

	pull := func(ctx context.Context, messages int, stall bool) error {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			for i := 0; i < messages; i++ {
				fmt.Fprintln(w, `{"status":"downloading"}`)
				w.(http.Flusher).Flush()
				time.Sleep(100 * time.Millisecond)
			}
			if stall {
				<-r.Context().Done()
				return
			}
			fmt.Fprintln(w, `{"status":"success"}`)
		}))
		defer server.Close()
		return pullOllamaModel(ctx, server.URL, "m")
	}

	if err := pull(context.Background(), 8, false); err != nil {
		t.Fatalf("a slow pull that keeps reporting failed: %s", err)
	}
	if err := pull(context.Background(), 1, true); err == nil || !strings.Contains(err.Error(), "no progress") {
		t.Fatalf("stalled pull: err = %v, want the idle limit", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := pull(ctx, 1, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled pull: err = %v, want context.Canceled", err)
	}
}

func TestDiscoveredModelLimits(t *testing.T) {
	cases := []struct {
		name        string
		item        string
		ctx, maxOut int
	}{
		{"id only", `{"id":"glm-5.3","object":"model"}`, 0, 0},
		{"OpenRouter", `{"id":"a","context_length":200000,"top_provider":{"context_length":163840,"max_completion_tokens":65536}}`, 200000, 65536},
		{"vLLM", `{"id":"a","max_model_len":32768}`, 32768, 0},
		{"Groq", `{"id":"a","context_window":131072,"max_completion_tokens":32768}`, 131072, 32768},
		{"Mistral", `{"id":"a","max_context_length":128000}`, 128000, 0},
		{"Gemini-like", `{"id":"a","inputTokenLimit":1048576,"outputTokenLimit":65536}`, 1048576, 65536},
		{"numeric string", `{"id":"a","context_length":"262144"}`, 262144, 0},
		{"invalid values", `{"id":"a","context_length":-1,"max_model_len":1.5,"context_window":99999999999,"max_output_tokens":"lots"}`, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var item map[string]any
			if err := json.Unmarshal([]byte(tc.item), &item); err != nil {
				t.Fatal(err)
			}
			ctx, maxOut := discoveredModelLimits(item)
			if ctx != tc.ctx || maxOut != tc.maxOut {
				t.Fatalf("discoveredModelLimits(%s) = %d, %d; want %d, %d", tc.item, ctx, maxOut, tc.ctx, tc.maxOut)
			}
		})
	}
}
