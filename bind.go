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

// Importing variables from the shared pool (spec/19-import.md).
//
// The counterpart of shared.go. That file is the EXPORT side: an app publishes
// its own service secrets into the workspace pool under `<APP>__<NAME>`. This
// file is the IMPORT side: an app declares, in .env.dist, which pool variables
// fill its own variables.
//
// .env.dist is a source file here, not a generated one. Its value field — which
// the old parser discarded — carries the matching pattern:
//
//	DATABASE_PASSWORD=                 exact:    pool entry named DATABASE_PASSWORD
//	EXT_POSTGRESQLURL=*__POSTGRESDB    wildcard: any pool entry matching that shape
//
// A value starting with `?` declares a variable of the app's own instead
// (env_defaults.go):
//
//	GREETING=?hello                    default:  not an import, starts as "hello"
//	OPTIONAL=?                         optional: empty by default, never asked for
//
// An empty pattern is the pre-existing meaning of every .env.dist ever written,
// so old files keep resolving exactly as they did.
//
// Reading the declarations and resolving them against the pool is in
// configure_appenv.go; this file saves the answers and serves /api/imports.

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
	"github.com/trustant/trustant/internal/workfiles"
)

// writeEnvDistBindings serializes the declarations back, one per line, in the
// order given. Unlike the generator it replaces, this preserves the pattern:
// the file is what the user wrote in the Import tab.
//
// An empty set removes the file rather than committing a zero-byte one — an app
// that imports nothing declares no contract. Reports whether anything changed so
// the caller can skip the commit.
func writeEnvDistBindings(path string, bindings []EnvBinding) (bool, error) {
	if len(bindings) == 0 {
		if _, err := os.Stat(path); err != nil {
			return false, nil
		}
		if err := os.Remove(path); err != nil {
			return false, err
		}
		return true, nil
	}

	for _, b := range bindings {
		if err := envsafe.CheckEnvField("import name", b.Name); err != nil {
			return false, err
		}
		if err := envsafe.CheckEnvField("import pattern", b.Pattern); err != nil {
			return false, err
		}
	}
	var sb strings.Builder
	for _, b := range bindings {
		sb.WriteString(b.line())
		sb.WriteString("\n")
	}
	return writeEnvDist(path, sb.String())
}

// writeEnvDist writes the file unless it already has that content.
func writeEnvDist(path, content string) (bool, error) {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return false, nil
	}
	if err := workfiles.WriteFileNoFollow(path, []byte(content), 0644); err != nil {
		return false, err
	}
	return true, nil
}

// applyImportChoices records the user's answers from the popup. A choice naming
// a pool entry stores the entry name so the binding keeps tracking it; a choice
// carrying a literal value stores the value.
//
// Validation is total, like #227's save path: one bad row writes nothing. A
// partial apply would launch the app with some variables bound and others not,
// which is the state this whole feature exists to prevent.
//
// production selects the publish side: choices are validated against host's
// production pool and written to apps.<name>.production.
func applyImportChoices(appName string, choices map[string]string, literals map[string]string, production bool, host string) error {
	// The answers become .env lines: a name or value the env writers refuse
	// would be saved here and then break every later .env regeneration, with
	// the env editor unable to remove it. Server-supplied names are never
	// imports, as in saveImportBindings.
	for _, answers := range []map[string]string{choices, literals} {
		for name, value := range answers {
			if err := envsafe.CheckEnvName(name); err != nil {
				return err
			}
			if isEnvDistFixedKey(name) || isServiceRuntimeEnvKey(name) {
				return fmt.Errorf("%q is supplied by the server and cannot be imported", name)
			}
			if err := envsafe.CheckEnvField("value of "+name, value); err != nil {
				return err
			}
		}
	}
	base, err := loadBaseConfig()
	if err != nil {
		return err
	}
	return updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		cfg := mergeConfigs(base, wsCfg)
		pool := cfg.PredefinedEnv
		if production {
			if sharedHostKey(host) == "" {
				return fmt.Errorf("a production choice needs the target host")
			}
			pool = productionPool(cfg, host)
		}
		for _, source := range choices {
			if strings.TrimSpace(source) == "" {
				continue
			}
			if _, ok := pool[source]; !ok {
				if production {
					return fmt.Errorf("shared variable %q does not exist on %s", source, sharedHostKey(host))
				}
				return fmt.Errorf("shared variable %q does not exist", source)
			}
		}

		appCfg := wsCfg.ensureApp(appName)
		if appCfg.Development == nil {
			appCfg.Development = make(map[string]string)
		}
		if appCfg.Production == nil {
			appCfg.Production = make(map[string]string)
		}
		target := appCfg.Development
		if production {
			target = appCfg.Production
		}

		// The reference IS the value, so choosing a producer and typing a literal are
		// the same write. A literal simply replaces the reference, which is how an
		// override stops tracking the pool.
		for name, source := range choices {
			source = strings.TrimSpace(source)
			if source == "" {
				continue
			}
			target[name] = importRef(source)
		}
		for name, value := range literals {
			if strings.TrimSpace(value) == "" {
				continue
			}
			target[name] = value
		}
		return nil
	})
}

// --- HTTP ------------------------------------------------------------------

// handleImports dispatches /api/imports/<app>.
//
//	GET  — the app's declarations plus their current resolution, for the Import
//	       tab and for the launch popup.
//	POST — either a full rewrite of .env.dist (the Import tab's Save), or the
//	       user's answers from the launch popup.
func handleImports(w http.ResponseWriter, r *http.Request) {
	app := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/imports"), "/")
	if !apprepo.NamePattern.MatchString(app) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}

	// ?mode=production&host=<apihost> is the publish popup: the same rows,
	// resolved against that host's production pool.
	if r.URL.Query().Get("mode") == "production" {
		host := r.URL.Query().Get("host")
		if host == "" {
			if cfg, err := loadTrustantConfig(); err == nil && cfg.Apps[app] != nil {
				host = cfg.Apps[app].Production["OPS_APIHOST"]
			}
		}
		if sharedHostKey(host) == "" {
			httpjson.WriteError(w, http.StatusBadRequest, "No production host configured")
			return
		}
		switch r.Method {
		case http.MethodGet:
			handleProductionImportsGet(w, app, host)
		case http.MethodPost:
			handleProductionImportsSave(w, r, app, host)
		default:
			httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPost)
		}
		return
	}

	switch r.Method {
	case http.MethodGet:
		handleImportsGet(w, app, r.URL.Query().Get("suggestions") == "1")
	case http.MethodPost:
		handleImportsSave(w, r, app)
	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func handleImportsGet(w http.ResponseWriter, app string, includeSuggestions bool) {
	writeImports(w, app, includeSuggestions, "")
}

// writeImports answers with the imports of app, and warning when it is not empty.
func writeImports(w http.ResponseWriter, app string, includeSuggestions bool, warning string) {
	resolutions, err := resolveImports(app)
	if err != nil {
		httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	cfg, err := loadTrustantConfig()
	if err != nil {
		httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if includeSuggestions {
		w.Header().Set("Cache-Control", "no-store")
		httpjson.Write(w, map[string]importSuggestions{"suggestions": importOllamaSuggestions(cfg, resolutions)})
		return
	}
	poolNames := make([]string, 0, len(cfg.PredefinedEnv))
	for name := range cfg.PredefinedEnv {
		poolNames = append(poolNames, name)
	}
	sort.Strings(poolNames)

	// The Import tab edits the imports; the defaults belong to the env editor.
	bindings := []EnvBinding{}
	for _, b := range readAppEnvDistBindings(app) {
		if !b.HasDefault {
			bindings = append(bindings, b)
		}
	}
	if resolutions == nil {
		resolutions = []ImportResolution{}
	}

	result := map[string]interface{}{
		"app":         app,
		"bindings":    bindings,
		"resolutions": resolutions,
		"pool":        poolNames,
	}
	if warning != "" {
		result["warning"] = warning
	}
	w.Header().Set("Content-Type", "application/json")
	httpjson.Write(w, result)
}

type importSuggestions struct {
	BaseURL string   `json:"baseURL,omitempty"`
	Models  []string `json:"models,omitempty"`
}

func importOllamaSuggestions(cfg *trustantConfig, rows []ImportResolution) importSuggestions {
	var needsURL, needsModel bool
	for _, row := range rows {
		needsURL = needsURL || row.Pending && row.Name == "AI_BASE_URL"
		needsModel = needsModel || row.Pending && row.Name == "AI_CHAT_MODEL"
	}
	if !needsURL && !needsModel {
		return importSuggestions{}
	}
	if cfg.Provider != "ollama" {
		return importProviderSuggestions(cfg, needsModel)
	}

	root, _ := resolveOllamaRoot(cfg)
	endpoint, err := url.Parse(root)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return importSuggestions{}
	}
	client := &http.Client{
		Timeout: timeouts.Scaled(8 * time.Second),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	names, err := ollamaModelNames(root, client)
	if err != nil {
		return importSuggestions{}
	}
	suggestions := importSuggestions{BaseURL: piBaseURL(cfg)}
	if needsModel {
		suggestions.Models = uniqueModelNames(names)
	}
	return suggestions
}

// importProviderSuggestions covers every non-Ollama provider: the configured
// base URL, and the models the provider lists at <base>/models (queried with
// the configured key, which is never returned) merged with the models saved in
// the configuration. A provider that cannot be reached still yields the saved
// models, so the menu is never emptier than Configure.
func importProviderSuggestions(cfg *trustantConfig, needsModel bool) importSuggestions {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	endpoint, err := url.Parse(baseURL)
	if baseURL == "" || err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return importSuggestions{}
	}
	suggestions := importSuggestions{BaseURL: baseURL}
	if !needsModel {
		return suggestions
	}

	var names []string
	for name, limits := range cfg.Models {
		if limits != nil && limits.Enabled != nil && !*limits.Enabled {
			continue
		}
		names = append(names, name)
	}
	if cfg.Pi != nil && strings.TrimSpace(cfg.Pi.Default) != "" {
		names = append(names, cfg.Pi.Default)
	}
	names = append(names, providerModelNames(baseURL, cfg.APIKey)...)
	suggestions.Models = uniqueModelNames(names)
	return suggestions
}

// providerModelNames lists <baseURL>/models of an OpenAI-compatible provider.
// Any failure returns nil: suggestions are a convenience, never an error.
func providerModelNames(baseURL, apiKey string) []string {
	client := &http.Client{
		Timeout: timeouts.Scaled(8 * time.Second),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest(http.MethodGet, baseURL+"/models", nil)
	if err != nil {
		return nil
	}
	if key := strings.TrimSpace(apiKey); key != "" && key != "dummy" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil
	}
	names := make([]string, 0, len(payload.Data))
	for _, m := range payload.Data {
		names = append(names, m.ID)
	}
	return names
}

// uniqueModelNames trims, sorts and de-duplicates model names, treating
// "foo" and "foo:latest" as the same model.
func uniqueModelNames(names []string) []string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	seen := make(map[string]bool, len(sorted))
	var out []string
	for _, name := range sorted {
		name = strings.TrimSpace(name)
		key := normalizeOllamaModelName(name)
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	return out
}

func handleProductionImportsGet(w http.ResponseWriter, app, host string) {
	resolutions, err := resolveProductionImports(app, host)
	if err != nil {
		httpjson.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if resolutions == nil {
		resolutions = []ImportResolution{}
	}
	w.Header().Set("Content-Type", "application/json")
	httpjson.Write(w, map[string]interface{}{
		"app":         app,
		"host":        sharedHostKey(host),
		"resolutions": resolutions,
	})
}

// handleProductionImportsSave records the publish popup's answers into
// apps.<name>.production. .env.dist is never rewritten from here.
func handleProductionImportsSave(w http.ResponseWriter, r *http.Request, app, host string) {
	var req importsSaveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpjson.WriteError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if len(req.Choices) > 0 || len(req.Values) > 0 {
		if err := applyImportChoices(app, req.Choices, req.Values, true, host); err != nil {
			httpjson.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	handleProductionImportsGet(w, app, host)
}

// importsSaveRequest carries either side of the POST. `bindings` rewrites
// .env.dist wholesale, like the Export picker: a row the user removed must
// disappear, which a merge could not express. `choices` and `values` carry the
// launch popup's answers.
type importsSaveRequest struct {
	Bindings *[]EnvBinding     `json:"bindings"`
	Choices  map[string]string `json:"choices"`
	Values   map[string]string `json:"values"`
}

func handleImportsSave(w http.ResponseWriter, r *http.Request, app string) {
	var req importsSaveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpjson.WriteError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.Bindings != nil {
		if err := saveImportBindings(app, *req.Bindings); err != nil {
			httpjson.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	warning := ""
	if len(req.Choices) > 0 || len(req.Values) > 0 {
		if err := applyImportChoices(app, req.Choices, req.Values, false, ""); err != nil {
			httpjson.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		// The app's .env must reflect the new values straight away: the popup is
		// shown mid-launch, and the launch continues from the config.
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to regenerate env files for %s: %s", app, err)
		}
		warning = redeployWithNewVariables(app)
	}

	writeImports(w, app, false, warning)
}

// saveImportBindings validates and writes .env.dist. Validation is total: one
// bad row writes nothing, so a partial save can never leave .env and .env.dist
// overlapping — the disjunction is what makes each variable live in exactly one
// of the two.
func saveImportBindings(app string, bindings []EnvBinding) error {
	cfg, err := loadTrustantConfig()
	if err != nil {
		return err
	}
	appCfg := cfg.Apps[app]
	declared := make(map[string]bool)
	// The tab does not show the variables with a default, so it cannot mean to
	// delete them.
	defaults := make(map[string]bool)
	var kept []EnvBinding
	for _, b := range readAppEnvDistBindings(app) {
		if b.HasDefault {
			defaults[b.Name] = true
			kept = append(kept, b)
			continue
		}
		declared[b.Name] = true
	}

	seen := make(map[string]bool)
	cleaned := make([]EnvBinding, 0, len(bindings))
	for _, b := range bindings {
		name := strings.TrimSpace(b.Name)
		if name == "" {
			continue
		}
		if !envsafe.NamePattern.MatchString(name) {
			return fmt.Errorf("invalid variable name %q", name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate variable %q", name)
		}
		if isEnvDistFixedKey(name) || isServiceRuntimeEnvKey(name) {
			return fmt.Errorf("%q is supplied by the server and cannot be imported", name)
		}
		if defaults[name] {
			return fmt.Errorf("%q has a default value in this app's environment — remove it there first", name)
		}
		if strings.HasPrefix(strings.TrimSpace(b.Pattern), "?") {
			return fmt.Errorf("%q: a default value is set in the environment editor, not here", name)
		}
		// The disjunction. A name that already has a value is owned by the env
		// editor; importing it too would give one variable two sources. An
		// import the popup already resolved is not such a conflict: its value is
		// the answer to this declaration, and the tab posts every row back.
		if appCfg != nil && !declared[name] && strings.TrimSpace(appCfg.Development[name]) != "" {
			if _, isRef := importRefTarget(appCfg.Development[name]); !isRef {
				return fmt.Errorf("%q already has a value in this app's environment — remove it there first", name)
			}
		}
		if err := envsafe.CheckEnvField("import pattern of "+name, b.Pattern); err != nil {
			return err
		}
		seen[name] = true
		cleaned = append(cleaned, EnvBinding{Name: name, Pattern: strings.TrimSpace(b.Pattern)})
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, app)
	if _, err := os.Stat(workbenchPath); err != nil {
		return fmt.Errorf("application %s has no workbench — launch it once first", app)
	}

	changed, err := writeEnvDistBindings(filepath.Join(workbenchPath, ".env.dist"), append(kept, cleaned...))
	if err != nil {
		return err
	}
	if changed {
		// Committed for the same reason .env.shared is: it is the contract a clone
		// reads to discover what the app needs.
		commitEnvDist(workbenchPath)
	}
	return dropUnmatchedImportChoices(app, cleaned)
}

// dropUnmatchedImportChoices forgets recorded ${{NAME}} choices a rewritten
// pattern no longer selects. Keeping them would silently feed the variable from
// the old producer; without one the launch or publish popup asks again.
func dropUnmatchedImportChoices(app string, bindings []EnvBinding) error {
	return updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		appCfg := wsCfg.Apps[app]
		if appCfg == nil {
			return errWorkspaceConfigUnchanged
		}
		changed := false
		for _, b := range bindings {
			for _, values := range []map[string]string{appCfg.Development, appCfg.Production} {
				if source, isRef := importRefTarget(values[b.Name]); isRef && !matchWildcard(b.target(), source) {
					delete(values, b.Name)
					changed = true
				}
			}
		}
		if !changed {
			return errWorkspaceConfigUnchanged
		}
		return nil
	})
}
