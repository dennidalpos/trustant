# Testing other operating systems in CI

Every push to `main` and every pull request runs [`.github/workflows/tests.yml`](../.github/workflows/tests.yml):

| Job | Runs on | What it checks |
|---|---|---|
| Go | `ubuntu-24.04`, `ubuntu-24.04-arm` | `gofmt`, `go vet ./...`, `go test -race ./...`, and `go vet .` for the Windows and macOS targets |
| Go analysis | `ubuntu-24.04` | Staticcheck on the server (the root package and `internal/`) and on trumcp for Linux, Windows and macOS (exceptions in `staticcheck.conf`) and govulncheck; versions in [tool-versions.env](../scripts/tool-versions.env) |
| Node ([`node.yml`](../.github/workflows/node.yml)) | `ubuntu-24.04`; on `macos-15` only on demand, in the Environments workflow below | UI helper tests (tutorial, Ollama), documentation links, TruACP tests and build, Pi ACP, React MCP typecheck and tests, MCP tests |
| Bun | `ubuntu-24.04` | The deploy, development watcher and shell script (`scripts.test.js`) tests in `oplugins/ide/deploy`, with Bun 1.3.14 (the version in `oplugins/prereq.yml`; checksum verified) and the packages of its frozen `bun.lock` |
| Lint | `ubuntu-24.04` | Biome, Ruff 0.14.14 (through `pipx`), legal tooling unit tests, Hadolint 2.15.1 and PSScriptAnalyzer 1.25.0 (both fail on errors only) |

Not in CI: `python legal/upstream_compare.py --check` (it needs the `upstream` remote); run it locally. ShellCheck runs only in the Environments workflow below and in `npm run lint`.

The workflow [`.github/workflows/environments.yml`](../.github/workflows/environments.yml) checks the start scripts and the install path on systems a maintainer may not have at hand. It runs only on demand: open **Actions → Environments → Run workflow**.

| Job | Runs on | What it proves | What it does not prove |
|---|---|---|---|
| **Scripts** | Ubuntu 24.04 (amd64, arm64), macOS 15 (arm64; moved from Intel in December 2026), Windows | Every `*.sh` parses with the system bash (macOS still ships bash 3.2), `shellcheck` finds no errors, `start.ps1` parses with Windows PowerShell 5.1 and PowerShell 7 | That the scripts do the right thing when run |
| **Node** | macOS 15 (arm64) | The Node checks of `tests.yml` pass on macOS too | The Go server, or the app on macOS |
| **Ubuntu install** | Clean Ubuntu 24.04, amd64 and arm64 | The real `./start.sh -n`: preflight, the Trustant package with k3s, Ollama, kubefwd, `gh`, `setup.sh`; then `./run.sh` starts and `/api/version` answers on port 8910 | The browser UI, a real model answering, publishing; a machine with other software on ports 80/443 |
| **macOS Lima** | macOS 15 (Intel; arm64 with `macos_arm64`) | That Lima installs, and (optional) whether a VM can boot at all | The macOS install: hosted macOS runners are virtual machines and usually cannot run another one, so the boot is reported as a skip with the reason |
| *(none)* | Windows + WSL2 | Nothing beyond the `start.ps1` parse | Hosted Windows runners cannot run WSL2 distributions |

## Inputs

- `ubuntu_install` (default on): the Ubuntu install job downloads about 5 GB and can take up to 90 minutes. Turn it off for a quick script check.
- `macos_node` (default on): run the Node checks on `macos-15`. They left `tests.yml` on 2026-12-21, because GitHub assigned no runner and every push looked failed. Run them after a change to `acp/`, `mcp/`, `react-mcp/` or the UI helpers that may behave differently on macOS.
- `macos_lima` (default off): attempt the Lima VM boot. Leave it off unless you want to see whether the runner image gained nested virtualization.
- `macos_arm64` (default off): also run the macOS Lima job on `macos-15` (arm64). The Scripts job always runs on `macos-15`: in mid-December 2026 `macos-15-intel` went unassigned in four of five Tests runs while `macos-15` ran (the opposite of early December, when four arm64 runs stayed queued). The Lima job stays on `macos-15-intel` by default because only that label reports `kern.hv_support` = 1, which a VM boot needs; if it stays queued, cancel it and re-run later.

## Reading the results

- Any `macos-15` job red with "The job was not acquired by Runner": GitHub had no macOS runner free and nothing was tested. Re-run it later with `gh run rerun <run id> --failed`.
- Any other red **Scripts** job is a real defect in a script on that OS. Fix it before anything else.
- Any other red **Node** job is a real defect on macOS.
- A red **Ubuntu install** job: open the job log, the last 120 lines of `start.log` and `run.log` are printed at the end.
- **macOS Lima** green with a notice "cannot boot" means nothing was proven about macOS; test `start.sh` on a real Mac with [`scripts/macos-check.sh`](../scripts/macos-check.sh) (no option: prerequisites and script checks, nothing downloaded; `--vm`: also `./start.sh -n` and the VM; `--fresh`: `--vm` after `./start.sh -k`; `--install`: also the root `install`), described in [spec/start.md](../spec/start.md#checking-on-a-real-mac).

## Limits to know

- First run (2026-11-25, default inputs): all nine jobs passed. The two `macos-15` jobs were cancelled on the first attempt, without an error in the logs, and passed on a re-run; if a macOS job is cancelled, re-run it before suspecting the scripts. The Lima VM boot was not attempted (`macos_lima` off); on `macos-15` (arm64) `kern.hv_support` is not reported, on `macos-15-intel` it is 1, so only a run with `macos_lima` on shows whether a VM can boot.
- First run with the Node job (2026-12-21, `ubuntu_install` off): Node passed on `macos-15` in 36 seconds after five minutes in the queue; the Scripts job on `macos-15` got no runner, nor did nine re-runs up to 19:00 UTC on 2026-12-22 (GitHub cancels it after 15 minutes in the queue and names capacity limits of the macOS arm64 runners). The tenth re-run, on 2026-12-23, got one and passed in 19 seconds: the syntax check with the system bash and shellcheck succeed on macOS for the scripts of that commit (09ebadcc). The Lima job passed on `macos-15-intel`, where Homebrew warned that it no longer supports macOS on Intel and that GitHub drops the Intel runners in 2027.
- Decision: no Docker job is added to this workflow, so it never triggers the tag and `opsroot.json` effects of `build.sh`.
- The container image is built outside these two workflows: [`images.yml`](../.github/workflows/images.yml) builds and pushes it when a tag matching `*_*_*` is pushed, and [`image-smoke.yml`](../.github/workflows/image-smoke.yml) smoke-tests a published digest on demand.
- Not covered by any job yet: the full macOS install and the Windows + WSL2 install. For macOS, run [`scripts/macos-check.sh`](../scripts/macos-check.sh) on a real Mac instead.
- The full macOS and Windows installs cannot be automated on hosted runners. A self-hosted Mac or Windows machine would be needed; the jobs are written so another `runs-on` can be added.
- `ubuntu-24.04-arm` and `macos-15-intel` depend on the runner labels GitHub offers to the repository (arm64 runners are free only for public repositories).
- GitHub retires the macOS 15 image, and with it macOS on Intel, in [fall 2027](https://github.blog/changelog/2025-09-19-github-actions-macos-13-runner-image-is-closing-down/). Decision (2026-12-22): the macOS Lima job stays on `macos-15-intel` until then, because no other label can boot a VM. Before the retirement, remove the job or move it to arm64, where it can only prove that Lima installs. Homebrew already builds no packages for macOS on Intel, so the job is slow (about 12 minutes) and may break earlier.
