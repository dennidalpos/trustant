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

// The fake ops command is a shell script in its own process group.

//go:build !windows

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/settings"
)

// newActivationPollServer serves the poll for "demoapp" with a fake ops command.
func newActivationPollServer(t *testing.T, script string) *httptest.Server {
	t.Helper()
	previousBench, previousSpace := settings.WorkbenchDir, settings.WorkspaceDir
	settings.WorkbenchDir, settings.WorkspaceDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { settings.WorkbenchDir, settings.WorkspaceDir = previousBench, previousSpace })
	if err := os.MkdirAll(filepath.Join(settings.WorkbenchDir, "demoapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ops"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	server := httptest.NewServer(http.HandlerFunc(handleActivationPoll))
	t.Cleanup(server.Close)
	return server
}

// The command often fails right after it prints why: all of it must arrive, and
// no read error of our own making.
func TestActivationPollDeliversAllOutputOfACommandThatExits(t *testing.T) {
	server := newActivationPollServer(t, `i=0
while [ $i -lt 400 ]; do echo "activation $i"; i=$((i+1)); done
echo "unauthorized" >&2
exit 1
`)
	for run := 0; run < 10; run++ {
		response, err := http.Get(server.URL + "/api/activations/poll?name=demoapp")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if got := strings.Count(text, "data: activation "); got != 400 {
			t.Fatalf("run %d: %d of 400 lines arrived", run, got)
		}
		if !strings.Contains(text, "data: [stderr] unauthorized\n") || strings.Contains(text, "stream read error") {
			t.Fatalf("run %d: unexpected stream end: %s", run, text[max(0, len(text)-300):])
		}
		if !strings.Contains(text, "event: error\ndata: ops activation poll stopped: exit status 1\n") {
			t.Fatalf("run %d: no final error event", run)
		}
	}
}

// A descendant that keeps the output open must not keep the stream open.
func TestActivationPollEndsWithTheCommand(t *testing.T) {
	server := newActivationPollServer(t, "sleep 300 &\necho \"child $!\"\n")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/activations/poll?name=demoapp", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(body), "event: done\n") {
		t.Fatalf("stream did not end: %v %s", err, body)
	}
	expectChildStopped(t, string(body))
}

func TestActivationPollKeepsAliveAndStopsWithTheClient(t *testing.T) {
	interval := redeployKeepaliveInterval
	redeployKeepaliveInterval = 50 * time.Millisecond
	server := newActivationPollServer(t, "sleep 300 &\necho \"child $!\"\nwait\n")
	t.Cleanup(func() { redeployKeepaliveInterval = interval })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/activations/poll?name=demoapp", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var seen strings.Builder
	buffer := make([]byte, 4096)
	for !strings.Contains(seen.String(), "data: child ") || !strings.Contains(seen.String(), ": keepalive\n\n: keepalive\n\n") {
		n, err := response.Body.Read(buffer)
		seen.Write(buffer[:n])
		if err != nil {
			t.Fatalf("no keepalive: %v %s", err, seen.String())
		}
	}
	cancel()
	expectChildStopped(t, seen.String())
}

// expectChildStopped waits for the process reported as "child <pid>" to end.
func expectChildStopped(t *testing.T, stream string) {
	t.Helper()
	var pid int
	_, rest, _ := strings.Cut(stream, "data: child ")
	if _, err := fmt.Sscan(rest, &pid); err != nil {
		t.Fatalf("no child PID in %q", stream)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if proc.Kill(pid, 0) != nil || !processRuns(pid) {
			return
		}
	}
	t.Fatal("process " + strconv.Itoa(pid) + " survived the stream")
}

// The activation poll kills its group only between the leader's exit and its
// reap: proc.WaitExitedNoReap must return with the leader still a zombie, so its
// number still names our group.
func TestWaitExitedNoReapLeavesZombie(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 3")
	cmd.SysProcAttr = proc.GroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if !proc.WaitExitedNoReap(cmd.Process.Pid) {
		t.Fatal("waitExitedNoReap failed")
	}
	if state, _, ok := proc.ProcessSession(cmd.Process.Pid); !ok || state != "Z" {
		t.Fatalf("state = %q (ok=%v), want an unreaped zombie", state, ok)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 3 {
		t.Fatalf("Wait = %v, exit %d; the exit status must survive", err, cmd.ProcessState.ExitCode())
	}
}
