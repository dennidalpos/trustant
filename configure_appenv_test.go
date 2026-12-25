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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func TestGeneratedAppEnvUsesOnlyTrustantConfiguration(t *testing.T) {
	origWorkspace := settings.WorkspaceDir
	origWorkbench := settings.WorkbenchDir
	t.Cleanup(func() {
		settings.WorkspaceDir = origWorkspace
		settings.WorkbenchDir = origWorkbench
	})

	root := t.TempDir()
	home := filepath.Join(root, "home")
	settings.WorkspaceDir = filepath.Join(root, "workspace")
	settings.WorkbenchDir = filepath.Join(root, "workbench")
	t.Setenv("HOME", home)

	if err := os.MkdirAll(filepath.Join(home, ".ops"), 0755); err != nil {
		t.Fatalf("mkdir ops config dir: %s", err)
	}
	opsConfigJSON := `{
  "mongodb": {
    "uri": "mongodb://app:pw@mongodb:27017/appdb"
  }
}`
	if err := os.WriteFile(filepath.Join(home, ".ops", "config.json"), []byte(opsConfigJSON), 0644); err != nil {
		t.Fatalf("write ops config: %s", err)
	}
	if err := os.MkdirAll(settings.WorkspaceDir, 0755); err != nil {
		t.Fatalf("mkdir workspace: %s", err)
	}
	workspaceConfig := `{
  "apps": {
    "truapp": {
      "password": "secret",
      "development": {
        "MONGODB_URI": "mongodb://stale:pw@old/db",
        "CUSTOM": "dev"
      },
      "production": {
        "MONGODB_URI": "mongodb://prod:pw@old/db"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(settings.WorkspaceDir, "trustant.json"), []byte(workspaceConfig), 0644); err != nil {
		t.Fatalf("write workspace config: %s", err)
	}
	if err := os.MkdirAll(filepath.Join(settings.WorkbenchDir, "truapp"), 0755); err != nil {
		t.Fatalf("mkdir workbench: %s", err)
	}
	// WHY: older builds created this durable MCP-owned store. Env generation
	// must ignore it so an agent cannot mutate application configuration behind
	// the user-facing Trustant editor.
	legacySecretPath := filepath.Join(settings.WorkspaceDir, ".trustant", "secrets", "truapp.env")
	if err := os.MkdirAll(filepath.Dir(legacySecretPath), 0700); err != nil {
		t.Fatalf("mkdir legacy app secret store: %s", err)
	}
	if err := os.WriteFile(legacySecretPath, []byte("JWT_SECRET=must-not-be-imported\n"), 0600); err != nil {
		t.Fatalf("write legacy app secret store: %s", err)
	}
	if err := generateAppEnvFiles("truapp"); err != nil {
		t.Fatalf("generate env: %s", err)
	}

	env := parseEnvFile(filepath.Join(settings.WorkbenchDir, "truapp", ".env"))
	if got := env["MONGODB_URI"]; got != "" {
		t.Fatalf("MONGODB_URI must not be written to app .env, got %q", got)
	}
	if got := env["CUSTOM"]; got != "dev" {
		t.Fatalf("expected ordinary development env to remain, got %q", got)
	}
	if got := env["JWT_SECRET"]; got != "" {
		t.Fatalf("legacy MCP secret store must not feed generated app env, got %q", got)
	}
	if got := env["OPS_PASSWORD"]; got != "secret" {
		t.Fatalf("expected Trustant-managed OPS_PASSWORD, got %q", got)
	}

	// Trustant never uses MongoDB (upstream trustant/trustant#230): a MongoDB
	// block in ~/.ops/config.json no longer reaches the launch processes.
	runtimeEnv := appServiceRuntimeEnv([]string{"BASE=1"})
	for _, item := range runtimeEnv {
		if strings.HasPrefix(item, "MONGODB_URI=") {
			t.Fatalf("MONGODB_URI must not be passed to launch processes, got %#v", runtimeEnv)
		}
	}
}
