package main

import (
	"context"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/timeouts"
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
