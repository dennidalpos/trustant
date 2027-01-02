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
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/workfiles"
)

// defaultOpsSkills is the built-in OPS_SKILLS source.
const defaultOpsSkills = "trustable-ai/skills"

// bundledSkills is the vendored copy of defaultOpsSkills kept in skills/.
// WHY: the upstream repository lacks the skills Trustant added (use-tika with
// the Milvus document RAG recipe, use-imap, use-database), so cloning it would
// leave apps without them. Embedding also keeps the default install offline and
// works in the image, which does not ship the skills/ folder.
//
//go:embed all:skills
var bundledSkills embed.FS

// usesBundledSkills reports whether repo is the built-in default, which is
// installed from bundledSkills instead of being cloned.
func usesBundledSkills(repo string) bool {
	return strings.EqualFold(repo, defaultOpsSkills)
}

// writeBundledSkills copies bundledSkills into dir/skills.
func writeBundledSkills(dir string) error {
	root, err := fs.Sub(bundledSkills, "skills")
	if err != nil {
		return err
	}
	dest := filepath.Join(dir, "skills")
	return fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// SkillInfo represents a single skill parsed from SKILL.md
type SkillInfo struct {
	Name        string            `json:"name"`
	FrontMatter map[string]string `json:"front_matter"`
	Body        string            `json:"body"`
}

// SkillsResponse is the response for GET /api/skills/<name>
type SkillsResponse struct {
	Skills []SkillInfo `json:"skills"`
	Source string      `json:"source"`
	// Bundled means Source is installed from the copy embedded in Trustant, so
	// the GitHub repository of that name is not what the app gets.
	Bundled bool `json:"bundled"`
}

// getSkillsRepo returns the OPS_SKILLS value for an app.
// Uses .env.production if it has OPS_SKILLS, otherwise falls back to .env.
func getSkillsRepo(appName string) string {
	workbenchPath := filepath.Join(settings.WorkbenchDir, appName)

	// Try .env.production first
	prodEnv := parseEnvFile(filepath.Join(workbenchPath, ".env.production"))
	if repo := prodEnv["OPS_SKILLS"]; repo != "" {
		return repo
	}

	// Fall back to .env
	devEnv := parseEnvFile(filepath.Join(workbenchPath, ".env"))
	if repo := devEnv["OPS_SKILLS"]; repo != "" {
		return repo
	}

	// Fall back to global default
	return settings.OpsSkills
}

// skillsRepoPattern is the owner/name form OPS_SKILLS must have. It is also
// what keeps a value such as "--upload-pack=..." out of the git command line.
var skillsRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// errSkillsSourceNotConfirmed means the app's OPS_SKILLS is outside the
// allow-list and the caller did not confirm that exact source.
var errSkillsSourceNotConfirmed = errors.New("skills source is not on the allow-list and was not confirmed")

// skillsSourceAllowed reports whether repo is the global default or listed in
// OPS_SKILLS_ALLOWED (comma-separated owner/name values set in the server
// environment). The per-app .env files are writable by the agent, so they can
// never extend the list.
func skillsSourceAllowed(repo string) bool {
	if strings.EqualFold(repo, settings.OpsSkills) {
		return true
	}
	for _, entry := range strings.Split(os.Getenv("OPS_SKILLS_ALLOWED"), ",") {
		if entry = strings.TrimSpace(entry); entry != "" && strings.EqualFold(repo, entry) {
			return true
		}
	}
	return false
}

// checkSkillsSource validates repo and, when it is not allow-listed, requires
// confirmed to equal it. confirmed is the source the user approved in the UI.
func checkSkillsSource(repo, confirmed string) error {
	if !skillsRepoPattern.MatchString(repo) {
		return fmt.Errorf("invalid OPS_SKILLS value %q: expected owner/name", repo)
	}
	if skillsSourceAllowed(repo) || (confirmed != "" && strings.EqualFold(confirmed, repo)) {
		return nil
	}
	return errSkillsSourceNotConfirmed
}

// runSkillsClone clones repoURL into dir/skills. WHY gitNetworkCommand: a
// stalled or prompting clone would otherwise hang the launch or the update
// request (and the lifecycle lock they hold) forever; it bounds the clone and
// git never asks for credentials on a terminal nobody sees.
func runSkillsClone(dir, repoURL string) ([]byte, error) {
	cmd, cancel := gitNetworkCommand(dir, "clone", repoURL, "skills")
	defer cancel()
	cmd.Env = envsafe.SetEnvValue(cmd.Env, "GIT_TERMINAL_PROMPT", "0")
	return cmd.CombinedOutput()
}

// setupSkills installs the skills into .agents/skills for an app: the bundled
// copy for the default source, otherwise a clone of the configured repo.
// confirmedSource is the non-default source the user explicitly approved, or
// empty. Returns an error if the source is not permitted or the clone fails.
func setupSkills(appName, confirmedSource string) error {
	workbenchPath := filepath.Join(settings.WorkbenchDir, appName)
	agentsDir := filepath.Join(workbenchPath, ".agents")
	skillsDir := filepath.Join(agentsDir, "skills")

	repo := getSkillsRepo(appName)
	if err := checkSkillsSource(repo, confirmedSource); err != nil {
		return err
	}

	// Create .agents if it doesn't exist
	if err := os.MkdirAll(agentsDir, 0755); err != nil {
		return fmt.Errorf("failed to create .agents dir: %w", err)
	}

	// Clone next to the workbenches and swap at the end, so a failed clone
	// leaves the installed skills in place.
	tempDir, err := os.MkdirTemp(settings.WorkbenchDir, ".skills-")
	if err != nil {
		return fmt.Errorf("failed to create a temporary dir for skills: %w", err)
	}
	defer os.RemoveAll(tempDir)
	clonedDir := filepath.Join(tempDir, "skills")

	cloned := false
	if usesBundledSkills(repo) {
		log.Printf("Installing the bundled skills (%s)...", repo)
		if err := writeBundledSkills(tempDir); err != nil {
			return fmt.Errorf("failed to copy the bundled skills: %w", err)
		}
		cloned = true
	}
	homeDir, _ := os.UserHomeDir()
	sshKeyPath := filepath.Join(homeDir, ".ssh", "id_ed25519")
	if _, err := os.Stat(sshKeyPath); err == nil && !cloned {
		repoURL := fmt.Sprintf("git@github.com:%s.git", repo)
		log.Printf("Cloning skills from %s (SSH)...", repoURL)
		output, err := runSkillsClone(tempDir, repoURL)
		if err != nil {
			log.Printf("SSH clone of skills failed, falling back to HTTPS: %s, output: %s", err, string(output))
			os.RemoveAll(clonedDir)
		} else {
			cloned = true
		}
	}
	if !cloned {
		repoURL := fmt.Sprintf("https://github.com/%s.git", repo)
		log.Printf("Cloning skills from %s (HTTPS)...", repoURL)
		if output, err := runSkillsClone(tempDir, repoURL); err != nil {
			return fmt.Errorf("git clone failed: %s", strings.TrimSpace(string(output)))
		}
	}

	// Remove skills/.git so skills become part of the app repo
	if err := os.RemoveAll(filepath.Join(clonedDir, ".git")); err != nil {
		return fmt.Errorf("failed to remove .git from skills: %w", err)
	}

	previousDir := filepath.Join(tempDir, "previous")
	if err := os.Rename(skillsDir, previousDir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to replace the installed skills: %w", err)
	}
	if err := os.Rename(clonedDir, skillsDir); err != nil {
		_ = os.Rename(previousDir, skillsDir)
		return fmt.Errorf("failed to install skills: %w", err)
	}

	// Add, commit and push to git
	addCmd := exec.Command("git", "add", ".agents/skills")
	addCmd.Dir = workbenchPath
	if output, err := addCmd.CombinedOutput(); err != nil {
		log.Printf("Warning: git add .agents/skills failed: %s", strings.TrimSpace(string(output)))
		return nil
	}

	// Only the skills: a bare commit would also take whatever else the user or
	// the assistant had staged in the workbench.
	commitCmd := exec.Command("git", "commit", "-m", "added skills", "--", ".agents/skills")
	commitCmd.Dir = workbenchPath
	commitOutput, commitErr := commitCmd.CombinedOutput()
	if commitErr != nil {
		log.Printf("Warning: git commit skills failed: %s, output: %s", commitErr, strings.TrimSpace(string(commitOutput)))
		return nil
	}
	log.Printf("Skills committed: %s", strings.TrimSpace(string(commitOutput)))

	// HEAD: the default branch is not always main.
	pushCmd := exec.Command("git", "push", "origin", "HEAD")
	pushCmd.Dir = workbenchPath
	pushOutput, pushErr := pushCmd.CombinedOutput()
	if pushErr != nil {
		log.Printf("Warning: git push skills failed: %s, output: %s", pushErr, strings.TrimSpace(string(pushOutput)))
	} else {
		log.Printf("Skills pushed: %s", strings.TrimSpace(string(pushOutput)))
	}

	return nil
}

// hasSkills reports whether .agents/skills of the workbench holds anything that an
// installation would replace. Hidden files such as .gitkeep do not count, and what
// cannot be read counts: it is not ours to replace.
func hasSkills(workbenchPath string) bool {
	skillsDir := filepath.Join(workbenchPath, ".agents", "skills")
	if _, err := os.Lstat(skillsDir); os.IsNotExist(err) {
		return false
	}
	entries, err := os.ReadDir(skillsDir)
	return err != nil || slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		return !strings.HasPrefix(entry.Name(), ".")
	})
}

// ensureSkills installs the default skills in an app that has none: those of its
// starter take their place. Called during app launch. Returns true if skills were
// added.
func ensureSkills(appName string) bool {
	if hasSkills(filepath.Join(settings.WorkbenchDir, appName)) {
		return false
	}

	// Launch has no user in the loop: a non-allow-listed source is skipped and
	// can be installed from the Skills dialog after explicit confirmation.
	if err := setupSkills(appName, ""); err != nil {
		log.Printf("Warning: failed to set up skills for %s: %s", appName, err)
		return false
	}
	log.Printf("Skills set up for %s", appName)
	return true
}

// maxSkillFileSize bounds one SKILL.md returned by GET /api/skills/<name>.
const maxSkillFileSize = 1 << 20

// parseSkillMd parses the SKILL.md at rel below workbenchPath into front matter
// and body. The workbench is writable by the assistant, so the file is read
// with workfiles.ReadWorkbenchFile: a SKILL.md symlinked out of the workbench is refused.
func parseSkillMd(workbenchPath, rel string) (map[string]string, string, error) {
	data, err := workfiles.ReadWorkbenchFile(workbenchPath, rel, maxSkillFileSize)
	if err != nil {
		return nil, "", err
	}

	content := string(data)
	frontMatter := make(map[string]string)
	body := content

	// Parse front matter between --- delimiters
	if strings.HasPrefix(strings.TrimSpace(content), "---") {
		trimmed := strings.TrimSpace(content)
		rest := trimmed[3:] // skip first ---
		endIdx := strings.Index(rest, "---")
		if endIdx >= 0 {
			fmBlock := rest[:endIdx]
			body = strings.TrimSpace(rest[endIdx+3:])

			for _, line := range strings.Split(fmBlock, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				parts := strings.SplitN(line, ":", 2)
				if len(parts) == 2 {
					frontMatter[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
				}
			}
		}
	}

	return frontMatter, body, nil
}

// listSkills reads all skills from .agents/skills/<skill>/SKILL.md
func listSkills(appName string) ([]SkillInfo, error) {
	workbenchPath := filepath.Join(settings.WorkbenchDir, appName)
	skillsDir := filepath.Join(workbenchPath, ".agents", "skills")

	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var skills []SkillInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		fm, body, err := parseSkillMd(workbenchPath, ".agents/skills/"+entry.Name()+"/SKILL.md")
		if err != nil {
			log.Printf("Warning: could not read SKILL.md for %s: %s", entry.Name(), err)
			continue
		}

		skills = append(skills, SkillInfo{
			Name:        entry.Name(),
			FrontMatter: fm,
			Body:        body,
		})
	}

	return skills, nil
}

// handleSkills handles GET /api/skills/<name> and POST /api/skills/<name>/update
func handleSkills(w http.ResponseWriter, r *http.Request) {

	path := strings.TrimPrefix(r.URL.Path, "/api/skills/")
	parts := strings.SplitN(path, "/", 2)
	name := parts[0]

	if name == "" || !apprepo.NamePattern.MatchString(name) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}

	// Check workbench exists
	workbenchPath := filepath.Join(settings.WorkbenchDir, name)
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		http.Error(w, "Workbench not found", http.StatusNotFound)
		return
	}

	if len(parts) == 2 && parts[1] == "update" && r.Method == http.MethodPost {
		handleSkillsUpdate(w, r, name)
		return
	}

	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	skills, err := listSkills(name)
	if err != nil {
		http.Error(w, "Failed to list skills: "+err.Error(), http.StatusInternalServerError)
		return
	}

	source := getSkillsRepo(name)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(SkillsResponse{
		Skills:  skills,
		Source:  source,
		Bundled: usesBundledSkills(source),
	})
}

// handleSkillsUpdate handles POST /api/skills/<name>/update
// Re-clones and then replaces .agents/skills
// An optional JSON body {"confirm_source": "<owner/name>"} approves a source
// that is not on the allow-list; without it such a source gets 409.
func handleSkillsUpdate(w http.ResponseWriter, r *http.Request, name string) {
	var body struct {
		ConfirmSource string `json:"confirm_source"`
	}
	if r.Body != nil {
		// An empty or malformed body simply means "no confirmation".
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	}

	source := getSkillsRepo(name)
	if err := checkSkillsSource(source, body.ConfirmSource); err != nil {
		if errors.Is(err, errSkillsSourceNotConfirmed) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{
				"error":                 err.Error(),
				"source":                source,
				"requires_confirmation": true,
			})
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// The update rewrites and commits in the workbench and pushes to the
	// workspace, as a launch, Save or Pull does; serialized with them. A launch
	// installs skills itself while holding this lock, so it is taken here and
	// not in setupSkills.
	unlock := lockRuntimeLifecycle("skills update " + name)
	defer unlock()

	// Installed skills are replaced only once the clone succeeded.
	if err := setupSkills(name, body.ConfirmSource); err != nil {
		http.Error(w, "Failed to update skills: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
}
