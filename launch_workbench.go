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
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/workfiles"
)

// ensureRequiredWorkbenchFolders scaffolds the folders every app must have
// (spec/4-launch.md "ensure required folders"). It creates packages/.gitkeep
// when packages/ is missing, and seeds web/ (index.html from the embedded
// template plus favicon.ico and trustant-head.png) when web/ does not already
// exist — an app shipping its own web/ is left untouched. Any created files are
// staged and committed with a fixed message. Best-effort: failures are logged,
// never fatal to a launch.
func ensureRequiredWorkbenchFolders(workbenchPath string) {
	var created []string

	// packages/.gitkeep
	packagesDir := filepath.Join(workbenchPath, "packages")
	if _, err := os.Stat(packagesDir); os.IsNotExist(err) {
		if err := os.MkdirAll(packagesDir, 0755); err != nil {
			log.Printf("ensureRequiredWorkbenchFolders: failed to create packages/: %s", err)
		} else if err := os.WriteFile(filepath.Join(packagesDir, ".gitkeep"), []byte{}, 0644); err != nil {
			log.Printf("ensureRequiredWorkbenchFolders: failed to write packages/.gitkeep: %s", err)
		} else {
			created = append(created, "packages/.gitkeep")
		}
	}

	// web/ — only seed when the folder does not already exist.
	webDir := filepath.Join(workbenchPath, "web")
	if _, err := os.Stat(webDir); os.IsNotExist(err) {
		if err := os.MkdirAll(webDir, 0755); err != nil {
			log.Printf("ensureRequiredWorkbenchFolders: failed to create web/: %s", err)
		} else {
			// index.html from the embedded template, plus the assets it references.
			seeds := map[string]string{
				"index.html":        "web/template.html",
				"favicon.ico":       "web/favicon.ico",
				"trustant-head.png": "web/trustant-head.png",
			}
			for dest, src := range seeds {
				data, err := embeddedWeb.ReadFile(src)
				if err != nil {
					log.Printf("ensureRequiredWorkbenchFolders: failed to read embedded %s: %s", src, err)
					continue
				}
				if err := workfiles.WriteWorkbenchFile(workbenchPath, "web/"+dest, data, 0644); err != nil {
					log.Printf("ensureRequiredWorkbenchFolders: failed to write web/%s: %s", dest, err)
					continue
				}
				created = append(created, "web/"+dest)
			}
		}
	}

	if len(created) == 0 {
		return
	}

	if err := ensureGitIdentity(workbenchPath); err != nil {
		log.Printf("ensureRequiredWorkbenchFolders: %s", err)
		return
	}
	// Skip paths the workbench .gitignore excludes: "git add" on an ignored
	// path prints a hint and exits non-zero, which aborted the scaffold commit.
	tracked := created[:0:0]
	for _, p := range created {
		check := exec.Command("git", "check-ignore", "-q", "--", p)
		check.Dir = workbenchPath
		if check.Run() == nil {
			log.Printf("ensureRequiredWorkbenchFolders: %s is git-ignored, not staged", p)
			continue
		}
		tracked = append(tracked, p)
	}
	if len(tracked) == 0 {
		return
	}
	created = tracked
	addArgs := append([]string{"add"}, created...)
	addCmd := exec.Command("git", addArgs...)
	addCmd.Dir = workbenchPath
	if output, err := addCmd.CombinedOutput(); err != nil {
		log.Printf("ensureRequiredWorkbenchFolders: git add failed: %s", string(output))
		return
	}
	// Only the scaffolded files: a bare commit would also take whatever else
	// was staged in the workbench.
	commitArgs := append([]string{"commit", "-m", "adding required web and packages", "--"}, created...)
	commitCmd := exec.Command("git", commitArgs...)
	commitCmd.Dir = workbenchPath
	if output, err := commitCmd.CombinedOutput(); err != nil {
		log.Printf("ensureRequiredWorkbenchFolders: git commit failed: %s", string(output))
		return
	}
	log.Printf("ensureRequiredWorkbenchFolders: scaffolded and committed %v", created)
}

func workspaceRepoExists(workspacePath string) bool {
	if _, err := os.Stat(filepath.Join(workspacePath, "config")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(workspacePath, ".git", "config")); err == nil {
		return true
	}
	return false
}

func ensureNodeDependencies(workbenchPath, app string) {
	if _, err := os.Stat(filepath.Join(workbenchPath, "package.json")); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(workbenchPath, "node_modules")); err == nil {
		return
	}
	log.Printf("Running npm install in workbench/%s...", app)
	npmCmd := exec.Command("npm", "install")
	npmCmd.Dir = workbenchPath
	if output, err := npmCmd.CombinedOutput(); err != nil {
		log.Printf("Warning: npm install failed: %s, output: %s", err, string(output))
	}
}

func restoreMissingWorkbenchCheckouts() {
	workspaceRoot := filepath.Join(settings.WorkspaceDir, "workspace")
	entries, err := os.ReadDir(workspaceRoot)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("Warning: failed to read workspace repos for workbench restore: %s", err)
		}
		return
	}
	if err := os.MkdirAll(settings.WorkbenchDir, 0755); err != nil {
		log.Printf("Warning: failed to create workbench dir for restore: %s", err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		app := entry.Name()
		if !apprepo.NamePattern.MatchString(app) {
			continue
		}
		workspacePath := filepath.Join(workspaceRoot, app)
		if !workspaceRepoExists(workspacePath) {
			continue
		}
		workbenchPath, _ := filepath.Abs(filepath.Join(settings.WorkbenchDir, app))
		if _, err := os.Stat(workbenchPath); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			log.Printf("Warning: failed to inspect workbench/%s: %s", app, err)
			continue
		}
		log.Printf("Restoring missing workbench/%s from workspace/%s...", app, app)
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if output, err := cloneCmd.CombinedOutput(); err != nil {
			log.Printf("Warning: failed to restore workbench/%s: %s, output: %s", app, err, string(output))
			continue
		}
		// The restored clone predates the managed block whenever the workspace
		// repo does, so ignore the generated files before writing .env.
		ensureWorkbenchGitignore(workbenchPath)
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to generate restored workbench .env for %s: %s", app, err)
		}
	}
}
