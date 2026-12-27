package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/timeouts"
	"github.com/trustant/trustant/internal/workfiles"
)

// Bounds for ops commands. Most run while the runtime lifecycle lock is held,
// so one that hangs (a cluster that stops answering, a login waiting forever)
// would block every launch, Save and Revert until the server restarts. The
// limits are generous: they only end commands that are stuck.
var (
	opsDeployTimeout  = 30 * time.Minute // ops ide deploy / undeploy
	opsCommandTimeout = 5 * time.Minute  // clean, login and the other ops calls
)

// opsWaitDelay bounds the wait for the output pipes once ops has exited or
// been killed: a child it started may keep them open.
const opsWaitDelay = 10 * time.Second

// opsIDETimeout is the limit for `ops ide <subcommand>`; zero means none.
func opsIDETimeout(subcommand string) time.Duration {
	switch subcommand {
	case "devel":
		// The watcher runs for as long as the app is in edit.
		return 0
	case "deploy", "undeploy":
		return timeouts.Scaled(opsDeployTimeout)
	default:
		return timeouts.Scaled(opsCommandTimeout)
	}
}

// boundedCommand is exec.Command with a deadline (none when timeout is zero).
//
// WHY the cancel function is dropped: callers run the command themselves, so
// there is no point after it to release the context at; its own deadline
// releases it, and until then it is only a timer.
func boundedCommand(timeout time.Duration, name string, args ...string) *exec.Cmd {
	if timeout <= 0 {
		return exec.Command(name, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	_ = cancel
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = opsWaitDelay
	return cmd
}

// opsCommand is a bounded `ops <args>` outside `ops ide`.
func opsCommand(args ...string) *exec.Cmd {
	return boundedCommand(timeouts.Scaled(opsCommandTimeout), "ops", args...)
}

// opsIDECommand builds `ops ide <args>` for the app in workbenchPath, with the
// variables of the app in its environment.
//
// WHY the environment and not just .env: no way of writing a value in .env is
// read alike by every program. ops expands `$NAME` and `{{...}}`, cuts at ` #`
// and drops quotes, and Vite and Bun do the same in other ways. A variable that
// is already set is left alone by all of them, so this is the only form in which
// a secret arrives unchanged. TRUSTANT_ENV_PASSED tells the tasks to skip .env and
// .env.<mode>: ops fails on some quotes and on `{{` even when it does not need the
// value. See spec/2a-config.md.
//
// The workbench is set as the working directory instead of being interpolated
// into a `sh -c "cd ..."` string, so no path character can reach a shell.
//
// `ops` runs the tasks in oplugins/: run.sh and the image set OPS_ROOT.
func opsIDECommand(workbenchPath string, args ...string) *exec.Cmd {
	cmd := boundedCommand(opsIDETimeout(args[0]), "ops", append([]string{"ide"}, args...)...)
	cmd.Dir = workbenchPath
	if args[0] == "login" {
		// The service credentials are what the login is about to fetch.
		cmd.Env = envsafe.WithoutAuthEnvironment(os.Environ())
	} else {
		cmd.Env = appServiceRuntimeEnv(os.Environ())
	}
	dev, prod, err := appEnvValues(filepath.Base(workbenchPath))
	if err != nil {
		log.Printf("Warning: ops ide %s reads the variables from .env only: %s", args[0], err)
		return cmd
	}
	// ops reads .env.<mode>, then packages/.env (not for a login), then .env, and
	// the first that has a name wins. `devel` has no mode and reads .env first.
	var packages map[string]string
	if args[0] != "login" {
		packages = parseEnvFile(filepath.Join(workbenchPath, "packages", ".env"))
	}
	// What the server inherited must not hide a value the app defines there.
	cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
		_, set := packages[envsafe.EnvName(entry)]
		return set && !opsOwnsEnv(envsafe.EnvName(entry))
	})
	values := make(map[string]string)
	for name, value := range dev {
		if _, set := packages[name]; !set || args[0] == "devel" {
			values[name] = value
		}
	}
	if slices.Contains(args, "--mode=production") {
		maps.Copy(values, prod)
	}
	for name, value := range values {
		if !opsOwnsEnv(name) {
			cmd.Env = envsafe.SetEnvValue(cmd.Env, name, value)
		}
	}
	cmd.Env = envsafe.SetEnvValue(cmd.Env, "TRUSTANT_ENV_PASSED", "1")
	return cmd
}

// opsOwnsEnv reports the variables the app must not replace: those that select
// the program, the tasks or the state of ops (the app's OPS_REPO, for example,
// names its own repository, while ops means the one of the tasks), and the service
// bindings no app may set (the legacy MONGODB_URI, see isServiceRuntimeEnvKey).
func opsOwnsEnv(name string) bool {
	if isServiceRuntimeEnvKey(name) {
		return true
	}
	switch name {
	case "PATH", "HOME", "OPS", "OPS_BIN", "OPS_BRANCH", "OPS_CMD", "OPS_HOME", "OPS_PWD", "OPS_REPO",
		"OPS_ROOT", "OPS_ROOT_PLUGIN", "OPS_TASKS", "OPS_TMP", "OPS_TOOLS", "OPS_VERSION":
		return true
	}
	return false
}

// appServiceRuntimeEnv is the environment of the assistant, the watcher and
// the ops commands of an app. They run model-driven code: the login secrets of
// this server must not be in their environment. Trustant never uses MongoDB
// (ported from upstream trustant/trustant#230), so no MONGODB_URI is added any
// more; the service credentials reach the agent only through the generated MCP
// servers.
func appServiceRuntimeEnv(base []string) []string {
	return envsafe.WithoutAuthEnvironment(base)
}

// appendEnvironmentOverrides removes inherited/application values for the
// supplied keys before appending the host-owned values. This keeps managed
// notebook settings authoritative even if a stale process or app env carries
// variables with the same names.
func appendEnvironmentOverrides(base []string, overrides ...string) []string {
	keys := make(map[string]struct{}, len(overrides))
	for _, entry := range overrides {
		if key, _, ok := strings.Cut(entry, "="); ok {
			keys[key] = struct{}{}
		}
	}
	filtered := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := keys[key]; replaced {
				continue
			}
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, overrides...)
}

// commandStderr is what the command that ended with err, run with Output, wrote to
// its standard error. It is for the log, not for the user.
func commandStderr(err error) string {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return ""
	}
	return strings.TrimSpace(string(exit.Stderr))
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

// Folders of the app root that never change the page.
var notFrontend = map[string]bool{"packages": true, "node_modules": true}

// besideFrontend reports whether an entry of the app root is no source of the
// page: documents, and dot files but .env. Trustant writes some at every launch,
// and every deploy its record in .ops.
func besideFrontend(name string) bool {
	return notFrontend[name] || strings.EqualFold(path.Ext(name), ".md") ||
		(strings.HasPrefix(name, ".") && !strings.HasPrefix(name, ".env"))
}

// deployBuildDir is the folder of the app that every deploy builds the frontend
// into and uploads, "" when it uploads one that is written by hand: `ops ide
// deploy` runs openserverless.deploy of package.json, then uploads
// openserverless.upload, by default web (oplugins/ide/deploy/info.js).
func deployBuildDir(root string) string {
	var manifest struct {
		OpenServerless struct {
			Deploy string `json:"deploy"`
			Upload string `json:"upload"`
		} `json:"openserverless"`
	}
	data, err := workfiles.ReadWorkbenchFile(root, "package.json", 1<<20)
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.OpenServerless.Deploy == "" {
		return ""
	}
	if manifest.OpenServerless.Upload == "" {
		return filepath.Join(root, "web")
	}
	return filepath.Join(root, filepath.FromSlash(manifest.OpenServerless.Upload))
}

// newestFrontendSource is the time of the newest file or folder that can change
// the page. node_modules is too large to walk: an install writes its lock file.
func newestFrontendSource(root string) time.Time {
	var newest time.Time
	see := func(info fs.FileInfo, err error) {
		if err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	built := deployBuildDir(root)
	_ = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || file == root {
			return nil
		}
		inRoot := filepath.Dir(file) == root
		if d.IsDir() && (file == built || d.Name() == ".acp-data" || workfiles.SkippedDirs[d.Name()] || (inRoot && besideFrontend(d.Name()))) {
			return fs.SkipDir
		}
		if inRoot && besideFrontend(d.Name()) {
			return nil
		}
		see(d.Info())
		return nil
	})
	see(os.Stat(filepath.Join(root, "node_modules", ".package-lock.json")))
	return newest
}

// publishedPage is what this process last deployed of the frontend of an app.
type publishedPage struct {
	deployed time.Time
	sources  time.Time // the newest source before that deploy
}

// pagePublisher remembers the frontends deployed since Trustant started, by app.
type pagePublisher struct {
	mu    sync.Mutex
	pages map[string]publishedPage
}

var publishedPages = &pagePublisher{pages: map[string]publishedPage{}}

// deployWholeApp runs `ops ide deploy`, functions and frontend, in the workbench
// of an app and records the page. It is uploaded also when OpenServerless refused
// a function.
func deployWholeApp(workbenchPath string) ([]byte, error) {
	// Before the deploy: a file saved while it runs may have missed it.
	sources := newestFrontendSource(workbenchPath)
	output, err := opsIDECommand(workbenchPath, "deploy").CombinedOutput()
	if err == nil {
		publishedPages.mu.Lock()
		defer publishedPages.mu.Unlock()
		publishedPages.pages[filepath.Base(workbenchPath)] = publishedPage{deployed: time.Now(), sources: sources}
	}
	return output, err
}
