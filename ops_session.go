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
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
)

// launchError is a failed launch step; payload is the JSON object the launch API
// answers with.
type launchError struct {
	payload map[string]interface{}
}

func (e *launchError) Error() string { return fmt.Sprint(e.payload["error"]) }

func launchFailure(message string) error {
	return &launchError{payload: map[string]interface{}{"error": message}}
}

func launchFailuref(format string, args ...interface{}) error {
	return launchFailure(fmt.Sprintf(format, args...))
}

// launchErrorPayload is what the launch API answers for err.
func launchErrorPayload(err error) map[string]interface{} {
	var failed *launchError
	if errors.As(err, &failed) {
		return failed.payload
	}
	return map[string]interface{}{"error": err.Error()}
}

// wskPropsPath is the OpenWhisk properties file written by `ops -login`, the
// first thing `ops ide deploy` requires. WSK_CONFIG_FILE overrides the default.
func wskPropsPath() string {
	if p := os.Getenv("WSK_CONFIG_FILE"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".wskprops")
}

// wskPropsHasSession reports whether the properties file carries both APIHOST
// and AUTH.
func wskPropsHasSession(data []byte) bool {
	var host, auth bool
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		switch strings.TrimSpace(key) {
		case "APIHOST":
			host = true
		case "AUTH":
			auth = true
		}
	}
	return host && auth
}

// removeOpsConfig deletes ~/.ops/config.json. A missing file is success.
//
// This runs before EVERY ops ide login. The command merges into that single
// global file rather than replacing it, so blocks written by a previous login
// for a different app survive and are indistinguishable from the current app's.
// That is not cosmetic: a path picked under a stale block resolves on the
// machine that authored the .env.shared and resolves to nothing on a fresh
// installation, producing a declaration that works for its author and nobody
// else. The same file drives MCP generation and shared-variable resolution, so a
// stale block is a wrong service binding.
//
// Consequence: a failed login now leaves NO config rather than a stale one.
// That is the safer failure — nothing reads a wrong binding — but it means a
// failed restore leaves the file absent until the next login.
func removeOpsConfig() {
	path := opsconfig.Path()
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("Warning: failed to remove %s before ops ide login: %s", path, err)
	}
}

// opsConfigTree reads ~/.ops/config.json as generic JSON for the picker.
//
// Deliberately NOT redacted: the picker exists precisely so the user can see
// and choose secrets, in a local file they already own. The UI masks them on
// screen instead. The auth block is excluded — it is credentials for the CLI
// itself, never something an app shares.
func opsConfigTree() (map[string]interface{}, error) {
	path := opsconfig.Path()
	if path == "" {
		return map[string]interface{}{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]interface{}{}, nil
		}
		return nil, err
	}
	var tree map[string]interface{}
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	delete(tree, "auth")
	return tree, nil
}

// lookupOpsPath resolves a dot-path to a leaf. Only string/number/bool leaves
// are shareable: an object node is a group of secrets, not a value, and
// stringifying one would put a JSON blob into an env var.
func lookupOpsPath(tree map[string]interface{}, path string) (string, bool) {
	segments := strings.Split(path, ".")
	var node interface{} = tree
	for _, segment := range segments {
		obj, ok := node.(map[string]interface{})
		if !ok {
			return "", false
		}
		node, ok = obj[segment]
		if !ok {
			return "", false
		}
	}
	switch v := node.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		// 'f' with precision -1 so a port is 5432, not 5432.000000.
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

// maskSecret hides secret in text that reaches the user or the log: nothing
// guarantees that a command, or the server it calls, does not repeat it.
func maskSecret(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "********")
}

// errNoOpsSession is a login that ended well and left no session.
var errNoOpsSession = errors.New("login finished without creating a session")

// openOpsSession runs login, which must run `ops ide login` in any mode, and
// verifies that it left a session: the command exits 0 even when its inner login
// fails. What an earlier login left is removed first, so the session of another
// app cannot pass for this one and no stale service block survives in the
// global ~/.ops/config.json, which the command merges into.
func openOpsSession(login func() error) error {
	path := wskPropsPath()
	if path != "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("Warning: failed to remove %s before ops ide login: %s", path, err)
		}
	}
	removeOpsConfig()
	if err := login(); err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	if data, err := os.ReadFile(path); err != nil || !wskPropsHasSession(data) {
		// Only in the log: the path on the server says nothing to the user.
		log.Printf("ops ide login left no session: %s has no APIHOST/AUTH", path)
		return errNoOpsSession
	}
	return nil
}

// loginUserWait bounds how long a login waits for the operator to finish
// creating a user; loginUserRetry is the pause between attempts. Variables so
// tests can shorten them.
var (
	loginUserWait  = 5 * time.Minute
	loginUserRetry = 10 * time.Second
)

// errOpsUserNotReady is a login of a user that opsUserNotReady reports.
var errOpsUserNotReady = errors.New("not ready")

// opsUserNotReady reports whether the login output says the user does not exist
// yet: `ops admin adduser` only creates the whiskuser resource, and the
// operator may still be provisioning it, notably right after a deploy.
func opsUserNotReady(output []byte, user string) bool {
	return strings.Contains(string(output), "no user "+user+" found")
}

// opsLoginPending reports whether the login action did not answer in time: the
// controller turns a blocking call that outlives its wait into 202 "Response
// not yet ready". It happens while the cluster is starting action pods slowly,
// notably right after a deploy (#260), and a later attempt succeeds.
func opsLoginPending(output []byte) bool {
	return strings.Contains(string(output), "Response not yet ready")
}

// runOpsIDELogin runs `ops ide login` in dir and verifies that it left a
// session (openOpsSession). While the user is not ready yet, or the login action
// has not answered in time (opsLoginPending), the login is repeated for up to
// loginUserWait, calling onWait with pending set for the second case before each
// pause; a nil onWait means the caller cannot show the wait, so it fails at
// once. A login that otherwise succeeded only in appearance is retried once; if
// it still left no session the error says so, instead of the deploy failing
// later with "please run ops ide login first". The returned output is for the user
// and the log: the password of dir/.env is masked in it.
func runOpsIDELogin(dir, user string, onWait func(pending bool)) ([]byte, error) {
	deadline := time.Now().Add(loginUserWait)
	password := parseEnvFile(filepath.Join(dir, ".env"))["OPS_PASSWORD"]
	for attempt := 1; ; {
		var output []byte
		err := openOpsSession(func() (err error) {
			output, err = opsIDECommand(dir, "login").CombinedOutput()
			return err
		})
		notReady, pending := opsUserNotReady(output, user), opsLoginPending(output)
		output = []byte(maskSecret(string(output), password))
		if err == nil {
			return output, nil
		}
		if notReady || pending {
			what := fmt.Errorf("user %s is %w", user, errOpsUserNotReady)
			if pending {
				what = errors.New("the login action did not answer in time")
			}
			if onWait == nil {
				return output, what
			}
			if !time.Now().Before(deadline) {
				return output, fmt.Errorf("%w, still after %s", what, loginUserWait)
			}
			log.Printf("ops ide login for %s: %s, retrying in %s", user, what, loginUserRetry)
			onWait(pending)
			time.Sleep(loginUserRetry)
			continue
		}
		if !errors.Is(err, errNoOpsSession) {
			return output, err
		}
		log.Printf("ops ide login for %s, attempt %d: %s, output: %s", user, attempt, err, string(output))
		if attempt == 2 {
			return output, err
		}
		attempt++
	}
}

// logOpsServiceBlocks reports which service blocks are present in
// ~/.ops/config.json after `ops ide login`. The MCP servers and CLI wrappers are
// generated only for present blocks (see buildMCPFromOpsConfig), so a missing
// block here is the root cause of a skipped/empty MCP server. Purely diagnostic.
func logOpsServiceBlocks(app string) {
	cfg, err := opsconfig.Load()
	if err != nil {
		log.Printf("Warning: could not read ~/.ops/config.json for %s after login: %s", app, err)
		return
	}
	for _, s := range []struct {
		name    string
		present bool
	}{
		{"s3", cfg.S3.Host != ""},
		{"postgres", cfg.Postgres.Database != ""},
		{"redis", cfg.Redis.URL != "" || cfg.Redis.Port != 0},
		{"milvus", cfg.Milvus.Host != ""},
	} {
		if s.present {
			log.Printf("  - service %q configured for %s; MCP server will be generated", s.name, app)
		} else {
			log.Printf("  - service %q absent from ~/.ops/config.json for %s; MCP server will be skipped", s.name, app)
		}
	}
}

// opsUserPattern is an OpenServerless user name: a DNS label (the user is the
// first label of its apps' hostnames), so lowercase letters, digits and '-'.
var opsUserPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func checkOpsUser(user string) error {
	if !opsUserPattern.MatchString(user) {
		return fmt.Errorf("invalid user %q: use lowercase letters, digits and '-'", user)
	}
	return nil
}

// addOpsUser creates an OpenServerless user with every service enabled. The
// password travels in OPS_ADMIN_PASSWORD so it is not visible in the process
// list. The tasks in oplugins/ read it (OPS_ROOT, see ops_command.go). The output
// is for the user and the log: kubectl can repeat the resource it refuses, so the
// password is masked.
func addOpsUser(name, email, password string) ([]byte, error) {
	cmd := opsCommand("admin", "adduser", name, email, "--all")
	cmd.Env = append(os.Environ(), "OPS_ADMIN_PASSWORD="+password)
	output, err := cmd.CombinedOutput()
	return []byte(maskSecret(string(output), password)), err
}

// userCheckTimeout bounds the question to the cluster in checkNameIsFree: the
// user is waiting, and a cluster that does not answer must not hold the request.
// A variable so tests can shorten it.
var userCheckTimeout = 30 * time.Second

// openServerlessUserExists tells a user that is not there (false, nil) from a
// cluster that cannot be asked (an error).
func openServerlessUserExists(ctx context.Context, app string) (bool, error) {
	found, err := clusterResources(ctx, "wsku/"+app)
	return len(found) > 0, err
}

// clusterResources returns the names of the given resources (type/name) that are on
// the cluster, as kubectl prints them: with the whole type.
func clusterResources(ctx context.Context, resources ...string) ([]string, error) {
	args := append([]string{"util", "kubectl", "--", "get"}, resources...)
	probe := exec.CommandContext(ctx, "ops", append(args, "--ignore-not-found", "-o", "name")...)
	probe.WaitDelay = time.Second // a kubectl that outlives a stopped ops keeps the pipe open
	output, err := probe.Output()
	if err != nil {
		return nil, fmt.Errorf("check OpenServerless user: %w", err)
	}
	return strings.Fields(string(output)), nil
}

// checkOpenServerlessUser is openServerlessUserExists within userCheckTimeout. The
// log says why the cluster could not be asked.
func checkOpenServerlessUser(ctx context.Context, app string) (bool, error) {
	found, err := checkAccountResources(ctx, app, "wsku/"+app)
	return len(found) > 0, err
}

func checkAccountResources(ctx context.Context, app string, resources ...string) ([]string, error) {
	checkCtx, cancel := context.WithTimeout(ctx, timeouts.Scaled(userCheckTimeout))
	defer cancel()
	found, err := clusterResources(checkCtx, resources...)
	if err != nil {
		log.Printf("Could not check the account of %s: %s (%v), output: %s", app, err, checkCtx.Err(), commandStderr(err))
	}
	return found, err
}

// accountIngresses are the ingresses of an account, its web address, after the name
// of the user: see oplugins/admin/ingress.
var accountIngresses = []string{"-my-streamer-web-ingress", "-my-streamer-action-ingress", "-my-s3-ingress"}

// checkWholeAccount is checkOpenServerlessUser for what needs the whole account.
// `ops admin adduser` creates the user first and its ingresses last, so one that
// failed in between left an account without a web address: they are created here. A
// failure is only logged, because the app works without them, and the next check
// tries again.
func checkWholeAccount(ctx context.Context, app string) (bool, error) {
	resources := []string{"wsku/" + app}
	for _, suffix := range accountIngresses {
		resources = append(resources, "ingress/"+app+suffix)
	}
	found, err := checkAccountResources(ctx, app, resources...)
	if err != nil {
		return false, err
	}
	exists, ingresses := false, 0
	for _, name := range found {
		if strings.HasPrefix(name, "ingress") {
			ingresses++
		} else {
			exists = true
		}
	}
	if exists && ingresses < len(accountIngresses) {
		log.Printf("The account of %s has no complete web address, creating it...", app)
		if output, err := opsCommand("admin", "ingress", "deploy", "U="+app).CombinedOutput(); err != nil {
			log.Printf("Warning: failed to create the web address of %s: %s, output: %s", app, err, string(output))
		}
	}
	return exists, nil
}

// clusterAccessDenied reports whether err is a kubectl that the cluster answered and
// refused: no permission, or credentials it does not accept, expired ones included.
func clusterAccessDenied(err error) bool {
	output := commandStderr(err)
	return slices.ContainsFunc([]string{
		"(Forbidden)", "(Unauthorized)", "asked for the client to provide credentials",
		"tls: expired certificate", // the client certificate, refused by the server
	}, func(refusal string) bool { return strings.Contains(output, refusal) })
}

// ensureAppAccount makes sure the OpenServerless user of app exists and that the
// stored password is the one of that user. Only an answer of the cluster that the
// user is not there creates it. ctx is the one of openAccountSession.
// Callers must hold the runtime lifecycle lock.
func ensureAppAccount(ctx context.Context, app, workbenchPath string, cfg *trustantConfig) error {
	exists, err := checkWholeAccount(ctx, app)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return launchFailure(accountUnchecked(app, "open the app again", err))
	}
	if !exists {
		return createAppAccount(app, workbenchPath, cfg)
	}
	output, err := opsCommand("util", "kubeget", "whiskuser/"+app, ".spec.password").Output()
	if err != nil {
		log.Printf("Could not read the password of the account of %s: %s, output: %s", app, err, commandStderr(err))
		return launchFailure(accountUnchecked(app, "open the app again", err))
	}
	if password := strings.TrimSpace(string(output)); password != "" {
		storeAccountPassword(app, password, cfg)
	}
	return nil
}

// errAddUser is a failed `ops admin adduser`, which can have created the user.
var errAddUser = errors.New("Failed to create user")

// createAppAccount creates the OpenServerless user of app with the password from
// the workbench .env (OPS_PASSWORD), or with the stored one if .env has none. The
// operator finishes the user later. The new user has new credentials, so a session
// of the previous one, which would still look valid, is dropped.
// Callers must hold the runtime lifecycle lock.
func createAppAccount(app, workbenchPath string, cfg *trustantConfig) error {
	password := parseEnvFile(filepath.Join(workbenchPath, ".env"))["OPS_PASSWORD"]
	if password == "" && cfg.Apps[app] != nil {
		password = cfg.Apps[app].Password
	}
	if password == "" {
		return launchFailure("No password in .env or config for user " + app + ", cannot recreate")
	}
	if developmentSessionActive(app) {
		removeOpsConfig()
	}
	// Before the creation, which can fail after it made the user: the configuration
	// must have the password of the user in any case.
	storeAccountPassword(app, password, cfg)
	log.Printf("User %s not found, creating with password from .env...", app)
	if output, err := addOpsUser(app, app+"@n7s.co", password); err != nil {
		log.Printf("Failed to create user %s: %s, output: %s", app, err, string(output))
		return fmt.Errorf("%w: %s", errAddUser, string(output))
	}
	log.Printf("User %s created successfully", app)
	return nil
}

// storeAccountPassword stores the password of the user of app on the cluster, when
// the configuration has another one, and writes it in the environment files.
func storeAccountPassword(app, password string, cfg *trustantConfig) {
	if cfg.Apps[app] != nil && cfg.Apps[app].Password == password {
		return
	}
	log.Printf("Password mismatch for %s, updating stored password", app)
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		wsCfg.ensureApp(app).Password = password
		return nil
	}); err != nil {
		log.Printf("Warning: failed to update stored password: %s", err)
	} else if err := generateAppEnvFiles(app); err != nil {
		log.Printf("Warning: failed to regenerate .env after password update: %s", err)
	}
}

// accountUnchecked tells the user that the cluster could not be asked for the
// account of app, because of err, and what to do once it can.
func accountUnchecked(app, retry string, err error) string {
	if clusterAccessDenied(err) {
		return fmt.Sprintf("the cluster denied access, so the account of %s could not be checked. Check the kubeconfig of Trustant, which may have expired, then %s", app, retry)
	}
	return fmt.Sprintf("the cluster did not answer, so the account of %s could not be checked. When it answers, %s", app, retry)
}

// accountNotCreated is the answer to a deploy whose createAppAccount failed with
// err. If the account is there all the same, the next deploy would find it and leave
// the old service passwords in .mcp.json: only reopen writes the new ones.
func accountNotCreated(ctx context.Context, app, reopen string, err error) error {
	failure := fmt.Errorf("the account of %s is missing on the cluster: %w", app, err)
	if !errors.Is(err, errAddUser) {
		return failure
	}
	exists, checkErr := checkOpenServerlessUser(ctx, app)
	switch {
	case checkErr != nil:
		return fmt.Errorf("%s\n\nThe cluster did not say whether the account is there now. %s", strings.TrimSpace(failure.Error()), reopen)
	case exists:
		return fmt.Errorf("the account of %s was missing on the cluster. It is there now, but its creation ended with an error. %s\n\n%w", app, reopen, err)
	}
	return failure
}

// opsLoginForApp logs in as one app. generateAppEnvFiles writes the
// OPS_APIHOST/OPS_USER/OPS_PASSWORD the command reads from the workbench .env,
// exactly as the launch and publish paths do. It is the full generator, shared
// values included: the files it writes are the ones the app keeps, and the
// Share dialog and every launch run this, so a pool-less variant here left
// .env and .env.production stripped of their imports.
//
// A login that leaves no session is an error, whatever its exit status. Unlike
// runOpsIDELogin it neither waits nor retries: a launch logs in as every
// producing app in turn.
//
// Callers must hold the runtime lifecycle lock: this rewrites the single global
// ~/.ops/config.json, so running it while another app's launch is mid-flight
// would hand that launch the wrong service bindings.
func opsLoginForApp(app string) error {
	if app == "" {
		return nil
	}
	workbenchPath := filepath.Join(settings.WorkbenchDir, app)
	if _, err := os.Stat(workbenchPath); err != nil {
		return fmt.Errorf("no workbench for %s", app)
	}
	if err := generateAppEnvFiles(app); err != nil {
		return fmt.Errorf("generate env for %s: %w", app, err)
	}
	var output []byte
	if err := openOpsSession(func() (err error) {
		output, err = opsIDECommand(workbenchPath, "login").CombinedOutput()
		return err
	}); err != nil {
		password := parseEnvFile(filepath.Join(workbenchPath, ".env"))["OPS_PASSWORD"]
		return fmt.Errorf("ops ide login for %s: %w: %s", app, err, maskSecret(strings.TrimSpace(string(output)), password))
	}
	return nil
}

// developmentSessionActive reports whether the global ops session is already
// the one app's development deploys need. `ops ide login` records its target in
// ~/.ops/config.json even when its inner login failed and left the previous
// credentials in the properties file, so both must name the development host.
// Anything unexpected only means one more login.
func developmentSessionActive(app string) bool {
	tree, err := opsConfigTree()
	if err != nil {
		return false
	}
	user, _ := lookupOpsPath(tree, "opsdev.username")
	host, _ := lookupOpsPath(tree, "opsdev.apihost")
	if user != app || sharedHostKey(host) != sharedHostKey(developmentAPIHost()) {
		return false
	}
	props, err := os.ReadFile(wskPropsPath())
	return err == nil && wskPropsHasSession(props) &&
		sharedHostKey(parseEnvFile(wskPropsPath())["APIHOST"]) == sharedHostKey(developmentAPIHost())
}

// ensureDevelopmentLogin makes the global ops session the development session
// of app. It must run before every `ops ide deploy` and `ops ide undeploy` that
// does not follow its own login: those commands act on whatever session was
// opened last, which after a publish is the production cluster and after
// another app's launch or Share dialog is that app's namespace.
//
// A session that already matches is kept. The .env files are rewritten only
// when they do not carry the development login, because Vite restarts on every
// change to them.
//
// Callers must hold the runtime lifecycle lock.
func ensureDevelopmentLogin(app string) error {
	if developmentSessionActive(app) {
		return nil
	}
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		return err
	}
	cfg, err := loadTrustantConfig()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	password := ""
	if cfg.Apps[app] != nil {
		password = cfg.Apps[app].Password
	}
	env := parseEnvFile(filepath.Join(workbenchPath, ".env"))
	if env["OPS_USER"] != app || env["OPS_APIHOST"] != developmentAPIHost() || env["OPS_PASSWORD"] != password {
		if err := generateAppEnvFiles(app); err != nil {
			return fmt.Errorf("generate env for %s: %w", app, err)
		}
	}
	output, err := runOpsIDELogin(workbenchPath, app, nil)
	if err != nil {
		// Leave no half-open session: the next deploy must log in again.
		removeOpsConfig()
		log.Printf("ops ide login for %s failed: %s, output: %s", app, err, string(output))
		return fmt.Errorf("development login for %s failed: %w: %s", app, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// restoreCurrentDevelopmentLogin gives the session back to the app open in Edit
// after a publish or a login as another app. Without an open app there is
// nothing to restore: every later deploy logs in for itself.
// Callers must hold the runtime lifecycle lock.
func restoreCurrentDevelopmentLogin() error {
	current, err := readCurrentApp()
	if err != nil || !apprepo.NamePattern.MatchString(current) {
		return nil
	}
	if err := ensureDevelopmentLogin(current); err != nil {
		log.Printf("Warning: failed to restore the ops login of %s: %s", current, err)
		return err
	}
	return nil
}

// retryWithRedeploy deploys the whole app again after a refusal. Commit does not: it
// finds nothing left to save.
const retryWithRedeploy = "open the app and run Utils > Redeploy"

// What to do after the account was created again. It has new service credentials,
// which only a full launch, or the MCP preparation of an app that is not open in
// Edit, writes in .mcp.json, the command line tools and the saved services. Both
// wait for the account.
const (
	reopenForAccount = "If the app is open, leave it with Back. Then click Edit in the application list: it waits for the account and deploys the app"
	selectForAccount = "Call app_select with this app: it waits for the account and deploys the functions. If the app is open in the web UI, the user must leave it with Back first"
)

// openAccountSession is ensureDevelopmentLogin for a command of the user, after
// checking that the account of app is there: a cluster made again under a kept
// workspace has no accounts, while the session of the app still looks valid. retry
// is the advice when the cluster does not answer, pending the one while the operator
// is still creating the account, and missing answers when there is none. check is
// checkWholeAccount, or checkOpenServerlessUser for what creates nothing.
//
// ctx ends only the question to the cluster, never the creation of the account, the
// login or what the caller does next. The web handlers pass context.Background(): a
// browser that closes does not stop the work it asked for.
// Callers must hold the runtime lifecycle lock.
func openAccountSession(ctx context.Context, app, retry, pending string, check func(context.Context, string) (bool, error), missing func() error) error {
	exists, err := check(ctx, app)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New(accountUnchecked(app, retry, err))
	}
	if !exists {
		return missing()
	}
	err = ensureDevelopmentLogin(app)
	if errors.Is(err, errOpsUserNotReady) {
		return fmt.Errorf("the account of %s is still being created. %s", app, pending)
	}
	return err
}

// openDeploySession is openAccountSession for a deploy. A missing account is created
// and the answer is an error at once: the operator needs minutes to finish it, and
// the callers hold the lock. reopen tells the user how to go on with a new account.
func openDeploySession(ctx context.Context, app, retry, reopen string) error {
	return openAccountSession(ctx, app, retry, reopen, checkWholeAccount, func() error {
		workbenchPath, err := canonicalWorkbenchPath(app)
		if err != nil {
			return err
		}
		cfg, err := loadTrustantConfig()
		if err != nil {
			return fmt.Errorf("load configuration: %w", err)
		}
		if err := createAppAccount(app, workbenchPath, cfg); err != nil {
			return accountNotCreated(ctx, app, reopen, err)
		}
		return fmt.Errorf("the account of %s was missing on the cluster and has been created again. %s", app, reopen)
	})
}

// errNoAppAccount is an account that is not there, for what only removes.
var errNoAppAccount = errors.New("there is nothing to remove")

// openUndeploySession is openAccountSession for an operation that removes what is
// deployed: a missing account is errNoAppAccount, and nothing is created.
func openUndeploySession(ctx context.Context, app string) error {
	return openAccountSession(ctx, app, "try again", "Wait a few minutes, then try again", checkOpenServerlessUser, func() error {
		return fmt.Errorf("the account of %s does not exist on the cluster: %w", app, errNoAppAccount)
	})
}

// loginLaunchedApp logs ops in as app and refreshes its environment files.
// waiting is runOpsIDELogin's onWait. Callers must hold the runtime lifecycle lock
// and have stopped whatever deploys with the global ops session.
func loginLaunchedApp(app, workbenchPath string, waiting func(pending bool)) error {
	// Run ops ide login (always, even when reusing workbench)
	log.Printf("Running ops ide login for %s...", app)
	// ops ide login merges into the single global ~/.ops/config.json, so a
	// previous app's service blocks would survive and be indistinguishable from
	// this app's — a wrong service binding, not noise. See removeOpsConfig.
	removeOpsConfig()
	if output, err := runOpsIDELogin(workbenchPath, app, waiting); err != nil {
		log.Printf("ops ide login for %s failed: %s, output: %s", app, err, string(output))
		message := fmt.Sprintf("ops ide login failed: %s", string(output))
		if errors.Is(err, errOpsUserNotReady) {
			message = fmt.Sprintf("The account for %s is still being created. Wait a few minutes, then open the app again.", app)
		} else if opsLoginPending(output) {
			message = "Trustant Serverless did not answer the login in time. Wait a few minutes, then open the app again."
		}
		return launchFailure(message)
	}
	log.Printf("ops ide login for %s completed successfully", app)

	// ops ide login (re)writes ~/.ops/config.json with the app user's service
	// bindings. The project MCP generation below reads that file, so log
	// which service blocks landed — a missing block here is exactly why an MCP
	// server would be skipped or misconfigured (spec/4-launch.md).
	logOpsServiceBlocks(app)
	if err := generateAppEnvFiles(app); err != nil {
		log.Printf("Warning: failed to regenerate .env after ops ide login: %s", err)
	}
	return nil
}
