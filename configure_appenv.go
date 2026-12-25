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
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/workfiles"
)

// EnvVar represents a single environment variable with dev and prod values
type EnvVar struct {
	Name      string `json:"name"`
	DevValue  string `json:"dev_value"`
	ProdValue string `json:"prod_value"`
	Readonly  bool   `json:"readonly,omitempty"`
	Fixed     bool   `json:"fixed,omitempty"`
	// Imported marks a variable whose value comes from the shared pool via a
	// .env.dist binding. The editor renders it with the pull-down below rather
	// than a plain text field, so it can be re-pointed at another producer.
	// See spec/19-import.md.
	Imported bool `json:"imported,omitempty"`
	// Source is the pool entry currently feeding an imported variable, and
	// Matches the pool entries its pattern allows. Both are derived state,
	// ignored on POST.
	Source  string   `json:"source,omitempty"`
	Matches []string `json:"matches,omitempty"`
	// ProdSource and ProdMatches are the same for the production column,
	// resolved against the pool of the app's production OPS_APIHOST only.
	ProdSource  string   `json:"prod_source,omitempty"`
	ProdMatches []string `json:"prod_matches,omitempty"`
	// DevLoaded and ProdLoaded are the values the editor loaded, sent on POST
	// only and optional. An imported cell still equal to its loaded value was
	// not edited, so the stored binding stays even when the pool value behind
	// it changed while the page was open.
	DevLoaded  *string `json:"dev_loaded,omitempty"`
	ProdLoaded *string `json:"prod_loaded,omitempty"`
}

// AppEnvConfig represents the full env configuration for an app
type AppEnvConfig struct {
	Vars     []EnvVar `json:"vars"`
	LocalEnv []string `json:"localenv_keys"`
	// ProdHost is the production apihost the prod_* fields were resolved
	// against; the editor posts production choices for that host.
	ProdHost string `json:"prod_host,omitempty"`
}

// parseEnvFile parses a .env file into a map
func parseEnvFile(path string) map[string]string {
	result := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return result
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			result[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	return result
}

// writeEnvFile writes a map of key-value pairs to a .env file
func writeEnvFile(path string, vars map[string]string, order []string) error {
	for k, v := range vars {
		if err := envsafe.CheckEnvField("variable name", k); err != nil {
			return err
		}
		if err := envsafe.CheckEnvField("value of "+k, v); err != nil {
			return err
		}
	}
	var lines []string
	written := make(map[string]bool)
	for _, k := range order {
		if v, ok := vars[k]; ok {
			lines = append(lines, fmt.Sprintf("%s=%s", k, v))
			written[k] = true
		}
	}
	for k, v := range vars {
		if !written[k] {
			lines = append(lines, fmt.Sprintf("%s=%s", k, v))
		}
	}
	return workfiles.WriteFileNoFollow(path, []byte(strings.Join(lines, "\n")+"\n"), 0600)
}

// isServiceRuntimeEnvKey: MONGODB_URI is legacy (upstream trustant/trustant#230
// removed MongoDB); it stays reserved so a stale value in an app .env is never
// propagated.
func isServiceRuntimeEnvKey(name string) bool {
	return name == "MONGODB_URI"
}

// envDistFixedKeys are the variables the server supplies itself on every launch,
// from the workspace config rather than from anything the user provides. They are
// excluded from .env.dist entirely: listing them would state a requirement the
// user can neither satisfy nor is ever asked to, so they are neither generated
// into the manifest nor treated as required when one already lists them.
var envDistFixedKeys = []string{"OPS_USER", "OPS_PASSWORD", "OPS_APIHOST", "OPS_REPO", "OPS_SKILLS"}

func isEnvDistFixedKey(name string) bool {
	for _, k := range envDistFixedKeys {
		if k == name {
			return true
		}
	}
	return false
}

// generateAppEnvFiles writes .env and .env.production for an app in its
// workbench directory.
func generateAppEnvFiles(appName string) error {
	// appEnvValues refuses such a name too; checked here as well so the path
	// below is visibly built from a single, safe path segment. filepath.IsLocal
	// adds nothing to apprepo.IsSafePathSegment, but CodeQL only recognizes it inline as
	// a path-injection guard (alert 40).
	if !apprepo.IsSafePathSegment(appName) || !filepath.IsLocal(appName) {
		return fmt.Errorf("invalid app name %q", appName)
	}
	devVars, prodVars, err := appEnvValues(appName)
	if err != nil {
		return err
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, appName)

	// An app can be configured before it has ever been launched: a fresh clone
	// exists in the workspace with no workbench checkout, and the missing-variable
	// flow sends the user to the env editor right then. There is nowhere to write
	// yet, and nothing is lost — launch regenerates all three files immediately
	// after cloning workspace → workbench. Treat it as a no-op rather than an
	// error, so saving config for a not-yet-launched app stays clean.
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		return nil
	}

	order := []string{"OPS_USER", "OPS_PASSWORD", "OPS_APIHOST", "OPS_REPO", "OPS_SKILLS"}

	envPath := filepath.Join(workbenchPath, ".env")
	if err := writeEnvFile(envPath, devVars, order); err != nil {
		return fmt.Errorf("failed to write .env: %w", err)
	}

	if len(prodVars) > 0 {
		prodPath := filepath.Join(workbenchPath, ".env.production")
		if err := writeEnvFile(prodPath, prodVars, order); err != nil {
			return fmt.Errorf("failed to write .env.production: %w", err)
		}
	}

	// .env.dist is NOT written here. It is a source file, owned by the Import tab
	// of the Share dialog (spec/19-import.md): it declares which pool variables
	// fill this app's variables, and regenerating it from the config would erase
	// the user's patterns on every launch. The two files are disjoint — .env holds
	// what has a value, .env.dist what is still to be imported.

	return nil
}

// appEnvValues returns the development and production variables of an app,
// filling any declared-but-empty one from the shared pool (see shared.go).
func appEnvValues(appName string) (devVars, prodVars map[string]string, err error) {
	if !apprepo.IsSafePathSegment(appName) {
		return nil, nil, fmt.Errorf("invalid app name %q", appName)
	}
	cfg, err := loadTrustantConfig()
	if err != nil {
		return nil, nil, err
	}
	appCfg := cfg.Apps[appName]
	if appCfg == nil {
		appCfg = &AppConfig{
			Development: make(map[string]string),
			Production:  make(map[string]string),
		}
	}

	// Build development env
	devVars = make(map[string]string)
	devVars["OPS_USER"] = appName
	devVars["OPS_PASSWORD"] = appCfg.Password
	devVars["OPS_APIHOST"] = developmentAPIHost()
	devVars["OPS_REPO"] = apprepo.GetAppRepo(appName)
	devVars["OPS_SKILLS"] = settings.OpsSkills

	// Per-app development overrides (no global env section; predefined_env only
	// fills a name declared here whose value is empty or an import, it never adds
	// one). Service runtime credentials from ops ide login are intentionally not written here: they are
	// injected only into the TruACP/ops process environment at launch time.
	for k, v := range appCfg.Development {
		// The fixed keys are computed above. Configs saved by older versions
		// can hold copies, which would pin a stale apihost or password.
		if isServiceRuntimeEnvKey(k) || isEnvDistFixedKey(k) {
			continue
		}
		// A value of the form ${{NAME}} is a reference to a shared variable, so
		// the app tracks that entry and a rotated credential reaches it rather
		// than a copy frozen in the config (spec/19-import.md). The reference
		// itself is never written to .env — the app gets the value.
		if src, isRef := importRefTarget(v); isRef {
			if shared, ok := cfg.PredefinedEnv[src]; ok && strings.TrimSpace(shared) != "" {
				devVars[k] = shared
			}
			continue
		}
		// Empty-only: a value the user typed always wins, and the pool is never
		// a source of variables the app does not already declare.
		if strings.TrimSpace(v) == "" {
			if shared, ok := cfg.PredefinedEnv[k]; ok && strings.TrimSpace(shared) != "" {
				v = shared
			}
		}
		devVars[k] = v
	}

	// Imports declared in .env.dist are variables too: they are not in the config
	// until the popup resolves them, but an unambiguous one needs no decision and
	// must reach .env all the same.
	for _, b := range readAppEnvDistBindings(appName) {
		if _, ok := devVars[b.Name]; ok {
			continue
		}
		if isEnvDistFixedKey(b.Name) || isServiceRuntimeEnvKey(b.Name) {
			continue
		}
		res := resolveOneImport(b, appCfg.Development, cfg.PredefinedEnv)
		if res.fillable() {
			devVars[b.Name] = res.Value
		}
	}

	// Build production env
	prodVars = make(map[string]string)
	// Production values come from the pool of the app's OWN target host: the
	// same name on another cluster is a different secret.
	prodHost := appCfg.Production["OPS_APIHOST"]
	prodPool := productionPool(cfg, prodHost)
	for k, v := range appCfg.Production {
		if isServiceRuntimeEnvKey(k) {
			continue
		}
		// A ${{NAME}} reference recorded by the publish popup: the app gets the
		// host's value, never the reference itself.
		if src, isRef := importRefTarget(v); isRef {
			if shared, ok := prodPool[src]; ok && strings.TrimSpace(shared) != "" {
				prodVars[k] = shared
			}
			continue
		}
		if strings.TrimSpace(v) == "" {
			if shared, ok := prodPool[k]; ok && strings.TrimSpace(shared) != "" {
				v = shared
			}
		}
		prodVars[k] = v
	}

	// Imports reach production too: .env.dist bindings and development ${{ref}}
	// choices, resolved against the target host's pool (spec/19-import.md).
	if sharedHostKey(prodHost) != "" {
		for _, res := range resolveProductionImportsFrom(cfg, appName, prodHost) {
			if v, set := prodVars[res.Name]; set && strings.TrimSpace(v) != "" {
				continue
			}
			if res.fillable() {
				prodVars[res.Name] = res.Value
			}
		}
	}

	return devVars, prodVars, nil
}

// regenerateAllAppEnvFiles regenerates .env files for all apps that have a workbench
func regenerateAllAppEnvFiles() {
	cfg, err := loadTrustantConfig()
	if err != nil {
		log.Printf("Warning: failed to load config for env regeneration: %s", err)
		return
	}
	for appName := range cfg.Apps {
		workbenchPath := filepath.Join(settings.WorkbenchDir, appName)
		if _, err := os.Stat(workbenchPath); err == nil {
			if err := generateAppEnvFiles(appName); err != nil {
				log.Printf("Warning: failed to regenerate .env for %s: %s", appName, err)
			}
		}
	}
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
		if seen[b.Name] {
			for i := range vars {
				if vars[i].Name == b.Name {
					vars[i].Imported = true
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
			Name:      b.Name,
			DevValue:  res.Value,
			ProdValue: appCfg.Production[b.Name],
			Imported:  true,
			Source:    res.Source,
			Matches:   res.Matches,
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
		Vars:     vars,
		LocalEnv: nil,
		ProdHost: prodHost,
	})
}

// namelessVariableError refuses a row with a value and no name, in both variable
// editors (index from 0). It gives the position of the row, never its value.
func namelessVariableError(index int) string {
	return fmt.Sprintf("Variable %d has a value but no name. Give it a name or remove the row. Nothing was saved.", index+1)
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
		if strings.TrimSpace(v.Name) == "" && strings.TrimSpace(v.DevValue+v.ProdValue) != "" {
			httpjson.WriteError(w, http.StatusBadRequest, namelessVariableError(i))
			return
		}
	}

	// Imports are declared in .env.dist, not here: an import row arrives with the
	// value the pool gave it, and an unresolved one legitimately has none.
	bindings := readAppEnvDistBindings(name)
	importNames := make(map[string]bool)
	for _, b := range bindings {
		importNames[b.Name] = true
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
