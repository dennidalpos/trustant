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
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/workfiles"
)

// handleMemory handles GET/POST /api/memory/<name>
// GET: returns { "content": "<file contents>" }
// POST: saves content to AGENTS.md, creates and git-adds if new
func handleMemory(w http.ResponseWriter, r *http.Request) {

	name := strings.TrimPrefix(r.URL.Path, "/api/memory/")
	if name == "" || !apprepo.NamePattern.MatchString(name) {
		http.Error(w, "Invalid name", http.StatusBadRequest)
		return
	}

	workbenchPath := filepath.Join(settings.WorkbenchDir, name)
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		http.Error(w, "Workbench not found", http.StatusNotFound)
		return
	}

	agentsPath := filepath.Join(workbenchPath, "AGENTS.md")

	switch r.Method {
	case http.MethodGet:
		// The workbench is writable by the assistant: AGENTS.md may be a
		// symlink, which must not expose a file outside the workbench. The
		// limit is the one a save is held to.
		content, err := workfiles.ReadWorkbenchFile(workbenchPath, "AGENTS.md", maxRequestBody)
		if err != nil {
			switch {
			case os.IsNotExist(err):
				// File doesn't exist yet, return empty content
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]string{"content": ""})
			case errors.Is(err, workfiles.ErrInvalidPath), errors.Is(err, workfiles.ErrWorkbenchNotRegular):
				http.Error(w, "Invalid path", http.StatusBadRequest)
			case errors.Is(err, workfiles.ErrWorkbenchFileTooLarge):
				http.Error(w, "AGENTS.md is too large to edit here", http.StatusRequestEntityTooLarge)
			default:
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"content": string(content)})

	case http.MethodPost:
		var req struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		isNew := false
		if _, err := os.Stat(agentsPath); os.IsNotExist(err) {
			isNew = true
		}

		if err := workfiles.WriteWorkbenchFile(workbenchPath, "AGENTS.md", []byte(req.Content), 0644); err != nil {
			if errors.Is(err, workfiles.ErrUnsafeWrite) {
				http.Error(w, "Invalid path", http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// Git-add if the file was just created
		if isNew {
			cmd := exec.Command("git", "add", "AGENTS.md")
			cmd.Dir = workbenchPath
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, "git add failed: "+string(out), http.StatusInternalServerError)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		httpjson.MethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}
