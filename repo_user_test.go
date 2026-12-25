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

// The fixtures are shell scripts.

//go:build !windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

// A new app records that Trustant created its OpenServerless user, and the app
// list reports it to the delete dialog. A name whose user already exists
// belongs to another app (maybe of another Trustant on the same cluster): it is
// refused with 409 before any user, clone or config is created (upstream #270).
func TestPostRepoRecordsWhoCreatedTheUser(t *testing.T) {
	for _, test := range []struct {
		name, existing, want string
	}{
		{name: "new user", want: userCreated},
		{name: "existing user", existing: "whiskuser.openserverless.org/demoapp1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := isolateSharedWorkspace(t)
			t.Setenv("HOME", filepath.Join(root, "home"))
			t.Setenv("EXISTING_USER", test.existing)
			ops := `#!/bin/sh
case "$1 $2" in
  "util kubectl") [ -z "$EXISTING_USER" ] || echo "$EXISTING_USER" ;;
  "admin adduser") : > "$(dirname "$0")/adduser.called"; exit 0 ;;
  *) exit 0 ;;
esac
`
			for name, script := range map[string]string{"ops": ops, "gh": "#!/bin/sh\nexit 1\n"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(script), 0755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
			// The clone of github.com/owner/repo reads a local repository instead.
			source := filepath.Join(root, "source")
			gitRun(t, root, "init", "--initial-branch=main", source)
			gitRun(t, source, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "--allow-empty", "-m", "initial")
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "url."+source+".insteadOf")
			t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/owner/repo")

			rec := httptest.NewRecorder()
			handlePostRepo(rec, httptest.NewRequest(http.MethodPost, "/api/repo", strings.NewReader(`{"name":"demoapp1","repo":"owner/repo"}`)))
			if test.existing != "" {
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already in use") {
					t.Fatalf("create with an existing user = %d %s, want 409", rec.Code, rec.Body)
				}
				if _, err := os.Stat(filepath.Join(root, "adduser.called")); err == nil {
					t.Error("a refused name must not create a user")
				}
				if _, err := os.Stat(filepath.Join(settings.WorkspaceDir, "workspace", "demoapp1")); err == nil {
					t.Error("a refused name must not clone the repository")
				}
				if cfg, err := loadWorkspaceConfig(); err == nil && cfg.Apps["demoapp1"] != nil {
					t.Error("a refused name must not be registered")
				}
				return
			}
			if rec.Code != http.StatusCreated {
				t.Fatalf("create = %d %s", rec.Code, rec.Body)
			}
			cfg, err := loadWorkspaceConfig()
			if err != nil || cfg.Apps["demoapp1"] == nil {
				t.Fatalf("app config missing: %v", err)
			}
			if got := cfg.Apps["demoapp1"].OpenServerlessUser; got != test.want {
				t.Errorf("openserverless_user = %q, want %q", got, test.want)
			}

			list := httptest.NewRecorder()
			handleGetRepo(list, httptest.NewRequest(http.MethodGet, "/api/repo", nil))
			var apps []Application
			if err := json.Unmarshal(list.Body.Bytes(), &apps); err != nil || len(apps) != 1 || apps[0].User != test.want {
				t.Errorf("app list = %s (%v)", list.Body, err)
			}
		})
	}
}

// Deleting an app removes its OpenServerless user only when Trustant created
// it: deleting a user empties its namespace for good. When that was not
// recorded, the request must say.
func TestDeleteRepoKeepsAUserItDidNotCreate(t *testing.T) {
	const app = "fixtureapp"
	yes, no := true, false
	for _, test := range []struct {
		name       string
		ownership  string
		deleteUser *bool
		wantCode   int
		wantGone   bool // the app was deleted
		wantDelete bool // its user was deleted
	}{
		{name: "created", ownership: userCreated, wantCode: http.StatusNoContent, wantGone: true, wantDelete: true},
		{name: "created, asked to keep", ownership: userCreated, deleteUser: &no, wantCode: http.StatusNoContent, wantGone: true, wantDelete: true},
		{name: "adopted", ownership: userAdopted, wantCode: http.StatusOK, wantGone: true},
		{name: "adopted, asked to delete", ownership: userAdopted, deleteUser: &yes, wantCode: http.StatusOK, wantGone: true},
		{name: "not recorded", wantCode: http.StatusConflict},
		{name: "not recorded, keep", deleteUser: &no, wantCode: http.StatusOK, wantGone: true},
		{name: "not recorded, delete", deleteUser: &yes, wantCode: http.StatusNoContent, wantGone: true, wantDelete: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := isolateSharedWorkspace(t)
			opsLog := installDeleteUserFixture(t, root)
			if err := os.WriteFile(filepath.Join(root, app+".user"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			workspaceApp := filepath.Join(settings.WorkspaceDir, "workspace", app)
			if err := os.MkdirAll(workspaceApp, 0755); err != nil {
				t.Fatal(err)
			}
			makeWorkbench(t, app)
			if err := saveWorkspaceConfig(&trustantConfig{Apps: map[string]*AppConfig{app: {Password: "p", OpenServerlessUser: test.ownership}}}); err != nil {
				t.Fatal(err)
			}
			body := map[string]interface{}{"name": app}
			if test.deleteUser != nil {
				body["delete_user"] = *test.deleteUser
			}
			data, _ := json.Marshal(body)

			rec := httptest.NewRecorder()
			handleDeleteRepo(rec, httptest.NewRequest(http.MethodDelete, "/api/repo", strings.NewReader(string(data))))
			if rec.Code != test.wantCode {
				t.Fatalf("delete = %d %s, want %d", rec.Code, rec.Body, test.wantCode)
			}
			if rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), "was kept") {
				t.Errorf("the answer does not say the user was kept: %s", rec.Body)
			}
			if _, err := os.Stat(workspaceApp); os.IsNotExist(err) != test.wantGone {
				t.Errorf("repository removed = %t, want %t", os.IsNotExist(err), test.wantGone)
			}
			commands := readOpsLog(t, opsLog)
			if deleted := strings.Contains(commands, "admin deleteuser "+app+"\n"); deleted != test.wantDelete {
				t.Errorf("user deleted = %t, want %t: %s", deleted, test.wantDelete, commands)
			}
			if _, err := os.Stat(filepath.Join(root, app+".user")); os.IsNotExist(err) != test.wantDelete {
				t.Errorf("user absent = %t, want %t", os.IsNotExist(err), test.wantDelete)
			}
		})
	}
}

// The app list holds only names an app can have: a workspace directory named
// otherwise is not listed, since the UI builds markup and hostnames from it.
func TestAppListSkipsInvalidWorkspaceNames(t *testing.T) {
	root := isolateSharedWorkspace(t)
	for _, name := range []string{"goodapp1", "bad<img>name", "x"} {
		bare := filepath.Join(settings.WorkspaceDir, "workspace", name)
		gitRun(t, root, "init", "--bare", "--quiet", bare)
		gitRun(t, bare, "remote", "add", "origin", "https://github.com/owner/repo.git")
	}
	list := httptest.NewRecorder()
	handleGetRepo(list, httptest.NewRequest(http.MethodGet, "/api/repo", nil))
	var apps []Application
	if err := json.Unmarshal(list.Body.Bytes(), &apps); err != nil {
		t.Fatal(err)
	}
	if len(apps) != 1 || apps[0].Name != "goodapp1" {
		t.Fatalf("app list = %s, want only goodapp1", list.Body)
	}
}
