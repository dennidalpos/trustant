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

// The function tools of the MCP server (spec/22-mcpserver.md). An app that is not
// open in Edit has no `ops ide devel` watcher, so a change under packages/
// deploys its function alone, with `ops ide deploy packages/<pkg>/<name>`.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/settings"
)

const (
	mcpInvokeTimeout = 60 * time.Second
	mcpMaxInvokeBody = 1 << 20
)

// ---------------------------------------------------------------------------
// Paths to actions
// ---------------------------------------------------------------------------

// An action is the slash-separated path packages/<pkg>/<name>[.ext] of its file
// or folder.

// mcpActionPart is what a package or an action file can be called. `ops ide
// deploy` pastes the path into a shell script (oplugins/ide/opsfile.yml), so
// nothing a shell reads may get there.
var mcpActionPart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]*$`)

// Extensions of a single-file action, and the files that make a folder one
// (oplugins/ide/deploy/scan.js).
var (
	mcpActionExtensions = map[string]bool{".py": true, ".js": true, ".php": true, ".go": true}
	mcpActionMains      = []string{"__main__.py", "index.js", "index.php", "main.go"}
)

func isAction(root, action string) bool {
	parts := strings.Split(action, "/")
	if len(parts) != 3 || parts[0] != "packages" || strings.HasPrefix(parts[1], ".") || strings.HasPrefix(parts[2], ".") {
		return false
	}
	target := filepath.Join(root, filepath.FromSlash(action))
	info, err := os.Lstat(target)
	if err != nil {
		return false
	}
	if !info.IsDir() {
		return info.Mode().IsRegular() && mcpActionExtensions[path.Ext(action)]
	}
	return slices.ContainsFunc(mcpActionMains, func(name string) bool {
		_, err := os.Stat(filepath.Join(target, name))
		return err == nil
	})
}

// listActions returns the actions of the app, sorted.
func listActions(root string) []string {
	actions := []string{}
	packages, _ := os.ReadDir(filepath.Join(root, "packages"))
	for _, pkg := range packages {
		if !pkg.IsDir() {
			continue
		}
		entries, _ := os.ReadDir(filepath.Join(root, "packages", pkg.Name()))
		for _, entry := range entries {
			if action := "packages/" + pkg.Name() + "/" + entry.Name(); isAction(root, action) {
				actions = append(actions, action)
			}
		}
	}
	slices.Sort(actions)
	return actions
}

// actionName is <pkg>/<name> as deployed: ops cuts at the first dot.
func actionName(action string) string {
	pkg, file, _ := strings.Cut(strings.TrimPrefix(action, "packages/"), "/")
	name, _, _ := strings.Cut(file, ".")
	return pkg + "/" + name
}

// affectedActions returns the actions among all that a change at rel concerns:
// its own, or every one of a package or of the app for a .env file or a folder.
func affectedActions(all []string, rel string) []string {
	parts := strings.Split(path.Clean(rel), "/")
	if parts[0] != "packages" {
		return nil
	}
	if parts[len(parts)-1] == ".env" && len(parts) <= 3 {
		parts = parts[:len(parts)-1]
	}
	prefix := strings.Join(parts[:min(len(parts), 3)], "/")
	affected := []string{}
	for _, action := range all {
		if action == prefix || strings.HasPrefix(action, prefix+"/") {
			affected = append(affected, action)
		}
	}
	return affected
}

// resolveActions turns a tool argument, <pkg>/<name>, packages/<pkg>/<name>.<ext>
// or a package alone, into actions of the app.
func resolveActions(root, argument string) ([]string, error) {
	wanted := strings.TrimPrefix(strings.Trim(strings.TrimSpace(argument), "/"), "packages/")
	found := []string{}
	for _, action := range listActions(root) {
		pkg, _, _ := strings.Cut(actionName(action), "/")
		if wanted == pkg || wanted == actionName(action) || "packages/"+wanted == action {
			found = append(found, action)
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no function %q under packages/: action_list shows them. A folder needs one of %s", argument, strings.Join(mcpActionMains, ", "))
	}
	return found, nil
}

// ---------------------------------------------------------------------------
// Deploy
// ---------------------------------------------------------------------------

type deployRecord struct {
	deployed time.Time
	source   time.Time // the newest source it was built from
}

// mcpDeployer remembers what this process deployed, by app and action path.
// Preparing an app deploys everything, so nothing needs to survive a restart.
type mcpDeployer struct {
	mu      sync.Mutex
	records map[string]map[string]deployRecord
}

var mcpDeploys = &mcpDeployer{records: map[string]map[string]deployRecord{}}

func (d *mcpDeployer) recordAll(app, root string) {
	d.mu.Lock()
	d.records[app] = map[string]deployRecord{}
	d.mu.Unlock()
	d.record(app, root, listActions(root)...)
}

func (d *mcpDeployer) record(app, root string, actions ...string) {
	sources := actionSourceTimes(root)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.records[app] == nil {
		d.records[app] = map[string]deployRecord{}
	}
	for _, action := range actions {
		d.records[app][action] = deployRecord{deployed: time.Now(), source: sources[action]}
	}
}

func (d *mcpDeployer) forget(app, action string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.records[app], action)
}

func (d *mcpDeployer) get(app, action string) (deployRecord, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	record, ok := d.records[app][action]
	return record, ok
}

// sourceAction is the action path a source file below packages/ belongs to.
func sourceAction(root, file string) string {
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	return strings.Join(parts[:min(len(parts), 3)], "/")
}

// actionSourceTimes is the time of the newest source of every action.
func actionSourceTimes(root string) map[string]time.Time {
	newest := map[string]time.Time{}
	for file, stamp := range readActionSources(root).files {
		if action := sourceAction(root, file); stamp.modified.After(newest[action]) {
			newest[action] = stamp.modified
		}
	}
	return newest
}

// opsRefused reports whether the output of a deploy that exited with 0 names an
// action OpenServerless did not accept (oplugins/ide/deploy/deploy.js).
func opsRefused(output string) bool { return strings.Contains(output, "❌") }

// refusedActions returns, from such an output, every refusal with the few lines
// before it, where OpenServerless gives the reason. The frontend build that
// follows can be much longer.
func refusedActions(output string) string {
	const before = 4
	lines := strings.Split(strings.TrimSpace(output), "\n")
	kept, next := []string{}, 0
	for i, line := range lines {
		if opsRefused(line) {
			kept = append(kept, lines[max(next, i-before):i+1]...)
			next = i + 1
		}
	}
	return strings.Join(kept, "\n")
}

// refusedReport is what to tell the user about the output of a deploy that exited
// with 0: the refused functions, or "" when there are none.
func refusedReport(output string) string {
	if !opsRefused(output) {
		return ""
	}
	log.Printf("ops ide deploy refused some functions, output: %s", output)
	return "not every function was deployed:\n" + refusedActions(output)
}

// runDeploy runs `ops ide deploy` with one argument in the workbench at root.
// Callers hold the runtime lifecycle lock, with the development session of the
// app open and the watcher of the app in Edit paused.
func runDeploy(root, argument string) (string, error) {
	output, err := opsIDECommand(root, "deploy", argument).CombinedOutput()
	if err == nil && opsRefused(string(output)) {
		err = errors.New("ops reported an error")
	}
	return string(output), err
}

func deployFailure(output string, err error) string {
	return err.Error() + "\n" + tailLines(output, 30)
}

// inMCPSession runs operation, which deploys or removes actions, with ops logged
// in to development as app by openSession. Then it gives the app open in Edit its
// session and watcher back.
func inMCPSession(ctx context.Context, app, root string, actions []string, openSession func(ctx context.Context, app string) error, operation func() (string, error)) (string, error) {
	if mcpPublish.publishing() {
		return "", errMCPPublishing
	}
	unlock := lockRuntimeLifecycle("MCP deploy " + app)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	watcher, err := pauseForDeploy("MCP deploy", app)
	if err != nil {
		return "", err
	}
	if err := openSession(ctx, app); err != nil {
		if warning := watcher.resumeAfterFailedLogin(app); warning != "" {
			err = fmt.Errorf("%w\n\n%s", err, warning)
		}
		return "", err
	}
	if watcher.running && watcher.app == app && mcpPendingChanges(app, root, watcher.sources, actions) {
		// ops ide deploy ends this watcher, maybe before it deployed them.
		watcher.alwaysDeploy = true
	}
	report, err := operation()
	warning := watcher.resume()
	if err != nil {
		return report, errors.New(withWarning(err.Error(), warning))
	}
	return withWarning(report, warning), nil
}

// mcpPendingChanges reports whether sources has a recent change that neither
// this operation, on actions, nor an earlier one deployed.
func mcpPendingChanges(app, root string, sources actionSources, actions []string) bool {
	since := time.Now().Add(-develChangeMargin)
	for file, stamp := range sources.files {
		action := sourceAction(root, file)
		if !stamp.modified.After(since) || slices.Contains(actions, action) {
			continue
		}
		if record, ok := mcpDeploys.get(app, action); !ok || stamp.modified.After(record.source) {
			return true
		}
	}
	return sources.unreadable
}

func checkActionNames(actions []string) error {
	for _, action := range actions {
		pkg, file, _ := strings.Cut(strings.TrimPrefix(action, "packages/"), "/")
		if !mcpActionPart.MatchString(pkg) || !mcpActionPart.MatchString(file) {
			return fmt.Errorf("%s cannot be deployed: packages and functions are named with letters, digits, _ . @ and -", action)
		}
	}
	return nil
}

func deployActions(ctx context.Context, app, root string, actions []string) (string, error) {
	if err := checkActionNames(actions); err != nil {
		return "", err
	}
	openSession := func(ctx context.Context, app string) error {
		return openDeploySession(ctx, app, "deploy again with action_deploy", selectForAccount)
	}
	return inMCPSession(ctx, app, root, actions, openSession, func() (string, error) {
		report := []string{}
		for _, action := range actions {
			if !isAction(root, action) {
				continue // deleted meanwhile
			}
			if output, err := runDeploy(root, action); err != nil {
				return strings.Join(report, "\n"), fmt.Errorf("deploying %s failed: %s", actionName(action), deployFailure(output, err))
			}
			mcpDeploys.record(app, root, action)
			report = append(report, "deployed "+actionName(action)+" at "+actionURL(app, action))
		}
		return strings.Join(report, "\n"), nil
	})
}

// undeployActions removes actions whose sources are gone. Not `ops ide undeploy
// <action>`: that task ends with `ops util clean`, which empties the whole web
// bucket of the app.
func undeployActions(ctx context.Context, app, root string, actions []string) (string, error) {
	if err := checkActionNames(actions); err != nil {
		return "", err
	}
	removed := func(action string) {
		mcpDeploys.forget(app, action)
		removeBuildZip(root, actionName(action))
	}
	report, err := inMCPSession(ctx, app, root, actions, openUndeploySession, func() (string, error) {
		report := []string{}
		for _, action := range actions {
			name := actionName(action)
			output, err := opsCommand("action", "delete", name).CombinedOutput()
			if err != nil && !strings.Contains(string(output), "does not exist") {
				return strings.Join(report, "\n"), fmt.Errorf("undeploying %s failed: %s", name, deployFailure(string(output), err))
			}
			removed(action)
			report = append(report, "undeployed "+name)
		}
		return strings.Join(report, "\n"), nil
	})
	if errors.Is(err, errNoAppAccount) {
		for _, action := range actions {
			removed(action)
		}
		return err.Error(), nil
	}
	return report, err
}

// removeBuildZip deletes the archive ops built from the folder of an action.
func removeBuildZip(root, name string) {
	confined, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer confined.Close()
	_ = confined.Remove(filepath.Join("packages", filepath.FromSlash(name)+".zip"))
}

// deployAfterChange deploys what a change of the file rel concerns. It returns
// what to report, "" for a file outside packages/.
func deployAfterChange(ctx context.Context, app, root, rel string) (string, error) {
	if !strings.HasPrefix(rel, "packages/") {
		return "", nil
	}
	actions := affectedActions(listActions(root), rel)
	if len(actions) == 0 {
		return "nothing to deploy yet: a function is packages/<pkg>/<name>.py, .js, .php or .go, or a folder with one of " + strings.Join(mcpActionMains, ", "), nil
	}
	return deployActions(ctx, app, root, actions)
}

// undeployAfterDelete is deployAfterChange for a deleted path; before are the
// actions there were.
func undeployAfterDelete(ctx context.Context, app, root, rel string, before []string) (string, error) {
	names := map[string]bool{}
	for _, action := range listActions(root) {
		names[actionName(action)] = true
	}
	gone, changed := []string{}, []string{}
	for _, action := range affectedActions(before, rel) {
		switch {
		case isAction(root, action):
			changed = append(changed, action)
		case !names[actionName(action)]: // else another file still defines it
			gone = append(gone, action)
		}
	}
	report := ""
	for _, step := range []struct {
		actions []string
		run     func(context.Context, string, string, []string) (string, error)
	}{{gone, undeployActions}, {changed, deployActions}} {
		if len(step.actions) == 0 {
			continue
		}
		text, err := step.run(ctx, app, root, step.actions)
		report = strings.TrimSpace(report + "\n" + text)
		if err != nil {
			return report, err
		}
	}
	return report, nil
}

// tailLines returns the last n lines of text.
func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// ---------------------------------------------------------------------------
// The app's OpenServerless host
// ---------------------------------------------------------------------------

// opsHost is where /api/my of app is served, as the app's vite.config.ts proxies
// it: OPS_HOST, else OPSDEV_HOST, else what `ops ide login` computes for it,
// <scheme>://<user>.<host of OPS_APIHOST>.
func opsHost(app string) (string, error) {
	env := parseEnvFile(filepath.Join(settings.WorkbenchDir, app, ".env"))
	for _, name := range []string{"OPS_HOST", "OPSDEV_HOST"} {
		if host := strings.TrimSpace(env[name]); host != "" {
			return strings.TrimRight(host, "/"), nil
		}
	}
	api, err := url.Parse(strings.TrimSpace(env["OPS_APIHOST"]))
	if err != nil || api.Host == "" {
		return "", fmt.Errorf("no OPS_APIHOST in the .env of %s", app)
	}
	user := strings.TrimSpace(env["OPS_USER"])
	if user == "" {
		user = app
	}
	return api.Scheme + "://" + strings.ToLower(user) + "." + api.Host, nil
}

func actionURL(app, action string) string {
	host, err := opsHost(app)
	if err != nil {
		host = ""
	}
	return host + "/api/my/" + actionName(action)
}

type mcpActionStatus struct {
	Action       string `json:"action"`
	Path         string `json:"path"`
	URL          string `json:"url"`
	Deployed     string `json:"deployed"`
	ChangedSince bool   `json:"changed_since"`
}

// actionStatus is what action_list and app_status say about the actions.
func actionStatus(app string) []mcpActionStatus {
	status := []mcpActionStatus{}
	root, err := mcpAppRoot(app)
	if err != nil {
		return status
	}
	sources := actionSourceTimes(root)
	for _, action := range listActions(root) {
		entry := mcpActionStatus{Action: actionName(action), Path: action, URL: actionURL(app, action), Deployed: "not since the app was prepared", ChangedSince: true}
		if record, ok := mcpDeploys.get(app, action); ok {
			entry.Deployed = record.deployed.Format(time.RFC3339)
			entry.ChangedSince = sources[action].After(record.source)
		}
		status = append(status, entry)
	}
	return status
}

// ---------------------------------------------------------------------------
// Invoke
// ---------------------------------------------------------------------------

// mcpInvokeClient calls the app's functions, and nothing a function redirects to.
var mcpInvokeClient = &http.Client{
	Timeout:       mcpInvokeTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type mcpInvokeResult struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	Location    string `json:"location,omitempty"`
	Body        string `json:"body"`
	Truncated   bool   `json:"truncated,omitempty"`
}

var mcpMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions}

func invokeAction(ctx context.Context, app string, in mcpInvokeArgs) (*mcpInvokeResult, error) {
	pkg, name, ok := strings.Cut(strings.TrimPrefix(strings.Trim(in.Action, "/"), "packages/"), "/")
	if !ok || !mcpActionPart.MatchString(pkg) || !mcpActionPart.MatchString(name) {
		return nil, fmt.Errorf("action must be <pkg>/<name>, not %q", in.Action)
	}
	method := strings.ToUpper(in.Method)
	if method == "" {
		method = http.MethodGet
		if in.Body != "" {
			method = http.MethodPost
		}
	}
	if !slices.Contains(mcpMethods, method) {
		return nil, fmt.Errorf("method must be one of %s", strings.Join(mcpMethods, ", "))
	}
	host, err := opsHost(app)
	if err != nil {
		return nil, err
	}
	target := host + "/api/my/" + actionName(pkg+"/"+name)
	if in.Query != "" {
		query, err := url.ParseQuery(strings.TrimPrefix(in.Query, "?"))
		if err != nil {
			return nil, fmt.Errorf("invalid query: %w", err)
		}
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(in.Body))
	if err != nil {
		return nil, err
	}
	if in.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := mcpInvokeClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpMaxInvokeBody+1))
	if err != nil {
		return nil, err
	}
	result := &mcpInvokeResult{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Location: resp.Header.Get("Location")}
	if len(body) > mcpMaxInvokeBody {
		body, result.Truncated = body[:mcpMaxInvokeBody], true
	}
	result.Body = strings.ToValidUTF8(string(body), "\uFFFD")
	return result, nil
}

// ---------------------------------------------------------------------------
// Tools
// ---------------------------------------------------------------------------

type mcpActionArgs struct {
	Action string `json:"action" jsonschema:"the function as <pkg>/<name> or packages/<pkg>/<name>.<ext>; a package name alone deploys the whole package"`
}

type mcpInvokeArgs struct {
	Action string `json:"action" jsonschema:"the function as <pkg>/<name>"`
	Method string `json:"method,omitempty" jsonschema:"HTTP method (default GET, POST when a body is given)"`
	Query  string `json:"query,omitempty" jsonschema:"query string such as name=Ada&limit=3"`
	Body   string `json:"body,omitempty" jsonschema:"request body (JSON text, sent as application/json)"`
}

func registerMCPActionTools(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "action_list", Annotations: mcpReadOnlyTool(),
		Description: "List the current app's functions (actions) with their URL, the time of their last deploy and whether the source changed since."},
		func(ctx context.Context, _ mcpNoArgs) (any, error) {
			return withMCPApp(ctx, func(app, _ string) (any, error) {
				return map[string]any{"actions": actionStatus(app)}, nil
			})
		})

	addMCPTool(server, &mcp.Tool{Name: "action_deploy",
		Description: "Deploy one function (action) of the current app, or a whole package. files_write under packages/ already does this; use it after writes with deploy:false."},
		func(ctx context.Context, in mcpActionArgs) (any, error) {
			return withMCPApp(ctx, func(app, root string) (any, error) {
				actions, err := resolveActions(root, in.Action)
				if err != nil {
					return nil, err
				}
				report, err := deployActions(ctx, app, root, actions)
				if err != nil && report != "" {
					err = fmt.Errorf("%s\n%w", report, err)
				}
				return report, err
			})
		})

	addMCPTool(server, &mcp.Tool{Name: "action_invoke",
		Description: "Call a deployed function of the current app over HTTP (<ops_host>/api/my/<pkg>/<name>) and return its status and body, to test it without the frontend."},
		func(ctx context.Context, in mcpInvokeArgs) (any, error) {
			return withMCPApp(ctx, func(app, _ string) (any, error) { return invokeAction(ctx, app, in) })
		})
}
