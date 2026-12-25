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
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/proc"
	"github.com/trustant/trustant/internal/settings"
)

// handleActivationPoll streams `ops activation poll` for the selected app.
// It runs in the app workbench with the generated development .env appended to
// the process environment, matching the user context used by the editor.
func handleActivationPoll(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" || !apprepo.NamePattern.MatchString(name) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// A browser that stopped reading without closing the connection must not
	// keep the command running: the failed write ends the request.
	control := http.NewResponseController(w)
	defer control.SetWriteDeadline(time.Time{})
	stream := &sseWriter{w: deadlineWriter{w, control}, flusher: flusher}
	send := func(event, data string) {
		stream.send(event, strings.ReplaceAll(data, "\r", ""))
	}
	// Activations can be minutes apart; see redeployKeepaliveInterval.
	defer stream.keepalive(redeployKeepaliveInterval)()

	workbenchPath, _ := filepath.Abs(filepath.Join(settings.WorkbenchDir, name))
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		send("error", "Workbench not found")
		return
	}
	if err := generateAppEnvFiles(name); err != nil {
		send("error", "Failed to generate app env: "+err.Error())
		return
	}

	send("status", fmt.Sprintf("Starting ops activation poll for %s...", name))

	cmd := exec.CommandContext(r.Context(), "ops", "activation", "poll")
	cmd.Dir = workbenchPath
	cmd.Env = os.Environ()
	for key, value := range parseEnvFile(filepath.Join(workbenchPath, ".env")) {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.SysProcAttr = proc.GroupAttr()
	// The process leads its own group, so closing the window stops the group.
	cmd.Cancel = func() error { return proc.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	// WHY io.Pipe and not StdoutPipe: Wait closes a StdoutPipe as soon as the
	// process exits and loses the output not read yet. Here Wait itself copies it
	// all; WaitDelay bounds that when a descendant keeps the output open.
	cmd.WaitDelay = activationPollWaitDelay
	stdout, stdoutWriter := io.Pipe()
	stderr, stderrWriter := io.Pipe()
	cmd.Stdout, cmd.Stderr = stdoutWriter, stderrWriter

	if err := cmd.Start(); err != nil {
		send("error", "Failed to start ops activation poll: "+err.Error())
		return
	}
	log.Printf("Activation debug: started ops activation poll for %s in %s", name, workbenchPath)

	var scanWG sync.WaitGroup
	scan := func(reader io.Reader, prefix string) {
		defer scanWG.Done()
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if prefix != "" {
				line = prefix + line
			}
			send("line", line)
		}
		if err := scanner.Err(); err != nil && r.Context().Err() == nil {
			send("line", prefix+"stream read error: "+err.Error())
		}
		// A line over the limit ends the scan; the command must not block on it.
		_, _ = io.Copy(io.Discard, reader)
	}
	scanWG.Add(2)
	go scan(stdout, "")
	go scan(stderr, "[stderr] ")

	// Whatever the command leaves in its group has no reader any more, so the
	// group is killed — but only while the exited leader is still unreaped:
	// after cmd.Wait an empty group's number may already belong to another
	// process, and SIGKILL would hit it.
	if proc.WaitExitedNoReap(cmd.Process.Pid) {
		_ = proc.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	waitErr := cmd.Wait()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil // the command itself succeeded
	}
	stdoutWriter.Close()
	stderrWriter.Close()
	scanWG.Wait()

	if r.Context().Err() != nil {
		log.Printf("Activation debug: request closed for %s", name)
		return
	}
	if waitErr != nil {
		send("error", "ops activation poll stopped: "+waitErr.Error())
		log.Printf("Activation debug: ops activation poll failed for %s: %s", name, waitErr)
		return
	}

	send("done", "ops activation poll stopped")
	log.Printf("Activation debug: ops activation poll completed for %s", name)
}

// activationPollWaitDelay is how long the poll command has to stop after the
// window is closed, and its descendants to release its output once it exits.
const activationPollWaitDelay = 3 * time.Second

// activationPollWriteTimeout bounds one write to a browser that does not read.
const activationPollWriteTimeout = 30 * time.Second

// deadlineWriter gives every write to a streamed response its own deadline.
type deadlineWriter struct {
	io.Writer
	control *http.ResponseController
}

func (d deadlineWriter) Write(data []byte) (int, error) {
	// Not supported by a test recorder, which never blocks.
	_ = d.control.SetWriteDeadline(time.Now().Add(activationPollWriteTimeout))
	return d.Writer.Write(data)
}
