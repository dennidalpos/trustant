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
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const trustantPiRuntimeManifestVersion = 2

var trustantPiRuntimeManifestPathOverride string
var trustantPiExtensionPathOverride string

// trustantPiRuntimeWorkbench is one credential-free, host-owned application
// contract. Workspace deliberately names the active checkout, not the durable
// bare repository under WORKSPACE_DIR.
type trustantPiRuntimeWorkbench struct {
	App                string   `json:"app"`
	Workspace          string   `json:"workspace"`
	DevelopmentURL     string   `json:"developmentUrl"`
	BrowserURL         string   `json:"browserUrl"`
	RequiredMCPServers []string `json:"requiredMcpServers"`
	MCPConfig          string   `json:"mcpConfig"`
	WatcherLog         string   `json:"watcherLog"`
}

// trustantPiRuntimeManifest retains the versioned workbenches envelope. WHY:
// every consumer must validate one host contract instead of interpreting
// incompatible files carried in the same TRUSTANT_RUNTIME_CONFIG variable.
type trustantPiRuntimeManifest struct {
	Version     int                          `json:"version"`
	Workbenches []trustantPiRuntimeWorkbench `json:"workbenches"`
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

// trustantPiExtensionPath resolves the extension installed by acp's
// setup.sh. WHY: managed mode must fail before starting a session when the
// deterministic policy artifact is absent instead of silently running plain Pi.
func trustantPiExtensionPath() (string, error) {
	if trustantPiExtensionPathOverride != "" {
		return trustantPiExtensionPathOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home for Trustant Pi extension: %w", err)
	}
	path := filepath.Join(home, ".local", "lib", "truacp", "extensions", "trustant-runtime.ts")
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("Trustant Pi extension is not installed at %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("Trustant Pi extension is not a regular file: %s", path)
	}
	return path, nil
}

// browserVisibleDevelopmentURL derives Vite's public origin from the browser's
// Trustant request. WHY: localhost and the configured OpenServerless API host
// describe different network surfaces and cannot be substituted for the URL
// the user can actually open.
func browserVisibleDevelopmentURL(r *http.Request) (string, error) {
	scheme := "http"
	if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); forwarded != "" {
		scheme = forwarded
	} else if r.TLS != nil {
		scheme = "https"
	}
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported browser-visible protocol %q", scheme)
	}

	requestURL, err := url.Parse(scheme + "://" + r.Host)
	if err != nil || requestURL.Hostname() == "" {
		return "", fmt.Errorf("invalid Trustant request host %q", r.Host)
	}
	const trustantPrefix = "trustant."
	if !strings.HasPrefix(requestURL.Hostname(), trustantPrefix) {
		return "", fmt.Errorf("invalid Trustant request host %q: expected trustant.<domain>", r.Host)
	}
	viteHost := "vite." + strings.TrimPrefix(requestURL.Hostname(), trustantPrefix)
	if port := requestURL.Port(); port != "" {
		viteHost = net.JoinHostPort(viteHost, port)
	}
	return (&url.URL{Scheme: scheme, Host: viteHost}).String(), nil
}

// writeTrustantPiRuntimeManifest publishes an atomic, private manifest after
// project MCP generation. WHY: the required server list must describe the exact
// .mcp.json that Pi will consume, not a pre-login or inferred service set.
func writeTrustantPiRuntimeManifest(app, projectDir, browserURL, watcherLog string) (string, error) {
	canonicalProjectDir, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve Trustant workbench %s: %w", projectDir, err)
	}
	canonicalProjectDir, err = filepath.Abs(canonicalProjectDir)
	if err != nil {
		return "", fmt.Errorf("failed to make Trustant workbench absolute: %w", err)
	}
	parsedBrowserURL, err := url.Parse(browserURL)
	if err != nil || parsedBrowserURL.Host == "" ||
		(parsedBrowserURL.Scheme != "http" && parsedBrowserURL.Scheme != "https") {
		return "", fmt.Errorf("invalid browser-visible application URL %q", browserURL)
	}
	canonicalWatcherLog, err := filepath.Abs(watcherLog)
	if err != nil {
		return "", fmt.Errorf("failed to make watcher log absolute: %w", err)
	}
	watcherInfo, err := os.Stat(canonicalWatcherLog)
	if err != nil {
		return "", fmt.Errorf("failed to inspect watcher log %s: %w", canonicalWatcherLog, err)
	}
	if !watcherInfo.Mode().IsRegular() || watcherInfo.Mode().Perm() != 0600 {
		return "", fmt.Errorf("watcher log must be a private regular file: %s", canonicalWatcherLog)
	}
	if rel, err := filepath.Rel(canonicalProjectDir, canonicalWatcherLog); err != nil ||
		(rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", fmt.Errorf("watcher log must remain outside the workbench: %s", canonicalWatcherLog)
	}

	data, err := os.ReadFile(filepath.Join(canonicalProjectDir, ".mcp.json"))
	if err != nil {
		return "", fmt.Errorf("failed to read generated MCP config: %w", err)
	}
	var config struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return "", fmt.Errorf("failed to parse generated MCP config: %w", err)
	}
	if len(config.MCPServers) == 0 {
		return "", errors.New("generated MCP config declares no servers")
	}
	servers := make([]string, 0, len(config.MCPServers))
	for name := range config.MCPServers {
		if strings.TrimSpace(name) == "" {
			return "", errors.New("generated MCP config contains an empty server name")
		}
		servers = append(servers, name)
	}
	sort.Strings(servers)
	privateMCPConfig, err := managedMCPConfigPath(canonicalProjectDir)
	if err != nil {
		return "", err
	}
	privateMCPConfig, err = filepath.Abs(privateMCPConfig)
	if err != nil {
		return "", fmt.Errorf("failed to make private MCP config absolute: %w", err)
	}
	privateMCPInfo, err := os.Stat(privateMCPConfig)
	if err != nil {
		return "", fmt.Errorf("failed to inspect private MCP config: %w", err)
	}
	if !privateMCPInfo.Mode().IsRegular() || privateMCPInfo.Mode().Perm() != 0600 {
		return "", errors.New("private MCP config must be a mode-0600 regular file")
	}
	if rel, err := filepath.Rel(canonicalProjectDir, privateMCPConfig); err != nil ||
		(rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", errors.New("private MCP config must remain outside the workbench")
	}
	privateData, err := os.ReadFile(privateMCPConfig)
	if err != nil {
		return "", fmt.Errorf("failed to read private MCP config: %w", err)
	}
	var privateConfig struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(privateData, &privateConfig); err != nil {
		return "", fmt.Errorf("failed to parse private MCP config: %w", err)
	}
	for _, name := range servers {
		if _, ok := privateConfig.MCPServers[name]; !ok {
			return "", fmt.Errorf("private MCP config is missing server %q", name)
		}
	}
	if len(privateConfig.MCPServers) != len(servers) {
		return "", errors.New("private MCP config server set does not match the credential-free config")
	}

	manifest := trustantPiRuntimeManifest{
		Version: trustantPiRuntimeManifestVersion,
		Workbenches: []trustantPiRuntimeWorkbench{{
			App:       app,
			Workspace: canonicalProjectDir,
			// WHY: verification runs beside the managed Vite process and must use
			// the shared local port only after matching this exact workbench.
			DevelopmentURL:     "http://localhost:5173",
			BrowserURL:         browserURL,
			RequiredMCPServers: servers,
			MCPConfig:          privateMCPConfig,
			WatcherLog:         canonicalWatcherLog,
		}},
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to encode Trustant Pi runtime manifest: %w", err)
	}
	manifestPath, err := trustantPiRuntimeManifestPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0700); err != nil {
		return "", fmt.Errorf("failed to create Trustant Pi runtime config directory: %w", err)
	}
	temporaryPath := manifestPath + ".tmp"
	defer os.Remove(temporaryPath)
	if err := os.WriteFile(temporaryPath, encoded, 0600); err != nil {
		return "", fmt.Errorf("failed to write Trustant Pi runtime manifest: %w", err)
	}
	if err := os.Rename(temporaryPath, manifestPath); err != nil {
		return "", fmt.Errorf("failed to publish Trustant Pi runtime manifest: %w", err)
	}
	return manifestPath, nil
}
