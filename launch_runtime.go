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
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/runtimelog"
	"github.com/trustant/trustant/internal/settings"
)

// The last launch steps (handleLaunchGet): they start TruACP and the
// `ops ide devel` watcher in one process group. A step that fails stops the group
// itself, and removes the pgid file once it is written; the handler removes the
// current marker.

// launchedRuntime is the runtime of a launch.
type launchedRuntime struct {
	app, workbenchPath string

	// Set by prepareLaunchRuntime.
	browserURL     string
	extensionPath  string
	watcherLogPath string
	manifestPath   string
	notebookEnv    []string

	// Set by startTruACP.
	bootstrap bool // the assistant was asked to run the bootstrap notebook
	pgid      int
}

// prepareLaunchRuntime resolves and writes what TruACP and the watcher read when
// they start: the extension, the watcher log, the runtime manifest and the
// notebook settings.
func prepareLaunchRuntime(app, workbenchPath string, r *http.Request) (*launchedRuntime, error) {
	browserURL, err := browserVisibleDevelopmentURL(r)
	if err != nil {
		log.Printf("Trustant Pi development URL resolution failed: %s", err)
		return nil, launchFailuref("failed to resolve browser-visible development URL: %s", err)
	}
	extensionPath, err := trustantPiExtensionPath()
	if err != nil {
		log.Printf("Trustant Pi extension validation failed: %s", err)
		return nil, launchFailuref("failed to validate Trustant Pi extension: %s", err)
	}
	watcherLogPath, err := runtimelog.OpsDevelPath(app)
	if err != nil {
		log.Printf("Trustant watcher log path resolution failed: %s", err)
		return nil, launchFailuref("failed to resolve ops ide devel log: %s", err)
	}
	initialWatcherLog, err := runtimelog.OpenRotating(watcherLogPath)
	if err != nil {
		log.Printf("Trustant watcher log initialization failed: %s", err)
		return nil, launchFailuref("failed to initialize ops ide devel log: %s", err)
	}
	// WHY: create and protect the host-owned log before Pi validates the
	// manifest, so managed mode never starts with a declared but absent source.
	fmt.Fprintf(initialWatcherLog, "\n[trustant] preparing ops ide devel for %s at %s\n", app, time.Now().Format(time.RFC3339))
	initialWatcherLog.Close()
	runtimeManifestPath, err := writeTrustantPiRuntimeManifest(app, workbenchPath, browserURL, watcherLogPath)
	if err != nil {
		log.Printf("Trustant Pi runtime manifest generation failed: %s", err)
		return nil, launchFailuref("failed to generate Trustant Pi runtime manifest: %s", err)
	}
	notebookEnv, err := notebookRuntimeEnvironment(app)
	if err != nil {
		log.Printf("Trustant notebook configuration failed: %s", err)
		return nil, launchFailuref("failed to prepare notebook configuration: %s", err)
	}
	return &launchedRuntime{
		app:            app,
		workbenchPath:  workbenchPath,
		browserURL:     browserURL,
		extensionPath:  extensionPath,
		watcherLogPath: watcherLogPath,
		manifestPath:   runtimeManifestPath,
		notebookEnv:    notebookEnv,
	}, nil
}

// truacpEnvironment is the environment of TruACP: base, then the variables of
// the app, then managed, which replaces any earlier value.
func truacpEnvironment(base []string, appEnv map[string]string, managed []string) []string {
	env := appServiceRuntimeEnv(base)
	for key, value := range appEnv {
		// Legacy service bindings (MONGODB_URI, upstream trustant/trustant#230)
		// are never passed to the agent, even when a stale .env still carries
		// them.
		if isServiceRuntimeEnvKey(key) {
			continue
		}
		env = append(env, key+"="+value)
	}
	// TruACP also supports standalone use, where its local endpoint form and Pi
	// update notice are appropriate. Append these managed-runtime controls last
	// so neither the inherited environment nor an application .env can override
	// Trustant's ownership of configuration and dependency updates.
	return appendEnvironmentOverrides(env, managed...)
}

// managedTruACPEnv is what Trustant itself decides for TruACP.
func managedTruACPEnv(runtimeManifestPath, extensionPath string, notebookEnv []string, bootstrap bool) []string {
	managedEnv := []string{
		"TRUSTANT_MANAGED_RUNTIME=1",
		"TRUSTANT_RUNTIME_CONFIG=" + runtimeManifestPath,
		"TRUSTANT_PI_EXTENSION_PATH=" + extensionPath,
		// Lets the assistant's redeploy tool authenticate to this server
		// without a browser session (see internal_token.go).
		"TRUSTANT_INTERNAL_TOKEN=" + internalToken(),
		"PI_SKIP_VERSION_CHECK=1",
		// Claude Code is not shipped in the image; TruACP installs it on demand
		// once the user accepts Anthropic's terms. Put that install on the
		// persistent workspace volume so it survives a pod restart.
		"TRUACP_CLAUDE_PREFIX=" + settings.StateDir("agents", "claude"),
	}
	managedEnv = append(managedEnv, notebookEnv...)
	// One-shot bootstrap (spec/4-launch.md): an app created with a notebook to
	// run on first launch (the Lovable conversion) asks TruACP to auto-run
	// template.md. The handler clears it once the launch has succeeded.
	if bootstrap {
		managedEnv = append(managedEnv, "TRUSTANT_BOOTSTRAP_NOTEBOOK=1")
	}
	return managedEnv
}

// startTruACP starts TruACP as the leader of a new process group and checks that
// it stays up.
func (rt *launchedRuntime) startTruACP(leftPort int) error {
	app, workbenchPath := rt.app, rt.workbenchPath
	// Start truacp. It serves its React UI on :4096 and owns the ACP session,
	// spawning pi-acp (and therefore Pi) in the selected workbench directory.
	// Trustant does not bootstrap or rewrite an agent session URL.
	ensureCodexReadsInstructions()
	log.Printf("Starting truacp for %s on port %d...", app, leftPort)
	truacpCmd := exec.Command("truacp", "--port", strconv.Itoa(leftPort), "--dir", workbenchPath)
	truacpCmd.Dir = workbenchPath
	truacpCmd.Stdout = os.Stdout
	truacpCmd.Stderr = os.Stderr
	// Not parsed back from .env: that would trim blanks around a value.
	appEnv, _, err := appEnvValues(app)
	if err != nil {
		log.Printf("Reading the variables of %s failed: %s", app, err)
		return launchFailuref("failed to read the app variables: %s", err)
	}
	rt.bootstrap = appBootstrapNotebook(app) != ""
	truacpCmd.Env = truacpEnvironment(os.Environ(), appEnv, managedTruACPEnv(rt.manifestPath, rt.extensionPath, rt.notebookEnv, rt.bootstrap))
	// Keep truacp, pi-acp, Pi and ops ide devel in one process group.
	truacpCmd.SysProcAttr = proc.GroupAttr()

	// Log exactly what we are about to run so failures are visible in the air console.
	if bin, lookErr := exec.LookPath("truacp"); lookErr != nil {
		log.Printf("truacp: WARNING `truacp` not found in PATH: %s", lookErr)
	} else {
		log.Printf("truacp: binary=%s", bin)
	}
	log.Printf("truacp: cmd=`%s`", strings.Join(truacpCmd.Args, " "))
	log.Printf(
		"truacp: dir=%s mcp=%s runtime=%s development=%s appEnvCount=%d",
		workbenchPath,
		filepath.Join(workbenchPath, ".mcp.json"),
		rt.manifestPath,
		rt.browserURL,
		len(appEnv),
	)

	if err := truacpCmd.Start(); err != nil {
		log.Printf("truacp: FAILED to start: %s", err)
		return launchFailuref("Failed to start truacp: %s", err)
	}

	log.Printf("truacp: started pid=%d in directory: %s", truacpCmd.Process.Pid, workbenchPath)

	// Get the process group ID
	pgid, err := proc.Getpgid(truacpCmd.Process.Pid)
	if err != nil {
		truacpCmd.Process.Kill()
		// Reaped here: nothing else waits for it, and it would stay a zombie.
		_ = truacpCmd.Wait()
		return launchFailuref("Failed to get process group: %s", err)
	}
	rt.pgid = pgid

	truacpExited := make(chan error, 1)
	go func() {
		truacpExited <- truacpCmd.Wait()
	}()
	if errMsg := earlyExit("truacp", truacpExited); errMsg != "" {
		log.Printf("truacp: %s (see truacp stdout/stderr above for the cause)", errMsg)
		// What it started outlives it in its group.
		if err := killPgid(pgid); err != nil {
			log.Printf("Warning: failed to kill process group %d: %s", pgid, err)
		}
		return launchFailure(errMsg)
	}
	log.Printf("truacp: pid=%d still alive after 500ms, serving on port %d", truacpCmd.Process.Pid, leftPort)
	return nil
}

// earlyExit checks that the service name doesn't terminate within 0.5 seconds.
// It returns how it ended, or "" when it is still running.
func earlyExit(name string, exited <-chan error) string {
	select {
	case err := <-exited:
		if err != nil {
			return fmt.Sprintf("%s exited with error: %s", name, err)
		}
		return name + " exited unexpectedly"
	case <-time.After(500 * time.Millisecond):
		return ""
	}
}

// record writes the pgid and the current app name to files.
func (rt *launchedRuntime) record() error {
	if err := writePgid(rt.pgid); err != nil {
		killPgid(rt.pgid)
		return launchFailuref("Failed to write pgid file: %s", err)
	}
	if err := writeCurrentApp(rt.app); err != nil {
		log.Printf("Warning: failed to write current app file: %s", err)
	}
	return nil
}

// startWatcher starts ops ide devel in the process group of TruACP and checks
// that it stays up. The watcher log is closed when the watcher ends.
func (rt *launchedRuntime) startWatcher(rightPort int) error {
	log.Printf("Starting ops ide devel for %s on port %d...", rt.app, rightPort)
	develLog, err := runtimelog.OpenRotating(rt.watcherLogPath)
	if err != nil {
		killPgid(rt.pgid)
		removePgidFile()
		return launchFailuref("Failed to open ops ide devel log: %s", err)
	}
	fmt.Fprintf(develLog, "[trustant] starting managed watcher at %s\n", time.Now().Format(time.RFC3339))
	develCmd := opsDevelCommand(rt.workbenchPath, false)
	develOutput := io.MultiWriter(os.Stdout, develLog)
	develCmd.Stdout = develOutput
	develCmd.Stderr = develOutput
	// Join the same process group as truacp.
	develCmd.SysProcAttr = proc.JoinGroupAttr(rt.pgid)

	if err := develCmd.Start(); err != nil {
		fmt.Fprintf(develLog, "[trustant] watcher failed to start: %s\n", err)
		develLog.Close()
		killPgid(rt.pgid)
		removePgidFile()
		return launchFailuref("Failed to start ops ide devel: %s", err)
	}

	develExited := make(chan error, 1)
	go func() {
		waitErr := develCmd.Wait()
		fmt.Fprintf(develLog, "[trustant] watcher exited at %s: %v\n", time.Now().Format(time.RFC3339), waitErr)
		develLog.Close()
		develExited <- waitErr
	}()
	if errMsg := earlyExit("ops ide devel", develExited); errMsg != "" {
		killPgid(rt.pgid)
		removePgidFile()
		return launchFailure(errMsg)
	}
	return nil
}

// waitReady waits for both ports to be listening, up to timeout each.
func (rt *launchedRuntime) waitReady(leftPort, rightPort int, timeout time.Duration) error {
	log.Printf("Waiting for ports %d and %d to be listening...", leftPort, rightPort)
	if err := waitForPort(leftPort, timeout); err != nil {
		killPgid(rt.pgid)
		removePgidFile()
		return launchFailuref("truacp failed to start listening: %s", err)
	}
	if err := waitForPort(rightPort, timeout); err != nil {
		killPgid(rt.pgid)
		removePgidFile()
		return launchFailuref("ops ide devel failed to start listening: %s", err)
	}
	return nil
}
