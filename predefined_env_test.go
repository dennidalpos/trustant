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
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Predefined environment variables are a palette the user maintains on the
// Configure page. Two properties matter and are easy to break:
//
//  1. Saving anything else must not erase them. saveWorkspaceConfig writes the
//     whole struct, so every omitted field is lost unless something preserves it.
//  2. They must never reach an application on their own. The only path in is the
//     "Use predefined values" button followed by an explicit save.

func withPredefinedEnvWorkspace(t *testing.T, workspaceJSON string) string {
	t.Helper()
	origWorkspace, origWorkbench := WorkspaceDir, WorkbenchDir
	t.Cleanup(func() { WorkspaceDir, WorkbenchDir = origWorkspace, origWorkbench })

	root := t.TempDir()
	WorkspaceDir = filepath.Join(root, "workspace")
	// An empty WorkbenchDir would write the apps' .env files into the module.
	WorkbenchDir = filepath.Join(root, "workbench")
	if err := os.MkdirAll(WorkspaceDir, 0755); err != nil {
		t.Fatalf("mkdir workspace: %s", err)
	}
	if workspaceJSON != "" {
		path := filepath.Join(WorkspaceDir, "trustant.json")
		if err := os.WriteFile(path, []byte(workspaceJSON), 0644); err != nil {
			t.Fatalf("write workspace config: %s", err)
		}
	}
	return root
}

func readPredefinedEnvFromDisk(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(WorkspaceDir, "trustant.json"))
	if err != nil {
		t.Fatalf("read workspace config: %s", err)
	}
	var cfg trustantConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse workspace config: %s", err)
	}
	return cfg.PredefinedEnv
}

func TestPredefinedEnvRoundTrips(t *testing.T) {
	withPredefinedEnvWorkspace(t, "{}")

	body := `{"vars":[{"name":"STRIPE_KEY","value":"sk_live_1"},{"name":"API_URL","value":"https://api.example.com"}]}`
	recorder := httptest.NewRecorder()
	handlePredefinedEnv(recorder, httptest.NewRequest(http.MethodPost, "/api/predefined-env", strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("save returned %d: %s", recorder.Code, recorder.Body.String())
	}

	stored := readPredefinedEnvFromDisk(t)
	if stored["STRIPE_KEY"] != "sk_live_1" || stored["API_URL"] != "https://api.example.com" {
		t.Fatalf("unexpected stored variables: %#v", stored)
	}

	// The GET is sorted so the table renders in a stable order.
	getRecorder := httptest.NewRecorder()
	handlePredefinedEnv(getRecorder, httptest.NewRequest(http.MethodGet, "/api/predefined-env", nil))
	if getRecorder.Code != http.StatusOK {
		t.Fatalf("load returned %d: %s", getRecorder.Code, getRecorder.Body.String())
	}
	var payload struct {
		Vars []PredefinedEnvVar `json:"vars"`
	}
	if err := json.Unmarshal(getRecorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("parse response: %s", err)
	}
	if len(payload.Vars) != 2 || payload.Vars[0].Name != "API_URL" || payload.Vars[1].Name != "STRIPE_KEY" {
		t.Fatalf("expected variables sorted by name, got %#v", payload.Vars)
	}
}

func TestPredefinedEnvRejectsInvalidInput(t *testing.T) {
	cases := map[string]string{
		"invalid name":   `{"vars":[{"name":"has-dash","value":"x"}]}`,
		"leading digit":  `{"vars":[{"name":"1BAD","value":"x"}]}`,
		"embedded space": `{"vars":[{"name":"A B","value":"x"}]}`,
		"duplicate name": `{"vars":[{"name":"DUP","value":"a"},{"name":"DUP","value":"b"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			withPredefinedEnvWorkspace(t, "{}")
			recorder := httptest.NewRecorder()
			handlePredefinedEnv(recorder, httptest.NewRequest(http.MethodPost, "/api/predefined-env", strings.NewReader(body)))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

// A row with neither a name nor a value is how the table shows "not filled in
// yet"; it must not fail the save the user just asked for. An empty value is kept: it records the name
// without yet having anything to offer.
func TestPredefinedEnvDropsBlankRowsButKeepsEmptyValues(t *testing.T) {
	withPredefinedEnvWorkspace(t, "{}")

	body := `{"vars":[{"name":"","value":""},{"name":"  ","value":" "},{"name":"PENDING","value":""}]}`
	recorder := httptest.NewRecorder()
	handlePredefinedEnv(recorder, httptest.NewRequest(http.MethodPost, "/api/predefined-env", strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("save returned %d: %s", recorder.Code, recorder.Body.String())
	}

	stored := readPredefinedEnvFromDisk(t)
	if len(stored) != 1 {
		t.Fatalf("expected only the named variable to survive, got %#v", stored)
	}
	if value, ok := stored["PENDING"]; !ok || value != "" {
		t.Fatalf("expected PENDING to be stored with an empty value, got %#v", stored)
	}
}

// A row with a value and no name used to be dropped while the page said "Saved N
// variables". It is refused, whole save included, and neither the answer nor the
// log repeats the value.
func TestPredefinedEnvRejectsValueWithoutName(t *testing.T) {
	const typed = "typed-value"
	for label, name := range map[string]string{"empty": "", "spaces": "  "} {
		t.Run(label, func(t *testing.T) {
			withPredefinedEnvWorkspace(t, `{"predefined_env": {"ALPHA": "a"}}`)
			var logged bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(previous) })

			body, err := json.Marshal(map[string]interface{}{
				"vars": []PredefinedEnvVar{{Name: "ALPHA", Value: "changed"}, {Name: name, Value: typed}},
			})
			if err != nil {
				t.Fatalf("marshal: %s", err)
			}
			recorder := httptest.NewRecorder()
			handlePredefinedEnv(recorder, httptest.NewRequest(http.MethodPost, "/api/predefined-env", bytes.NewReader(body)))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", recorder.Code, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), "Variable 2 has a value but no name") {
				t.Fatalf("the error must say which row has no name: %s", recorder.Body.String())
			}
			if strings.Contains(recorder.Body.String()+logged.String(), typed) {
				t.Fatal("the value must not appear in the answer or in the log")
			}
			if stored := readPredefinedEnvFromDisk(t); len(stored) != 1 || stored["ALPHA"] != "a" {
				t.Fatalf("stored = %v, want it unchanged", stored)
			}
		})
	}
}

// A provider save must keep the workspace's predefined variables.
func TestPostConfigurationPreservesPredefinedEnv(t *testing.T) {
	withPredefinedEnvWorkspace(t, `{
  "provider": "ollama",
  "predefined_env": {"STRIPE_KEY": "sk_live_1"},
  "apps": {"demo": {"password": "pw", "development": {}, "production": {}}}
}`)

	// A payload that mentions neither predefined_env nor apps, as a stale tab
	// or any non-Configure client would send.
	body := `{"provider":"ollama","base_url":"http://localhost:11434/v1","api_key":"dummy"}`
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(body))
	handlePostConfiguration(recorder, request)

	// The model probe runs and may fail in a test environment; only persistence
	// matters here, and the handler saves before probing.
	stored := readPredefinedEnvFromDisk(t)
	if stored["STRIPE_KEY"] != "sk_live_1" {
		t.Fatalf("saving the configuration erased the predefined variables: %#v", stored)
	}
}

// Cached configuration forms must leave settings owned by other handlers intact.
func TestPostConfigurationIgnoresStaleWorkspaceFields(t *testing.T) {
	withPredefinedEnvWorkspace(t, `{
  "provider": "ollama",
  "current": "demoapp",
  "apps": {"demoapp": {"password": "current-app-password"}},
  "predefined_env": {"HAND_TYPED": "current"},
  "shared_production": {"cluster.test": {"demoapp": {"DEMOAPP__DB": "current"}}},
  "license": "current-license",
  "license_host": "https://cluster.test",
  "license_email": "owner@example.test",
  "provisioning_token": "current-token"
}`)
	before, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatal(err)
	}
	body := `{
  "provider": "ollama", "base_url": "http://localhost:11434/v1", "api_key": "dummy",
  "current": "otherapp",
  "apps": {"otherapp":{"password":"stale-app-password"}},
  "predefined_env": {"HAND_TYPED":"stale"},
  "shared_production": {"cluster.test": {"demoapp":{"DEMOAPP__DB":"stale"}}},
  "license": "stale-license", "license_host": "https://other.test",
  "license_email": "stale@example.test", "provisioning_token": "stale-token"
}`
	recorder := httptest.NewRecorder()
	handlePostConfiguration(recorder, httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(body)))

	after, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatal(err)
	}
	if after.BaseURL != "http://localhost:11434/v1" {
		t.Fatalf("provider settings were not saved: %s", recorder.Body)
	}
	if !reflect.DeepEqual(after.Apps, before.Apps) || after.Current != before.Current {
		t.Error("configuration POST changed app or runtime state")
	}
	if !reflect.DeepEqual(after.PredefinedEnv, before.PredefinedEnv) ||
		!reflect.DeepEqual(after.SharedProduction, before.SharedProduction) {
		t.Error("configuration POST changed shared variables")
	}
	if after.License != before.License || after.LicenseHost != before.LicenseHost ||
		after.LicenseEmail != before.LicenseEmail || after.ProvisioningToken != before.ProvisioningToken {
		t.Error("configuration POST changed license or provisioning settings")
	}
}

func TestConfigurePageSendsOnlyItsOwnSettings(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatal(err)
	}
	_, afterStart, found := strings.Cut(string(source), "function buildConfig()")
	if !found {
		t.Fatal("configure page is missing buildConfig")
	}
	payload, _, found := strings.Cut(afterStart, "function validateNotebookConfiguration()")
	if !found {
		t.Fatal("could not locate the end of buildConfig")
	}
	for _, field := range []string{"apps:", "predefined_env:"} {
		if strings.Contains(payload, field) {
			t.Errorf("buildConfig sends %s, which has a dedicated endpoint", field)
		}
	}
}

// Predefined values are offered, never applied. If they leaked into the merged
// config's app maps or the generated .env, a value would reach an application
// without the user ever seeing it in the editor.
func TestPredefinedEnvIsNotAppliedToApplications(t *testing.T) {
	withPredefinedEnvWorkspace(t, `{
  "predefined_env": {"SHARED_SECRET": "value-from-palette"},
  "apps": {"demo": {"password": "pw", "development": {"DECLARED": ""}, "production": {}}}
}`)

	cfg, err := loadTrustantConfig()
	if err != nil {
		t.Fatalf("load merged config: %s", err)
	}
	if cfg.PredefinedEnv["SHARED_SECRET"] != "value-from-palette" {
		t.Fatalf("predefined variables did not survive the merge: %#v", cfg.PredefinedEnv)
	}
	app := cfg.Apps["demo"]
	if app == nil {
		t.Fatal("expected the demo app to be present")
	}
	if _, leaked := app.Development["SHARED_SECRET"]; leaked {
		t.Error("a predefined variable leaked into the app's development map")
	}
	if _, leaked := app.Production["SHARED_SECRET"]; leaked {
		t.Error("a predefined variable leaked into the app's production map")
	}
}

// The fill rule lives in envtable.js. These assertions pin the three properties
// that make the button safe to press, in the style of setup_test.go and
// screenshot_script_test.go.
func TestApplyPredefinedFillRuleIsConservative(t *testing.T) {
	source, err := os.ReadFile("web/js/envtable.js")
	if err != nil {
		t.Fatalf("read envtable.js: %s", err)
	}
	code := string(source)
	if !strings.Contains(code, "EnvTable.prototype.applyPredefined") {
		t.Fatal("envtable.js does not define applyPredefined")
	}
	fragment := code[strings.Index(code, "EnvTable.prototype.applyPredefined"):]
	if end := strings.Index(fragment, "EnvTable.prototype.save"); end > 0 {
		fragment = fragment[:end]
	}
	for name, needle := range map[string]string{
		"skips readonly rows":           "if (v.readonly) return;",
		"only fills empty dev values":   "if ((v.dev_value || '').trim() !== '') return;",
		"only fills declared variables": "hasOwnProperty.call(predefined, v.name)",
	} {
		if !strings.Contains(fragment, needle) {
			t.Errorf("applyPredefined no longer %s (missing %q)", name, needle)
		}
	}
	// The button must not save on the user's behalf.
	if strings.Contains(fragment, "fetch(") {
		t.Error("applyPredefined must not talk to the backend; the user presses Save")
	}
}

// The "screen that appears when there are variables missing" is now the import
// resolution popup (spec/19-import.md), and it offers the shared pool directly:
// a variable that matches shared variables gets a pull-down of them, which is
// what the old "Use predefined values" button approximated. The guard follows
// the feature to its current home.
func TestMissingEnvScreenOffersSharedValues(t *testing.T) {
	page, err := os.ReadFile("web/applist.html")
	if err != nil {
		t.Fatalf("read applist.html: %s", err)
	}
	source := string(page)
	if !strings.Contains(source, "importResolver.open(") {
		t.Error("the launch gate no longer opens the resolution popup")
	}
	if !strings.Contains(source, "importResolver.resumeLaunch = true") {
		t.Error("resolving must resume the launch it interrupted")
	}

	resolver, err := os.ReadFile("web/js/bind.js")
	if err != nil {
		t.Fatalf("read bind.js: %s", err)
	}
	code := string(resolver)
	if !strings.Contains(code, "setChoice(") || !strings.Contains(code, "<select") {
		t.Error("a matching variable must be offered as a pull-down of shared variables")
	}
	// Without a free-text fallback an app whose producer is not installed here
	// could never be launched.
	if !strings.Contains(code, "setValue(") {
		t.Error("a variable matching nothing must still be fillable by hand")
	}
}

// Importing the palette from a file. Two paths reach predefined_env at
// startup: ./.env.default when it exists, and otherwise the AI variables
// derived from the provider settings already resolved for Pi. Both write the
// workspace layer, both must be idempotent, and neither may overwrite a value
// the user set on the Configure page.

// withPredefinedEnvImportDir puts the process in a temp working directory
// holding a base trustant.json, because loadBaseConfig, loadTrustantConfig
// and the .env.default lookup are all CWD-relative.
func withPredefinedEnvImportDir(t *testing.T, baseJSON, workspaceJSON, defaultEnv string) {
	t.Helper()
	withPredefinedEnvWorkspace(t, workspaceJSON)

	dir := t.TempDir()
	if baseJSON == "" {
		baseJSON = "{}"
	}
	if err := os.WriteFile(filepath.Join(dir, "trustant.json"), []byte(baseJSON), 0644); err != nil {
		t.Fatalf("write base config: %s", err)
	}
	if defaultEnv != "" {
		if err := os.WriteFile(filepath.Join(dir, ".env.default"), []byte(defaultEnv), 0644); err != nil {
			t.Fatalf("write .env.default: %s", err)
		}
	}
	t.Chdir(dir)
}

func workspaceConfigBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(WorkspaceDir, "trustant.json"))
	if err != nil {
		t.Fatalf("read workspace config: %s", err)
	}
	return data
}

// Absence is a no-op, not an error: .env.default is optional.
func TestImportDefaultPredefinedEnvMissingFileIsANoOp(t *testing.T) {
	withPredefinedEnvImportDir(t, "{}", `{"predefined_env":{"KEEP":"mine"}}`, "")
	before := workspaceConfigBytes(t)

	if err := importDefaultPredefinedEnv(); err != nil {
		t.Fatalf("import: %s", err)
	}
	if got := string(workspaceConfigBytes(t)); got != string(before) {
		t.Fatalf("the workspace config was rewritten with nothing to import:\n%s", got)
	}
}

func TestImportDefaultPredefinedEnvImportsIntoEmptyPalette(t *testing.T) {
	withPredefinedEnvImportDir(t, "{}", "{}", "# a comment\n\nSTRIPE_KEY=sk_live_1\nAPI_URL=https://api.example.com\n")

	if err := importDefaultPredefinedEnv(); err != nil {
		t.Fatalf("import: %s", err)
	}
	stored := readPredefinedEnvFromDisk(t)
	if stored["STRIPE_KEY"] != "sk_live_1" || stored["API_URL"] != "https://api.example.com" {
		t.Fatalf("unexpected imported variables: %#v", stored)
	}
}

// Keep existing: the import runs on every start, so it must never clobber an
// edit made on the Configure page — including a name recorded with an empty
// value, which is the deliberate "no value yet" state.
func TestImportDefaultPredefinedEnvKeepsExistingValues(t *testing.T) {
	withPredefinedEnvImportDir(t, "{}",
		`{"predefined_env":{"STRIPE_KEY":"sk_mine","PENDING":""}}`,
		"STRIPE_KEY=sk_from_file\nPENDING=value_from_file\nFRESH=new\n")

	if err := importDefaultPredefinedEnv(); err != nil {
		t.Fatalf("import: %s", err)
	}
	stored := readPredefinedEnvFromDisk(t)
	if stored["STRIPE_KEY"] != "sk_mine" {
		t.Errorf("the file overwrote a value the user had set: %q", stored["STRIPE_KEY"])
	}
	if stored["PENDING"] != "" {
		t.Errorf("an empty recorded value was overwritten by the file: %q", stored["PENDING"])
	}
	if stored["FRESH"] != "new" {
		t.Errorf("a new name from the file was not imported: %#v", stored)
	}
}

// An unusable name must not fail the whole import; the rest of the file still
// applies, and the server's own name rule is what decides.
func TestImportDefaultPredefinedEnvSkipsInvalidNames(t *testing.T) {
	withPredefinedEnvImportDir(t, "{}", "{}", "has-dash=x\n1BAD=y\nGOOD=z\n")

	if err := importDefaultPredefinedEnv(); err != nil {
		t.Fatalf("import: %s", err)
	}
	stored := readPredefinedEnvFromDisk(t)
	if len(stored) != 1 || stored["GOOD"] != "z" {
		t.Fatalf("expected only the valid name to be imported, got %#v", stored)
	}
}

// Nothing new to add must not rewrite the file, or the config churns on every
// restart.
func TestImportDefaultPredefinedEnvDoesNotWriteWhenNothingIsAdded(t *testing.T) {
	withPredefinedEnvImportDir(t, "{}", `{"predefined_env":{"ONLY":"mine"}}`, "ONLY=from_file\n")
	before := workspaceConfigBytes(t)

	if err := importDefaultPredefinedEnv(); err != nil {
		t.Fatalf("import: %s", err)
	}
	if got := string(workspaceConfigBytes(t)); got != string(before) {
		t.Fatalf("the workspace config was rewritten with nothing to add:\n%s", got)
	}
}

// The cap is what stops the config file being used as a data store; the import
// must respect it rather than writing a map POST would then reject.
func TestImportDefaultPredefinedEnvStopsAtTheCap(t *testing.T) {
	existing := make(map[string]string, maxPredefinedEnvVars)
	var file strings.Builder
	for i := 0; i < maxPredefinedEnvVars; i++ {
		existing[fmt.Sprintf("EXISTING_%d", i)] = "x"
	}
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&file, "EXTRA_%d=y\n", i)
	}
	wsJSON, err := json.Marshal(map[string]interface{}{"predefined_env": existing})
	if err != nil {
		t.Fatalf("marshal workspace config: %s", err)
	}
	withPredefinedEnvImportDir(t, "{}", string(wsJSON), file.String())

	if err := importDefaultPredefinedEnv(); err != nil {
		t.Fatalf("import: %s", err)
	}
	if stored := readPredefinedEnvFromDisk(t); len(stored) != maxPredefinedEnvVars {
		t.Fatalf("expected the palette to stop at %d, got %d", maxPredefinedEnvVars, len(stored))
	}
}

// The upload path is frontend-only (no build step), so these assertions pin the
// properties that keep it consistent with parseEnvFile and the server's limits,
// in the style of setup_test.go and screenshot_script_test.go.
func TestConfigurePageImportsEnvFilesConsistently(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatalf("read configure.html: %s", err)
	}
	code := string(source)
	for name, needle := range map[string]string{
		"has an import control":         `id="predefinedEnvFile"`,
		"splits on the first '='":       "line.indexOf('=')",
		"skips comments":                "line.startsWith('#')",
		"enforces the server name rule": "/^[A-Za-z_][A-Za-z0-9_]*$/",
		"enforces the 256 cap":          "merged.length > 256",
		"resets the picker":             "input.value = '';",
		"rejects binary input":          `/[\0`,
	} {
		if !strings.Contains(code, needle) {
			t.Errorf("the file import no longer %s (missing %q)", name, needle)
		}
	}

	// Any text file must be selectable: env files are routinely named
	// .env.local, .env.production or env.txt, and an accept filter greys the
	// real ones out in the OS picker. The binary check above is what replaces it.
	control := code[strings.Index(code, `id="predefinedEnvFile"`):]
	if end := strings.Index(control, ">"); end > 0 {
		control = control[:end]
	}
	if strings.Contains(control, "accept=") {
		t.Errorf("the file picker grew an accept filter, which hides validly-named env files: %s", control)
	}
}

// The palette has no Save button: every mutation persists on its own. A palette
// that needed a separate click was silently lost whenever the user pressed the
// page's own Save Configuration, which navigates away on success.
func TestConfigurePagePersistsPaletteWithoutASaveButton(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatalf("read configure.html: %s", err)
	}
	code := string(source)

	// The button and its handler must be gone, not merely hidden.
	for name, needle := range map[string]string{
		"the Save Variables button":  "predefinedEnvSaveBtn",
		"the Save Variables label":   ">Save Variables<",
		"the old explicit save path": "function savePredefinedEnv(",
	} {
		if strings.Contains(code, needle) {
			t.Errorf("%s is back (found %q): the palette must save on edit", name, needle)
		}
	}

	for name, needle := range map[string]string{
		"routes every mutation through one save path": "async function persistPredefinedEnv(",
		"reads the rows out of the DOM at save time":  "function collectPredefinedEnvRows()",
		"uses that read to build the payload":         "predefinedEnvVars = rows;",
		"marks the name inputs":                       `data-predefined-env="name"`,
		"marks the value inputs":                      `data-predefined-env="value"`,
		"posts to the palette endpoint":               "'/api/predefined-env'",
	} {
		if !strings.Contains(code, needle) {
			t.Errorf("the palette save no longer %s (missing %q)", name, needle)
		}
	}

	// The row inputs must track typing, not only blur.
	rows := code[strings.Index(code, "function renderPredefinedEnv()"):]
	rows = rows[:strings.Index(rows, "// Typing fires oninput per keystroke")]
	if strings.Contains(rows, "onchange=\"updatePredefinedEnv") {
		t.Error("the palette rows went back to onchange, which only commits on blur")
	}
	if strings.Count(rows, "oninput=\"updatePredefinedEnv") != 2 {
		t.Errorf("expected both palette row inputs to bind with oninput:\n%s", rows)
	}
	// ...and blur must flush a pending debounce, or the last keystrokes of an
	// edit the user then navigates away from never reach the server.
	if strings.Count(rows, "onblur=\"flushPredefinedEnv()") != 2 {
		t.Errorf("expected both palette row inputs to flush on blur:\n%s", rows)
	}

	// Typing must be debounced rather than posting once per keystroke.
	if !strings.Contains(code, "PREDEFINED_ENV_DEBOUNCE_MS") {
		t.Error("the edit path no longer debounces, so every keystroke posts")
	}
	// A debounced edit still in flight when the page goes away is exactly the
	// loss this issue was about.
	for _, ev := range []string{"beforeunload", "pagehide"} {
		if !strings.Contains(code, "addEventListener('"+ev+"', flushPredefinedEnv)") {
			t.Errorf("a pending palette edit is no longer flushed on %s", ev)
		}
	}

	// A zero-count save is exactly what the dropped-row bug looked like, so it
	// must never be reported as success.
	if !strings.Contains(code, "if (data.count === 0)") {
		t.Error("a zero-count save is no longer called out separately from a real save")
	}
}

// Adding a row must NOT post: a fresh row has a blank name, the server drops
// blank-name rows, and the resulting "Saved 0 variables" is indistinguishable
// from the silently-dropped-row bug. It persists on the first edit instead.
func TestConfigurePageDoesNotSaveAnEmptyNewRow(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatalf("read configure.html: %s", err)
	}
	code := string(source)
	body := code[strings.Index(code, "function addPredefinedEnvRow()"):]
	body = body[:strings.Index(body, "function removePredefinedEnvRow")]
	if strings.Contains(body, "persistPredefinedEnv") {
		t.Errorf("adding a blank row now posts a no-op save:\n%s", body)
	}
}

// Importing a file must store the merge, not park it in the table behind a
// button that no longer exists.
func TestConfigurePageSavesImportedVariablesImmediately(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatalf("read configure.html: %s", err)
	}
	code := string(source)
	body := code[strings.Index(code, "async function importPredefinedEnvFile("):]
	body = body[:strings.Index(body, "function setPredefinedEnvStatus")]
	if !strings.Contains(body, "persistPredefinedEnv") {
		t.Errorf("an imported env file is no longer saved on import:\n%s", body)
	}
	if strings.Contains(code, "press Save Variables to store them") {
		t.Error("the import still tells the user to press a button that is gone")
	}
}

// Opening the Configure page must never erase the palette.
//
// POST /api/predefined-env replaces the WHOLE set, so any save that posts an
// empty list clears predefined_env in trustant.json. Two paths could reach it:
// a flush firing before GET /api/predefined-env has resolved, and a DOM read of
// a table showing the "No predefined variables yet." placeholder, which has no
// input rows. Both look exactly like "the user cleared the palette" on the wire.
func TestConfigurePageCannotSaveAnUnloadedPalette(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatalf("read configure.html: %s", err)
	}
	code := string(source)

	if !strings.Contains(code, "let predefinedEnvLoaded = false;") {
		t.Error("the palette no longer tracks whether it has loaded, so a save can race the load")
	}

	persist := code[strings.Index(code, "async function persistPredefinedEnv("):]
	persist = persist[:strings.Index(persist, "setPredefinedEnvStatus('Saving…', 'info');")]

	if !strings.Contains(persist, "if (!predefinedEnvLoaded) return;") {
		t.Errorf("a save is no longer gated on the palette having loaded:\n%s", persist)
	}
	// An empty DOM read must abort rather than post an empty set.
	if !strings.Contains(persist, "if (rows.length === 0) return;") {
		t.Errorf("an empty table read can now post an empty set and wipe the palette:\n%s", persist)
	}

	// The flag must be set only after a successful GET. On the failure path
	// predefinedEnvVars is [], and licensing a save there would erase the very
	// palette that could not be read.
	load := code[strings.Index(code, "async function loadPredefinedEnv()"):]
	load = load[:strings.Index(load, "// The table, not the model")]
	set := strings.Index(load, "predefinedEnvLoaded = true;")
	if set < 0 {
		t.Fatalf("loadPredefinedEnv never marks the palette loaded:\n%s", load)
	}
	if set > strings.Index(load, "} catch (e) {") {
		t.Error("the palette is marked loaded outside the success path, so a failed GET licenses a wipe")
	}
}

// Removing the last variable is the one legitimate way to post an empty set, and
// it must keep working: it goes through fromModel, bypassing the empty-read
// guard above. Without this the palette could be filled but never emptied.
func TestConfigurePageCanStillClearTheLastVariable(t *testing.T) {
	source, err := os.ReadFile("web/configure.html")
	if err != nil {
		t.Fatalf("read configure.html: %s", err)
	}
	code := string(source)
	body := code[strings.Index(code, "function removePredefinedEnvRow(index)"):]
	body = body[:strings.Index(body, "// Same rules as parseEnvFile")]
	if !strings.Contains(body, "fromModel: true") {
		t.Errorf("Remove no longer saves fromModel, so clearing the last variable is swallowed:\n%s", body)
	}

	// Removing the last variable is saved, so the page must say so rather than
	// "Nothing to save" (#230). Only an empty model save gets that message: a
	// DOM save with blank names still reports a zero count as nothing saved.
	persist := code[strings.Index(code, "async function persistPredefinedEnv(options)"):]
	persist = persist[:strings.Index(persist, "window.addEventListener('beforeunload'")]
	if !strings.Contains(persist, "const sentEmpty = opts.fromModel && predefinedEnvVars.length === 0;") {
		t.Error("the save no longer records whether Remove posted an empty set")
	}
	removed := strings.Index(persist, "if (data.count === 0 && sentEmpty)")
	nothing := strings.Index(persist, "'Nothing to save: no variables with a name.'")
	if removed < 0 || nothing < 0 || removed > nothing {
		t.Error("an emptied palette is no longer confirmed as removed before the zero-count fallback")
	}
	if !strings.Contains(persist, "'Removed. No shared variables left.', 'ok'") {
		t.Error("removing the last variable no longer reports the removal as saved")
	}
}

// .env.default is a LOCAL TESTING affordance and must never be baked into the
// image. Shipping one would hand every deployment a palette nobody chose, and a
// committed seed is a standing invitation to put a credential in it. An empty
// palette in a deployed pod is the intended state, not a bug — the user fills it
// in on the Configure page.
func TestImageDoesNotShipADefaultEnvPalette(t *testing.T) {
	dockerfile, err := os.ReadFile("image/Dockerfile")
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	if strings.Contains(string(dockerfile), defaultEnvFileName) {
		t.Errorf("image/Dockerfile copies %s into the image; it is for local testing only",
			defaultEnvFileName)
	}
	if _, err := os.Stat("image/env.default"); err == nil {
		t.Error("image/env.default exists; a palette seed must not be committed to the build context")
	}
}

// A successful configure publishes the system's AI endpoint as shared
// variables. The names are system-owned: a failed probe leaves them alone, a
// successful one overwrites them, and the user's own variables are untouched.
func TestConfigureSetsTheAISharedVariables(t *testing.T) {
	withPredefinedEnvWorkspace(t, `{"predefined_env": {"STRIPE_KEY": "sk_live_1", "AI_CHAT_MODEL": "old"}}`)
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())

	answerOK := false
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !answerOK {
			http.Error(w, `{"error":"model not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	t.Cleanup(stub.Close)

	post := func() {
		t.Helper()
		body := fmt.Sprintf(`{
			"provider": "trustant",
			"base_url": %q,
			"api_key": "aip_secret",
			"models": {"qwen3-coder:480b": {"maxToken": 131072, "maxOutput": 32768}},
			"pi": {"default": "qwen3-coder:480b"}
		}`, stub.URL+"/")
		rec := httptest.NewRecorder()
		handlePostConfiguration(rec, httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("save failed: %d: %s", rec.Code, rec.Body)
		}
	}
	check := func(want map[string]string) {
		t.Helper()
		if stored := readPredefinedEnvFromDisk(t); !reflect.DeepEqual(stored, want) {
			t.Fatalf("shared variables = %#v, want %#v", stored, want)
		}
	}

	post()
	check(map[string]string{"STRIPE_KEY": "sk_live_1", "AI_CHAT_MODEL": "old"})

	answerOK = true
	post()
	want := map[string]string{
		"STRIPE_KEY":    "sk_live_1",
		"AI_BASE_URL":   stub.URL,
		"AI_API_KEY":    "aip_secret",
		"AI_CHAT_MODEL": "qwen3-coder:480b",
	}
	check(want)

	// The streamed endpoint goes through the same gate.
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		delete(cfg.PredefinedEnv, "AI_BASE_URL")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handleConfigure(rec, httptest.NewRequest(http.MethodGet, "/api/configure", nil))
	if !strings.HasSuffix(rec.Body.String(), "DONE\n") {
		t.Fatalf("configure did not complete: %s", rec.Body)
	}
	check(want)
}

func TestAISharedVariablesRespectThePoolLimit(t *testing.T) {
	withPredefinedEnvWorkspace(t, "{}")
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.PredefinedEnv = map[string]string{"AI_CHAT_MODEL": "old"}
		for i := len(cfg.PredefinedEnv); i < maxPredefinedEnvVars; i++ {
			cfg.PredefinedEnv[fmt.Sprintf("VAR_%d", i)] = "x"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := &trustantConfig{Provider: "trustant", BaseURL: "https://ai.example.test/v1", Pi: &piConfig{Default: "m"}}
	if err := syncAISharedVariables(cfg); err != nil {
		t.Fatal(err)
	}
	stored := readPredefinedEnvFromDisk(t)
	if _, added := stored["AI_BASE_URL"]; added || len(stored) != maxPredefinedEnvVars || stored["AI_CHAT_MODEL"] != "m" {
		t.Fatalf("%d variables, AI_BASE_URL added = %v, AI_CHAT_MODEL = %q", len(stored), added, stored["AI_CHAT_MODEL"])
	}
}
