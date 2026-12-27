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
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/github"
	"github.com/trustant/trustant/internal/progress"
)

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

func gitPathIsTracked(workbenchPath, path string) bool {
	cmd := exec.Command("git", "ls-files", "--error-unmatch", "--", path)
	cmd.Dir = workbenchPath
	return cmd.Run() == nil
}

// commitOnly commits exactly the additions in add and the index removals in
// remove, leaving anything else the user or the assistant staged in the index
// for their own commit.
//
// WHY a temporary index and not "git commit -- <paths>": with paths, git commits
// their working-tree content, so a file just untracked with "git rm --cached"
// but still on disk would be committed again instead of removed.
func commitOnly(workbenchPath, message string, add, remove []string) ([]byte, error) {
	tempDir, err := os.MkdirTemp("", "trustant-index-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tempDir)
	env := append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(tempDir, "index"))
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = workbenchPath
		cmd.Env = env
		return cmd.CombinedOutput()
	}
	// An unborn branch has no HEAD to start from: the commit then holds only
	// the additions.
	base := []string{"read-tree", "--empty"}
	if exec.Command("git", "-C", workbenchPath, "rev-parse", "--verify", "--quiet", "HEAD^{commit}").Run() == nil {
		base = []string{"read-tree", "HEAD"}
	}
	if output, err := run(base...); err != nil {
		return output, err
	}
	if len(add) > 0 {
		if output, err := run(append([]string{"add", "--"}, add...)...); err != nil {
			return output, err
		}
	}
	if len(remove) > 0 {
		if output, err := run(append([]string{"rm", "--cached", "-r", "--quiet", "--ignore-unmatch", "--"}, remove...)...); err != nil {
			return output, err
		}
	}
	return run("commit", "-m", message)
}
