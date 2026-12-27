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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/timeouts"
)

// handleRedeploy handles GET /api/redeploy?name=<app> - restarts ops ide devel, streaming progress via SSE
func handleRedeploy(w http.ResponseWriter, r *http.Request) {
	serveRedeploy(w, r, opsdevelPort)
}

// redeployKeepaliveInterval is how often an idle redeploy stream sends a comment.
var redeployKeepaliveInterval = 15 * time.Second

// sseWriter serializes event and keepalive writes, which come from different goroutines.
type sseWriter struct {
	mu      sync.Mutex
	w       io.Writer
	flusher http.Flusher
}

func (s *sseWriter) send(event, data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.w, "event: %s\n", event)
	for _, line := range strings.Split(data, "\n") {
		fmt.Fprintf(s.w, "data: %s\n", line)
	}
	fmt.Fprintf(s.w, "\n")
	s.flusher.Flush()
}

// keepalive writes an SSE comment every interval until the returned stop function is called.
// Comments carry no event, so the UI and the redeploy tool parsers ignore them.
func (s *sseWriter) keepalive(interval time.Duration) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				s.mu.Lock()
				fmt.Fprint(s.w, ": keepalive\n\n")
				s.flusher.Flush()
				s.mu.Unlock()
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

func serveRedeploy(w http.ResponseWriter, r *http.Request, previewPort int) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	name := r.URL.Query().Get("name")
	if name == "" || !apprepo.NamePattern.MatchString(name) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}

	unlock := lockRuntimeLifecycle("redeploy " + name)
	defer unlock()

	req := struct{ Name string }{Name: name}

	workbenchPath, err := canonicalWorkbenchPath(req.Name)
	if err != nil {
		http.Error(w, "Failed to resolve workbench path", http.StatusInternalServerError)
		return
	}
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		http.Error(w, "Workbench not found", http.StatusNotFound)
		return
	}

	pgid, err := readPgid()
	if err != nil {
		http.Error(w, "No running session found", http.StatusBadRequest)
		return
	}

	// Stream progress as text/event-stream
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	stream := &sseWriter{w: w, flusher: flusher}
	send := stream.send
	// The deploy step runs for minutes without output; a periodic comment keeps the
	// stream and any proxy in front of it from timing out an idle connection.
	defer stream.keepalive(redeployKeepaliveInterval)()

	if !managedRuntimeOwnsGroup(name, workbenchPath, pgid) {
		send("error", "This application does not own the running session. Launch it before redeploying.")
		return
	}

	// Before anything stops: a refusal leaves the preview as it is.
	send("status", "Checking the application account...")
	if err := openDeploySession(context.Background(), name, "run Redeploy again", reopenForAccount); err != nil {
		send("error", err.Error())
		return
	}

	// Step 1: Terminate ops ide devel
	send("status", "Terminating ops ide devel...")
	log.Printf("Redeploy: stopping ops ide devel in process group %d...", pgid)
	if _, err := stopDevelWatcher(pgid); err != nil {
		send("error", err.Error())
		return
	}

	// Step 2: Wait for port free
	send("status", fmt.Sprintf("Waiting for port %d to be free...", previewPort))
	if err := waitForPortFree(previewPort, timeouts.Scaled(30*time.Second)); err != nil {
		send("error", fmt.Sprintf("Port %d did not free up: %s", previewPort, err))
		return
	}

	// Step 3: Deploy actions
	send("status", "Deploying actions (ops ide deploy)...")
	log.Printf("Redeploy: running ops ide deploy for %s...", req.Name)
	deployOutput, err := deployWholeApp(workbenchPath)
	if err != nil {
		send("error", fmt.Sprintf("ops ide deploy failed: %s\n%s", err, string(deployOutput)))
		return
	}
	// Reported at the end: the dev server must run again first.
	refused := refusedReport(string(deployOutput))
	log.Printf("Redeploy: ops ide deploy completed for %s", req.Name)

	// Step 4: Get action list
	send("status", "Getting action list...")
	actionCmd := opsCommand("action", "list")
	actionCmd.Dir = workbenchPath
	actionOutput, err := actionCmd.CombinedOutput()
	actionList := string(actionOutput)
	if err != nil {
		actionList = fmt.Sprintf("(ops action list failed: %s)\n%s", err, actionList)
	}
	log.Printf("Redeploy: action list:\n%s", actionList)

	// Step 5: Start ops ide devel --fast
	send("status", "Starting dev server (ops ide devel --fast)...")
	if err := restartDevelWatcher(req.Name, workbenchPath, pgid, true); err != nil {
		send("error", withWarning(err.Error(), refused))
		return
	}

	// Step 6: Wait for dev server to respond
	send("status", "Waiting for dev server to be ready...")
	log.Printf("Redeploy: waiting for HTTP response on port %d...", previewPort)
	if err := waitForHTTP(previewPort, timeouts.Scaled(120*time.Second)); err != nil {
		send("error", withWarning(fmt.Sprintf("Dev server not responding: %s", err), refused))
		return
	}
	log.Printf("Redeploy: dev server on port %d is responding", previewPort)

	if refused != "" {
		send("error", "The dev server is running again, but "+refused)
		return
	}
	// Done - send action list as the data
	send("done", actionList)
	log.Printf("Redeploy: completed successfully for %s", req.Name)
}

// runOpsIdeInWorkbench runs a single `ops ide <subcommand>` in the workbench
// checkout of app and writes the JSON result. The workbench must already exist —
// both Undeploy and Clean operate on a launched app and never provision one.
func runOpsIdeInWorkbench(w http.ResponseWriter, r *http.Request, subcommand, doneMessage string) {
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

	workbenchPath, err := canonicalWorkbenchPath(req.Name)
	if err != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	info, statErr := os.Stat(workbenchPath)
	if os.IsNotExist(statErr) || (statErr == nil && !info.IsDir()) {
		httpjson.WriteStatus(w, http.StatusBadRequest, map[string]string{
			"error": "workbench not found - launch the app first",
		})
		return
	}
	if statErr != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": statErr.Error()})
		return
	}

	unlock := lockRuntimeLifecycle(subcommand + " " + req.Name)
	defer unlock()

	var watcher *pausedWatcher
	if subcommand == "clean" {
		// `ops ide clean` terminates the process that deploys the actions but not
		// the Vite it started: stop both, whatever app is in Edit.
		watcher, err = pauseDevelWatcher(subcommand)
	} else {
		watcher, err = pauseForDeploy(subcommand, req.Name)
	}
	if err != nil {
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if watcher.app == req.Name {
		if subcommand == "clean" {
			// The preview stays down until the user runs Redeploy.
			watcher = nil
		} else {
			// A full deploy would put back what Undeploy removes.
			watcher.neverDeploy = true
		}
	}

	// Every card offers Undeploy, whatever app or cluster was logged in last.
	// `ops ide clean` only touches local files and needs no session.
	if subcommand != "clean" {
		if err := openUndeploySession(context.Background(), req.Name); err != nil {
			answer := withWarning(err.Error(), watcher.resumeAfterFailedLogin(req.Name))
			if errors.Is(err, errNoAppAccount) {
				httpjson.WriteStatus(w, http.StatusOK, map[string]string{"message": answer})
				return
			}
			httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{"error": answer})
			return
		}
	}

	log.Printf("Running ops ide %s for %s...", subcommand, req.Name)
	cmd := opsIDECommand(workbenchPath, subcommand)
	out, runErr := cmd.CombinedOutput()
	output := strings.TrimSpace(string(out))
	warning := watcher.resume()
	if runErr != nil {
		log.Printf("ops ide %s for %s failed: %s, output: %s", subcommand, req.Name, runErr, output)
		httpjson.WriteStatus(w, http.StatusInternalServerError, map[string]string{
			"error":  withWarning(fmt.Sprintf("ops ide %s failed: %s", subcommand, runErr), warning),
			"output": output,
		})
		return
	}
	log.Printf("ops ide %s for %s completed successfully", subcommand, req.Name)
	httpjson.WriteStatus(w, http.StatusOK, map[string]string{
		"message": withWarning(doneMessage, warning),
		"output":  output,
	})
}
