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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/runtimelog"
	"github.com/trustant/trustant/internal/timeouts"
)

// groupProcess is one running member of a process group.
type groupProcess struct {
	pid, ppid int
	args      string
}

// groupProcesses lists the running processes of group pgid. Zombies are left
// out: they run nothing and only wait to be reaped.
func groupProcesses(pgid int) ([]groupProcess, error) {
	output, err := exec.Command("ps", "-A", "-o", "pid=", "-o", "ppid=", "-o", "pgid=", "-o", "stat=", "-o", "args=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps failed: %w", err)
	}
	var processes []groupProcess
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[2] != strconv.Itoa(pgid) || strings.HasPrefix(fields[3], "Z") {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr != nil || ppidErr != nil || pid <= 0 {
			continue
		}
		processes = append(processes, groupProcess{pid: pid, ppid: ppid, args: strings.Join(fields[4:], " ")})
	}
	return processes, nil
}

// findDevelPids finds the processes of `ops ide devel` in the process group: the
// command, the bun watcher it runs, the preview server and everything they
// started, such as a deploy in progress. The group leader is TruACP, never one
// of them.
func findDevelPids(pgid int) ([]int, error) {
	processes, err := groupProcesses(pgid)
	if err != nil {
		return nil, err
	}
	devel := make(map[int]bool)
	for _, p := range processes {
		if p.pid != pgid && (strings.Contains(p.args, "ops ide devel") ||
			strings.Contains(p.args, "ide/deploy/index.js") ||
			strings.Contains(p.args, "vite") ||
			strings.Contains(p.args, "5173")) {
			devel[p.pid] = true
		}
	}
	for grown := true; grown; {
		grown = false
		for _, p := range processes {
			if p.pid != pgid && !devel[p.pid] && devel[p.ppid] {
				devel[p.pid] = true
				grown = true
			}
		}
	}
	var pids []int
	for _, p := range processes {
		if devel[p.pid] {
			pids = append(pids, p.pid)
		}
	}
	return pids, nil
}

// stopDevelWatcher stops the `ops ide devel` processes of the group and leaves
// TruACP running. It reports whether there were any, and fails when one of them
// outlives SIGKILL.
func stopDevelWatcher(pgid int) (bool, error) {
	stopped := false
	// A watcher can start a child between the listing and the signal, so look
	// again until nothing is left.
	for attempt := 0; attempt < 3; attempt++ {
		pids, err := findDevelPids(pgid)
		if err != nil {
			return stopped, err
		}
		if len(pids) == 0 {
			return stopped, nil
		}
		stopped = true
		signalDevelPids(pids, pgid, syscall.SIGTERM)
		if !waitDevelPids(pids, pgid, 5*time.Second) {
			signalDevelPids(pids, pgid, syscall.SIGKILL)
			if !waitDevelPids(pids, pgid, 2*time.Second) {
				return stopped, errors.New("ops ide devel did not stop")
			}
		}
	}
	if pids, err := findDevelPids(pgid); err != nil || len(pids) > 0 {
		return stopped, errors.New("ops ide devel keeps starting new processes")
	}
	return stopped, nil
}

func signalDevelPids(pids []int, pgid int, sig syscall.Signal) {
	for _, pid := range pids {
		if processInGroup(pid, pgid) {
			_ = proc.Kill(pid, sig)
		}
	}
}

// waitDevelPids reports whether every pid left the group within timeout.
func waitDevelPids(pids []int, pgid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		processes, err := groupProcesses(pgid)
		alive := err != nil
		for _, p := range processes {
			alive = alive || slices.Contains(pids, p.pid)
		}
		if !alive {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// restartDevelWatcher starts `ops ide devel` again in the process group of a
// running TruACP. Without fast it first deploys every action. It fails when the
// command cannot start or exits within half a second.
func restartDevelWatcher(app, workbenchPath string, pgid int, fast bool) error {
	watcherLogPath, err := runtimelog.OpsDevelPath(app)
	if err != nil {
		return fmt.Errorf("failed to resolve ops ide devel log: %w", err)
	}
	develLog, err := runtimelog.OpenRotating(watcherLogPath)
	if err != nil {
		return fmt.Errorf("failed to open ops ide devel log: %w", err)
	}
	develCmd := opsDevelCommand(workbenchPath, fast)
	fmt.Fprintf(develLog, "[trustant] restarting managed watcher (%s) at %s\n", strings.Join(develCmd.Args, " "), time.Now().Format(time.RFC3339))
	develOutput := io.MultiWriter(os.Stdout, develLog)
	develCmd.Stdout = develOutput
	develCmd.Stderr = develOutput
	develCmd.SysProcAttr = proc.JoinGroupAttr(pgid)

	if err := develCmd.Start(); err != nil {
		fmt.Fprintf(develLog, "[trustant] watcher failed to restart: %s\n", err)
		develLog.Close()
		return fmt.Errorf("failed to start ops ide devel: %w", err)
	}

	develExited := make(chan error, 1)
	go func() {
		waitErr := develCmd.Wait()
		fmt.Fprintf(develLog, "[trustant] watcher exited at %s: %v\n", time.Now().Format(time.RFC3339), waitErr)
		develLog.Close()
		develExited <- waitErr
	}()

	select {
	case err := <-develExited:
		if err != nil {
			return fmt.Errorf("ops ide devel exited with error: %w", err)
		}
		return errors.New("ops ide devel exited unexpectedly")
	case <-time.After(500 * time.Millisecond):
		return nil
	}
}

// develChangeMargin covers edits the watcher had not finished deploying when it
// was stopped: building a Python or Node action can take this long.
const develChangeMargin = time.Minute

// pausedWatcher is the `ops ide devel` of the app open in Edit while another
// operation uses `ops`. resume must always be called, because the development
// login has to be restored even when nothing was running.
type pausedWatcher struct {
	operation, app, workbenchPath string
	pgid                          int
	running, stopped              bool
	// sources are the action sources found when the operation started.
	sources actionSources
	// neverDeploy restarts the watcher without a full deploy, whatever changed.
	neverDeploy bool
	// alwaysDeploy restarts the watcher with a full deploy, whatever changed.
	alwaysDeploy bool
	// waitReady makes resume wait until the preview answers.
	waitReady bool
}

// editWatcher describes the watcher of the app open in Edit, if one is running.
func editWatcher(operation string) (*pausedWatcher, error) {
	watcher := &pausedWatcher{operation: operation}
	current, currentErr := readCurrentApp()
	pgid, pgidErr := readPgid()
	if currentErr != nil || pgidErr != nil || !apprepo.NamePattern.MatchString(current) {
		return watcher, nil
	}
	workbenchPath, err := canonicalWorkbenchPath(current)
	if err != nil {
		return nil, err
	}
	pids, err := findDevelPids(pgid)
	if err != nil {
		return nil, err
	}
	watcher.app, watcher.workbenchPath, watcher.pgid, watcher.running = current, workbenchPath, pgid, len(pids) > 0
	if watcher.running {
		watcher.sources = readActionSources(workbenchPath)
	}
	return watcher, nil
}

// pauseDevelWatcher stops the watcher and preview of the app open in Edit. The
// watcher deploys every saved file with the one global `ops` session, so it must
// not run while that session belongs to production or to another app.
// Callers must hold the runtime lifecycle lock until resume returns.
func pauseDevelWatcher(operation string) (*pausedWatcher, error) {
	started := time.Now()
	watcher, err := editWatcher(operation)
	if err != nil || !watcher.running {
		return watcher, err
	}
	if _, err := stopDevelWatcher(watcher.pgid); err != nil {
		return nil, fmt.Errorf("could not stop the preview of %s: %w. Open the app, run Utils > Redeploy and retry", watcher.app, err)
	}
	watcher.stopped = true
	if watcher.sources.modifiedAfter(started.Add(-develChangeMargin)) {
		watcher.alwaysDeploy = true
	}
	log.Printf("%s: stopped the watcher of %s", operation, watcher.app)
	return watcher, nil
}

// pauseForDeploy prepares the watcher of the app open in Edit for `ops ide
// clean`, `deploy` or `undeploy` of app, which terminate whatever watcher runs.
// For the app in Edit itself the session does not change, so the preview stays
// up and is restarted only at the end.
// Callers must hold the runtime lifecycle lock until resume returns.
func pauseForDeploy(operation, app string) (*pausedWatcher, error) {
	if current, err := readCurrentApp(); err == nil && current == app {
		return editWatcher(operation)
	}
	return pauseDevelWatcher(operation)
}

// resume logs the app in Edit back in to development and starts its watcher
// again. It returns a message for the user when either fails. A nil watcher has
// nothing to resume.
func (p *pausedWatcher) resume() string {
	if p == nil {
		return ""
	}
	loginErr := restoreCurrentDevelopmentLogin()
	if !p.running {
		if loginErr != nil {
			return "The app open in Edit is not logged in to development: " + loginErr.Error()
		}
		return ""
	}
	// Never start a watcher on a session that is not the development one.
	err := loginErr
	if err == nil {
		err = p.restart()
	}
	if err != nil {
		log.Printf("%s: the watcher of %s was not restarted: %s", p.operation, p.app, err)
		return fmt.Sprintf("The preview of %s did not restart: %s. Open the app and run Utils > Redeploy.", p.app, err)
	}
	return ""
}

// resumeAfterFailedLogin is resume for an operation that could not log in as app.
// Nothing was stopped for the app in Edit itself, and its login just failed.
func (p *pausedWatcher) resumeAfterFailedLogin(app string) string {
	if p == nil || p.app == app {
		return ""
	}
	return p.resume()
}

func (p *pausedWatcher) restart() error {
	if !managedRuntimeOwnsGroup(p.app, p.workbenchPath, p.pgid) {
		return errors.New("the assistant is no longer running")
	}
	if !p.stopped {
		if _, err := stopDevelWatcher(p.pgid); err != nil {
			return err
		}
	}
	if err := waitForPortFree(develPreviewPort, timeouts.Scaled(30*time.Second)); err != nil {
		return err
	}
	// --fast skips the initial deploy, which would lose what was saved while
	// nothing was watching.
	fast := !p.alwaysDeploy && (p.neverDeploy || !p.sources.changed(readActionSources(p.workbenchPath)))
	if err := restartDevelWatcher(p.app, p.workbenchPath, p.pgid, fast); err != nil {
		return err
	}
	if p.waitReady {
		if err := waitForPort(develPreviewPort, timeouts.Scaled(120*time.Second)); err != nil {
			return err
		}
	}
	log.Printf("%s: restarted the watcher of %s (fast=%t)", p.operation, p.app, fast)
	return nil
}

// redeployWithNewVariables restarts the watcher of app with a full deploy when
// app is open in Edit and its watcher runs. Call it after the variables of app
// were saved and its .env files rewritten.
//
// WHY: the watcher gets the variables of the app in its environment when it
// starts (opsIDECommand) and the tasks then skip .env, so a saved value reached
// the actions only at the next Redeploy, while Vite already showed it. The full
// deploy gives every deployed action the new value at once, not only the next
// file saved. Another app, or one whose watcher is not running, picks the values
// up at its next start.
//
// It returns a message for the user when the restart fails. Callers must not
// hold the runtime lifecycle lock.
func redeployWithNewVariables(app string) string {
	if current, err := readCurrentApp(); err != nil || current != app {
		return ""
	}
	operation := "variables " + app
	unlock := lockRuntimeLifecycle(operation)
	defer unlock()
	watcher, err := editWatcher(operation)
	if err != nil {
		log.Printf("%s: cannot inspect the watcher: %s", operation, err)
		return fmt.Sprintf("Saved, but the preview of %s was not redeployed: %s. Run Utils > Redeploy.", app, err)
	}
	// The app in Edit may have changed while the lock was awaited.
	if watcher.app != app || !watcher.running {
		return ""
	}
	watcher.alwaysDeploy = true
	if warning := watcher.resume(); warning != "" {
		return "Saved, but the actions still have the previous values. " + warning
	}
	return ""
}

// withWarning appends the outcome of resume to a message for the user.
func withWarning(message, warning string) string {
	if warning == "" {
		return message
	}
	return message + "\n\n" + warning
}

// actionSources are the modification time and size of every action source of an
// app. unreadable marks a tree that could not be read.
type actionSources struct {
	files      map[string]sourceStamp
	unreadable bool
}

type sourceStamp struct {
	modified time.Time
	size     int64
}

// changed reports whether now has a source that s lacks or has in another
// version. A tree that cannot be read counts as changed; a removed file does
// not, because a deploy would not remove its action.
//
// WHY not a comparison with the time the operation started: the clock can step
// back, seen under WSL by several seconds, and a file saved after the step then
// looks older than the operation and is not deployed.
func (s actionSources) changed(now actionSources) bool {
	if s.unreadable || now.unreadable {
		return true
	}
	for path, stamp := range now.files {
		before, known := s.files[path]
		if !known || before.size != stamp.size || !before.modified.Equal(stamp.modified) {
			return true
		}
	}
	return false
}

// modifiedAfter reports whether a source was modified after since.
func (s actionSources) modifiedAfter(since time.Time) bool {
	for _, stamp := range s.files {
		if stamp.modified.After(since) {
			return true
		}
	}
	return s.unreadable
}

// readActionSources reads the action sources of an app. It skips what the
// watcher skips, archives, temporary files and dependencies, and the lock files
// a deploy may rewrite.
func readActionSources(workbenchPath string) actionSources {
	sources := actionSources{files: map[string]sourceStamp{}}
	err := filepath.WalkDir(filepath.Join(workbenchPath, "packages"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "virtualenv", "node_modules", "__pycache__":
				return filepath.SkipDir
			}
			return nil
		}
		switch entry.Name() {
		case "bun.lock", "bun.lockb", "package-lock.json":
			return nil
		}
		if strings.HasSuffix(path, ".zip") || watcherTempFile.MatchString(path) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		sources.files[path] = sourceStamp{modified: info.ModTime(), size: info.Size()}
		return nil
	})
	sources.unreadable = err != nil && !os.IsNotExist(err)
	return sources
}

var watcherTempFile = regexp.MustCompile(`\.tmp\d*$`)

// opsDevelCommand builds the managed `ops ide devel` watcher command.
func opsDevelCommand(workbenchPath string, fast bool) *exec.Cmd {
	if fast {
		return opsIDECommand(workbenchPath, "devel", "--fast")
	}
	return opsIDECommand(workbenchPath, "devel")
}

// waitForHTTP waits for an HTTP server to respond to HEAD requests
func waitForHTTP(port int, timeout time.Duration) error {
	client := &http.Client{Timeout: 1 * time.Second}
	url := fmt.Sprintf("http://%s:%d/", localLoopbackHost, port)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := client.Head(url)
		if err == nil {
			resp.Body.Close()
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("http://%s:%d not responding after %v", localLoopbackHost, port, timeout)
}

// waitForPortFree waits for a port to stop accepting connections
func waitForPortFree(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isPortListening(port) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("port %d still listening after %v", port, timeout)
}

// managedRuntimeOwnsGroup checks the app marker against the live TruACP leader.
// The group ID alone can be stale or refer to another workbench.
func managedRuntimeOwnsGroup(app, workbenchPath string, pgid int) bool {
	current, err := readCurrentApp()
	if err != nil || current != app || pgid <= 0 {
		return false
	}
	if group, err := proc.Getpgid(pgid); err != nil || group != pgid {
		return false
	}
	procDir := filepath.Join("/proc", strconv.Itoa(pgid))
	cwd, err := os.Readlink(filepath.Join(procDir, "cwd"))
	if err != nil || cwd != workbenchPath {
		return false
	}
	command, err := os.ReadFile(filepath.Join(procDir, "cmdline"))
	if err != nil {
		return false
	}
	args := bytes.SplitN(command, []byte{0}, 3)
	// The installed TruACP launcher execs Node with truacp.cjs as its script.
	return len(args) >= 2 && filepath.Base(string(args[1])) == "truacp.cjs"
}

func processInGroup(pid, pgid int) bool {
	group, err := proc.Getpgid(pid)
	return err == nil && group == pgid
}
