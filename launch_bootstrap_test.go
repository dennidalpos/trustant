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
	"strings"
	"testing"
)

// The Lovable conversion asks the first launch to run template.md once:
// launch reads apps.<app>.bootstrap and clears it after TruACP started.
func TestBootstrapNotebookIsOneShot(t *testing.T) {
	original := WorkspaceDir
	WorkspaceDir = t.TempDir()
	t.Cleanup(func() { WorkspaceDir = original })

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
