# check.ps1 - runs the project checks in one go on Windows, then prints one
# PASS/FAIL/SKIP line per step. The Windows counterpart of scripts/check.sh.
# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.
#
#   ./scripts/check.ps1          everything: gofmt, go vet (Linux, Windows,
#                                macOS), staticcheck, govulncheck, Go tests in
#                                WSL with -race -shuffle=on (the server's in
#                                three parallel shards), npm run lint, the
#                                UI helper tests and the Playwright E2E specs
#   ./scripts/check.ps1 -Quick   no Playwright, no govulncheck (network), Go
#                                tests without -race
#
# The Go tests need Linux (PTYs, process groups). They run in WSL on a copy of
# the tracked and untracked, not ignored files, sent through stdin, so the
# distribution needs Go on its PATH or in /usr/local/go/bin (and gcc for
# -race), but no access to this folder. The distribution is
# $env:TRUSTANT_WSL_DISTRO when set, otherwise the default WSL distribution;
# without WSL the step is reported as SKIP. A step whose tool is missing is a
# SKIP with the reason; a failing step does not stop the others. Exit status: 0
# when nothing failed, 1 otherwise. See CONTRIBUTING.md and spec/8-e2e.md.

[CmdletBinding()]
param(
    [switch]$Quick
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $root

$results = [System.Collections.Generic.List[object]]::new()

function Add-Result([string]$Name, [string]$Result, [double]$Seconds, [string]$Note) {
    $results.Add([pscustomobject]@{ Check = $Name; Result = $Result; Time = ('{0:N0}s' -f $Seconds); Note = $Note })
}

# Invoke-Step runs a script block that returns $true on success.
function Invoke-Step([string]$Name, [scriptblock]$Body) {
    Write-Host "`n--- $Name ---"
    $watch = [System.Diagnostics.Stopwatch]::StartNew()
    $ok = $false
    $note = ''
    try {
        $ok = [bool](& $Body | Select-Object -Last 1)
        if (-not $ok) { $note = 'failed' }
    } catch {
        $note = $_.Exception.Message
        Write-Host $note
    }
    Add-Result $Name ($(if ($ok) { 'PASS' } else { 'FAIL' })) $watch.Elapsed.TotalSeconds $note
}

function Skip-Step([string]$Name, [string]$Reason) {
    Write-Host "`n--- $Name ---`nSKIP: $Reason"
    Add-Result $Name 'SKIP' 0 $Reason
}

function Test-Command([string]$Name) {
    [bool](Get-Command $Name -CommandType Application -ErrorAction SilentlyContinue)
}

# Find-GoTool returns the tool on PATH or in $(go env GOPATH)\bin, or $null.
function Find-GoTool([string]$Name) {
    $found = Get-Command $Name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($found) { return $found.Source }
    $candidate = Join-Path (Join-Path (& go env GOPATH) 'bin') "$Name.exe"
    if (Test-Path -LiteralPath $candidate) { return $candidate }
    return $null
}

# Get-ToolVersion returns the pinned version of KEY from tool-versions.env.
function Get-ToolVersion([string]$Key) {
    foreach ($line in Get-Content -LiteralPath (Join-Path $PSScriptRoot 'tool-versions.env')) {
        if ($line -match "^$Key=(\S+)") { return $Matches[1] }
    }
    return '<version in scripts/tool-versions.env>'
}

# Invoke-Native runs a program and returns $true when it exits with 0.
function Invoke-Native([string]$Program, [string[]]$Arguments) {
    & $Program @Arguments | Out-Host
    return $LASTEXITCODE -eq 0
}

# Invoke-InGoModules runs a Go tool on the packages of the server and on trumcp,
# its own module. Not ./...: acp/pi-acp/node_modules holds a Go package.
function Invoke-InGoModules([string]$Program, [string[]]$Arguments) {
    $ok = $true
    $modules = [ordered]@{ '.' = @('.', './internal/...'); 'cmd/trumcp' = @('.') }
    foreach ($dir in $modules.Keys) {
        Push-Location -LiteralPath (Join-Path $root $dir)
        try {
            if (-not (Invoke-Native $Program (@($Arguments) + $modules[$dir]))) { $ok = $false }
        } finally {
            Pop-Location
        }
    }
    return $ok
}

function Invoke-ForEachGoos([string]$Label, [string]$Program, [string[]]$Arguments) {
    $ok = $true
    foreach ($goos in 'linux', 'windows', 'darwin') {
        Write-Host "GOOS=$goos $Label"
        $env:GOOS = $goos
        $env:CGO_ENABLED = '0'
        try {
            if (-not (Invoke-InGoModules $Program $Arguments)) { $ok = $false }
        } finally {
            Remove-Item Env:GOOS, Env:CGO_ENABLED -ErrorAction SilentlyContinue
        }
    }
    return $ok
}

# Get-WslDistro returns the distribution for the Go tests, or $null.
function Get-WslDistro {
    if (-not (Test-Command 'wsl.exe')) { return $null }
    if ($env:TRUSTANT_WSL_DISTRO) { return $env:TRUSTANT_WSL_DISTRO }
    # wsl.exe -l prints UTF-16; the default distribution is marked "(Default)"
    # or with a localized label, so ask the distribution for its own name.
    $name = & wsl.exe -e sh -c 'printf %s "$WSL_DISTRO_NAME"' 2>$null
    if ($LASTEXITCODE -ne 0 -or -not $name) { return $null }
    return ($name | Select-Object -First 1).Trim()
}

# Invoke-WslGoTest copies the checkout into a temporary folder of the
# distribution through stdin and tests it there. The test binary of the server's
# main package is built once and run as three parallel shards.
function Invoke-WslGoTest([string]$Distro) {
    $list = New-TemporaryFile
    $archive = New-TemporaryFile
    try {
        $files = (& git ls-files -z --cached --others --exclude-standard) -split "`0" |
            Where-Object { $_ -and (Test-Path -LiteralPath $_ -PathType Leaf) }
        if (Test-Path -LiteralPath '_build.txt') { $files += '_build.txt' }
        [System.IO.File]::WriteAllText($list.FullName, (($files | Select-Object -Unique) -join "`0"))
        # The tar of Windows by its path: from Git Bash the first on PATH is the one
        # of Git, which takes C: for a remote host.
        & (Join-Path $env:SystemRoot 'System32\tar.exe') --null -T $list.FullName -cf $archive.FullName
        if ($LASTEXITCODE -ne 0) { throw 'tar failed' }

        $race = if ($Quick) { '' } else { '-race' }
        $script = @'
set -u
dir=$(mktemp -d) || exit 1
# When wsl.exe ends (Ctrl-C), this shell gets SIGHUP and its exit trap runs, but
# shells and servers that the tests start in groups of their own go on: end every
# process that names this run's folder in its environment or arguments.
cleanup() {
  trap '' HUP INT TERM
  # Bash reports the jobs it loses; on wsl.exe's closed pipe that would end it.
  exec > /dev/null 2>&1
  local pids i
  for i in 1 2 3 4 5; do
    # The folder goes to grep through stdin, so that grep does not find itself.
    pids=$(printf '%s/' "$dir" | env -i grep -lsF -f - /proc/[0-9]*/environ /proc/[0-9]*/cmdline | cut -d/ -f3 | sort -u)
    [ -n "$pids" ] || break
    kill -9 $pids
    sleep 0.1
  done
  rm -rf "$dir"
}
trap cleanup EXIT
exec 2>&1
# The temporary folders of Go and of the tests go in there too.
mkdir "$dir/tmp" && export TMPDIR="$dir/tmp" || exit 1
mkdir "$dir/src" && tar -x -C "$dir/src" || exit 1
cd "$dir/src" || exit 1
export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin"
command -v go >/dev/null || { echo "go not found in the WSL distribution"; exit 1; }
[ -e _build.txt ] || printf 'Version: check\n' > _build.txt
if [ "$1" = -race ]; then
  command -v gcc >/dev/null || { echo "-race needs gcc in the WSL distribution (or use -Quick)"; exit 1; }
  export CGO_ENABLED=1
  set -- -race
else
  set --
fi
rc=0
run_shards() {
  local i names status pids=()
  go test "$@" -c -o "$dir/server.test" . || { echo "FAIL: the server's tests do not build"; return 1; }
  "$dir/server.test" -test.list . > "$dir/list" || { cat "$dir/list"; echo "FAIL: cannot list the server's tests"; return 1; }
  # Benchmarks are listed too, and are not part of the run.
  grep -E '^(Test|Example|Fuzz)' "$dir/list" > "$dir/tests" || { echo "FAIL: no server test listed"; return 1; }
  echo "server tests listed: $(wc -l < "$dir/tests")"
  for i in 0 1 2; do
    awk -v i="$i" 'NR % 3 == i' "$dir/tests" > "$dir/shard$i"
    names=$(paste -sd '|' "$dir/shard$i")
    echo "shard $((i + 1))/3: $(wc -l < "$dir/shard$i") tests"
    # go test adds paniconexit0, without which a test calling os.Exit(0) passes.
    "$dir/server.test" -test.run="^($names)\$" -test.count=1 -test.shuffle=on \
      -test.timeout=10m -test.paniconexit0 > "$dir/log$i" 2>&1 &
    pids+=($!)
  done
  rc=0
  for i in 0 1 2; do
    wait "${pids[$i]}"
    status=$?
    if [ "$status" -eq 0 ]; then
      # Like go test, keep the server's log lines of a passing run to itself.
      echo "ok shard $((i + 1))/3 $(grep -m1 '^-test.shuffle' "$dir/log$i")"
    else
      rc=1
      echo "=== shard $((i + 1))/3 output ==="
      cat "$dir/log$i"
      echo "FAIL shard $((i + 1))/3 (exit $status)"
      grep -E '^(--- FAIL:|panic:)' "$dir/log$i"
    fi
  done
  return "$rc"
}
rc=0
run_shards "$@" || rc=1
go test "$@" -count=1 -shuffle=on ./internal/... || rc=1
go -C cmd/trumcp test "$@" -count=1 -shuffle=on . || rc=1
exit "$rc"
'@ -replace "`r", ''

        $start = [System.Diagnostics.ProcessStartInfo]::new('wsl.exe')
        foreach ($argument in @('-d', $Distro, '-e', 'bash', '-c', $script, 'check', "$(if ($race) { $race } else { '-' })")) {
            $start.ArgumentList.Add($argument)
        }
        $start.UseShellExecute = $false
        $start.RedirectStandardInput = $true
        # Through PowerShell, so that a redirected run keeps the output.
        $start.RedirectStandardOutput = $true
        $start.RedirectStandardError = $true
        $start.StandardOutputEncoding = $start.StandardErrorEncoding = [System.Text.Encoding]::UTF8
        $start.Environment['WSL_UTF8'] = '1' # wsl.exe's own messages are UTF-16 otherwise
        $process = [System.Diagnostics.Process]::Start($start)
        $stream = [System.IO.File]::OpenRead($archive.FullName)
        try {
            # The script writes to stdout; stderr carries only wsl.exe's messages.
            $errors = $process.StandardError.ReadToEndAsync()
            # Send the archive while reading, or two full pipes would deadlock.
            $copy = $stream.CopyToAsync($process.StandardInput.BaseStream)
            $line = $process.StandardOutput.ReadLineAsync()
            while ($true) {
                if ($copy -and $copy.IsCompleted) {
                    $process.StandardInput.Close()
                    $copy = $null
                }
                if (-not $line.Wait(200)) { continue }
                if ($null -eq $line.Result) { break }
                Write-Host $line.Result
                $line = $process.StandardOutput.ReadLineAsync()
            }
            $process.WaitForExit()
            if ($errors.Result) { Write-Host $errors.Result.TrimEnd() }
        } finally {
            $stream.Dispose()
        }
        return $process.ExitCode -eq 0
    } finally {
        Remove-Item -LiteralPath $list.FullName, $archive.FullName -Force -ErrorAction SilentlyContinue
    }
}

# gofmt, the lint and the WSL copy pick their files from Git; a copy without
# .git would check nothing and still pass.
& git rev-parse --is-inside-work-tree *> $null
if ($LASTEXITCODE -ne 0) {
    Write-Error 'check.ps1: run it in a Git checkout (git ls-files lists the files to check)' -ErrorAction Continue
    exit 2
}

$createdBuild = $false
if (-not (Test-Path -LiteralPath '_build.txt')) {
    # main.go embeds this ignored file; a placeholder lives only for this run.
    [System.IO.File]::WriteAllText((Join-Path $root '_build.txt'), "Version: check`n")
    $createdBuild = $true
}
try {
    if ((Test-Command 'go') -and (Test-Command 'git')) {
        Invoke-Step 'gofmt' {
            $goFiles = (& git ls-files -z '*.go') -split "`0" | Where-Object { $_ }
            $unformatted = & gofmt -l @goFiles
            if ($unformatted) { Write-Host 'gofmt needed:'; $unformatted | Out-Host; return $false }
            return $LASTEXITCODE -eq 0
        }
        Invoke-Step 'go vet' { Invoke-ForEachGoos 'go vet' 'go' @('vet') }
        $staticcheck = Find-GoTool 'staticcheck'
        if ($staticcheck) {
            Invoke-Step 'staticcheck' { Invoke-ForEachGoos 'staticcheck' $staticcheck @() }
        } else {
            Skip-Step 'staticcheck' "not installed (go install honnef.co/go/tools/cmd/staticcheck@$(Get-ToolVersion 'STATICCHECK_VERSION'))"
        }
        $govulncheck = Find-GoTool 'govulncheck'
        if ($Quick) {
            Skip-Step 'govulncheck' '-Quick'
        } elseif ($govulncheck) {
            Invoke-Step 'govulncheck' { Invoke-InGoModules $govulncheck @() }
        } else {
            Skip-Step 'govulncheck' "not installed (go install golang.org/x/vuln/cmd/govulncheck@$(Get-ToolVersion 'GOVULNCHECK_VERSION'))"
        }
    } else {
        Skip-Step 'Go' 'go or git not found'
    }

    $distro = Get-WslDistro
    if (-not $distro) {
        Skip-Step 'go test (WSL)' 'no WSL distribution (set TRUSTANT_WSL_DISTRO or install one)'
    } elseif (-not ((Test-Command 'git') -and (Test-Path -LiteralPath (Join-Path $env:SystemRoot 'System32\tar.exe')))) {
        Skip-Step 'go test (WSL)' 'git or tar.exe not found'
    } else {
        Invoke-Step "go test (WSL $distro)" { Invoke-WslGoTest $distro }
    }

    if ((Test-Command 'node') -and (Test-Command 'npm')) {
        if (Test-Path -LiteralPath 'node_modules/@biomejs/biome') {
            Invoke-Step 'npm run lint' { Invoke-Native 'npm' @('run', '--silent', 'lint') }
        } else {
            Skip-Step 'npm run lint' 'run npm ci first'
        }
        Invoke-Step 'node tests' {
            $scripts = (Get-Content -Raw -LiteralPath 'package.json' | ConvertFrom-Json).scripts.PSObject.Properties.Name |
                Where-Object { $_ -like 'test:*' -and $_ -ne 'test:e2e' }
            $ok = $true
            foreach ($name in $scripts) {
                Write-Host "npm run $name"
                if (-not (Invoke-Native 'npm' @('run', '--silent', $name))) { $ok = $false }
            }
            return $ok
        }
        if ($Quick) {
            Skip-Step 'Playwright' '-Quick'
        } elseif (Test-Path -LiteralPath 'node_modules/@playwright/test') {
            Invoke-Step 'Playwright' { Invoke-Native 'npm' @('run', '--silent', 'test:e2e') }
        } else {
            Skip-Step 'Playwright' 'run npm ci and npx playwright install chromium-headless-shell'
        }
    } else {
        Skip-Step 'Node' 'node or npm not found'
    }
} finally {
    if ($createdBuild) { Remove-Item -LiteralPath (Join-Path $root '_build.txt') -Force -ErrorAction SilentlyContinue }
}

$results | Format-Table -AutoSize | Out-Host
exit $(if ($results.Result -contains 'FAIL') { 1 } else { 0 })
