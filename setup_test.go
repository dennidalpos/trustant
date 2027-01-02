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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func runStartupFixture(t *testing.T, script string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if runtime.GOOS == "windows" {
		// The Windows bash launcher starts WSL. Use Git Bash to keep the
		// fixture on the host and avoid booting a registered distribution.
		git, gitErr := exec.LookPath("git")
		if gitErr != nil {
			t.Skip("Git Bash is required on Windows")
		}
		bash = filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe")
		_, err = os.Stat(bash)
	}
	if err != nil {
		t.Skipf("Bash is required: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.Setenv("BASH_ENV", "")
	cmd := exec.CommandContext(ctx, bash, "--noprofile", "--norc", "-euo", "pipefail", "-s")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("Bash fixture timed out: %s", output)
	}
	return string(output), err
}

func TestSetupIgnoresWindowsPathEntries(t *testing.T) {
	raw, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	begin := strings.Index(source, "linux_only_path() {")
	end := strings.Index(source, "\nRC_FILES=")
	if begin < 0 || end <= begin {
		t.Fatal("setup.sh is missing the Windows PATH filter")
	}
	out, err := runStartupFixture(t, "warn() { :; }\nWSL_DISTRO_NAME=fixture\n"+
		"PATH='/usr/bin:/mnt/c/Program Files/nodejs:/mnt/data/bin:/mnt/d:/bin'\n"+
		source[begin:end]+"\nprintf '%s' \"$PATH\"\n")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := "/usr/bin:/mnt/data/bin:/bin"; out != want {
		t.Fatalf("PATH = %q, want %q", out, want)
	}
}

func TestSetupOpsInstallerFixture(t *testing.T) {
	raw, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	_, source, found := strings.Cut(source, `echo "--- Checking ops ---"`+"\n")
	section, _, complete := strings.Cut(source, "# --- 3.")
	if !found || !complete {
		t.Fatal("setup.sh is missing the ops installation section")
	}

	for _, tc := range []struct {
		mode, want string
		fails      bool
	}{
		{mode: "existing", want: "ops resolves the Trustant task source"},
		{mode: "download", want: "could not download the Trustant ops installer", fails: true},
		{mode: "empty", want: "is empty", fails: true},
		{mode: "installer", want: "the Trustant ops installer exited with an error", fails: true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("FIXTURE_HOME", filepath.ToSlash(t.TempDir()))
			t.Setenv("FIXTURE_MODE", tc.mode)
			output, err := runStartupFixture(t, `
export HOME="$FIXTURE_HOME"
if [[ "$OSTYPE" == msys || "$OSTYPE" == cygwin ]]; then HOME=$(cygpath -u "$HOME"); fi
unset OPS_REPO OPS_BRANCH
ARCH=amd64
mkdir -p "$HOME/.local/bin"
if [[ "$FIXTURE_MODE" == existing ]]; then
  printf '#!/bin/bash\necho "OPS_REPO: https://github.com/trustable-ai/openserverless-task"\n' > "$HOME/.local/bin/ops"
  chmod +x "$HOME/.local/bin/ops"
fi
command() { [[ -x "$HOME/.local/bin/ops" && ":$PATH:" == *":$HOME/.local/bin:"* ]]; }
add_to_path() { export PATH="$1:$PATH"; }
ok() { echo "$1"; }
warn() { echo "$1"; }
fail() { echo "$1"; exit 1; }
curl() {
  case "$FIXTURE_MODE" in
    download) echo 'echo partial-installer-ran'; return 18 ;;
    empty) return 0 ;;
    installer) echo 'exit 7' ;;
    *) echo 'unexpected-download'; return 1 ;;
  esac
}
`+section)
			if (err != nil) != tc.fails || !strings.Contains(output, tc.want) || strings.Contains(output, "partial-installer-ran") {
				t.Fatalf("want %q with failure=%t, got %v\n%s", tc.want, tc.fails, err, output)
			}
		})
	}
}

func TestSetupOpenServerlessPromptFixture(t *testing.T) {
	raw, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	_, source, found := strings.Cut(source, "# OpenServerless bash aliases/prompt:")
	guard, _, complete := strings.Cut(source, "\nfi\n")
	if !found || !complete || !strings.Contains(guard, "/mnt/lima-cidata") {
		t.Fatal("setup.sh is missing the OpenServerless prompt block or Lima marker")
	}
	// Execute the production guard with the Lima mount redirected into the
	// fixture's home. The real mount and the user's aliases are never used.
	guard = strings.Replace(guard, "/mnt/lima-cidata", `"$FIXTURE_HOME/lima-cidata"`, 1)

	for _, tc := range []struct {
		name, distro, host     string
		lima, installs, broken bool
	}{
		{name: "native host with matching hostname", host: "trudev"},
		{name: "unrelated WSL", distro: "other-distro", host: "trudev"},
		{name: "Trustant WSL", distro: "trudev", host: "windows", installs: true},
		{name: "unrelated Lima guest", lima: true, host: "other"},
		{name: "Trustant Lima guest", lima: true, host: "lima-trudev", installs: true},
		// A failed download must leave the existing aliases untouched.
		{name: "Trustant WSL, download fails", distro: "trudev", host: "windows", broken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			aliases := filepath.Join(home, ".bash_aliases")
			if err := os.WriteFile(aliases, []byte("existing alias\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.lima {
				if err := os.Mkdir(filepath.Join(home, "lima-cidata"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("WSL_DISTRO_NAME", tc.distro)
			t.Setenv("FIXTURE_HOST", tc.host)
			t.Setenv("FIXTURE_HOME", filepath.ToSlash(home))
			broken := ""
			if tc.broken {
				broken = "1"
			}
			t.Setenv("FIXTURE_BROKEN", broken)
			output, err := runStartupFixture(t, `
export HOME="$FIXTURE_HOME"
hostname() { printf '%s\n' "$FIXTURE_HOST"; }
curl() {
  local out=""
  while [ $# -gt 0 ]; do
    if [ "$1" = -o ]; then out="$2"; shift; fi
    shift
  done
  if [ -n "$FIXTURE_BROKEN" ]; then printf 'partial' >"$out"; return 22; fi
  printf 'OpenServerless fixture alias\n' >"$out"
}
ok() { :; }
warn() { echo "WARN: $1"; }
# OpenServerless bash aliases/prompt:`+guard+"\nfi\n")
			if err != nil {
				t.Fatalf("execute setup prompt block: %v\n%s", err, output)
			}
			if strings.Contains(output, "WARN:") != tc.broken {
				t.Fatalf("warning printed = %t, want %t\n%s", !tc.broken, tc.broken, output)
			}
			want := "existing alias\n"
			if tc.installs {
				want = "OpenServerless fixture alias\n"
			}
			got, err := os.ReadFile(aliases)
			if err != nil || string(got) != want {
				t.Fatalf("aliases = %q, err = %v, want %q", got, err, want)
			}
		})
	}
}

func TestStartOpenWhiskReadinessFixture(t *testing.T) {
	raw, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	_, source, found := strings.Cut(source, "\nwait_for_openwhisk() {\n")
	body, _, complete := strings.Cut(source, "\n}\n\n")
	if !found || !complete {
		t.Fatal("start.sh is missing the OpenWhisk readiness function")
	}

	// Run the actual guest script with fixture commands. Every HTTP request
	// must retain the loopback override and the expected ingress hostname.
	const fixture = `
NATIVE_LINUX=false
run_privileged() { while IFS= read -r line; do :; done; }
run_guest() { "$@"; }
ok() { printf '%s\n' "$1"; }
seq() { printf '1\n2\n'; }
sleep() { :; }
curl() {
    if [[ "$1" != --resolve || "$2" != miniops.me:80:127.0.0.1 ]]; then
        return 22
    fi
    case "${!#}" in
        http://miniops.me)
            case "$FIXTURE_RESPONSE" in
                no-ingress) return 7 ;;
                # Answers only once a prune between probe rounds ran.
                stale-rule) [[ -e "$FIXTURE_DIR/pruned" ]] ;;
            esac
            ;;
        http://miniops.me/api/info)
            if [[ "$FIXTURE_RESPONSE" == wrong-backend ]]; then
                printf '{"description":"Other service"}\n'
            else
                printf '{"description":"OpenWhisk"}\n'
            fi
            ;;
        *)
            return 22
            ;;
    esac
}
jq() {
    [[ "$*" == "-r .description" ]]
    IFS= read -r response
    case "$response" in
        '{"description":"OpenWhisk"}') printf 'OpenWhisk\n' ;;
        '{"description":"Other service"}') printf 'Other service\n' ;;
        *) return 1 ;;
    esac
}
fail() { printf '%s\n' "$1" >&2; exit 1; }
# The first call happens before any probe; only a later one clears the rule.
prune_stale_hostport_chains() {
    echo prune >>"$FIXTURE_DIR/prunes"
    if [[ $(wc -l <"$FIXTURE_DIR/prunes") -gt 1 ]]; then : >"$FIXTURE_DIR/pruned"; fi
}
export -f seq sleep curl jq prune_stale_hostport_chains
`
	for _, tc := range []struct {
		response, message string
		succeeds          bool
	}{
		{"ready", "OpenWhisk is serving on http://miniops.me in the VM", true},
		{"stale-rule", "OpenWhisk is serving on http://miniops.me in the VM", true},
		{"no-ingress", "http://miniops.me never answered in the VM", false},
		{"wrong-backend", "never reported description OpenWhisk (last: Other service)", false},
	} {
		t.Run(tc.response, func(t *testing.T) {
			t.Setenv("FIXTURE_RESPONSE", tc.response)
			t.Setenv("FIXTURE_DIR", t.TempDir())
			output, err := runStartupFixture(t, fixture+"\nwait_for_openwhisk() {\n"+body+"\n}\nwait_for_openwhisk\n")
			if (err == nil) != tc.succeeds || !strings.Contains(output, tc.message) {
				t.Fatalf("readiness err = %v, want success = %t and output containing %q\n%s", err, tc.succeeds, tc.message, output)
			}
			if !tc.succeeds && strings.Contains(output, "OpenWhisk is serving") {
				t.Fatalf("readiness reported success after failure:\n%s", output)
			}
		})
	}
}

func TestSetupInstallsCheckedOutOpenServerlessMCP(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(content)
	if strings.Contains(setup, "git+https://github.com/apache/openserverless-mcp.git") ||
		strings.Contains(setup, "github:apache/openserverless-mcp") {
		t.Fatal("setup.sh must not overwrite the local OpenServerless MCP with a direct GitHub install")
	}
	if !strings.Contains(setup, `cd mcp && npm pack`) {
		t.Fatal("setup.sh must package the vendored mcp directory")
	}
	if !strings.Contains(setup, `secret-unbind`) {
		t.Fatal("setup.sh must verify a Trustant-only MCP registration")
	}
	// Trustant never uses MongoDB (upstream trustant/trustant#230): setup only
	// uninstalls the MCP server older setups installed.
	if strings.Contains(setup, `mongodb-mcp-server@`) ||
		!strings.Contains(setup, `npm uninstall -g --prefix "$NPM_GLOBAL_PREFIX" mongodb-mcp-server`) {
		t.Fatal("setup.sh must not install the MongoDB MCP server, and must uninstall it")
	}
	// WHY: the browser MCP and its Playwright/Chromium runtime were removed.
	// The e2e harness keeps its own @playwright/test dependency, which lives in
	// the root package.json and must never be reintroduced here.
	if strings.Contains(setup, "trustant-browser-mcp") ||
		strings.Contains(setup, "playwright") ||
		strings.Contains(setup, "chromium") {
		t.Fatal("setup.sh must not install the removed browser MCP or a Chromium runtime")
	}
	if !strings.Contains(setup, `install -m 0755 image/redis-mcp "$MCP_BIN/trustant-redis-mcp"`) {
		t.Fatal("setup.sh must install the Trustant Redis namespace wrapper")
	}
	if strings.Contains(setup, `git -C acp`) || strings.Contains(setup, `git -C mcp`) {
		t.Fatal("setup.sh must consume mounted source without following host-only Git metadata")
	}
	if !strings.Contains(setup, `(cd acp && ./setup.sh)`) {
		t.Fatal("setup.sh must build TruACP from the vendored sources")
	}
}

func TestRedisMCPNamespaceWrapperIsInstalledInVMAndImage(t *testing.T) {
	setupContent, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	dockerContent, err := os.ReadFile(filepath.Join("image", "Dockerfile"))
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	if !strings.Contains(string(setupContent), `image/redis-mcp "$MCP_BIN/trustant-redis-mcp"`) {
		t.Fatal("VM setup must install the Redis MCP namespace wrapper")
	}
	if !strings.Contains(string(dockerContent), `COPY redis-mcp /usr/local/bin/trustant-redis-mcp`) {
		t.Fatal("production image must install the Redis MCP namespace wrapper")
	}
}

func TestSetupConfiguresUserOwnedNPMGlobalPrefix(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(content)
	for _, required := range []string{
		`NPM_DEFAULT_PREFIX="$HOME/.npm-global"`,
		`NPM_CONFIGURED_PREFIX="${NPM_CONFIG_PREFIX:-}"`,
		`NPM_CONFIGURED_PREFIX="$(npm config get prefix`,
		`mkdir -p "$prefix/bin" "$prefix/lib/node_modules"`,
		`stat -c '%u' "$prefix"`,
		`npm_prefix_is_compatible "$NPM_CONFIGURED_PREFIX"`,
		`export NPM_CONFIG_PREFIX="$NPM_GLOBAL_PREFIX"`,
		`npm config set prefix "$NPM_GLOBAL_PREFIX" --location=user`,
		`export PATH="$NPM_GLOBAL_BIN:$PATH"`,
		`if ! grep -qF "$IMAGE_PATH" "$shell_rc"`,
		`IMAGE_PATH="\$HOME/.local/bin:${NPM_GLOBAL_BIN}:`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh is missing npm-prefix fragment %q", required)
		}
	}
	if strings.Contains(setup, `--prefix "$HOME/.local"`) {
		t.Fatal("setup.sh global npm installs must consume the selected npm prefix")
	}
	if strings.Contains(setup, "sudo npm") {
		t.Fatal("setup.sh must never require sudo for a global npm install")
	}
	configureAt := strings.Index(setup, `npm config set prefix "$NPM_GLOBAL_PREFIX"`)
	firstGlobalInstallAt := strings.Index(setup, "npm install -g")
	if configureAt < 0 || firstGlobalInstallAt < 0 || configureAt > firstGlobalInstallAt {
		t.Fatal("setup.sh must configure and export the npm prefix before global npm installs")
	}

	acpContent, err := os.ReadFile(filepath.Join("acp", "setup.sh"))
	if err != nil {
		t.Fatalf("read acp/setup.sh: %s", err)
	}
	acpSetup := string(acpContent)
	if !strings.Contains(acpSetup, `GLOBAL_PREFIX=$(npm config get prefix)`) {
		t.Fatal("acp/setup.sh must consume the caller-selected npm prefix")
	}
	if strings.Contains(acpSetup, ".npm-global") {
		t.Fatal("acp/setup.sh must not define a competing persistent npm-prefix default")
	}
}

// pi.version owns the integrity-pinned upstream Pi CLI, so repository setup
// must install and verify it before the nested installer builds only pi-acp.
func TestSetupChecksUpstreamPiBeforeNestedACPBuild(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(content)

	nestedBuildAt := strings.Index(setup, `(cd acp && ./setup.sh)`)
	if nestedBuildAt < 0 {
		t.Fatal("setup.sh must build the nested acp installer")
	}
	piCheckAt := strings.Index(setup, `command -v pi &>/dev/null`)
	if piCheckAt < 0 {
		t.Fatal("setup.sh must verify the pi CLI is installed")
	}
	if piCheckAt > nestedBuildAt {
		t.Fatal("setup.sh must check upstream pi before acp/setup.sh builds pi-acp")
	}

	versions, err := os.ReadFile(filepath.Join("acp", "pi.version"))
	if err != nil {
		t.Fatalf("read acp/pi.version: %s", err)
	}
	hasUpstreamPi := false
	for _, line := range strings.Split(string(versions), "\n") {
		spec := strings.TrimSpace(line)
		if i := strings.Index(spec, "#"); i >= 0 {
			spec = strings.TrimSpace(spec[:i])
		}
		if strings.HasPrefix(spec, "@earendil-works/pi-coding-agent@") {
			hasUpstreamPi = true
		}
	}
	if !hasUpstreamPi {
		t.Fatal("pi.version must pin the upstream @earendil-works/pi-coding-agent package")
	}
}

// Claude Code is proprietary: neither setup.sh nor the image (which installs
// acp/pi.version too) may install it. TruACP installs it on demand after the
// user accepts Anthropic's terms.
func TestSetupNeverInstallsClaudeCode(t *testing.T) {
	versions, err := os.ReadFile(filepath.Join("acp", "pi.version"))
	if err != nil {
		t.Fatalf("read acp/pi.version: %s", err)
	}
	for _, line := range strings.Split(string(versions), "\n") {
		spec := line
		if i := strings.Index(spec, "#"); i >= 0 {
			spec = spec[:i]
		}
		spec = strings.TrimSpace(spec)
		if strings.HasPrefix(spec, "@anthropic-ai/") || strings.Contains(spec, "claude-agent-acp") {
			t.Fatalf("acp/pi.version must not install Claude Code: %q", spec)
		}
	}
	setup, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	if strings.Contains(string(setup), "command -v claude") {
		t.Fatal("setup.sh must not require the claude CLI")
	}
}

// Ubuntu's stock ~/.bashrc returns early for non-interactive shells, so a PATH
// line appended only there never runs under `bash -lc`. ~/.profile is what
// actually carries the toolchain into a login shell.
func TestSetupWritesImagePathToProfileNotOnlyBashrc(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(content)
	for _, required := range []string{
		`for shell_rc in "$HOME/.profile" "$HOME/.bashrc"`,
		`grep -qF "$IMAGE_PATH" "$shell_rc"`,
		`echo "export PATH=\"$IMAGE_PATH\"" >> "$shell_rc"`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh is missing login-shell PATH fragment %q", required)
		}
	}
	if strings.Contains(setup, `echo "export PATH=\"$IMAGE_PATH\"" >> "$HOME/.bashrc"`) {
		t.Fatal("setup.sh must not write the image PATH to ~/.bashrc alone")
	}
}

func TestRuntimeInstallsPortRecoveryDependencyInVMAndImage(t *testing.T) {
	setupContent, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(setupContent)
	for _, required := range []string{
		`command -v lsof`,
		`APT_MISSING+=(lsof)`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh must install the launch port-recovery dependency: missing %q", required)
		}
	}

	dockerContent, err := os.ReadFile(filepath.Join("image", "Dockerfile"))
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	if !strings.Contains(string(dockerContent), "vim lsof libatomic1") {
		t.Fatal("production image must contain lsof for orphaned TruACP/Vite listener recovery")
	}
}

// TestPythonMCPServersPinTheMCPSDK guards the constraint that keeps postgres-mcp,
// redis-mcp-server, and mcp-server-milvus on the 1.x MCP SDK. All three declare
// an open (or absent) upper bound but import `mcp.server.fastmcp`, which mcp 2.x
// renamed; unconstrained they resolve mcp 2.x and die at import, surfacing only
// as a reduced server count in the agent runtime. The import probe is asserted
// for the same reason: without it a broken resolution passes setup silently.
func TestPythonMCPServersPinTheMCPSDK(t *testing.T) {
	setupContent, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	dockerContent, err := os.ReadFile(filepath.Join("image", "Dockerfile"))
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	for name, content := range map[string]string{
		"setup.sh":         string(setupContent),
		"image/Dockerfile": string(dockerContent),
	} {
		for _, required := range []string{
			"postgres-mcp==0.3.0|--with|mcp<2|--overrides|",
			"pglast==7.21",
			"redis-mcp-server==0.5.1|--with|mcp<2",
			"|--with|mcp<2\"",
			"postgres-mcp:postgres_mcp",
			"redis-mcp-server:src.main",
			"mcp-server-milvus:mcp_server_milvus",
		} {
			if !strings.Contains(content, required) {
				t.Fatalf("%s is missing pinned Python MCP fragment %q", name, required)
			}
		}
	}
	// The interpreter pin belongs to the VM setup path: postgres-mcp requires
	// pglast 7.x, which ships no cp313 wheel. The image already pins
	// /usr/bin/python3 explicitly.
	if !strings.Contains(string(setupContent), `uv tool install --python "$UV_PYTHON_PIN"`) {
		t.Fatal("setup.sh does not pin the uv interpreter for the Python MCP servers")
	}
	if !strings.Contains(string(dockerContent), "uv tool install --python /usr/bin/python3") {
		t.Fatal("image/Dockerfile does not pin the uv interpreter for the Python MCP servers")
	}
}

func TestImageCopiesOllamaCPURunner(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("image", "Dockerfile"))
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	if !strings.Contains(string(content), "COPY --from=loader /usr/local/lib/ollama/llama-server /usr/local/lib/ollama/") {
		t.Fatal("image/Dockerfile must copy the llama-server executable with the CPU libraries")
	}
}

func TestGitHubCLIIsPinnedForVMAndImage(t *testing.T) {
	setupContent, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	dockerContent, err := os.ReadFile(filepath.Join("image", "Dockerfile"))
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	// image/Dockerfile owns the literal pin and checksums; setup.sh must read
	// them from it rather than duplicating the values, so the VM and the pod
	// install the same verified GitHub CLI. Asserting the literal in both files
	// would force exactly the drift this contract exists to prevent.
	for _, required := range []string{
		"ARG GH_VERSION=2.107.0",
		"ARG GH_SHA_AMD64=",
		"ARG GH_SHA_ARM64=",
	} {
		if !strings.Contains(string(dockerContent), required) {
			t.Fatalf("image/Dockerfile is missing pinned GitHub CLI fragment %q", required)
		}
	}

	setup := string(setupContent)
	for _, required := range []string{
		"GH_VERSION GH_SHA_AMD64 GH_SHA_ARM64",
		`read_arg "$v"`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh must read the GitHub CLI pin from image/Dockerfile, missing %q", required)
		}
	}
	if strings.Contains(setup, "GH_VERSION=2.107.0") {
		t.Fatal("setup.sh must not hardcode GH_VERSION; it reads the pin from image/Dockerfile")
	}

	for name, content := range map[string]string{
		"setup.sh":         setup,
		"image/Dockerfile": string(dockerContent),
	} {
		for _, required := range []string{
			"gh_${GH_VERSION}_linux_",
			"sha256sum -c -",
		} {
			if !strings.Contains(content, required) {
				t.Fatalf("%s is missing pinned GitHub CLI fragment %q", name, required)
			}
		}
	}
}

func TestSetupSelectsAvailableKubernetesClient(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(content)
	for _, required := range []string{
		`KUBECTL_CMD=(kubectl)`,
		`KUBECTL_CMD=(k3s kubectl)`,
		`KUBECONFIG="$KUBECONFIG_FILE" "${KUBECTL_CMD[@]}" "$@"`,
		`local k3s API did not become ready`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh is missing portable Kubernetes setup fragment %q", required)
		}
	}
	if strings.Contains(setup, `KUBECONFIG="$KUBECONFIG_FILE" kubectl`) {
		t.Fatal("setup.sh must not assume a standalone kubectl binary")
	}
	for _, forbidden := range []string{
		`systemd-resolved`,
		`/etc/systemd/resolved.conf.d`,
		`systemctl restart`,
		`get svc kube-dns`,
	} {
		if strings.Contains(setup, forbidden) {
			t.Fatalf("setup.sh must not change VM DNS or systemd state: found %q", forbidden)
		}
	}
}

// Upstream c5e98d7b: a transient read error off the mount (drvfs on WSL)
// aborted the ollama extraction half-way, leaving a bin/ollama that reported
// its version without lib/ollama or the unit, and the next start accepted it as
// installed. The extraction must be staged and retried, and "installed" must
// mean the unit exists too.
func TestStartStagesAndRetriesOllamaExtraction(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	start := string(content)
	for _, required := range []string{
		`staging="$(mktemp -d /usr/local/.ollama-XXXXXX)"`,
		`tar -xf - -C "$staging"`,
		`[ -x "$staging/bin/ollama" ]`,
		`mv -f "$staging/bin/ollama" /usr/local/bin/ollama`,
		`[ -f /etc/systemd/system/ollama.service ] &&`,
		`attempt=$((attempt + 1))`,
	} {
		if !strings.Contains(start, required) {
			t.Fatalf("start.sh is missing ollama staging fragment %q", required)
		}
	}
	if strings.Contains(start, `tar -xf - -C /usr/local`) {
		t.Fatal("start.sh must not extract the ollama tarball straight into /usr/local")
	}
}

func TestStartInitializesRuntimeSourcesOnHost(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	start := string(content)
	for _, required := range []string{
		// Not the whole command line: start.sh threads `-c core.autocrlf=false
		// -c core.eol=lf` between `git -C "$MOUNT_DIR"` and the subcommand so a
		// fresh Windows checkout lands as LF. What must hold is that both
		// mcp and acp are vendored; both leaves must be verified.
		`[[ -f "$MOUNT_DIR/mcp/package.json" ]]`,
		`[[ -f "$MOUNT_DIR/acp/package.json" ]]`,
		`check_runtime_sources`,
	} {
		if !strings.Contains(start, required) {
			t.Fatalf("start.sh is missing portable TruACP source setup fragment %q", required)
		}
	}
	// No runtime source may need a submodule update any more.
	if strings.Contains(start, `submodule update --init --recursive mcp`) {
		t.Fatal("start.sh must not initialise mcp as a submodule: it is vendored")
	}
}

// WHY: ssh.sh is the user-facing wrapper — it takes no command and always ends
// in `exec bash`. start.sh once probed reachability with `./ssh.sh true` (now scripts/ssh.sh), whose
// argument was ignored, so the probe opened an interactive shell and blocked the
// rest of the run: `./start.sh -v` never reached the step that opens VS Code and
// the user was dropped into a VM shell with no error explaining it.
func TestStartDoesNotShellOutToSSHScript(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	// Comments explain why the call is forbidden, so only executable lines count.
	var code []string
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			code = append(code, line)
		}
	}
	start := strings.Join(code, "\n")

	// The echoed help line naming ./scripts/ssh.sh for the user is fine; invoking it is
	// not. Only the call forms are rejected.
	for _, forbidden := range []string{`./scripts/ssh.sh true`, `if ./scripts/ssh.sh`, `./scripts/ssh.sh >`} {
		if strings.Contains(start, forbidden) {
			t.Fatalf("start.sh must not invoke ssh.sh (%q): it always execs an interactive shell and would block the start", forbidden)
		}
	}
	// Reachability is proven over ssh with the support-dir identity, because that
	// is the path VS Code Remote-SSH takes. limactl would succeed even when ssh
	// could not connect.
	if !strings.Contains(start, "probe_ssh") {
		t.Fatal("start.sh must probe ssh reachability directly, via probe_ssh")
	}
	// BatchMode keeps a missing or unauthorized key a failure rather than a
	// password prompt that would hang an unattended start.
	if !strings.Contains(start, "BatchMode=yes") {
		t.Fatal("the ssh probe must use BatchMode=yes, or a key problem hangs on a password prompt")
	}
}

func TestStartAllocatesBuildCapableLimaDisk(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	start := string(content)
	if !strings.Contains(start, `disk: "60GiB"`) {
		t.Fatal("start.sh must leave enough disk headroom for k3s and repeated Trustant image imports")
	}
	if strings.Contains(start, `disk: "40GiB"`) {
		t.Fatal("start.sh must not recreate trudev with the DiskPressure-prone 40 GiB allocation")
	}
}

func TestStartProxyPreservesTruACPWebSocketUpgrades(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	start := string(content)
	for _, required := range []string{
		`proxy_set_header Upgrade \$http_upgrade;`,
		`proxy_set_header Connection "upgrade";`,
		`proxy_buffering off;`,
		`proxy_request_buffering off;`,
		`proxy_read_timeout 600s;`,
		`proxy_send_timeout 600s;`,
	} {
		if !strings.Contains(start, required) {
			t.Fatalf("start.sh port-8080 proxy is missing TruACP WebSocket fragment %q", required)
		}
	}
}

func TestRunGeneratesBuildMetadataForCleanWorktree(t *testing.T) {
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatalf("read run.sh: %s", err)
	}
	run := string(content)
	for _, required := range []string{
		`write_dev_build_metadata`,
		`TRUSTANT_BUILD_BRANCH`,
		`> _build.txt`,
	} {
		if !strings.Contains(run, required) {
			t.Fatalf("run.sh is missing clean-worktree build metadata fragment %q", required)
		}
	}
	// The metadata used to be written only when _build.txt was missing or
	// empty (`[[ -s _build.txt ]] || write_dev_build_metadata`). A reused
	// worktree carries an ignored _build.txt from an earlier image build, so
	// that left Air running with stale release metadata. Size alone is still
	// not a valid reason to skip; the only sanctioned skip is an exact HEAD
	// tag match, below.
	if strings.Contains(run, `[[ -s _build.txt ]] || write_dev_build_metadata`) {
		t.Fatal("run.sh must not skip _build.txt regeneration merely because one already exists")
	}
	// Regeneration now runs through ensure_build_metadata, which keeps release
	// metadata when HEAD is exactly the tag it was built from.
	body := run[strings.Index(run, "write_dev_build_metadata() {"):]
	if !strings.Contains(body, "\nensure_build_metadata\n") {
		t.Fatal("run.sh must call ensure_build_metadata before starting Air")
	}
	for _, required := range []string{
		`git describe --exact-match --tags HEAD`,
		// An untagged HEAD yields an empty tag, and `grep ""` matches any
		// non-empty file. Without this guard every untagged dev checkout would
		// keep whatever stale release metadata the worktree carried.
		`[[ -n "$tag" ]] || return 1`,
		// Missing/empty _build.txt must still regenerate.
		`[[ -s _build.txt ]] || return 1`,
		// -F: a tag like v0.4.0 is a literal; as a regex the dots would match
		// unrelated builds.
		`grep -qF "$tag" _build.txt`,
	} {
		if !strings.Contains(run, required) {
			t.Fatalf("run.sh is missing HEAD-tag build metadata guard fragment %q", required)
		}
	}
}

func TestRunRestoresSelectedNPMGlobalPrefix(t *testing.T) {
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatalf("read run.sh: %s", err)
	}
	run := string(content)
	for _, required := range []string{
		`NPM_GLOBAL_PREFIX="${NPM_CONFIG_PREFIX:-$(npm config get prefix`,
		`export NPM_CONFIG_PREFIX="$NPM_GLOBAL_PREFIX"`,
		`export PATH="$HOME/.local/bin:$NPM_GLOBAL_PREFIX/bin:$PATH"`,
		`for runtime_command in pi pi-acp`,
		`is missing from the configured npm prefix`,
	} {
		if !strings.Contains(run, required) {
			t.Fatalf("run.sh is missing npm runtime PATH fragment %q", required)
		}
	}
}

func TestStartInstallsPinnedKubefwdForSupportedArchitectures(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatalf("read start.sh: %s", err)
	}
	start := string(content)
	for _, required := range []string{
		`KUBEFWD_VERSION="1.25.18"`,
		`kubefwd_Linux_${archive_arch}.tar.gz`,
		`KUBEFWD_SHA_AMD64=`,
		`KUBEFWD_SHA_ARM64=`,
		`sha256sum -c -`,
		`/usr/local/bin/kubefwd`,
		`ensure_kubefwd`,
	} {
		if !strings.Contains(start, required) {
			t.Fatalf("start.sh is missing pinned kubefwd fragment %q", required)
		}
	}
}

func TestRunOwnsOneNamespaceWideKubefwd(t *testing.T) {
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatalf("read run.sh: %s", err)
	}
	run := string(content)
	if got := strings.Count(run, "kubefwd svc"); got != 1 {
		t.Fatalf("run.sh must start exactly one kubefwd process, found %d", got)
	}
	for _, required := range []string{
		`-f 'metadata.name!=trustant-svc'`,
		`--kubeconfig "$KUBECONFIG_FILE"`,
		`-n openserverless`,
		`getent ahostsv4 "$FORWARD_PROBE_SERVICE"`,
		`grep -q '^127\.'`,
		`KUBEFWD_PID_FILE=`,
		`printf "%s\n" "$$"`,
		`exec "$@"`,
		`kill_kubefwd "$KUBEFWD_PID"`,
		`printf '%s\n' "$KUBEFWD_PID" >"$KUBEFWD_SAVED_PID"`,
		`cp /etc/hosts "$KUBEFWD_SAVED_HOSTS"`,
		`trap 'exit 130' INT TERM HUP`,
		`wait "$KUBEFWD_SUDO_PID"`,
		`tail -n 80 "$KUBEFWD_LOG"`,
	} {
		if !strings.Contains(run, required) {
			t.Fatalf("run.sh is missing kubefwd lifecycle fragment %q", required)
		}
	}

	// A forwarder left by an earlier run holds the loopback addresses and
	// /etc/hosts entries the new one needs, so the spawn below dies before its
	// supervisor can record a child PID. Step 1's lsof sweep cannot catch it:
	// kubefwd excludes trustant-svc precisely so it never binds 8910/5173/4096.
	for _, required := range []string{
		`reap_stale_kubefwd`,
		`pgrep -x kubefwd`,
		`sudo -n kill -INT "$pid"`,
	} {
		if !strings.Contains(run, required) {
			t.Fatalf("run.sh is missing stale-kubefwd reaping fragment %q", required)
		}
	}
	// The reaper is worthless after the fact -- it must run before the spawn.
	if call := strings.Index(run, "\nreap_stale_kubefwd\n"); call < 0 {
		t.Fatal("run.sh must call reap_stale_kubefwd, not merely define it")
	} else if spawn := strings.Index(run, "kubefwd svc"); call > spawn {
		t.Fatal("run.sh must reap leftover kubefwd processes before starting its own")
	}
	// SIGKILL skips kubefwd's /etc/hosts restoration, so it is the last resort:
	// only kill_kubefwd may send it, after SIGINT, and whoever calls it must
	// restore /etc/hosts when it had to (upstream b1c2772c).
	killer := run[strings.Index(run, "kill_kubefwd() {"):]
	killer = killer[:strings.Index(killer, "\n}\n")]
	sigint, sigkill := strings.Index(killer, `kill -INT "$pid"`), strings.Index(killer, `kill -KILL "$pid"`)
	if sigint < 0 || sigkill < sigint || !strings.Contains(killer, "KUBEFWD_KILLED=1") {
		t.Fatal("kill_kubefwd must send SIGINT, then SIGKILL, and record the forced kill")
	}
	if strings.Count(run, "kill -KILL") != 1 || strings.Contains(run, "kill -9 \"") {
		t.Fatal("only kill_kubefwd may SIGKILL kubefwd")
	}
	if strings.Count(run, `KUBEFWD_KILLED" == 1 ]]; then restore_hosts; fi`) != 2 {
		t.Fatal("the cleanup trap and reap_stale_kubefwd must both restore /etc/hosts after a forced kill")
	}
}

// While sudo checks its policy an unprivileged kill -0 on it fails, so run.sh asks
// /proc whether the supervisor is there, and never waits for ever for one that
// does not end (upstream fe2889dd).
func TestRunStopsTheKubefwdSupervisor(t *testing.T) {
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), `kill -0 "$KUBEFWD_SUDO_PID"`) {
		t.Error("run.sh must ask sudo_alive, not kill -0, whether the supervisor is there")
	}
	block := scriptBlock(t, "run.sh", "sudo_alive() {", "\n") + "\n" +
		scriptBlock(t, "run.sh", "stop_kubefwd_supervisor() {", "\n}\n") + "\n}\n"
	const stays = "is still running"
	for _, tc := range []struct{ name, sudo, want string }{
		{"ends on TERM", `shift; "$@"`, ""},
		{"cannot be signalled", "return 1", stays},
	} {
		// kill fails as it does on a process of root; the pauses between the checks
		// are short, and the supervisor outlives the fixture unless it is stopped.
		out, err := runStartupFixture(t, "command sleep 30 >/dev/null 2>&1 &\nKUBEFWD_SUDO_PID=$!\n"+
			"trap 'builtin kill -KILL $KUBEFWD_SUDO_PID 2>/dev/null || true' EXIT\n"+
			"kill() { return 1; }\nsleep() { command sleep 0.01; }\n"+
			"sudo() { [ \"$2\" != kill ] || { shift 2; set -- x builtin kill \"$@\"; }; "+tc.sudo+"; }\n"+
			block+"sudo_alive $KUBEFWD_SUDO_PID && echo ALIVE\nstop_kubefwd_supervisor\nwait\necho DONE\n")
		if err != nil || !strings.HasPrefix(out, "ALIVE\n") || !strings.HasSuffix(out, "DONE\n") {
			t.Errorf("%s: %v\n%s", tc.name, err, out)
		}
		if strings.Contains(out, stays) != (tc.want != "") {
			t.Errorf("%s: unexpected output\n%s", tc.name, out)
		}
	}
}

// After a forced kill, run.sh removes only the kubefwd entries from /etc/hosts:
// the snapshot it compares against can be days old, so copying it back would
// undo every change made since. The file as it was is kept as a backup.
func TestRunRestoreHostsRemovesOnlyKubefwdEntries(t *testing.T) {
	block := scriptBlock(t, "run.sh", "restore_hosts() {", "\n}\n") + "\n}\n"
	dir := filepath.ToSlash(t.TempDir())
	saved := "127.0.0.1 localhost\n127.0.1.1 host\n10.0.0.5 nas\n"
	current := "127.0.0.1 localhost\n127.0.1.1 host\n10.0.0.5 nas\n" +
		"127.1.27.1 minio minio.openserverless\n192.168.1.9 added-later\n127.1.27.2 redis\n"
	for name, body := range map[string]string{"saved": saved, "hosts": current} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runStartupFixture(t, "sudo() { shift; \"$@\"; }\nKUBEFWD_SAVED_HOSTS=\""+dir+"/saved\"\n"+
		block+"restore_hosts \""+dir+"/hosts\"\n")
	if err != nil {
		t.Fatalf("restore_hosts: %v\n%s", err, out)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "hosts"))
	if want := saved + "192.168.1.9 added-later\n"; string(got) != want {
		t.Fatalf("hosts = %q, want %q\n%s", got, want, out)
	}
	backup, _ := os.ReadFile(filepath.Join(dir, "hosts.trustant-bak"))
	if string(backup) != current {
		t.Fatalf("backup = %q, want the file as it was", backup)
	}
}

// A script documented as ./<name> is unusable from a fresh clone unless the
// executable bit is recorded in the index. run.sh and screenshot.sh both
// shipped as 100644 while being 755 on the author's disk, so the defect was
// invisible locally and broke only for everyone else. Listed explicitly rather
// than derived from a shebang scan: several *.sh files carry a shebang but are
// sourced or never invoked directly, and those must stay non-executable.
func TestDocumentedEntrypointsAreExecutableInGit(t *testing.T) {
	for _, name := range []string{
		"run.sh", "scripts/screenshot.sh", "start.sh", "setup.sh",
		"build.sh", "hotfix.sh", "publish.sh", "scripts/ssh.sh",
	} {
		out, err := exec.Command("git", "ls-files", "-s", "--", name).Output()
		if err != nil {
			t.Skipf("git ls-files unavailable: %s", err)
		}
		fields := strings.Fields(string(out))
		if len(fields) == 0 {
			t.Errorf("%s is not tracked", name)
			continue
		}
		if fields[0] != "100755" {
			t.Errorf("%s is documented as ./%s but is mode %s in git; run: git update-index --chmod=+x %s",
				name, name, fields[0], name)
		}
	}
}

func TestSetupInstallsGlobalPinnedMilvusCli(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	setup := string(content)
	for _, required := range []string{
		`MILVUS_CLI_VERSION="1.2.1"`,
		`UV_TOOL_BIN_DIR=/usr/local/bin`,
		`"milvus-cli==${MILVUS_CLI_VERSION}"`,
		`/usr/local/bin/milvus_cli`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh is missing global Milvus CLI fragment %q", required)
		}
	}
	if strings.Contains(setup, `UV_TOOL_BIN_DIR="$LOCAL_BIN" uv tool install milvus-cli`) {
		t.Fatal("setup.sh must not install the upstream milvus_cli into the managed wrapper directory")
	}
}

func TestMilvusMCPUsesPinnedTrustantFork(t *testing.T) {
	setupData, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %s", err)
	}
	dockerData, err := os.ReadFile("image/Dockerfile")
	if err != nil {
		t.Fatalf("read image/Dockerfile: %s", err)
	}
	setup := string(setupData)
	dockerfile := string(dockerData)
	const repository = "https://github.com/trustable-ai/mcp-server-milvus.git"
	const revision = "a7e624f3057a0d739528bca3ed92504943224ceb"
	if !strings.Contains(dockerfile, repository) || !strings.Contains(dockerfile, revision) {
		t.Fatal("image/Dockerfile must own the pinned Trustant Milvus MCP fork")
	}
	for name, source := range map[string]string{"setup.sh": setup, "image/Dockerfile": dockerfile} {
		if strings.Contains(source, "github.com/zilliztech/mcp-server-milvus") {
			t.Fatalf("%s still installs the upstream Milvus MCP directly", name)
		}
	}
	// WHY: setup must consume the Dockerfile-owned source identity rather than
	// grow a second hardcoded install that can diverge from the pod.
	for _, required := range []string{"MILVUS_MCP_REPO", "MILVUS_MCP_REF"} {
		if !strings.Contains(setup, `read_arg "$v"`) || !strings.Contains(setup, required) {
			t.Fatalf("setup.sh does not consume Dockerfile variable %s", required)
		}
	}
	for _, required := range []string{
		`MILVUS_MCP_RECEIPT="$(uv tool dir)/mcp-server-milvus/uv-receipt.toml"`,
		`UV_INSTALL_ARGS+=(--force)`,
		`installed Milvus MCP does not match`,
	} {
		if !strings.Contains(setup, required) {
			t.Fatalf("setup.sh is missing Milvus MCP source reconciliation %q", required)
		}
	}
}

func TestScriptSpecificationsLiveUnderSpec(t *testing.T) {
	for _, name := range []string{"setup.md", "run.md", "start.md"} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("obsolete root specification %s still exists", name)
		}
		path := filepath.Join("spec", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read relocated specification %s: %s", path, err)
		}
		if !strings.Contains(string(data), "repository-root") {
			t.Fatalf("%s must identify the top-level script it specifies", path)
		}
	}
}

// The task source `ops` uses is wired into the binary: n7s.co/get-ops-tru pins
// trustable-ai/openserverless-task, while the similarly-named n7s.co/get-ops
// resolves apache/openserverless-task and the Apache CLI build. OPS_REPO and
// OPS_BRANCH are obsolete and STILL override the wired-in default, so a
// reintroduced export silently points ops at the wrong fork with no visible
// error — the failure mode that made this test necessary. See spec/start.md.
func TestOpsInstallsFromTrustantSourceWithoutObsoleteEnvVars(t *testing.T) {
	files := map[string]string{
		"setup.sh":                           "",
		filepath.Join("image", "Dockerfile"): "",
		filepath.Join("image", "env"):        "",
		"start.sh":                           "",
	}
	for name := range files {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %s", name, err)
		}
		files[name] = string(content)
	}

	if !strings.Contains(files["setup.sh"], `OPS_INSTALL_URL="https://n7s.co/get-ops-tru"`) {
		t.Fatal("setup.sh must use the Trustant ops installer over HTTPS")
	}
	if dockerfile := files[filepath.Join("image", "Dockerfile")]; !strings.Contains(dockerfile, "codeload.github.com/trustable-ai/openserverless-cli/tar.gz/") ||
		!strings.Contains(dockerfile, "/out/ops /home/trustant/.local/bin/ops") {
		t.Fatal("image/Dockerfile must build and install ops from the Trustant CLI fork")
	}

	// No file may declare or export either variable. Comments explaining why they
	// are absent are expected, so match only on assignment/declaration forms.
	// image/env is COPYed in as the container's own .env, so a value left here
	// reaches every deployed pod — bare "OPS_REPO=" covers that plain form too.
	forbidden := []string{
		"ARG OPS_REPO=", "ARG OPS_BRANCH=",
		"export OPS_REPO=", "export OPS_BRANCH=",
		"export OPS_REPO ", "export OPS_BRANCH ",
		"OPS_REPO=${OPS_REPO}", "OPS_BRANCH=${OPS_BRANCH}",
		"\nOPS_REPO=", "\nOPS_BRANCH=",
	}
	for name, content := range files {
		for _, bad := range forbidden {
			if strings.Contains(content, bad) {
				t.Fatalf("%s sets the obsolete ops env var (%q); it overrides the source wired into the binary", name, bad)
			}
		}
		if strings.Contains(content, "nuvolaris/bestia") {
			t.Fatalf("%s still references the retired nuvolaris/bestia fork", name)
		}
	}

	if strings.Contains(files["start.sh"], "ensure_ops_env") {
		t.Fatal("start.sh must not re-export OPS_BRANCH/OPS_REPO")
	}

	// setup.sh asserts against the wired-in source, not a Dockerfile ARG.
	if !strings.Contains(files["setup.sh"], "https://github.com/trustable-ai/openserverless-task") {
		t.Fatal("setup.sh must assert ops resolves the Trustant task source")
	}
}

// The loopback hostPort of the k3s svclb pod lags the node-address path after a
// k3s or WSL2 restart, so setup.sh must retry the OpenWhisk probe and name the
// path that was down instead of failing on its first attempt (task #93).
func TestSetupScriptRetriesOpenWhiskProbeAndNamesDownPath(t *testing.T) {
	content, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	for _, want := range []string{
		"OPENWHISK_PROBE_TIMEOUT",
		`curl -sL -m 5 "${APIHOST}/api/info"`,
		"svclb hostPort (loopback :80) is not ready",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("setup.sh must keep %q in the OpenWhisk probe", want)
		}
	}
	if strings.Contains(script, `WHISK_DESC=$(curl -sL "${APIHOST}/api/info"`) {
		t.Fatal("setup.sh must not probe OpenWhisk once without a timeout or retry")
	}
}

// A k3s crash or stop leaves the CNI hostPort chain of the dead svclb sandbox
// first in CNI-HOSTPORT-DNAT, which sends 127.0.0.1:80 to a pod IP that no
// longer exists while the node address keeps working. start.sh must drop the
// chains of sandboxes that are not Ready before it waits for OpenWhisk (#93).
func TestRunScriptPrunesStaleHostPortChainsAfterNamespaceCheck(t *testing.T) {
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	ns := strings.Index(script, "kube get ns openserverless")
	fn := strings.Index(script, "prune_stale_hostport_chains() {")
	call := strings.Index(script, "\nprune_stale_hostport_chains\n")
	fwd := strings.Index(script, "command -v kubefwd")
	if ns < 0 || fn < 0 || call < 0 || fwd < 0 {
		t.Fatal("run.sh must define and call prune_stale_hostport_chains")
	}
	if !(ns < fn && fn < call && call < fwd) {
		t.Fatal("run.sh must prune after the namespace check and before kubefwd")
	}
	for _, want := range []string{"crictl pods --state ready", "CNI-HOSTPORT-DNAT", "iptables -t nat -X"} {
		if !strings.Contains(script[fn:call], want) {
			t.Fatalf("run.sh prune_stale_hostport_chains must use %q", want)
		}
	}
}

func TestStartScriptPrunesStaleHostPortChainsBeforeWaitingForOpenWhisk(t *testing.T) {
	content, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	fn := strings.Index(script, "prune_stale_hostport_chains() {")
	wait := strings.Index(script, "wait_for_openwhisk() {")
	if fn < 0 || wait < 0 {
		t.Fatal("start.sh must define prune_stale_hostport_chains and wait_for_openwhisk")
	}
	body := script[wait:]
	end := strings.Index(body, "\n}\n")
	if end < 0 || !strings.Contains(body[:end], "prune_stale_hostport_chains") {
		t.Fatal("wait_for_openwhisk must prune stale hostPort chains before probing")
	}
	for _, want := range []string{"crictl pods --state ready", "CNI-HOSTPORT-DNAT", "iptables -t nat -X"} {
		if !strings.Contains(script[fn:wait], want) {
			t.Fatalf("prune_stale_hostport_chains must use %q", want)
		}
	}
}

// A missing `ops -info` key, route or tool list must reach the message that explains it,
// not end setup.sh silently through set -e and pipefail.
func TestSetupProbesSurviveMissingValues(t *testing.T) {
	value := scriptBlock(t, "setup.sh", "ops_info_value() {", "OPS_SOURCE_ACTUAL=")
	route := scriptBlock(t, "setup.sh", "    whisk_node_ip=", "    if [[ -n \"$whisk_node_ip\" ]]")
	milvus := scriptBlock(t, "setup.sh", "MILVUS_CLI_INSTALLED_VERSION=", "if [[ \"$MILVUS_CLI_INSTALLED_VERSION\"")
	out, err := runStartupFixture(t, "OPS_INFO=''\n"+value+"actual=$(ops_info_value OPS_REPO)\necho \"repo=[$actual]\"\n"+
		"OPS_INFO='OPS_REPO: https://example.com/x'\necho \"repo=[$(ops_info_value OPS_REPO)]\"\n"+
		"ip() { return 2; }\n"+route+"echo \"ip=[$whisk_node_ip]\"\n"+
		"UV_BIN=uv\nsudo() { return 1; }\n"+milvus+"echo \"milvus=[$MILVUS_CLI_INSTALLED_VERSION]\"\n")
	if want := "repo=[]\nrepo=[https://example.com/x]\nip=[]\nmilvus=[]\n"; err != nil || out != want {
		t.Fatalf("got %q (%v), want %q", out, err, want)
	}
}

// The uv step on a new machine, where ~/.local/bin/uv does not exist yet, with
// an older uv there, and with the pinned one.
func TestSetupInstallsPinnedUV(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX file modes")
	}
	step := scriptBlock(t, "setup.sh", "UV_LOCAL=\"$HOME/.local/bin/uv\"", "# --- 4.")
	for _, tc := range []struct{ name, installed, want string }{
		{"missing", "", "installing uv 9.9.9 for the local user (found: none)...\ndownload\nuv 9.9.9 is available\n"},
		{"older", "1.0.0", "installing uv 9.9.9 for the local user (found: 1.0.0)...\ndownload\nuv 9.9.9 is available\n"},
		{"pinned", "9.9.9", "uv 9.9.9 is available\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("FIXTURE_INSTALLED", tc.installed)
			out, err := runStartupFixture(t, `
ok() { echo "$1"; }
warn() { echo "$1"; }
fail() { echo "FAIL $1"; exit 1; }
add_to_path() { export PATH="$1:$PATH"; }
write_uv() { printf 'mkdir -p "$HOME/.local/bin"\nprintf "#!/bin/sh\\necho uv %s\\n" > "$HOME/.local/bin/uv"\nchmod +x "$HOME/.local/bin/uv"\n' "$1"; }
UV_VERSION=9.9.9
UV_INSTALLER_SHA256=$(write_uv "$UV_VERSION" | sha256sum | cut -d' ' -f1)
curl() { echo download >&2; write_uv "$UV_VERSION"; }
if [[ -n "$FIXTURE_INSTALLED" ]]; then write_uv "$FIXTURE_INSTALLED" | sh; fi
`+step)
			if err != nil || out != tc.want {
				t.Fatalf("got %q (%v), want %q", out, err, tc.want)
			}
		})
	}
}

// A command that ends setup.sh through set -e names the place; a failure that is
// handled, or already explained by fail, adds nothing.
func TestSetupNamesTheLineOfAnUnexpectedStop(t *testing.T) {
	handler := scriptBlock(t, "setup.sh", "fail() {", "\ncd \"$(dirname")
	for _, tc := range []struct {
		name, script, want string
	}{
		{"substitution", "value=\"$(exit 127 | cat)\"\n", "stopped unexpectedly at line LINE of bash (exit 127)"},
		{"function", "step() { (exit 3); echo unreachable; }\nstep\n", "stopped unexpectedly at line LINE of main (exit 3)"},
		{"fail", "fail explained\n", "explained"},
		{"handled", "value=\"$(exit 4)\" || true\nif (exit 5); then :; fi\nvalue=\"$(false; echo fine)\"\necho \"$value\"\n", "fine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "RED='' NC=''\n" + handler + "\n"
			out, err := runStartupFixture(t, prefix+tc.script)
			want := strings.Replace(tc.want, "LINE", strconv.Itoa(strings.Count(prefix, "\n")+1), 1)
			if (err == nil) != (tc.name == "handled") || !strings.Contains(out, want) || strings.Count(out, "\n") != 1 {
				t.Fatalf("got %q (%v), want one line with %q", out, err, want)
			}
		})
	}
}

// A new MCP_S3_VERSION replaces an installed binary; an unchanged one is kept.
func TestSetupUpgradesInstalledS3MCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX file modes")
	}
	block := scriptBlock(t, "setup.sh", "case \"$ARCH\" in\n  amd64) MCP_S3_SHA=", "install -m 0755 image/mcp-s3")
	out, err := runStartupFixture(t, `dir=$(mktemp -d); trap 'rm -rf "$dir"' EXIT
fail() { echo "FAIL $1"; exit 1; }
curl() { while [ "$1" != -o ]; do shift; done; echo "download"; cp "$dir/release.tgz" "$2"; }
ARCH=amd64 OS=linux MCP_BIN="$dir/bin" MCP_S3_SHA_ARM64=unused
mkdir "$MCP_BIN"
release() {
  echo "$1" > "$dir/mcp-s3"; chmod +x "$dir/mcp-s3"; tar -C "$dir" -czf "$dir/release.tgz" mcp-s3
  MCP_S3_VERSION="$1"; MCP_S3_SHA_AMD64=$(sha256sum "$dir/release.tgz" | cut -d' ' -f1)
}
ensure() {
`+block+`
cat "$MCP_BIN/mcp-s3-real"
}
echo 0.9.0 > "$MCP_BIN/mcp-s3-real"; chmod +x "$MCP_BIN/mcp-s3-real"
release 1.0.0; ensure; ensure
release 1.1.0; ensure
`)
	if want := "download\n1.0.0\n1.0.0\ndownload\n1.1.0\n"; err != nil || out != want {
		t.Fatalf("got %q (%v), want %q", out, err, want)
	}
}

// The image and the development setup must install the same verified uv.
func TestUVInstallerIsPinnedAndShared(t *testing.T) {
	read := func(path string) string {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	setup, dockerfile := read("setup.sh"), read("image/Dockerfile")
	find := func(name, text, pattern string) string {
		match := regexp.MustCompile(pattern).FindStringSubmatch(text)
		if match == nil {
			t.Fatalf("%s: no match for %s", name, pattern)
		}
		return match[1]
	}
	if a, b := find("setup.sh", setup, `UV_VERSION="([0-9.]+)"`), find("Dockerfile", dockerfile, `uv_version=([0-9.]+)`); a != b {
		t.Errorf("uv version differs: setup.sh %s, Dockerfile %s", a, b)
	}
	if a, b := find("setup.sh", setup, `UV_INSTALLER_SHA256="([0-9a-f]{64})"`), find("Dockerfile", dockerfile, `uv_sha256=([0-9a-f]{64})`); a != b {
		t.Errorf("uv installer hash differs: setup.sh %s, Dockerfile %s", a, b)
	}
	if strings.Contains(setup, "air-verse/air@latest") {
		t.Error("setup.sh must pin air")
	}
}
