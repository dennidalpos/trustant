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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedMCPConfigsKeepCredentialsOutsideWorkbench(t *testing.T) {
	root := t.TempDir()
	projectDir := filepath.Join(root, "workbench", "example")
	if err := os.MkdirAll(projectDir, 0755); err != nil {
		t.Fatal(err)
	}
	privatePath := filepath.Join(root, "runtime", "example", "mcp.json")
	launcherPath := filepath.Join(root, "bin", "trustant-mcp-launch")
	managedMCPConfigPathOverride = privatePath
	managedMCPLauncherInstallPathOverride = launcherPath
	t.Cleanup(func() {
		managedMCPConfigPathOverride = ""
		managedMCPLauncherInstallPathOverride = ""
	})

	const sentinel = "redis-password-sentinel"
	mcp := map[string]interface{}{
		"redis": map[string]interface{}{
			"type":    "local",
			"command": []string{"redis-mcp-server", "--password", sentinel},
			"environment": map[string]string{
				"REDIS_PWD": sentinel,
			},
		},
		"openserverless": map[string]interface{}{
			"type":    "local",
			"command": []string{"openserverless-mcp"},
		},
	}
	written, err := writeManagedMCPConfigs(projectDir, mcp)
	if err != nil {
		t.Fatal(err)
	}
	if written != privatePath {
		t.Fatalf("private path = %q, want %q", written, privatePath)
	}

	publicData, err := os.ReadFile(filepath.Join(projectDir, ".mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicData), sentinel) {
		t.Fatal("credential leaked into model-readable .mcp.json")
	}
	var publicConfig struct {
		MCPServers map[string]map[string]interface{} `json:"mcpServers"`
		Settings   map[string]interface{}            `json:"settings"`
	}
	if err := json.Unmarshal(publicData, &publicConfig); err != nil {
		t.Fatal(err)
	}
	if publicConfig.Settings["namespaceProxyTools"] != false {
		t.Fatalf("pi-mcp-adapter would declare unchecked mcp__<server> tools: %#v", publicConfig.Settings)
	}
	if publicConfig.MCPServers["redis"]["command"] != "trustant-mcp-launch" {
		t.Fatalf("credential-bearing server did not use managed launcher: %#v", publicConfig.MCPServers["redis"])
	}

	privateData, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(privateData), sentinel) {
		t.Fatal("private config lost the server credential")
	}
	info, err := os.Stat(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("private config mode = %o, want 600", info.Mode().Perm())
	}
	launcherInfo, err := os.Stat(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	if launcherInfo.Mode().Perm() != 0755 {
		t.Fatalf("launcher mode = %o, want 755", launcherInfo.Mode().Perm())
	}
	if _, err := os.Stat(launcherPath + ".cjs"); err != nil {
		t.Fatalf("launcher script missing: %v", err)
	}
}

// A "type": "module" package.json in an ancestor of the install directory
// (for example in HOME) must not turn the CommonJS launcher into an ES module.
func TestManagedMCPLauncherIgnoresModulePackageJSON(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"type":"module"}`), 0644); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(root, "workbench", "example")
	if err := os.MkdirAll(projectDir, 0755); err != nil {
		t.Fatal(err)
	}
	launcherPath := filepath.Join(root, "bin", "trustant-mcp-launch")
	managedMCPConfigPathOverride = filepath.Join(root, "runtime", "example", "mcp.json")
	managedMCPLauncherInstallPathOverride = launcherPath
	t.Cleanup(func() {
		managedMCPConfigPathOverride = ""
		managedMCPLauncherInstallPathOverride = ""
	})
	if _, err := writeManagedMCPConfigs(projectDir, map[string]interface{}{}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", launcherPath, "invalid name")
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(node)+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "invalid server name") {
		t.Fatalf("launcher did not run as CommonJS: %s", out)
	}
}
