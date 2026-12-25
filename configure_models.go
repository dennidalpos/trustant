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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
)

// modelLimitsEqual reports whether two map[string]*ModelLimits values have
// identical key sets and identical per-model hint blocks. Nil pointers compare
// equal to nil pointers. Used by the preflight migration to detect whether a
// workspace `models` override is just a copy of the base config.
func modelLimitsEqual(a, b map[string]*ModelLimits) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		if av == nil && bv == nil {
			continue
		}
		if av == nil || bv == nil {
			return false
		}
		if av.MaxToken != bv.MaxToken ||
			av.MaxInput != bv.MaxInput ||
			av.MaxOutput != bv.MaxOutput ||
			!boolPtrEqual(av.Reasoning, bv.Reasoning) ||
			!stringPtrMapsEqual(av.ThinkingLevelMap, bv.ThinkingLevelMap) ||
			!boolPtrEqual(av.Enabled, bv.Enabled) ||
			av.Recommended != bv.Recommended ||
			av.Reason != bv.Reason ||
			!stringSlicesEqual(av.Roles, bv.Roles) {
			return false
		}
	}
	return true
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func stringPtrMapsEqual(a, b map[string]*string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, av := range a {
		bv, ok := b[key]
		if !ok {
			return false
		}
		if av == nil || bv == nil {
			if av != nil || bv != nil {
				return false
			}
			continue
		}
		if *av != *bv {
			return false
		}
	}
	return true
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var modelParamSizePattern = regexp.MustCompile(`(?i)(^|[/:_-])([0-9]+(?:\.[0-9]+)?)b($|[/:_-])`)

func modelHasRole(limits *ModelLimits, roles ...string) bool {
	if limits == nil {
		return false
	}
	for _, got := range limits.Roles {
		got = strings.ToLower(strings.TrimSpace(got))
		for _, want := range roles {
			if got == strings.ToLower(want) {
				return true
			}
		}
	}
	return false
}

func modelAllowedForPi(modelID string, limits *ModelLimits) (bool, string) {
	name := strings.ToLower(strings.TrimSpace(modelID))
	if name == "" {
		return false, "model id is empty"
	}
	if limits != nil && limits.Enabled != nil && !*limits.Enabled {
		reason := strings.TrimSpace(limits.Reason)
		if reason == "" {
			reason = "disabled by model catalog"
		}
		return false, reason
	}
	if modelHasRole(limits, "embedding", "embed", "rerank", "vector") {
		return false, "not a chat/coding model"
	}
	// Catalogs may still use the historical "opencode" role. It describes model
	// capability rather than a runtime dependency, so accept it during the Pi
	// cutover while all newly emitted configuration remains Pi-native.
	if modelHasRole(limits, "opencode", "agent", "coding", "chat") {
		return true, ""
	}

	blockedNameParts := []string{
		"embedding",
		"embed-text",
		"nomic-embed",
		"gte-",
		"bge-",
		"rerank",
		"whisper",
		"tts",
		"vision",
		"audio",
	}
	for _, part := range blockedNameParts {
		if strings.Contains(name, part) {
			return false, "not suitable for Pi agent work"
		}
	}

	// Size rules: the only ones the user may lift with "use anyway".
	allowSmall := limits != nil && limits.AllowSmall
	for _, part := range []string{"/tiny:", "/small:", "flash:e4b"} {
		if strings.Contains(name, part) && !allowSmall {
			return false, "not suitable for Pi agent work"
		}
	}
	if match := modelParamSizePattern.FindStringSubmatch(name); len(match) >= 3 {
		params, err := strconv.ParseFloat(match[2], 64)
		if err == nil && params > 0 && params < 20 && !allowSmall {
			return false, "model is below the recommended 20B minimum for Pi agent work"
		}
	}

	return true, ""
}

func validatePiModelSelection(cfg *trustantConfig) error {
	if cfg == nil {
		return nil
	}
	models := cfg.Models
	defaultModel := ""
	if cfg.Pi != nil {
		defaultModel = strings.TrimSpace(cfg.Pi.Default)
	}

	// The own-host Ollama choice intentionally persists an empty model set
	// first; configure.html discovers models in the next step.
	if len(models) == 0 && defaultModel == "" {
		// Sovereign AI is catalog-backed and has no deferred discovery page.
		// Rejecting its empty state here prevents a partial status response or
		// legacy payload from being saved and failing later in testmodel.
		if cfg.Provider == "trustant" {
			return fmt.Errorf("Trustant model catalog is empty")
		}
		return nil
	}
	// Private AI discovers its models in the splash dialog but deliberately
	// leaves pi.default empty: a user-supplied endpoint publishes no metadata
	// saying which model suits coding, so the user picks it on
	// configure.html?setup=1. Models-without-a-default is therefore a valid
	// intermediate state for this provider only.
	if defaultModel == "" && cfg.Provider == "private" {
		return nil
	}
	if defaultModel == "" {
		return fmt.Errorf("pi.default model must be selected")
	}
	limits, ok := models[defaultModel]
	if !ok {
		return fmt.Errorf("pi.default model %q is not in the configured model list", defaultModel)
	}
	if ok, reason := modelAllowedForPi(defaultModel, limits); !ok {
		return fmt.Errorf("pi.default model %q is not allowed: %s", defaultModel, reason)
	}
	return nil
}

// numberWithExtPattern matches a number followed by a size suffix like "480b", "1.7b", "123b"
var numberWithExtPattern = regexp.MustCompile(`^(\d+\.?\d*[a-zA-Z]+)$`)

// modelDisplayName converts a model id to a display name
// Split on "-" and ":", capitalize each part, put numbers with extensions in parentheses
// Example: qwen3-coder:480b-cloud => Qwen3 Coder (480B) Cloud
func modelDisplayName(modelID string) string {
	parts := strings.FieldsFunc(modelID, func(r rune) bool {
		return r == '-' || r == ':'
	})
	var result []string
	for _, p := range parts {
		if numberWithExtPattern.MatchString(p) {
			result = append(result, "("+strings.ToUpper(p)+")")
		} else {
			// Capitalize first letter
			runes := []rune(p)
			if len(runes) > 0 {
				runes[0] = unicode.ToUpper(runes[0])
			}
			result = append(result, string(runes))
		}
	}
	return strings.Join(result, " ")
}

// resolveOllamaRoot returns the HTTP root for talking to Ollama (i.e. the
// base used to build /api/show, /api/pull, /api/tags) and a flag indicating
// whether the user has pointed Trustant at their own remote host.
//
// "Own host" means cfg.BaseURL is set AND its host is neither the in-VM
// embedded Ollama (localhost / 127.0.0.1 / "ollama") at port 11434. In that
// case we return cfg.BaseURL stripped of its /v1 suffix. Otherwise we fall
// back to the OLLAMA_ENDPOINT loaded by preflight.
func resolveOllamaRoot(cfg *trustantConfig) (root string, isOwnHost bool) {
	// A selected Ollama instance (ollama_instances.go) wins over everything,
	// including a localhost URL reached through a tunnel on another port.
	if inst := findOllamaInstance(cfg, cfg.OllamaActive); inst != nil {
		return inst.URL, true
	}
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		return settings.OllamaEndpoint, false
	}
	stripped := strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	parsed, err := url.Parse(stripped)
	if err != nil || parsed.Host == "" {
		return settings.OllamaEndpoint, false
	}
	host := parsed.Hostname()
	switch host {
	case "localhost", "127.0.0.1", "ollama":
		return settings.OllamaEndpoint, false
	}
	return stripped, true
}

// normalizeOllamaModelName collapses the two spellings Ollama uses for the same
// model: a model pulled as "foo" is reported by /api/tags as "foo:latest".
func normalizeOllamaModelName(name string) string {
	return strings.TrimSuffix(strings.TrimSpace(name), ":latest")
}

// installedOllamaModels lists the model names already present on the target
// Ollama endpoint via GET <root>/api/tags. A failure returns a nil set and a
// non-nil error: callers fall back to pulling everything rather than silently
// skipping an install that never happened.
func installedOllamaModels(root string) (map[string]bool, error) {
	names, err := ollamaModelNames(root, &http.Client{Timeout: timeouts.Scaled(30 * time.Second)})
	if err != nil {
		return nil, err
	}
	installed := make(map[string]bool, len(names)*2)
	for _, name := range names {
		installed[name] = true
		installed[normalizeOllamaModelName(name)] = true
	}
	return installed, nil
}

// ollamaTagsURL builds the /api/tags URL for an Ollama root. The root is the
// endpoint an administrator configured (it may legitimately be another host on
// the LAN), so only its shape is checked: a plain http(s) URL with a host, no
// credentials, query or fragment that could redirect or smuggle the request.
func ollamaTagsURL(root string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(root), "/"))
	if err != nil {
		return "", fmt.Errorf("invalid Ollama endpoint: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", errors.New("invalid Ollama endpoint: use an http or https URL with a host")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("invalid Ollama endpoint: credentials, query and fragment are not allowed")
	}
	return parsed.String() + "/api/tags", nil
}

func ollamaModelNames(root string, client *http.Client) ([]string, error) {
	tagsURL, err := ollamaTagsURL(root)
	if err != nil {
		return nil, err
	}
	resp, err := client.Get(tagsURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(payload.Models))
	for _, m := range payload.Models {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// maxSensibleTokenLimit bounds the sizes read from a provider: a larger value
// is treated as noise, not as a context window or an output budget.
const maxSensibleTokenLimit = 10_000_000

// discoveredContextFields and discoveredOutputFields are the places where
// OpenAI-compatible model lists put a model's limits, in order of preference:
// OpenRouter and Together (context_length, top_provider), vLLM and SGLang
// (max_model_len), Groq (context_window, max_completion_tokens), Mistral
// (max_context_length), LiteLLM-style (max_input_tokens, max_output_tokens),
// Gemini-style (inputTokenLimit, outputTokenLimit) and DeepInfra (metadata).
var (
	discoveredContextFields = [][]string{
		{"context_length"}, {"max_model_len"}, {"context_window"},
		{"max_context_length"}, {"max_input_tokens"}, {"inputTokenLimit"},
		{"top_provider", "context_length"}, {"metadata", "context_length"},
	}
	discoveredOutputFields = [][]string{
		{"max_output_tokens"}, {"max_completion_tokens"}, {"outputTokenLimit"},
		{"top_provider", "max_completion_tokens"},
	}
)

// tokenLimitValue accepts a positive whole number (JSON number or numeric
// string) up to maxSensibleTokenLimit and returns 0 for anything else.
func tokenLimitValue(v any) int {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0
		}
		n = f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		n = f
	default:
		return 0
	}
	if n <= 0 || n > maxSensibleTokenLimit || n != float64(int64(n)) {
		return 0
	}
	return int(n)
}

func firstTokenLimit(item map[string]any, fields [][]string) int {
	for _, path := range fields {
		var cur any = item
		for _, key := range path {
			m, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = m[key]
		}
		if n := tokenLimitValue(cur); n > 0 {
			return n
		}
	}
	return 0
}

// discoveredModelLimits reads the context window and output budget a provider
// reports for one entry of its model list. Zero means "not reported".
func discoveredModelLimits(item map[string]any) (maxToken, maxOutput int) {
	return firstTokenLimit(item, discoveredContextFields), firstTokenLimit(item, discoveredOutputFields)
}

// ollamaContextLength asks Ollama for a model's trained context window
// (POST <root>/api/show, model_info["<architecture>.context_length"]).
func ollamaContextLength(root, model, apiKey string, client *http.Client) int {
	tagsURL, err := ollamaTagsURL(root)
	if err != nil {
		return 0
	}
	showURL := strings.TrimSuffix(tagsURL, "/api/tags") + "/api/show"
	payload, _ := json.Marshal(map[string]string{"model": model})
	req, err := http.NewRequest(http.MethodPost, showURL, bytes.NewReader(payload))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" && apiKey != "dummy" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var show struct {
		ModelInfo map[string]any `json:"model_info"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&show); err != nil {
		return 0
	}
	if arch, ok := show.ModelInfo["general.architecture"].(string); ok && arch != "" {
		if n := tokenLimitValue(show.ModelInfo[arch+".context_length"]); n > 0 {
			return n
		}
	}
	for key, value := range show.ModelInfo {
		if strings.HasSuffix(key, ".context_length") {
			if n := tokenLimitValue(value); n > 0 {
				return n
			}
		}
	}
	return 0
}

// ollamaContextLengths runs ollamaContextLength for several models, four at a
// time, and returns only the models that reported a size.
func ollamaContextLengths(root string, names []string, apiKey string, client *http.Client) map[string]int {
	out := make(map[string]int)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, name := range names {
		wg.Add(1)
		sem <- struct{}{}
		go func(name string) {
			defer wg.Done()
			defer func() { <-sem }()
			if n := ollamaContextLength(root, name, apiKey, client); n > 0 {
				mu.Lock()
				out[name] = n
				mu.Unlock()
			}
		}(name)
	}
	wg.Wait()
	return out
}

// mergeLocalOllamaModels adds every model installed on the built-in Ollama
// (GET <OLLAMA_ENDPOINT>/api/tags) to cfg.Models, so a model pulled by hand is
// offered next to the status.ollama catalog. Catalog entries keep their limits;
// new entries get the Pi defaults. A selected Ollama instance, an own-host
// Ollama and the other providers are untouched (they list models through
// /api/discover-models). A failure is logged and ignored. The Pi policy (the
// "Use anyway" prompt for small models) is applied by the UI, not here.
func mergeLocalOllamaModels(cfg *trustantConfig) {
	if cfg == nil || cfg.Provider != "ollama" {
		return
	}
	root, isOwnHost := resolveOllamaRoot(cfg)
	if isOwnHost || strings.TrimSpace(root) == "" {
		return
	}
	names, err := ollamaModelNames(root, &http.Client{Timeout: 3 * time.Second})
	if err != nil {
		log.Printf("local ollama models: %s/api/tags: %v", root, err)
		return
	}
	have := make(map[string]bool, len(cfg.Models))
	for name := range cfg.Models {
		have[normalizeOllamaModelName(name)] = true
	}
	var added []string
	for _, name := range names {
		if have[normalizeOllamaModelName(name)] {
			continue
		}
		added = append(added, name)
		have[normalizeOllamaModelName(name)] = true
	}
	if len(added) == 0 {
		return
	}
	// The trained context window comes from /api/show; a model that reports
	// none stays without limits and buildPiModels applies the Pi defaults.
	sizes := ollamaContextLengths(root, added, "", &http.Client{Timeout: 3 * time.Second})
	if cfg.Models == nil {
		cfg.Models = map[string]*ModelLimits{}
	}
	for _, name := range added {
		entry := &ModelLimits{}
		if n := sizes[name]; n > 0 {
			entry.MaxToken = n
			entry.LimitsSource = map[string]string{"maxToken": "provider"}
		}
		cfg.Models[name] = entry
	}
}

// ollamaPullIdleTimeout bounds the silence between two progress messages, not
// the whole pull: a large model on a slow line takes longer than any fixed
// total. A variable so tests can shorten it.
var ollamaPullIdleTimeout = 600 * time.Second

// pullOllamaModel pulls one model and returns nil only once Ollama reports
// success. A failure after the first progress message arrives inside the
// stream, under HTTP 200.
func pullOllamaModel(ctx context.Context, root, model string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	limit := timeouts.Scaled(ollamaPullIdleTimeout)
	idle := time.AfterFunc(limit, func() {
		cancel(fmt.Errorf("no progress for %s", limit))
	})
	defer idle.Stop()
	// The transport reports "context canceled"; the cause says why.
	explain := func(err error) error {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}

	reqBody, _ := json.Marshal(map[string]string{"name": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, root+"/api/pull", bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return explain(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := httpjson.ReadUpstreamBody(resp.Body)
		if message := ollamaErrorMessage(string(body)); message != "" {
			return fmt.Errorf("status %d: %s", resp.StatusCode, message)
		}
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	decoder := json.NewDecoder(resp.Body)
	status := ""
	for {
		var progress struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if err := decoder.Decode(&progress); err == io.EOF {
			break
		} else if err != nil {
			return explain(err)
		}
		idle.Reset(limit)
		if progress.Error != "" {
			return errors.New(progress.Error)
		}
		status = progress.Status
	}
	if status != "success" {
		return errors.New("the download ended before it was complete")
	}
	return nil
}
