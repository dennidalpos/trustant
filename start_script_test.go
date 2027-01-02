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
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func TestWindowsStartProvisionsBeforeLaunchingServer(t *testing.T) {
	content, err := os.ReadFile("start.ps1")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	const wslCommand = `& wsl.exe -d $Distro -u $User --cd $RepoWsl -- bash ./`
	provision := strings.Index(script, wslCommand+"start.sh -n")
	flags := strings.Index(script, "\nif ($NoRun -or $Mcp) {")
	launch := strings.Index(script, wslCommand+"run.sh")
	if provision < 0 || flags <= provision || launch <= flags {
		t.Fatal("start.ps1 must provision with start.sh -n, apply the final-step flags, then run the server")
	}
}

// The workbench is ephemeral scratch space: it MUST NOT survive a pod restart,
// because committing is the only thing that makes work durable. An older image
// symlinked $HOME/workbench onto the persistent $HOME/workspace volume, which
// silently made it survive. That is exactly the kind of invariant that is easy
// to regress in a shell script and hard to notice at runtime — the pod just
// quietly keeps state again — so guard the entrypoint's content directly.
func TestStartScriptKeepsWorkbenchEphemeral(t *testing.T) {
	content, err := os.ReadFile("image/start.sh")
	if err != nil {
		t.Fatalf("read image/start.sh: %s", err)
	}
	start := string(content)

	for _, line := range strings.Split(start, "\n") {
		code := strings.TrimSpace(line)
		if code == "" || strings.HasPrefix(code, "#") {
			continue
		}
		if strings.Contains(code, "workspace/workbench") {
			t.Fatalf("image/start.sh must not touch the persistent workspace/workbench path: %q", code)
		}
		if strings.Contains(code, "ln ") && strings.Contains(code, "workbench") {
			t.Fatalf("image/start.sh must not recreate a workbench symlink: %q", code)
		}
	}

	if !strings.Contains(start, `rm -rf "$HOME/workbench"`) {
		t.Fatal("image/start.sh must clear $HOME/workbench on every start, including a stale symlink from an older image")
	}
	if !strings.Contains(start, `mkdir -p "$HOME/workbench"`) {
		t.Fatal("image/start.sh must recreate $HOME/workbench as an empty real directory")
	}
}

// The startup chown must stay narrow, non-blocking, and visible. Its scope is
// $HOME/workspace — the only hostPath mount whose ownership can be wrong;
// chowning bare $HOME walked the image's own ~/.local, ~/.ops and baked-in
// node_modules for nothing and blocked the boot while doing it. All three
// properties are one-line regressions in a shell script and invisible at
// runtime (the pod just boots slowly again), so guard the entrypoint directly.
func TestStartScriptChownIsNarrowBackgroundedAndTracked(t *testing.T) {
	content, err := os.ReadFile("image/start.sh")
	if err != nil {
		t.Fatalf("read image/start.sh: %s", err)
	}
	start := string(content)

	for _, line := range strings.Split(start, "\n") {
		code := strings.TrimSpace(line)
		if code == "" || strings.HasPrefix(code, "#") {
			continue
		}
		// The scope must stay $HOME/workspace: a recursive chown of bare $HOME
		// is the regression this guards.
		if strings.Contains(code, "chown") && strings.Contains(code, "-R") &&
			(strings.Contains(code, `"$HOME"`) || strings.HasSuffix(code, "$HOME")) {
			t.Fatalf("image/start.sh must not recursively chown bare $HOME, only $HOME/workspace: %q", code)
		}
	}

	if !strings.Contains(start, `chown -Rvf trustant:trustant "$HOME/workspace"`) {
		t.Fatal("image/start.sh must chown $HOME/workspace recursively")
	}
	if !strings.Contains(start, ") &") {
		t.Fatal("image/start.sh must background the chown so supervisord starts immediately")
	}

	// The lock must exist before the subshell is backgrounded, or the splash
	// can poll, see no lock, and wrongly conclude init has already finished.
	lockCreated := strings.Index(start, `echo 0 > "$INIT_LOCK"`)
	backgrounded := strings.Index(start, ") &")
	if lockCreated < 0 {
		t.Fatal("image/start.sh must create the init lock with an initial count")
	}
	if lockCreated > backgrounded {
		t.Fatal("image/start.sh must create the init lock before backgrounding the chown")
	}

	// start.sh runs as root, the server reads the lock as trustant. An
	// existing-but-unreadable lock is indistinguishable from a stale one and
	// would hang the splash, so ownership is set at creation time rather than
	// left to the background chown to reach.
	if !strings.Contains(start, `chown trustant:trustant "$(dirname "$INIT_LOCK")" "$INIT_LOCK"`) {
		t.Fatal("image/start.sh must make the init lock owned by trustant so the server can read it")
	}
	if !strings.Contains(start, `chmod 644 "$INIT_LOCK"`) {
		t.Fatal("image/start.sh must make the init lock readable by the server user")
	}

	// Two removals, deliberately: the trap covers error and signal paths, the
	// explicit rm covers the normal end of the init loop. Losing either can
	// strand the lock and leave the splash waiting forever.
	if !strings.Contains(start, `trap 'rm -f "$INIT_LOCK"' EXIT`) {
		t.Fatal("image/start.sh must trap EXIT to remove the init lock on failure or signal")
	}
	trap := strings.Index(start, `trap 'rm -f "$INIT_LOCK"' EXIT`)
	if strings.Count(start[trap:backgrounded], `rm -f "$INIT_LOCK"`) < 2 {
		t.Fatal("image/start.sh must remove the init lock at the end of the init loop, not only via the trap")
	}
}

// The host-side provisioning script (root start.sh, not the image entrypoint
// guarded above) downloads a ~4GB .deb. Two invariants there are easy to
// regress and expensive to notice, because the failure is a silently wrong or
// mislabeled 4GB cache entry rather than an error:
//
//  1. The host. landing2.nuvolaris.org still answers, but serves an older
//     release than landing.nuvolaris.org — reverting the URL would cache a
//     stale package under the current version's filename.
//  2. The version. version.txt is the single release identity (shared with
//     build.sh/hotfix.sh/run.sh) and holds the tagged form "v0.4.0"; the deb
//     filename needs the numeric "0.4.0". A hardcoded copy in start.sh drifts
//     silently whenever the tag moves.
func TestStartScriptDownloadsPackageFromTrustantPub(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	script := string(content)

	if !strings.Contains(script, `TRUSERVERLESS_BASE_URL="https://pub.trustant.ai/truserverless"`) ||
		!strings.Contains(script, `DEB_URL="${TRUSERVERLESS_BASE_URL}/truserverless_${TRUSERVERLESS_VERSION}_${DEB_ARCH}.deb"`) {
		t.Error("start.sh must download truserverless_<version>_<arch>.deb from pub.trustant.ai")
	}
	if strings.Contains(script, "nuvolaris.download") {
		t.Error("start.sh must not download from openserverless.nuvolaris.download")
	}
	// The landing endpoint served whatever the current release was, with no
	// version selector, so nothing in the repo could pin what got installed.
	// Any reappearance is a regression back to unpinned installs.
	if strings.Contains(script, "landing.nuvolaris.org") {
		t.Error("start.sh must not download from landing.nuvolaris.org — it serves an unpinned release")
	}
	if strings.Contains(script, "landing2") {
		t.Error("start.sh must not use landing2.nuvolaris.org — it serves an older release")
	}

	// truserverless.txt selects what actually gets installed, so unlike
	// version.txt it must be a hard pin: no "unknown" fallback, and no silent
	// fallback onto another version.
	if !strings.Contains(script, `TRUSERVERLESS_VERSION="$(head -n1 truserverless.txt`) {
		t.Error("start.sh must read the pinned package version from truserverless.txt")
	}
	if !strings.Contains(script, `|| fail "truserverless.txt not found or empty`) {
		t.Error("start.sh must fail (not warn) when truserverless.txt is missing or empty")
	}
	if !strings.Contains(script, `could not be downloaded.`) {
		t.Error("start.sh must fail loudly when the pinned version cannot be downloaded")
	}

	// The cache is keyed by the pinned version, and a cache hit must not need
	// the network: a fully-cached run cannot depend on the bucket being up.
	if !strings.Contains(script, `DEB_FILE="${DIST_DIR}/truserverless_${TRUSERVERLESS_VERSION}_${DEB_ARCH}.deb"`) {
		t.Error("start.sh must cache the deb under its pinned version and arch")
	}
	if !strings.Contains(script, `ok "Using cached package: $DEB_FILE"
    return 0`) {
		t.Error("a cache hit must return before downloading (no network on cached runs)")
	}

	// The package installed is now truserverless, so every installed-check must
	// name it; a leftover check for an older package name would never match and
	// would re-run the ~3GB install on every invocation.
	if !strings.Contains(script, "dpkg -l truserverless") {
		t.Error("start.sh must check for the truserverless package")
	}
	for _, old := range []string{"dpkg -l trustant", "dpkg -l openserverless"} {
		if strings.Contains(script, old) {
			t.Errorf("start.sh must check for the truserverless package, not %q", old)
		}
	}

	if !strings.Contains(script, "curl -fL --retry 3") {
		t.Error("start.sh must keep --retry on the download")
	}
	if !strings.Contains(script, `TMP_DEB="${DEB_FILE}.part"`) {
		t.Error("start.sh must stage the download through a .part file")
	}

	// On a native host the cached deb is installed from a /tmp copy that is
	// removed afterwards, never straight out of the repository's dist/.
	if !strings.Contains(script, `DEB_TMP_DIR="$(mktemp -d /tmp/trustant-deb.XXXXXX)"`) ||
		!strings.Contains(script, `run_privileged DEB_FILE="$tmp_deb"`) {
		t.Error("install_package_native must install from a /tmp copy of the cached deb")
	}
	if !strings.Contains(script, "trap cleanup_deb EXIT") || !strings.Contains(script, "GUEST\n  cleanup_deb\n") {
		t.Error("the /tmp copy must be removed after the install and by the EXIT trap")
	}

	// On a native host passwordless sudo is checked before anything else.
	sudo := strings.Index(script, "if $NATIVE_LINUX; then require_sudo; fi")
	env := strings.Index(script, "\nensure_env_file\n")
	if sudo < 0 || env < 0 || sudo > env {
		t.Error("start.sh must run require_sudo before .env seeding on a native host")
	}

	// version.txt keeps its own, separate meaning (the app release identity
	// shared with build.sh/hotfix.sh/run.sh) and must not be conflated with the
	// package pin above.
	if !strings.Contains(script, `TRUSTANT_VERSION="$(head -n1 version.txt`) {
		t.Error("start.sh must still derive TRUSTANT_VERSION from version.txt")
	}
	if !strings.Contains(script, `TRUSTANT_VERSION="${TRUSTANT_VERSION#v}"`) {
		t.Error("start.sh must strip the leading v from version.txt (v0.4.0 -> 0.4.0)")
	}
}

// The VM and the WSL distro live in the checkout's data/ folder, every apt run
// silences needrestart (its pty-less report prints as a CR-less staircase), and
// install copies a preloaded <target>/dist into the checkout's dist/ cache.
func TestStartScriptsKeepVMInDataAndSeedDist(t *testing.T) {
	read := func(name string) string {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %s", name, err)
		}
		return string(content)
	}
	sh, ps1, setup := read("start.sh"), read("start.ps1"), read("setup.sh")

	if !strings.Contains(sh, `export LIMA_HOME="$(pwd)/data/lima"`) ||
		!strings.Contains(sh, `LIMA_KEY="$LIMA_HOME/_config/user"`) {
		t.Error("start.sh must keep the Lima VM in ./data/lima and read its key from there")
	}
	if !strings.Contains(ps1, `--name $Distro --location $DistroDir`) ||
		!strings.Contains(ps1, `Join-Path $RepoWin 'data\wsl'`) {
		t.Error("start.ps1 must install the distro with --location <checkout>\\data\\wsl")
	}

	const quiet = `DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 NEEDRESTART_MODE=a`
	if !strings.Contains(sh, "APT_QUIET=("+quiet+")") || !strings.Contains(sh, `set -- "${APT_QUIET[@]}"`) {
		t.Error("start.sh must pass APT_QUIET to every privileged payload")
	}
	if !strings.Contains(strings.Join(strings.Fields(read("scripts/apt.sh")), " "), quiet+" apt-get") {
		t.Error("apt_get must silence needrestart")
	}
	for _, script := range []string{sh, setup} {
		if !strings.Contains(script, "\nsource ./scripts/apt.sh\n") {
			t.Error("start.sh and setup.sh must load apt_get")
		}
	}
	// start.ps1 runs before the checkout is usable in the distro: it embeds the file.
	if strings.Count(ps1, "# @APT_GET@ (replaced below with scripts/apt.sh, which defines apt_get)") != 2 ||
		!strings.Contains(ps1, `Join-Path $RepoWin 'scripts\apt.sh'`) {
		t.Error("the start.ps1 bootstrap must embed scripts/apt.sh")
	}
	// apt-get alone fails when another program holds a lock.
	direct := regexp.MustCompile(`(?m)^\s*((sudo|\$SUDO) .*|[^#\n]*(&&|\|\||[{;(]) *((sudo|\$SUDO) .*)?)?apt-get .*$`)
	for _, name := range []string{"start.sh", "setup.sh", "start.ps1", "scripts/proxy.sh", "scripts/screenshot.sh"} {
		if line := direct.FindString(read(name)); line != "" {
			t.Errorf("%s must use apt_get: %s", name, line)
		}
	}

	if !strings.Contains(sh, `if [[ "${OLLAMA_EXTERNAL:-}" == "1" ]]; then`) ||
		strings.Index(sh, `OLLAMA_EXTERNAL:-`) > strings.Index(sh, `ensure_ollama_tarball
`) {
		t.Error("ensure_ollama must return early when OLLAMA_EXTERNAL=1, before installing anything")
	}

	// An installed pinned ollama must not trigger the ~1.5GB tarball download
	// (upstream #302): the installed check runs first and only a miss calls
	// ensure_ollama_tarball. The guest script still runs, so the service check
	// is not skipped.
	ensureOllama := sh[strings.Index(sh, "\nensure_ollama() {"):]
	ensureOllama = ensureOllama[:strings.Index(ensureOllama, "\n}\n")]
	check := strings.Index(ensureOllama, `if ! run_privileged OLLAMA_VERSION="${OLLAMA_VERSION:-}" <<'GUEST'`)
	download := strings.Index(ensureOllama, "\n    ensure_ollama_tarball\n")
	if check < 0 || download < 0 || check > download || strings.Contains(ensureOllama[:check], "\n  ensure_ollama_tarball\n") {
		t.Error("ensure_ollama must check for an installed pinned ollama before calling ensure_ollama_tarball, and download only when it is missing")
	}
	if !strings.Contains(ensureOllama, "systemctl enable --now ollama") {
		t.Error("ensure_ollama must still make sure the ollama service answers when it is already installed")
	}

	inst := read("install")
	if !strings.Contains(inst, `cp -R "$SRC/." "$DEST/dist/"`) ||
		!strings.Contains(inst, `Copy-Item -Recurse -Force -ErrorAction Stop (Join-Path $Src '*') (Join-Path $Dest 'dist')`) {
		t.Error("install must copy a preloaded <target>/dist into trustant/dist (bash and PowerShell)")
	}

	// install downloads into dist/ and stops: a start.sh run under `curl | bash`
	// can leave the terminal in raw mode (staircase output, no Ctrl-C).
	if strings.Contains(inst, `./start.sh <"$TTY"`) || strings.Contains(inst, `-File .\start.ps1`+"\n") {
		t.Error("install must not run start.sh / start.ps1")
	}
	for _, want := range []string{
		`https://pub.trustant.ai/truserverless/truserverless_${TRUSERVERLESS_VERSION}_${ARCH}.deb`,
		`https://pub.trustant.ai/truserverless/truserverless_${TsVersion}_${Arch}.deb`,
		`https://github.com/ollama/ollama/releases/download/v${OLLAMA_VERSION}/ollama-linux-${ARCH}.tar.zst`,
		`https://github.com/ollama/ollama/releases/download/v${OllamaVersion}/ollama-linux-${Arch}.tar.zst`,
		`Trustant download is ready, please cd $DEST and type ./start.sh`,
		`Trustant download is ready, please cd $Dest and type .\start.ps1`,
	} {
		if !strings.Contains(inst, want) {
			t.Errorf("install must contain %q", want)
		}
	}
}

// The ollama tarball is only ever installed after its pinned SHA-256 matched,
// and nothing falls back to the unverifiable upstream install script.
func TestOllamaTarballIsVerified(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	if strings.Contains(script, "ollama.com/install.sh") {
		t.Fatal("start.sh must not run the upstream ollama installer")
	}
	begin := strings.Index(script, "# SHA-256 of a file;")
	end := strings.Index(script, "# Install ollama as a host process, pinned")
	if begin < 0 || end <= begin {
		t.Fatal("start.sh ollama download block not found")
	}
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	// curl is faked: it writes "payload" to the -o target.
	const payloadSHA = "239f59ed55e737c77147cf55ad0c1b030b6d7ee748a7426952f9b852d5a935e5"
	run := func(sha string, cached bool) (string, bool, error) {
		dist := t.TempDir()
		fixture := "ok() { echo \"$1\"; }\nwarn() { echo \"$1\"; }\nfail() { echo \"$1\"; exit 1; }\n" +
			"curl() { while [ \"$1\" != -o ]; do shift; done; printf payload > \"$2\"; }\n" +
			"uname() { echo x86_64; }\n" + script[begin:end] +
			"DIST_DIR='" + dist + "'; OLLAMA_VERSION=1.0.0; OLLAMA_IMAGE_VERSION=1.0.0; OLLAMA_SHA_AMD64='" + sha + "'\n"
		if cached {
			fixture += "printf payload > \"$DIST_DIR/ollama-1.0.0-linux-amd64.tar.zst\"\n"
		}
		fixture += "ensure_ollama_tarball\necho \"tarball=$OLLAMA_TARBALL\"\n"
		out, err := exec.Command("bash", "-euo", "pipefail", "-c", fixture).CombinedOutput()
		entries, readErr := os.ReadDir(dist)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return string(out), len(entries) > 0, err
	}
	for _, cached := range []bool{false, true} {
		out, kept, err := run(payloadSHA, cached)
		if err != nil || !kept || !strings.Contains(out, "tarball=/") {
			t.Fatalf("matching checksum (cached=%v) rejected: %v\n%s", cached, err, out)
		}
		out, kept, err = run(strings.Repeat("0", 64), cached)
		if err == nil || kept || !strings.Contains(out, "checksum mismatch") {
			t.Fatalf("wrong checksum (cached=%v) accepted: %v kept=%v\n%s", cached, err, kept, out)
		}
	}
	if out, _, err := run("", false); err == nil || !strings.Contains(out, "OLLAMA_SHA256") {
		t.Fatalf("missing checksum accepted: %v\n%s", err, out)
	}
}

// scriptBlock returns the part of a script from begin up to (excluding) end, so
// a fixture runs the shipped code and not a copy of it.
func scriptBlock(t *testing.T, file, begin, end string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(content), "\r\n", "\n")
	from := strings.Index(script, begin)
	if from < 0 {
		t.Fatalf("%s lost %q", file, begin)
	}
	length := strings.Index(script[from:], end)
	if length < 0 {
		t.Fatalf("%s: nothing ends the block that starts at %q", file, begin)
	}
	return script[from : from+length]
}

// The template must give the same durable location to bash and to the Go server.
func TestEnvDistKeepsApplicationsInHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell and HOME")
	}
	data, err := os.ReadFile(".env.dist")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	loadEnvFixture(t, string(data))
	out, err := exec.Command("bash", "-c", `. ./.env; echo "$WORKSPACE_DIR $WORKBENCH_DIR"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := home + "/workspace " + home + "/workbench"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("bash reads %q, want %q", got, want)
	}
	if got := settings.WorkspaceDir + " " + settings.WorkbenchDir; got != want {
		t.Errorf("the server reads %q, want %q", got, want)
	}
}

// A .env seeded from the old template is reported, never changed.
func TestScriptsWarnAboutWorkspaceInTmp(t *testing.T) {
	start := scriptBlock(t, "start.sh", "warn_tmp_workspace() {", "# Seed .env from .env.dist")
	run := scriptBlock(t, "run.sh", "warn_tmp_workspace() {", "# main() builds the auth manager")
	for value, warned := range map[string]bool{
		"/tmp/workspace": true, "/tmp": true,
		"$HOME/workspace": false, "/tmpfs/workspace": false, "/srv/tmp/workspace": false,
		`"/tmp/workspace"`: true, `'/tmp/workspace'`: true, `"/tmp"`: true, `'/tmp'`: true,
		"/tmp # old": true, `"/tmp" # old`: true, `"/tmp/my apps" # old`: true,
		`"$HOME/workspace" # not /tmp`: false, "/tmp#old": false, `"/tmpfs"`: false,
	} {
		fixture := "HOME=/srv/dev\nenv=$(mktemp)\ncat > \"$env\" <<'ENV'\nWORKSPACE_DIR=" + value + "\nENV\nbefore=$(cat \"$env\")\n"
		for name, script := range map[string]string{
			"start.sh": fixture + "NATIVE_LINUX=true\nENV_FILE=\"$env\"\nwarn() { echo \"$1\"; }\n" + start + "\nwarn_tmp_workspace\n",
			"run.sh":   fixture + ". \"$env\"\n" + run,
		} {
			out, err := runStartupFixture(t, script+"\n[ \"$before\" = \"$(cat \"$env\")\" ]\nrm -f \"$env\"\n")
			if err != nil {
				t.Fatalf("%s: %v\n%s", name, err, out)
			}
			if warned != strings.Contains(out, "WORKSPACE_DIR=$HOME/workspace") || warned != strings.Contains(out, "cp -a /tmp") {
				t.Errorf("%s with %s: warned should be %v, got %q", name, value, warned, out)
			}
		}
	}
}

// setup.sh counts a value as set when the shell that sources .env gets one.
func TestSetupRequiresValuesInEnv(t *testing.T) {
	block := scriptBlock(t, "setup.sh", "  empty_re=", "  ok \".env is present")
	for _, tc := range []struct {
		lines string
		set   bool
	}{
		{`X=a`, true}, {`X="a"`, true}, {`X='a b'`, true}, {`X=a # note`, true},
		{`X=#a`, true}, {`X=""#a`, true}, {`X="#a"`, true}, {`X=" # a"`, true},
		{"X=\nX=a", true},
		{`X=`, false}, {`X=""`, false}, {`X=''`, false}, {`X="" # note`, false},
		{`X= # note`, false}, {`X=   `, false}, {"X=a\nX=", false}, {`Y=a`, false},
		{`X=<value>`, false}, {`X="<value>"`, false}, {`X='<value>' # note`, false},
		{`X=<value> # note`, false},
	} {
		fixture := "dir=$(mktemp -d)\ntrap 'rm -rf \"$dir\"' EXIT\ncd \"$dir\"\necho X=default > .env.dist\n" +
			"cat > .env <<'ENV'\n" + tc.lines + "\nENV\nfail() { echo \"FAIL $*\"; exit 1; }\n" + block + "echo OK\n"
		out, err := runStartupFixture(t, fixture)
		if strings.Contains(out, "OK") != tc.set || (!tc.set && !strings.Contains(out, "FAIL Variable X is not set")) {
			t.Errorf("%q: set should be %v, got %q (%v)", tc.lines, tc.set, out, err)
		}
	}
}

// run.sh signals listeners only, and its shutdown does not hang on the ollama
// server it started.
func TestRunShutdownStopsOnlyWhatItOwns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX signals")
	}
	block := scriptBlock(t, "run.sh", "kill_dev_listeners() {", "# 2. SIGINT/SIGTERM exit")
	out, err := runStartupFixture(t, "set +eu +o pipefail\nlsof() { echo \"lsof $*\" >&2; }\n"+block+
		"sleep 60 &\nOLLAMA_PID=$!\ncleanup\nkill -0 \"$OLLAMA_PID\" 2>/dev/null && echo STILL RUNNING\ntrue\n")
	if err != nil || !strings.Contains(out, "Done.") || strings.Contains(out, "STILL RUNNING") {
		t.Fatalf("cleanup did not stop the ollama server: %v\n%s", err, out)
	}
	if n := strings.Count(out, "-sTCP:LISTEN"); n != 6 || strings.Count(out, "lsof ") != n {
		t.Errorf("every port sweep must select listeners only:\n%s", out)
	}
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "ollama serve &\n            OLLAMA_PID=$!") {
		t.Error("run.sh must record the PID of the ollama server it starts")
	}
}

// `systemctl enable --now` does not restart a running service, so an upgrade
// must do it or the old ollama keeps serving.
func TestOllamaUpgradeRestartsTheService(t *testing.T) {
	block := scriptBlock(t, "start.sh", "installing ollama ${OLLAMA_VERSION} from the host cache", "# Make sure the service is up")
	install, _, _ := strings.Cut(block, "\nelse\n")
	reload := strings.Index(install, "systemctl daemon-reload")
	if restart := strings.Index(install, "systemctl restart ollama"); reload < 0 || restart < reload {
		t.Error("start.sh must restart ollama after installing the tarball")
	}
}

// An existing VM is completed only when it answers that provisioning never ended.
func TestInterruptedVMProvisioningIsCompleted(t *testing.T) {
	check := scriptBlock(t, "start.sh", "vm_provisioning_unfinished() {", "# -s and -k are VM lifecycle")
	branch := scriptBlock(t, "start.sh", "  if vm_provisioning_unfinished; then", "# --- download + cache the .deb on the host")
	branch = strings.TrimSuffix(strings.TrimSpace(branch), "fi") // closes the enclosing `if limactl list`
	for _, tc := range []struct{ name, limactl, installed, want string }{
		{"complete", "echo done", "true", "refresh ssh wait run"},
		{"no answer", "return 1", "true", "refresh ssh wait run"},
		{"setup.sh failed", "echo unfinished", "true", "finish"},
		{"package missing", "echo unfinished", "false", "deb package finish"},
	} {
		out, err := runStartupFixture(t, "VM_NAME=x\nOPEN_VSCODE=0\nRUN_APP=1\nMCP_KEEP=0\nwarn() { :; }\n"+
			"limactl() { "+tc.limactl+"; }\npackage_installed() { "+tc.installed+"; }\n"+
			"ensure_deb() { echo deb; }\ninstall_package() { echo package; }\nfinish() { echo finish; }\n"+
			"refresh_support_files() { echo refresh; }\nwait_for_ssh_ready() { echo ssh; }\nrun_in_vm() { echo run; }\n"+
			"wait_for_openwhisk() { echo wait; }\n"+check+branch)
		if got := strings.Join(strings.Fields(out), " "); err != nil || got != tc.want {
			t.Errorf("%s: got %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}
}

// Starting an existing VM brings the cluster back minutes before OpenWhisk
// serves: wait for it before run.sh, and only when run.sh is what comes next.
func TestExistingVMWaitsForOpenWhiskBeforeRunningTheApp(t *testing.T) {
	flags := scriptBlock(t, "start.sh", "OPEN_VSCODE=0\nRUN_APP=1", "# The native path has no VM")
	branch := scriptBlock(t, "start.sh", "  if vm_provisioning_unfinished; then", "# --- download + cache the .deb on the host")
	branch = strings.TrimSuffix(strings.TrimSpace(branch), "fi") // closes the enclosing `if limactl list`
	for flag, want := range map[string]string{
		"":   "refresh ssh wait run",
		"-n": "refresh ssh",
		"-m": "refresh ssh register",
		"-v": "refresh ssh code",
	} {
		out, err := runStartupFixture(t, "set -- "+flag+"\n"+flags+
			"vm_provisioning_unfinished() { return 1; }\n"+
			"refresh_support_files() { echo refresh; }\nwait_for_ssh_ready() { echo ssh; }\n"+
			"wait_for_openwhisk() { echo wait; }\nrun_in_vm() { echo run; }\n"+
			"mcp_register() { echo register; }\nopen_vscode() { echo code; }\n"+branch)
		if got := strings.Join(strings.Fields(out), " "); err != nil || got != want {
			t.Errorf("flag %q: got %q (%v), want %q", flag, got, err, want)
		}
	}
}

// The agents know the MCP server only while run.sh runs, however it ends.
func TestStartRegistersTheMCPServerWhileRunning(t *testing.T) {
	block := scriptBlock(t, "start.sh", `MCP_UP_PID=""`, "# --- teardown: ./start.sh -k")
	const fixture = `HOME=$(mktemp -d); cd "$HOME"; DIST_DIR=dist; NATIVE_LINUX=true; TRUMCP_BIN="$HOME/.local/bin/trumcp"
restore_tty() { :; }; warn() { echo "warn $1"; }
mkdir -p dist scripts
cat > scripts/trumcp-build.sh <<'BUILD'
[ -z "${BUILD_FAILS:-}" ] || exit 1
printf '#!/bin/sh\necho "trumcp $*" >> "$HOME/log"\ncase "$1" in --up) exec sleep 60;; esac\n' > "dist/trumcp-$1-$2"
BUILD
export HOME
trap 'cat "$HOME/log" 2>/dev/null || true; rm -rf "$HOME"' EXIT
`
	const started = "for i in $(seq 100); do grep -q up \"$HOME/log\" 2>/dev/null && break; sleep 0.05; done\n"
	for _, tc := range []struct{ name, run, want string }{
		{"plain", "mcp_up\n" + started + "mcp_down\necho \"pid=$MCP_UP_PID\"\n", "pid= trumcp --up --all --port 8910 trumcp --clean"},
		{"interrupted", "mcp_up\n" + started + "kill -TERM $$\n", "trumcp --up --all --port 8910 trumcp --clean"},
		{"skipped", "TRUSTANT_SKIP_MCP=1\nmcp_up\nmcp_down\n", ""},
		{"build failed", "export BUILD_FAILS=1\nmcp_up\nmcp_down\necho went on\n", "warn trumcp build failed: MCP server not registered went on"},
		{"kept", "mcp_register\n", "remove it with ./start.sh -c trumcp --all --port 8910"},
	} {
		out, err := runStartupFixture(t, fixture+block+tc.run)
		kept := []string{}
		for _, line := range strings.Split(out, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "---") {
				kept = append(kept, line)
			}
		}
		if got := strings.Join(kept, " "); (err != nil) != (tc.name == "interrupted") || got != tc.want {
			t.Errorf("%s: got %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}
}

// The generated .env and the scripts do not support spaces in the checkout path.
func TestInstallRefusesPathsWithSpaces(t *testing.T) {
	checks := scriptBlock(t, "install", "# The target must be a full, existing folder", "cd \"$TARGET\" || exit 1")
	for target, refused := range map[string]bool{"/my projects": true, "/projects": false} {
		out, _ := runStartupFixture(t, "base=$(mktemp -d)\nTARGET=\"$base"+target+"\"\nDEST=\"$TARGET/trustant\"\nmkdir \"$TARGET\"\n"+
			"trap 'rm -rf \"$base\"' EXIT\n"+checks+"echo ACCEPTED\n")
		if refused == strings.Contains(out, "ACCEPTED") || refused != strings.Contains(out, "contains spaces") {
			t.Errorf("%q: refused should be %v, got %q", target, refused, out)
		}
	}
}

// GitHub runs a step without `shell:` with `bash -e`, without pipefail, so a
// command piped into tee could never fail its step.
func TestWorkflowStepsPipedToTeeKeepTheExitStatus(t *testing.T) {
	entries, err := os.ReadDir(".github/workflows")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		content, err := os.ReadFile(".github/workflows/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n      - ") {
			if strings.Contains(step, "| tee ") && !strings.Contains(step, "shell: bash") && !strings.Contains(step, "pipefail") {
				t.Errorf("%s: step needs `shell: bash`:\n%s", entry.Name(), step)
			}
		}
	}
}

// The kubeconfig secret carries cluster-admin credentials.
func TestKubeConfigSecretIsNotExposed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX file modes")
	}
	const file = "oplugins-truinst/trustant/opsfile.yml"
	block := scriptBlock(t, file, "      rm -f _kubeconfig _kubeconfig.b64\n", "\n  ingress:")
	fixture := "dir=$(mktemp -d)\ntrap 'rm -rf \"$dir\"' EXIT\ncd \"$dir\"\numask 022\necho old > _kubeconfig\n" +
		"printf 'server: https://127.0.0.1:6443\\ntoken: s3cret\\n' > src\nexport KUBECONFIG=src\n" +
		"replace() { sed 's#server: .*$#server: https://kubernetes.default.svc.cluster.local#'; }\n" +
		// base64 in the ops shell is another program and takes no stdin.
		"base64() { echo 'base64 utility, usage'; }\n" +
		"kubectl() {\n" +
		"  case \"$*\" in\n" +
		"  *jsonpath*) echo \"MODE $(stat -c %a _kubeconfig)\" >&2; command base64 -w0 _kubeconfig; return;;\n" +
		// The manifest step prints what it was given; apply passes its stdin
		// through, so the output still shows it, and sets the result.
		"  *apply*) echo \"APPLY $*\"; cat; return $KUBECTL_RC;;\n" +
		"  esac\n" +
		"  echo \"ARGS $*\"; stat -c 'MODE %a' _kubeconfig.b64; command base64 -d _kubeconfig.b64\n}\n"
	for _, rc := range []string{"0", "3"} {
		out, err := runStartupFixture(t, "KUBECTL_RC="+rc+"\nset +e\n"+fixture+"(\n"+block+"\n)\necho \"RC $?\"\nls\n")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		for _, want := range []string{
			"--from-file=kubeconfig=_kubeconfig.b64", "MODE 600\n",
			"APPLY -n openserverless apply --server-side --force-conflicts -f -",
			"server: https://kubernetes.default.svc.cluster.local\ntoken: s3cret\n", "RC " + rc + "\nsrc\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("rc %s: missing %q in\n%s", rc, want, out)
			}
		}
		if strings.Count(out, "MODE 600\n") != 2 {
			t.Errorf("rc %s: a temporary file is not private:\n%s", rc, out)
		}
	}
}

// apt_get waits for any apt lock, gives up at the limit and reports other errors
// at once.
func TestAptGetWaitsForTheLock(t *testing.T) {
	apt := scriptBlock(t, "scripts/apt.sh", "apt_get() {", "\n}\n") + "\n}\n"
	const waiting, gaveUp = "waiting up to 60s", "still in use by another program after 60s"
	for _, tc := range []struct {
		name, uid, fail string // fail: how many times apt-get fails
		message         string
		rc, calls       string
		waits, gives    bool
	}{
		{"free", "0", "0", "", "0", "1", false, false},
		{"released", "0", "4", "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 7 (apt)", "0", "5", true, false},
		{"held", "0", "999", "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 7 (apt)", "100", "21", true, true},
		{"other error", "0", "999", "E: Unable to locate package x", "100", "1", false, false},
		{"not root", "1000", "0", "", "0", "1", false, false},
	} {
		// SECONDS moves with the fake sleep, so nothing really waits.
		out, err := runStartupFixture(t, apt+`
dir=$(mktemp -d); trap 'rm -rf "$dir"' EXIT; export TMPDIR="$dir"; echo 0 > "$dir/calls"
id() { echo `+tc.uid+`; }
sleep() { SECONDS=$((SECONDS + $1)); }
sudo() { echo SUDO; "$@"; }
env() {
  local n=$(($(cat "$dir/calls") + 1)); echo $n > "$dir/calls"
  [ $n -le `+tc.fail+` ] && { echo "`+tc.message+`" >&2; return 100; }
  echo "RAN $*"
}
APT_LOCK_TIMEOUT=60; rc=0
apt_get install -y "a b" || rc=$?
echo "RC $rc CALLS $(cat "$dir/calls") FILES $(ls "$dir" | tr '\n' ' ')"
`)
		if err != nil {
			t.Fatalf("%s: %s\n%s", tc.name, err, out)
		}
		if want := "RC " + tc.rc + " CALLS " + tc.calls + " FILES calls "; !strings.Contains(out, want) {
			t.Errorf("%s: want %q in\n%s", tc.name, want, out)
		}
		if got := strings.Count(out, waiting) == 1; got != tc.waits {
			t.Errorf("%s: waiting message %v in\n%s", tc.name, got, out)
		}
		if strings.Contains(out, gaveUp) != tc.gives {
			t.Errorf("%s: limit message, want %v in\n%s", tc.name, tc.gives, out)
		}
		if tc.rc == "0" {
			if !strings.Contains(out, "apt-get install -y a b") || strings.Contains(out, "Could not get lock") {
				t.Errorf("%s: unexpected output\n%s", tc.name, out)
			}
		} else if !strings.Contains(out, tc.message) {
			t.Errorf("%s: the apt error is lost in\n%s", tc.name, out)
		}
		if strings.Contains(out, "SUDO") != (tc.uid != "0") {
			t.Errorf("%s: wrong use of sudo in\n%s", tc.name, out)
		}
	}
}

// Root payloads receive apt_get and their variables, in the VM and here.
func TestRunPrivilegedSendsAptGet(t *testing.T) {
	apt := scriptBlock(t, "scripts/apt.sh", "apt_get() {", "\n}\n") + "\n}\n"
	run := scriptBlock(t, "start.sh", "APT_QUIET=(", "\n}\n") + "\n}\n"
	for _, native := range []string{"true", "false"} {
		out, err := runStartupFixture(t, apt+run+`
NATIVE_LINUX=`+native+`; VM_NAME=vm
sudo() { [ "$1" = -n ] && shift; "$@"; }
limactl() { shift 2; "$@"; }
run_privileged FOO="a b" <<'GUEST'
echo "$(declare -F apt_get) $FOO $APT_LOCK_TIMEOUT $NEEDRESTART_SUSPEND"
exit 0
echo after
GUEST
run_privileged <<'GUEST' || echo "RC $?"
false
echo after
GUEST
`)
		if err != nil || !strings.Contains(out, "apt_get a b 300 1\nRC 1\n") || strings.Contains(out, "after") {
			t.Errorf("native %s: %v\n%s", native, err, out)
		}
	}
}

// start.sh runs proxy.sh on every start: apt is used only when nginx is missing.
func TestProxyInstallsNginxOnlyWhenMissing(t *testing.T) {
	block := scriptBlock(t, "scripts/proxy.sh", "if dpkg-query", "\necho \"==> Writing")
	for status, installs := range map[string]bool{"install ok installed": false, "deinstall ok config-files": true, "": true} {
		out, err := runStartupFixture(t, `
dpkg-query() { [ -n "`+status+`" ] && printf '%s' "`+status+`"; }
source() { echo "SOURCE ${1##*/}"; }
apt_get() { echo "APT $*"; }
`+strings.ReplaceAll(block, "${BASH_SOURCE[0]}", "scripts/proxy.sh")+"\n")
		if err != nil {
			t.Fatalf("%q: %s\n%s", status, err, out)
		}
		if strings.Contains(out, "SOURCE apt.sh\nAPT update -qq\nAPT install -y -qq nginx") != installs || strings.Contains(out, "APT") != installs {
			t.Errorf("%q: got\n%s", status, out)
		}
	}
}

// doctor expects the user the sts task runs the pod as, whatever the group.
func TestDoctorAcceptsTheTrustantOwner(t *testing.T) {
	block := scriptBlock(t, "oplugins-truinst/trustant/opsfile.yml", "      OWNER=\"$(stat", "      kubectl -n openserverless get pod/trustant-0")
	for _, tc := range []struct {
		id, owner string
		ok        bool
	}{
		{"echo 1001", "1001", true},
		{"echo 1001", "1000", false},
		{"return 1", "769", true},
		{"return 1", "1000", false},
	} {
		out, _ := runStartupFixture(t, "id() { "+tc.id+"; }\nstat() { [ \"$2\" = %u ] && echo "+tc.owner+" || echo "+tc.owner+":1001; }\ndie() { echo \"DIE $*\"; exit 1; }\n"+block+"echo OK\n")
		if strings.Contains(out, "OK") != tc.ok {
			t.Errorf("id %q owner %s: got %q", tc.id, tc.owner, out)
		}
	}
}

// deploy returns once Trustant answers in the pod, whatever the status code.
func TestDeployWaitsForTrustant(t *testing.T) {
	block := scriptBlock(t, "oplugins-truinst/trustant/opsfile.yml", "        for _ in $(seq 1 180); do", "      - echo \"Trustant image deployed:\"")
	for _, tc := range []struct {
		codes, want string
	}{
		{"000 000 302", "Trustant answers"},
		{"000 401", "Trustant answers"},
		{"", "DIE Trustant did not answer"},
	} {
		// The fake kubectl prints the next code of CODES, then 000 for ever.
		codes := filepath.Join(t.TempDir(), "codes")
		fixture := "printf '%s\\n' " + tc.codes + " > '" + codes + "'\n" +
			"kubectl() { c=\"$(head -1 '" + codes + "')\"; sed -i 1d '" + codes + "'; printf '%s' \"${c:-000}\"; }\n" +
			"sleep() { :; }\ndie() { echo \"DIE $*\"; exit 1; }\n" + block
		if out, _ := runStartupFixture(t, fixture); !strings.Contains(out, tc.want) {
			t.Errorf("codes %q: got %q, want %q", tc.codes, out, tc.want)
		}
	}
	tasks, err := os.ReadFile("oplugins-truinst/trustant/opsfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	if _, undeploy, _ := strings.Cut(string(tasks), "\n  undeploy:"); strings.Contains(strings.SplitN(undeploy, "\n  redeploy:", 2)[0], "/tika") {
		t.Error("undeploy removes tika, which deploy does not create")
	}
}

// doctor asks Ollama at the URL the runtime reads from its .env, which it does
// not source.
func TestDoctorReadsTheOllamaEndpoint(t *testing.T) {
	block := scriptBlock(t, "oplugins-truinst/trustant/opsfile.yml", "      if ! kubectl -n openserverless get svc/ollama", "      if test -f /etc/systemd")
	const fallback = "http://localhost:11434"
	for _, tc := range []struct{ lines, want string }{
		{`OLLAMA_ENDPOINT=http://o:1`, "http://o:1"},
		{`OLLAMA_ENDPOINT="http://o:1"`, "http://o:1"},
		{`OLLAMA_ENDPOINT='http://o:1'`, "http://o:1"},
		{`OLLAMA_ENDPOINT=http://o:1 # host`, "http://o:1"},
		{`OLLAMA_ENDPOINT="http://o:1" # host`, "http://o:1"},
		{"OLLAMA_ENDPOINT=http://o:1\t# host", "http://o:1"},
		{`OLLAMA_ENDPOINT=http://o:1/#a`, "http://o:1/#a"},
		{"OLLAMA_ENDPOINT=http://old:1\nOLLAMA_ENDPOINT=http://o:1", "http://o:1"},
		{`OLLAMA_ENDPOINT=""`, fallback},
		{`OLLAMA_ENDPOINT= # none`, fallback},
		{`# OLLAMA_ENDPOINT=http://o:1`, fallback},
		{`OLLAMA_ENDPOINT=$(touch ran)`, "$(touchran)"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(tc.lines+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The fake kubectl runs the script of `exec` in sh, as in the pod, with a
		// curl that records its URL.
		fixture := "cd '" + filepath.ToSlash(dir) + "'\n" +
			"kubectl() { case \" $* \" in *\" exec \"*) sh -c 'curl() { printf %s \"$4\" > url; }; '\"${!#}\" ;; *) return 1 ;; esac; }\n" +
			"die() { echo \"DIE $*\"; exit 1; }\n" +
			strings.ReplaceAll(block, "/home/trustant/.env", ".env")
		out, err := runStartupFixture(t, fixture)
		got, _ := os.ReadFile(filepath.Join(dir, "url"))
		if string(got) != tc.want+"/api/version" {
			t.Errorf("%q: asked %q, want %q (%v %s)", tc.lines, got, tc.want+"/api/version", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
			t.Errorf("%q: doctor ran the content of .env", tc.lines)
		}
	}
}

// doctor checks the ingress controller the ingress task used, and accepts an
// Ollama outside k3s when the runtime gets an answer from it.
func TestDoctorFollowsTheIngressAndOllama(t *testing.T) {
	block := scriptBlock(t, "oplugins-truinst/trustant/opsfile.yml", "      # The controller the ingress task", "      if test -f /etc/systemd")
	for _, tc := range []struct {
		ingress, present, want string
	}{
		{"traefik", "svc/traefik svc/ollama", "OK"},
		{"traefik", "svc/traefik exec", "OK"},
		{"traefik", "svc/traefik", "DIE Ollama does not answer"},
		{"traefik", "svc/ollama deploy/default-nginx", "DIE Missing Traefik"},
		{"nginx", "deploy/default-nginx exec", "OK"},
		{"nginx", "svc/traefik svc/ollama", "DIE Missing OpenServerless proxy"},
	} {
		// The fake kubectl succeeds when the object it is asked for is present.
		fixture := "PRESENT='" + tc.present + "'\n" +
			"kubectl() { for a in \"$@\"; do case \" $PRESENT \" in *\" $a \"*) return 0 ;; esac; done; return 1; }\n" +
			"die() { echo \"DIE $*\"; exit 1; }\n" +
			strings.ReplaceAll(block, "{{.INGRESS}}", tc.ingress) + "echo OK\n"
		if out, _ := runStartupFixture(t, fixture); !strings.HasPrefix(strings.TrimSpace(out), tc.want) {
			t.Errorf("%s with %q: got %q, want %q", tc.ingress, tc.present, out, tc.want)
		}
	}
}

// The resources of an account and of the cluster hold passwords: they go to kubectl
// through a pipe, and a file that must stay is private before it is written.
func TestGeneratedResourcesExposeNoPassword(t *testing.T) {
	read := func(path string) string {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(content), "\r\n", "\n")
	}
	for path, want := range map[string][]string{
		"oplugins/admin/opsfile.yml":                           {"- rm -f _user-crd.yaml\n", "envsubst -i user-crd.yaml | {{.DRY}} kubectl apply -f -\n"},
		"oplugins/setup/openserverless/system-api/opsfile.yml": {"- rm -f _api.yaml\n", "envsubst -i api-template.yaml | kubectl -n openserverless apply -f -\n"},
		"oplugins/setup/kubernetes/opsfile.yml":                {"- touch _whisk.yaml\n", "- chmod 600 _whisk.yaml\n", "- envsubst -i whisk.yaml -o _whisk.yaml\n"},
	} {
		rest := read(path)
		for _, fragment := range want {
			_, after, ok := strings.Cut(rest, fragment)
			if !ok {
				t.Errorf("%s: %q is missing or out of order", path, fragment)
				break
			}
			rest = after
		}
		for _, file := range []string{"-o _user-crd.yaml", "-o _api.yaml"} {
			if strings.Contains(read(path), file) {
				t.Errorf("%s writes the passwords with %q", path, file)
			}
		}
	}

	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX file modes")
	}
	// What an earlier version left, at the start of run.sh.
	block := scriptBlock(t, "run.sh", "rm -f \"$OPS_ROOT/admin/_user-crd.yaml\"", "\n\n")
	out, err := runStartupFixture(t, "OPS_ROOT=$(mktemp -d); trap 'rm -rf \"$OPS_ROOT\"' EXIT\n"+
		"(\n"+block+"\n)\necho CLEAN\n"+
		"mkdir -p \"$OPS_ROOT\"/admin \"$OPS_ROOT\"/setup/kubernetes \"$OPS_ROOT\"/setup/openserverless/system-api\n"+
		"umask 022; cd \"$OPS_ROOT\"\ntouch admin/_user-crd.yaml setup/openserverless/system-api/_api.yaml setup/kubernetes/_whisk.yaml\n"+
		block+"\nfind . -type f -printf '%m %p\\n'\n")
	if want := "CLEAN\n600 ./setup/kubernetes/_whisk.yaml\n"; err != nil || out != want {
		t.Errorf("run.sh leaves %q (%v), want %q", out, err, want)
	}
}

// deleteuser succeeds for a user with no key in config.json, and fails for any
// other error. ops runs the block with errexit, as the fixture does.
func TestDeleteUserToleratesAMissingConfigKey(t *testing.T) {
	block := scriptBlock(t, "oplugins/admin/opsfile.yml", "        {{.DRY}} kubectl -n openserverless delete wsku/", "\n  adduser:")
	const missing = "error: invalid key: 'someone' - key does not exist in config.json"
	const broken = "error: cannot write config.json: permission denied"
	const deleted = "kubectl -n openserverless delete wsku/someone --ignore-not-found=true"
	for _, tc := range []struct {
		name, dry         string
		kubectlRC         string
		configErr         string
		ok                bool
		calls             string
		message, silenced string
	}{
		{"deleted", "", "0", "", true, "kubectl ops ", "", ""},
		{"no key", "", "0", missing, true, "kubectl ops ", "", missing},
		{"config error", "", "0", broken, false, "kubectl ops ", broken, ""},
		{"kubectl error", "", "1", "", false, "kubectl ", "", ""},
		{"dry run", "echo", "1", broken, true, "", deleted, broken},
	} {
		calls := filepath.ToSlash(filepath.Join(t.TempDir(), "calls"))
		script := "CALLS='" + calls + "'; : > \"$CALLS\"\n" +
			"kubectl() { printf 'kubectl ' >> \"$CALLS\"; return " + tc.kubectlRC + "; }\n" +
			"ops_stub() { printf 'ops ' >> \"$CALLS\"; [ -z \"" + tc.configErr + "\" ] || { echo \"" + tc.configErr + "\" >&2; return 1; }; }\n" +
			"OPS=ops_stub\n" +
			strings.NewReplacer("{{.DRY}}", tc.dry, "{{._username_}}", "someone").Replace(block) + "\n"
		out, err := runStartupFixture(t, script)
		if (err == nil) != tc.ok {
			t.Errorf("%s: error %v, want success %v\n%s", tc.name, err, tc.ok, out)
		}
		got, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.calls {
			t.Errorf("%s: ran %q, want %q", tc.name, got, tc.calls)
		}
		if !strings.Contains(out, tc.message) || tc.silenced != "" && strings.Contains(out, tc.silenced) {
			t.Errorf("%s: unexpected output\n%s", tc.name, out)
		}
		if tc.dry != "" && !strings.Contains(out, "ops_stub -config -r someone") {
			t.Errorf("%s: the config command is not shown\n%s", tc.name, out)
		}
	}
}
