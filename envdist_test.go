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
	"encoding/json"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

// envDistTestApp wires settings.WorkspaceDir/WorkbenchDir at temp locations, saves an app
// config, and returns the workbench path for the app.
func envDistTestApp(t *testing.T, name string, dev, prod map[string]string) string {
	t.Helper()

	root := t.TempDir()
	origWorkspace, origWorkbench := settings.WorkspaceDir, settings.WorkbenchDir
	settings.WorkspaceDir = filepath.Join(root, "workspace")
	settings.WorkbenchDir = filepath.Join(root, "workbench")
	t.Cleanup(func() {
		settings.WorkspaceDir = origWorkspace
		settings.WorkbenchDir = origWorkbench
	})

	workbenchPath := filepath.Join(settings.WorkbenchDir, name)
	if err := os.MkdirAll(workbenchPath, 0755); err != nil {
		t.Fatalf("create workbench: %s", err)
	}

	cfg := &trustantConfig{Apps: map[string]*AppConfig{
		name: {Password: "secret-password", Development: dev, Production: prod},
	}}
	if err := saveWorkspaceConfig(cfg); err != nil {
		t.Fatalf("save workspace config: %s", err)
	}
	return workbenchPath
}

// .env.dist is a SOURCE file now, not a generated one: it declares what the app
// imports from the shared pool, and the Import tab owns it. A generator that
// rewrote it would erase the user's patterns on every launch, which is the whole
// point of this change (spec/19-import.md).
func TestGenerateAppEnvFilesLeavesEnvDistAlone(t *testing.T) {
	workbenchPath := envDistTestApp(t, "demo",
		map[string]string{"STRIPE_KEY": "sk_live_secret", "ALPHA": "a"},
		map[string]string{"SENTRY_DSN": "https://sentry.example.test"})

	// A hand-written manifest carrying a wildcard pattern.
	declared := "EXT_POSTGRESQLURL=*__POSTGRESDB\nDATABASE_PASSWORD=\n"
	distPath := filepath.Join(workbenchPath, ".env.dist")
	if err := os.WriteFile(distPath, []byte(declared), 0644); err != nil {
		t.Fatalf("write .env.dist: %s", err)
	}

	if err := generateAppEnvFiles("demo"); err != nil {
		t.Fatalf("generateAppEnvFiles: %s", err)
	}

	data, err := os.ReadFile(distPath)
	if err != nil {
		t.Fatalf("read .env.dist: %s", err)
	}
	if string(data) != declared {
		t.Fatalf(".env.dist was rewritten:\n%s\nwant\n%s", data, declared)
	}
}

// An app with no manifest must not acquire one from its configured variables.
func TestGenerateAppEnvFilesDoesNotCreateEnvDist(t *testing.T) {
	workbenchPath := envDistTestApp(t, "demo", map[string]string{"STRIPE_KEY": "sk_live"}, nil)

	if err := generateAppEnvFiles("demo"); err != nil {
		t.Fatalf("generateAppEnvFiles: %s", err)
	}
	if _, err := os.Stat(filepath.Join(workbenchPath, ".env.dist")); !os.IsNotExist(err) {
		t.Fatalf(".env.dist must not be generated, err=%v", err)
	}
}

// writeEnvDistBindings reports whether it changed anything: the flag gates the
// auto-commit, so a false positive means an empty commit on every save.
func TestWriteEnvDistBindingsReportsUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env.dist")
	bindings := []EnvBinding{{Name: "ALPHA"}, {Name: "EXT_URL", Pattern: "*__POSTGRESDB"}}

	changed, err := writeEnvDistBindings(path, bindings)
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v, want changed", changed, err)
	}
	changed, err = writeEnvDistBindings(path, bindings)
	if err != nil || changed {
		t.Fatalf("second write: changed=%v err=%v, want unchanged", changed, err)
	}

	// The pattern is what makes this file a source: it must survive the round trip.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %s", err)
	}
	if string(data) != "ALPHA=\nEXT_URL=*__POSTGRESDB\n" {
		t.Fatalf("serialized form = %q", data)
	}

	// Emptying it removes the file: an app that imports nothing declares nothing.
	if changed, err = writeEnvDistBindings(path, nil); err != nil || !changed {
		t.Fatalf("emptying: changed=%v err=%v, want changed", changed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale manifest not removed: err=%v", err)
	}
	if changed, err = writeEnvDistBindings(path, nil); err != nil || changed {
		t.Fatalf("absent manifest: changed=%v err=%v, want no change", changed, err)
	}
}

// An app cloned into the workspace but never launched has no workbench checkout.
// Saving its config must not fail.
func TestGenerateAppEnvFilesSkipsMissingWorkbench(t *testing.T) {
	root := t.TempDir()
	origWorkspace, origWorkbench := settings.WorkspaceDir, settings.WorkbenchDir
	settings.WorkspaceDir = filepath.Join(root, "workspace")
	settings.WorkbenchDir = filepath.Join(root, "workbench")
	t.Cleanup(func() {
		settings.WorkspaceDir = origWorkspace
		settings.WorkbenchDir = origWorkbench
	})
	if err := os.MkdirAll(settings.WorkbenchDir, 0755); err != nil {
		t.Fatalf("create workbench root: %s", err)
	}
	if err := saveWorkspaceConfig(&trustantConfig{Apps: map[string]*AppConfig{
		"truchat": {Password: "p", Development: map[string]string{"STRIPE_KEY": "sk"}},
	}}); err != nil {
		t.Fatalf("save config: %s", err)
	}

	if err := generateAppEnvFiles("truchat"); err != nil {
		t.Fatalf("generateAppEnvFiles without a workbench checkout: %s", err)
	}
	if _, err := os.Stat(filepath.Join(settings.WorkbenchDir, "truchat")); !os.IsNotExist(err) {
		t.Fatalf("workbench checkout must not be created here: err=%v", err)
	}

	if err := os.MkdirAll(filepath.Join(settings.WorkbenchDir, "truchat"), 0755); err != nil {
		t.Fatalf("create checkout: %s", err)
	}
	if err := generateAppEnvFiles("truchat"); err != nil {
		t.Fatalf("generateAppEnvFiles after checkout exists: %s", err)
	}
	env, err := os.ReadFile(filepath.Join(settings.WorkbenchDir, "truchat", ".env"))
	if err != nil {
		t.Fatalf("read .env: %s", err)
	}
	if !strings.Contains(string(env), "STRIPE_KEY=sk") || !strings.Contains(string(env), "OPS_USER=truchat") {
		t.Fatalf(".env not fully generated: %s", env)
	}
}

// The env editor holds only variables that have a value. A blank row is not an
// under-specified variable to carry along: it belongs in .env.dist, and this is
// the half of the disjunction that enforces it.
func TestPostAppConfigRejectsEmptyValue(t *testing.T) {
	envDistTestApp(t, "demo", map[string]string{"ALPHA": "a"}, nil)

	body, err := json.Marshal(map[string]interface{}{
		"vars": []EnvVar{{Name: "ALPHA", DevValue: "a"}, {Name: "BLANK"}},
	})
	if err != nil {
		t.Fatalf("marshal: %s", err)
	}
	req := httptest.NewRequest("POST", "/api/appconfig/demo", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	handlePostAppConfig(rec, req, "demo", filepath.Join(settings.WorkspaceDir, "workspace", "demo"))

	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "BLANK") {
		t.Fatalf("error must name the offending variable: %s", rec.Body.String())
	}

	// Total refusal: the good row must not have been written either.
	cfg, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatalf("load config: %s", err)
	}
	if _, ok := cfg.Apps["demo"].Development["BLANK"]; ok {
		t.Fatal("BLANK must not be stored")
	}
}

// A row with a value and no name used to be dropped while the page said
// "Configuration saved". It is refused, whole save included, and neither the
// answer nor the log repeats the value.
func TestPostAppConfigRejectsValueWithoutName(t *testing.T) {
	const secret = "s3cret-value"
	for label, row := range map[string]EnvVar{
		"development": {DevValue: secret},
		"production":  {ProdValue: secret},
		"spaces":      {Name: "  ", DevValue: secret},
	} {
		t.Run(label, func(t *testing.T) {
			envDistTestApp(t, "demo", map[string]string{"ALPHA": "a"}, nil)
			var logged bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(previous) })

			body, err := json.Marshal(map[string]interface{}{
				"vars": []EnvVar{{Name: "ALPHA", DevValue: "changed"}, row},
			})
			if err != nil {
				t.Fatalf("marshal: %s", err)
			}
			rec := httptest.NewRecorder()
			handlePostAppConfig(rec, httptest.NewRequest("POST", "/api/appconfig/demo", strings.NewReader(string(body))), "demo", "")
			if rec.Code != 400 {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "Variable 2 has a value but no name") {
				t.Fatalf("the error must say which row has no name: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String()+logged.String(), secret) {
				t.Fatal("the value must not appear in the answer or in the log")
			}
			cfg, err := loadWorkspaceConfig()
			if err != nil {
				t.Fatalf("load config: %s", err)
			}
			if got := cfg.Apps["demo"].Development; len(got) != 1 || got["ALPHA"] != "a" {
				t.Fatalf("development = %v, want it unchanged", got)
			}
		})
	}
}

// A row with neither a name nor a value holds nothing to lose.
func TestPostAppConfigIgnoresEmptyRow(t *testing.T) {
	envDistTestApp(t, "demo", map[string]string{"ALPHA": "a"}, nil)
	app := saveAppConfigVars(t, "demo", []EnvVar{{Name: "ALPHA", DevValue: "a2"}, {}})
	if len(app.Development) != 1 || app.Development["ALPHA"] != "a2" {
		t.Fatalf("development = %v, want only ALPHA=a2", app.Development)
	}
}

// An unresolved import legitimately arrives with no value: it is declared in
// .env.dist, so the editor must pass it through rather than refusing the save.
func TestPostAppConfigAllowsBlankImportRow(t *testing.T) {
	workbenchPath := envDistTestApp(t, "demo", map[string]string{"ALPHA": "a"}, nil)
	if err := os.WriteFile(filepath.Join(workbenchPath, ".env.dist"),
		[]byte("EXT_URL=*__POSTGRESDB\n"), 0644); err != nil {
		t.Fatalf("write .env.dist: %s", err)
	}

	body, err := json.Marshal(map[string]interface{}{
		"vars": []EnvVar{{Name: "ALPHA", DevValue: "a"}, {Name: "EXT_URL"}},
	})
	if err != nil {
		t.Fatalf("marshal: %s", err)
	}
	req := httptest.NewRequest("POST", "/api/appconfig/demo", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	handlePostAppConfig(rec, req, "demo", filepath.Join(settings.WorkspaceDir, "workspace", "demo"))

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// A save rebuilds the development map from the posted rows. The binding is the
// variable's own value, so it travels with its row and survives — there is no
// sidecar entry for the editor to drop.
func TestPostAppConfigPreservesImportChoices(t *testing.T) {
	envDistTestApp(t, "demo", map[string]string{
		"ALPHA": "a",
	}, nil)

	body, err := json.Marshal(map[string]interface{}{
		"vars": []EnvVar{
			{Name: "ALPHA", DevValue: "a2"},
			{Name: "EXT_URL", DevValue: importRef("APPSUITE__POSTGRESDB")},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %s", err)
	}
	req := httptest.NewRequest("POST", "/api/appconfig/demo", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	handlePostAppConfig(rec, req, "demo", filepath.Join(settings.WorkspaceDir, "workspace", "demo"))
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	cfg, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatalf("load config: %s", err)
	}
	if got := cfg.Apps["demo"].Development["EXT_URL"]; got != importRef("APPSUITE__POSTGRESDB") {
		t.Fatalf("stored value = %q, want the reference preserved", got)
	}
}

// getAppConfigVars and saveAppConfigVars do what the env editor does: load the
// rows, then post every one of them back with the values it loaded.
func getAppConfigVars(t *testing.T, app string) []EnvVar {
	t.Helper()
	rec := httptest.NewRecorder()
	handleGetAppConfig(rec, httptest.NewRequest("GET", "/api/appconfig/"+app, nil), app, "")
	var got AppEnvConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode appconfig: %s: %s", err, rec.Body.String())
	}
	for i := range got.Vars {
		dev, prod := got.Vars[i].DevValue, got.Vars[i].ProdValue
		got.Vars[i].DevLoaded, got.Vars[i].ProdLoaded = &dev, &prod
	}
	return got.Vars
}

func saveAppConfigVars(t *testing.T, app string, vars []EnvVar) *AppConfig {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{"vars": vars})
	if err != nil {
		t.Fatalf("marshal: %s", err)
	}
	rec := httptest.NewRecorder()
	handlePostAppConfig(rec, httptest.NewRequest("POST", "/api/appconfig/"+app, strings.NewReader(string(body))), app, "")
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	cfg, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatalf("load config: %s", err)
	}
	return cfg.Apps[app]
}

// The editor posts the read-only OPS_* rows too. Storing their development
// values froze the apihost and password of that day into every later .env.
func TestPostAppConfigDropsComputedDevelopmentValues(t *testing.T) {
	workbenchPath := envDistTestApp(t, "demo", map[string]string{"ALPHA": "a"},
		map[string]string{"OPS_APIHOST": "https://prod.example.test"})
	t.Setenv("OPS_APIHOST", "http://first.example.test")

	app := saveAppConfigVars(t, "demo", getAppConfigVars(t, "demo"))
	if len(app.Development) != 1 || app.Development["ALPHA"] != "a" {
		t.Fatalf("development = %v, want only ALPHA", app.Development)
	}
	if len(app.Production) != 1 || app.Production["OPS_APIHOST"] != "https://prod.example.test" {
		t.Fatalf("production = %v, want the user's OPS_APIHOST only", app.Production)
	}

	t.Setenv("OPS_APIHOST", "http://second.example.test")
	if err := generateAppEnvFiles("demo"); err != nil {
		t.Fatalf("generateAppEnvFiles: %s", err)
	}
	env := parseEnvFile(filepath.Join(workbenchPath, ".env"))
	if env["OPS_APIHOST"] != developmentAPIHost() {
		t.Fatalf(".env OPS_APIHOST = %q, want %q", env["OPS_APIHOST"], developmentAPIHost())
	}
}

// A config already holding frozen copies recovers without any save.
func TestGenerateAppEnvFilesIgnoresStoredFixedKeys(t *testing.T) {
	workbenchPath := envDistTestApp(t, "demo", map[string]string{
		"ALPHA": "a", "OPS_USER": "old", "OPS_PASSWORD": "old-password",
		"OPS_APIHOST": "http://old.example.test", "OPS_REPO": "old/repo", "OPS_SKILLS": "old/skills",
	}, map[string]string{"OPS_PASSWORD": "prod-password"})

	if err := generateAppEnvFiles("demo"); err != nil {
		t.Fatalf("generateAppEnvFiles: %s", err)
	}
	env := parseEnvFile(filepath.Join(workbenchPath, ".env"))
	if env["ALPHA"] != "a" || env["OPS_USER"] != "demo" || env["OPS_PASSWORD"] != "secret-password" ||
		env["OPS_APIHOST"] != developmentAPIHost() || env["OPS_REPO"] == "old/repo" || env["OPS_SKILLS"] != settings.OpsSkills {
		t.Fatalf(".env = %v, want the computed fixed values", env)
	}
	if prod := parseEnvFile(filepath.Join(workbenchPath, ".env.production")); prod["OPS_PASSWORD"] != "prod-password" {
		t.Fatalf(".env.production = %v, want the stored password", prod)
	}
}

// importEditorApp is an app importing EXT_URL from two possible producers, with
// a production host offering both.
func importEditorApp(t *testing.T, dev map[string]string) {
	t.Helper()
	workbenchPath := envDistTestApp(t, "demo", dev, map[string]string{"OPS_APIHOST": "https://prod.example.test"})
	if err := os.WriteFile(filepath.Join(workbenchPath, ".env.dist"), []byte("EXT_URL=*__DB\n"), 0644); err != nil {
		t.Fatalf("write .env.dist: %s", err)
	}
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.Apps["billing"], cfg.Apps["crm"] = &AppConfig{}, &AppConfig{}
		cfg.PredefinedEnv = map[string]string{"BILLING__DB": "db://billing", "CRM__DB": "db://crm"}
		cfg.SharedProduction = map[string]map[string]map[string]string{"prod.example.test": {
			"billing": {"BILLING__DB": "db://billing-prod"},
			"crm":     {"CRM__DB": "db://crm-prod"},
		}}
		return nil
	}); err != nil {
		t.Fatalf("save config: %s", err)
	}
}

// The pull-down records the choice on its own endpoint. The rows saved after
// that still show the value of the old producer, or none for a first choice.
func TestPostAppConfigKeepsChoiceMadeWhileOpen(t *testing.T) {
	for name, dev := range map[string]map[string]string{
		"first choice": {"ALPHA": "a"},
		"re-pointed":   {"ALPHA": "a", "EXT_URL": importRef("BILLING__DB")},
	} {
		t.Run(name, func(t *testing.T) {
			importEditorApp(t, dev)
			vars := getAppConfigVars(t, "demo")
			if err := applyImportChoices("demo", map[string]string{"EXT_URL": "CRM__DB"}, nil, false, ""); err != nil {
				t.Fatalf("choose: %s", err)
			}
			app := saveAppConfigVars(t, "demo", vars)
			if got := app.Development["EXT_URL"]; got != importRef("CRM__DB") {
				t.Fatalf("development = %q, want the new choice", got)
			}
			// Production follows development: the old value must not be frozen.
			if got, ok := app.Production["EXT_URL"]; ok {
				t.Fatalf("production = %q, want nothing stored", got)
			}
		})
	}
}

func TestPostAppConfigKeepsReferenceWhenPoolRotated(t *testing.T) {
	importEditorApp(t, map[string]string{"EXT_URL": importRef("BILLING__DB")})
	vars := getAppConfigVars(t, "demo")
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.PredefinedEnv["BILLING__DB"] = "db://billing-rotated"
		cfg.SharedProduction["prod.example.test"]["billing"]["BILLING__DB"] = "db://billing-prod-rotated"
		return nil
	}); err != nil {
		t.Fatalf("rotate: %s", err)
	}
	app := saveAppConfigVars(t, "demo", vars)
	if got := app.Development["EXT_URL"]; got != importRef("BILLING__DB") {
		t.Fatalf("development = %q, want the reference, not the old secret", got)
	}
	if got, ok := app.Production["EXT_URL"]; ok {
		t.Fatalf("production = %q, want nothing stored", got)
	}
}

// An edited cell is still the user's, and a caller without the loaded values
// keeps the rule it was written for: equal to the resolved value means unchanged.
func TestPostAppConfigImportedCellEdits(t *testing.T) {
	importEditorApp(t, map[string]string{"EXT_URL": importRef("BILLING__DB")})
	vars := getAppConfigVars(t, "demo")
	for i := range vars {
		vars[i].DevLoaded, vars[i].ProdLoaded = nil, nil
	}
	app := saveAppConfigVars(t, "demo", vars)
	if got := app.Development["EXT_URL"]; got != importRef("BILLING__DB") {
		t.Fatalf("without loaded values: development = %q, want the reference", got)
	}

	vars = getAppConfigVars(t, "demo")
	for i := range vars {
		if vars[i].Name == "EXT_URL" {
			vars[i].DevValue, vars[i].ProdValue = "db://typed", "db://typed-prod"
		}
	}
	app = saveAppConfigVars(t, "demo", vars)
	if app.Development["EXT_URL"] != "db://typed" || app.Production["EXT_URL"] != "db://typed-prod" {
		t.Fatalf("typed values not stored: dev=%v prod=%v", app.Development, app.Production)
	}
}

// Clearing the last production value must not leave the old credentials on disk,
// while an app without production values keeps a file that came with its source.
func TestPostAppConfigRemovesClearedProductionFile(t *testing.T) {
	workbenchPath := envDistTestApp(t, "demo", map[string]string{"ALPHA": "a"}, nil)
	path := filepath.Join(workbenchPath, ".env.production")
	if err := os.WriteFile(path, []byte("OWN=1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	save := func(prod string) {
		saveAppConfigVars(t, "demo", []EnvVar{{Name: "ALPHA", DevValue: "a", ProdValue: prod}})
	}

	save("")
	if data, err := os.ReadFile(path); err != nil || string(data) != "OWN=1\n" {
		t.Fatalf("the app's own file changed: %q %v", data, err)
	}
	save("prod-secret")
	if got := parseEnvFile(path)["ALPHA"]; got != "prod-secret" {
		t.Fatalf("ALPHA = %q, want the production value", got)
	}
	save("")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf(".env.production survived the cleared values: %v", err)
	}
}
