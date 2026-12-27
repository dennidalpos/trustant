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

//go:build !windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/github"
	"github.com/trustant/trustant/internal/settings"
)

// installCreateFixture isolates a creation: fake ops and gh, and local
// repositories in place of the GitHub URLs. It returns the log of the ops calls
// and the source repository, which has one commit on main and one on trunk.
func installCreateFixture(t *testing.T, gh string, remotes map[string]string) (opsLog, source string) {
	t.Helper()
	root := isolateSharedWorkspace(t)
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	opsLog = filepath.Join(root, "ops.log")
	t.Setenv("CREATE_OPS_LOG", opsLog)
	for name, script := range map[string]string{
		"ops": `#!/bin/sh
printf '%s\n' "$*" >> "$CREATE_OPS_LOG"
case "$1 $2" in
  "util kubectl")
    # The check of the name: free unless CREATE_CLUSTER says otherwise.
    case "$CREATE_CLUSTER" in
      down) echo "dial tcp 10.0.0.1:6443: connection refused" >&2; exit 1 ;;
      denied) echo "error: You must be logged in to the server (Unauthorized)" >&2; exit 1 ;;
      hangs) exec sleep 60 ;;
      taken) echo "whiskuser.openserverless.org/${5#wsku/}" ;;
    esac ;;
  "util kubeget")
    # Once adduser ran, the cluster holds its password or the given one.
    [ -n "$CREATE_USER_LEFT" ] && [ -e "$CREATE_OPS_LOG.password" ] || exit 1
    if [ "$CREATE_USER_LEFT" = ours ]; then cat "$CREATE_OPS_LOG.password"; else echo "$CREATE_USER_LEFT"; fi ;;
  "admin adduser") printf '%s\n' "$OPS_ADMIN_PASSWORD" > "$CREATE_OPS_LOG.password"
    [ -z "$CREATE_ADDUSER_FAILS" ] || { echo "no cluster"; exit 1; } ;;
esac
`,
		"gh": gh,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	source = filepath.Join(root, "source")
	gitRun(t, root, "init", "--initial-branch=main", source)
	gitRun(t, source, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "--allow-empty", "-m", "initial")
	gitRun(t, source, "branch", "trunk")
	if remotes == nil {
		remotes = map[string]string{"https://github.com/owner/repo": source}
	}
	t.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(len(remotes)))
	i := 0
	for url, path := range remotes {
		if path == "" {
			path = source
		}
		t.Setenv("GIT_CONFIG_KEY_"+strconv.Itoa(i), "url."+path+".insteadOf")
		t.Setenv("GIT_CONFIG_VALUE_"+strconv.Itoa(i), url)
		i++
	}
	return opsLog, source
}

const (
	ghDisconnected = "#!/bin/sh\nexit 1\n"
	// ghConnected is a managed account that sees owner/repo, default branch trunk.
	ghConnected = `#!/bin/sh
case "$1 $2" in
  "api user") echo '{"login":"alice"}' ;;
  "api repos/owner/repo") echo '{"full_name":"owner/repo","default_branch":"trunk","clone_url":"https://github.com/owner/repo"}' ;;
  "auth setup-git") printf '[credential "https://github.com"]\n\thelper = !gh auth git-credential\n' > "$GIT_CONFIG_GLOBAL" ;;
  *) exit 1 ;;
esac
`
)

// nameCheck is the ops call that asks the cluster whether demoapp1 is taken.
const nameCheck = "util kubectl -- get wsku/demoapp1 --ignore-not-found -o name\n"

func postRepo(body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handlePostRepo(rec, httptest.NewRequest(http.MethodPost, "/api/repo", strings.NewReader(body)))
	return rec
}

// An invalid request is refused with its own text, in this order of checks,
// before the cluster or GitHub is asked anything.
func TestPostRepoValidatesBeforeDoingAnything(t *testing.T) {
	opsLog, _ := installCreateFixture(t, "#!/bin/sh\necho gh >> \"$CREATE_OPS_LOG\"\nexit 1\n", nil)
	const badName = "Name must be alphanumeric, start with a letter, and be 6-20 characters long\n"
	for _, test := range []struct{ name, body, want string }{
		{"not JSON", `{`, "Invalid JSON\n"},
		{"source before the name", `{"name":"x","repo":"owner/repo","source":"gitlab"}`, "Unknown source\n"},
		{"lovable repository before the name", `{"name":"x","repo":"nope","source":"lovable"}`, "Repository must be owner/repo or a GitHub URL, optionally with @branch\n"},
		{"name before the repository", `{"name":"x","repo":"nope"}`, badName},
		{"name with a path", `{"name":"../evil1","repo":"owner/repo"}`, badName},
		{"reserved name before the repository", `{"name":"trustant","repo":"nope"}`, "The name \"trustant\" is reserved by Trustant. Please choose a different name.\n"},
		{"repository before the templates", `{"name":"demoapp1","repo":"nope","templates":"nope"}`, "Repo must be in format user/path\n"},
		{"URL without the lovable source", `{"name":"demoapp1","repo":"https://github.com/owner/repo"}`, "Repo must be in format user/path\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if rec := postRepo(test.body); rec.Code != http.StatusBadRequest || rec.Body.String() != test.want {
				t.Fatalf("answer = %d %q, want 400 %q", rec.Code, rec.Body, test.want)
			}
		})
	}
	if rec := postRepo(`{"name":"demoapp1","repo":"owner/repo","templates":"nope"}`); rec.Code != http.StatusBadRequest || !strings.HasPrefix(rec.Body.String(), "Invalid templates repository: ") {
		t.Fatalf("templates answer = %d %q", rec.Code, rec.Body)
	}
	if calls := readOpsLog(t, opsLog); calls != "" {
		t.Fatalf("a refused request called:\n%s", calls)
	}
}

// A name is created only when the cluster says it is free. A taken one, or a
// cluster that cannot be asked, is refused before anything is created.
func TestPostRepoAsksTheClusterForTheName(t *testing.T) {
	const unchecked = "Could not check whether the app name \"demoapp1\" is free, because the cluster did not answer. Nothing was created. Try again when the cluster is reachable.\n"
	const denied = "Could not check whether the app name \"demoapp1\" is free, because the cluster denied access. Nothing was created. Check the kubeconfig of Trustant, which may have expired.\n"
	for _, test := range []struct {
		name, cluster string
		wantCode      int
		wantBody      string // of a refusal
	}{
		{"free", "", http.StatusCreated, ""},
		{"taken", "taken", http.StatusConflict, "App name \"demoapp1\" is already in use on this cluster. Choose another name.\n"},
		{"cluster down", "down", http.StatusServiceUnavailable, unchecked},
		{"access denied", "denied", http.StatusServiceUnavailable, denied},
		{"cluster hangs", "hangs", http.StatusServiceUnavailable, unchecked},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog, _ := installCreateFixture(t, ghDisconnected, nil)
			t.Setenv("CREATE_CLUSTER", test.cluster)
			if test.cluster == "hangs" {
				previous := userCheckTimeout
				userCheckTimeout = 500 * time.Millisecond
				t.Cleanup(func() { userCheckTimeout = previous })
			}
			rec := postRepo(`{"name":"demoapp1","repo":"owner/repo"}`)
			if rec.Code != test.wantCode || test.wantBody != "" && rec.Body.String() != test.wantBody {
				t.Errorf("answer = %d %q, want %d %q", rec.Code, rec.Body, test.wantCode, test.wantBody)
			}
			created := test.wantCode == http.StatusCreated
			calls := readOpsLog(t, opsLog)
			if !strings.HasPrefix(calls, nameCheck) || !created && calls != nameCheck {
				t.Errorf("ops calls:\n%swant first, and alone in a refusal:\n%s", calls, nameCheck)
			}
			if _, err := os.Stat(filepath.Join(settings.WorkspaceDir, "workspace", "demoapp1")); (err == nil) != created {
				t.Errorf("app folder: %v, want it only for a created app", err)
			}
			cfg, err := loadWorkspaceConfig()
			if registered := err == nil && cfg.Apps["demoapp1"] != nil; registered != created {
				t.Errorf("in trustant.json = %v (%v), want %v", registered, err, created)
			}
		})
	}
}

// Every failure after the user was created removes that user and the clone, and
// one before it does not touch the cluster user.
func TestPostRepoRollsBackAFailedCreation(t *testing.T) {
	const lookup = "util kubeget whiskuser/demoapp1 .spec.password\n"
	const added = nameCheck + "admin adduser demoapp1 demoapp1@n7s.co --all\n" // sb-check: ignore (synthetic test address)
	const undone = added + "admin deleteuser demoapp1\n"
	const plain = `{"name":"demoapp1","repo":"owner/repo"}`
	missing := map[string]string{"https://github.com/owner/repo": "/nonexistent/repo"}
	for _, test := range []struct {
		name, gh, body string
		remotes        map[string]string
		prepare        func(t *testing.T)
		wantCode       int
		wantBody       string // prefix
		wantOps        string
	}{
		{
			name: "repository not visible to the account", gh: ghConnected, body: `{"name":"demoapp1","repo":"owner/other"}`,
			wantCode: http.StatusBadGateway, wantBody: "repository is not accessible to the connected GitHub account\n",
		},
		{
			name: "user not created", body: plain,
			prepare:  func(t *testing.T) { t.Setenv("CREATE_ADDUSER_FAILS", "1") },
			wantCode: http.StatusInternalServerError, wantBody: "Failed to create user: no cluster\n", wantOps: added + lookup,
		},
		{
			name: "user partly created", body: plain,
			prepare: func(t *testing.T) {
				t.Setenv("CREATE_ADDUSER_FAILS", "1")
				t.Setenv("CREATE_USER_LEFT", "ours")
			},
			wantCode: http.StatusInternalServerError, wantBody: "Failed to create user: no cluster\n", wantOps: added + lookup + "admin deleteuser demoapp1\n",
		},
		{
			name: "user of someone else", body: plain,
			prepare: func(t *testing.T) {
				t.Setenv("CREATE_ADDUSER_FAILS", "1")
				t.Setenv("CREATE_USER_LEFT", "another-password")
			},
			wantCode: http.StatusInternalServerError, wantBody: "Failed to create user: no cluster\n", wantOps: added + lookup,
		},
		{
			name: "clone", body: plain, remotes: missing,
			wantCode: http.StatusInternalServerError, wantBody: "Failed to clone repository: ", wantOps: undone,
		},
		{
			name: "managed clone", gh: ghConnected, body: plain, remotes: missing,
			wantCode: http.StatusInternalServerError, wantBody: "Failed to clone repository: ", wantOps: undone,
		},
		{
			name: "missing branch", body: `{"name":"demoapp1","repo":"owner/repo@nope","source":"lovable"}`,
			wantCode: http.StatusBadRequest, wantBody: "Branch \"nope\" not found in owner/repo\n", wantOps: undone,
		},
		{
			name: "default branch", gh: ghConnected, body: plain,
			prepare: func(t *testing.T) {
				git, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				bin := t.TempDir()
				script := "#!/bin/sh\n[ \"$1\" != symbolic-ref ] || exit 1\nexec '" + git + "' \"$@\"\n"
				if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			},
			wantCode: http.StatusInternalServerError, wantBody: "Failed to preserve repository default branch\n", wantOps: undone,
		},
		{
			name: "not a Lovable project", body: `{"name":"demoapp1","repo":"owner/repo","source":"lovable"}`,
			wantCode: http.StatusUnprocessableEntity, wantBody: "Not a Lovable project: ", wantOps: undone,
		},
		{
			name: "configuration not saved", body: plain,
			prepare:  func(t *testing.T) { writeTestFile(t, filepath.Join(settings.WorkspaceDir, "trustant.json"), "{") },
			wantCode: http.StatusInternalServerError, wantBody: "Failed to save the app configuration: ", wantOps: undone,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.gh == "" {
				test.gh = ghDisconnected
			}
			opsLog, _ := installCreateFixture(t, test.gh, test.remotes)
			if test.prepare != nil {
				test.prepare(t)
			}
			rec := postRepo(test.body)
			if rec.Code != test.wantCode || !strings.HasPrefix(rec.Body.String(), test.wantBody) {
				t.Errorf("answer = %d %q, want %d %q", rec.Code, rec.Body, test.wantCode, test.wantBody)
			}
			if calls := readOpsLog(t, opsLog); calls != test.wantOps {
				t.Errorf("ops calls:\n%swant:\n%s", calls, test.wantOps)
			}
			if _, err := os.Stat(filepath.Join(settings.WorkspaceDir, "workspace", "demoapp1")); !os.IsNotExist(err) {
				t.Errorf("the clone is still there: %v", err)
			}
			if _, held := appCreations.Load("demoapp1"); held {
				t.Error("the name is still reserved after the answer")
			}
		})
	}
}

// The account fields of the 201 answer, and the order of the clones: SSH first,
// then HTTPS, but only HTTPS with a managed account.
func TestPostRepoAnswer(t *testing.T) {
	const https = "https://github.com/owner/repo"
	const ssh = "git@github.com:owner/repo"
	for _, test := range []struct {
		name, gh string
		remotes  map[string]string // "" is the source repository
		want     map[string]interface{}
	}{
		{name: "no account, only SSH works", gh: ghDisconnected, remotes: map[string]string{https: "/nonexistent/repo", ssh: ""},
			want: map[string]interface{}{"name": "demoapp1", "repo": "owner/repo"}},
		{name: "no account, only HTTPS works", gh: ghDisconnected, remotes: map[string]string{https: "", ssh: "/nonexistent/repo"},
			want: map[string]interface{}{"name": "demoapp1", "repo": "owner/repo"}},
		{name: "managed account", gh: ghConnected, remotes: map[string]string{https: "", ssh: "/nonexistent/repo"},
			want: map[string]interface{}{"name": "demoapp1", "repo": "owner/repo", "default_branch": "trunk", "github_account": "alice"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			installCreateFixture(t, test.gh, test.remotes)
			writeTestFile(t, filepath.Join(os.Getenv("HOME"), ".ssh", "id_ed25519"), "not a key")
			rec := postRepo(`{"name":"demoapp1","repo":"owner/repo"}`)
			if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("create = %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
			}
			var got map[string]interface{}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("answer = %v (%v), want %v", got, err, test.want)
			}
		})
	}
}

// github_account names the managed account, so it is absent without one even when
// the request chose the branch.
func TestCreationResultNamesOnlyAManagedAccount(t *testing.T) {
	creation := &appCreation{name: "demoapp1", repo: "owner/repo", defaultBranch: "trunk"}
	want := map[string]interface{}{"name": "demoapp1", "repo": "owner/repo", "default_branch": "trunk"}
	if got := creation.result(nil); !reflect.DeepEqual(got, want) {
		t.Errorf("without an account = %v, want %v", got, want)
	}
	creation.githubLogin, creation.managedRepository = "alice", &github.Repository{}
	want["github_account"] = "alice"
	if got := creation.result(nil); !reflect.DeepEqual(got, want) {
		t.Errorf("with an account = %v, want %v", got, want)
	}
}
