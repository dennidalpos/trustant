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
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/trustant/trustant/internal/workfiles"
)

const (
	trustantAgentsBegin = "<!-- TRUSTANT-MANAGED-AGENTS-BEGIN -->"
	trustantAgentsEnd   = "<!-- TRUSTANT-MANAGED-AGENTS-END -->"
)

func managedAppAgentsContent() string {
	// The guidance is agent-neutral and reaches Pi, Codex and Claude Code through
	// AGENTS.md and the CLAUDE.md symlink, never as a project-local file of its own.
	body := strings.TrimSpace(appAgentsMd) + "\n\n" + strings.TrimSpace(openserverlessInstructionsMd)
	return trustantAgentsBegin + "\n" + body + "\n" + trustantAgentsEnd + "\n"
}

// mergeManagedAppAgents refreshes the managed block, which always comes first,
// and keeps everything else. Text written above the block (by an editor, the
// memory dialog or the agent) moves below it, into the App-local notes, instead
// of being dropped (ported from upstream 6745ffba, trustant/trustant#22).
func mergeManagedAppAgents(existing string) string {
	managed := managedAppAgentsContent()
	start := strings.Index(existing, trustantAgentsBegin)
	end := strings.Index(existing, trustantAgentsEnd)
	if start >= 0 && end >= start {
		end += len(trustantAgentsEnd)
		rest := strings.TrimSpace(existing[end:])
		if head := strings.TrimSpace(existing[:start]); head != "" {
			const notes = "## App-local notes"
			head = strings.TrimSpace(strings.TrimPrefix(head, notes))
			rest = strings.TrimSpace(strings.TrimPrefix(rest, notes))
			rest = strings.TrimSpace(head + "\n\n" + rest)
		}
		if rest == "" {
			return managed
		}
		if strings.HasPrefix(rest, "## App-local notes") {
			return managed + "\n" + rest + "\n"
		}
		return managed + "\n## App-local notes\n\n" + rest + "\n"
	}

	existing = strings.TrimSpace(existing)
	if existing == "" {
		return managed
	}
	return managed + "\n## App-local notes\n\n" + existing + "\n"
}

// writeManagedInstructionFile replaces only the marked Trustant section, so
// reruns can refresh policy without destroying an application's local notes.
func writeManagedInstructionFile(projectDir, filename string) error {
	path := filepath.Join(projectDir, filename)
	existingBytes, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	content := mergeManagedAppAgents(string(existingBytes))
	if err := workfiles.WriteFileNoFollow(path, []byte(content), 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// writeManagedAppAgents writes the single instruction file. CLAUDE.md is no
// longer a generated duplicate: launch links it to AGENTS.md (see
// ensureAgentConfigLinks), so Claude-compatible agents read the same bytes and
// the two can never drift.
func writeManagedAppAgents(projectDir string) error {
	return writeManagedInstructionFile(projectDir, "AGENTS.md")
}

// generateProjectAssetsInDir writes only agent-neutral project assets. The MCP
// map uses Trustant's launcher representation and is split into a
// credential-free workbench config plus a private host config. WHY: every agent
// needs the same server names, but model-readable discovery must never carry
// service credentials or credential-bearing URIs.
func generateProjectAssetsInDir(projectDir string, mcp map[string]interface{}) error {
	if err := os.MkdirAll(projectDir, 0755); err != nil {
		return fmt.Errorf("failed to create project directory: %w", err)
	}
	canonicalProjectDir, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return fmt.Errorf("failed to resolve canonical project directory %s: %w", projectDir, err)
	}
	canonicalProjectDir, err = filepath.Abs(canonicalProjectDir)
	if err != nil {
		return fmt.Errorf("failed to make canonical project directory absolute: %w", err)
	}

	if mcp == nil {
		mcp = make(map[string]interface{})
	}
	// WHY: application .env files are owned by Trustant's user-facing
	// configuration flow. The agent-side MCP must not receive a writable
	// secret-store path that could mutate or synchronize those files.
	mcp["openserverless"] = map[string]interface{}{
		"type":    "local",
		"command": []string{"openserverless-mcp"},
	}
	runtimeConfigPath, err := trustantPiRuntimeManifestPath()
	if err != nil {
		return err
	}
	// WHY: Agentic React exposes selection context, not deterministic source
	// validation. Keep a separate read-only React server in every workbench so
	// route/auth/type failures are reported before a frontend change is done.
	mcp["react"] = map[string]interface{}{
		"type":    "local",
		"command": []string{"trustant-react-mcp"},
		"environment": map[string]string{
			"TRUSTANT_RUNTIME_CONFIG": runtimeConfigPath,
		},
		"enabled": true,
		"timeout": 30_000,
	}
	if appUsesAgenticReact(projectDir) {
		mcp["agentireact"] = map[string]interface{}{
			"type": "remote",
			"url":  "http://localhost:5173/mcp",
		}
	}
	if _, err := writeManagedMCPConfigs(projectDir, mcp); err != nil {
		return fmt.Errorf("failed to write managed MCP configs: %w", err)
	}
	log.Printf("  - Written to %s", filepath.Join(projectDir, ".mcp.json"))

	if err := writeManagedAppAgents(projectDir); err != nil {
		return err
	}
	log.Printf("  - Written to %s", filepath.Join(projectDir, "AGENTS.md"))

	contractPath := filepath.Join(canonicalProjectDir, ".openserverless-contract.md")
	if err := workfiles.WriteFileNoFollow(contractPath, []byte(openserverlessContractMd), 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", contractPath, err)
	}
	log.Printf("  - Written to %s", contractPath)

	checkerPath, err := ensureOpenServerlessCheckerInstalled()
	if err != nil {
		return err
	}
	log.Printf("  - OpenServerless checker available at %s", checkerPath)
	frontendCheckerPath, err := ensureFrontendCheckerInstalled()
	if err != nil {
		return err
	}
	log.Printf("  - Frontend checker available at %s", frontendCheckerPath)
	appCheckerPath, err := ensureAppCheckerInstalled()
	if err != nil {
		return err
	}
	log.Printf("  - Completion checker available at %s", appCheckerPath)
	return nil
}

var openServerlessCheckerInstallPathOverride string
var frontendCheckerInstallPathOverride string
var appCheckerInstallPathOverride string

func openServerlessCheckerInstallPath() (string, error) {
	if openServerlessCheckerInstallPathOverride != "" {
		return openServerlessCheckerInstallPathOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home dir for OpenServerless checker: %w", err)
	}
	return filepath.Join(home, ".local", "bin", "check_openserverless_actions.sh"), nil
}

func ensureOpenServerlessCheckerInstalled() (string, error) {
	checkerPath, err := openServerlessCheckerInstallPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(checkerPath), 0755); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", filepath.Dir(checkerPath), err)
	}
	content := []byte(openserverlessCheckerSh)
	if existing, err := os.ReadFile(checkerPath); err == nil && bytes.Equal(existing, content) {
		if err := os.Chmod(checkerPath, 0755); err != nil {
			return "", fmt.Errorf("failed to chmod %s: %w", checkerPath, err)
		}
		return checkerPath, nil
	}
	if err := os.WriteFile(checkerPath, content, 0755); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", checkerPath, err)
	}
	return checkerPath, nil
}

func localBinInstallPath(override, name string) (string, error) {
	if override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home dir for %s: %w", name, err)
	}
	return filepath.Join(home, ".local", "bin", name), nil
}

func ensureEmbeddedExecutable(path, name, content string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", fmt.Errorf("failed to create %s directory: %w", name, err)
	}
	data := []byte(content)
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		if err := os.Chmod(path, 0755); err != nil {
			return "", fmt.Errorf("failed to chmod %s: %w", path, err)
		}
		return path, nil
	}
	if err := os.WriteFile(path, data, 0755); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", path, err)
	}
	return path, nil
}

func ensureFrontendCheckerInstalled() (string, error) {
	path, err := localBinInstallPath(frontendCheckerInstallPathOverride, "check_trustant_frontend.sh")
	if err != nil {
		return "", err
	}
	return ensureEmbeddedExecutable(path, "Trustant frontend checker", trustantFrontendCheckerSh)
}

func ensureAppCheckerInstalled() (string, error) {
	path, err := localBinInstallPath(appCheckerInstallPathOverride, "check_trustant_app.sh")
	if err != nil {
		return "", err
	}
	return ensureEmbeddedExecutable(path, "Trustant app checker", trustantAppCheckerSh)
}

var (
	agenticReactImportPattern = regexp.MustCompile(`(?m)^[\t ]*import[\t\r\n ]+(?:AgenticReact|\{[^}]*\bAgenticReact\b[^}]*\})[\t\r\n ]+from[\t\r\n ]+["']@agentic-react/vite["'][\t ]*;?`)
	agenticReactCallPattern   = regexp.MustCompile(`\bAgenticReact[\t ]*\(`)
)

// stripJavaScriptComments removes line and block comments while preserving
// quoted source. WHY: the Agentic React opt-in is a runtime capability and a
// README/example left in vite.config must not silently add tools to Pi.
func stripJavaScriptComments(source string) string {
	const (
		jsNormal = iota
		jsSingleQuote
		jsDoubleQuote
		jsTemplateQuote
		jsLineComment
		jsBlockComment
	)
	state := jsNormal
	escaped := false
	var out strings.Builder
	out.Grow(len(source))
	for i := 0; i < len(source); i++ {
		ch := source[i]
		next := byte(0)
		if i+1 < len(source) {
			next = source[i+1]
		}

		switch state {
		case jsLineComment:
			if ch == '\n' {
				state = jsNormal
				out.WriteByte(ch)
			} else {
				out.WriteByte(' ')
			}
		case jsBlockComment:
			if ch == '*' && next == '/' {
				out.WriteString("  ")
				i++
				state = jsNormal
			} else if ch == '\n' {
				out.WriteByte(ch)
			} else {
				out.WriteByte(' ')
			}
		case jsTemplateQuote:
			// Template literals can span lines and contain text that looks like
			// a complete import. Mask their payload so examples stored in a
			// string cannot opt the app into a live MCP dependency.
			if ch == '\n' {
				out.WriteByte(ch)
			} else {
				out.WriteByte(' ')
			}
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '`' {
				state = jsNormal
			}
		case jsSingleQuote, jsDoubleQuote:
			out.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if (state == jsSingleQuote && ch == '\'') ||
				(state == jsDoubleQuote && ch == '"') {
				state = jsNormal
			}
		default:
			switch {
			case ch == '/' && next == '/':
				out.WriteString("  ")
				i++
				state = jsLineComment
			case ch == '/' && next == '*':
				out.WriteString("  ")
				i++
				state = jsBlockComment
			default:
				out.WriteByte(ch)
				switch ch {
				case '\'':
					state = jsSingleQuote
				case '"':
					state = jsDoubleQuote
				case '`':
					state = jsTemplateQuote
				}
			}
		}
	}
	return out.String()
}

// stripJavaScriptStrings masks quoted values in already comment-free source.
// The import detector still sees module specifiers in the original cleaned
// source, while the invocation detector uses this view so "AgenticReact()" in
// an example string is not executable evidence.
func stripJavaScriptStrings(source string) string {
	const (
		jsCode = iota
		jsQuoted
	)
	state := jsCode
	quote := byte(0)
	escaped := false
	var out strings.Builder
	out.Grow(len(source))
	for i := 0; i < len(source); i++ {
		ch := source[i]
		if state == jsQuoted {
			if ch == '\n' {
				out.WriteByte(ch)
			} else {
				out.WriteByte(' ')
			}
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == quote {
				state = jsCode
			}
			continue
		}
		switch ch {
		case '\'', '"', '`':
			state = jsQuoted
			quote = ch
			out.WriteByte(' ')
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

// appUsesAgenticReact reports whether a supported Vite config imports the real
// plugin and invokes AgenticReact(). WHY: matching only a misspelled call made
// unrelated or comment-only configs receive an unreachable eager MCP server.
func appUsesAgenticReact(projectDir string) bool {
	for _, name := range []string{"vite.config.js", "vite.config.ts"} {
		data, err := os.ReadFile(filepath.Join(projectDir, name))
		if err != nil {
			continue
		}
		source := stripJavaScriptComments(string(data))
		if agenticReactImportPattern.MatchString(source) &&
			agenticReactCallPattern.MatchString(stripJavaScriptStrings(source)) {
			return true
		}
	}
	return false
}

// standardMCPServers translates Trustant's launcher map to the shared
// mcpServers format (see spec/4-launch.md):
//   - type "local" (command array + optional environment) -> stdio (command
//     string + args + env)
//   - type "remote" (url) -> http (url)
//
// Launcher-only fields (enabled, timeout) are dropped. Every translated server
// is eager so Pi reports real connection state at session start instead of
// discovering service failures only after the first model-issued tool call.
func standardMCPServers(mcp map[string]interface{}) map[string]interface{} {
	servers := make(map[string]interface{})
	for name, raw := range mcp {
		server, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		switch server["type"] {
		case "remote":
			url, _ := server["url"].(string)
			if url == "" {
				continue
			}
			servers[name] = map[string]interface{}{
				"type":      "http",
				"url":       url,
				"lifecycle": "eager",
			}
		default: // "local" (or unset) -> stdio
			// command may be []string (servers we generate) or []interface{}
			// (maps decoded from JSON-based service configuration).
			cmd := toStringSlice(server["command"])
			if len(cmd) == 0 {
				continue
			}
			entry := map[string]interface{}{
				"type":      "stdio",
				"command":   cmd[0],
				"args":      cmd[1:],
				"lifecycle": "eager",
			}
			if env := toStringMap(server["environment"]); len(env) > 0 {
				entry["env"] = env
			}
			servers[name] = entry
		}
	}
	return servers
}

var managedMCPConfigPathOverride string
var managedMCPLauncherInstallPathOverride string

func managedMCPConfigPath(projectDir string) (string, error) {
	if managedMCPConfigPathOverride != "" {
		return managedMCPConfigPathOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home for managed MCP config: %w", err)
	}
	return filepath.Join(
		home,
		".config",
		"trustant",
		"runtime",
		filepath.Base(projectDir),
		"mcp.json",
	), nil
}

func managedMCPLauncherInstallPath() (string, error) {
	return localBinInstallPath(
		managedMCPLauncherInstallPathOverride,
		"trustant-mcp-launch",
	)
}

// managedMCPLauncherShim is the file on PATH. Node picks CommonJS or ES module
// from the nearest package.json to the script, so a "type": "module" file in
// HOME or any ancestor would break a CommonJS script installed as
// ~/.local/bin/trustant-mcp-launch. The shim hands off to a .cjs file, whose
// extension fixes the module type regardless of the surrounding tree.
const managedMCPLauncherShim = `#!/bin/sh
exec node "$0.cjs" "$@"
`

const managedMCPLauncherJS = `#!/usr/bin/env node
"use strict";
const fs = require("node:fs");
const path = require("node:path");
const { spawn } = require("node:child_process");

function fail(message) {
  process.stderr.write("trustant-mcp-launch: " + message + "\n");
  process.exit(1);
}
function within(root, target) {
  const rel = path.relative(root, target);
  return rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel));
}

const serverName = process.argv[2] || "";
if (!/^[a-zA-Z0-9_-]+$/.test(serverName)) fail("invalid server name");
const manifestPath = process.env.TRUSTANT_RUNTIME_CONFIG || "";
if (!path.isAbsolute(manifestPath)) fail("managed runtime is unavailable");

let manifest;
try {
  manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
} catch {
  fail("managed runtime is unavailable");
}
const cwd = fs.realpathSync(process.cwd());
const matches = Array.isArray(manifest.workbenches)
  ? manifest.workbenches.filter((item) => {
      if (!item || !path.isAbsolute(item.workspace)) return false;
      return within(fs.realpathSync(item.workspace), cwd);
    })
  : [];
if (matches.length !== 1) fail("runtime does not select this workbench");
const selected = matches[0];
if (!path.isAbsolute(selected.mcpConfig)) fail("private MCP config is unavailable");

let privatePath;
let config;
try {
  privatePath = fs.realpathSync(selected.mcpConfig);
  const info = fs.statSync(privatePath);
  if (!info.isFile() || (info.mode & 0o077) !== 0) fail("private MCP config is not protected");
  if (within(fs.realpathSync(selected.workspace), privatePath)) fail("private MCP config escaped its host boundary");
  config = JSON.parse(fs.readFileSync(privatePath, "utf8"));
} catch (error) {
  if (error && error.message && error.message.startsWith("private MCP")) fail(error.message);
  fail("private MCP config is unavailable");
}
const server = config && config.mcpServers && config.mcpServers[serverName];
if (!server || server.type !== "stdio" || typeof server.command !== "string") {
  fail("requested server is not a managed stdio server");
}
const args = Array.isArray(server.args) && server.args.every((item) => typeof item === "string")
  ? server.args
  : [];
const extraEnv = server.env && typeof server.env === "object" && !Array.isArray(server.env)
  ? Object.fromEntries(Object.entries(server.env).filter((entry) => typeof entry[1] === "string"))
  : {};
const child = spawn(server.command, args, {
  cwd,
  env: { ...process.env, ...extraEnv },
  stdio: "inherit",
});
for (const signal of ["SIGINT", "SIGTERM"]) {
  process.on(signal, () => child.kill(signal));
}
child.on("error", () => fail("managed MCP server failed to start"));
child.on("exit", (code, signal) => {
  if (signal) process.exit(signal === "SIGINT" ? 130 : 143);
  process.exit(code === null ? 1 : code);
});
`

func credentialBearingMCPServer(name string) bool {
	// "mongodb" is legacy (upstream trustant/trustant#230: Trustant never uses
	// MongoDB); kept so entries written by older builds are still treated as
	// credential-bearing.
	switch name {
	case "s3", "postgres", "redis", "milvus", "mongodb":
		return true
	default:
		return false
	}
}

// writeManagedMCPConfigs keeps the complete launch contract in one private
// host-owned file and publishes only credential-free launch descriptors in the
// workbench. Pi uses the launcher for secret-bearing stdio servers; ACP-native
// agents receive the private entries directly from TruACP.
func writeManagedMCPConfigs(projectDir string, mcp map[string]interface{}) (string, error) {
	fullServers := standardMCPServers(mcp)
	privatePath, err := managedMCPConfigPath(projectDir)
	if err != nil {
		return "", err
	}
	if err := writeJSONAtomic(
		privatePath,
		map[string]interface{}{"mcpServers": fullServers},
		0600,
	); err != nil {
		return "", fmt.Errorf("failed to write private MCP config: %w", err)
	}

	launcherPath, err := managedMCPLauncherInstallPath()
	if err != nil {
		return "", err
	}
	if _, err := ensureEmbeddedExecutable(
		launcherPath+".cjs",
		"Trustant managed MCP launcher",
		managedMCPLauncherJS,
	); err != nil {
		return "", err
	}
	if _, err := ensureEmbeddedExecutable(
		launcherPath,
		"Trustant managed MCP launcher shim",
		managedMCPLauncherShim,
	); err != nil {
		return "", err
	}

	publicServers := make(map[string]interface{}, len(fullServers))
	for name, raw := range fullServers {
		if credentialBearingMCPServer(name) {
			publicServers[name] = map[string]interface{}{
				"type":      "stdio",
				"command":   "trustant-mcp-launch",
				"args":      []string{name},
				"lifecycle": "eager",
			}
			continue
		}
		publicServers[name] = raw
	}
	if err := writeJSONAtomic(
		filepath.Join(projectDir, ".mcp.json"),
		map[string]interface{}{
			"mcpServers": publicServers,
			// WHY: by default pi-mcp-adapter also declares one mcp__<server> tool
			// per server, beside the `mcp` proxy that the managed extension checks.
			"settings": map[string]interface{}{"namespaceProxyTools": false},
		},
		0644,
	); err != nil {
		return "", fmt.Errorf("failed to write credential-free MCP config: %w", err)
	}
	return privatePath, nil
}

// toStringSlice coerces a []string or []interface{} (as produced by JSON
// unmarshaling) into a []string, dropping non-string elements.
func toStringSlice(v interface{}) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []interface{}:
		out := make([]string, 0, len(s))
		for _, e := range s {
			if str, ok := e.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

// toStringMap coerces a map[string]string or map[string]interface{} (as produced
// by JSON unmarshaling) into a map[string]string, keeping only string values.
func toStringMap(v interface{}) map[string]string {
	switch m := v.(type) {
	case map[string]string:
		return m
	case map[string]interface{}:
		out := make(map[string]string, len(m))
		for k, e := range m {
			if str, ok := e.(string); ok {
				out[k] = str
			}
		}
		return out
	}
	return nil
}

// trustantPiRuntimeManifestPath keeps the mutable host contract outside the
// application checkout. WHY: generated project files are model-editable input,
// while the selected workbench boundary must remain host-owned.
func trustantPiRuntimeManifestPath() (string, error) {
	if trustantPiRuntimeManifestPathOverride != "" {
		return trustantPiRuntimeManifestPathOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home for Trustant Pi runtime manifest: %w", err)
	}
	return filepath.Join(home, ".config", "trustant", "pi-runtime.json"), nil
}

var trustantPiRuntimeManifestPathOverride string
