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
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

// setDevelopmentSession records app as the logged-in development user, as
// `ops ide login` leaves it.
func setDevelopmentSession(t *testing.T, app string) {
	t.Helper()
	writeOpsConfigTree(t, `{"opsdev":{"username":"`+app+`","apihost":"`+developmentAPIHost()+`"}}`)
	if err := os.WriteFile(wskPropsPath(), []byte("APIHOST="+developmentAPIHost()+"\nAUTH=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// installFakeOpsSession installs an `ops` that keeps the one global session as
// the real command does. Every other command is logged with the session it
// would act on: "<user>@<host> <arguments>".
func installFakeOpsSession(t *testing.T) (opsLog string) {
	t.Helper()
	root := isolateSharedWorkspace(t)
	t.Setenv("WSK_CONFIG_FILE", "")
	t.Setenv("OPS_APIHOST", "http://dev.example.test")
	opsLog = filepath.Join(root, "ops.log")
	t.Setenv("OPS_LOG", opsLog)
	const script = `#!/bin/sh
set -eu
config=$HOME/.ops/config.json
# These commands terminate the recorded watcher, as the real prerequisites do.
pidfile=$HOME/.ops/tmp/deploy.pid
case "$1 $2" in
  "ide clean"|"ide deploy"|"ide undeploy")
    if [ -e "$pidfile" ]; then
      kill "$(cat "$pidfile")" 2>/dev/null || true
      rm -f "$pidfile"
    fi
    ;;
esac
case "$1 $2" in
  "ide login")
    env=.env
    [ "${3:-}" != "--mode=production" ] || env=.env.production
    user=$(sed -n 's/^OPS_USER=//p' $env)
    host=$(sed -n 's/^OPS_APIHOST=//p' $env)
    [ "$user" != "${FAIL_LOGIN_USER:-}" ] || { echo "login refused"; exit 1; }
    [ "$user" != "${PENDING_USER:-}" ] || { echo "error: login failed (400): no user $user found"; exit 1; }
    # The real command exits 0 when its inner login fails.
    if [ "$user" = "${NO_SESSION_USER:-}" ]; then
      printf '%s\n' "${LOGIN_OUTPUT:-error: login failed (401): $(sed -n 's/^OPS_PASSWORD=//p' $env)}"
      exit "${LOGIN_STATUS:-0}"
    fi
    mkdir -p "$HOME/.ops"
    printf '{"opsdev":{"username":"%s","apihost":"%s"}}' "$user" "$host" > "$config"
    printf 'APIHOST=%s\nAUTH=fixture\n' "$host" > "$HOME/.wskprops"
    echo "login $user@$host" >> "$OPS_LOG"
    ;;
  "util kubectl")
    # The check of an account: it exists, unless it is MISSING_ACCOUNT and nobody
    # created it yet, or the cluster does not answer. Not logged when it succeeds.
    app=${5#wsku/}
    # Not exec: kubectl is a child of the real command and outlives it.
    if [ -n "${CHECK_HANGS:-}" ]; then touch "$OPS_LOG.checking"; sleep 20; fi
    [ -z "${CLUSTER_ERROR:-}" ] || { echo "$CLUSTER_ERROR" >&2; exit 1; }
    [ ! -e "$OPS_LOG.down" ] || { echo "dial tcp 10.0.0.1:6443: connection refused" >&2; exit 1; }
    [ -z "${CLUSTER_DOWN:-}" ] || { echo "dial tcp 10.0.0.1:6443: connection refused" >&2; exit 1; }
    if [ "$app" != "${MISSING_ACCOUNT:-}" ] || [ -e "$OPS_LOG.$app" ]; then echo "whiskuser.openserverless.org/$app"; fi
    # Its ingresses, when asked for: MISSING_INGRESS has none until they are created.
    shift 5
    for resource; do
      case "$resource" in
        ingress/*) if [ "$app" != "${MISSING_INGRESS:-}" ] || [ -e "$OPS_LOG.ingress" ]; then echo "ingress.networking.k8s.io/${resource#ingress/}"; fi ;;
      esac
    done
    ;;
  "admin ingress")
    echo "ingress $3 $4" >> "$OPS_LOG"
    [ -z "${INGRESS_FAILS:-}" ] || { echo "no ingress class"; exit 1; }
    touch "$OPS_LOG.ingress"
    ;;
  "util kubeget")
    [ -z "${CLUSTER_DOWN:-}" ] || exit 1
    [ -z "${PASSWORD_ERROR:-}" ] || { echo "$PASSWORD_ERROR" >&2; exit 1; }
    if [ "$3" = "whiskuser/${MISSING_ACCOUNT:-}" ]; then cat "$OPS_LOG.$MISSING_ACCOUNT"; else echo "${ACCOUNT_PASSWORD:-}"; fi
    ;;
  "admin adduser")
    echo "adduser $3" >> "$OPS_LOG"
    # The real command can fail before it created the user, or after.
    [ "${ADDUSER_FAILS:-}" != before ] || { echo "refused: $OPS_ADMIN_PASSWORD"; exit 1; }
    [ "${ADDUSER_FAILS:-}" != unknown ] || touch "$OPS_LOG.down"
    sh -c "${ADDUSER_HOOK:-true}"
    echo "$OPS_ADMIN_PASSWORD" > "$OPS_LOG.$3"
    [ -z "${ADDUSER_FAILS:-}" ] || { echo "refused: $OPS_ADMIN_PASSWORD"; exit 1; }
    ;;
  "ide devel")
    # TEST_ENV_NAME names a variable whose value the watcher starts with.
    echo "start $*${TEST_ENV_NAME:+ $TEST_ENV_NAME=$(printenv "$TEST_ENV_NAME" || true)}" >> "$OPS_LOG"
    # Not exec: the real command stays the parent of its bun watcher.
    "$TEST_NODE" "$TEST_WATCHER"
    ;;
  *)
    case "$2" in
      deploy|undeploy) sh -c "${DEPLOY_HOOK:-true}" ;;
    esac
    session=$(sed -n 's/.*"username":"\([^"]*\)","apihost":"\([^"]*\)".*/\1@\2/p' "$config" 2>/dev/null || true)
    echo "${session:-none} $*" >> "$OPS_LOG"
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "ops"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.MkdirAll(os.Getenv("HOME"), 0755); err != nil {
		t.Fatal(err)
	}
	return opsLog
}

func readOpsLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func postJSON(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	return rec
}

// `ops ide login` can exit 0 and record the new target while the properties
// file still holds the production credentials.
func TestDevelopmentSessionNeedsDevelopmentCredentials(t *testing.T) {
	installFakeOpsSession(t)
	setDevelopmentSession(t, "demoapp")
	if !developmentSessionActive("demoapp") || developmentSessionActive("otherapp") {
		t.Fatal("the session of demoapp was not recognised")
	}
	if err := os.WriteFile(wskPropsPath(), []byte("APIHOST=https://prod.example.test\nAUTH=p\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if developmentSessionActive("demoapp") {
		t.Fatal("production credentials passed for a development session")
	}
}

const productionSession = `{"opsdev":{"username":"prod","apihost":"https://prod.example.test"}}`

// After a publish the global session is the production one, and after another
// app's launch it is that app's. Neither may decide what a card acts on.
func TestCardActionsUseTheAppsDevelopmentSession(t *testing.T) {
	for _, test := range []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"undeploy", handleUndeploy, "demoapp@http://dev.example.test ide undeploy\n"},
		{"git deploy", handleGitDeploy, "demoapp@http://dev.example.test ide clean\ndemoapp@http://dev.example.test ide deploy\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog := installFakeOpsSession(t)
			makeWorkbench(t, "demoapp")
			makeWorkbench(t, "editapp")
			if err := writeCurrentApp("editapp"); err != nil {
				t.Fatal(err)
			}
			writeOpsConfigTree(t, productionSession)
			if err := os.WriteFile(wskPropsPath(), []byte("APIHOST=p\nAUTH=p\n"), 0600); err != nil {
				t.Fatal(err)
			}

			rec := postJSON(test.handler, `{"name":"demoapp"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
			}
			want := "login demoapp@http://dev.example.test\n" + test.want + "login editapp@http://dev.example.test\n"
			if got := readOpsLog(t, opsLog); got != want {
				t.Fatalf("ops commands:\n%swant:\n%s", got, want)
			}
		})
	}
}

func TestUndeployStopsWhenTheDevelopmentLoginFails(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	makeWorkbench(t, "demoapp")
	writeOpsConfigTree(t, productionSession)
	t.Setenv("FAIL_LOGIN_USER", "demoapp")

	rec := postJSON(handleUndeploy, `{"name":"demoapp"}`)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "development login for demoapp failed") {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
	}
	if got := readOpsLog(t, opsLog); got != "" {
		t.Fatalf("undeploy ran without a development session: %s", got)
	}
	if developmentSessionActive("demoapp") {
		t.Fatal("a failed login left a session")
	}
}

// Editing must not log in again on every Commit, nor touch .env: Vite restarts
// when it changes.
func TestDevelopmentLoginIsSkippedWhenAlreadyActive(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	path := makeWorkbench(t, "demoapp")
	setDevelopmentSession(t, "demoapp")
	if err := ensureDevelopmentLogin("demoapp"); err != nil {
		t.Fatal(err)
	}
	if got := readOpsLog(t, opsLog); got != "" {
		t.Fatalf("unexpected ops commands: %s", got)
	}
	if _, err := os.Stat(filepath.Join(path, ".env")); !os.IsNotExist(err) {
		t.Fatalf(".env was rewritten: %v", err)
	}
}

func TestPublishGivesTheSessionBackToTheAppInEdit(t *testing.T) {
	originalLicense := settings.EnableLicense
	settings.EnableLicense = false
	t.Cleanup(func() { settings.EnableLicense = originalLicense })
	for _, failedLogin := range []string{"", "prod"} {
		t.Run("failed login "+failedLogin, func(t *testing.T) {
			installFakeOpsSession(t)
			t.Setenv("FAIL_LOGIN_USER", failedLogin)
			makeWorkbench(t, "demoapp")
			if err := writeCurrentApp("demoapp"); err != nil {
				t.Fatal(err)
			}
			setDevelopmentSession(t, "demoapp")

			rec := postJSON(handlePublishRemote, `{"name":"demoapp","apihost":"https://prod.example.test","user":"prod","password":"fixture-password"}`)
			if !developmentSessionActive("demoapp") {
				t.Fatalf("the production session survived the publish: %s", rec.Body)
			}
			if failed := strings.Contains(rec.Body.String(), "login refused"); failed != (failedLogin != "") {
				t.Fatalf("unexpected publish result: %s", rec.Body)
			}
		})
	}
}

// `ops ide login` exits 0 when the production host refuses the password: the
// publish must stop there, and its answer must not repeat the password.
func TestPublishStopsAtARefusedProductionLogin(t *testing.T) {
	originalLicense := settings.EnableLicense
	settings.EnableLicense = false
	t.Cleanup(func() { settings.EnableLicense = originalLicense })
	for _, accept := range []string{"", "text/event-stream"} {
		for _, refused := range []bool{true, false} {
			t.Run(fmt.Sprintf("accept=%s refused=%t", accept, refused), func(t *testing.T) {
				opsLog := installFakeOpsSession(t)
				if refused {
					t.Setenv("NO_SESSION_USER", "prod")
				}
				makeWorkbench(t, "demoapp")
				if err := writeCurrentApp("demoapp"); err != nil {
					t.Fatal(err)
				}
				setDevelopmentSession(t, "demoapp")

				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
					`{"name":"demoapp","apihost":"https://prod.example.test","user":"prod","password":"fixture-password"}`))
				req.Header.Set("Accept", accept)
				rec := httptest.NewRecorder()
				handlePublishRemote(rec, req)
				body := rec.Body.String()

				if strings.Contains(body, "fixture-password") {
					t.Errorf("the answer carries the password: %s", body)
				}
				if !developmentSessionActive("demoapp") {
					t.Errorf("the development session was not restored: %s", body)
				}
				deployed := strings.Contains(readOpsLog(t, opsLog), "ide deploy")
				if deployed == refused {
					t.Errorf("deploy run = %t: %s", deployed, body)
				}
				want := "Published successfully"
				if refused {
					want = `"error":"Login failed: the production host did not accept the login`
				}
				if !strings.Contains(body, want) {
					t.Errorf("answer = %s, want %s", body, want)
				}
			})
		}
	}
}

// Only an answer of the host that refuses the user is a refusal.
func TestPublishSaysWhyTheProductionLoginFailed(t *testing.T) {
	originalLicense := settings.EnableLicense
	settings.EnableLicense = false
	t.Cleanup(func() { settings.EnableLicense = originalLicense })
	const (
		refused    = "Login failed: the production host did not accept the login, check the user and the password: "
		incomplete = "Login failed: the login to the production host could not be completed: "
		network    = `error: Post "https://prod.example.test/login": dial tcp: lookup prod.example.test: no such host`
	)
	for _, test := range []struct{ name, output, status, want string }{
		{"wrong password", `error: login failed (401): {"error":"Invalid credentials"}`, "0", refused + `login failed (401): {"error":"Invalid credentials"}`},
		{"password mismatch", "error: login failed (400): password mismatch for user prod", "0", refused + "login failed (400): password mismatch for user prod"},
		{"unknown user", "error: login failed (400): no user prod found", "1", refused + "login failed (400): no user prod found"},
		{"forbidden", "error: OIDC login failed with status code 403", "0", refused + "OIDC login failed with status code 403"},
		{"repeated password", "error: login failed (401): fixture-password", "0", refused + "login failed (401): ********"},
		{"network", "Logging in https://prod.example.test as prod\n" + network, "0", incomplete + strings.TrimPrefix(network, "error: ")},
		{"other bad request", "error: login failed (400): <html>\n<body>Bad request</body>\n</html>", "0", incomplete + "login failed (400): <html> <body>Bad request</body> </html>"},
		{"not ready", "error: login failed (202): {\n  \"error\": \"Response not yet ready.\"\n}", "0", incomplete + `login failed (202): { "error": "Response not yet ready." }`},
		{"long page", "error: login failed (502): " + strings.Repeat("x", 1000), "0", incomplete + "login failed (502): " + strings.Repeat("x", 280) + "..."},
		{"password at the cut", "error: login failed (502): " + strings.Repeat("x", 275) + "fixture-password", "0", incomplete + "login failed (502): " + strings.Repeat("x", 275) + "*****..."},
		{"no error line", "Logging in https://prod.example.test as prod\nstat /home/u/.wskprops: no such file", "3", incomplete + "Logging in https://prod.example.test as prod (exit status 3)"},
		{"silent", " ", "0", incomplete + "login finished without creating a session"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opsLog := installFakeOpsSession(t)
			t.Setenv("NO_SESSION_USER", "prod")
			t.Setenv("LOGIN_OUTPUT", test.output)
			t.Setenv("LOGIN_STATUS", test.status)
			makeWorkbench(t, "demoapp")
			rec := postJSON(handlePublishRemote, `{"name":"demoapp","apihost":"https://prod.example.test","user":"prod","password":"fixture-password"}`)
			var payload map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode %q: %v", rec.Body, err)
			}
			if payload["error"] != test.want {
				t.Errorf("error\n%q\nwant\n%q", payload["error"], test.want)
			}
			if ran := readOpsLog(t, opsLog); strings.Contains(ran, "deploy") {
				t.Errorf("deployed: %s", ran)
			}
		})
	}
}

func TestShareGivesTheSessionBackToTheAppInEdit(t *testing.T) {
	installFakeOpsSession(t)
	makeWorkbench(t, "demoapp")
	makeWorkbench(t, "editapp")
	if err := writeCurrentApp("editapp"); err != nil {
		t.Fatal(err)
	}
	setDevelopmentSession(t, "editapp")
	rec := httptest.NewRecorder()
	handleSharedTree(rec, "demoapp")
	if rec.Code != http.StatusOK || !developmentSessionActive("editapp") {
		t.Fatalf("HTTP %d, session not restored: %s", rec.Code, rec.Body)
	}
}

// addSharedApps stores appsuite and billing, which share the user of their
// login, and demoapp, which imports the one of appsuite.
func addSharedApps(t *testing.T) {
	t.Helper()
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.PredefinedEnv = map[string]string{"APPSUITE__USER": "old", "BILLING__USER": "old"}
		cfg.ensureApp("appsuite").Password = "appsuite-secret"
		cfg.ensureApp("billing").Password = "billing-secret"
		cfg.ensureApp("demoapp").Development = map[string]string{"DB_USER": importRef("APPSUITE__USER")}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"appsuite", "billing"} {
		makeWorkbench(t, app)
		if err := saveSharedEnv(app, map[string]string{"<app>__USER": "<.opsdev.username>"}); err != nil {
			t.Fatal(err)
		}
	}
}

func sharedPoolValue(t *testing.T, name string) string {
	t.Helper()
	cfg, err := loadTrustantConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.PredefinedEnv[name]
}

// `ops ide login` exits 0 when its inner login fails, and the session of the
// app used before would still be there.
func TestOpsLoginForAppNeedsASession(t *testing.T) {
	installFakeOpsSession(t)
	addSharedApps(t)
	setDevelopmentSession(t, "demoapp")
	t.Setenv("NO_SESSION_USER", "appsuite")
	err := opsLoginForApp("appsuite")
	if !errors.Is(err, errNoOpsSession) || !strings.Contains(err.Error(), "ops ide login for appsuite") || !strings.Contains(err.Error(), "login failed (401)") {
		t.Errorf("error %v", err)
	} else if strings.Contains(err.Error(), "appsuite-secret") || strings.Contains(err.Error(), wskPropsPath()) {
		t.Errorf("the error has the password or the path of the session: %s", err)
	}
	if _, err := os.Stat(wskPropsPath()); !os.IsNotExist(err) {
		t.Errorf("the session of the previous app is still there: %v", err)
	}
	t.Setenv("NO_SESSION_USER", "")
	if err := opsLoginForApp("appsuite"); err != nil {
		t.Errorf("a good login failed: %s", err)
	}
	if !developmentSessionActive("appsuite") {
		t.Error("the login left another session")
	}
}

func TestShareReportsALoginWithoutASession(t *testing.T) {
	installFakeOpsSession(t)
	addSharedApps(t)
	makeWorkbench(t, "editapp")
	if err := writeCurrentApp("editapp"); err != nil {
		t.Fatal(err)
	}
	setDevelopmentSession(t, "editapp")
	t.Setenv("NO_SESSION_USER", "appsuite")

	rec := httptest.NewRecorder()
	handleShared(rec, httptest.NewRequest(http.MethodGet, "/api/shared/tree/appsuite", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "Failed to log in as appsuite") {
		t.Errorf("tree: HTTP %d: %s", rec.Code, rec.Body)
	}
	if !developmentSessionActive("editapp") {
		t.Error("the session of the app in Edit was not restored")
	}
	saved := httptest.NewRecorder()
	handleShared(saved, httptest.NewRequest(http.MethodPost, "/api/shared/appsuite",
		strings.NewReader(`{"vars":[{"name":"APPSUITE__USER","path":"opsdev.username"}]}`)))
	if saved.Code != http.StatusOK || !strings.Contains(saved.Body.String(), "the values could not be resolved: ops ide login for appsuite") {
		t.Errorf("save: HTTP %d: %s", saved.Code, saved.Body)
	}
	if strings.Contains(rec.Body.String()+saved.Body.String(), "appsuite-secret") {
		t.Error("an answer has the password")
	}
}

// The launch goes on with the values it has, and says that they may be old only
// to the app that uses them.
func TestLaunchWarnsAboutValuesItCouldNotRefresh(t *testing.T) {
	for _, test := range []struct {
		failing, launched string
		warns             bool
	}{
		{"appsuite", "demoapp", true},
		{"billing", "demoapp", false}, // it imports nothing from billing
		{"appsuite", "otherapp", false},
		{"", "demoapp", false},
	} {
		t.Run(test.failing+" for "+test.launched, func(t *testing.T) {
			installFakeOpsSession(t)
			addSharedApps(t)
			makeWorkbench(t, test.launched)
			t.Setenv("NO_SESSION_USER", test.failing)
			var logged strings.Builder
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			_, _, warning, err := prepareWorkbench(test.launched, func() {})
			if err != nil {
				t.Fatal(err)
			}
			if test.warns != strings.Contains(warning, "The values shared by appsuite could not be refreshed") || !test.warns && warning != "" {
				t.Errorf("warning %q", warning)
			}
			failed := "shared refresh from " + test.failing + " failed, keeping previous values: ops ide login for " + test.failing
			if test.failing != "" && !strings.Contains(logged.String(), failed) {
				t.Errorf("the log does not name the failed login:\n%s", logged.String())
			}
			for _, app := range []string{"appsuite", "billing"} {
				want := app
				if app == test.failing {
					want = "old"
				}
				if got := sharedPoolValue(t, strings.ToUpper(app)+"__USER"); got != want {
					t.Errorf("value of %s = %q, want %q", app, got, want)
				}
			}
			if !developmentSessionActive(test.launched) {
				t.Error("the session is not the one of the launched app")
			}
		})
	}
}

// The login of the app that shares a value failed and there is no older value: the
// launch stops at the variables, and says which login failed.
func TestLaunchNamesTheFailedLoginOfAMissingValue(t *testing.T) {
	const want = "Trustant could not log in as appsuite, which shares the value of DB_USER. Open appsuite to see why, then open demoapp again."
	reference := map[string]string{"DB_USER": importRef("APPSUITE__USER")}
	for _, test := range []struct {
		name, failing, envDist string
		development            map[string]string
		want                   string
	}{
		{"chosen before", "appsuite", "", reference, want},
		{"declared by name", "appsuite", "DB_USER=APPSUITE__USER\n", nil, want},
		{"declared by pattern", "appsuite", "DB_USER=*__USER\n", nil, want},
		{"a variable nobody shares", "appsuite", "API_KEY=\n", nil, ""},
		{"another app fails", "billing", "DB_USER=APPSUITE__USER\n", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			installFakeOpsSession(t)
			addSharedApps(t)
			writeTestFile(t, filepath.Join(makeWorkbench(t, "demoapp"), ".env.dist"), test.envDist)
			if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
				cfg.PredefinedEnv = nil
				cfg.ensureApp("demoapp").Development = test.development
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NO_SESSION_USER", test.failing)
			_, _, _, err := prepareWorkbench("demoapp", func() {})
			payload := launchErrorPayload(err)
			if names, _ := payload["missing_env"].([]string); len(names) != 1 {
				t.Fatalf("answer %v, want one missing variable", payload)
			}
			if got, _ := payload["warning"].(string); got != test.want {
				t.Errorf("warning %q, want %q", got, test.want)
			}
		})
	}
}

// makeSavedApp creates a bare repository with one commit and its workbench, and
// opens the app in Edit.
func makeSavedApp(t *testing.T, app string) (bare, workbench string) {
	t.Helper()
	bare = filepath.Join(settings.WorkspaceDir, "workspace", app)
	workbench = filepath.Join(settings.WorkbenchDir, app)
	gitRun(t, settings.WorkspaceDir, "init", "--bare", "--initial-branch=main", bare)
	gitRun(t, settings.WorkbenchDir, "clone", bare, workbench)
	gitRun(t, workbench, "config", "user.name", "Trustant Test")
	gitRun(t, workbench, "config", "user.email", "trustant@example.test")
	writeTestFile(t, filepath.Join(workbench, "README.md"), "initial\n")
	gitRun(t, workbench, "add", "-A")
	gitRun(t, workbench, "commit", "-m", "initial")
	gitRun(t, workbench, "push", "origin", "HEAD")
	if err := writeCurrentApp(app); err != nil {
		t.Fatal(err)
	}
	return bare, workbench
}

func gitStatusOf(t *testing.T, app string) (clean bool, ahead int) {
	t.Helper()
	rec := httptest.NewRecorder()
	handleGitStatus(rec, httptest.NewRequest(http.MethodGet, "/api/git/status/"+app, nil))
	var status struct {
		Clean bool `json:"clean"`
		Ahead *int `json:"ahead"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil || status.Ahead == nil {
		t.Fatalf("status = %s (%v)", rec.Body, err)
	}
	return status.Clean, *status.Ahead
}

// The assistant can commit by itself: the tree is clean, but the commit exists
// only in the temporary workbench until Commit pushes it.
func TestGitSavePushesCommitsOfACleanWorkbench(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	writeOpsConfigTree(t, productionSession)

	if clean, ahead := gitStatusOf(t, "demoapp"); !clean || ahead != 0 {
		t.Fatalf("saved workbench: clean %v, ahead %d", clean, ahead)
	}
	if rec := postJSON(handleGitSave, `{"name":"demoapp"}`); !strings.Contains(rec.Body.String(), "nothing to save") {
		t.Fatalf("save without changes: %s", rec.Body)
	}
	if got := readOpsLog(t, opsLog); got != "" {
		t.Fatalf("save without changes ran ops: %s", got)
	}

	writeTestFile(t, filepath.Join(workbench, "README.md"), "assistant\n")
	gitRun(t, workbench, "commit", "-am", "by the assistant")
	if clean, ahead := gitStatusOf(t, "demoapp"); !clean || ahead != 1 {
		t.Fatalf("unsaved commit: clean %v, ahead %d", clean, ahead)
	}
	if rec := postJSON(handleGitSave, `{"name":"demoapp"}`); !strings.Contains(rec.Body.String(), "committed and deployed successfully") {
		t.Fatalf("save of an existing commit: %s", rec.Body)
	}
	if got := strings.TrimSpace(gitRun(t, bare, "show", "main:README.md")); got != "assistant" {
		t.Fatalf("the repository holds %q", got)
	}
	if _, ahead := gitStatusOf(t, "demoapp"); ahead != 0 {
		t.Fatalf("ahead = %d after the save", ahead)
	}
	log := readOpsLog(t, opsLog)
	if !strings.HasPrefix(log, "login demoapp@http://dev.example.test\n") ||
		!strings.Contains(log, "demoapp@http://dev.example.test ide deploy\n") || strings.Contains(log, "prod") {
		t.Fatalf("save did not deploy to development:\n%s", log)
	}
}

// A deploy that cannot happen must not cost the user the commit.
func TestGitSaveKeepsTheCommitWhenTheLoginFails(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	t.Setenv("FAIL_LOGIN_USER", "demoapp")
	writeTestFile(t, filepath.Join(workbench, "README.md"), "changed\n")
	rec := postJSON(handleGitSave, `{"name":"demoapp"}`)
	if !strings.Contains(rec.Body.String(), "saved but were not deployed") || !strings.Contains(rec.Body.String(), `"saved":"true"`) {
		t.Fatalf("save = %s", rec.Body)
	}
	if got := strings.TrimSpace(gitRun(t, bare, "show", "main:README.md")); got != "changed" {
		t.Fatalf("the repository holds %q", got)
	}
	if log := readOpsLog(t, opsLog); strings.Contains(log, "deploy") {
		t.Fatalf("deployed without a session: %s", log)
	}
}

// `ops ide deploy` exits with 0 when OpenServerless refuses a function.
func TestGitSaveReportsRefusedFunctions(t *testing.T) {
	installFakeOpsSession(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	setDevelopmentSession(t, "demoapp")
	writeTestFile(t, filepath.Join(workbench, "README.md"), "changed\n")
	t.Setenv("DEPLOY_HOOK", "seq 100 120; echo 'error: bad runtime'; echo '❌ cannot deploy packages/v1/a.py'; seq 200 260")
	rec := postJSON(handleGitSave, `{"name":"demoapp"}`)
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	const want = "the changes are saved, but not every function was deployed:\n118\n119\n120\nerror: bad runtime\n❌ cannot deploy packages/v1/a.py"
	if payload["error"] != want || payload["message"] != "" || payload["saved"] != "true" {
		t.Fatalf("save = %q", payload)
	}
	if got := strings.TrimSpace(gitRun(t, bare, "show", "main:README.md")); got != "changed" {
		t.Fatalf("the repository holds %q", got)
	}
}

const (
	refusingDeploy = "echo 'error: bad runtime'; echo '❌ cannot deploy packages/v1/a.py'"
	refusedReason  = "not every function was deployed:\nerror: bad runtime\n❌ cannot deploy packages/v1/a.py"
)

func TestRevertAndDeployReportRefusedFunctions(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
		handler          http.HandlerFunc
	}{
		{"revert", `{"name":"demoapp","cmd":"checkout ."}`, "the changes are reverted, but " + refusedReason, handleGit},
		{"deploy", `{"name":"demoapp"}`, refusedReason, handleGitDeploy},
	} {
		t.Run(test.name, func(t *testing.T) {
			installFakeOpsSession(t)
			makeSavedApp(t, "demoapp")
			setDevelopmentSession(t, "demoapp")
			t.Setenv("DEPLOY_HOOK", refusingDeploy)
			rec := postJSON(test.handler, test.body)
			var payload map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode %q: %v", rec.Body, err)
			}
			if payload["error"] != test.want || payload["message"] != "" {
				t.Fatalf("%s = %q, want %q", test.name, payload, test.want)
			}
		})
	}
}

// A refused function must not keep the user out of the editor; a failed deploy does.
func TestLaunchDeployWarnsAboutRefusedFunctions(t *testing.T) {
	installFakeOpsSession(t)
	path := makeWorkbench(t, "demoapp")
	for _, test := range []struct{ hook, warning, err string }{
		{hook: "true"},
		{hook: refusingDeploy, warning: "The app is open, but " + refusedReason},
		{hook: "echo broken; exit 1", err: "ops ide deploy failed: broken\n"},
	} {
		t.Setenv("DEPLOY_HOOK", test.hook)
		warning, err := deployLaunchedApp("demoapp", path)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if warning != test.warning || got != test.err {
			t.Errorf("%s: warning %q, error %q", test.hook, warning, got)
		}
	}
}

func TestPublishReportsRefusedFunctions(t *testing.T) {
	originalLicense := settings.EnableLicense
	settings.EnableLicense = false
	t.Cleanup(func() { settings.EnableLicense = originalLicense })
	installFakeOpsSession(t)
	makeWorkbench(t, "demoapp")
	t.Setenv("DEPLOY_HOOK", refusingDeploy)
	rec := postJSON(handlePublishRemote, `{"name":"demoapp","apihost":"https://prod.example.test","user":"prod","password":"fixture-password"}`)
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	if want := "The rest of the app is published, but " + refusedReason; !strings.HasPrefix(payload["error"], want) || payload["message"] != "" {
		t.Fatalf("publish = %q, want %q", payload, want)
	}
}

// The bare branch may hold commits the workbench has never fetched.
func TestWorkbenchAheadWithADivergedRepository(t *testing.T) {
	installFakeOpsSession(t)
	bare, workbench := makeSavedApp(t, "demoapp")
	other := filepath.Join(t.TempDir(), "other")
	gitRun(t, settings.WorkbenchDir, "clone", bare, other)
	gitRun(t, other, "-c", "user.name=T", "-c", "user.email=t@example.test", "commit", "--allow-empty", "-m", "remote")
	gitRun(t, other, "push", "origin", "HEAD")
	if _, ahead := gitStatusOf(t, "demoapp"); ahead != 0 {
		t.Fatalf("a workbench that is only behind reports ahead = %d", ahead)
	}
	gitRun(t, workbench, "checkout", "-b", "feature")
	if _, ahead := gitStatusOf(t, "demoapp"); ahead != 0 {
		t.Fatalf("a new branch without commits reports ahead = %d", ahead)
	}
	gitRun(t, workbench, "commit", "--allow-empty", "-m", "local")
	if _, ahead := gitStatusOf(t, "demoapp"); ahead != 1 {
		t.Fatalf("ahead = %d, want 1", ahead)
	}
}

func TestRevertIsLimitedToTheActiveAppAndItsSession(t *testing.T) {
	opsLog := installFakeOpsSession(t)
	_, workbench := makeSavedApp(t, "demoapp")
	readme := filepath.Join(workbench, "README.md")
	writeTestFile(t, readme, "changed\n")
	writeOpsConfigTree(t, productionSession)
	const body = `{"name":"demoapp","cmd":"checkout ."}`

	if err := writeCurrentApp("otherapp"); err != nil {
		t.Fatal(err)
	}
	if rec := postJSON(handleGit, body); rec.Code != http.StatusConflict {
		t.Fatalf("revert from a stale tab: HTTP %d: %s", rec.Code, rec.Body)
	}
	if data, _ := os.ReadFile(readme); string(data) != "changed\n" {
		t.Fatalf("a refused revert changed the files: %q", data)
	}

	if err := writeCurrentApp("demoapp"); err != nil {
		t.Fatal(err)
	}
	if rec := postJSON(handleGit, body); rec.Code != http.StatusOK {
		t.Fatalf("revert: HTTP %d: %s", rec.Code, rec.Body)
	}
	if data, _ := os.ReadFile(readme); string(data) != "initial\n" {
		t.Fatalf("README after revert = %q", data)
	}
	if log := readOpsLog(t, opsLog); !strings.HasSuffix(log, "demoapp@http://dev.example.test ide deploy\n") {
		t.Fatalf("revert did not deploy to development:\n%s", log)
	}
}

// A revert whose deploy fails reports it as an error, as Commit does: the
// files are reverted but the previous deployment is still running.
func TestRevertReportsAFailedDeploy(t *testing.T) {
	installFakeOpsSession(t)
	_, workbench := makeSavedApp(t, "demoapp")
	readme := filepath.Join(workbench, "README.md")
	writeTestFile(t, readme, "changed\n")
	writeOpsConfigTree(t, productionSession)
	if err := writeCurrentApp("demoapp"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEPLOY_HOOK", "exit 1")

	rec := postJSON(handleGit, `{"name":"demoapp","cmd":"checkout ."}`)
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	if !strings.Contains(payload["error"], "reverted but were not deployed") {
		t.Fatalf("revert with a failed deploy = HTTP %d %v, want an error", rec.Code, payload)
	}
	if data, _ := os.ReadFile(readme); string(data) != "initial\n" {
		t.Fatalf("the files must still be reverted, README = %q", data)
	}
}
