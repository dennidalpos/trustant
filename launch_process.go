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
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/settings"
)

// getPgidFile returns the path to the pgid file inside settings.WorkbenchDir
func getPgidFile() string {
	return filepath.Join(settings.WorkbenchDir, "pgid")
}

// getCurrentFile returns the path to the current app name file inside settings.WorkbenchDir
func getCurrentFile() string {
	return filepath.Join(settings.WorkbenchDir, "current")
}

// writeCurrentApp writes the current app name to the current file and workspace config
func writeCurrentApp(name string) error {
	if err := os.WriteFile(getCurrentFile(), []byte(name), 0644); err != nil {
		return err
	}
	return updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		wsCfg.Current = name
		return nil
	})
}

// readCurrentApp reads the current app name from the current file
func readCurrentApp() (string, error) {
	data, err := os.ReadFile(getCurrentFile())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func processGroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := proc.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// managedRuntimeHealthyForApp identifies only a Trustant-owned runtime: the
// durable current/pgid markers must agree with the requested app, the process
// group must still exist, and both shared listeners must answer. Port checks
// alone are deliberately insufficient because an unrelated listener must be
// reclaimed instead of being reused as a successful launch.
func managedRuntimeHealthyForApp(app string, leftPort, rightPort int) bool {
	current, err := readCurrentApp()
	if err != nil || current != app {
		return false
	}
	pgid, err := readPgid()
	if err != nil || !processGroupAlive(pgid) {
		return false
	}
	return isPortListening(leftPort) && isPortListening(rightPort)
}

// canonicalWorkbenchPath returns the path TruACP uses to store project and
// session state. In the pod /home/trustant/workbench may be a symlink into the
// persistent workspace volume, so resolve the parent even before the app
// checkout exists.
func canonicalWorkbenchPath(app string) (string, error) {
	workbenchPath, err := filepath.Abs(filepath.Join(settings.WorkbenchDir, app))
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(workbenchPath); err == nil {
		return resolved, nil
	}
	parent := filepath.Dir(workbenchPath)
	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolvedParent, filepath.Base(workbenchPath)), nil
	}
	return workbenchPath, nil
}

// removeCurrentFile removes the current app name file and clears it from workspace config
func removeCurrentFile() {
	os.Remove(getCurrentFile())
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		wsCfg.Current = ""
		return nil
	}); err != nil {
		log.Printf("Warning: failed to clear current app: %s", err)
	}
}

// isPortFree checks if a port is available for use
func isPortFree(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// reclaimPort forcefully frees a TCP port by killing whatever is listening on
// it. This is the fallback for orphaned launches: when a prior truacp/devel
// process still holds 4096/5173 but its pgid file is gone (so
// terminateLeftoverProcesses found nothing to kill), the port-free check would
// otherwise wedge the launcher. Best-effort; returns true if the port ended up
// free. Uses `lsof` to find the listeners by port, independent of any pgid file.
func reclaimPort(port int) bool {
	out, err := exec.Command("lsof", "-nP", "-tiTCP:"+strconv.Itoa(port), "-sTCP:LISTEN").Output()
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			pid, convErr := strconv.Atoi(strings.TrimSpace(line))
			if convErr != nil || pid <= 0 {
				continue
			}
			log.Printf("reclaimPort: killing orphaned pid %d holding port %d", pid, port)
			proc.Kill(pid, syscall.SIGKILL)
		}
	}
	// Give the OS a moment to release the socket, then confirm.
	for i := 0; i < 8; i++ {
		if isPortFree(port) {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return isPortFree(port)
}

// isPortListening checks if a port is accepting connections
func isPortListening(port int) bool {
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", localLoopbackHost, port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// waitForPort waits for a port to start accepting connections
func waitForPort(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if isPortListening(port) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("port %d not listening after %v", port, timeout)
}

// bootMarker identifies the PID space a process group ID belongs to: the kernel
// boot and the start time of PID 1, because a WSL distro or a container can
// restart its processes while the kernel keeps running. It is empty where /proc
// is missing, which disables the check.
var bootMarker = func() string {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	marker := strings.TrimSpace(string(boot))
	if stat, err := os.ReadFile("/proc/1/stat"); err == nil {
		// Field 22 (starttime), counted after the parenthesised command name.
		if fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:])); len(fields) > 19 {
			marker += ":" + fields[19]
		}
	}
	return marker
}

// readPgid reads the process group ID from the pgid file. Where the workbench
// survives a restart, so does the file, while its number may now belong to an
// unrelated process: a file written before the restart is removed and reported
// as missing. Files without a marker, from older versions, are trusted.
func readPgid() (int, error) {
	data, err := os.ReadFile(getPgidFile())
	if err != nil {
		return 0, err
	}
	group, written, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if now := bootMarker(); written != "" && now != "" && written != now {
		log.Printf("Ignoring process group %s: it was recorded before the last restart", group)
		removePgidFile()
		return 0, os.ErrNotExist
	}
	pgid, err := strconv.Atoi(group)
	if err != nil {
		return 0, err
	}
	// kill(-1) signals every process the server may signal and kill(0) its
	// own group: a damaged file must never reach either.
	if pgid <= 1 {
		log.Printf("Ignoring process group %d: not a valid group to signal", pgid)
		removePgidFile()
		return 0, os.ErrNotExist
	}
	return pgid, nil
}

// writePgid writes the process group ID and the current boot marker.
func writePgid(pgid int) error {
	return os.WriteFile(getPgidFile(), []byte(strconv.Itoa(pgid)+"\n"+bootMarker()), 0644)
}

// removePgidFile removes the pgid file
func removePgidFile() {
	os.Remove(getPgidFile())
}

// killPgid forcefully terminates a process group by its pgid
func killPgid(pgid int) error {
	// -1 is every process and -0 the server's own group, never a launch.
	if pgid <= 1 {
		return fmt.Errorf("refusing to signal process group %d", pgid)
	}
	// Kill the entire process group (negative pgid)
	err := proc.Kill(-pgid, syscall.SIGKILL)
	if err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

// killOwnedPgid kills group pgid only when it is verifiably the managed runtime
// of the current app (managedRuntimeOwnsGroup), and reports whether it did. A
// recorded number alone is not enough: the runtime may have died and the
// number been reused by an unrelated group, which a SIGKILL would destroy.
func killOwnedPgid(pgid int) bool {
	app, err := readCurrentApp()
	if err != nil || !apprepo.NamePattern.MatchString(app) {
		log.Printf("Not signalling process group %d: no valid current app", pgid)
		return false
	}
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil || !managedRuntimeOwnsGroup(app, workbenchPath, pgid) {
		log.Printf("Not signalling process group %d: it is not the runtime of %s", pgid, app)
		return false
	}
	if err := killPgid(pgid); err != nil {
		log.Printf("Warning: failed to kill process group %d: %s", pgid, err)
	}
	return true
}

// terminateLeftoverProcesses checks for and kills any leftover process group.
// It handles two cases of stale state from a previous launch:
//  1. A pgid file pointing at a still-running process group — kill it by pgid.
//  2. No pgid file, but an orphaned truacp/devel still holding 4096/5173 (the
//     pgid file was removed while the process kept running) — reclaim the ports
//     directly so the upcoming port-free check doesn't wedge the launch.
//
// A `current` file lingering without a pgid file is itself stale, so it is
// cleared too.
func terminateLeftoverProcesses() {
	pgid, err := readPgid()
	if err != nil {
		// No pgid file: nothing to kill by group, but a prior process may still
		// be holding the ports. Reclaim them and clear the stale current marker.
		if isPortListening(truacpPort) || isPortListening(opsdevelPort) {
			log.Printf("No pgid file but ports busy; reclaiming orphaned listeners")
			reclaimPort(truacpPort)
			reclaimPort(opsdevelPort)
		}
		removeCurrentFile()
		return
	}

	log.Printf("Found leftover pgid file with pgid %d, terminating...", pgid)

	if !killOwnedPgid(pgid) {
		// The number may belong to anybody now: leave it alone and free the
		// ports the managed runtime would have held instead.
		reclaimPort(truacpPort)
		reclaimPort(opsdevelPort)
	}

	removePgidFile()
	removeCurrentFile()

	// Wait a bit for ports to be freed
	time.Sleep(500 * time.Millisecond)
}

const (
	// The ingress and proxy contracts name these ports: TruACP on the left pane,
	// Vite on the right one.
	truacpPort        = 4096
	opsdevelPort      = 5173
	localLoopbackHost = "127.0.0.1"
	// WHY: ~/.local/bin contains the generated wrapper itself, so resolving the
	// upstream Milvus CLI through PATH can recurse or follow a stale uv symlink.
	globalMilvusCLIPath = "/usr/local/bin/milvus_cli"
)

// develPreviewPort is where the preview of the app in Edit listens. Tests replace it.
var develPreviewPort = opsdevelPort

var runtimeLifecycleMu sync.Mutex

var workbenchActivityMu sync.RWMutex

// lockRuntimeLifecycle serializes launch, stop, and redeploy operations because
// all applications share TruACP :4096, Vite :5173, and one process-group marker.
// Browser tabs can submit overlapping requests; allowing them to proceed in
// parallel lets a late request mistake the runtime just started by an earlier
// request for an orphan and either kill it or report a false port conflict.
func lockRuntimeLifecycle(operation string) func() {
	log.Printf("Runtime lifecycle: waiting for %s", operation)
	runtimeLifecycleMu.Lock()
	log.Printf("Runtime lifecycle: acquired for %s", operation)
	return func() {
		log.Printf("Runtime lifecycle: released for %s", operation)
		runtimeLifecycleMu.Unlock()
	}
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
