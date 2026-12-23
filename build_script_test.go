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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// build.sh clears every existing build tag before creating the one for this
// build, so the repo carries exactly one. The obvious spelling is wrong in a way
// that fails silently:
//
//	git tag -d "$(git tag)" || true
//
// The quotes make the whole list ONE argument with embedded newlines, so git
// reports `tag 'a\nb\nc' not found`, `|| true` swallows the non-zero exit, and
// nothing is deleted. Tags then accumulate on every build — 69 of them before
// this was noticed — while the script still prints its normal output.
//
// `git tag -l <pattern> | xargs -r git tag -d` is the correct form: xargs splits
// on newlines and -r skips the call entirely when there is nothing to delete.
// The pattern matters too: vendor/*-baseline tags are not build tags and keep
// the former submodule commits reachable.
func TestBuildScriptDeletesEveryExistingBuildTag(t *testing.T) {
	content, err := os.ReadFile("build.sh")
	if err != nil {
		t.Fatalf("read build.sh: %s", err)
	}
	build := string(content)

	if !strings.Contains(build, buildTagDeletion) {
		t.Errorf("build.sh must delete tags with `%s`, "+
			"the only form that handles more than one tag", buildTagDeletion)
	}

	// The specific regression: a quoted command substitution passes every tag as
	// a single argument. Catch it whatever the surrounding quoting style.
	for _, broken := range []string{
		`git tag -d "$(git tag)"`,
		`git tag -d "$(git tag -l)"`,
	} {
		if strings.Contains(build, broken) {
			t.Errorf("build.sh uses %s, which passes all tags as one argument and deletes none", broken)
		}
	}
}

const buildTagDeletion = `git tag -l "${KEY}_*" | xargs -r git tag -d`

// Run the deletion each script really contains against a repository that holds
// build tags and others: only the build tags may go.
func TestBuildScriptsDeleteOnlyBuildTags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	for _, name := range []string{"build.sh", "hotfix.sh", "image/image.sh"} {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// The statement, joined when the pipe is split over two lines.
		code := strings.ReplaceAll(strings.Join(shellCode(string(content)), "\n"), "|\n", "| ")
		var deletion string
		for _, line := range strings.Split(code, "\n") {
			if strings.HasPrefix(line, "git tag -l") && strings.Contains(line, "git tag -d") {
				deletion = line
			}
		}
		if deletion == "" {
			t.Fatalf("%s no longer deletes the build tags", name)
		}
		script := "git init -q . && git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m x\n" +
			"for tag in trustant_v1.0.0_26.001.0101 trustant_v1.0.0_26.001.0101-1 vendor/mcp-baseline v1.0.0 backup/x; do git tag \"$tag\"; done\n" +
			"KEY=trustant\nremove() {\n" + deletion + "\n}\n" +
			"captured=\"$(remove 2>/dev/null)\"\nremove\ngit tag -l\n"
		if name == "hotfix.sh" {
			// make_tag prints the new tag on stdout for TAG="$(make_tag)".
			script += "[ -z \"$captured\" ] || echo \"STDOUT: $captured\"\n"
		}
		cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if got := strings.Join(strings.Fields(string(out)), " "); got != "backup/x v1.0.0 vendor/mcp-baseline" {
			t.Errorf("%s left %q", name, got)
		}
	}
}

// shellCode returns the non-comment lines of a script, so assertions about what
// a script *does* are not tripped by comments explaining what it must not do.
func shellCode(script string) []string {
	var out []string
	for _, line := range strings.Split(script, "\n") {
		code := strings.TrimSpace(line)
		if code == "" || strings.HasPrefix(code, "#") {
			continue
		}
		out = append(out, code)
	}
	return out
}

// hotfix.sh carries the same tag invariant as build.sh and image.sh: it
// replaces every existing build tag with the one it just computed. The quoted
// command-substitution spelling fails silently, so it is worth pinning here
// too rather than trusting the comment in the script.
func TestHotfixScriptDeletesEveryExistingBuildTag(t *testing.T) {
	content, err := os.ReadFile("hotfix.sh")
	if err != nil {
		t.Fatalf("read hotfix.sh: %s", err)
	}
	hotfix := string(content)

	if !strings.Contains(hotfix, buildTagDeletion) {
		t.Errorf("hotfix.sh must delete tags with `%s`, "+
			"the only form that handles more than one tag", buildTagDeletion)
	}
	// Comments explain the broken spelling on purpose; only real code counts.
	for _, code := range shellCode(hotfix) {
		for _, broken := range []string{
			`git tag -d "$(git tag)"`,
			`git tag -d "$(git tag -l)"`,
		} {
			if strings.Contains(code, broken) {
				t.Errorf("hotfix.sh uses %s, which passes all tags as one argument and deletes none", broken)
			}
		}
	}
}

// hotfix.sh must never record its tag in opsroot.json and never commit.
//
// This is not style. opsroot keeps pointing at the BASE image so the next
// hotfix chains off it instead of nesting (...2118-1-1), and it is the reason
// the rollout patches the StatefulSet directly rather than calling
// `ops truinst trustant redeploy`, which would resolve the base image and roll
// out the wrong thing. The moment this script writes opsroot, that whole design
// stops making sense.
func TestHotfixScriptDoesNotWriteOpsroot(t *testing.T) {
	content, err := os.ReadFile("hotfix.sh")
	if err != nil {
		t.Fatalf("read hotfix.sh: %s", err)
	}
	hotfix := string(content)

	for _, code := range shellCode(hotfix) {
		// Reading opsroot.json is the whole point (it holds the base image);
		// writing it is what must never happen.
		if strings.Contains(code, "OPSROOT.tmp") || strings.Contains(code, `>"$OPSROOT"`) {
			t.Errorf("hotfix.sh must not write opsroot.json: %s", code)
		}
		if strings.HasPrefix(code, "git commit") || strings.Contains(code, " git commit ") {
			t.Errorf("hotfix.sh must not commit: %s", code)
		}
	}
}

// main.go embeds _build.txt at compile time, so writing it after `go build`
// would bake the BASE build string into a hotfix binary — leaving no way to
// tell from /api/version whether the hotfix is actually running. Ordering is
// the entire correctness argument here, so it is pinned rather than commented.
func TestHotfixScriptWritesBuildTxtBeforeCompiling(t *testing.T) {
	content, err := os.ReadFile("hotfix.sh")
	if err != nil {
		t.Fatalf("read hotfix.sh: %s", err)
	}
	hotfix := string(content)

	// write_build_txt lives in the shared file, which hotfix.sh must source
	// before it runs any mode.
	common, err := os.ReadFile(buildCommon)
	if err != nil {
		t.Fatalf("read %s: %s", buildCommon, err)
	}
	if !strings.Contains(string(common), ">_build.txt") {
		t.Fatalf("%s must write _build.txt with the given tag", buildCommon)
	}
	source := strings.Index(hotfix, "\n. ./"+buildCommon+"\n")
	if source < 0 || source > strings.Index(hotfix, "\ncase \"$MODE\"") {
		t.Fatalf("hotfix.sh must source %s before it runs a mode", buildCommon)
	}

	// Both build modes must call write_build_txt before their first go build.
	for _, mode := range []string{"--buildx)", "--build)"} {
		start := strings.Index(hotfix, "\n"+mode)
		if start < 0 {
			t.Fatalf("hotfix.sh has no %s branch", mode)
		}
		body := hotfix[start:]
		if end := strings.Index(body, "\n    ;;"); end > 0 {
			body = body[:end]
		}
		write := strings.Index(body, "write_build_txt")
		build := strings.Index(body, "go build")
		if write < 0 {
			t.Errorf("%s branch does not write _build.txt", mode)
			continue
		}
		if build < 0 {
			t.Errorf("%s branch does not compile", mode)
			continue
		}
		if write > build {
			t.Errorf("%s branch compiles before writing _build.txt, so the binary "+
				"would report the base build string", mode)
		}
	}
}

const buildCommon = "scripts/build-common.sh"

// build.sh and hotfix.sh take host_arch and write_build_txt from one sourced
// file. A second definition in a script would silently replace the shared one.
func TestBuildScriptsShareBuildFunctions(t *testing.T) {
	for _, name := range []string{"build.sh", "hotfix.sh"} {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		script := string(content)
		if !strings.Contains(script, "\n. ./"+buildCommon+"\n") {
			t.Errorf("%s must source %s", name, buildCommon)
		}
		for _, code := range shellCode(script) {
			for _, fn := range []string{"host_arch", "write_build_txt"} {
				if strings.HasPrefix(code, fn+"()") || strings.HasPrefix(code, fn+" ()") ||
					strings.HasPrefix(code, "function "+fn) {
					t.Errorf("%s must not define %s again", name, fn)
				}
			}
		}
	}
}

// The four lines of _build.txt, written by the shared function.
func TestBuildCommonWritesBuildTxt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	common, err := filepath.Abs(buildCommon)
	if err != nil {
		t.Fatal(err)
	}
	const tag = "trustant_v1.2.3_26.001.0101"
	for _, c := range []struct{ name, setup, args, want string }{
		{"branch", "", "", "v1.2.3 " + tag + " work work"},
		{"overrides", "export TRUSTANT_BUILD_BRANCH=rel TRUSTANT_BUILD_STREAM=beta", "", "v1.2.3 " + tag + " rel beta"},
		{"stream follows branch", "export TRUSTANT_BUILD_BRANCH=rel", "", "v1.2.3 " + tag + " rel rel"},
		{"stream only", "export TRUSTANT_BUILD_STREAM=beta", "", "v1.2.3 " + tag + " work beta"},
		{"detached", "git checkout -q --detach", "", "v1.2.3 " + tag + " detached detached"},
		{"given version", "", " v9.9.9", "v9.9.9 " + tag + " work work"},
	} {
		script := "git init -q . && git checkout -q -b work\n" +
			"git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m x\n" +
			"echo v1.2.3 >version.txt\nunset TRUSTANT_BUILD_BRANCH TRUSTANT_BUILD_STREAM\n" + c.setup + "\n" +
			". \"$1\"\nwrite_build_txt " + tag + c.args + "\ncat _build.txt\n"
		cmd := exec.Command("bash", "-euo", "pipefail", "-c", script, "bash", common)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out)
		}
		f := strings.Fields(c.want)
		want := "Version: " + f[0] + "\nBuild: " + f[1] + "\nBranch: " + f[2] + "\nStream: " + f[3] + "\n"
		if string(out) != want {
			t.Errorf("%s: got %q, want %q", c.name, out, want)
		}
	}
}

// CI must delegate compilation to the build scripts instead of duplicating it
// inline. Two things regress easily: someone re-inlines `go build`, or someone
// "simplifies" the two conditioned steps down to one and silently breaks either
// hotfix tags or normal ones.
func TestWorkflowDelegatesBuildsToScripts(t *testing.T) {
	content, err := os.ReadFile(".github/workflows/images.yml")
	if err != nil {
		t.Fatalf("read images.yml: %s", err)
	}
	workflow := string(content)

	for _, code := range shellCode(workflow) {
		if strings.Contains(code, "go build") {
			t.Errorf("images.yml must not compile inline; build.sh and hotfix.sh own compilation: %s", code)
		}
	}
	for _, want := range []string{
		"bash ./hotfix.sh --buildx",
		"bash ./build.sh --buildx",
	} {
		if !strings.Contains(workflow, want) {
			t.Errorf("images.yml must call %q", want)
		}
	}
	// npm lifecycle scripts run while the full image is staged; the registry
	// login (a packages:write token in ~/.docker/config.json) must come after
	// them, and the push must reuse the staged context.
	stage := strings.Index(workflow, "run: bash ./build.sh --buildx --stage\n")
	login := strings.Index(workflow, "uses: docker/login-action@")
	push := strings.Index(workflow, "run: bash ./build.sh --buildx --push-staged\n")
	if stage < 0 || login < 0 || push < 0 || !(stage < login && login < push) {
		t.Errorf("images.yml must run build.sh --buildx --stage, then the GHCR login, then --push-staged (positions %d, %d, %d)", stage, login, push)
	}
	if strings.Count(workflow, "docker/login-action@") != 1 {
		t.Error("images.yml must log in to the registry exactly once")
	}
	// opsroot.json is a tracked file of this repository, not a submodule.
	if strings.Contains(workflow, "submodules:") {
		t.Error("images.yml must not fetch submodules; oplugins-truinst is part of this repository")
	}
	if _, err := os.Stat("oplugins-truinst/opsroot.json"); err != nil {
		t.Errorf("the hotfix path reads oplugins-truinst/opsroot.json: %s", err)
	}
}

// oplugins-truinst is a directory of this repository, so publish.sh must not
// enter it or push a second repository: opsroot.json travels with the one push
// of HEAD and the build tag (the former plugin-repo push needed its own authorization).
func TestPublishDoesNotPushAPluginRepository(t *testing.T) {
	content, err := os.ReadFile("publish.sh")
	if err != nil {
		t.Fatalf("read publish.sh: %s", err)
	}
	publish := string(content)
	for _, forbidden := range []string{"cd oplugins-truinst", "git push origin main"} {
		if strings.Contains(publish, forbidden) {
			t.Errorf("publish.sh must not contain %q", forbidden)
		}
	}
	if n := strings.Count(publish, "git push "); n != 1 {
		t.Errorf("publish.sh must push exactly once (HEAD and the build tag), found %d", n)
	}
	// --tags would publish every local tag, vendor/*-baseline included.
	for _, code := range shellCode(publish) {
		if strings.HasPrefix(code, "git push ") && !strings.HasSuffix(code, `"refs/tags/$TAG"`) {
			t.Errorf("publish.sh must push only the build tag: %s", code)
		}
	}
}

// publish.sh watches the Actions runs of the repository it pushed to.
func TestPublishDerivesRepositoryFromOrigin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	content, err := os.ReadFile("publish.sh")
	if err != nil {
		t.Fatal(err)
	}
	publish := string(content)
	begin := strings.Index(publish, "origin_repo() {")
	end := strings.Index(publish, "# CI routes on the tag shape")
	push := strings.Index(publish, "\ngit push ")
	if begin < 0 || end <= begin || push < end {
		t.Fatal("publish.sh must resolve the repository before it pushes")
	}
	run := func(url, override string) (string, error) {
		dir := t.TempDir()
		path := filepath.Join(dir, "h.sh")
		script := "set -euo pipefail\ngit init -q .\ngit remote add origin \"$1\"\n" +
			publish[begin:end] + "\necho \"$REPO\"\n"
		if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", path, url)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TRUSTANT_PUBLISH_REPO="+override)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	for _, url := range []string{
		"https://github.com/example/fork.git",
		"https://github.com/example/fork",
		"https://user@github.com/example/fork/",
		"git@github.com:example/fork.git",
		"github-alias:example/fork",
		"ssh://git@github.com:22/example/fork.git",
	} {
		if out, err := run(url, ""); err != nil || out != "example/fork" {
			t.Errorf("%s: got %q, %v", url, out, err)
		}
	}
	if out, err := run("/srv/git/example/fork.git", ""); err == nil || !strings.Contains(out, "TRUSTANT_PUBLISH_REPO") {
		t.Errorf("a local origin must ask for the override, got %q, %v", out, err)
	}
	if out, err := run("/srv/git/example/fork.git", "other/repo"); err != nil || out != "other/repo" {
		t.Errorf("override ignored: %q, %v", out, err)
	}
}
