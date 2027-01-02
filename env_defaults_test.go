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
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func strp(s string) *string { return &s }

func TestParseEnvDistDefaults(t *testing.T) {
	for line, want := range map[string]EnvBinding{
		"A=?hello":               {Name: "A", HasDefault: true, Default: "hello"},
		"export A=? b=c #d ? ":   {Name: "A", HasDefault: true, Default: "b=c #d ?"},
		`A=?"quoted value"`:      {Name: "A", HasDefault: true, Default: "quoted value"},
		`A=?say "hi"`:            {Name: "A", HasDefault: true, Default: `say "hi"`},
		"A=?":                    {Name: "A", HasDefault: true},
		"A=":                     {Name: "A"},
		"A=*__DB":                {Name: "A", Pattern: "*__DB"},
		"A=?${{OTHER__SECRET}}":  {Name: "A"}, // an import to confirm, never a default
		"A=?x ${{NOT_A_REF}} y ": {Name: "A", HasDefault: true, Default: "x ${{NOT_A_REF}} y"},
	} {
		if got, ok := parseEnvDistLine(line); !ok || got != want {
			t.Errorf("%q: %+v, want %+v", line, got, want)
		}
	}
	for _, value := range []string{"", "x", `"both"`, `'one'`, `"`, "a=b", "?", "# no comment"} {
		b := EnvBinding{Name: "A", HasDefault: true, Default: value}
		if got, _ := parseEnvDistLine(b.line()); got != b {
			t.Errorf("%q written as %q reads back as %+v", value, b.line(), got)
		}
	}
}

// Starting an app gives its variables their defaults and asks nothing; a value
// already there stays, also when the default changes.
func TestDefaultsInitializeTheApp(t *testing.T) {
	workbench := bindTestApp(t, map[string]string{"KEPT": "mine"}, map[string]string{"GREETING": "from the pool", "OPTIONAL": "from the pool"},
		"GREETING=?hello\nKEPT=?other\nOPTIONAL=?\nOPS_USER=?evil\n")
	if pending, err := pendingImports("demo"); err != nil || len(pending) != 0 {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	if err := initEnvDefaults("demo"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadWorkspaceConfig()
	if dev := cfg.Apps["demo"].Development; dev["GREETING"] != "hello" || dev["KEPT"] != "mine" || len(dev) != 2 {
		t.Errorf("development: %v", dev)
	}
	if cfg.Apps["demo"].Password != "p" {
		t.Error("the password was lost")
	}
	if err := generateAppEnvFiles("demo"); err != nil {
		t.Fatal(err)
	}
	env := parseEnvFile(filepath.Join(workbench, ".env"))
	if v, there := env["OPTIONAL"]; env["GREETING"] != "hello" || env["KEPT"] != "mine" || env["OPS_USER"] != "demo" || !there || v != "" {
		t.Errorf(".env: %v", env)
	}
	writeTestFile(t, filepath.Join(workbench, ".env.dist"), "GREETING=?changed\n")
	if err := initEnvDefaults("demo"); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := loadWorkspaceConfig(); cfg.Apps["demo"].Development["GREETING"] != "hello" {
		t.Error("a new default must not replace the value")
	}
}

// A cloned app must not take a shared secret through its default.
func TestDefaultCannotTakeASharedVariable(t *testing.T) {
	bindTestApp(t, nil, map[string]string{"BILLING__DB": "secret"}, "X=?${{BILLING__DB}}\n")
	if err := initEnvDefaults("demo"); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := loadWorkspaceConfig(); len(cfg.Apps["demo"].Development) != 0 {
		t.Errorf("development: %v", cfg.Apps["demo"].Development)
	}
	if pending, _ := pendingImports("demo"); len(pending) != 1 || pending[0].Value != "" {
		t.Errorf("it must be asked for: %+v", pending)
	}
}

// Publishing asks for the production value, with the default typed in.
func TestDefaultIsPendingInProduction(t *testing.T) {
	const host = "https://openserverless.dev"
	cfg := productionTestConfig(map[string]string{"GREETING": "dev value"}, map[string]string{"OPS_APIHOST": host})
	setupProductionApp(t, cfg, "GREETING=?hello\nOPTIONAL=?\n")
	pending := pendingProductionImports(cfg, "demoapp", host)
	if len(pending) != 1 || pending[0].Name != "GREETING" || pending[0].Default != "hello" || pending[0].Value != "" {
		t.Fatalf("pending: %+v", pending)
	}
	if err := generateAppEnvFiles("demoapp"); err != nil {
		t.Fatal(err)
	}
	if v := parseEnvFile(filepath.Join(settings.WorkbenchDir, "demoapp", ".env.production"))["GREETING"]; v != "" {
		t.Errorf("unconfirmed, yet in .env.production: %q", v)
	}
	if err := applyImportChoices("demoapp", nil, map[string]string{"GREETING": "hello"}, true, host); err != nil {
		t.Fatal(err)
	}
	saved, _ := loadTrustantConfig()
	if pending := pendingProductionImports(saved, "demoapp", host); len(pending) != 0 {
		t.Errorf("still pending: %+v", pending)
	}
}

// postEnvRows saves the rows of the env editor of demo.
func postEnvRows(t *testing.T, vars ...EnvVar) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"vars": vars})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handlePostAppConfig(rec, httptest.NewRequest("POST", "/api/appconfig/demo", strings.NewReader(string(body))), "demo", "")
	return rec.Code, rec.Body.String()
}

// The env editor writes the defaults in .env.dist, touching no other line, and
// commits it.
func TestEnvEditorSavesDefaults(t *testing.T) {
	const imports = "# what the app needs\nDB=*__POSTGRESDB\n\n"
	workbench := bindTestApp(t, map[string]string{"OLD": "1"}, nil, imports+"GONE=?x\nCHANGED=?before\nOPTIONAL=?\n")
	gitRun(t, workbench, "init", "-q", ".")
	gitRun(t, workbench, "config", "user.name", "t")
	gitRun(t, workbench, "config", "user.email", "t@example.com")
	gitRun(t, workbench, "add", ".env.dist")
	gitRun(t, workbench, "commit", "-qm", "first")
	dist := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(workbench, ".env.dist"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	save := func(vars ...EnvVar) {
		t.Helper()
		if code, answer := postEnvRows(t, vars...); code != 200 {
			t.Fatalf("%d %s", code, answer)
		}
	}

	db, optional := EnvVar{Name: "DB"}, EnvVar{Name: "OPTIONAL", DefaultValue: strp("")}
	save(db, optional, EnvVar{Name: "OLD", DevValue: "1"}, EnvVar{Name: "CHANGED", DevValue: "mine", DefaultValue: strp("after")},
		EnvVar{Name: "FRESH", DefaultValue: strp(" a=b ")})
	const want = imports + "CHANGED=?after\nOPTIONAL=?\nFRESH=?a=b\n"
	if got := dist(); got != want {
		t.Errorf(".env.dist:\n%s", got)
	}
	if got, err := gitOutput(workbench, "show", "HEAD:.env.dist"); err != nil || strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("not committed: %v\n%s", err, got)
	}
	cfg, _ := loadWorkspaceConfig()
	if dev := cfg.Apps["demo"].Development; dev["FRESH"] != "a=b" || dev["CHANGED"] != "mine" || dev["OLD"] != "1" || len(dev) != 3 {
		t.Errorf("development: %v", dev)
	}

	// The editor shows them, as the app's own variables.
	for _, v := range getAppConfigVars(t, "demo") {
		switch v.Name {
		case "FRESH", "CHANGED", "OPTIONAL":
			if v.DefaultValue == nil || v.Imported {
				t.Errorf("%+v", v)
			}
		case "DB", "OLD":
			if v.DefaultValue != nil || v.Imported != (v.Name == "DB") {
				t.Errorf("%+v", v)
			}
		}
	}

	// A client that knows nothing of defaults changes none of them.
	old := []EnvVar{db, {Name: "OPTIONAL"}, {Name: "OLD", DevValue: "1"}, {Name: "CHANGED", DevValue: "2"}, {Name: "FRESH", DevValue: "3"}}
	save(old...)
	if got := dist(); got != want {
		t.Errorf("an older client changed .env.dist:\n%s", got)
	}

	// A bad row writes nothing at all.
	for message, bad := range map[string]EnvVar{
		"imported":      {Name: "DB", DefaultValue: strp("x")},
		"shared":        {Name: "NEW", DefaultValue: strp("${{A__B}}")},
		"line breaks":   {Name: "NEW", DefaultValue: strp("a\nEVIL=?b")},
		"variable name": {Name: "NOT GOOD", DefaultValue: strp("x")},
		"has no value":  {Name: "NEW", DefaultValue: strp("")},
		"no name":       {DefaultValue: strp("x")},
	} {
		code, answer := postEnvRows(t, append(old[1:len(old):len(old)], bad, EnvVar{Name: "GOOD", DefaultValue: strp("x")})...)
		if code != 400 || !strings.Contains(answer, message) {
			t.Errorf("%s: %d %s", message, code, answer)
		}
		if dist() != want {
			t.Fatalf("%s: a refused save wrote .env.dist", message)
		}
	}

	// Emptied, or its row deleted: the line goes away.
	save(db, optional, EnvVar{Name: "CHANGED", DevValue: "2", DefaultValue: strp("")})
	if got := dist(); got != imports+"OPTIONAL=?\n" {
		t.Errorf(".env.dist:\n%s", got)
	}

	// The Import tab does not list them and does not delete them.
	rec := httptest.NewRecorder()
	writeImports(rec, "demo", false, "")
	var tab struct {
		Bindings []EnvBinding `json:"bindings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tab); err != nil || len(tab.Bindings) != 1 || tab.Bindings[0].Name != "DB" {
		t.Errorf("Import tab: %v %s", err, rec.Body.String())
	}
	if err := saveImportBindings("demo", []EnvBinding{{Name: "DB", Pattern: "*__X"}}); err != nil {
		t.Fatal(err)
	}
	if got := dist(); got != "OPTIONAL=?\nDB=*__X\n" {
		t.Errorf("after the Import tab:\n%s", got)
	}
	for _, b := range []EnvBinding{{Name: "OPTIONAL"}, {Name: "Z", Pattern: "?x"}} {
		if err := saveImportBindings("demo", []EnvBinding{b}); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}

// An app never launched has nowhere to write a default: the save says so and
// stores nothing.
func TestDefaultNeedsACheckout(t *testing.T) {
	workbench := bindTestApp(t, nil, nil, "")
	if err := os.RemoveAll(workbench); err != nil {
		t.Fatal(err)
	}
	if code, answer := postEnvRows(t, EnvVar{Name: "A", DevValue: "1", DefaultValue: strp("x")}); code != 400 || !strings.Contains(answer, "launch it once") {
		t.Errorf("%d %s", code, answer)
	}
	if cfg, _ := loadWorkspaceConfig(); len(cfg.Apps["demo"].Development) != 0 {
		t.Errorf("stored: %v", cfg.Apps["demo"].Development)
	}
	if code, answer := postEnvRows(t, EnvVar{Name: "A", DevValue: "1"}); code != 200 {
		t.Errorf("a value alone can be saved: %d %s", code, answer)
	}
}

// The UI launch and the MCP init both prepare the workbench here: a repository
// with defaults starts with no question, in a new checkout and in a reused one.
func TestPrepareWorkbenchTakesTheDefaults(t *testing.T) {
	installFakeOpsSession(t)
	addSharedApps(t)
	workbench := filepath.Join(settings.WorkbenchDir, "demoapp")
	if err := os.RemoveAll(workbench); err != nil {
		t.Fatal(err)
	}
	bare, _ := makeSavedApp(t, "demoapp")
	writeTestFile(t, filepath.Join(workbench, ".env.dist"), "GREETING=?hello\n")
	gitRun(t, workbench, "add", "-f", ".env.dist")
	gitRun(t, workbench, "commit", "-qm", "defaults")
	gitRun(t, workbench, "push", "-q", bare, "HEAD:main")
	if err := os.RemoveAll(workbench); err != nil {
		t.Fatal(err)
	}
	for _, pass := range []string{"new checkout", "reused checkout"} {
		if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
			cfg.ensureApp("demoapp").Development = nil
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := prepareWorkbench("demoapp", func() {}); err != nil {
			t.Fatalf("%s: %v", pass, err)
		}
		if v := parseEnvFile(filepath.Join(workbench, ".env"))["GREETING"]; v != "hello" {
			t.Errorf("%s: .env has %q", pass, v)
		}
		if cfg, _ := loadWorkspaceConfig(); cfg.Apps["demoapp"].Development["GREETING"] != "hello" {
			t.Errorf("%s: not in the configuration", pass)
		}
	}
}
