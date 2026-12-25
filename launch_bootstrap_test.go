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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/settings"
)

// The Lovable conversion asks the first launch to run template.md once:
// launch reads apps.<app>.bootstrap and clears it once the launch has succeeded.
func TestBootstrapNotebookIsOneShot(t *testing.T) {
	original := settings.WorkspaceDir
	settings.WorkspaceDir = t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir = original })

	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.Apps = map[string]*AppConfig{
			"lovapp":   {Source: "lovable", Bootstrap: lovableBootstrapNotebook},
			"plainapp": {},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := appBootstrapNotebook("lovapp"); got != lovableBootstrapNotebook {
		t.Fatalf("bootstrap = %q, want %q", got, lovableBootstrapNotebook)
	}
	if got := appBootstrapNotebook("plainapp"); got != "" {
		t.Fatalf("plain app bootstrap = %q, want empty", got)
	}
	if got := appBootstrapNotebook("missing"); got != "" {
		t.Fatalf("unknown app bootstrap = %q, want empty", got)
	}

	clearAppBootstrapNotebook("lovapp")
	if got := appBootstrapNotebook("lovapp"); got != "" {
		t.Fatalf("bootstrap after launch = %q, want cleared", got)
	}
	cfg, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Apps["lovapp"].Source != "lovable" {
		t.Fatalf("clearing the bootstrap dropped the source: %+v", cfg.Apps["lovapp"])
	}
}

// POST /api/repo rejects an unknown source and a Lovable input that is not a
// repository before anything is created.
func TestPostRepoSourceValidation(t *testing.T) {
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handlePostRepo(rec, httptest.NewRequest(http.MethodPost, "/api/repo", strings.NewReader(body)))
		return rec
	}
	if rec := post(`{"name":"demoapp1","repo":"owner/repo","source":"gitlab"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Unknown source") {
		t.Fatalf("unknown source = %d %q, want 400", rec.Code, rec.Body.String())
	}
	if rec := post(`{"name":"demoapp1","repo":"not a repo","source":"lovable"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad lovable repo = %d %q, want 400", rec.Code, rec.Body.String())
	}
}

// Two creates of the same name must not overlap: the loser's failure cleanup
// would delete the winner's repository.
func TestPostRepoRefusesReservedNames(t *testing.T) {
	for _, name := range []string{"trustant", "TruACP"} {
		rec := httptest.NewRecorder()
		handlePostRepo(rec, httptest.NewRequest(http.MethodPost, "/api/repo", strings.NewReader(`{"name":"`+name+`","repo":"owner/repo"}`)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "reserved") {
			t.Fatalf("create %q = %d %q, want 400 reserved", name, rec.Code, rec.Body.String())
		}
	}
}

func TestPostRepoRefusesAConcurrentCreateOfTheSameName(t *testing.T) {
	root := isolateSharedWorkspace(t)
	started, proceed := filepath.Join(root, "started"), filepath.Join(root, "proceed")
	t.Setenv("STARTED", started)
	t.Setenv("PROCEED", proceed)
	// The first create waits in the user lookup, then fails to create the user.
	for name, script := range map[string]string{
		"ops": "#!/bin/sh\n[ \"$1\" = util ] || exit 1\n: > \"$STARTED\"\nn=0\nwhile [ ! -e \"$PROCEED\" ] && [ $n -lt 200 ]; do sleep 0.05; n=$((n+1)); done\n",
		"gh":  "#!/bin/sh\nexit 1\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	create := func(name string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handlePostRepo(rec, httptest.NewRequest(http.MethodPost, "/api/repo", strings.NewReader(`{"name":"`+name+`","repo":"owner/repo"}`)))
		return rec
	}

	first := make(chan int, 1)
	go func() { first <- create("demoapp1").Code }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first create never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec := create("demoapp1"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already being created") {
		t.Fatalf("second create = %d %q, want 409", rec.Code, rec.Body)
	}
	if err := os.WriteFile(proceed, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if code := <-first; code != http.StatusInternalServerError {
		t.Fatalf("first create = %d, want 500", code)
	}
	// The name is free again once the first request has ended.
	if rec := create("demoapp1"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("retry = %d %q, want the user creation error", rec.Code, rec.Body)
	}
}
