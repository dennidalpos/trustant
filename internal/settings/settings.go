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

// Package settings holds the folders and values read from .env.
package settings

import (
	"path/filepath"
)

// Environment configuration loaded from .env
var (
	WorkspaceDir string
	WorkbenchDir string
	// OPENAI_BASE_URL / OPENAI_API_KEY are deliberately not mirrored into globals:
	// the provider base URL comes from cfg.BaseURL in the layered trustant.json,
	// and the real key is resolved by Pi through auth.json from the literal
	// "$OPENAI_API_KEY" reference. Both still reach subprocesses via the process
	// environment that loadEnv sets, and are stripped from the user-visible shell
	// by terminalEnvironment.
	OllamaEndpoint string
	AIPRegisterURL string // AIP_REGISTER_URL: registration UI base (top-up form lives at <this>/top-up)
	AIPBaseURL     string // AIP_BASE_URL:     JSON API base (credits/top-up endpoints sit directly under this)
	StatusURL      string // STATUS_URL:       hidden override of status.DefaultURL (model catalogs + operator messages)
	OpsSkills      string
	// Hidden feature flags: no configuration file sets them, so the defaults
	// below are what every install runs with. ENABLE_LICENSE defaults ON,
	// ENABLE_REGOLO defaults OFF; an explicit environment value overrides.
	EnableLicense bool // ENABLE_LICENSE: gate git push / publishing on a valid license
	EnableRegolo  bool // ENABLE_REGOLO:  offer the Sovereign AI (Regolo.AI) provider
)

// stateDirName is the workspace directory holding server-side state that must
// survive a pod restart: the persistent ssh key, GitHub auth, secrets and the
// Pi agent config. A pre-rebrand .trustant/ directory is deliberately ignored
// rather than migrated: it is left in place and its contents are regenerated
// under the new name.
const stateDirName = ".trustant"

// StateDir returns the workspace state directory. Every caller must go through
// this rather than joining the literal, so the name has exactly one definition.
func StateDir(elem ...string) string {
	return filepath.Join(append([]string{WorkspaceDir, stateDirName}, elem...)...)
}
