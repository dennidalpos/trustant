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
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/settings"
)

// EnvVar represents a single environment variable with dev and prod values
type EnvVar struct {
	Name      string `json:"name"`
	DevValue  string `json:"dev_value"`
	ProdValue string `json:"prod_value"`
	// DefaultValue is the default declared in .env.dist (NAME=?value). nil is no
	// default; on POST nil leaves it as it is and "" removes it.
	DefaultValue *string `json:"default_value,omitempty"`
	Readonly     bool    `json:"readonly,omitempty"`
	Fixed        bool    `json:"fixed,omitempty"`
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
	// DefaultsEditable is false for an app that was never launched: it has no
	// checkout whose .env.dist could be written.
	DefaultsEditable bool `json:"defaults_editable"`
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

	bindings := readAppEnvDistBindings(appName)
	// A variable with a default is the app's own: the pool never fills it.
	ownVariable := make(map[string]bool)
	for _, b := range bindings {
		ownVariable[b.Name] = b.HasDefault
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
			if ownVariable[k] {
				continue // its default, below
			}
			if shared, ok := cfg.PredefinedEnv[k]; ok && strings.TrimSpace(shared) != "" {
				v = shared
			}
		}
		devVars[k] = v
	}

	// Imports declared in .env.dist are variables too: they are not in the config
	// until the popup resolves them, but an unambiguous one needs no decision and
	// must reach .env all the same. So must a default, an empty one included.
	for _, b := range bindings {
		if _, ok := devVars[b.Name]; ok {
			continue
		}
		if isEnvDistFixedKey(b.Name) || isServiceRuntimeEnvKey(b.Name) {
			continue
		}
		res := resolveOneImport(b, appCfg.Development, cfg.PredefinedEnv)
		if res.fillable() || b.HasDefault && !res.Pending {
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
		if strings.TrimSpace(v) == "" && !ownVariable[k] {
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

// namelessVariableError refuses a row with a value and no name, in both variable
// editors (index from 0). It gives the position of the row, never its value.
func namelessVariableError(index int) string {
	return fmt.Sprintf("Variable %d has a value but no name. Give it a name or remove the row. Nothing was saved.", index+1)
}

// maxPredefinedEnvVars stops the config file being used as a data store.
const maxPredefinedEnvVars = 256

// sharedAppPlaceholder is the literal left-hand placeholder. It is not the app's
// name: keeping it generic is what lets the same file work after a rename or a
// clone under a different name.
const sharedAppPlaceholder = "<app>"

// sharedNameSeparator divides the producing app from the variable name in a
// resolved name. Doubled so the producer stays machine-recoverable by splitting
// on the first occurrence even when the app name itself contains an underscore.
const sharedNameSeparator = "__"

// sharedVarPrefix is the prefix every variable an app shares must carry once
// expanded: the app name uppercased plus the separator.
func sharedVarPrefix(app string) string {
	return strings.ToUpper(app) + sharedNameSeparator
}

// splitSharedVarName recovers the producing app from a resolved name. Splitting
// on the FIRST separator is what makes an app name containing an underscore
// unambiguous.
func splitSharedVarName(name string) (string, bool) {
	idx := strings.Index(name, sharedNameSeparator)
	if idx <= 0 || idx+len(sharedNameSeparator) >= len(name) {
		return "", false
	}
	return name[:idx], true
}

// sharedProducerOf reports which known app produces a name, if any. Ownership is
// recoverable from the name alone, which is why nothing records it: a name is
// app-produced exactly when its prefix matches an app that exists.
func sharedProducerOf(name string, apps map[string]*AppConfig) (string, bool) {
	prefix, ok := splitSharedVarName(name)
	if !ok {
		return "", false
	}
	for app := range apps {
		if strings.EqualFold(app, prefix) {
			return app, true
		}
	}
	return "", false
}

// sharedHostKey folds the forms of one apihost into a single production-pool
// key, so https://api.nuvolaris.io/ and api.nuvolaris.io are not two pools.
//
// Deliberately not license.go's normalizeAPIHost: that one keeps the scheme and
// rejects a schemeless host, because a license names hosts exactly. Here the
// same cluster written either way must land in one pool, so the scheme is
// stripped rather than required.
func sharedHostKey(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
	return strings.TrimSuffix(host, "/")
}

// productionPool is the pool imports match against when publishing to host. Its
// base is every global variable no app produced (typed on Configure, or from
// .env.default): such a value is not tied to a cluster, so it serves production
// as it serves development. On top go the host's own secrets, flattened across
// every producing app — names carry the producer prefix, so two apps never
// collide, and a host value wins over a global one. An app-produced variable
// never falls back to its development value: the same name on another cluster
// is a different secret. That is judged by shape (APP__NAME), not by whether the
// producer is installed, so a missing producer cannot leak its dev secret.
func productionPool(cfg *trustantConfig, host string) map[string]string {
	pool := make(map[string]string)
	if cfg == nil {
		return pool
	}
	for k, v := range cfg.PredefinedEnv {
		if _, produced := splitSharedVarName(k); produced || strings.TrimSpace(v) == "" {
			continue
		}
		pool[k] = v
	}
	for _, vars := range cfg.SharedProduction[sharedHostKey(host)] {
		for k, v := range vars {
			pool[k] = v
		}
	}
	return pool
}

// EnvBinding is one .env.dist line: the app's own variable name, and the
// pattern selecting which pool variable fills it.
type EnvBinding struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	// HasDefault marks a `NAME=?value` line: a variable of the app's own that
	// starts with Default, never matched against the pool (spec/19-import.md).
	HasDefault bool   `json:"-"`
	Default    string `json:"-"`
}

// Exact reports whether this binding matches by name alone. An empty pattern is
// not a missing declaration: it is the exact-match case, and the only case that
// existed before this feature.
func (b EnvBinding) Exact() bool {
	return !strings.Contains(b.Pattern, "*")
}

// target returns the pool name an exact binding reads. A pattern without a `*`
// is still allowed to rename: `MY_URL=APPSUITE__POSTGRES_URL` binds MY_URL to
// that specific entry, which is what lets a consumer keep its own vocabulary
// without resorting to a wildcard.
func (b EnvBinding) target() string {
	if p := strings.TrimSpace(b.Pattern); p != "" {
		return p
	}
	return b.Name
}

// ImportResolution is one row of the launch popup: what the app asks for, what
// the pool can offer, and what it will get.
type ImportResolution struct {
	Name string `json:"name"`
	// Pattern is empty for a variable that is not an import at all — one that
	// already carries a value in the app config.
	Pattern string `json:"pattern"`
	// Matches are the pool names this binding can draw from, sorted. Always
	// populated for a wildcard so the frontend can render the pull-down, even
	// when the binding is already resolved and the user is only re-pointing it.
	Matches []string `json:"matches"`
	// Source is the pool name the value comes from; empty when the value was
	// typed by hand or supplied by the user through the popup.
	Source string `json:"source"`
	Value  string `json:"value"`
	// Pending is true when the launch cannot proceed until the user acts: no
	// match, several with no choice recorded, or a single candidate that has
	// never been confirmed.
	Pending bool `json:"pending"`
	// Suggested is the single candidate of a first-time binding: pending until
	// the user confirms it, but pre-selected so confirming is one click. Value
	// then carries that candidate's value, so a regenerate outside the popup
	// still fills .env.
	Suggested string `json:"suggested,omitempty"`
	// HasDefault marks a variable declared with a default. Default is what the
	// publish popup starts with when it has no production value; development
	// takes it as the value instead.
	HasDefault bool   `json:"has_default,omitempty"`
	Default    string `json:"default,omitempty"`
	// Producer names the app that would supply a missing production value — the
	// one to publish to this host first. Production only.
	Producer string `json:"producer,omitempty"`
}

// parseEnvDistBindings returns the bindings declared by a .env.dist body, in
// file order. The value after `=` is the pattern.
//
// Duplicate names keep the FIRST occurrence. A later line would otherwise
// silently reassign a variable declared above it, and the file is committed:
// the author of the first line is not there to notice.
func parseEnvDistBindings(content string) []EnvBinding {
	var bindings []EnvBinding
	seen := make(map[string]bool)
	for _, rawLine := range strings.Split(content, "\n") {
		b, ok := parseEnvDistLine(rawLine)
		if !ok || seen[b.Name] {
			continue
		}
		seen[b.Name] = true
		bindings = append(bindings, b)
	}
	return bindings
}

// parseEnvDistLine reads one declaration; false for a blank line, a comment or
// anything else.
func parseEnvDistLine(rawLine string) (EnvBinding, bool) {
	line := strings.TrimSpace(rawLine)
	if line == "" || strings.HasPrefix(line, "#") {
		return EnvBinding{}, false
	}
	name, rest, found := strings.Cut(strings.TrimPrefix(line, "export "), "=")
	b := EnvBinding{Name: strings.TrimSpace(name)}
	if !found || b.Name == "" {
		return EnvBinding{}, false
	}
	// Everything after the first `=` counts, so a pool name or a default
	// containing `=` survives.
	rest = strings.TrimSpace(rest)
	if value, ok := strings.CutPrefix(rest, "?"); ok {
		value = unquoteOnce(strings.TrimSpace(value))
		// A default naming a shared variable would hand its secret to a cloned
		// app with nobody asked: it is read as NAME=, an import to confirm.
		if _, isRef := importRefTarget(value); !isRef {
			b.HasDefault, b.Default = true, value
		}
		return b, true
	}
	// Quotes are stripped: .env syntax allows them and a quoted pattern would
	// otherwise never match anything.
	b.Pattern = strings.Trim(rest, `"'`)
	return b, true
}

// unquoteOnce removes one pair of quotes around a value.
func unquoteOnce(v string) string {
	if n := len(v); n >= 2 && (v[0] == '"' || v[0] == '\'') && v[n-1] == v[0] {
		return v[1 : n-1]
	}
	return v
}

// line is the declaration as .env.dist holds it; parseEnvDistLine reads it back.
func (b EnvBinding) line() string {
	if !b.HasDefault {
		return b.Name + "=" + b.Pattern
	}
	value := b.Default
	if unquoteOnce(value) != value || strings.TrimSpace(value) != value {
		value = `"` + value + `"`
	}
	return b.Name + "=?" + value
}

// readAppEnvDistBindings returns an app's declarations, preferring the workbench
// checkout and falling back to the workspace bare repo so an app that has never
// been launched can still be inspected. Missing file → nil.
func readAppEnvDistBindings(appName string) []EnvBinding {
	if !apprepo.IsSafePathSegment(appName) {
		return nil
	}
	if data, err := os.ReadFile(filepath.Join(settings.WorkbenchDir, appName, ".env.dist")); err == nil {
		return parseEnvDistBindings(string(data))
	}

	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", appName)
	if _, err := os.Stat(workspacePath); err != nil {
		return nil
	}
	cmd := exec.Command("git", "show", "HEAD:.env.dist")
	cmd.Dir = workspacePath
	output, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseEnvDistBindings(string(output))
}

// matchPoolVariables returns the pool names a pattern selects, sorted so the
// pull-down order is stable across refreshes.
//
// `*` matches any run of characters, including none. It is the only
// metacharacter: these patterns are written by hand into a committed file, and
// a full glob or regex would turn a typo into a silent mismatch.
func matchPoolVariables(pattern string, pool map[string]string) []string {
	var names []string
	for name := range pool {
		if matchWildcard(pattern, name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// matchWildcard reports whether name matches a pattern whose only metacharacter
// is `*`. A pattern with no `*` is an equality test.
func matchWildcard(pattern, name string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == name
	}

	parts := strings.Split(pattern, "*")
	// The segment before the first `*` must be a prefix, and the one after the
	// last must be a suffix; everything between is matched in order, greedily.
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	rest := name[len(parts[0]):]
	last := len(parts) - 1
	for _, part := range parts[1:last] {
		if part == "" {
			continue
		}
		idx := strings.Index(rest, part)
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(part):]
	}
	if parts[last] == "" {
		return true
	}
	return strings.HasSuffix(rest, parts[last]) && len(rest) >= len(parts[last])
}

// A wildcard's chosen producer is recorded as a REFERENCE in the variable's own
// value, not as a second entry beside it:
//
//	"EXT_URL": "${{BILLING__POSTGRESDB}}"
//
// The value is the binding, so there is no bookkeeping key to hide from .env
// generation, from the env editor, or from a save that rebuilds the map from the
// posted rows. One variable, one entry.
//
// WHY the app config and not .env.dist: .env.dist is committed, and the choice
// is installation-specific. The same repo on another machine has a different set
// of producers installed, so exporting the choice would hand a clone a binding
// that names a producer it does not have.
//
// `${{...}}` rather than `${...}`: the single-brace form is shell syntax, and
// these values are written into a .env file that a shell may well source.
const (
	importRefOpen  = "${{"
	importRefClose = "}}"
)

// importRef renders a reference to a pool entry.
func importRef(source string) string {
	return importRefOpen + source + importRefClose
}

// importRefTarget returns the pool name a value refers to, and whether it is a
// reference at all. A value that merely contains the delimiters somewhere is not
// one: the whole value must be the reference, or an app could not hold a literal
// string that happens to look like one.
func importRefTarget(value string) (string, bool) {
	v := strings.TrimSpace(value)
	if !strings.HasPrefix(v, importRefOpen) || !strings.HasSuffix(v, importRefClose) {
		return "", false
	}
	inner := strings.TrimSpace(v[len(importRefOpen) : len(v)-len(importRefClose)])
	if inner == "" || strings.Contains(inner, importRefOpen) {
		return "", false
	}
	return inner, true
}

// resolveImports answers, for every variable the app has, what it will be set to
// at launch — and which ones the user still has to decide.
//
// The result is the whole popup: variables already carrying a value, imports
// resolved from the pool, and imports that are pending. Returning all of them
// rather than only the pending ones is deliberate — the popup shows the complete
// picture, so the user can re-point a binding that is already resolved.
func resolveImports(appName string) ([]ImportResolution, error) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		return nil, err
	}
	appCfg := cfg.Apps[appName]
	dev := map[string]string{}
	if appCfg != nil && appCfg.Development != nil {
		dev = appCfg.Development
	}

	var out []ImportResolution
	declared := make(map[string]bool)

	for _, b := range readAppEnvDistBindings(appName) {
		if isEnvDistFixedKey(b.Name) || isServiceRuntimeEnvKey(b.Name) {
			continue
		}
		declared[b.Name] = true
		out = append(out, resolveOneImport(b, dev, cfg.PredefinedEnv))
	}

	// Variables that carry their own value are not imports, but the popup states
	// that every variable ends up with a value, so it has to show them too.
	var plain []string
	for name, value := range dev {
		if declared[name] || isEnvDistFixedKey(name) || isServiceRuntimeEnvKey(name) {
			continue
		}
		plain = append(plain, name)
		_ = value
	}
	sort.Strings(plain)
	for _, name := range plain {
		// A reference is an import even when .env.dist does not declare it: one
		// whose producer is gone would otherwise reach the app as no value at all.
		if source, isRef := importRefTarget(dev[name]); isRef {
			res := ImportResolution{Name: name, Pending: true}
			if v, ok := cfg.PredefinedEnv[source]; ok && strings.TrimSpace(v) != "" {
				res.Source, res.Value, res.Pending = source, v, false
			}
			out = append(out, res)
			continue
		}
		out = append(out, ImportResolution{
			Name:    name,
			Value:   dev[name],
			Pending: strings.TrimSpace(dev[name]) == "",
		})
	}

	return out, nil
}

// resolveOneImport applies the precedence: a value the user typed wins, then a
// recorded choice, then an unambiguous match.
func resolveOneImport(b EnvBinding, dev, pool map[string]string) ImportResolution {
	res := ImportResolution{Name: b.Name, Pattern: b.Pattern, HasDefault: b.HasDefault}

	if !b.Exact() {
		res.Matches = matchPoolVariables(b.Pattern, pool)
	}

	if v := strings.TrimSpace(dev[b.Name]); v != "" {
		if choice, isRef := importRefTarget(v); isRef {
			// The value is a reference, so the binding tracks its producer: a
			// rotated credential is picked up rather than a stale copy.
			if poolValue, ok := pool[choice]; ok {
				res.Source, res.Value = choice, poolValue
				return res
			}
			// The referenced producer is gone. Re-pend rather than keep serving a
			// value from a producer that no longer exists — silently falling back
			// to another match would point the app at a different database.
			res.Pending = true
			return res
		}
		// A literal value typed by hand is the escape hatch for a producer that
		// is not installed here, so it outranks the pool.
		res.Value = v
		return res
	}

	// A variable of the app's own that starts with its default: nothing to ask.
	if b.HasDefault {
		res.Value = b.Default
		return res
	}

	// Nothing recorded yet. Even an unambiguous candidate — an exact hit, or the
	// only wildcard match — is pending: the user sees and confirms every binding
	// once, and the confirmation records a ${{NAME}} reference that resolves
	// silently from then on. The candidate is pre-selected.
	if b.Exact() {
		if v, ok := pool[b.target()]; ok {
			res.Matches = []string{b.target()}
			res.Suggested, res.Value = b.target(), v
		}
		res.Pending = true
		return res
	}

	if len(res.Matches) == 1 {
		res.Suggested, res.Value = res.Matches[0], pool[res.Matches[0]]
	}

	res.Pending = true
	return res
}

// fillable reports whether a resolution carries a value .env may be written
// with: a resolved one, or the single unconfirmed candidate. Writing the latter
// is harmless — the launch gate still stops on the pending row — and it keeps a
// regenerate outside the launch from blanking a value.
func (r ImportResolution) fillable() bool {
	return (!r.Pending || r.Suggested != "") && strings.TrimSpace(r.Value) != ""
}

// resolveProductionImports is the production twin of resolveImports: for every
// .env.dist binding and every development ${{ref}}, what the app will get on
// the target apihost, resolved against THAT host's pool only.
func resolveProductionImports(appName, host string) ([]ImportResolution, error) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		return nil, err
	}
	return resolveProductionImportsFrom(cfg, appName, host), nil
}

func resolveProductionImportsFrom(cfg *trustantConfig, appName, host string) []ImportResolution {
	dev, prod := map[string]string{}, map[string]string{}
	if appCfg := cfg.Apps[appName]; appCfg != nil {
		if appCfg.Development != nil {
			dev = appCfg.Development
		}
		if appCfg.Production != nil {
			prod = appCfg.Production
		}
	}
	pool := productionPool(cfg, host)

	var out []ImportResolution
	declared := make(map[string]bool)
	for _, b := range readAppEnvDistBindings(appName) {
		if isEnvDistFixedKey(b.Name) || isServiceRuntimeEnvKey(b.Name) {
			continue
		}
		declared[b.Name] = true
		out = append(out, resolveOneProductionImport(cfg, appName, b, dev, prod, pool))
	}

	// A development variable bound by reference is an import too, even when
	// .env.dist does not declare it: the app expects that producer's value.
	var refs []string
	for name, value := range dev {
		if declared[name] || isEnvDistFixedKey(name) || isServiceRuntimeEnvKey(name) {
			continue
		}
		if _, isRef := importRefTarget(value); isRef {
			refs = append(refs, name)
		}
	}
	sort.Strings(refs)
	for _, name := range refs {
		target, _ := importRefTarget(dev[name])
		b := EnvBinding{Name: name, Pattern: target}
		out = append(out, resolveOneProductionImport(cfg, appName, b, dev, prod, pool))
	}
	return out
}

// resolveOneProductionImport applies the production precedence: a production
// value the user recorded, then the development choice followed on this host,
// then a match against this host's pool (first-time rule included).
func resolveOneProductionImport(cfg *trustantConfig, appName string, b EnvBinding, dev, prod, pool map[string]string) ImportResolution {
	if strings.TrimSpace(prod[b.Name]) != "" {
		res := resolveOneImport(b, prod, pool)
		if res.Pending {
			if target, isRef := importRefTarget(prod[b.Name]); isRef {
				res.Producer = producerOfShared(cfg, target)
			}
		}
		return res
	}

	// The user already chose the producer in the development popup; publish
	// follows that choice rather than asking again.
	if target, isRef := importRefTarget(dev[b.Name]); isRef {
		res := ImportResolution{Name: b.Name, Pattern: b.Pattern, HasDefault: b.HasDefault}
		if !b.Exact() {
			res.Matches = matchPoolVariables(b.Pattern, pool)
		}
		if v, ok := pool[target]; ok {
			res.Source, res.Value = target, v
			return res
		}
		producer := producerOfShared(cfg, target)
		// An app never waits on its own exports: this publish resolves them.
		if producer != "" && strings.EqualFold(producer, appName) {
			res.Source = target
			return res
		}
		res.Pending = true
		res.Producer = producer
		return res
	}

	// A default is a value to start developing with: for production the user
	// confirms it or types another one. An empty one has nothing to confirm.
	if b.HasDefault {
		return ImportResolution{Name: b.Name, HasDefault: true, Default: b.Default, Pending: b.Default != ""}
	}

	res := resolveOneImport(b, prod, pool)
	if res.Pending && res.Suggested == "" && b.Exact() {
		res.Producer = producerOfShared(cfg, b.target())
	}
	return res
}

// producerOfShared names the app that exports a pool name, from its prefix.
func producerOfShared(cfg *trustantConfig, name string) string {
	if app, ok := sharedProducerOf(name, cfg.Apps); ok {
		return app
	}
	return ""
}

// pendingProductionImports is the publish gate.
func pendingProductionImports(cfg *trustantConfig, appName, host string) []ImportResolution {
	var pending []ImportResolution
	for _, r := range resolveProductionImportsFrom(cfg, appName, host) {
		if r.Pending {
			pending = append(pending, r)
		}
	}
	return pending
}

// pendingImports is the launch gate: the rows the user must resolve before the
// app can start. Replaces missingAppEnvKeys, which could only report names.
func pendingImports(appName string) ([]ImportResolution, error) {
	all, err := resolveImports(appName)
	if err != nil {
		return nil, err
	}
	var pending []ImportResolution
	for _, r := range all {
		if r.Pending {
			pending = append(pending, r)
		}
	}
	return pending, nil
}
