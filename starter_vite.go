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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
)

// The published starters bind the Vite preview to every interface, which
// exposes application source around the host session gate. An app created from
// one is bound to loopback in its own repository (spec/4-launch.md). Other
// repositories are the user's code: launch only warns about them.
const starterOwner = "trustable-ai"

const starterViteHost = `${1}process.env.TRUSTANT_VITE_HOST || "127.0.0.1"`

var exposedViteHost = regexp.MustCompile(`(?m)^(\s*host\s*:\s*)(?:"0\.0\.0\.0"|'0\.0\.0\.0'|true\b)`)

func isStarterRepo(repo string) bool {
	owner, _, found := strings.Cut(repo, "/")
	return found && strings.EqualFold(owner, starterOwner)
}

func loopbackViteConfig(config string) string {
	return exposedViteHost.ReplaceAllString(config, starterViteHost)
}

// bindStarterViteToLoopback rewrites the exposed host of the default branch's
// vite.config and commits it into the bare repository.
func bindStarterViteToLoopback(bareRepo, appName string) error {
	if !apprepo.NamePattern.MatchString(appName) {
		return fmt.Errorf("Invalid app name %q", appName)
	}
	tmp, err := os.MkdirTemp("", "starter-vite-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, appName)
	if out, err := exec.Command("git", "clone", "--", bareRepo, work).CombinedOutput(); err != nil {
		return fmt.Errorf("checkout: %s", strings.TrimSpace(string(out)))
	}
	changed := false
	for _, name := range []string{"vite.config.ts", "vite.config.js"} {
		path := filepath.Join(work, name)
		// A symlink could point outside the temporary checkout.
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fixed := loopbackViteConfig(string(content))
		if fixed == string(content) {
			continue
		}
		if err := os.WriteFile(path, []byte(fixed), 0644); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if err := ensureGitIdentity(work); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"commit", "-a", "-m", "Bind the Vite preview to loopback"},
		{"push", "origin", "HEAD"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(out)))
		}
	}
	return nil
}
