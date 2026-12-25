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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/settings"
)

func isolateOpenServerlessCheckerInstall(t *testing.T) string {
	t.Helper()
	origCheckerPath := openServerlessCheckerInstallPathOverride
	origFrontendPath := frontendCheckerInstallPathOverride
	origAppPath := appCheckerInstallPathOverride
	root := t.TempDir()
	checkerInstallPath := filepath.Join(root, "bin", "check_openserverless_actions.sh")
	openServerlessCheckerInstallPathOverride = checkerInstallPath
	frontendCheckerInstallPathOverride = filepath.Join(root, "bin", "check_trustant_frontend.sh")
	appCheckerInstallPathOverride = filepath.Join(root, "bin", "check_trustant_app.sh")
	t.Cleanup(func() {
		openServerlessCheckerInstallPathOverride = origCheckerPath
		frontendCheckerInstallPathOverride = origFrontendPath
		appCheckerInstallPathOverride = origAppPath
	})
	return checkerInstallPath
}

// Project generation follows the Pi/ACP contract even when the workbench path
// is a symlink: standard instructions, MCP config, contract, and checkers are
// generated without creating or rewriting an OpenCode configuration.
func TestGenerateProjectAssetsInProjectDir(t *testing.T) {
	origWorkbench := settings.WorkbenchDir
	t.Cleanup(func() { settings.WorkbenchDir = origWorkbench })
	durableWorkbench := t.TempDir()
	canonicalDurableWorkbench, err := filepath.EvalSymlinks(durableWorkbench)
	if err != nil {
		t.Fatalf("resolve durable workbench: %v", err)
	}
	workbenchAliasParent := t.TempDir()
	settings.WorkbenchDir = filepath.Join(workbenchAliasParent, "workbench")
	if err := os.Symlink(durableWorkbench, settings.WorkbenchDir); err != nil {
		t.Fatalf("symlink workbench: %s", err)
	}
	checkerInstallPath := isolateOpenServerlessCheckerInstall(t)

	app := "demo"
	appDir := filepath.Join(settings.WorkbenchDir, app)
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatalf("mkdir app dir: %s", err)
	}

	// A stale file may remain in an older app checkout. The Pi asset generator
	// must ignore it rather than treating it as current runtime configuration.
	seedData := []byte(`{"legacy":true}`)
	if err := os.WriteFile(filepath.Join(appDir, "opencode.json"), seedData, 0644); err != nil {
		t.Fatalf("seed project config: %s", err)
	}

	if err := generateProjectAssetsForApp(app); err != nil {
		t.Fatalf("generateProjectAssetsForApp: %s", err)
	}

	data, err := os.ReadFile(filepath.Join(appDir, "opencode.json"))
	if err != nil {
		t.Fatalf("read legacy project config: %s", err)
	}
	if string(data) != string(seedData) {
		t.Fatalf("legacy opencode.json must not be rewritten, got %s", data)
	}
	wantContract := filepath.Join(canonicalDurableWorkbench, app, ".openserverless-contract.md")

	// AGENTS.md and the contract belong in the project directory.
	// Checkers remain user-local executables and are not copied into app repos.
	agentsData, err := os.ReadFile(filepath.Join(appDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("AGENTS.md not written to project dir: %s", err)
	}
	agents := string(agentsData)
	if !strings.Contains(agents, "TRUSTANT-MANAGED-AGENTS-BEGIN") ||
		!strings.Contains(agents, "`CLAUDE.md` is a symlink") ||
		!strings.Contains(agents, ".openserverless-contract.md") {
		t.Fatalf("AGENTS.md missing Trustant managed guardrails: %s", agents)
	}
	if _, err := os.Stat(wantContract); err != nil {
		t.Fatalf(".openserverless-contract.md not written to project dir: %s", err)
	}
	// CLAUDE.md is no longer generated: launch links it to AGENTS.md instead,
	// so asset generation must not leave a duplicate behind.
	if _, err := os.Lstat(filepath.Join(appDir, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("CLAUDE.md must not be generated as a copy, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(appDir, "scripts", "check_openserverless_actions.sh")); !os.IsNotExist(err) {
		t.Fatalf("checker should not be copied into app repo, stat err=%v", err)
	}
	checkerInfo, err := os.Stat(checkerInstallPath)
	if err != nil {
		t.Fatalf("check_openserverless_actions.sh not installed: %s", err)
	}
	if checkerInfo.Mode()&0111 == 0 {
		t.Fatalf("check_openserverless_actions.sh should be executable, mode=%s", checkerInfo.Mode())
	}
	for _, path := range []string{frontendCheckerInstallPathOverride, appCheckerInstallPathOverride} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Trustant checker not installed at %s: %s", path, err)
		}
		if info.Mode()&0111 == 0 {
			t.Fatalf("Trustant checker should be executable at %s, mode=%s", path, info.Mode())
		}
	}
	// The shared .mcp.json is the sole project-local MCP configuration.
	mcpData, err := os.ReadFile(filepath.Join(appDir, ".mcp.json"))
	if err != nil {
		t.Fatalf(".mcp.json not written to project dir: %s", err)
	}
	var claude struct {
		MCPServers map[string]map[string]interface{} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpData, &claude); err != nil {
		t.Fatalf("parse .mcp.json: %s", err)
	}
	cOss, ok := claude.MCPServers["openserverless"]
	if !ok {
		t.Fatalf("openserverless missing from .mcp.json: %#v", claude.MCPServers)
	}
	if cOss["type"] != "stdio" || cOss["command"] != "openserverless-mcp" {
		t.Fatalf("unexpected .mcp.json openserverless entry: %#v", cOss)
	}
	if cOss["lifecycle"] != "eager" {
		t.Fatalf("openserverless must connect when the Pi session starts: %#v", cOss)
	}
	if _, ok := cOss["env"]; ok {
		t.Fatalf("openserverless MCP must not receive a writable app secret store: %#v", cOss)
	}
	if _, ok := claude.MCPServers["browser"]; ok {
		t.Fatalf("browser MCP must no longer be generated: %#v", claude.MCPServers)
	}
}

func TestManagedAppAgentsPreservesExistingNotesWithoutDuplication(t *testing.T) {
	first := mergeManagedAppAgents("Existing template guidance\n")
	if !strings.Contains(first, trustantAgentsBegin) ||
		!strings.Contains(first, "## App-local notes\n\nExisting template guidance") {
		t.Fatalf("managed AGENTS.md should prepend guard and preserve notes: %s", first)
	}

	second := mergeManagedAppAgents(first)
	if strings.Count(second, "## App-local notes") != 1 {
		t.Fatalf("managed AGENTS.md should not duplicate App-local notes: %s", second)
	}
	if strings.Count(second, trustantAgentsBegin) != 1 {
		t.Fatalf("managed AGENTS.md should replace, not duplicate, managed block: %s", second)
	}
}

// Text written above the managed block moves under App-local notes instead of
// being dropped, and a second merge changes nothing (upstream 6745ffba, #22).
func TestManagedAppAgentsKeepsTextAboveTheBlock(t *testing.T) {
	block := managedAppAgentsContent()
	notes := "\n## App-local notes\n\n"
	for sent, want := range map[string]string{
		"above\n\n" + block:                                       block + notes + "above\n",
		"above\n\n" + block + notes + "below\n":                   block + notes + "above\n\nbelow\n",
		"above\n" + block + "below\n":                             block + notes + "above\n\nbelow\n",
		"## App-local notes\n\nabove\n" + block + notes + "below": block + notes + "above\n\nbelow\n",
		block + notes + "below\n":                                 block + notes + "below\n",
	} {
		if got := mergeManagedAppAgents(sent); got != want {
			t.Errorf("merge of %q:\n got %q\nwant %q", sent, got, want)
			continue
		}
		if again := mergeManagedAppAgents(want); again != want {
			t.Errorf("a second merge changed the file: %q", again)
		}
	}
}

// When a supported Vite config imports and invokes Agentic React, the standard
// project MCP config includes the Vite-served endpoint as eager HTTP for Pi.
func TestGenerateProjectAssetsAddsAgenticReactWhenViteConfigOptsIn(t *testing.T) {
	origWorkbench := settings.WorkbenchDir
	t.Cleanup(func() { settings.WorkbenchDir = origWorkbench })
	settings.WorkbenchDir = t.TempDir()
	isolateOpenServerlessCheckerInstall(t)

	app := "demo"
	appDir := filepath.Join(settings.WorkbenchDir, app)
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatalf("mkdir app dir: %s", err)
	}
	vite := "import { AgenticReact } from '@agentic-react/vite'\nexport default { plugins: [AgenticReact()] }\n"
	if err := os.WriteFile(filepath.Join(appDir, "vite.config.ts"), []byte(vite), 0644); err != nil {
		t.Fatalf("write vite config: %s", err)
	}

	if err := generateProjectAssetsForApp(app); err != nil {
		t.Fatalf("generateProjectAssetsForApp: %s", err)
	}

	mcpData, err := os.ReadFile(filepath.Join(appDir, ".mcp.json"))
	if err != nil {
		t.Fatalf("read .mcp.json: %s", err)
	}
	var claude struct {
		MCPServers map[string]map[string]interface{} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpData, &claude); err != nil {
		t.Fatalf("parse .mcp.json: %s", err)
	}
	cAR, ok := claude.MCPServers["agentireact"]
	if !ok {
		t.Fatalf("agentireact missing from .mcp.json: %#v", claude.MCPServers)
	}
	if cAR["type"] != "http" || cAR["url"] != "http://localhost:5173/mcp" {
		t.Fatalf("unexpected .mcp.json agentireact entry: %#v", cAR)
	}
	if cAR["lifecycle"] != "eager" {
		t.Fatalf("remote MCP servers must connect when the Pi session starts: %#v", cAR)
	}
	if _, present := cAR["enabled"]; present {
		t.Fatalf("launcher-only enabled field leaked into .mcp.json: %#v", cAR)
	}
}

func TestAppUsesAgenticReactRequiresRealImportAndInvocation(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		source   string
		want     bool
	}{
		{
			name:     "typescript named import",
			filename: "vite.config.ts",
			source:   "import { AgenticReact } from '@agentic-react/vite'\nexport default { plugins: [AgenticReact()] }\n",
			want:     true,
		},
		{
			name:     "javascript default import with whitespace",
			filename: "vite.config.js",
			source:   "import AgenticReact from \"@agentic-react/vite\";\nexport default { plugins: [AgenticReact ( )] };\n",
			want:     true,
		},
		{
			name:     "multiline named import",
			filename: "vite.config.ts",
			source:   "import {\n  AgenticReact,\n} from '@agentic-react/vite'\nexport default { plugins: [AgenticReact()] }\n",
			want:     true,
		},
		{
			name:     "missing import",
			filename: "vite.config.ts",
			source:   "export default { plugins: [AgenticReact()] }\n",
		},
		{
			name:     "missing invocation",
			filename: "vite.config.ts",
			source:   "import { AgenticReact } from '@agentic-react/vite'\nexport default { plugins: [] }\n",
		},
		{
			name:     "obsolete spelling",
			filename: "vite.config.ts",
			source:   "import AgentiReact from '@agentic-react/vite'\nexport default { plugins: [AgentiReact()] }\n",
		},
		{
			name:     "wrong package",
			filename: "vite.config.ts",
			source:   "import AgenticReact from 'vite-plugin-agentireact'\nexport default { plugins: [AgenticReact()] }\n",
		},
		{
			name:     "comment only",
			filename: "vite.config.ts",
			source:   "// import { AgenticReact } from '@agentic-react/vite'\n/* AgenticReact() */\nexport default {}\n",
		},
		{
			name:     "template string only",
			filename: "vite.config.ts",
			source:   "const example = `\nimport { AgenticReact } from '@agentic-react/vite'\nAgenticReact()\n`\nexport default {}\n",
		},
		{
			name:     "invocation string only",
			filename: "vite.config.ts",
			source:   "import { AgenticReact } from '@agentic-react/vite'\nconst example = 'AgenticReact()'\nexport default {}\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.filename), []byte(tc.source), 0644); err != nil {
				t.Fatalf("write Vite config: %s", err)
			}
			if got := appUsesAgenticReact(dir); got != tc.want {
				t.Fatalf("appUsesAgenticReact()=%v, want %v for %s", got, tc.want, tc.source)
			}
		})
	}

	t.Run("missing config", func(t *testing.T) {
		if appUsesAgenticReact(t.TempDir()) {
			t.Fatal("missing Vite config must not enable Agentic React")
		}
	})
}

// Without an AgenticReact() opt-in, the standard MCP config stays limited to
// the managed service and browser servers.
func TestGenerateProjectAssetsSkipsAgenticReactWithoutOptIn(t *testing.T) {
	origWorkbench := settings.WorkbenchDir
	t.Cleanup(func() { settings.WorkbenchDir = origWorkbench })
	settings.WorkbenchDir = t.TempDir()
	isolateOpenServerlessCheckerInstall(t)

	app := "demo"
	appDir := filepath.Join(settings.WorkbenchDir, app)
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatalf("mkdir app dir: %s", err)
	}
	// A Vite config that does not use Agentic React.
	if err := os.WriteFile(filepath.Join(appDir, "vite.config.js"), []byte("export default {}\n"), 0644); err != nil {
		t.Fatalf("write vite config: %s", err)
	}

	if err := generateProjectAssetsForApp(app); err != nil {
		t.Fatalf("generateProjectAssetsForApp: %s", err)
	}
	data, err := os.ReadFile(filepath.Join(appDir, ".mcp.json"))
	if err != nil {
		t.Fatalf("read .mcp.json: %s", err)
	}
	var config struct {
		Servers map[string]map[string]interface{} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("parse .mcp.json: %s", err)
	}
	if _, present := config.Servers["agentireact"]; present {
		t.Fatalf("agentireact should be absent without opt-in: %#v", config.Servers)
	}
}

func TestGenerateProjectAssetsForTruACP(t *testing.T) {
	projectDir := t.TempDir()
	isolateOpenServerlessCheckerInstall(t)
	t.Setenv("HOME", t.TempDir())

	if err := generateProjectAssetsInDir(projectDir, map[string]interface{}{
		"redis": map[string]interface{}{
			"type":        "local",
			"command":     []string{"redis-mcp-server", "--url", "redis://local"},
			"environment": map[string]string{"REDIS_PREFIX": "demo:"},
		},
	}); err != nil {
		t.Fatalf("generateProjectAssetsInDir: %s", err)
	}

	if _, err := os.Stat(filepath.Join(projectDir, "opencode.json")); !os.IsNotExist(err) {
		t.Fatalf("opencode.json must not be generated for TruACP, stat err=%v", err)
	}
	for _, name := range []string{"AGENTS.md", ".openserverless-contract.md", ".mcp.json"} {
		if _, err := os.Stat(filepath.Join(projectDir, name)); err != nil {
			t.Fatalf("%s missing: %s", name, err)
		}
	}
	agents, _ := os.ReadFile(filepath.Join(projectDir, "AGENTS.md"))
	if !strings.Contains(string(agents), trustantAgentsBegin) {
		t.Fatal("managed AGENTS.md is missing its managed block")
	}
	// Alignment is now structural rather than a copy: ensureAgentConfigLinks
	// points CLAUDE.md at AGENTS.md, so the two cannot drift.
	ensureAgentConfigLinks(projectDir)
	claude, err := os.ReadFile(filepath.Join(projectDir, "CLAUDE.md"))
	if err != nil || string(claude) != string(agents) {
		t.Fatalf("CLAUDE.md must resolve to AGENTS.md content, err=%v", err)
	}
	contract, _ := os.ReadFile(filepath.Join(projectDir, ".openserverless-contract.md"))
	// WHY: generated guidance previously raced the already-running watcher by
	// requiring Pi to start a second deploy after every action tool call.
	for name, content := range map[string]string{
		"AGENTS.md":                   string(agents),
		".openserverless-contract.md": string(contract),
	} {
		if !strings.Contains(content, "sole owner") ||
			!strings.Contains(content, "`ops ide deploy`") ||
			!strings.Contains(content, "another `ops ide devel`") {
			t.Fatalf("%s must preserve managed watcher ownership: %s", name, content)
		}
		if !strings.Contains(content, "Redis") ||
			!strings.Contains(content, "opaque") ||
			!strings.Contains(content, "auth_setup") ||
			!strings.Contains(content, ".env") ||
			!strings.Contains(content, "Only the") ||
			!strings.Contains(content, "user may change application") {
			t.Fatalf("%s must preserve user-owned env and Redis session guidance: %s", name, content)
		}
	}
	// WHY: a previous long run repaired only the live service through
	// postgres_execute_sql. Generated instructions must keep writes in
	// reproducible setup/public actions instead.
	if !strings.Contains(string(agents), "read-only discovery and verification") ||
		!strings.Contains(string(agents), "postgres_execute_sql") {
		t.Fatalf("managed guidance must forbid direct service-MCP repairs: %s", agents)
	}
	if !strings.Contains(string(agents), "react_validate") {
		t.Fatalf("managed guidance must require deterministic React validation: %s", agents)
	}
	if !strings.Contains(string(agents), "There is no project-local `opencode.md`") ||
		strings.Contains(string(contract), "this file, `opencode.md`") {
		t.Fatalf("generated sources must not claim an absent opencode.md: agents=%s contract=%s", agents, contract)
	}

	var config struct {
		Servers map[string]map[string]interface{} `json:"mcpServers"`
	}
	data, _ := os.ReadFile(filepath.Join(projectDir, ".mcp.json"))
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("parse .mcp.json: %s", err)
	}
	for _, name := range []string{"openserverless", "react", "redis"} {
		if _, ok := config.Servers[name]; !ok {
			t.Fatalf("%s missing from .mcp.json: %#v", name, config.Servers)
		}
		if config.Servers[name]["lifecycle"] != "eager" {
			t.Fatalf("%s must use eager MCP lifecycle: %#v", name, config.Servers[name])
		}
	}
	if config.Servers["openserverless"]["command"] != "openserverless-mcp" ||
		config.Servers["react"]["command"] != "trustant-react-mcp" {
		t.Fatalf("unexpected managed MCP commands: %#v", config.Servers)
	}
}

// generateProjectAssetsForApp writes the project assets of one workbench app.
func generateProjectAssetsForApp(appName string) error {
	cfg, err := opsconfig.Load()
	if err != nil {
		return err
	}
	return generateProjectAssetsInDir(filepath.Join(settings.WorkbenchDir, appName), buildMCPFromOpsConfig(cfg))
}
