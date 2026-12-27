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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/github"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/progress"
	"github.com/trustant/trustant/internal/settings"
)

type gitPullResponse struct {
	Message          string `json:"message"`
	Output           string `json:"output,omitempty"`
	Updated          bool   `json:"updated"`
	WorkbenchUpdated bool   `json:"workbench_updated"`
}

type gitStatusEntry struct {
	line string
	code string
	path string
}

// gitPullGeneratedFiles must keep listing every generated name, not just the
// legacy ones. The managed .gitignore (see gitignore.go) only silences files
// Git does not track, and a repo created before the migration still tracks
// .mcp.json and the contract — Git always reports a tracked modification.
// Dropping them here would make pull refuse forever on those repos.
var gitPullGeneratedFiles = map[string]bool{
	".mcp.json":                   true,
	".openserverless-contract.md": true,
	"opencode.md":                 true,
	"opencode.json":               true,
}

var gitSaveGeneratedFiles = []string{
	".mcp.json",
	".openserverless-contract.md",
	"opencode.md",
	"opencode.json",
}

// gitSaveExcludedFiles carries the one rule .gitignore cannot express: AGENTS.md
// is committed content, but a copy holding nothing except the Trustant-managed
// block is pure launch output and must not be saved. Everything else that launch
// regenerates is ignored by Git itself, so `git add -A` already skips it.
func gitSaveExcludedFiles(workbenchPath string) []string {
	files := append([]string(nil), gitSaveGeneratedFiles...)
	if agentsHasOnlyTrustantManagedBlock(filepath.Join(workbenchPath, "AGENTS.md")) {
		files = append(files, "AGENTS.md")
	}
	return files
}

func gitIgnoredAndUntracked(workbenchPath, path string) bool {
	ignored := exec.Command("git", "check-ignore", "--quiet", "--no-index", "--", path)
	ignored.Dir = workbenchPath
	if ignored.Run() != nil {
		return false
	}
	tracked := exec.Command("git", "ls-files", "--error-unmatch", "--", path)
	tracked.Dir = workbenchPath
	return tracked.Run() != nil
}

func gitSaveAddArgs(workbenchPath string) []string {
	args := []string{"add", "-A", "--", "."}
	for _, path := range gitSaveExcludedFiles(workbenchPath) {
		// An ignored untracked file is already omitted by Git. Passing it back as
		// an explicit negative pathspec still triggers advice.addIgnoredFile and
		// makes git add fail after it has partially updated the index.
		if gitIgnoredAndUntracked(workbenchPath, path) {
			continue
		}
		args = append(args, ":(exclude)"+path)
	}
	return args
}

func gitSaveDryRunAddArgs(workbenchPath string) []string {
	args := gitSaveAddArgs(workbenchPath)
	return append([]string{"add", "--dry-run"}, args[1:]...)
}

func gitSaveResetGeneratedArgs(workbenchPath string) []string {
	args := []string{"reset", "--quiet", "HEAD", "--"}
	args = append(args, gitSaveExcludedFiles(workbenchPath)...)
	// TypeScript incremental build metadata is a local compiler artifact, not
	// application source. Resetting it also repairs an index partially staged by
	// an older failed Commit attempt.
	return append(args, "*.tsbuildinfo")
}

// handleGitStatus handles GET /api/git/status/<name>
func handleGitStatus(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/api/git/status/")
	if name == "" || !apprepo.NamePattern.MatchString(name) {
		http.Error(w, "Invalid name", http.StatusBadRequest)
		return
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, name)
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"error": "workbench not found"})
		return
	}

	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = workbenchPath
	output, err := cmd.Output()
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	changed, added, deleted := 0, 0, 0
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		if len(line) < 2 {
			continue
		}
		status := line[:2]
		if strings.Contains(status, "D") {
			deleted++
		} else if strings.Contains(status, "?") {
			added++
		} else {
			changed++
		}
	}

	clean := changed == 0 && added == 0 && deleted == 0
	// Commits made by the assistant, a terminal or launch leave the tree clean
	// but exist only in the temporary workbench until Commit pushes them.
	ahead, err := workbenchAhead(workbenchPath, filepath.Join(settings.WorkspaceDir, "workspace", name))
	if err != nil {
		log.Printf("git status %s: could not compare with the app repository: %s", name, err)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"changed": changed,
		"added":   added,
		"deleted": deleted,
		"clean":   clean,
		"ahead":   ahead,
	})
}

// workbenchAhead counts the commits of the workbench HEAD that the same branch
// of the durable bare repository does not have. A branch the bare repository
// does not know is compared with its default branch.
func workbenchAhead(workbenchPath, barePath string) (int, error) {
	if bare, err := gitOutput(barePath, "rev-parse", "--is-bare-repository"); err != nil || bare != "true" {
		return 0, errors.New("the local app repository is unavailable")
	}
	if _, err := gitOutput(workbenchPath, "rev-parse", "--quiet", "--verify", "HEAD"); err != nil {
		return 0, nil // no commit yet
	}
	args := []string{"rev-list", "--count", "HEAD"}
	for _, ref := range []string{currentBranchRef(workbenchPath), "HEAD"} {
		if ref == "" {
			continue
		}
		if saved, err := gitOutput(barePath, "rev-parse", "--quiet", "--verify", ref); err == nil {
			args = append(args, "^"+saved)
			break
		}
	}
	objects, err := filepath.Abs(filepath.Join(barePath, "objects"))
	if err != nil {
		return 0, err
	}
	cmd := gitCommand(workbenchPath, args...)
	// The bare branch can hold commits the workbench has not fetched.
	cmd.Env = envsafe.SetEnvValue(cmd.Env, "GIT_ALTERNATE_OBJECT_DIRECTORIES", objects)
	output, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("count unsaved commits: %w", err)
	}
	return strconv.Atoi(strings.TrimSpace(string(output)))
}

// currentBranchRef returns refs/heads/<branch>, or "" on a detached HEAD.
func currentBranchRef(workbenchPath string) string {
	ref, err := gitOutput(workbenchPath, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return ref
}

// pushWorkbenchHead stores the workbench HEAD in ref of the local bare
// repository and verifies that it arrived. It returns the saved commit.
func pushWorkbenchHead(workbenchPath, barePath, ref string) (string, error) {
	head, err := gitOutput(workbenchPath, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read the workbench commit: %w", err)
	}
	if savedHead, _ := gitOutput(barePath, "rev-parse", "--quiet", "--verify", ref); savedHead == head {
		return head, nil
	}
	var output bytes.Buffer
	if err := runGitCommand(workbenchPath, &output, "-c", "protocol.allow=never", "-c", "protocol.file.allow=always", "push", "--no-follow-tags", barePath, head+":"+ref); err != nil {
		return "", fmt.Errorf("save to the local app repository: %w: %s", err, strings.TrimSpace(output.String()))
	}
	if savedHead, err := gitOutput(barePath, "rev-parse", ref); err != nil || savedHead != head {
		return "", errors.New("could not verify the saved commit in the local app repository")
	}
	return head, nil
}

func ensureGitIdentity(workbenchPath string) error {
	checks := map[string]string{
		"user.email": "trustant@localhost",
		"user.name":  "Trustant",
	}
	for key, fallback := range checks {
		getCmd := exec.Command("git", "config", "--get", key)
		getCmd.Dir = workbenchPath
		if output, err := getCmd.Output(); err == nil && strings.TrimSpace(string(output)) != "" {
			continue
		}

		setCmd := exec.Command("git", "config", key, fallback)
		setCmd.Dir = workbenchPath
		if output, err := setCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git config %s failed: %s", key, string(output))
		}
	}
	return nil
}

// gitNetworkTimeout is the last resort for a git command that talks to a
// remote. It is generous so a large clone on a slow link still completes; a
// transfer that stops moving is ended earlier by the low-speed limit (HTTPS)
// and by the keepalive in gitSSHCommand.
var gitNetworkTimeout = 60 * time.Minute

const gitStalledTransferSeconds = "300"

// gitNetworkCommand is gitCommand bounded by gitNetworkTimeout. The caller must
// call cancel once the command has finished.
func gitNetworkCommand(dir string, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), gitNetworkTimeout)
	cmd := gitCommandContext(ctx, dir, args...)
	// A transport helper that outlives git must not keep the output pipe open.
	cmd.WaitDelay = 5 * time.Second
	return cmd, cancel
}

func gitCommand(dir string, args ...string) *exec.Cmd {
	return gitCommandContext(context.Background(), dir, args...)
}

func gitCommandContext(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if environment, err := github.ManagedEnvironment(); err == nil {
		cmd.Env = environment
	} else {
		cmd.Env = os.Environ()
	}
	if homeDir, err := os.UserHomeDir(); err == nil {
		cmd.Env = envsafe.SetEnvValue(cmd.Env, "GIT_SSH_COMMAND", gitSSHCommand(homeDir))
	}
	cmd.Env = envsafe.SetEnvValue(cmd.Env, "GIT_HTTP_LOW_SPEED_LIMIT", "1")
	cmd.Env = envsafe.SetEnvValue(cmd.Env, "GIT_HTTP_LOW_SPEED_TIME", gitStalledTransferSeconds)
	return cmd
}

// gitSSHCommand is the ssh command git uses for remotes. A host seen for the
// first time is recorded in a Trustant-owned known-hosts file and any later key
// change is refused, so a man in the middle cannot silently take over the
// deploy key's connections. StrictHostKeyChecking=no must not come back here.
func gitSSHCommand(homeDir string) string {
	sshDir := filepath.Join(homeDir, ".ssh")
	return fmt.Sprintf("ssh -i %s -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=%s"+
		" -o ConnectTimeout=30 -o ServerAliveInterval=30 -o ServerAliveCountMax=4",
		filepath.Join(sshDir, "id_ed25519"), filepath.Join(sshDir, "known_hosts_trustant"))
}

func runGitCommand(dir string, output *bytes.Buffer, args ...string) error {
	return runGitCommandStreaming(nil, dir, output, args...)
}

// runGitCommandStreaming is runGitCommand with progress streaming: when stream
// is an SSE writer each output line is also emitted as an `output` event as it
// is produced. Passing nil gives the plain buffered behaviour.
// See spec/6-publish.md.
func runGitCommandStreaming(stream http.ResponseWriter, dir string, output *bytes.Buffer, args ...string) error {
	cmd, cancel := gitNetworkCommand(dir, args...)
	defer cancel()
	banner := fmt.Sprintf("$ git %s", strings.Join(args, " "))
	if stream != nil {
		progress.ReportOutput(stream, banner)
		var collected bytes.Buffer
		err := progress.RunStreamingCommand(stream, &collected, cmd)
		if output != nil && collected.Len() > 0 {
			fmt.Fprintf(output, "%s\n%s", banner, collected.String())
			if !bytes.HasSuffix(collected.Bytes(), []byte("\n")) {
				output.WriteByte('\n')
			}
		}
		return err
	}
	data, err := cmd.CombinedOutput()
	if output != nil && len(data) > 0 {
		fmt.Fprintf(output, "%s\n%s", banner, string(data))
		if !bytes.HasSuffix(data, []byte("\n")) {
			output.WriteByte('\n')
		}
	}
	return err
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := gitCommand(dir, args...)
	output, err := cmd.Output()
	return strings.TrimSpace(string(output)), err
}

func gitOutputRaw(dir string, args ...string) (string, error) {
	cmd := gitCommand(dir, args...)
	output, err := cmd.Output()
	return string(output), err
}

func gitRefEquals(dir, left, right string) bool {
	leftSha, leftErr := gitOutput(dir, "rev-parse", "--verify", left)
	rightSha, rightErr := gitOutput(dir, "rev-parse", "--verify", right)
	return leftErr == nil && rightErr == nil && leftSha == rightSha
}

func gitIsAncestor(dir, ancestor, descendant string) bool {
	cmd := gitCommand(dir, "merge-base", "--is-ancestor", ancestor, descendant)
	return cmd.Run() == nil
}

func gitDefaultBranch(dir string) (string, error) {
	branch, err := gitOutput(dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || strings.TrimSpace(branch) == "" {
		return "", errors.New("repository default branch is not configured")
	}
	check := gitCommand(dir, "check-ref-format", "--branch", branch)
	if check.Run() != nil {
		return "", errors.New("repository default branch is invalid")
	}
	return branch, nil
}

func parseGitStatusEntries(status string) []gitStatusEntry {
	var entries []gitStatusEntry
	for _, line := range strings.Split(strings.TrimRight(status, "\n"), "\n") {
		if line == "" || len(line) < 4 {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if strings.Contains(path, " -> ") {
			parts := strings.Split(path, " -> ")
			path = parts[len(parts)-1]
		}
		path = strings.Trim(path, `"`)
		entries = append(entries, gitStatusEntry{
			line: line,
			code: line[:2],
			path: path,
		})
	}
	return entries
}

func splitGitPullStatus(workbenchPath, status string) (generated []gitStatusEntry, user []gitStatusEntry) {
	for _, entry := range parseGitStatusEntries(status) {
		if isGitPullGeneratedEntry(workbenchPath, entry) {
			generated = append(generated, entry)
		} else {
			user = append(user, entry)
		}
	}
	return generated, user
}

func isGitPullGeneratedEntry(workbenchPath string, entry gitStatusEntry) bool {
	if gitPullGeneratedFiles[entry.path] {
		return true
	}
	if entry.path == "AGENTS.md" {
		return agentsHasOnlyTrustantManagedBlock(filepath.Join(workbenchPath, entry.path))
	}
	return false
}

func agentsHasOnlyTrustantManagedBlock(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	content := string(data)
	start := strings.Index(content, trustantAgentsBegin)
	end := strings.Index(content, trustantAgentsEnd)
	if start < 0 || end < start {
		return false
	}
	end += len(trustantAgentsEnd)
	return strings.TrimSpace(content[:start]) == "" && strings.TrimSpace(content[end:]) == ""
}

func cleanGeneratedGitPullStatus(workbenchPath string, output *bytes.Buffer, entries []gitStatusEntry) error {
	var staged []string
	var restore []string
	var clean []string
	for _, entry := range entries {
		if entry.code[0] != '?' && entry.code[0] != ' ' {
			staged = append(staged, entry.path)
		}
		if entry.code != "??" && entry.code[0] != 'A' {
			restore = append(restore, entry.path)
		}
		if entry.code == "??" || entry.code[0] == 'A' {
			clean = append(clean, entry.path)
		}
	}
	if len(staged) > 0 {
		args := append([]string{"restore", "--staged", "--"}, staged...)
		if err := runGitCommand(workbenchPath, output, args...); err != nil {
			return err
		}
	}
	if len(restore) > 0 {
		args := append([]string{"restore", "--"}, restore...)
		if err := runGitCommand(workbenchPath, output, args...); err != nil {
			return err
		}
	}
	if len(clean) > 0 {
		args := append([]string{"clean", "-f", "--"}, clean...)
		if err := runGitCommand(workbenchPath, output, args...); err != nil {
			return err
		}
	}
	return nil
}

func configuredProductionRepo(name string) string {
	cfg, err := loadWorkspaceConfig()
	if err != nil || cfg.Apps == nil || cfg.Apps[name] == nil || cfg.Apps[name].Production == nil {
		return ""
	}
	return cfg.Apps[name].Production["OPS_REPO"]
}

func ensureProductionRemote(workspacePath, repo string, output *bytes.Buffer) error {
	return ensureProductionRemoteStreaming(nil, workspacePath, repo, output)
}

// ensureProductionRemoteStreaming is ensureProductionRemote with progress
// streaming; stream may be nil for the plain buffered behaviour.
func ensureProductionRemoteStreaming(stream http.ResponseWriter, workspacePath, repo string, output *bytes.Buffer) error {
	repoURL, _, err := github.ManagedRemoteURL(repo)
	if err != nil {
		return err
	}
	removeCmd := gitCommand(workspacePath, "remote", "remove", "production")
	removeCmd.Run()
	if err := runGitCommandStreaming(stream, workspacePath, output, "remote", "add", "production", repoURL); err != nil {
		return fmt.Errorf("failed to configure production remote: %w", err)
	}
	return nil
}

func runOpsIdeRefresh(workbenchPath string, output *bytes.Buffer) error {
	cleanCmd := opsIDECommand(workbenchPath, "clean")
	cleanOutput, cleanErr := cleanCmd.CombinedOutput()
	if output != nil && len(cleanOutput) > 0 {
		fmt.Fprintf(output, "$ ops ide clean\n%s", string(cleanOutput))
		if !bytes.HasSuffix(cleanOutput, []byte("\n")) {
			output.WriteByte('\n')
		}
	}
	if cleanErr != nil {
		return fmt.Errorf("ops ide clean failed: %w", cleanErr)
	}

	deployOutput, deployErr := deployWholeApp(workbenchPath)
	if output != nil && len(deployOutput) > 0 {
		fmt.Fprintf(output, "$ ops ide deploy\n%s", string(deployOutput))
		if !bytes.HasSuffix(deployOutput, []byte("\n")) {
			output.WriteByte('\n')
		}
	}
	if deployErr != nil {
		return fmt.Errorf("ops ide deploy failed: %w", deployErr)
	}
	if refused := refusedReport(string(deployOutput)); refused != "" {
		return errors.New(refused)
	}
	return nil
}

// gitDeployLockfiles are the lock files `bun install` may rewrite during a
// deploy: the app's own and those of the actions, the only places it installs.
func gitDeployLockfiles() []string {
	var specs []string
	for _, name := range []string{"bun.lock", "bun.lockb", "package-lock.json"} {
		specs = append(specs, ":(glob)"+name, ":(glob)packages/*/*/"+name)
	}
	return specs
}

// gitPathUnchanged reports whether index and working tree hold path as HEAD does.
// A path neither of them has is unchanged too.
func gitPathUnchanged(dir, file string) (bool, error) {
	status, err := gitOutputRaw(dir, "status", "--porcelain", "--untracked-files=all", "--", ":(literal)"+file)
	return err == nil && status == "", err
}

// cleanTrackedLockfiles lists, before a deploy, the lock files it may restore
// afterwards: a change already there belongs to the user.
func cleanTrackedLockfiles(workbenchPath string) []string {
	args := append([]string{"ls-files", "-z", "--"}, gitDeployLockfiles()...)
	tracked, err := gitOutputRaw(workbenchPath, args...)
	if err != nil {
		log.Printf("git deploy: cannot list the lock files of %s: %s", workbenchPath, err)
		return nil
	}
	var clean []string
	for _, file := range strings.Split(tracked, "\x00") {
		if file == "" {
			continue
		}
		if unchanged, _ := gitPathUnchanged(workbenchPath, file); unchanged {
			clean = append(clean, file)
		}
	}
	return clean
}

// restoreDeployedLockfiles undoes what the deploy wrote in lockfiles, which would
// otherwise make the next pull refuse changes the user did not make. A changed
// package.json keeps its lock file. It returns a message for the user when a
// file cannot be restored.
func restoreDeployedLockfiles(workbenchPath string, lockfiles []string) string {
	var failed []string
	for _, file := range lockfiles {
		unchanged, err := gitPathUnchanged(workbenchPath, file)
		if unchanged {
			continue
		}
		if err == nil {
			var samePackage bool
			samePackage, err = gitPathUnchanged(workbenchPath, path.Join(path.Dir(file), "package.json"))
			if err == nil && !samePackage {
				continue
			}
		}
		if err == nil {
			var output bytes.Buffer
			if err = runGitCommand(workbenchPath, &output, "checkout", "HEAD", "--", ":(literal)"+file); err != nil {
				err = fmt.Errorf("%w: %s", err, strings.TrimSpace(output.String()))
			}
		}
		if err != nil {
			log.Printf("git deploy: cannot restore %s in %s: %s", file, workbenchPath, err)
			failed = append(failed, file)
		}
	}
	if len(failed) == 0 {
		return ""
	}
	return fmt.Sprintf("The deploy changed %s, which could not be restored. Commit or Revert before the next pull.", strings.Join(failed, ", "))
}

// handleGitDeploy handles POST /api/git/deploy
func handleGitDeploy(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodPost) {
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if req.Name == "" || !apprepo.NamePattern.MatchString(req.Name) {
		http.Error(w, "Invalid name", http.StatusBadRequest)
		return
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, req.Name)
	info, err := os.Stat(workbenchPath)
	if os.IsNotExist(err) || (err == nil && !info.IsDir()) {
		httpjson.WriteStatus(w, http.StatusBadRequest, map[string]string{"error": "workbench not found"})
		return
	}
	if err != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	unlock := lockRuntimeLifecycle("deploy " + req.Name)
	defer unlock()
	watcher, err := pauseForDeploy("git deploy", req.Name)
	if err != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// Git Pull offers this for any card, whatever app was logged in last.
	if err := openDeploySession(context.Background(), req.Name, retryWithRedeploy, reopenForAccount); err != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": withWarning(err.Error(), watcher.resumeAfterFailedLogin(req.Name))})
		return
	}

	var output bytes.Buffer
	lockfiles := cleanTrackedLockfiles(workbenchPath)
	deployErr := runOpsIdeRefresh(workbenchPath, &output)
	// Before resume: nothing watches the files yet.
	restoreWarning := restoreDeployedLockfiles(workbenchPath, lockfiles)
	warning := watcher.resume()
	if restoreWarning != "" {
		warning = withWarning(restoreWarning, warning)
	}
	if deployErr != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
			"error":  withWarning(deployErr.Error(), warning),
			"output": strings.TrimSpace(output.String()),
		})
		return
	}
	httpjson.WriteStatus(w, http.StatusOK, map[string]string{
		"message": withWarning("deployment completed", warning),
		"output":  strings.TrimSpace(output.String()),
	})
}

// handleGitPull handles POST /api/git/pull
func handleGitPull(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodPost) {
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if req.Name == "" || !apprepo.NamePattern.MatchString(req.Name) {
		http.Error(w, "Invalid name", http.StatusBadRequest)
		return
	}

	workspacePath := filepath.Join(settings.WorkspaceDir, "workspace", req.Name)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		httpjson.WriteStatus(w, http.StatusBadRequest, map[string]string{"error": "app not found in workspace"})
		return
	}

	// A pull moves the workspace branch and the workbench checkout, which a
	// concurrent Save, Revert or launch also write: serialized with them, a
	// commit saved meanwhile cannot be overwritten by the fast-forward.
	unlock := lockRuntimeLifecycle("pull " + req.Name)
	defer unlock()

	workbenchPath := filepath.Join(settings.WorkbenchDir, req.Name)
	workbenchExists := false
	if info, err := os.Stat(workbenchPath); err == nil && info.IsDir() {
		workbenchExists = true
	} else if err != nil && !os.IsNotExist(err) {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	var output bytes.Buffer
	branch, err := gitDefaultBranch(workspacePath)
	if err != nil {
		httpjson.WriteStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	remote := "origin"
	if opsRepo := configuredProductionRepo(req.Name); opsRepo != "" {
		remote = "production"
		if err := ensureProductionRemote(workspacePath, opsRepo, &output); err != nil {
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
				"error":  err.Error(),
				"output": output.String(),
			})
			return
		}
	}

	if workbenchExists {
		status, err := gitOutputRaw(workbenchPath, "status", "--porcelain")
		if err != nil {
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": "git status failed: " + err.Error()})
			return
		}
		if status != "" {
			generatedEntries, userEntries := splitGitPullStatus(workbenchPath, status)
			if len(userEntries) > 0 {
				var userStatus strings.Builder
				for _, entry := range userEntries {
					userStatus.WriteString(entry.line)
					userStatus.WriteByte('\n')
				}
				httpjson.WriteStatus(w, http.StatusConflict, map[string]string{
					"error":  "workbench has unsaved changes; save or revert before pulling",
					"output": strings.TrimSpace(userStatus.String()),
				})
				return
			}
			if err := cleanGeneratedGitPullStatus(workbenchPath, &output, generatedEntries); err != nil {
				httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
					"error":  "failed to clean generated Trustant files before pull: " + err.Error(),
					"output": output.String(),
				})
				return
			}
		}
		workbenchBranch, branchErr := gitOutput(workbenchPath, "branch", "--show-current")
		if branchErr != nil || workbenchBranch != branch {
			httpjson.WriteStatus(w, http.StatusConflict, map[string]string{
				"error": fmt.Sprintf("workbench must be on default branch %s before pulling", branch),
			})
			return
		}
		remoteTrackingRef := "origin/" + branch
		if err := runGitCommand(workbenchPath, &output, "fetch", "origin", branch+":refs/remotes/"+remoteTrackingRef); err != nil {
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
				"error":  "git fetch local origin failed: " + err.Error(),
				"output": output.String(),
			})
			return
		}
		if !gitIsAncestor(workbenchPath, "HEAD", remoteTrackingRef) {
			httpjson.WriteStatus(w, http.StatusConflict, map[string]string{
				"error":  "workbench has local commits or divergent history; save/push or resolve before pulling",
				"output": output.String(),
			})
			return
		}
	}

	if err := runGitCommand(workspacePath, &output, "fetch", remote, branch); err != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
			"error":  fmt.Sprintf("git fetch %s failed: %s", remote, err.Error()),
			"output": output.String(),
		})
		return
	}

	updated := false
	ahead := "" // set when there is nothing to receive but commits the remote lacks
	branchRef := "refs/heads/" + branch
	// Resolved once, so the ancestry check and the update talk about the same
	// commits, and the update names the old value: if the branch moved after
	// the check (a push from the workbench), update-ref fails instead of
	// silently discarding that commit.
	oldSha, oldErr := gitOutput(workspacePath, "rev-parse", "--verify", branchRef+"^{commit}")
	newSha, newErr := gitOutput(workspacePath, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if oldErr != nil || newErr != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
			"error":  "cannot resolve the local or fetched branch",
			"output": output.String(),
		})
		return
	}
	if oldSha != newSha && gitIsAncestor(workspacePath, newSha, oldSha) {
		count, err := gitOutput(workspacePath, "rev-list", "--count", newSha+".."+oldSha)
		if err != nil {
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
				"error":  "git rev-list failed: " + err.Error(),
				"output": output.String(),
			})
			return
		}
		noun := "commits"
		if count == "1" {
			noun = "commit"
		}
		ahead = fmt.Sprintf("nothing to pull, %s local %s not on the remote", count, noun)
	} else if oldSha != newSha {
		if !gitIsAncestor(workspacePath, oldSha, newSha) {
			httpjson.WriteStatus(w, http.StatusConflict, map[string]string{
				"error":  "remote history diverged from the local workspace; pull requires fast-forward",
				"output": output.String(),
			})
			return
		}
		if err := runGitCommand(workspacePath, &output, "update-ref", branchRef, newSha, oldSha); err != nil {
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
				"error":  "git update-ref failed: " + err.Error(),
				"output": output.String(),
			})
			return
		}
		updated = true
	}

	workbenchUpdated := false
	if workbenchExists {
		before, _ := gitOutput(workbenchPath, "rev-parse", "HEAD")
		remoteTrackingRef := "origin/" + branch
		if err := runGitCommand(workbenchPath, &output, "fetch", "origin", branch+":refs/remotes/"+remoteTrackingRef); err != nil {
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
				"error":  "git fetch updated workspace failed: " + err.Error(),
				"output": output.String(),
			})
			return
		}
		if err := runGitCommand(workbenchPath, &output, "merge", "--ff-only", remoteTrackingRef); err != nil {
			httpjson.WriteStatus(w, http.StatusConflict, map[string]string{
				"error":  "workbench fast-forward failed: " + err.Error(),
				"output": output.String(),
			})
			return
		}
		after, _ := gitOutput(workbenchPath, "rev-parse", "HEAD")
		workbenchUpdated = before != "" && after != "" && before != after
	}

	message := "already up to date"
	if updated || workbenchUpdated {
		message = "pulled updates successfully"
	}
	if ahead != "" {
		message = ahead
		if workbenchUpdated {
			message = "workbench updated from the local repository; " + ahead
		}
	}
	httpjson.WriteStatus(w, http.StatusOK, gitPullResponse{
		Message:          message,
		Output:           strings.TrimSpace(output.String()),
		Updated:          updated,
		WorkbenchUpdated: workbenchUpdated,
	})
}

const (
	gitSaveDefaultMessage = "save from trustant"
	gitSaveMaxMessage     = 2000 // runes
)

// gitSaveCommitMessage turns the user's Commit comment (upstream issue #231)
// into the git commit message: CRLF normalised, trimmed, capped; empty falls
// back to the historical default. It is passed as an exec argument, never via
// a shell.
func gitSaveCommitMessage(msg string) string {
	msg = strings.ReplaceAll(msg, "\r\n", "\n")
	msg = strings.ReplaceAll(msg, "\r", "\n")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return gitSaveDefaultMessage
	}
	if runes := []rune(msg); len(runes) > gitSaveMaxMessage {
		msg = strings.TrimSpace(string(runes[:gitSaveMaxMessage]))
	}
	return msg
}

// commitWorkbench commits the app-owned changes of a workbench with message
// (see gitSaveCommitMessage; empty means the default).
func commitWorkbench(workbenchPath, message string) (bool, error) {
	// Preflight before touching the index. Git can otherwise stage valid paths
	// before returning an ignored-file error for a later pathspec.
	dryRunCmd := exec.Command("git", gitSaveDryRunAddArgs(workbenchPath)...)
	dryRunCmd.Dir = workbenchPath
	if output, err := dryRunCmd.CombinedOutput(); err != nil {
		return false, errors.New("git add preflight failed: " + string(output))
	}

	// Stage app-owned files while keeping launch-generated configuration out of
	// commits. In particular, .mcp.json can contain runtime service credentials.
	addCmd := exec.Command("git", gitSaveAddArgs(workbenchPath)...)
	addCmd.Dir = workbenchPath
	if output, err := addCmd.CombinedOutput(); err != nil {
		return false, errors.New("git add failed: " + string(output))
	}

	// Negative pathspecs do not unstage files left in the index by an earlier
	// interrupted Commit. Restore every generated path to HEAD before checking
	// what will be committed.
	resetGeneratedCmd := exec.Command("git", gitSaveResetGeneratedArgs(workbenchPath)...)
	resetGeneratedCmd.Dir = workbenchPath
	if output, err := resetGeneratedCmd.CombinedOutput(); err != nil {
		return false, errors.New("git index cleanup failed: " + string(output))
	}

	// Check the index rather than the complete worktree: excluded generated
	// files remain available locally but are intentionally not commit inputs.
	statusCmd := exec.Command("git", "diff", "--cached", "--name-only")
	statusCmd.Dir = workbenchPath
	statusOutput, err := statusCmd.Output()
	if err != nil {
		return false, errors.New("git staged status failed: " + err.Error())
	}
	if strings.TrimSpace(string(statusOutput)) == "" {
		return false, nil
	}

	if err := ensureGitIdentity(workbenchPath); err != nil {
		return false, err
	}

	// git commit
	commitCmd := exec.Command("git", "commit", "-m", gitSaveCommitMessage(message))
	commitCmd.Dir = workbenchPath
	if output, err := commitCmd.CombinedOutput(); err != nil {
		return false, errors.New("git commit failed: " + string(output))
	}

	return true, nil
}

// saveWorkbench persists the current branch in the app's local bare repository,
// including commits left behind by a failed push on an earlier attempt. It deploys
// nothing. An empty message is the default one.
func saveWorkbench(app, message string) error {
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(workbenchPath, ".git")); err != nil {
		return fmt.Errorf("open workbench repository: %w", err)
	}
	barePath, err := filepath.Abs(filepath.Join(settings.WorkspaceDir, "workspace", app))
	if err != nil {
		return err
	}
	if bare, err := gitOutput(barePath, "rev-parse", "--is-bare-repository"); err != nil || bare != "true" {
		return errors.New("the local app repository is unavailable")
	}
	bareRef, err := gitOutput(barePath, "symbolic-ref", "HEAD")
	if err != nil {
		return fmt.Errorf("read the local app branch: %w", err)
	}
	if workbenchRef, err := gitOutput(workbenchPath, "symbolic-ref", "HEAD"); err != nil || workbenchRef != bareRef {
		return errors.New("check out the app's default branch first")
	}
	if _, err := commitWorkbench(workbenchPath, message); err != nil {
		return err
	}
	head, err := pushWorkbenchHead(workbenchPath, barePath, bareRef)
	if err != nil {
		return err
	}

	// Refuse to leave if a writer changed app files during the save.
	args := []string{"status", "--porcelain", "--", ".", ":(exclude)*.tsbuildinfo"}
	for _, path := range gitSaveExcludedFiles(workbenchPath) {
		args = append(args, ":(exclude)"+path)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = workbenchPath
	status, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("verify workbench status: %w", err)
	}
	if len(status) != 0 || !gitRefEquals(workbenchPath, "HEAD", head) {
		return errors.New("the workbench changed during the save. Finish editing, then try again")
	}
	return nil
}

// handleGitSave handles POST /api/git/save
func handleGitSave(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodPost) {
		return
	}

	var req struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Name == "" || !apprepo.NamePattern.MatchString(req.Name) {
		http.Error(w, "Invalid name", http.StatusBadRequest)
		return
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, req.Name)
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"error": "workbench not found"})
		return
	}

	unlock := lockRuntimeLifecycle("save " + req.Name)
	defer unlock()

	if current, err := readCurrentApp(); err == nil && current != req.Name {
		httpjson.WriteStatus(w, http.StatusOK, map[string]string{"error": "app is no longer active. Reopen it in Edit to commit and deploy"})
		return
	} else if err != nil && !os.IsNotExist(err) {
		httpjson.WriteStatus(w, http.StatusOK, map[string]string{"error": "could not verify the active app: " + err.Error()})
		return
	}

	answer, _ := commitAndDeploy(workbenchPath, req.Name, req.Message)
	httpjson.WriteStatus(w, http.StatusOK, answer)
}

// commitAndDeploy commits the workbench of app, pushes it to the bare repository
// and deploys it: the UI's Commit and the MCP server's app_save. It returns the
// "message" or "error" to report, and whether it deployed the whole app. An error
// with "saved" came after the push: only the deploy failed. Callers hold the
// runtime lifecycle lock.
func commitAndDeploy(workbenchPath, app, message string) (answer map[string]string, deployed bool) {
	committed, err := commitWorkbench(workbenchPath, message)
	if err != nil {
		return map[string]string{"error": err.Error()}, false
	}
	barePath, err := filepath.Abs(filepath.Join(settings.WorkspaceDir, "workspace", app))
	if err != nil {
		return map[string]string{"error": err.Error()}, false
	}
	// A clean tree can still hold commits the bare repository does not have: the
	// assistant's, a terminal's, launch's, or an earlier Commit whose push failed.
	ahead, err := workbenchAhead(workbenchPath, barePath)
	if err != nil {
		return map[string]string{"error": err.Error()}, false
	}
	if !committed && ahead == 0 {
		return map[string]string{"message": "nothing to save"}, false
	}
	ref := currentBranchRef(workbenchPath)
	if ref == "" {
		return map[string]string{"error": "the workbench is not on a branch. Check out the app's branch, then commit again"}, false
	}
	if _, err := pushWorkbenchHead(workbenchPath, barePath, ref); err != nil {
		return map[string]string{"error": "git push failed: " + err.Error()}, false
	}

	notDeployed := func(problem string) (map[string]string, bool) {
		return map[string]string{"error": problem, "saved": "true"}, false
	}
	watcher, err := pauseForDeploy("commit", app)
	if err != nil {
		return notDeployed("the changes are saved but were not deployed: " + err.Error())
	}
	// app_save can name another app than the one open in Edit. Its context is not
	// used: the changes are saved, so a cancelled call deploys them all the same.
	if err := openDeploySession(context.Background(), app, retryWithRedeploy, reopenForAccount); err != nil {
		return notDeployed(withWarning("the changes are saved but were not deployed: "+err.Error(), watcher.resumeAfterFailedLogin(app)))
	}
	deployErr := ""
	for _, subcommand := range []string{"clean", "deploy"} {
		run := deployWholeApp
		if subcommand == "clean" {
			run = func(root string) ([]byte, error) { return opsIDECommand(root, "clean").CombinedOutput() }
		}
		output, err := run(workbenchPath)
		if err != nil {
			log.Printf("ops ide %s failed: %s, output: %s", subcommand, err, string(output))
			deployErr = fmt.Sprintf("ops ide %s failed: %s", subcommand, output)
			break
		}
		if subcommand == "deploy" {
			if refused := refusedReport(string(output)); refused != "" {
				deployErr = "the changes are saved, but " + refused
			}
		}
	}
	warning := watcher.resume()
	if deployErr != "" {
		return notDeployed(withWarning(deployErr, warning))
	}
	return map[string]string{"message": withWarning("committed and deployed successfully", warning)}, true
}

func handleGit(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodPost) {
		return
	}

	var req struct {
		Name string `json:"name"`
		Cmd  string `json:"cmd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Validate name
	if req.Name == "" {
		http.Error(w, "Name is required", http.StatusBadRequest)
		return
	}
	if !apprepo.NamePattern.MatchString(req.Name) {
		http.Error(w, "Invalid name format", http.StatusBadRequest)
		return
	}

	// Validate command
	if req.Cmd == "" {
		http.Error(w, "Command is required", http.StatusBadRequest)
		return
	}

	// Run git commands in the workbench directory (working tree)
	workbenchPath := filepath.Join(settings.WorkbenchDir, req.Name)
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		http.Error(w, "Workbench not found", http.StatusNotFound)
		return
	}

	// Only the revert command the UI issues is accepted. Arbitrary git
	// arguments would allow command execution (-c core.sshCommand=..., --upload-pack).
	if req.Cmd != "checkout ." {
		http.Error(w, "Unsupported command", http.StatusBadRequest)
		return
	}

	// Revert deploys afterwards: same rules as Commit, so a stale Edit tab
	// cannot act while another app is active.
	unlock := lockRuntimeLifecycle("revert " + req.Name)
	defer unlock()
	if current, err := readCurrentApp(); err == nil && current != req.Name {
		httpjson.WriteStatus(w, http.StatusConflict, map[string]string{"error": "app is no longer active. Reopen it in Edit to revert and deploy"})
		return
	} else if err != nil && !os.IsNotExist(err) {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": "could not verify the active app: " + err.Error()})
		return
	}

	// Execute git command
	cmd := exec.Command("git", "checkout", ".")
	cmd.Dir = workbenchPath

	output, err := cmd.CombinedOutput()
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"error":  err.Error(),
			"output": string(output),
		})
		return
	}

	// After checkout, also unstage and remove untracked files
	if req.Cmd == "checkout ." {
		// Unstage any staged new files first
		resetCmd := exec.Command("git", "reset", "HEAD")
		resetCmd.Dir = workbenchPath
		if resetOutput, resetErr := resetCmd.CombinedOutput(); resetErr != nil {
			log.Printf("Warning: git reset failed: %s, output: %s", resetErr, string(resetOutput))
		} else {
			output = append(output, resetOutput...)
		}

		// Re-run checkout to revert any previously staged modifications
		recheckoutCmd := exec.Command("git", "checkout", ".")
		recheckoutCmd.Dir = workbenchPath
		if recheckoutOutput, recheckoutErr := recheckoutCmd.CombinedOutput(); recheckoutErr != nil {
			log.Printf("Warning: git checkout after reset failed: %s, output: %s", recheckoutErr, string(recheckoutOutput))
		} else {
			output = append(output, recheckoutOutput...)
		}

		// NEVER add -x here. Trustant's generated runtime state (.mcp.json,
		// .acp-data/, .env, and the CLAUDE.md/.claude links) is deliberately
		// ignored by the managed .gitignore precisely so that it outlives a
		// revert. -x would delete exactly those files and leave the app unable
		// to reach its services until the next full launch.
		cleanCmd := exec.Command("git", "clean", "-fd")
		cleanCmd.Dir = workbenchPath
		if cleanOutput, cleanErr := cleanCmd.CombinedOutput(); cleanErr != nil {
			log.Printf("Warning: git clean failed: %s, output: %s", cleanErr, string(cleanOutput))
		} else {
			output = append(output, cleanOutput...)
		}

		watcher, watcherErr := pauseForDeploy("revert", req.Name)
		if watcherErr != nil {
			log.Printf("Warning: the watcher is not restarted after the revert: %s", watcherErr)
		}
		// Before ops ide clean, which ends the watcher: a refusal leaves the
		// preview running.
		if err := openDeploySession(context.Background(), req.Name, retryWithRedeploy, reopenForAccount); err != nil {
			log.Printf("Warning: deploy after revert skipped: %s", err)
			httpjson.WriteStatus(w, http.StatusOK, map[string]string{
				"error":  withWarning("the changes are reverted but were not deployed: "+err.Error(), watcher.resumeAfterFailedLogin(req.Name)),
				"output": string(output),
			})
			return
		}

		// Run ops ide clean, then deploy, after the revert. A failure is
		// reported as an error, as Save does: a 200 with the failure only in
		// the log would tell the user the reverted code is running when the
		// previous deployment still is.
		deployErr, refused := "", ""
		if opsCleanOutput, opsCleanErr := opsIDECommand(workbenchPath, "clean").CombinedOutput(); opsCleanErr != nil {
			log.Printf("Warning: ops ide clean failed: %s, output: %s", opsCleanErr, string(opsCleanOutput))
			deployErr = fmt.Sprintf("ops ide clean failed: %s", opsCleanOutput)
		} else {
			output = append(output, opsCleanOutput...)
			if opsDeployOutput, opsDeployErr := deployWholeApp(workbenchPath); opsDeployErr != nil {
				log.Printf("Warning: ops ide deploy failed: %s, output: %s", opsDeployErr, string(opsDeployOutput))
				deployErr = fmt.Sprintf("ops ide deploy failed: %s", opsDeployOutput)
			} else {
				output = append(output, opsDeployOutput...)
				refused = refusedReport(string(opsDeployOutput))
			}
		}
		warning := watcher.resume()
		problem := ""
		if deployErr != "" {
			problem = "the changes are reverted but were not deployed: " + deployErr
		} else if refused != "" {
			problem = "the changes are reverted, but " + refused
		}
		if problem != "" {
			httpjson.WriteStatus(w, http.StatusOK, map[string]string{
				"error":  withWarning(problem, warning),
				"output": string(output),
			})
			return
		}
		output = []byte(withWarning(string(output), warning))
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"output": string(output),
	})
}
