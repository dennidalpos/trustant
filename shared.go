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

// Sharing service secrets between apps — see spec/18-shared.md.
//
// A producing app declares which of its own ~/.ops/config.json secrets it
// publishes, in a committed .env.shared at the root of its repo:
//
//	<app>__POSTGRES_URL=<.postgres.url>
//
// Both halves are placeholders. `<app>` is the literal string, not the app's
// name: the producing app is implied by the repo the file lives in, so the file
// survives a rename, a fork, or an install under a different name. The value is
// a dot-path into ~/.ops/config.json in angle brackets — never a value, because
// the file is committed exactly like .env.dist.
//
// Resolution expands `<app>` to the app name uppercased and looks the path up
// against a live `ops ide login`, then stores the result in the workspace pool
// (predefined_env, surfaced as "Shared Variables"). Consumers never log in as
// the producer: they declare the expanded name and generateAppEnvFiles fills it
// from the pool. Production values are kept per apihost, because the same
// variable name means a different secret on a different cluster.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/workfiles"
)

// sharedEnvFileName is the committed declaration at the root of a producing
// app's repo. It holds pointers, never values.
const sharedEnvFileName = ".env.shared"

// sharedAppPlaceholder is the literal left-hand placeholder. It is not the app's
// name: keeping it generic is what lets the same file work after a rename or a
// clone under a different name.
const sharedAppPlaceholder = "<app>"

// sharedNameSeparator divides the producing app from the variable name in a
// resolved name. Doubled so the producer stays machine-recoverable by splitting
// on the first occurrence even when the app name itself contains an underscore.
const sharedNameSeparator = "__"

// sharedEnvPath returns the .env.shared of an app's workbench checkout.
// Resolution needs a checkout anyway — ops ide login runs with Dir set to it.
func sharedEnvPath(app string) string {
	return filepath.Join(settings.WorkbenchDir, app, sharedEnvFileName)
}

// loadSharedEnv reads an app's .env.shared in its stored template form,
// `<app>__NAME` -> `<.path>`. A missing file is not an error: most apps share
// nothing.
func loadSharedEnv(app string) map[string]string {
	return parseEnvFile(sharedEnvPath(app))
}

// saveSharedEnv writes the template form, sorted, so the committed diff is
// stable regardless of Go's map iteration order.
func saveSharedEnv(app string, vars map[string]string) error {
	path := sharedEnvPath(app)
	// An app that shares nothing declares nothing; remove a stale file rather
	// than committing an empty one.
	if len(vars) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	names := make([]string, 0, len(vars))
	for name, value := range vars {
		if err := envsafe.CheckEnvField("shared variable name", name); err != nil {
			return err
		}
		if err := envsafe.CheckEnvField("shared variable path", value); err != nil {
			return err
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteString("=")
		b.WriteString(vars[name])
		b.WriteString("\n")
	}
	return workfiles.WriteFileNoFollow(path, []byte(b.String()), 0644)
}

// sharedVarPrefix is the prefix every variable an app shares must carry once
// expanded: the app name uppercased plus the separator.
func sharedVarPrefix(app string) string {
	return strings.ToUpper(app) + sharedNameSeparator
}

// expandSharedName turns the stored `<app>__NAME` into the effective
// `APPNAME__NAME`. A name that does not carry the placeholder is returned
// unchanged, so a hand-written file that already spells the app out still works.
func expandSharedName(name, app string) string {
	if strings.HasPrefix(name, sharedAppPlaceholder) {
		return strings.ToUpper(app) + strings.TrimPrefix(name, sharedAppPlaceholder)
	}
	return name
}

// templateSharedName is the inverse: the form stored in the file, with the app's
// own name folded back into the placeholder.
func templateSharedName(name, app string) string {
	prefix := sharedVarPrefix(app)
	if strings.HasPrefix(strings.ToUpper(name), prefix) {
		return sharedAppPlaceholder + sharedNameSeparator + name[len(prefix):]
	}
	return name
}

// sharedPathOf unwraps `<.postgres.url>` into `postgres.url`. A value not in
// that form is rejected rather than used: a bare value in this file is a leaked
// secret, not a pointer, and must never be treated as one.
func sharedPathOf(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "<") || !strings.HasSuffix(value, ">") || len(value) < 3 {
		return "", false
	}
	path := strings.TrimPrefix(strings.TrimSuffix(value[1:len(value)-1], "."), ".")
	if path == "" {
		return "", false
	}
	return path, true
}

// wrapSharedPath is the inverse, producing the stored `<.path>` form.
func wrapSharedPath(path string) string {
	return "<." + strings.TrimPrefix(strings.TrimSpace(path), ".") + ">"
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

// removeOpsConfig deletes ~/.ops/config.json. A missing file is success.
//
// This runs before EVERY ops ide login. The command merges into that single
// global file rather than replacing it, so blocks written by a previous login
// for a different app survive and are indistinguishable from the current app's.
// That is not cosmetic: a path picked under a stale block resolves on the
// machine that authored the .env.shared and resolves to nothing on a fresh
// installation, producing a declaration that works for its author and nobody
// else. The same file drives MCP generation and shared-variable resolution, so a
// stale block is a wrong service binding.
//
// Consequence: a failed login now leaves NO config rather than a stale one.
// That is the safer failure — nothing reads a wrong binding — but it means a
// failed restore leaves the file absent until the next login.
func removeOpsConfig() {
	path := opsconfig.Path()
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("Warning: failed to remove %s before ops ide login: %s", path, err)
	}
}

// opsConfigTree reads ~/.ops/config.json as generic JSON for the picker.
//
// Deliberately NOT redacted: the picker exists precisely so the user can see
// and choose secrets, in a local file they already own. The UI masks them on
// screen instead. The auth block is excluded — it is credentials for the CLI
// itself, never something an app shares.
func opsConfigTree() (map[string]interface{}, error) {
	path := opsconfig.Path()
	if path == "" {
		return map[string]interface{}{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]interface{}{}, nil
		}
		return nil, err
	}
	var tree map[string]interface{}
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	delete(tree, "auth")
	return tree, nil
}

// lookupOpsPath resolves a dot-path to a leaf. Only string/number/bool leaves
// are shareable: an object node is a group of secrets, not a value, and
// stringifying one would put a JSON blob into an env var.
func lookupOpsPath(tree map[string]interface{}, path string) (string, bool) {
	segments := strings.Split(path, ".")
	var node interface{} = tree
	for _, segment := range segments {
		obj, ok := node.(map[string]interface{})
		if !ok {
			return "", false
		}
		node, ok = obj[segment]
		if !ok {
			return "", false
		}
	}
	switch v := node.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		// 'f' with precision -1 so a port is 5432, not 5432.000000.
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

// maskSecret hides secret in text that reaches the user or the log: nothing
// guarantees that a command, or the server it calls, does not repeat it.
func maskSecret(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "********")
}

// opsLoginForApp logs in as one app. generateAppEnvFiles writes the
// OPS_APIHOST/OPS_USER/OPS_PASSWORD the command reads from the workbench .env,
// exactly as the launch and publish paths do. It is the full generator, shared
// values included: the files it writes are the ones the app keeps, and the
// Share dialog and every launch run this, so a pool-less variant here left
// .env and .env.production stripped of their imports.
//
// A login that leaves no session is an error, whatever its exit status. Unlike
// runOpsIDELogin it neither waits nor retries: a launch logs in as every
// producing app in turn.
//
// Callers must hold the runtime lifecycle lock: this rewrites the single global
// ~/.ops/config.json, so running it while another app's launch is mid-flight
// would hand that launch the wrong service bindings.
func opsLoginForApp(app string) error {
	if app == "" {
		return nil
	}
	workbenchPath := filepath.Join(settings.WorkbenchDir, app)
	if _, err := os.Stat(workbenchPath); err != nil {
		return fmt.Errorf("no workbench for %s", app)
	}
	if err := generateAppEnvFiles(app); err != nil {
		return fmt.Errorf("generate env for %s: %w", app, err)
	}
	var output []byte
	if err := openOpsSession(func() (err error) {
		output, err = opsIDECommand(workbenchPath, "login").CombinedOutput()
		return err
	}); err != nil {
		password := parseEnvFile(filepath.Join(workbenchPath, ".env"))["OPS_PASSWORD"]
		return fmt.Errorf("ops ide login for %s: %w: %s", app, err, maskSecret(strings.TrimSpace(string(output)), password))
	}
	return nil
}

// developmentSessionActive reports whether the global ops session is already
// the one app's development deploys need. `ops ide login` records its target in
// ~/.ops/config.json even when its inner login failed and left the previous
// credentials in the properties file, so both must name the development host.
// Anything unexpected only means one more login.
func developmentSessionActive(app string) bool {
	tree, err := opsConfigTree()
	if err != nil {
		return false
	}
	user, _ := lookupOpsPath(tree, "opsdev.username")
	host, _ := lookupOpsPath(tree, "opsdev.apihost")
	if user != app || sharedHostKey(host) != sharedHostKey(developmentAPIHost()) {
		return false
	}
	props, err := os.ReadFile(wskPropsPath())
	return err == nil && wskPropsHasSession(props) &&
		sharedHostKey(parseEnvFile(wskPropsPath())["APIHOST"]) == sharedHostKey(developmentAPIHost())
}

// ensureDevelopmentLogin makes the global ops session the development session
// of app. It must run before every `ops ide deploy` and `ops ide undeploy` that
// does not follow its own login: those commands act on whatever session was
// opened last, which after a publish is the production cluster and after
// another app's launch or Share dialog is that app's namespace.
//
// A session that already matches is kept. The .env files are rewritten only
// when they do not carry the development login, because Vite restarts on every
// change to them.
//
// Callers must hold the runtime lifecycle lock.
func ensureDevelopmentLogin(app string) error {
	if developmentSessionActive(app) {
		return nil
	}
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		return err
	}
	cfg, err := loadTrustantConfig()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	password := ""
	if cfg.Apps[app] != nil {
		password = cfg.Apps[app].Password
	}
	env := parseEnvFile(filepath.Join(workbenchPath, ".env"))
	if env["OPS_USER"] != app || env["OPS_APIHOST"] != developmentAPIHost() || env["OPS_PASSWORD"] != password {
		if err := generateAppEnvFiles(app); err != nil {
			return fmt.Errorf("generate env for %s: %w", app, err)
		}
	}
	output, err := runOpsIDELogin(workbenchPath, app, nil)
	if err != nil {
		// Leave no half-open session: the next deploy must log in again.
		removeOpsConfig()
		log.Printf("ops ide login for %s failed: %s, output: %s", app, err, string(output))
		return fmt.Errorf("development login for %s failed: %w: %s", app, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// restoreCurrentDevelopmentLogin gives the session back to the app open in Edit
// after a publish or a login as another app. Without an open app there is
// nothing to restore: every later deploy logs in for itself.
// Callers must hold the runtime lifecycle lock.
func restoreCurrentDevelopmentLogin() error {
	current, err := readCurrentApp()
	if err != nil || !apprepo.NamePattern.MatchString(current) {
		return nil
	}
	if err := ensureDevelopmentLogin(current); err != nil {
		log.Printf("Warning: failed to restore the ops login of %s: %s", current, err)
		return err
	}
	return nil
}

// pauseForLogin stops the watcher of the app open in Edit before a login as app.
// A login as the app in Edit itself keeps the session, so nothing is stopped.
// Callers must hold the runtime lifecycle lock until resume returns.
func pauseForLogin(operation, app string) (*pausedWatcher, error) {
	if current, err := readCurrentApp(); err == nil && current == app {
		return &pausedWatcher{operation: operation}, nil
	}
	return pauseDevelWatcher(operation)
}

// refreshSharedWhileEditing is refreshSharedForApp for requests that can arrive
// while another app is open in Edit. An app that declares nothing needs no login.
// Callers must hold the runtime lifecycle lock.
func refreshSharedWhileEditing(operation, app string) ([]string, error) {
	if len(loadSharedEnv(app)) == 0 {
		return refreshSharedForApp(app)
	}
	watcher, err := pauseForLogin(operation, app)
	if err != nil {
		return nil, err
	}
	defer watcher.resume()
	return refreshSharedForApp(app)
}

// refreshSharedFrom logs in as one producing app and resolves its .env.shared
// into effective name -> value. An unresolvable pointer is logged and skipped,
// never fatal: an app must stay usable when a service it does not itself need is
// unavailable. Only names are logged, never values.
func refreshSharedFrom(app string) (map[string]string, error) {
	declared := loadSharedEnv(app)
	if len(declared) == 0 {
		return nil, nil
	}
	if err := opsLoginForApp(app); err != nil {
		return nil, err
	}
	tree, err := opsConfigTree()
	if err != nil {
		return nil, err
	}
	resolved := make(map[string]string)
	for rawName, rawValue := range declared {
		name := expandSharedName(rawName, app)
		if !envsafe.NamePattern.MatchString(name) {
			log.Printf("Shared: skipping invalid variable name %q declared by %s", rawName, app)
			continue
		}
		// A .env.shared written by hand can carry a name without the app's own
		// prefix. Skip it rather than failing — the app must stay installable —
		// but never let it into the flat pool, where it could collide with
		// another app's variable of the same name.
		if !strings.HasPrefix(name, sharedVarPrefix(app)) {
			log.Printf("Shared: skipping %s declared by %s, missing the %s prefix", name, app, sharedVarPrefix(app))
			continue
		}
		path, ok := sharedPathOf(rawValue)
		if !ok {
			log.Printf("Shared: skipping %s declared by %s, value is not a <.path> pointer", name, app)
			continue
		}
		value, ok := lookupOpsPath(tree, path)
		if !ok {
			log.Printf("Shared: %s declared by %s does not resolve (%s not found in ops config)", name, app, path)
			continue
		}
		resolved[name] = value
	}
	return resolved, nil
}

// sharedProducingApps lists the apps that declare anything, sorted so the
// refresh order — and therefore the log — is deterministic.
func sharedProducingApps(cfg *trustantConfig) []string {
	var apps []string
	for app := range cfg.Apps {
		if len(loadSharedEnv(app)) > 0 {
			apps = append(apps, app)
		}
	}
	sort.Strings(apps)
	return apps
}

// foldIntoSharedPool writes resolved values into the development pool.
//
// An app-produced name is OVERWRITTEN: it belongs to its producer, and a
// refresh that could not update it would serve a stale credential forever. A
// name the user typed by hand is KEPT: the palette is theirs. Ownership comes
// from the name, so no bookkeeping records it.
func foldIntoSharedPool(wsCfg *trustantConfig, resolved map[string]string, apps map[string]*AppConfig) []string {
	if len(resolved) == 0 {
		return nil
	}
	if wsCfg.PredefinedEnv == nil {
		wsCfg.PredefinedEnv = make(map[string]string)
	}
	names := make([]string, 0, len(resolved))
	for name := range resolved {
		names = append(names, name)
	}
	sort.Strings(names)

	var stored, dropped []string
	for _, name := range names {
		_, appProduced := sharedProducerOf(name, apps)
		if !appProduced {
			if _, exists := wsCfg.PredefinedEnv[name]; exists {
				continue
			}
		}
		if _, exists := wsCfg.PredefinedEnv[name]; !exists && len(wsCfg.PredefinedEnv) >= maxPredefinedEnvVars {
			dropped = append(dropped, name)
			continue
		}
		wsCfg.PredefinedEnv[name] = resolved[name]
		stored = append(stored, name)
	}
	if len(dropped) > 0 {
		log.Printf("Shared: dropped %d variables, the pool is at its limit of %d: %v", len(dropped), maxPredefinedEnvVars, dropped)
	}
	return stored
}

// setProductionShared stores one app's resolved secrets for one apihost,
// REPLACING whatever that app had there: a secret the producer stopped exporting
// must disappear, not linger as a stale binding. An empty set removes the app
// from that host. Does not save.
func setProductionShared(wsCfg *trustantConfig, host, app string, resolved map[string]string) {
	host = sharedHostKey(host)
	if wsCfg == nil || host == "" || strings.TrimSpace(app) == "" {
		return
	}
	if len(resolved) == 0 {
		if apps := wsCfg.SharedProduction[host]; apps != nil {
			delete(apps, app)
			if len(apps) == 0 {
				delete(wsCfg.SharedProduction, host)
			}
		}
		if len(wsCfg.SharedProduction) == 0 {
			wsCfg.SharedProduction = nil
		}
		return
	}
	if wsCfg.SharedProduction == nil {
		wsCfg.SharedProduction = make(map[string]map[string]map[string]string)
	}
	if wsCfg.SharedProduction[host] == nil {
		wsCfg.SharedProduction[host] = make(map[string]map[string]string)
	}
	copied := make(map[string]string, len(resolved))
	for k, v := range resolved {
		copied[k] = v
	}
	wsCfg.SharedProduction[host][app] = copied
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

// pruneSharedPool removes every pool entry produced by one app, from the
// development pool and from every per-host production pool. It returns how many
// entries it removed and does NOT save: the caller writes, so that the prune and
// whatever else it is doing to the config land in a single write.
//
// The pool is otherwise append-only — foldIntoSharedPool only inserts and
// overwrites — so this is the one path by which an app's exports leave it.
// Without it a deleted app's resolved secrets stay in the workspace config
// forever, and worse, they stop being recognised as app-produced: ownership is
// derived by matching the name's prefix against the apps that exist, so once the
// app is gone its orphans are indistinguishable from variables the user typed by
// hand. They then become editable in the UI, are never refreshed again, and are
// reclaimed by any app later created with the same name.
//
// Matching is on the name prefix directly rather than through sharedProducerOf,
// because at the point of deletion the app may already be gone from cfg.Apps —
// which would make sharedProducerOf report "not app-produced" for exactly the
// keys being pruned.
func pruneSharedPool(wsCfg *trustantConfig, app string) int {
	app = strings.TrimSpace(app)
	if wsCfg == nil || app == "" {
		return 0
	}

	producedBy := func(name string) bool {
		prefix, ok := splitSharedVarName(name)
		return ok && strings.EqualFold(prefix, app)
	}

	removed := 0
	for name := range wsCfg.PredefinedEnv {
		if producedBy(name) {
			delete(wsCfg.PredefinedEnv, name)
			removed++
		}
	}
	// An empty map would serialize as `"predefined_env": {}`; the workspace file
	// uses omitempty to stay small, so drop it entirely.
	if len(wsCfg.PredefinedEnv) == 0 {
		wsCfg.PredefinedEnv = nil
	}

	// Production ownership is the map key, so no prefix heuristic is needed.
	for host, apps := range wsCfg.SharedProduction {
		for owner, vars := range apps {
			if strings.EqualFold(owner, app) {
				removed += len(vars)
				delete(apps, owner)
			}
		}
		if len(apps) == 0 {
			delete(wsCfg.SharedProduction, host)
		}
	}
	if len(wsCfg.SharedProduction) == 0 {
		wsCfg.SharedProduction = nil
	}

	return removed
}

// removeSharedPoolVar removes one entry by name from the development pool and
// from every per-host production pool, whoever produced it. Returns how many
// entries it removed; it does not save.
//
// Removing by name is safe where the bulk POST is not. That POST carries the
// whole set, so honouring an absent key would let a stale tab silently drop a
// live export — which is why handlePostPredefinedEnv carries app-produced
// entries over. A request naming one key states its intent unambiguously and
// cannot be issued by accident.
func removeSharedPoolVar(wsCfg *trustantConfig, name string) int {
	name = strings.TrimSpace(name)
	if wsCfg == nil || name == "" {
		return 0
	}

	removed := 0
	if _, ok := wsCfg.PredefinedEnv[name]; ok {
		delete(wsCfg.PredefinedEnv, name)
		removed++
	}
	if len(wsCfg.PredefinedEnv) == 0 {
		wsCfg.PredefinedEnv = nil
	}

	for host, apps := range wsCfg.SharedProduction {
		for owner, vars := range apps {
			if _, ok := vars[name]; ok {
				delete(vars, name)
				removed++
			}
			if len(vars) == 0 {
				delete(apps, owner)
			}
		}
		if len(apps) == 0 {
			delete(wsCfg.SharedProduction, host)
		}
	}
	if len(wsCfg.SharedProduction) == 0 {
		wsCfg.SharedProduction = nil
	}

	return removed
}

// refreshSharedPool re-resolves every producing app into the development pool,
// then logs back in as restoreApp so the caller's own service bindings are the
// ones left in ~/.ops/config.json.
//
// Called before every launch. Service credentials are regenerated on every
// ops ide login, so a pool refreshed only when the picker saves would hand a
// consumer a stale secret and the failure would look like an application bug.
// A producer that fails keeps its previous values and is in failed: see
// staleSharedWarning and missingSharedWarning. Caller must hold the runtime
// lifecycle lock.
func refreshSharedPool(restoreApp string) (failed []string) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		log.Printf("Warning: failed to load config for shared refresh: %s", err)
		return nil
	}
	producers := sharedProducingApps(cfg)
	if len(producers) == 0 {
		return nil
	}

	resolved := make(map[string]string)
	for _, app := range producers {
		values, err := refreshSharedFrom(app)
		if err != nil {
			log.Printf("Warning: shared refresh from %s failed, keeping previous values: %s", app, err)
			failed = append(failed, app)
			continue
		}
		for name, value := range values {
			resolved[name] = value
		}
	}

	// Restore the caller's login before anything else runs: the loop above left
	// the last producer's bindings in the global config.
	if restoreApp != "" {
		if err := opsLoginForApp(restoreApp); err != nil {
			log.Printf("Warning: failed to restore ops login for %s after shared refresh: %s", restoreApp, err)
		}
	}

	if len(resolved) == 0 {
		return failed
	}
	stored, err := storeDevelopmentShared(resolved)
	if err != nil {
		log.Printf("Warning: failed to save shared variables: %s", err)
		return failed
	}
	if len(stored) > 0 {
		log.Printf("Shared: refreshed %d variables into the pool: %v", len(stored), stored)
	}
	return failed
}

// staleSharedWarning tells the user of app which of the failed producers it
// imports from. A producer it takes nothing from is only in the log: no value
// that app uses is old.
func staleSharedWarning(app string, failed []string) string {
	if len(failed) == 0 {
		return ""
	}
	imports, err := resolveImports(app)
	if err != nil {
		log.Printf("Warning: failed to resolve imports for %s: %s", app, err)
		return ""
	}
	var stale []string
	for _, producer := range failed {
		if slices.ContainsFunc(imports, func(r ImportResolution) bool {
			return strings.HasPrefix(r.Source, sharedVarPrefix(producer))
		}) {
			stale = append(stale, producer)
		}
	}
	if len(stale) == 0 {
		return ""
	}
	return fmt.Sprintf("The values shared by %s could not be refreshed: %s uses the previous ones, which may be old. Open the app that shares them to see why, then open %s again.",
		strings.Join(stale, ", "), app, app)
}

// missingSharedWarning tells the user of app which of the failed producers share a
// value that a pending variable takes and the pool does not have.
func missingSharedWarning(app string, failed []string, pending []ImportResolution) string {
	if len(failed) == 0 {
		return ""
	}
	cfg, err := loadTrustantConfig()
	if err != nil {
		log.Printf("Warning: failed to load the configuration for %s: %s", app, err)
		return ""
	}
	var chosen map[string]string
	if cfg.Apps[app] != nil {
		chosen = cfg.Apps[app].Development
	}
	var warnings []string
	for _, producer := range failed {
		missing := make(map[string]string)
		for rawName := range loadSharedEnv(producer) {
			if name := expandSharedName(rawName, producer); strings.TrimSpace(cfg.PredefinedEnv[name]) == "" {
				missing[name] = ""
			}
		}
		var names []string
		for _, r := range pending {
			wanted := EnvBinding{Name: r.Name, Pattern: r.Pattern}.target()
			if source, isRef := importRefTarget(chosen[r.Name]); isRef {
				wanted = source
			}
			if len(matchPoolVariables(wanted, missing)) > 0 {
				names = append(names, r.Name)
			}
		}
		if len(names) > 0 {
			warnings = append(warnings, fmt.Sprintf("Trustant could not log in as %s, which shares the value of %s. Open %s to see why, then open %s again.",
				producer, strings.Join(names, ", "), producer, app))
		}
	}
	return strings.Join(warnings, " ")
}

// refreshSharedForApp resolves one app's declarations into the pool. Used when
// the picker saves and when an app carrying a .env.shared is installed.
// Caller must hold the runtime lifecycle lock.
func refreshSharedForApp(app string) ([]string, error) {
	resolved, err := refreshSharedFrom(app)
	if err != nil {
		return nil, err
	}
	if len(resolved) == 0 {
		return nil, nil
	}
	stored, err := storeDevelopmentShared(resolved)
	if err != nil || len(stored) == 0 {
		return stored, err
	}
	log.Printf("Shared: stored %d variables produced by %s: %v", len(stored), app, stored)
	return stored, nil
}

// storeDevelopmentShared folds the resolved values into the latest workspace.
func storeDevelopmentShared(resolved map[string]string) ([]string, error) {
	base, err := loadBaseConfig()
	if err != nil {
		return nil, err
	}
	var stored []string
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		stored = foldIntoSharedPool(wsCfg, resolved, mergeConfigs(base, wsCfg).Apps)
		if len(stored) == 0 {
			return errWorkspaceConfigUnchanged
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return stored, nil
}

// resolveProductionShared stores one app's declarations for one apihost, after
// the publish path has already logged in with --mode=production. Only the app
// being published is resolved: a production login is a real operation against a
// real cluster, and sweeping every producer would log into clusters the user
// never asked to touch.
// Caller must hold the runtime lifecycle lock.
func resolveProductionShared(app, host string) ([]string, error) {
	declared := loadSharedEnv(app)
	if len(declared) == 0 {
		// An app that stopped exporting must not keep its old secrets here.
		return nil, updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
			if _, had := wsCfg.SharedProduction[sharedHostKey(host)][app]; !had {
				return errWorkspaceConfigUnchanged
			}
			setProductionShared(wsCfg, host, app, nil)
			return nil
		})
	}
	tree, err := opsConfigTree()
	if err != nil {
		return nil, err
	}
	resolved := make(map[string]string)
	for rawName, rawValue := range declared {
		name := expandSharedName(rawName, app)
		if !strings.HasPrefix(name, sharedVarPrefix(app)) || !envsafe.NamePattern.MatchString(name) {
			continue
		}
		path, ok := sharedPathOf(rawValue)
		if !ok {
			continue
		}
		value, ok := lookupOpsPath(tree, path)
		if !ok {
			log.Printf("Shared: %s declared by %s does not resolve on %s", name, app, host)
			continue
		}
		resolved[name] = value
	}
	// Replace, never merge: the publish just read this app's declarations
	// against this cluster, so whatever it no longer resolves is gone.
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		setProductionShared(wsCfg, host, app, resolved)
		return nil
	}); err != nil {
		return nil, err
	}
	stored := make([]string, 0, len(resolved))
	for name := range resolved {
		stored = append(stored, name)
	}
	sort.Strings(stored)
	log.Printf("Shared: stored %d production variables for %s on %s: %v", len(stored), app, host, stored)
	return stored, nil
}

// commitSharedEnv commits .env.shared, mirroring commitEnvDist: the declaration
// is part of the repo's contract, so it must travel with a clone. Scoped
// pathspec so the user's other dirty files are untouched; never pushes.
// The error reaches the browser, so git's output only goes to the log: it can
// be long, and a hook may print anything.
func commitSharedEnv(workbenchPath string) error {
	if _, err := os.Stat(filepath.Join(workbenchPath, ".git")); err != nil {
		return nil
	}
	git := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = workbenchPath
		return cmd.CombinedOutput()
	}
	fail := func(step string, err error, output []byte) error {
		log.Printf("Warning: failed to %s %s: %s (%s)", step, sharedEnvFileName, err, strings.TrimSpace(string(output)))
		return fmt.Errorf("git %s failed", step)
	}
	if err := ensureGitIdentity(workbenchPath); err != nil {
		log.Printf("Warning: failed to commit %s: %s", sharedEnvFileName, err)
		return errors.New("the Git identity could not be set")
	}

	// An app that shares nothing has no file (saveSharedEnv removes it). If the
	// index does not have it either, `git add` on the missing path would only
	// fail. A tracked file that was removed is added: that stages its deletion.
	_, statErr := os.Stat(filepath.Join(workbenchPath, sharedEnvFileName))
	listed, lsErr := git("ls-files", "--", sharedEnvFileName)
	if !os.IsNotExist(statErr) || lsErr != nil || len(listed) > 0 {
		// -f: an app scaffolded before the managed block had !.env.shared still
		// ignores it until its next launch.
		if output, err := git("add", "-f", "--", sharedEnvFileName); err != nil {
			return fail("add", err, output)
		}
	}

	// Nothing staged is a no-op, not an error. A deletion left staged by a commit
	// that failed is still committed here.
	if _, err := git("diff", "--cached", "--quiet", "--", sharedEnvFileName); err == nil {
		return nil
	}

	if output, err := git("commit", "-m", "trustant: update "+sharedEnvFileName, "--", sharedEnvFileName); err != nil {
		return fail("commit", err, output)
	}
	return nil
}

// --- HTTP ---------------------------------------------------------------

// sharedVarRequest is one row of the picker: the effective name the user chose
// and the ops-config path it points at.
type sharedVarRequest struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// handleShared dispatches /api/shared and /api/shared/...
func handleShared(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/shared"), "/")

	if rest == "" {
		if !httpjson.RequireMethod(w, r, http.MethodGet) {
			return
		}
		handleSharedList(w, r)
		return
	}

	if strings.HasPrefix(rest, "tree/") {
		app := strings.TrimPrefix(rest, "tree/")
		if !apprepo.NamePattern.MatchString(app) {
			http.Error(w, "Invalid app name", http.StatusBadRequest)
			return
		}
		if !httpjson.RequireMethod(w, r, http.MethodGet) {
			return
		}
		handleSharedTree(w, app)
		return
	}

	app := rest
	if !apprepo.NamePattern.MatchString(app) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodGet:
		handleSharedGet(w, app)
	case http.MethodPost:
		handleSharedSave(w, r, app)
	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

// handleSharedTree logs in as the app and returns its ops config for the picker.
func handleSharedTree(w http.ResponseWriter, app string) {
	unlock := lockRuntimeLifecycle("shared tree " + app)
	defer unlock()
	watcher, err := pauseForLogin("share", app)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer watcher.resume()

	if err := opsLoginForApp(app); err != nil {
		http.Error(w, "Failed to log in as "+app+": "+err.Error(), http.StatusBadGateway)
		return
	}
	tree, err := opsConfigTree()
	if err != nil {
		http.Error(w, "Failed to read ops configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"app":    app,
		"prefix": sharedVarPrefix(app),
		"tree":   tree,
	})
}

// handleSharedGet returns the app's declarations in effective form, so the
// picker can pre-check what is already shared.
func handleSharedGet(w http.ResponseWriter, app string) {
	declared := loadSharedEnv(app)
	vars := make([]sharedVarRequest, 0, len(declared))
	for rawName, rawValue := range declared {
		path, ok := sharedPathOf(rawValue)
		if !ok {
			continue
		}
		vars = append(vars, sharedVarRequest{Name: expandSharedName(rawName, app), Path: path})
	}
	sort.Slice(vars, func(i, j int) bool { return vars[i].Name < vars[j].Name })

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"app":    app,
		"prefix": sharedVarPrefix(app),
		"vars":   vars,
	})
}

// handleSharedSave writes the app's whole declaration and resolves it into the
// pool. The request carries the full selection: saving replaces the file, so a
// variable the user unchecked is dropped.
func handleSharedSave(w http.ResponseWriter, r *http.Request, app string) {
	var request struct {
		Vars []sharedVarRequest `json:"vars"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(request.Vars) > maxPredefinedEnvVars {
		http.Error(w, fmt.Sprintf("Too many shared variables: %d exceeds the limit of %d", len(request.Vars), maxPredefinedEnvVars), http.StatusBadRequest)
		return
	}

	prefix := sharedVarPrefix(app)
	declared := make(map[string]string)
	for _, v := range request.Vars {
		name := strings.TrimSpace(v.Name)
		path := strings.TrimSpace(v.Path)
		if name == "" || path == "" {
			continue
		}
		if !envsafe.NamePattern.MatchString(name) {
			http.Error(w, "Invalid variable name: "+name, http.StatusBadRequest)
			return
		}
		if err := envsafe.CheckEnvField("path of "+name, path); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// The refusal is TOTAL — nothing is written when one name is wrong. A
		// partial save is exactly what would put a colliding entry into the flat
		// pool, leaving a consumer reading another app's database while
		// believing it was this one's.
		if !strings.HasPrefix(name, prefix) || len(name) <= len(prefix) {
			http.Error(w, fmt.Sprintf("Shared variable %q must start with %q", name, prefix), http.StatusBadRequest)
			return
		}
		stored := templateSharedName(name, app)
		if _, exists := declared[stored]; exists {
			http.Error(w, "Duplicate variable name: "+name, http.StatusBadRequest)
			return
		}
		declared[stored] = wrapSharedPath(path)
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, app)
	if _, err := os.Stat(workbenchPath); err != nil {
		http.Error(w, "App "+app+" has no workbench; launch it once before sharing", http.StatusBadRequest)
		return
	}

	unlock := lockRuntimeLifecycle("shared save " + app)
	defer unlock()

	if err := saveSharedEnv(app, declared); err != nil {
		http.Error(w, "Failed to write "+sharedEnvFileName+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	// A failed commit or resolution keeps what was saved; both are reported.
	var warnings []string
	if err := commitSharedEnv(workbenchPath); err != nil {
		warnings = append(warnings, "Saved, but "+sharedEnvFileName+" could not be committed ("+err.Error()+"), so it will not travel with a clone. Save again to retry.")
	}

	stored, err := refreshSharedWhileEditing("share", app)
	response := map[string]interface{}{
		"app":      app,
		"declared": len(declared),
		"resolved": len(stored),
		"vars":     stored,
	}
	if err != nil {
		// The declaration is written; only the resolution failed. Report it
		// without losing the edit — the next launch resolves it.
		log.Printf("Warning: failed to resolve shared variables for %s: %s", app, err)
		warnings = append(warnings, "Saved, but the values could not be resolved: "+err.Error())
		response["resolved"] = 0
		delete(response, "vars")
	}
	if len(warnings) > 0 {
		response["warning"] = strings.Join(warnings, "\n")
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// sharedListEntry describes one app-produced variable for the Configure page
// and the add-from-shared picker. Values are not included: the pool endpoint
// carries those.
type sharedListEntry struct {
	Name string `json:"name"`
	App  string `json:"app"`
	Path string `json:"path"`
}

// handleSharedList returns every app-produced variable across the workspace.
func handleSharedList(w http.ResponseWriter, _ *http.Request) {
	cfg, err := loadTrustantConfig()
	if err != nil {
		http.Error(w, "Failed to read configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}
	entries := make([]sharedListEntry, 0)
	for _, app := range sharedProducingApps(cfg) {
		for rawName, rawValue := range loadSharedEnv(app) {
			path, ok := sharedPathOf(rawValue)
			if !ok {
				continue
			}
			entries = append(entries, sharedListEntry{
				Name: expandSharedName(rawName, app),
				App:  app,
				Path: path,
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"vars": entries})
}
