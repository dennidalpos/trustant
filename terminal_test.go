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

// Process groups and PTYs exist only on Unix, where Trustant runs.

//go:build !windows

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/settings"
)

// newTerminalTestServer points settings.WorkbenchDir at a temp dir holding one app and
// returns a live server for /api/terminal/.
func newTerminalTestServer(t *testing.T, appName string) *httptest.Server {
	t.Helper()

	root := t.TempDir()
	if appName != "" {
		if err := os.MkdirAll(filepath.Join(root, appName), 0o755); err != nil {
			t.Fatalf("mkdir workbench: %v", err)
		}
	}

	previous := settings.WorkbenchDir
	settings.WorkbenchDir = root
	t.Cleanup(func() { settings.WorkbenchDir = previous })

	mux := http.NewServeMux()
	mux.HandleFunc("/api/terminal/", handleTerminal)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// requirePTYSpawn skips the test when the environment cannot start a PTY shell
// at all. Setpgid alone being denied is not a reason to skip — startTerminalShell
// falls back to starting without it — so the probe mirrors that fallback.
func requirePTYSpawn(t *testing.T) {
	t.Helper()

	start := func(setpgid bool) error {
		probe := exec.Command("/bin/sh", "-c", "exit 0")
		if setpgid {
			probe.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		}
		file, err := pty.Start(probe)
		if err != nil {
			return err
		}
		file.Close()
		_ = probe.Wait()
		return nil
	}

	if start(true) == nil {
		return
	}
	if err := start(false); err != nil {
		t.Skipf("environment cannot start a PTY shell: %v", err)
	}
}

// dialTerminal opens the terminal WebSocket for name.
func dialTerminal(t *testing.T, server *httptest.Server, name string) (*websocket.Conn, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/terminal/" + name
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("dial terminal: %v", err)
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "test done") })
	return conn, ctx
}

// readUntil collects PTY output until substring appears or the deadline passes.
func readUntil(ctx context.Context, conn *websocket.Conn, substring string, deadline time.Duration) (string, bool) {
	readCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	var collected strings.Builder
	for {
		_, data, err := conn.Read(readCtx)
		if err != nil {
			return collected.String(), false
		}
		collected.Write(data)
		if strings.Contains(collected.String(), substring) {
			return collected.String(), true
		}
	}
}

func TestTerminalRejectsInvalidName(t *testing.T) {
	server := newTerminalTestServer(t, "goodapp")

	// "bad" fails apprepo.NamePattern (needs 6-20 chars starting with a letter).
	response, err := http.Get(server.URL + "/api/terminal/bad")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid name: got status %d, want %d", response.StatusCode, http.StatusBadRequest)
	}
}

func TestTerminalMissingWorkbenchReturns404(t *testing.T) {
	server := newTerminalTestServer(t, "goodapp")

	response, err := http.Get(server.URL + "/api/terminal/otherapp")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusNotFound {
		t.Errorf("missing workbench: got status %d, want %d", response.StatusCode, http.StatusNotFound)
	}
}

func TestTerminalRejectsCrossOriginUpgrade(t *testing.T) {
	server := newTerminalTestServer(t, "goodapp")

	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/terminal/goodapp", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	request.Header.Set("Origin", "http://evil.example.com")

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin upgrade: got status %d, want %d", response.StatusCode, http.StatusForbidden)
	}
}

// TestTerminalSameOriginAcceptsBothDeploymentShapes covers the two shapes the
// terminal must work in. The check no longer keys off the configured apihost:
// it accepts exactly the hostname the request arrived on (the direct case) and
// a routing label when Host shows the proxy rewrote it (the proxied case, where
// the two can never agree).
func TestTerminalSameOriginAcceptsBothDeploymentShapes(t *testing.T) {
	cases := []struct {
		name    string
		reqHost string
		origin  string
		want    bool
	}{
		// Direct access on an nip.io name: Origin and Host agree. Pinning to
		// miniops.me alone is what broke exactly this case.
		{"direct nip.io", "trustant.192.168.252.47.nip.io:8910",
			"http://trustant.192.168.252.47.nip.io:8910", true},
		// Sibling labels under the same domain are refused on a direct
		// connection: vite.<domain> and <app>.<domain> serve app code, and an
		// app page must not be able to open the user's shell.
		{"direct sibling", "trustant.192.168.252.47.nip.io:8910",
			"http://vite.192.168.252.47.nip.io:8910", false},
		{"direct app sibling", "trustant.example.com",
			"https://myapp1.example.com", false},
		{"direct bare domain", "trustant.192.168.252.47.nip.io:8910",
			"http://192.168.252.47.nip.io", false},
		// Proxied: the proxy canonicalizes Host to <label>.miniops.me while the
		// browser's Origin still carries the hostname the user typed.
		{"proxied canonical host", "trustant.miniops.me",
			"http://trustant.miniops.me", true},
		// The bare domain is no routing label, and the direct rule no longer
		// climbs to it.
		{"proxied bare miniops", "trustant.miniops.me", "http://miniops.me", false},
		{"proxied vite label", "trustant.miniops.me", "http://vite.miniops.me", true},
		// miniops.me is NOT accepted on a direct connection. The old rule
		// accepted it unconditionally, which let a page on *.miniops.me open a
		// shell against a local nip.io server; the proxied branch is now
		// reached only when Host shows the request actually came through the
		// proxy, so that widening is gone.
		{"miniops origin on nip.io host", "trustant.192.168.252.47.nip.io:8910",
			"http://trustant.miniops.me", false},
		// Suffix-match traps: neither may be accepted.
		{"suffix trap", "trustant.miniops.me", "http://miniops.me.evil.com", false},
		{"prefix trap", "trustant.miniops.me", "http://notminiops.me", false},
		{"empty label", "trustant.miniops.me", "http://.miniops.me", false},
		// A foreign domain is rejected even though it shares the ".me" TLD with
		// the accepted host — the climb strips at most one label.
		{"same tld", "trustant.miniops.me", "http://evil.me", false},
		{"unrelated domain", "trustant.miniops.me", "http://evil.example.com", false},
		{"unrelated nip.io", "trustant.192.168.252.47.nip.io:8910",
			"http://trustant.10.0.0.1.nip.io", false},
		{"not a url", "trustant.miniops.me", "not a url", false},

		// --- Proxied nip.io (the reported bug) -------------------------------
		// Port 80 is the cluster LoadBalancer, so nginx rewrote Host to the
		// canonical domain while Origin kept the nip.io name the user typed.
		// The domain can no longer be compared; the routing label is all that
		// is left to check.
		{"proxied nip.io", "trustant.miniops.me",
			"http://trustant.192.168.252.47.nip.io", true},
		{"proxied nip.io sibling label", "trustant.miniops.me",
			"http://vite.192.168.252.47.nip.io", true},
		{"proxied nip.io opencode label", "trustant.miniops.me",
			"http://truacp.192.168.252.47.nip.io", true},
		// A label the router would not accept is rejected even when proxied.
		{"proxied bad label", "trustant.miniops.me",
			"http://evil.192.168.252.47.nip.io", false},
		// A label needs a real domain under it.
		{"proxied bare label", "trustant.miniops.me", "http://trustant", false},
		{"proxied trailing dot", "trustant.miniops.me", "http://trustant.", false},

		// The proxied relaxation must not leak into the direct case: arriving
		// on an nip.io Host, a foreign domain is still rejected however
		// plausible its label.
		{"direct rejects foreign label host", "trustant.192.168.252.47.nip.io:8910",
			"http://trustant.evil.com", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/terminal/", nil)
			request.Host = tc.reqHost
			request.Header.Set("Origin", tc.origin)

			if got := terminalSameOrigin(request); got != tc.want {
				t.Errorf("terminalSameOrigin(Origin=%q, Host=%q) = %v, want %v",
					tc.origin, tc.reqHost, got, tc.want)
			}
		})
	}
}

// TestTerminalSameOriginAllowsMissingOrigin keeps non-browser clients (tests,
// curl) working: a browser always sends Origin on a cross-origin upgrade, which
// is the case the check guards.
func TestTerminalSameOriginAllowsMissingOrigin(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://trustant.miniops.me/api/terminal/", nil)
	if !terminalSameOrigin(request) {
		t.Error("an upgrade with no Origin header must be accepted")
	}
}

// TestTerminalAcceptsProxyRewrittenHost is the regression for the reported bug:
// the Bestia proxy forwards a rewritten Host, so an upgrade whose Origin is the
// hostname the user typed must still be accepted.
func TestTerminalAcceptsProxyRewrittenHost(t *testing.T) {
	// What the proxy forwards: Host canonicalized to the bare apihost, while
	// the browser's Origin still carries the subdomain it was loaded from.
	request := httptest.NewRequest(http.MethodGet, "http://miniops.me/api/terminal/", nil)
	request.Host = "miniops.me"
	request.Header.Set("Origin", "http://trustant.miniops.me")

	if !terminalSameOrigin(request) {
		t.Error("a proxy-rewritten Host must not cause the upgrade to be rejected")
	}
}

// TestTerminalShellHasTTY asserts the regression that motivated moving the
// terminal to a PTY: with pipes, [ -t 0 ] is false and interactive programs
// refuse to run.
func TestTerminalShellHasTTY(t *testing.T) {
	requirePTYSpawn(t)

	server := newTerminalTestServer(t, "goodapp")
	conn, ctx := dialTerminal(t, server, "goodapp")

	if err := conn.Write(ctx, websocket.MessageBinary, []byte("[ -t 0 ] && echo TTY_YES || echo TTY_NO\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	output, found := readUntil(ctx, conn, "TTY_YES", 15*time.Second)
	if !found {
		if strings.Contains(output, "TTY_NO") {
			t.Fatalf("shell has no TTY — stdin is not a terminal; output: %q", output)
		}
		t.Fatalf("did not observe TTY probe result; output: %q", output)
	}
}

// TestTerminalResizeReachesPTY asserts the resize control frame reaches
// pty.Setsize, observed through the shell's own view of the window.
func TestTerminalResizeReachesPTY(t *testing.T) {
	requirePTYSpawn(t)

	server := newTerminalTestServer(t, "goodapp")
	conn, ctx := dialTerminal(t, server, "goodapp")

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":123,"rows":45}`)); err != nil {
		t.Fatalf("write resize: %v", err)
	}
	// Let the resize land before asking the shell what size it sees.
	time.Sleep(300 * time.Millisecond)

	if err := conn.Write(ctx, websocket.MessageBinary, []byte("stty size\n")); err != nil {
		t.Fatalf("write stty: %v", err)
	}

	output, found := readUntil(ctx, conn, "45 123", 15*time.Second)
	if !found {
		t.Fatalf("resize did not reach the PTY; wanted \"45 123\" in output: %q", output)
	}
}

// TestTerminalShellLeadsItsOwnProcessGroup pins the property that makes the
// Setpgid fallback safe: pty.Start calls setsid(), so the shell leads its own
// process group even when Setpgid was denied. If this ever stopped holding,
// terminateTerminalSession's pgid == pid guard would be the only thing standing
// between a teardown and signalling the server's own process group.
func TestTerminalShellLeadsItsOwnProcessGroup(t *testing.T) {
	requirePTYSpawn(t)

	cmd, ptmx, err := startTerminalShell(t.TempDir())
	if err != nil {
		t.Fatalf("start shell: %v", err)
	}
	defer func() {
		ptmx.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	pid := cmd.Process.Pid
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatalf("getpgid: %v", err)
	}
	if pgid != pid {
		t.Errorf("shell pgid %d != pid %d — it does not lead its own group, so teardown would signal a group it does not own", pgid, pid)
	}
	if serverPgid, err := syscall.Getpgid(os.Getpid()); err == nil && pgid == serverPgid {
		t.Errorf("shell shares the server's process group %d — teardown would signal the server", serverPgid)
	}
}

// TestTerminalClosingSocketReapsProcessGroup asserts no orphan shell outlives
// the socket.
func TestTerminalClosingSocketReapsProcessGroup(t *testing.T) {
	requirePTYSpawn(t)

	server := newTerminalTestServer(t, "goodapp")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/terminal/goodapp"
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	// Ask the shell for its own PID so we can watch for an orphan. The PTY
	// echoes the typed command back, so the marker is split across the echo to
	// keep it from matching the echoed line instead of the shell's output.
	if err := conn.Write(ctx, websocket.MessageBinary, []byte(`echo "PID""=$$"`+"\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	output, found := readUntil(ctx, conn, "PID=", 15*time.Second)
	if !found {
		t.Fatalf("never saw shell PID; output: %q", output)
	}

	pid := parseReportedPID(t, output)

	conn.Close(websocket.StatusNormalClosure, "closing")

	// The teardown path SIGTERMs then SIGKILLs; allow for the grace period.
	deadline := time.Now().Add(terminalShutdownGrace + 7*time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return // reaped
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("shell pid %d survived socket close — orphan process group", pid)
}

// expectTerminalReleased fails when the session does not give back the activity
// lock, which refuses every app switch while it is held.
func expectTerminalReleased(t *testing.T) {
	t.Helper()
	if !lockWorkbenchActivity(workbenchSwitchWait) {
		t.Fatal("the terminal still holds the workbench activity lock")
	}
	workbenchActivityMu.Unlock()
}

// expectClosedNormally reads until the server closes the socket, which is when
// the page writes "[session ended]".
func expectClosedNormally(t *testing.T, ctx context.Context, conn *websocket.Conn) {
	t.Helper()
	var err error
	for err == nil {
		_, _, err = conn.Read(ctx)
	}
	if status := websocket.CloseStatus(err); status != websocket.StatusNormalClosure {
		t.Fatalf("the socket ended with %v (%v), want a normal closure", status, err)
	}
}

// readReportedPID waits for "PID=<digits>." in the output. The full stop tells a
// complete number from one cut at the end of a message.
func readReportedPID(t *testing.T, ctx context.Context, conn *websocket.Conn) int {
	t.Helper()
	output, found := readUntil(ctx, conn, "PID=", 15*time.Second)
	if found && !strings.Contains(output[strings.LastIndex(output, "PID="):], ".") {
		rest, complete := readUntil(ctx, conn, ".", 5*time.Second)
		output, found = output+rest, complete
	}
	if !found {
		t.Fatalf("never saw the PID; output: %q", output)
	}
	return parseReportedPID(t, output)
}

// startJob runs a shell line that ends in "&" and returns the PID of the job.
func startJob(t *testing.T, ctx context.Context, conn *websocket.Conn, line string) int {
	t.Helper()
	if err := conn.Write(ctx, websocket.MessageBinary, []byte(line+` echo "PID""=$!."`+"\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	pid := readReportedPID(t, ctx, conn)
	t.Cleanup(func() { // a failing test must not leave it behind
		if processRuns(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid
}

func processRuns(pid int) bool {
	state, _, ok := proc.ProcessSession(pid)
	return ok && state != "Z"
}

func requireProc(t *testing.T) {
	t.Helper()
	if _, _, ok := proc.ProcessSession(os.Getpid()); !ok {
		t.Skip("needs /proc")
	}
}

// A job has its own process group and holds the PTY open, so it used to survive
// the socket and to keep the session, with its activity lock, waiting for ever.
func TestTerminalClosingSocketStopsBackgroundJobs(t *testing.T) {
	requirePTYSpawn(t)
	requireProc(t)

	for name, line := range map[string]string{
		"plain job":         "sleep 300 &",
		"hangup is ignored": `(trap "" HUP TERM; while :; do sleep 1; done) &`,
	} {
		t.Run(name, func(t *testing.T) {
			conn, ctx := dialTerminal(t, newTerminalTestServer(t, "goodapp"), "goodapp")
			pid := startJob(t, ctx, conn, line)
			conn.Close(websocket.StatusNormalClosure, "closing")
			expectTerminalReleased(t)
			if processRuns(pid) {
				t.Errorf("background job %d survived the socket", pid)
			}
		})
	}
}

func TestTerminalExitWithBackgroundJobEndsSession(t *testing.T) {
	requirePTYSpawn(t)
	requireProc(t)

	conn, ctx := dialTerminal(t, newTerminalTestServer(t, "goodapp"), "goodapp")
	pid := startJob(t, ctx, conn, "sleep 300 &")
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("exit\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	expectClosedNormally(t, ctx, conn)
	expectTerminalReleased(t)
	if processRuns(pid) {
		t.Errorf("background job %d survived exit", pid)
	}
}

// A process detached into its own session is left alone, and the PTY it still
// holds must not keep the terminal session open.
func TestTerminalLeavesDetachedProcessAlone(t *testing.T) {
	requirePTYSpawn(t)
	requireProc(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not available")
	}

	conn, ctx := dialTerminal(t, newTerminalTestServer(t, "goodapp"), "goodapp")
	// setsid forks when it leads a group, so the process reports its own PID.
	if err := conn.Write(ctx, websocket.MessageBinary, []byte(`setsid sh -c 'echo "PID""=$$."; exec sleep 300' &`+"\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	pid := readReportedPID(t, ctx, conn)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	// exit, not a close from here: the output side then waits on the PTY.
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("exit\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	expectClosedNormally(t, ctx, conn)
	expectTerminalReleased(t)
	if !processRuns(pid) {
		t.Error("a process in another session was stopped")
	}
}

// A number that belongs to another process once the shell is reaped must not be
// signalled.
func TestTerminateTerminalSessionSparesReusedPID(t *testing.T) {
	requireProc(t)
	other := exec.Command("sleep", "300")
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})
	reaped := make(chan struct{})
	close(reaped)
	terminateTerminalSession(other.Process.Pid, reaped)
	if !processRuns(other.Process.Pid) {
		t.Fatal("a process that reused the PID of the shell was stopped")
	}
}

func TestTerminalAcceptsLargePaste(t *testing.T) {
	requirePTYSpawn(t)

	server := newTerminalTestServer(t, "goodapp")
	conn, ctx := dialTerminal(t, server, "goodapp")
	conn.SetReadLimit(-1)
	target := filepath.Join(settings.WorkbenchDir, "goodapp", "paste.txt")
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("stty -echo; echo \"READY\"\"!\"; cat > paste.txt\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if output, found := readUntil(ctx, conn, "READY!", 15*time.Second); !found {
		t.Fatalf("shell not ready; output: %q", output)
	}
	// Over one message of the old limit, and more than the PTY buffers.
	paste := strings.Repeat(strings.Repeat("x", 99)+"\n", 4000)
	if err := conn.Write(ctx, websocket.MessageBinary, []byte(paste)); err != nil {
		t.Fatalf("paste: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("\x04")); err != nil {
		t.Fatalf("end of file: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("echo \"DO\"\"NE\"\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if output, found := readUntil(ctx, conn, "DONE", 15*time.Second); !found {
		t.Fatalf("shell did not survive the paste; output: %q", output)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != paste {
		t.Fatalf("pasted %d bytes, stored %d (%v)", len(paste), len(got), err)
	}
}

func TestTerminalDiscardsOversizedMessage(t *testing.T) {
	requirePTYSpawn(t)

	conn, ctx := dialTerminal(t, newTerminalTestServer(t, "goodapp"), "goodapp")
	if err := conn.Write(ctx, websocket.MessageBinary, []byte(strings.Repeat("x", terminalReadLimit+1))); err != nil {
		t.Fatalf("write: %v", err)
	}
	if output, found := readUntil(ctx, conn, "was discarded", 15*time.Second); !found {
		t.Fatalf("no notice; output: %q", output)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("echo \"STILL\"\"HERE\"\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if output, found := readUntil(ctx, conn, "STILLHERE", 15*time.Second); !found {
		t.Fatalf("the shell did not survive; output: %q", output)
	}
}

// Input nobody reads fills the PTY; closing the socket must still end the
// session, and the excess is reported instead of queued without bound.
func TestTerminalUnreadInputDoesNotBlockTeardown(t *testing.T) {
	requirePTYSpawn(t)

	conn, ctx := dialTerminal(t, newTerminalTestServer(t, "goodapp"), "goodapp")
	conn.SetReadLimit(-1)
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("stty -echo; echo \"READY\"\"!\"; sleep 300\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if output, found := readUntil(ctx, conn, "READY!", 15*time.Second); !found {
		t.Fatalf("shell not ready; output: %q", output)
	}
	chunk := []byte(strings.Repeat(strings.Repeat("x", 99)+"\n", 10000))
	for i := 0; i < 6; i++ {
		if err := conn.Write(ctx, websocket.MessageBinary, chunk); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if output, found := readUntil(ctx, conn, "input discarded", 15*time.Second); !found {
		t.Fatalf("no notice; output: %q", output)
	}
	conn.Close(websocket.StatusNormalClosure, "closing")
	expectTerminalReleased(t)
}

// An idle client that answers pings keeps its shell; one that stops answering
// loses it.
func TestTerminalKeepaliveEndsSessionOfDeadClient(t *testing.T) {
	requirePTYSpawn(t)

	// A session reads both values when it starts. WHY two timeouts: under
	// -race with the whole suite running, a pong of a client that does answer
	// can take longer than half a second, which closed the live session. The
	// live phase therefore allows 2 s per pong and watches for 3 s: a client
	// that did not answer would still lose its session inside the window
	// (interval + timeout = 2.1 s). The dead client keeps the short timeout.
	// Waiting for the lock orders the writes after the reads of the session that an
	// earlier test left closing.
	expectTerminalReleased(t)
	interval, timeout := terminalPingInterval, terminalPingTimeout
	terminalPingInterval, terminalPingTimeout = 100*time.Millisecond, 2*time.Second
	t.Cleanup(func() { terminalPingInterval, terminalPingTimeout = interval, timeout })
	server := newTerminalTestServer(t, "goodapp")

	alive, ctx := dialTerminal(t, server, "goodapp")
	pinged := make(chan error, 1)
	go func() { // reading is what answers the pings
		for {
			if _, _, err := alive.Read(ctx); err != nil {
				pinged <- err
				return
			}
		}
	}()
	select {
	case err := <-pinged:
		t.Fatalf("the session of a client that answers was closed: %v", err)
	case <-time.After(3 * time.Second):
	}
	alive.Close(websocket.StatusNormalClosure, "closing")
	expectTerminalReleased(t)

	// This one never reads, so it never answers, and its connection stays open.
	// Releasing the lock above orders this write after the first session's read.
	terminalPingTimeout = 500 * time.Millisecond
	dialTerminal(t, server, "goodapp")
	expectTerminalReleased(t)
}

// parseReportedPID extracts the digits following the last "PID=" marker.
func parseReportedPID(t *testing.T, output string) int {
	t.Helper()

	index := strings.LastIndex(output, "PID=")
	if index < 0 {
		t.Fatalf("no PID marker in output: %q", output)
	}
	digits := strings.Builder{}
	for _, char := range output[index+len("PID="):] {
		if char < '0' || char > '9' {
			break
		}
		digits.WriteRune(char)
	}
	if digits.Len() == 0 {
		t.Fatalf("no PID digits in output: %q", output)
	}

	pid := 0
	for _, char := range digits.String() {
		pid = pid*10 + int(char-'0')
	}
	return pid
}

// The app list opens a terminal with no app name, which must land in
// $WORKBENCH_DIR itself — most apps there have no checkout yet.
func TestGlobalTerminalRunsInWorkbenchRoot(t *testing.T) {
	requirePTYSpawn(t)

	server := newTerminalTestServer(t, "goodapp")
	conn, ctx := dialTerminal(t, server, "")

	if err := conn.Write(ctx, websocket.MessageBinary, []byte("pwd\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	// The temp root is what newTerminalTestServer set settings.WorkbenchDir to. macOS
	// resolves /var through a symlink, so compare on the base name.
	want := filepath.Base(settings.WorkbenchDir)
	output, found := readUntil(ctx, conn, want, 15*time.Second)
	if !found {
		t.Fatalf("global shell did not start in the workbench root %q; output: %q", settings.WorkbenchDir, output)
	}
}

// A missing WORKBENCH_DIR is a real error and must still 404 rather than
// silently dropping the shell somewhere else.
func TestGlobalTerminalMissingWorkbenchDirReturns404(t *testing.T) {
	server := newTerminalTestServer(t, "goodapp")

	previous := settings.WorkbenchDir
	settings.WorkbenchDir = filepath.Join(previous, "does-not-exist")
	t.Cleanup(func() { settings.WorkbenchDir = previous })

	response, err := http.Get(server.URL + "/api/terminal/")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusNotFound {
		t.Errorf("missing workbench dir: got status %d, want %d", response.StatusCode, http.StatusNotFound)
	}
}

// The global session key must not be reachable as an application name, or a
// crafted request could evict the app-list shell (or vice versa).
func TestGlobalTerminalSessionKeyIsUnreachable(t *testing.T) {
	if apprepo.NamePattern.MatchString(globalTerminalSessionKey) {
		t.Fatalf("%q matches namePattern and could collide with an app name", globalTerminalSessionKey)
	}
}

// TestTerminalShellResolution covers the resolution order that replaced the
// bare $SHELL lookup. The motivating case is the deployed image, where $SHELL
// is empty because the server is started by an init script rather than a login
// shell, while /etc/passwd records the real shell — the old code fell through
// to /bin/sh (dash on Debian) and ignored it.
func TestTerminalShellResolution(t *testing.T) {
	// A real executable to point candidates at, so usableShell's stat succeeds.
	dir := t.TempDir()
	fakeShell := filepath.Join(dir, "myshell")
	if err := os.WriteFile(fakeShell, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake shell: %v", err)
	}
	notExecutable := filepath.Join(dir, "notexec")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatalf("write non-executable: %v", err)
	}

	uid := os.Getuid()
	// The decoy entry must never carry the running uid: a hard-coded root
	// line (uid 0) matched first when the suite ran as root, e.g. in a WSL
	// distro whose default user is root, and every passwd case got /bin/bash.
	writePasswd := func(t *testing.T, shell string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "passwd")
		body := "# comment line\n" +
			fmt.Sprintf("other:x:%d:%d:Other:/home/other:/bin/bash\n", uid+1, uid+1) +
			"malformed:line\n" +
			fmt.Sprintf("tester:x:%d:1000:Tester:/home/tester:%s\n", uid, shell)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write passwd: %v", err)
		}
		return path
	}

	cases := []struct {
		name       string
		shellEnv   string
		passwd     string
		wantShell  string
		wantSource string
	}{
		// $SHELL wins when it is usable.
		{"shell env wins", fakeShell, "/bin/bash", fakeShell, "$SHELL"},
		// The reported case: no $SHELL, so passwd supplies the answer.
		{"falls back to passwd", "", fakeShell, fakeShell, "passwd"},
		// A nologin/false passwd entry is a refusal to grant a shell, not a
		// shell — skip it rather than opening a terminal that exits at once.
		{"skips nologin", "", "/usr/sbin/nologin", "/bin/sh", "fallback"},
		{"skips false", "", "/bin/false", "/bin/sh", "fallback"},
		// A stale $SHELL must not defeat a good passwd entry.
		{"stale shell env falls through", "/nonexistent/shell", fakeShell, fakeShell, "passwd"},
		// Relative paths and non-executables are not usable.
		{"relative path rejected", "myshell", fakeShell, fakeShell, "passwd"},
		{"non-executable rejected", notExecutable, fakeShell, fakeShell, "passwd"},
		// Nothing usable anywhere.
		{"final fallback", "", "/nonexistent/shell", "/bin/sh", "fallback"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SHELL", tc.shellEnv)

			original := passwdPath
			passwdPath = writePasswd(t, tc.passwd)
			t.Cleanup(func() { passwdPath = original })

			shell, source := resolveTerminalShell()
			if shell != tc.wantShell || source != tc.wantSource {
				t.Errorf("resolveTerminalShell() = (%q, %q), want (%q, %q)",
					shell, source, tc.wantShell, tc.wantSource)
			}
		})
	}
}

// TestPasswdShellMissingFile keeps an unreadable account database from being an
// error: resolution must simply continue to the fallback.
func TestPasswdShellMissingFile(t *testing.T) {
	if got := passwdShell(filepath.Join(t.TempDir(), "absent"), 0); got != "" {
		t.Errorf("missing passwd: got %q, want %q", got, "")
	}
}

// TestPasswdShellNoMatchingUID covers a uid absent from the database.
func TestPasswdShellNoMatchingUID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(path, []byte("root:x:0:0:root:/root:/bin/bash\n"), 0o644); err != nil {
		t.Fatalf("write passwd: %v", err)
	}
	if got := passwdShell(path, 4242); got != "" {
		t.Errorf("absent uid: got %q, want %q", got, "")
	}
}
