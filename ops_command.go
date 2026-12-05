package main

import (
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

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
	cmd := exec.Command("ops", append([]string{"ide"}, args...)...)
	cmd.Dir = workbenchPath
	if args[0] == "login" {
		// The service credentials are what the login is about to fetch.
		cmd.Env = withoutAuthEnvironment(os.Environ())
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
		_, set := packages[envName(entry)]
		return set && !opsOwnsEnv(envName(entry))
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
			cmd.Env = setEnvValue(cmd.Env, name, value)
		}
	}
	cmd.Env = setEnvValue(cmd.Env, "TRUSTANT_ENV_PASSED", "1")
	return cmd
}

// opsOwnsEnv reports the variables the app must not replace: those that select
// the program, the tasks or the state of ops (the app's OPS_REPO, for example,
// names its own repository, while ops means the one of the tasks), and the service
// bindings that appServiceRuntimeEnv rebuilds.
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
