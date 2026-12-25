package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// hardValues are the ones a .env cannot carry to every program unchanged.
var hardValues = map[string]string{
	"V_DOLLAR":    "ab$Xcd${HOME}$$",
	"V_QUOTE":     `a"b`,
	"V_QUOTED":    `"whole"`,
	"V_SINGLE":    "'it's'", // ops fails on this one and on V_UNCLOSED in a file
	"V_UNCLOSED":  "a{{b",
	"V_HASH":      "a #b",
	"V_TEMPLATE":  "a{{.X}}b",
	"V_BACKSLASH": `C:\\new\`,
	"V_BLANKS":    "  a  ",
	"V_BACKTICK":  "a`id`b",
}

func commandEnv(cmd *exec.Cmd) map[string]string {
	env := make(map[string]string)
	for _, entry := range cmd.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

func TestOpsIDECommandPassesTheExactValues(t *testing.T) {
	dir := envDistTestApp(t, "demo", hardValues, nil)
	out := filepath.Join(t.TempDir(), "env")
	installFakeOps(t, "env -0 > '"+out+"'\n")
	for _, args := range [][]string{{"login"}, {"clean"}, {"deploy"}, {"devel"}, {"devel", "--fast"}, {"deploy", "--mode=production"}} {
		cmd := opsIDECommand(dir, args...)
		if want := append([]string{"ops", "ide"}, args...); !slices.Equal(cmd.Args, want) || cmd.Dir != dir {
			t.Fatalf("command %q in %q, want %q in %q", cmd.Args, cmd.Dir, want, dir)
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s: %s", args, err, output)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		entries := strings.Split(string(data), "\x00")
		if !slices.Contains(entries, "TRUSTANT_ENV_PASSED=1") {
			t.Errorf("ops ide %v reads .env again", args)
		}
		for name, value := range hardValues {
			if !slices.Contains(entries, name+"="+value) {
				t.Errorf("ops ide %v did not receive %s=%q", args, name, value)
			}
		}
	}
}

// The order is the one in which the tasks read the files.
func TestOpsIDECommandPrecedence(t *testing.T) {
	dir := envDistTestApp(t, "demo",
		map[string]string{"BOTH": "dev", "DEV": "dev", "PACKAGED": "dev", "PACKAGED_PROD": "dev"},
		map[string]string{"BOTH": "prod", "PACKAGED_PROD": "prod"})
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "packages", ".env"), []byte("PACKAGED=file\nPACKAGED_PROD=file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names := []string{"BOTH", "DEV", "PACKAGED", "PACKAGED_PROD"}
	for _, name := range names {
		t.Setenv(name, "inherited") // must never win, not even over packages/.env
	}
	for _, tc := range []struct {
		args []string
		want map[string]string
	}{
		{[]string{"login"}, map[string]string{"BOTH": "dev", "DEV": "dev", "PACKAGED": "dev", "PACKAGED_PROD": "dev"}},
		{[]string{"devel"}, map[string]string{"BOTH": "dev", "DEV": "dev", "PACKAGED": "dev", "PACKAGED_PROD": "dev"}},
		{[]string{"deploy"}, map[string]string{"BOTH": "dev", "DEV": "dev"}},
		{[]string{"deploy", "--mode=production"}, map[string]string{"BOTH": "prod", "DEV": "dev", "PACKAGED_PROD": "prod"}},
		{[]string{"login", "--mode=production"}, map[string]string{"BOTH": "prod", "DEV": "dev", "PACKAGED": "dev", "PACKAGED_PROD": "prod"}},
	} {
		env := commandEnv(opsIDECommand(dir, tc.args...))
		maps.DeleteFunc(env, func(name, _ string) bool { return !slices.Contains(names, name) })
		if !maps.Equal(env, tc.want) {
			t.Errorf("ops ide %v: %v, want %v", tc.args, env, tc.want)
		}
	}
}

func TestOpsIDECommandKeepsWhatOpsOwns(t *testing.T) {
	owned := []string{"PATH", "HOME", "OPS_ROOT", "OPS_REPO", "OPS_BRANCH", "OPS_HOME"}
	app := map[string]string{"MONGODB_URI": "app"}
	for _, name := range owned {
		app[name] = "app"
	}
	dir := envDistTestApp(t, "demo", app, nil)
	t.Setenv("OPS_ROOT", "/srv/oplugins")
	t.Setenv("TRUSTANT_AUTH_SECRET", "secret")
	for _, command := range []string{"login", "deploy"} {
		env := commandEnv(opsIDECommand(dir, command))
		for _, name := range append(owned, "MONGODB_URI") {
			if env[name] == "app" {
				t.Errorf("ops ide %s takes %s from the app", command, name)
			}
		}
		if env["OPS_ROOT"] != "/srv/oplugins" || env["OPS_USER"] != "demo" || env["OPS_PASSWORD"] != "secret-password" {
			t.Errorf("ops ide %s: unexpected environment %v", command, env)
		}
		if _, ok := env["TRUSTANT_AUTH_SECRET"]; ok {
			t.Errorf("ops ide %s receives the authentication secrets", command)
		}
	}
}

// Every `ops ide` of the server goes through opsIDECommand, and the tasks it
// runs are the ones of this repository, in development and in the image.
func TestOpsRunsTheVendoredTasks(t *testing.T) {
	files, err := goSourceFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if data, err := os.ReadFile(name); err != nil || strings.Contains(string(data), `exec.Command("ops", "ide"`) {
			t.Errorf("%s runs `ops ide` without opsIDECommand (err=%v)", name, err)
		}
	}
	tasks, err := os.ReadFile("oplugins/ide/opsfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(tasks), `- "{{if .TRUSTANT_ENV_PASSED}}/dev/null{{else}}{{.OPS_PWD}}/.env`); n != 5 || strings.Contains(string(tasks), `- "{{.OPS_PWD}}/.env`) {
		t.Errorf("login, deploy and devel must skip .env and .env.<mode> with TRUSTANT_ENV_PASSED, found %d", n)
	}
	for name, want := range map[string][]string{
		"run.sh":         {`export OPS_ROOT="$PWD/oplugins"`, "air"},
		"image/image.sh": {"git -C ../oplugins ls-files -z", "Building image"},
		// `ops -t` downloads the tools, which it does not do with OPS_ROOT set.
		"image/Dockerfile": {"ops -t ; ops -info", "COPY --chown=trustant:trustant oplugins /home/trustant/oplugins", "ENV OPS_ROOT=/home/trustant/oplugins", "COPY supervisord.ini"},
		"image/start.sh":   {"--preserve-env=OPS_ROOT", "supervisord -c"},
	} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		rest := string(data)
		for _, fragment := range want {
			_, after, ok := strings.Cut(rest, fragment)
			if !ok {
				t.Errorf("%s: %q is missing or out of order", name, fragment)
				break
			}
			rest = after
		}
	}
}

// ops commands run under the lifecycle lock: a stuck one is ended, while the
// watcher (ops ide devel) is never given a deadline.
func TestOpsCommandsAreBoundedExceptTheWatcher(t *testing.T) {
	if opsIDETimeout("devel") != 0 {
		t.Fatal("ops ide devel must not get a deadline")
	}
	if opsIDETimeout("deploy") < opsIDETimeout("clean") || opsIDETimeout("clean") <= 0 {
		t.Fatalf("deploy %v, clean %v", opsIDETimeout("deploy"), opsIDETimeout("clean"))
	}

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ops"), []byte("#!/bin/sh\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	original := opsCommandTimeout
	opsCommandTimeout = 200 * time.Millisecond
	t.Cleanup(func() { opsCommandTimeout = original })

	start := time.Now()
	if err := opsCommand("action", "list").Run(); err == nil {
		t.Fatal("a stuck ops command must fail")
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("the stuck command ran %v", elapsed)
	}
}

// goSourceFiles lists the Go files of the server: the root package and the
// packages under internal/. Tests that check the sources read them all.
func goSourceFiles() ([]string, error) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		return nil, err
	}
	inner, err := filepath.Glob("internal/*/*.go")
	return append(files, inner...), err
}
