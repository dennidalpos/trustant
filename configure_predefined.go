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
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Predefined environment variables. These live on their own endpoint rather
// than riding POST /api/configuration because that handler runs a model
// connectivity probe on every call and the Configure page navigates away when
// it succeeds — editing a variable must do neither. See spec/2a-config.md.

// predefinedEnvNamePattern is what a shell and a .env file will accept.
var predefinedEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// maxPredefinedEnvVars stops the config file being used as a data store.
const maxPredefinedEnvVars = 256

// PredefinedEnvVar is one name/value pair as exchanged with the frontend. The
// list form keeps the order stable for rendering; storage is a map.
type PredefinedEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// App names the producing app when the value comes from a .env.shared
	// declaration rather than being typed by hand. Read-only in the UI, and
	// protected from POST: it is derived state.
	App string `json:"app,omitempty"`
}

func handlePredefinedEnv(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleGetPredefinedEnv(w, r)
	case http.MethodPost:
		handlePostPredefinedEnv(w, r)
	case http.MethodDelete:
		handleDeletePredefinedEnv(w, r)
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost, http.MethodDelete)
	}
}

// handleDeletePredefinedEnv removes ONE pool variable by name, from the
// development pool and from every per-host production pool, whether it is
// app-produced or typed by hand.
//
// This is the only way to drop an app-produced entry. handlePostPredefinedEnv
// deliberately carries those over, because it receives the whole set and a
// stale tab must not be able to silently drop a live export. Naming one
// variable makes the intent explicit, which is what makes the removal safe
// here and unsafe there — so that carry-over stays exactly as it is.
//
// Removing a name that is not in the pool is success: the button is idempotent
// and a double-click is not an error.
func handleDeletePredefinedEnv(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.Error(w, "Variable name is required", http.StatusBadRequest)
		return
	}

	var removed int
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		removed = removeSharedPoolVar(wsCfg, name)
		if removed == 0 {
			return errWorkspaceConfigUnchanged
		}
		return nil
	}); err != nil {
		http.Error(w, "Failed to save configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "deleted", "removed": removed})
}

// handleGetPredefinedEnv returns the merged set, sorted by name so the table
// renders in a stable order.
func handleGetPredefinedEnv(w http.ResponseWriter, _ *http.Request) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		http.Error(w, "Failed to read configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	names := make([]string, 0, len(cfg.PredefinedEnv))
	for name := range cfg.PredefinedEnv {
		names = append(names, name)
	}
	sort.Strings(names)
	vars := make([]PredefinedEnvVar, 0, len(names))
	for _, name := range names {
		v := PredefinedEnvVar{Name: name, Value: cfg.PredefinedEnv[name]}
		// The frontend needs to know which rows it may not edit: an app-produced
		// value is derived from that app's .env.shared and is replaced on the
		// next refresh, so editing it here would silently do nothing.
		if app, ok := sharedProducerOf(name, cfg.Apps); ok {
			v.App = app
		}
		vars = append(vars, v)
	}

	// The production pool, grouped host → producing app, so the Configure card
	// can show which cluster and which app each value belongs to. Ownership is
	// the map key here, never a name prefix.
	production := make(map[string]map[string][]PredefinedEnvVar)
	for host, apps := range cfg.SharedProduction {
		production[host] = make(map[string][]PredefinedEnvVar)
		for app, pool := range apps {
			appNames := make([]string, 0, len(pool))
			for name := range pool {
				appNames = append(appNames, name)
			}
			sort.Strings(appNames)
			appVars := make([]PredefinedEnvVar, 0, len(appNames))
			for _, name := range appNames {
				appVars = append(appVars, PredefinedEnvVar{Name: name, Value: pool[name], App: app})
			}
			production[host][app] = appVars
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"vars":       vars,
		"production": production,
	})
}

// handlePostPredefinedEnv replaces the whole set. It touches only
// PredefinedEnv on the workspace config, so nothing else in the file moves.
func handlePostPredefinedEnv(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Vars []PredefinedEnvVar `json:"vars"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(request.Vars) > maxPredefinedEnvVars {
		http.Error(
			w,
			fmt.Sprintf("Too many predefined variables: %d exceeds the limit of %d", len(request.Vars), maxPredefinedEnvVars),
			http.StatusBadRequest,
		)
		return
	}
	predefined := make(map[string]string)
	for i, v := range request.Vars {
		name := strings.TrimSpace(v.Name)
		// A row with neither a name nor a value is "not filled in yet"; drop it
		// rather than failing the save the user just asked for. With a value it
		// is refused: dropping it would lose what the user typed.
		if name == "" {
			if strings.TrimSpace(v.Value) != "" {
				http.Error(w, namelessVariableError(i), http.StatusBadRequest)
				return
			}
			continue
		}
		if !predefinedEnvNamePattern.MatchString(name) {
			http.Error(w, "Invalid variable name: "+name, http.StatusBadRequest)
			return
		}
		if _, exists := predefined[name]; exists {
			http.Error(w, "Duplicate variable name: "+name, http.StatusBadRequest)
			return
		}
		// An empty value is allowed: it records the name as predefined without
		// yet having something to offer, and will not satisfy a required key.
		predefined[name] = v.Value
	}

	base, err := loadBaseConfig()
	if err != nil {
		http.Error(w, "Failed to read configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		// App-produced values are derived from a .env.shared and are refreshed on
		// every launch. The page renders them read-only, but it posts the whole set,
		// so carry them over verbatim rather than letting a stale tab drop or
		// rewrite one — the edit would be silently undone by the next refresh
		// anyway, and dropping one would break a consumer until then.
		apps := mergeConfigs(base, wsCfg).Apps
		for name, value := range wsCfg.PredefinedEnv {
			if _, ok := sharedProducerOf(name, apps); ok {
				predefined[name] = value
			}
		}

		if len(predefined) == 0 {
			wsCfg.PredefinedEnv = nil
		} else {
			wsCfg.PredefinedEnv = predefined
		}
		return nil
	}); err != nil {
		http.Error(w, "Failed to save configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "saved", "count": len(predefined)})
}

// defaultEnvFileName is an OPTIONAL palette seed in the process working
// directory, next to the mandatory .env. The two are unrelated: .env is server
// configuration read by loadEnv, this one only pre-fills the predefined_env
// palette the user sees on the Configure page.
const defaultEnvFileName = ".env.default"

// importDefaultPredefinedEnv folds ./.env.default into predefined_env, adding
// only names that are not already present. Keeping existing values makes the
// import idempotent: it runs on every start and must never clobber an edit the
// user made on the Configure page.
func importDefaultPredefinedEnv() error {
	if _, statErr := os.Stat(defaultEnvFileName); statErr != nil {
		if os.IsNotExist(statErr) {
			return nil
		}
		return fmt.Errorf("failed to stat %s: %w", defaultEnvFileName, statErr)
	}

	parsed := parseEnvFile(defaultEnvFileName)
	if len(parsed) == 0 {
		log.Printf("  %s has no variables to import", defaultEnvFileName)
		return nil
	}

	// Sorted so a truncated import at the cap is deterministic rather than
	// dependent on map iteration order.
	names := make([]string, 0, len(parsed))
	for name := range parsed {
		names = append(names, name)
	}
	sort.Strings(names)

	added := make([]string, 0, len(names))
	dropped := 0
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		for _, name := range names {
			if !predefinedEnvNamePattern.MatchString(name) {
				log.Printf("  Skipping invalid variable name in %s: %s", defaultEnvFileName, name)
				continue
			}
			// Present with an empty value is a deliberate "recorded, no value yet"
			// state (spec/2a-config.md); it counts as present and is kept.
			if _, exists := wsCfg.PredefinedEnv[name]; exists {
				continue
			}
			if len(wsCfg.PredefinedEnv) >= maxPredefinedEnvVars {
				dropped++
				continue
			}
			if wsCfg.PredefinedEnv == nil {
				wsCfg.PredefinedEnv = make(map[string]string)
			}
			wsCfg.PredefinedEnv[name] = parsed[name]
			added = append(added, name)
		}
		if dropped > 0 {
			log.Printf("  Dropped %d variable(s) from %s: predefined_env is at its limit of %d",
				dropped, defaultEnvFileName, maxPredefinedEnvVars)
		}
		if len(added) == 0 {
			// Nothing new: do not write, or the config file churns on every restart.
			return errWorkspaceConfigUnchanged
		}
		return nil
	}); err != nil {
		return fmt.Errorf("failed to save configuration: %w", err)
	}
	if len(added) == 0 {
		return nil
	}
	// Names only. Values may be credentials.
	log.Printf("  Imported %d variable(s) from %s: %s", len(added), defaultEnvFileName, strings.Join(added, ", "))
	return nil
}
