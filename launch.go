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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"
)

const (
	// Preserve the historical public port split: TruACP replaces OpenCode on the
	// left pane without changing ingress/proxy contracts; Vite remains on 5173.
	truacpPort        = 4096
	opsdevelPort      = 5173
	localLoopbackHost = "127.0.0.1"
	// WHY: ~/.local/bin contains the generated wrapper itself, so resolving the
	// upstream Milvus CLI through PATH can recurse or follow a stale uv symlink.
	globalMilvusCLIPath = "/usr/local/bin/milvus_cli"
)

// develPreviewPort is where the preview of the app in Edit listens. Tests replace it.
var develPreviewPort = opsdevelPort

var runtimeLifecycleMu sync.Mutex
var workbenchActivityMu sync.RWMutex

// lockRuntimeLifecycle serializes launch, stop, and redeploy operations because
// all applications share TruACP :4096, Vite :5173, and one process-group marker.
// Browser tabs can submit overlapping requests; allowing them to proceed in
// parallel lets a late request mistake the runtime just started by an earlier
// request for an orphan and either kill it or report a false port conflict.
func lockRuntimeLifecycle(operation string) func() {
	log.Printf("Runtime lifecycle: waiting for %s", operation)
	runtimeLifecycleMu.Lock()
	log.Printf("Runtime lifecycle: acquired for %s", operation)
	return func() {
		log.Printf("Runtime lifecycle: released for %s", operation)
		runtimeLifecycleMu.Unlock()
	}
}

// opsConfig mirrors the service blocks of ~/.ops/config.json that drive MCP
// server generation and CLI tooling at launch time (see spec/4-launch.md).
type opsConfig struct {
	S3 struct {
		Host   string `json:"host"`
		Port   int    `json:"port"`
		Bucket struct {
			Data   string `json:"data"`
			Static string `json:"static"`
		} `json:"bucket"`
		Access struct {
			Key string `json:"key"`
		} `json:"access"`
		Secret struct {
			Key string `json:"key"`
		} `json:"secret"`
	} `json:"s3"`
	Postgres struct {
		Database string `json:"database"`
		Username string `json:"username"`
		Password string `json:"password"`
		Host     string `json:"host"`
		Port     int    `json:"port"`
		URL      string `json:"url"`
	} `json:"postgres"`
	Redis struct {
		Port     int    `json:"port"`
		Password string `json:"password"`
		URL      string `json:"url"`
		Service  string `json:"service"`
		Prefix   string `json:"prefix"`
	} `json:"redis"`
	Milvus struct {
		Host  string `json:"host"`
		Port  int    `json:"port"`
		Token string `json:"token"`
		DB    struct {
			Name string `json:"name"`
		} `json:"db"`
	} `json:"milvus"`
	MongoDB struct {
		URI              string `json:"uri"`
		URL              string `json:"url"`
		ConnectionString string `json:"connection_string"`
		Host             string `json:"host"`
		Port             int    `json:"port"`
		Database         string `json:"database"`
		Username         string `json:"username"`
		Password         string `json:"password"`
		AuthSource       string `json:"auth_source"`
	} `json:"mongodb"`
	MongoDBURI string `json:"MONGODB_URI"`
}

// opsConfigPath returns the path to ~/.ops/config.json.
func opsConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ops", "config.json")
}

// loadOpsConfig reads and parses ~/.ops/config.json. A missing file is not an
// error — it returns a zero-value config so the caller emits no MCP servers.
func loadOpsConfig() (*opsConfig, error) {
	path := opsConfigPath()
	if path == "" {
		return &opsConfig{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &opsConfig{}, nil
		}
		return nil, err
	}
	var cfg opsConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

// buildLaunchMCPConfig builds the OpenCode `mcp` section from ~/.ops/config.json
// per spec/4-launch.md. Each server is added only when its backing config block
// is present. Returns nil when no services are configured so the caller emits no
// mcp section. Reading the config is best-effort: failures are logged and yield
// an empty section rather than blocking a launch.
func buildLaunchMCPConfig() map[string]interface{} {
	cfg, err := loadOpsConfig()
	if err != nil {
		log.Printf("Warning: failed to load ~/.ops/config.json for MCP generation: %s", err)
		return nil
	}
	return buildMCPFromOpsConfig(cfg)
}

// buildMCPFromOpsConfig is the pure builder behind buildLaunchMCPConfig: it maps
// a parsed opsConfig to the OpenCode mcp section. Each server is added only when
// its backing config block is present; returns nil when nothing is configured.
func buildMCPFromOpsConfig(cfg *opsConfig) map[string]interface{} {
	mcp := make(map[string]interface{})

	if cfg.S3.Host != "" {
		mcp["s3"] = map[string]interface{}{
			"type":    "local",
			"command": []string{"mcp-s3"},
			"environment": map[string]string{
				"S3_ENDPOINT":           fmt.Sprintf("http://%s:%d", cfg.S3.Host, cfg.S3.Port),
				"AWS_ACCESS_KEY_ID":     cfg.S3.Access.Key,
				"AWS_SECRET_ACCESS_KEY": cfg.S3.Secret.Key,
				"S3_CONNECTION_NAME":    "default",
				"S3_USE_PATH_STYLE":     "true",
			},
			"enabled": true,
			"timeout": 30000,
		}
	}

	if cfg.Postgres.Database != "" {
		mcp["postgres"] = map[string]interface{}{
			"type":    "local",
			"command": []string{"postgres-mcp", "--access-mode=unrestricted"},
			"environment": map[string]string{
				"DATABASE_URI": cfg.Postgres.URL,
			},
			"enabled": true,
			"timeout": 30000,
		}
	}

	if cfg.Redis.URL != "" || cfg.Redis.Port != 0 {
		mcp["redis"] = map[string]interface{}{
			"type": "local",
			"command": []string{
				"trustant-redis-mcp",
				"--host", cfg.Redis.Service,
				"--port", fmt.Sprintf("%d", cfg.Redis.Port),
				"--username", redisUsername(cfg),
				"--password", cfg.Redis.Password,
			},
			"environment": map[string]string{
				"REDIS_USERNAME":        redisUsername(cfg),
				"REDIS_HOST":            cfg.Redis.Service,
				"REDIS_PORT":            fmt.Sprintf("%d", cfg.Redis.Port),
				"REDIS_PWD":             cfg.Redis.Password,
				"TRUSTANT_REDIS_PREFIX": cfg.Redis.Prefix,
			},
			"enabled": true,
			"timeout": 30000,
		}
	}

	if cfg.Milvus.Host != "" {
		mcp["milvus"] = map[string]interface{}{
			"type": "local",
			"command": []string{
				"mcp-server-milvus",
				"--milvus-token", cfg.Milvus.Token,
				"--milvus-db", cfg.Milvus.DB.Name,
				"--milvus-uri", fmt.Sprintf("http://%s:%d", cfg.Milvus.Host, cfg.Milvus.Port),
			},
			"environment": map[string]string{
				"MILVUS_URI": fmt.Sprintf("http://%s:%d", cfg.Milvus.Host, cfg.Milvus.Port),
			},
			"enabled": true,
			"timeout": 30000,
		}
	}

	if uri := mongodbConnectionString(cfg); uri != "" {
		mcp["mongodb"] = map[string]interface{}{
			"type":    "local",
			"command": []string{"mongodb-mcp-server"},
			"environment": map[string]string{
				"MDB_MCP_CONNECTION_STRING": uri,
			},
			"enabled": true,
			"timeout": 30000,
		}
	}

	if len(mcp) == 0 {
		return nil
	}
	return mcp
}

// wskPropsPath is the OpenWhisk properties file written by `ops -login`, the
// first thing `ops ide deploy` requires. WSK_CONFIG_FILE overrides the default.
func wskPropsPath() string {
	if p := os.Getenv("WSK_CONFIG_FILE"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".wskprops")
}

// wskPropsHasSession reports whether the properties file carries both APIHOST
// and AUTH. `ops ide login` exits 0 even when its inner login fails, so a clean
// exit alone does not prove a session exists.
func wskPropsHasSession(data []byte) bool {
	var host, auth bool
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		switch strings.TrimSpace(key) {
		case "APIHOST":
			host = true
		case "AUTH":
			auth = true
		}
	}
	return host && auth
}

// loginUserWait bounds how long a login waits for the operator to finish
// creating a user; loginUserRetry is the pause between attempts. Variables so
// tests can shorten them.
var (
	loginUserWait  = 5 * time.Minute
	loginUserRetry = 10 * time.Second
)

// opsUserNotReady reports whether the login output says the user does not exist
// yet: `ops admin adduser` only creates the whiskuser resource, and the
// operator may still be provisioning it, notably right after a deploy.
func opsUserNotReady(output []byte, user string) bool {
	return strings.Contains(string(output), "no user "+user+" found")
}

// opsLoginPending reports whether the login action did not answer in time: the
// controller turns a blocking call that outlives its wait into 202 "Response
// not yet ready". It happens while the cluster is starting action pods slowly,
// notably right after a deploy (#260), and a later attempt succeeds.
func opsLoginPending(output []byte) bool {
	return strings.Contains(string(output), "Response not yet ready")
}

// runOpsIDELogin runs `ops ide login` in dir and verifies that it left a
// session. The properties file is removed first so a stale one from a previous
// app cannot pass for this login. While the user is not ready yet, or the login
// action has not answered in time (opsLoginPending), the login is repeated for
// up to loginUserWait, calling onWait with pending set for the second case
// before each pause; a nil onWait means the caller cannot show the wait, so it
// fails at once. A login
// that otherwise succeeded only in appearance is retried once; if it still left
// no session the error says so, instead of the deploy failing later with
// "please run ops ide login first".
func runOpsIDELogin(dir, user string, onWait func(pending bool)) ([]byte, error) {
	path := wskPropsPath()
	deadline := time.Now().Add(loginUserWait)
	for attempt := 1; ; {
		if path != "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				log.Printf("Warning: failed to remove %s before ops ide login: %s", path, err)
			}
		}
		// ops ide login merges into the global ~/.ops/config.json: clear it before
		// every attempt, the retry included, so no stale service block survives.
		removeOpsConfig()
		loginCmd := opsIDECommand(dir, "login")
		output, err := loginCmd.CombinedOutput()
		if err == nil {
			if path == "" {
				return output, nil
			}
			if data, rerr := os.ReadFile(path); rerr == nil && wskPropsHasSession(data) {
				return output, nil
			}
		}
		if notReady, pending := opsUserNotReady(output, user), opsLoginPending(output); notReady || pending {
			what := "user " + user + " is not ready"
			if pending {
				what = "the login action did not answer in time"
			}
			if onWait == nil {
				return output, fmt.Errorf("%s", what)
			}
			if !time.Now().Before(deadline) {
				return output, fmt.Errorf("%s, still after %s", what, loginUserWait)
			}
			log.Printf("ops ide login for %s: %s, retrying in %s", user, what, loginUserRetry)
			onWait(pending)
			time.Sleep(loginUserRetry)
			continue
		}
		if err != nil {
			return output, err
		}
		log.Printf("ops ide login exited 0 but left no session in %s (attempt %d), output: %s", path, attempt, string(output))
		if attempt == 2 {
			return output, fmt.Errorf("login finished without creating a session (%s has no APIHOST/AUTH)", path)
		}
		attempt++
	}
}

// logOpsServiceBlocks reports which service blocks are present in
// ~/.ops/config.json after `ops ide login`. The MCP servers and CLI wrappers are
// generated only for present blocks (see buildMCPFromOpsConfig), so a missing
// block here is the root cause of a skipped/empty MCP server. Purely diagnostic.
func logOpsServiceBlocks(app string) {
	cfg, err := loadOpsConfig()
	if err != nil {
		log.Printf("Warning: could not read ~/.ops/config.json for %s after login: %s", app, err)
		return
	}
	for _, s := range []struct {
		name    string
		present bool
	}{
		{"s3", cfg.S3.Host != ""},
		{"postgres", cfg.Postgres.Database != ""},
		{"redis", cfg.Redis.URL != "" || cfg.Redis.Port != 0},
		{"milvus", cfg.Milvus.Host != ""},
		{"mongodb", mongodbConnectionString(cfg) != ""},
	} {
		if s.present {
			log.Printf("  - service %q configured for %s; MCP server will be generated", s.name, app)
		} else {
			log.Printf("  - service %q absent from ~/.ops/config.json for %s; MCP server will be skipped", s.name, app)
		}
	}
}

func appServiceRuntimeEnv(base []string) []string {
	// The assistant and the watcher run model-driven code: the login secrets of
	// this server must not be in their environment.
	base = withoutAuthEnvironment(base)
	cfg, err := loadOpsConfig()
	if err != nil {
		log.Printf("Warning: failed to load ~/.ops/config.json for service runtime env: %s", err)
		return base
	}
	if uri := mongodbConnectionString(cfg); uri != "" {
		base = append(base, "MONGODB_URI="+uri)
	}
	return base
}

// appendEnvironmentOverrides removes inherited/application values for the
// supplied keys before appending the host-owned values. This keeps managed
// notebook settings authoritative even if a stale process or app env carries
// variables with the same names.
func appendEnvironmentOverrides(base []string, overrides ...string) []string {
	keys := make(map[string]struct{}, len(overrides))
	for _, entry := range overrides {
		if key, _, ok := strings.Cut(entry, "="); ok {
			keys[key] = struct{}{}
		}
	}
	filtered := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := keys[key]; replaced {
				continue
			}
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, overrides...)
}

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

// mongodbConnectionString returns a MongoDB URI only from the official
// post-login config surface. Arbitrary workbench env vars do not enable MongoDB.
func mongodbConnectionString(cfg *opsConfig) string {
	for _, direct := range []string{
		cfg.MongoDB.URI,
		cfg.MongoDB.URL,
		cfg.MongoDB.ConnectionString,
		cfg.MongoDBURI,
	} {
		if direct = strings.TrimSpace(direct); direct != "" {
			return direct
		}
	}

	host := strings.TrimSpace(cfg.MongoDB.Host)
	database := strings.Trim(strings.TrimSpace(cfg.MongoDB.Database), "/")
	if host == "" || database == "" {
		return ""
	}
	if strings.Contains(host, "://") {
		return host
	}

	u := url.URL{
		Scheme: "mongodb",
		Host:   host,
		Path:   "/" + database,
	}
	if cfg.MongoDB.Port != 0 && !strings.Contains(host, ":") {
		u.Host = net.JoinHostPort(host, fmt.Sprintf("%d", cfg.MongoDB.Port))
	}
	if cfg.MongoDB.Username != "" {
		if cfg.MongoDB.Password != "" {
			u.User = url.UserPassword(cfg.MongoDB.Username, cfg.MongoDB.Password)
		} else {
			u.User = url.User(cfg.MongoDB.Username)
		}
	}
	if cfg.MongoDB.AuthSource != "" {
		q := u.Query()
		q.Set("authSource", cfg.MongoDB.AuthSource)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// redisUsername derives the Redis user from the config prefix: the prefix with
// its trailing char (the ":") removed, e.g. "trureact:" -> "trureact". This is
// the "current user" used both for the redis MCP server's REDIS_USERNAME and as
// the redis-cli --user argument (see spec/4-launch.md).
func redisUsername(cfg *opsConfig) string {
	user := cfg.Redis.Prefix
	if user != "" {
		user = user[:len(user)-1]
	}
	return user
}

// localBinPrefix is the PATH the ~/.local/bin wrapper scripts set so they can
// invoke the real CLI binaries by bare name without re-entering the wrappers
// themselves: /usr/bin on Linux, /opt/homebrew/bin/ on Mac (see
// spec/4-launch.md line 4).
func localBinPrefix() string {
	if runtime.GOOS == "darwin" {
		return "/opt/homebrew/bin/"
	}
	return "/usr/bin"
}

// setupServiceToolingFromConfig renders every companion CLI from the same
// post-login snapshot used for MCP generation. WHY: reading config separately
// can produce a Redis wrapper and MCP entry with different endpoints if login
// refreshes the file between the two operations. Every wrapper sets PATH to
// localBinPrefix() and invokes the real binary by bare name so it cannot
// re-enter ~/.local/bin; Milvus instead derives its interpreter from the exact
// global entry point.
func setupServiceToolingFromConfig(cfg *opsConfig) error {
	return setupServiceToolingFromConfigWithMilvusEntryPoint(cfg, globalMilvusCLIPath)
}

// setupServiceToolingFromConfigWithMilvusEntryPoint keeps the global
// implementation path explicit for regression fixtures while the production
// call fixes it outside ~/.local/bin. No caller may rediscover it through PATH.
func setupServiceToolingFromConfigWithMilvusEntryPoint(cfg *opsConfig, globalClientPath string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("locate home for service tooling: %w", err)
	}
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("create service wrapper directory: %w", err)
	}
	prefix := localBinPrefix()
	var wrapperErrors []error

	if cfg.S3.Host != "" {
		if err := writeServiceWrapper(binDir, "rclone", fmt.Sprintf(
			"#!/bin/bash\n"+
				"export PATH=%s\n"+
				"export RCLONE_CONFIG_S3_TYPE=s3\n"+
				"export RCLONE_CONFIG_S3_PROVIDER=SeaweedFS\n"+
				"export RCLONE_CONFIG_S3_ACCESS_KEY_ID='%s'\n"+
				"export RCLONE_CONFIG_S3_SECRET_ACCESS_KEY='%s'\n"+
				"export RCLONE_CONFIG_S3_ENDPOINT='http://%s:%d'\n"+
				"export RCLONE_CONFIG_S3_REGION=us-east-1\n"+
				"export RCLONE_CONFIG_WEB_TYPE=alias\n"+
				"export RCLONE_CONFIG_WEB_REMOTE=s3:%s\n"+
				"export RCLONE_CONFIG_DATA_TYPE=alias\n"+
				"export RCLONE_CONFIG_DATA_REMOTE=s3:%s\n"+
				"exec rclone \"$@\"\n",
			prefix, cfg.S3.Access.Key, cfg.S3.Secret.Key, cfg.S3.Host, cfg.S3.Port,
			cfg.S3.Bucket.Static, cfg.S3.Bucket.Data)); err != nil {
			wrapperErrors = append(wrapperErrors, err)
		}
	}
	if cfg.Postgres.Database != "" {
		if err := writeServiceWrapper(binDir, "psql", fmt.Sprintf(
			"#!/bin/bash\nexport PATH=%s\nexec psql \"%s\" \"$@\"\n",
			prefix, cfg.Postgres.URL)); err != nil {
			wrapperErrors = append(wrapperErrors, err)
		}
	}
	if cfg.Redis.URL != "" || cfg.Redis.Port != 0 {
		user := redisUsername(cfg)
		if err := writeServiceWrapper(binDir, "redis-cli", fmt.Sprintf(
			"#!/bin/bash\n"+
				"export PATH=%s\n"+
				"export REDISCLI_AUTH='%s'\n"+
				"exec redis-cli -h '%s' --user '%s' -p '%d' \"$@\"\n",
			prefix, cfg.Redis.Password, cfg.Redis.Service, user, cfg.Redis.Port)); err != nil {
			wrapperErrors = append(wrapperErrors, err)
		}
	}
	if cfg.Milvus.Host != "" {
		// WHY: the global path is outside ~/.local/bin, so the configured
		// milvus_cli wrapper cannot rediscover itself through PATH.
		if body, err := renderMilvusCliWrapper(globalClientPath, cfg); err != nil {
			wrapperErrors = append(wrapperErrors, fmt.Errorf("render milvus_cli wrapper: %w", err))
		} else {
			if err := writeServiceWrapper(binDir, "milvus_cli", body); err != nil {
				wrapperErrors = append(wrapperErrors, err)
			}
		}
	}
	return errors.Join(wrapperErrors...)
}

// renderMilvusCliWrapper renders the embedded milvus_cli.tmpl with the milvus
// config and the interpreter resolved from the exact globally installed
// `milvus_cli` entry point.
func renderMilvusCliWrapper(globalClientPath string, cfg *opsConfig) (string, error) {
	pythonVenv, err := milvusPythonInterpreter(globalClientPath)
	if err != nil {
		return "", err
	}
	tmpl, err := template.New("milvus_cli").Parse(milvusCliTemplate)
	if err != nil {
		return "", fmt.Errorf("parse milvus_cli template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, struct {
		PythonVenv string
		Host       string
		Port       int
		Token      string
		DbName     string
	}{
		PythonVenv: pythonVenv,
		Host:       cfg.Milvus.Host,
		Port:       cfg.Milvus.Port,
		Token:      cfg.Milvus.Token,
		DbName:     cfg.Milvus.DB.Name,
	}); err != nil {
		return "", fmt.Errorf("render milvus_cli template: %w", err)
	}
	return buf.String(), nil
}

// milvusPythonInterpreter returns the interpreter from the global
// milvus_cli shebang. WHY: scanning PATH is unsafe after the generated
// ~/.local/bin wrapper has taken precedence and can select the wrapper again.
func milvusPythonInterpreter(globalClientPath string) (string, error) {
	data, err := os.ReadFile(globalClientPath)
	if err != nil {
		return "", fmt.Errorf("read global milvus_cli at %s: %w", globalClientPath, err)
	}
	firstLine := string(data)
	if idx := strings.IndexByte(firstLine, '\n'); idx != -1 {
		firstLine = firstLine[:idx]
	}
	interpreter := strings.TrimSpace(strings.TrimPrefix(firstLine, "#!"))
	if interpreter == "" || interpreter == firstLine {
		return "", fmt.Errorf("global milvus_cli at %s has no interpreter shebang", globalClientPath)
	}
	if !filepath.IsAbs(interpreter) {
		return "", fmt.Errorf("global milvus_cli at %s uses non-absolute interpreter", globalClientPath)
	}
	return interpreter, nil
}

// writeServiceWrapper atomically installs one regular executable into binDir.
// WHY: os.WriteFile follows an existing symlink, which can overwrite a
// package-managed uv target when replacing the old milvus_cli installation.
func writeServiceWrapper(binDir, name, body string) (err error) {
	path := filepath.Join(binDir, name)
	temp, err := os.CreateTemp(binDir, "."+name+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary %s wrapper: %w", name, err)
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if _, err := temp.WriteString(body); err != nil {
		return fmt.Errorf("write temporary %s wrapper: %w", name, err)
	}
	if err := temp.Chmod(0755); err != nil {
		return fmt.Errorf("chmod temporary %s wrapper: %w", name, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary %s wrapper: %w", name, err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("install %s wrapper: %w", name, err)
	}
	log.Printf("Configured %s wrapper at %s", name, path)
	return nil
}

// getPgidFile returns the path to the pgid file inside WorkbenchDir
func getPgidFile() string {
	return filepath.Join(WorkbenchDir, "pgid")
}

// getCurrentFile returns the path to the current app name file inside WorkbenchDir
func getCurrentFile() string {
	return filepath.Join(WorkbenchDir, "current")
}

// writeCurrentApp writes the current app name to the current file and workspace config
func writeCurrentApp(name string) error {
	if err := os.WriteFile(getCurrentFile(), []byte(name), 0644); err != nil {
		return err
	}
	return updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		wsCfg.Current = name
		return nil
	})
}

// readCurrentApp reads the current app name from the current file
func readCurrentApp() (string, error) {
	data, err := os.ReadFile(getCurrentFile())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func processGroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := killProcess(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// managedRuntimeHealthyForApp identifies only a Trustant-owned runtime: the
// durable current/pgid markers must agree with the requested app, the process
// group must still exist, and both shared listeners must answer. Port checks
// alone are deliberately insufficient because an unrelated listener must be
// reclaimed instead of being reused as a successful launch.
func managedRuntimeHealthyForApp(app string, leftPort, rightPort int) bool {
	current, err := readCurrentApp()
	if err != nil || current != app {
		return false
	}
	pgid, err := readPgid()
	if err != nil || !processGroupAlive(pgid) {
		return false
	}
	return isPortListening(leftPort) && isPortListening(rightPort)
}

// canonicalWorkbenchPath returns the path OpenCode uses to store project and
// session state. In the pod /home/trustant/workbench may be a symlink into the
// persistent workspace volume, so resolve the parent even before the app
// checkout exists.
func canonicalWorkbenchPath(app string) (string, error) {
	workbenchPath, err := filepath.Abs(filepath.Join(WorkbenchDir, app))
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(workbenchPath); err == nil {
		return resolved, nil
	}
	parent := filepath.Dir(workbenchPath)
	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolvedParent, filepath.Base(workbenchPath)), nil
	}
	return workbenchPath, nil
}

// removeCurrentFile removes the current app name file and clears it from workspace config
func removeCurrentFile() {
	os.Remove(getCurrentFile())
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		wsCfg.Current = ""
		return nil
	}); err != nil {
		log.Printf("Warning: failed to clear current app: %s", err)
	}
}

// isPortFree checks if a port is available for use
func isPortFree(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// reclaimPort forcefully frees a TCP port by killing whatever is listening on
// it. This is the fallback for orphaned launches: when a prior opencode/devel
// process still holds 4096/5173 but its pgid file is gone (so
// terminateLeftoverProcesses found nothing to kill), the port-free check would
// otherwise wedge the launcher. Best-effort; returns true if the port ended up
// free. Uses `lsof` to find the listeners by port, independent of any pgid file.
func reclaimPort(port int) bool {
	out, err := exec.Command("lsof", "-nP", "-tiTCP:"+strconv.Itoa(port), "-sTCP:LISTEN").Output()
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			pid, convErr := strconv.Atoi(strings.TrimSpace(line))
			if convErr != nil || pid <= 0 {
				continue
			}
			log.Printf("reclaimPort: killing orphaned pid %d holding port %d", pid, port)
			killProcess(pid, syscall.SIGKILL)
		}
	}
	// Give the OS a moment to release the socket, then confirm.
	for i := 0; i < 8; i++ {
		if isPortFree(port) {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return isPortFree(port)
}

// isPortListening checks if a port is accepting connections
func isPortListening(port int) bool {
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", localLoopbackHost, port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// waitForPort waits for a port to start accepting connections
func waitForPort(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if isPortListening(port) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("port %d not listening after %v", port, timeout)
}

// bootMarker identifies the PID space a process group ID belongs to: the kernel
// boot and the start time of PID 1, because a WSL distro or a container can
// restart its processes while the kernel keeps running. It is empty where /proc
// is missing, which disables the check.
var bootMarker = func() string {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	marker := strings.TrimSpace(string(boot))
	if stat, err := os.ReadFile("/proc/1/stat"); err == nil {
		// Field 22 (starttime), counted after the parenthesised command name.
		if fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:])); len(fields) > 19 {
			marker += ":" + fields[19]
		}
	}
	return marker
}

// readPgid reads the process group ID from the pgid file. Where the workbench
// survives a restart, so does the file, while its number may now belong to an
// unrelated process: a file written before the restart is removed and reported
// as missing. Files without a marker, from older versions, are trusted.
func readPgid() (int, error) {
	data, err := os.ReadFile(getPgidFile())
	if err != nil {
		return 0, err
	}
	group, written, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if now := bootMarker(); written != "" && now != "" && written != now {
		log.Printf("Ignoring process group %s: it was recorded before the last restart", group)
		removePgidFile()
		return 0, os.ErrNotExist
	}
	pgid, err := strconv.Atoi(group)
	if err != nil {
		return 0, err
	}
	// kill(-1) signals every process the server may signal and kill(0) its
	// own group: a damaged file must never reach either.
	if pgid <= 1 {
		log.Printf("Ignoring process group %d: not a valid group to signal", pgid)
		removePgidFile()
		return 0, os.ErrNotExist
	}
	return pgid, nil
}

// writePgid writes the process group ID and the current boot marker.
func writePgid(pgid int) error {
	return os.WriteFile(getPgidFile(), []byte(strconv.Itoa(pgid)+"\n"+bootMarker()), 0644)
}

// removePgidFile removes the pgid file
func removePgidFile() {
	os.Remove(getPgidFile())
}

// killPgid forcefully terminates a process group by its pgid
func killPgid(pgid int) error {
	// -1 is every process and -0 the server's own group, never a launch.
	if pgid <= 1 {
		return fmt.Errorf("refusing to signal process group %d", pgid)
	}
	// Kill the entire process group (negative pgid)
	err := killProcess(-pgid, syscall.SIGKILL)
	if err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

// killOwnedPgid kills group pgid only when it is verifiably the managed runtime
// of the current app (managedRuntimeOwnsGroup), and reports whether it did. A
// recorded number alone is not enough: the runtime may have died and the
// number been reused by an unrelated group, which a SIGKILL would destroy.
func killOwnedPgid(pgid int) bool {
	app, err := readCurrentApp()
	if err != nil || !namePattern.MatchString(app) {
		log.Printf("Not signalling process group %d: no valid current app", pgid)
		return false
	}
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil || !managedRuntimeOwnsGroup(app, workbenchPath, pgid) {
		log.Printf("Not signalling process group %d: it is not the runtime of %s", pgid, app)
		return false
	}
	if err := killPgid(pgid); err != nil {
		log.Printf("Warning: failed to kill process group %d: %s", pgid, err)
	}
	return true
}

// terminateLeftoverProcesses checks for and kills any leftover process group.
// It handles two cases of stale state from a previous launch:
//  1. A pgid file pointing at a still-running process group — kill it by pgid.
//  2. No pgid file, but an orphaned truacp/devel still holding 4096/5173 (the
//     pgid file was removed while the process kept running) — reclaim the ports
//     directly so the upcoming port-free check doesn't wedge the launch.
//
// A `current` file lingering without a pgid file is itself stale, so it is
// cleared too.
func terminateLeftoverProcesses() {
	pgid, err := readPgid()
	if err != nil {
		// No pgid file: nothing to kill by group, but a prior process may still
		// be holding the ports. Reclaim them and clear the stale current marker.
		if isPortListening(truacpPort) || isPortListening(opsdevelPort) {
			log.Printf("No pgid file but ports busy; reclaiming orphaned listeners")
			reclaimPort(truacpPort)
			reclaimPort(opsdevelPort)
		}
		removeCurrentFile()
		return
	}

	log.Printf("Found leftover pgid file with pgid %d, terminating...", pgid)

	if !killOwnedPgid(pgid) {
		// The number may belong to anybody now: leave it alone and free the
		// ports the managed runtime would have held instead.
		reclaimPort(truacpPort)
		reclaimPort(opsdevelPort)
	}

	removePgidFile()
	removeCurrentFile()

	// Wait a bit for ports to be freed
	time.Sleep(500 * time.Millisecond)
}

// ensureRequiredWorkbenchFolders scaffolds the folders every app must have
// (spec/4-launch.md "ensure required folders"). It creates packages/.gitkeep
// when packages/ is missing, and seeds web/ (index.html from the embedded
// template plus favicon.ico and trustant-head.png) when web/ does not already
// exist — an app shipping its own web/ is left untouched. Any created files are
// staged and committed with a fixed message. Best-effort: failures are logged,
// never fatal to a launch.
func ensureRequiredWorkbenchFolders(workbenchPath string) {
	var created []string

	// packages/.gitkeep
	packagesDir := filepath.Join(workbenchPath, "packages")
	if _, err := os.Stat(packagesDir); os.IsNotExist(err) {
		if err := os.MkdirAll(packagesDir, 0755); err != nil {
			log.Printf("ensureRequiredWorkbenchFolders: failed to create packages/: %s", err)
		} else if err := os.WriteFile(filepath.Join(packagesDir, ".gitkeep"), []byte{}, 0644); err != nil {
			log.Printf("ensureRequiredWorkbenchFolders: failed to write packages/.gitkeep: %s", err)
		} else {
			created = append(created, "packages/.gitkeep")
		}
	}

	// web/ — only seed when the folder does not already exist.
	webDir := filepath.Join(workbenchPath, "web")
	if _, err := os.Stat(webDir); os.IsNotExist(err) {
		if err := os.MkdirAll(webDir, 0755); err != nil {
			log.Printf("ensureRequiredWorkbenchFolders: failed to create web/: %s", err)
		} else {
			// index.html from the embedded template, plus the assets it references.
			seeds := map[string]string{
				"index.html":        "web/template.html",
				"favicon.ico":       "web/favicon.ico",
				"trustant-head.png": "web/trustant-head.png",
			}
			for dest, src := range seeds {
				data, err := embeddedWeb.ReadFile(src)
				if err != nil {
					log.Printf("ensureRequiredWorkbenchFolders: failed to read embedded %s: %s", src, err)
					continue
				}
				if err := writeWorkbenchFile(workbenchPath, "web/"+dest, data, 0644); err != nil {
					log.Printf("ensureRequiredWorkbenchFolders: failed to write web/%s: %s", dest, err)
					continue
				}
				created = append(created, "web/"+dest)
			}
		}
	}

	if len(created) == 0 {
		return
	}

	if err := ensureGitIdentity(workbenchPath); err != nil {
		log.Printf("ensureRequiredWorkbenchFolders: %s", err)
		return
	}
	// Skip paths the workbench .gitignore excludes: "git add" on an ignored
	// path prints a hint and exits non-zero, which aborted the scaffold commit.
	tracked := created[:0:0]
	for _, p := range created {
		check := exec.Command("git", "check-ignore", "-q", "--", p)
		check.Dir = workbenchPath
		if check.Run() == nil {
			log.Printf("ensureRequiredWorkbenchFolders: %s is git-ignored, not staged", p)
			continue
		}
		tracked = append(tracked, p)
	}
	if len(tracked) == 0 {
		return
	}
	created = tracked
	addArgs := append([]string{"add"}, created...)
	addCmd := exec.Command("git", addArgs...)
	addCmd.Dir = workbenchPath
	if output, err := addCmd.CombinedOutput(); err != nil {
		log.Printf("ensureRequiredWorkbenchFolders: git add failed: %s", string(output))
		return
	}
	// Only the scaffolded files: a bare commit would also take whatever else
	// was staged in the workbench.
	commitArgs := append([]string{"commit", "-m", "adding required web and packages", "--"}, created...)
	commitCmd := exec.Command("git", commitArgs...)
	commitCmd.Dir = workbenchPath
	if output, err := commitCmd.CombinedOutput(); err != nil {
		log.Printf("ensureRequiredWorkbenchFolders: git commit failed: %s", string(output))
		return
	}
	log.Printf("ensureRequiredWorkbenchFolders: scaffolded and committed %v", created)
}

func workspaceRepoExists(workspacePath string) bool {
	if _, err := os.Stat(filepath.Join(workspacePath, "config")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(workspacePath, ".git", "config")); err == nil {
		return true
	}
	return false
}

func ensureNodeDependencies(workbenchPath, app string) {
	if _, err := os.Stat(filepath.Join(workbenchPath, "package.json")); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(workbenchPath, "node_modules")); err == nil {
		return
	}
	log.Printf("Running npm install in workbench/%s...", app)
	npmCmd := exec.Command("npm", "install")
	npmCmd.Dir = workbenchPath
	if output, err := npmCmd.CombinedOutput(); err != nil {
		log.Printf("Warning: npm install failed: %s, output: %s", err, string(output))
	}
}

func restoreMissingWorkbenchCheckouts() {
	workspaceRoot := filepath.Join(WorkspaceDir, "workspace")
	entries, err := os.ReadDir(workspaceRoot)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("Warning: failed to read workspace repos for workbench restore: %s", err)
		}
		return
	}
	if err := os.MkdirAll(WorkbenchDir, 0755); err != nil {
		log.Printf("Warning: failed to create workbench dir for restore: %s", err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		app := entry.Name()
		if !namePattern.MatchString(app) {
			continue
		}
		workspacePath := filepath.Join(workspaceRoot, app)
		if !workspaceRepoExists(workspacePath) {
			continue
		}
		workbenchPath, _ := filepath.Abs(filepath.Join(WorkbenchDir, app))
		if _, err := os.Stat(workbenchPath); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			log.Printf("Warning: failed to inspect workbench/%s: %s", app, err)
			continue
		}
		log.Printf("Restoring missing workbench/%s from workspace/%s...", app, app)
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if output, err := cloneCmd.CombinedOutput(); err != nil {
			log.Printf("Warning: failed to restore workbench/%s: %s, output: %s", app, err, string(output))
			continue
		}
		// The restored clone predates the managed block whenever the workspace
		// repo does, so ignore the generated files before writing .env.
		ensureWorkbenchGitignore(workbenchPath)
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to generate restored workbench .env for %s: %s", app, err)
		}
	}
}

// handleLaunchGet handles GET /api/launch/<app>
const launchProgressTotal = 8

func prepareLaunchResponseWriter(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, bool) {
	return prepareProgressResponseWriter(w, r, launchProgressTotal, "launch progress streaming is not supported")
}

func reportLaunchProgress(w http.ResponseWriter, stage int, message string) {
	reportProgress(w, stage, message)
}

func handleLaunchGet(w http.ResponseWriter, r *http.Request, app string) {
	var ok bool
	w, ok = prepareLaunchResponseWriter(w, r)
	if !ok {
		return
	}
	if _, streaming := w.(*progressSSEResponseWriter); !streaming {
		w.Header().Set("Content-Type", "application/json")
	}

	reportLaunchProgress(w, 1, "Preparing workspace...")

	// Validate app name format
	if !namePattern.MatchString(app) {
		json.NewEncoder(w).Encode(map[string]string{"error": "Invalid app name format"})
		return
	}

	// Check if workspace folder exists
	workspacePath := filepath.Join(WorkspaceDir, "workspace", app)
	if _, err := os.Stat(workspacePath); os.IsNotExist(err) {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("App folder not found: %s/workspace/%s", WorkspaceDir, app)})
		return
	}

	// A second tab can reach this point only after the first launch releases the
	// lifecycle lock. Reuse its healthy process group instead of redeploying the
	// same app and treating the legitimate :4096 listener as a port collision.
	if managedRuntimeHealthyForApp(app, truacpPort, opsdevelPort) {
		log.Printf("Runtime for %s is already healthy; reusing ports %d and %d", app, truacpPort, opsdevelPort)
		warning := viteExposure(opsdevelPort)
		// Reusing skips the login below, and another login may have replaced the
		// session since. Failing would lock the user out of a running editor;
		// Commit and Redeploy log in again before they deploy.
		if err := ensureDevelopmentLogin(app); err != nil {
			warning = strings.TrimSpace(warning + "\n\nThe app is open, but it cannot be deployed yet: " + err.Error())
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"left":         truacpPort,
			"right":        opsdevelPort,
			"skills_added": false,
			"warning":      warning,
		})
		return
	}

	// Terminate leftover processes
	releaseActivity, err := saveBeforeAppSwitch(app)
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	defer releaseActivity()
	terminateLeftoverProcesses()

	// Clone to workbench if not already present
	// Use absolute path so child processes (Vite) resolve watches correctly
	workbenchPath, err := canonicalWorkbenchPath(app)
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to resolve workbench path: %s", err)})
		return
	}
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		log.Printf("Cloning workspace/%s to workbench/%s...", app, app)
		if err := os.MkdirAll(WorkbenchDir, 0755); err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to create workbench dir: %s", err)})
			return
		}
		cloneCmd := exec.Command("git", "clone", workspacePath, workbenchPath)
		if output, err := cloneCmd.CombinedOutput(); err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to clone to workbench: %s", string(output))})
			return
		}

		// Generate .env and .env.production from config
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to generate workbench .env: %s", err)
		}

		ensureNodeDependencies(workbenchPath, app)

		log.Printf("Workbench for %s set up successfully", app)
	} else {
		log.Printf("Workbench for %s already exists, reusing", app)
		// On the reuse path, regenerate the .env files to keep them in sync with
		// the current config (spec/4-launch.md). A restored checkout may not yet
		// have node_modules, so install dependencies when package.json exists and
		// node_modules is absent.
		if err := generateAppEnvFiles(app); err != nil {
			log.Printf("Warning: failed to regenerate workbench .env: %s", err)
		}
		ensureNodeDependencies(workbenchPath, app)
	}

	// Ensure the required folders exist (packages/, web/) after checkout.
	ensureRequiredWorkbenchFolders(workbenchPath)

	// Before any generator runs: .mcp.json and friends must already be ignored
	// when they are written, otherwise they land as untracked files that a
	// later commit picks up and that revert's `git clean -fd` deletes.
	ensureWorkbenchGitignore(workbenchPath)

	// Refresh the shared pool before the gate below: a variable that a producing
	// app's .env.shared can satisfy must not block the launch. Service
	// credentials are regenerated on every ops ide login, so resolving here —
	// rather than only when the picker saves — is what stops a consumer being
	// handed a stale secret. Logs back in as this app afterwards. Non-fatal.
	refreshSharedPool(app)

	// Gate: every variable must end up with a value before the app starts, or it
	// would deploy and fail at runtime. Abort before ops ide login so nothing is
	// touched on the cluster, and hand the frontend the full resolution so it can
	// open the popup: an exact import shows its pool value, a wildcard shows the
	// matching pool names to choose from, and one that matches nothing gets a
	// free-text field. Development values only: production is a publish-time
	// concern. The pool refresh above must have run first, or a variable about to
	// be filled would look unresolved. See spec/19-import.md.
	if pending, err := pendingImports(app); err != nil {
		log.Printf("Warning: failed to resolve imports for %s: %s", app, err)
	} else if len(pending) > 0 {
		all, err := resolveImports(app)
		if err != nil {
			log.Printf("Warning: failed to resolve imports for %s: %s", app, err)
			all = pending
		}
		names := make([]string, 0, len(pending))
		for _, r := range pending {
			names = append(names, r.Name)
		}
		log.Printf("Launch of %s blocked, unresolved variables: %v", app, names)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":       "Missing required environment variables",
			"missing_env": names,
			"imports":     all,
		})
		return
	}

	// Skills remain project-local rather than being baked into Pi's global state,
	// so each generated app carries the capabilities appropriate to its repo.
	reportLaunchProgress(w, 1, "Setting up agent skills...")
	skillsAdded := ensureSkills(app)

	reportLaunchProgress(w, 2, "Checking application account...")
	// Ensure the OpenWhisk user exists and password is in sync
	log.Printf("Checking OpenWhisk user for %s...", app)
	cfg, err := loadTrustantConfig()
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to load config: %s", err)})
		return
	}
	// Configure owns Pi's global provider/model state. Edit intentionally avoids
	// repairing it here. Keep an API-side guard as well as the applist redirect
	// so a stale/direct browser tab cannot launch an unconfigured Pi runtime.
	if piDefaultModel(cfg) == "" {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":          "Pi model is not configured",
			"setup_required": true,
		})
		return
	}
	storedPassword := ""
	if cfg.Apps != nil && cfg.Apps[app] != nil {
		storedPassword = cfg.Apps[app].Password
	}

	kubegetCmd := opsCommand("util", "kubeget", "whiskuser/"+app, ".spec.password")
	kubegetOutput, kubegetErr := kubegetCmd.Output()
	if kubegetErr != nil {
		// User doesn't exist: recreate it using the password from the workbench
		// .env (OPS_PASSWORD), which was (re)generated above. Fall back to the
		// stored config password only if .env has none.
		recreatePassword := parseEnvFile(filepath.Join(workbenchPath, ".env"))["OPS_PASSWORD"]
		if recreatePassword == "" {
			recreatePassword = storedPassword
		}
		if recreatePassword == "" {
			json.NewEncoder(w).Encode(map[string]string{"error": "No password in .env or config for user " + app + ", cannot recreate"})
			return
		}
		log.Printf("User %s not found, creating with password from .env...", app)
		email := app + "@n7s.co"
		if output, err := addOpsUser(app, email, recreatePassword); err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to create user: %s", string(output))})
			return
		}
		log.Printf("User %s created successfully", app)
	} else {
		// User exists, check if password matches
		remotePassword := strings.TrimSpace(string(kubegetOutput))
		if remotePassword != storedPassword && remotePassword != "" {
			log.Printf("Password mismatch for %s, updating stored password", app)
			if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
				wsCfg.ensureApp(app).Password = remotePassword
				return nil
			}); err != nil {
				log.Printf("Warning: failed to update stored password: %s", err)
			} else if err := generateAppEnvFiles(app); err != nil {
				log.Printf("Warning: failed to regenerate .env after password update: %s", err)
			}
		}
	}

	reportLaunchProgress(w, 3, "Connecting to Trustant Serverless...")
	// Run ops ide login (always, even when reusing workbench)
	log.Printf("Running ops ide login for %s...", app)
	// ops ide login merges into the single global ~/.ops/config.json, so a
	// previous app's service blocks would survive and be indistinguishable from
	// this app's — a wrong service binding, not noise. See shared.go.
	removeOpsConfig()
	waiting := func(pending bool) {
		if pending {
			reportLaunchProgress(w, 3, "Waiting for Trustant Serverless to answer (up to 5 minutes)...")
			return
		}
		reportLaunchProgress(w, 3, "Waiting for the application account to be ready (up to 5 minutes)...")
	}
	if output, err := runOpsIDELogin(workbenchPath, app, waiting); err != nil {
		log.Printf("ops ide login for %s failed: %s, output: %s", app, err, string(output))
		message := fmt.Sprintf("ops ide login failed: %s", string(output))
		if opsUserNotReady(output, app) {
			message = fmt.Sprintf("The account for %s is still being created. Wait a few minutes, then open the app again.", app)
		} else if opsLoginPending(output) {
			message = "Trustant Serverless did not answer the login in time. Wait a few minutes, then open the app again."
		}
		json.NewEncoder(w).Encode(map[string]string{"error": message})
		return
	}
	log.Printf("ops ide login for %s completed successfully", app)

	// ops ide login (re)writes ~/.ops/config.json with the app user's service
	// bindings. The project MCP generation below reads that file, so log
	// which service blocks landed — a missing block here is exactly why an MCP
	// server would be skipped or misconfigured (spec/4-launch.md).
	logOpsServiceBlocks(app)
	if err := generateAppEnvFiles(app); err != nil {
		log.Printf("Warning: failed to regenerate .env after ops ide login: %s", err)
	}

	reportLaunchProgress(w, 4, "Cleaning previous build...")
	// Run ops ide clean
	log.Printf("Running ops ide clean for %s...", app)
	cleanCmd := opsIDECommand(workbenchPath, "clean")
	if output, err := cleanCmd.CombinedOutput(); err != nil {
		log.Printf("ops ide clean for %s failed: %s, output: %s", app, err, string(output))
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("ops ide clean failed: %s", string(output))})
		return
	}
	log.Printf("ops ide clean for %s completed successfully", app)

	reportLaunchProgress(w, 5, "Deploying application...")
	// Run ops ide deploy
	log.Printf("Running ops ide deploy for %s...", app)
	deployCmd := opsIDECommand(workbenchPath, "deploy")
	if output, err := deployCmd.CombinedOutput(); err != nil {
		log.Printf("ops ide deploy for %s failed: %s, output: %s", app, err, string(output))
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("ops ide deploy failed: %s", string(output))})
		return
	}
	log.Printf("ops ide deploy for %s completed successfully", app)

	// Detect ports
	leftPort := truacpPort
	rightPort := opsdevelPort

	// Check if ports are free. If a port is held — typically by an orphaned
	// truacp/devel from a prior launch whose pgid file is gone, so
	// terminateLeftoverProcesses couldn't clean it up — reclaim it by killing
	// the listener directly before giving up.
	if !isPortFree(leftPort) && !reclaimPort(leftPort) {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Port %d (truacp) is not available", leftPort)})
		return
	}
	if !isPortFree(rightPort) && !reclaimPort(rightPort) {
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Port %d (opsdevel) is not available", rightPort)})
		return
	}

	// Generate MCP entries and companion CLIs from one post-login snapshot.
	// WHY: service endpoints are an atomic platform contract; two reads can
	// drift when ops refreshes ~/.ops/config.json during launch.
	serviceConfig, err := loadOpsConfig()
	if err != nil {
		reportLaunchProgress(w, 6, "Preparing agent tools...")
		log.Printf("Failed to load post-login service configuration: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to load post-login service configuration: %s", err),
		})
		return
	}

	// Generate the project assets consumed by Pi: standard .mcp.json,
	// AGENTS.md, the OpenServerless contract, and local checkers.
	// Provider/model configuration is global under ~/.pi/agent.
	if err := generateProjectAssetsInDir(workbenchPath, buildMCPFromOpsConfig(serviceConfig)); err != nil {
		log.Printf("Failed to generate project assets: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to generate project assets: %s", err),
		})
		return
	}
	// Link CLAUDE.md -> AGENTS.md and .claude -> .agents so every agent shares
	// one configuration. Runs here because AGENTS.md must exist first, and
	// because creating .agents before ensureSkills would suppress skills setup.
	ensureAgentConfigLinks(workbenchPath)
	// Commit the launch-owned content that belongs in the repo: the lock file
	// npm install produced earlier and the freshly written AGENTS.md. Last,
	// because only now are both in their final state.
	commitLaunchProjectFiles(workbenchPath)
	// Configure the CLI tooling (rclone, psql, redis-cli) that accompanies the
	// MCP servers generated above from ~/.ops/config.json. WHY: these wrappers
	// are one launch contract with the MCP entries; continuing after a required
	// wrapper fails would expose tooling Pi cannot actually use.
	if err := setupServiceToolingFromConfig(serviceConfig); err != nil {
		log.Printf("Service tooling configuration failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("service tooling configuration failed: %s", err),
		})
		return
	}
	browserURL, err := browserVisibleDevelopmentURL(r)
	if err != nil {
		log.Printf("Trustant Pi development URL resolution failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to resolve browser-visible development URL: %s", err),
		})
		return
	}
	extensionPath, err := trustantPiExtensionPath()
	if err != nil {
		log.Printf("Trustant Pi extension validation failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to validate Trustant Pi extension: %s", err),
		})
		return
	}
	watcherLogPath, err := opsDevelLogPath(app)
	if err != nil {
		log.Printf("Trustant watcher log path resolution failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to resolve ops ide devel log: %s", err),
		})
		return
	}
	initialWatcherLog, err := openRotatingRuntimeLog(watcherLogPath)
	if err != nil {
		log.Printf("Trustant watcher log initialization failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to initialize ops ide devel log: %s", err),
		})
		return
	}
	// WHY: create and protect the host-owned log before Pi validates the
	// manifest, so managed mode never starts with a declared but absent source.
	fmt.Fprintf(initialWatcherLog, "\n[trustant] preparing ops ide devel for %s at %s\n", app, time.Now().Format(time.RFC3339))
	initialWatcherLog.Close()
	runtimeManifestPath, err := writeTrustantPiRuntimeManifest(app, workbenchPath, browserURL, watcherLogPath)
	if err != nil {
		log.Printf("Trustant Pi runtime manifest generation failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to generate Trustant Pi runtime manifest: %s", err),
		})
		return
	}
	notebookEnv, err := notebookRuntimeEnvironment(app)
	if err != nil {
		log.Printf("Trustant notebook configuration failed: %s", err)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("failed to prepare notebook configuration: %s", err),
		})
		return
	}

	reportLaunchProgress(w, 7, "Starting coding services...")
	// Start truacp. It serves its React UI on :4096 and owns the ACP session,
	// spawning pi-acp (and therefore Pi) in the selected workbench directory.
	// Trustant does not bootstrap or rewrite an agent session URL.
	log.Printf("Starting truacp for %s on port %d...", app, leftPort)
	truacpCmd := exec.Command("truacp", "--port", strconv.Itoa(leftPort), "--dir", workbenchPath)
	truacpCmd.Dir = workbenchPath
	truacpCmd.Stdout = os.Stdout
	truacpCmd.Stderr = os.Stderr
	truacpCmd.Env = appServiceRuntimeEnv(os.Environ())
	// Not parsed back from .env: that would trim blanks around a value.
	appEnv, _, err := appEnvValues(app)
	if err != nil {
		log.Printf("Reading the variables of %s failed: %s", app, err)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("failed to read the app variables: %s", err)})
		return
	}
	for key, value := range appEnv {
		// Service bindings are reconstructed from the post-login ops config by
		// appServiceRuntimeEnv; accepting duplicates from .env could select stale
		// credentials after an app switch.
		if isServiceRuntimeEnvKey(key) {
			continue
		}
		truacpCmd.Env = append(truacpCmd.Env, key+"="+value)
	}
	// TruACP also supports standalone use, where its local endpoint form and Pi
	// update notice are appropriate. Append these managed-runtime controls last
	// so neither the inherited environment nor an application .env can override
	// Trustant's ownership of configuration and dependency updates.
	managedEnv := []string{
		"TRUSTANT_MANAGED_RUNTIME=1",
		"TRUSTANT_RUNTIME_CONFIG=" + runtimeManifestPath,
		"TRUSTANT_PI_EXTENSION_PATH=" + extensionPath,
		// Lets the assistant's redeploy tool authenticate to this server
		// without a browser session (see internal_token.go).
		"TRUSTANT_INTERNAL_TOKEN=" + internalToken(),
		"PI_SKIP_VERSION_CHECK=1",
		// Claude Code is not shipped in the image; TruACP installs it on demand
		// once the user accepts Anthropic's terms. Put that install on the
		// persistent workspace volume so it survives a pod restart.
		"TRUACP_CLAUDE_PREFIX=" + stateDir("agents", "claude"),
	}
	managedEnv = append(managedEnv, notebookEnv...)
	// One-shot bootstrap (spec/4-launch.md): an app created with a notebook to
	// run on first launch (the Lovable conversion) asks TruACP to auto-run
	// template.md. Cleared below once the launch has succeeded.
	bootstrap := appBootstrapNotebook(app)
	if bootstrap != "" {
		managedEnv = append(managedEnv, "TRUSTANT_BOOTSTRAP_NOTEBOOK=1")
	}
	truacpCmd.Env = appendEnvironmentOverrides(truacpCmd.Env, managedEnv...)
	// Keep truacp, pi-acp, Pi and ops ide devel in one process group.
	truacpCmd.SysProcAttr = procGroupAttr()

	// Log exactly what we are about to run so failures are visible in the air console.
	if bin, lookErr := exec.LookPath("truacp"); lookErr != nil {
		log.Printf("truacp: WARNING `truacp` not found in PATH: %s", lookErr)
	} else {
		log.Printf("truacp: binary=%s", bin)
	}
	log.Printf("truacp: cmd=`%s`", strings.Join(truacpCmd.Args, " "))
	log.Printf(
		"truacp: dir=%s mcp=%s runtime=%s development=%s appEnvCount=%d",
		workbenchPath,
		filepath.Join(workbenchPath, ".mcp.json"),
		runtimeManifestPath,
		browserURL,
		len(appEnv),
	)

	if err := truacpCmd.Start(); err != nil {
		log.Printf("truacp: FAILED to start: %s", err)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to start truacp: %s", err)})
		return
	}

	log.Printf("truacp: started pid=%d in directory: %s", truacpCmd.Process.Pid, workbenchPath)

	// Get the process group ID
	pgid, err := getpgid(truacpCmd.Process.Pid)
	if err != nil {
		truacpCmd.Process.Kill()
		// Reaped here: nothing else waits for it, and it would stay a zombie.
		_ = truacpCmd.Wait()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to get process group: %s", err)})
		return
	}

	// Check truacp doesn't terminate within 0.5 seconds.
	truacpExited := make(chan error, 1)
	go func() {
		truacpExited <- truacpCmd.Wait()
	}()

	select {
	case err := <-truacpExited:
		// Process exited within 0.5 seconds - this is an error
		errMsg := "truacp exited unexpectedly"
		if err != nil {
			errMsg = fmt.Sprintf("truacp exited with error: %s", err)
		}
		log.Printf("truacp: %s (see truacp stdout/stderr above for the cause)", errMsg)
		json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
		return
	case <-time.After(500 * time.Millisecond):
		// Process is still running - continue
		log.Printf("truacp: pid=%d still alive after 500ms, serving on port %d", truacpCmd.Process.Pid, leftPort)
	}

	// Write pgid and current app name to files
	if err := writePgid(pgid); err != nil {
		killPgid(pgid)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to write pgid file: %s", err)})
		return
	}
	if err := writeCurrentApp(app); err != nil {
		log.Printf("Warning: failed to write current app file: %s", err)
	}
	// Every failure below kills the runtime, so the current marker must go with
	// it: left behind, it names an app that is not running, and the next launch
	// or stop would treat the stale state as live.
	launched := false
	defer func() {
		if !launched {
			removeCurrentFile()
		}
	}()

	// Start ops ide devel in the same process group
	log.Printf("Starting ops ide devel for %s on port %d...", app, rightPort)
	develLog, err := openRotatingRuntimeLog(watcherLogPath)
	if err != nil {
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to open ops ide devel log: %s", err)})
		return
	}
	fmt.Fprintf(develLog, "[trustant] starting managed watcher at %s\n", time.Now().Format(time.RFC3339))
	develCmd := opsDevelCommand(workbenchPath, false)
	develOutput := io.MultiWriter(os.Stdout, develLog)
	develCmd.Stdout = develOutput
	develCmd.Stderr = develOutput
	// Join the same process group as truacp.
	develCmd.SysProcAttr = procJoinGroupAttr(pgid)

	if err := develCmd.Start(); err != nil {
		fmt.Fprintf(develLog, "[trustant] watcher failed to start: %s\n", err)
		develLog.Close()
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Failed to start ops ide devel: %s", err)})
		return
	}

	// Check ops ide devel doesn't terminate within 0.5 seconds
	develExited := make(chan error, 1)
	go func() {
		waitErr := develCmd.Wait()
		fmt.Fprintf(develLog, "[trustant] watcher exited at %s: %v\n", time.Now().Format(time.RFC3339), waitErr)
		develLog.Close()
		develExited <- waitErr
	}()

	select {
	case err := <-develExited:
		// Process exited within 0.5 seconds - this is an error
		errMsg := "ops ide devel exited unexpectedly"
		if err != nil {
			errMsg = fmt.Sprintf("ops ide devel exited with error: %s", err)
		}
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
		return
	case <-time.After(500 * time.Millisecond):
		// Process is still running - continue
	}

	reportLaunchProgress(w, 8, "Waiting for services to become ready...")
	// Wait for both ports to be listening
	log.Printf("Waiting for ports %d and %d to be listening...", leftPort, rightPort)
	if err := waitForPort(leftPort, scaledTimeout(120*time.Second)); err != nil {
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("truacp failed to start listening: %s", err)})
		return
	}
	if err := waitForPort(rightPort, scaledTimeout(120*time.Second)); err != nil {
		killPgid(pgid)
		removePgidFile()
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("ops ide devel failed to start listening: %s", err)})
		return
	}

	// Not earlier: the browser runs the notebook only after a successful launch,
	// so a launch that fails after TruACP started must leave it for the retry.
	if bootstrap != "" {
		clearAppBootstrapNotebook(app)
	}

	log.Printf("Services for %s started - truacp on port %d, opsdevel on port %d", app, leftPort, rightPort)
	launched = true
	json.NewEncoder(w).Encode(map[string]interface{}{
		"left":         leftPort,
		"right":        rightPort,
		"skills_added": skillsAdded,
		"warning":      viteExposure(rightPort),
	})
}

// workbenchSwitchWait bounds how long an app switch waits for in-flight shells
// and turns to release workbenchActivityMu. A terminal closed in the browser
// still holds its read lock while the server tears the shell down (SIGTERM,
// up to terminalShutdownGrace, then the websocket close handshake), so an
// immediate switch would otherwise be refused for a few seconds.
var workbenchSwitchWait = terminalShutdownGrace + 7*time.Second

// lockWorkbenchActivity takes the write lock, polling until wait elapses.
// Waiting never blocks new readers, so a long assistant turn is still refused
// once the wait is over.
func lockWorkbenchActivity(wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if workbenchActivityMu.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// saveBeforeAppSwitch runs under the lifecycle lock. Reserve an idle workbench
// until launch finishes so a new assistant turn or shell cannot race teardown.
func saveBeforeAppSwitch(next string) (func(), error) {
	current, err := readCurrentApp()
	switch {
	case os.IsNotExist(err), err == nil && current == next:
		return func() {}, nil
	case err != nil:
		return nil, fmt.Errorf("read the active app: %w", err)
	case !namePattern.MatchString(current):
		return nil, errors.New("invalid active app name")
	case !lockWorkbenchActivity(workbenchSwitchWait):
		return nil, fmt.Errorf("finish the assistant turn and close any open Trustant terminals before switching from %s (a terminal closed just now can take a few seconds to stop: retry shortly)", current)
	}
	if err := saveWorkbenchBeforeSwitch(current); err != nil {
		workbenchActivityMu.Unlock()
		return nil, fmt.Errorf("could not save %s before switching apps: %w", current, err)
	}
	return workbenchActivityMu.Unlock, nil
}

// handleLaunchDelete handles DELETE /api/launch
func handleLaunchDelete(w http.ResponseWriter, r *http.Request) {
	// A tab left open after another tab switches apps may only stop its own app.
	if name := r.URL.Query().Get("name"); name != "" {
		if current, err := readCurrentApp(); err != nil || current != name {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	pgid, err := readPgid()
	if err != nil {
		// No pgid file - nothing running
		w.WriteHeader(http.StatusNoContent)
		return
	}

	log.Printf("Terminating process group %d...", pgid)
	if !killOwnedPgid(pgid) {
		// Stale state: free the runtime's ports rather than kill a group that
		// may now belong to another process.
		reclaimPort(truacpPort)
		reclaimPort(opsdevelPort)
	}

	removePgidFile()
	removeCurrentFile()
	log.Printf("Process group %d stopped and pgid file removed", pgid)

	w.WriteHeader(http.StatusNoContent)
}

// groupProcess is one running member of a process group.
type groupProcess struct {
	pid, ppid int
	args      string
}

// groupProcesses lists the running processes of group pgid. Zombies are left
// out: they run nothing and only wait to be reaped.
func groupProcesses(pgid int) ([]groupProcess, error) {
	output, err := exec.Command("ps", "-A", "-o", "pid=", "-o", "ppid=", "-o", "pgid=", "-o", "stat=", "-o", "args=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps failed: %w", err)
	}
	var processes []groupProcess
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[2] != strconv.Itoa(pgid) || strings.HasPrefix(fields[3], "Z") {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr != nil || ppidErr != nil || pid <= 0 {
			continue
		}
		processes = append(processes, groupProcess{pid: pid, ppid: ppid, args: strings.Join(fields[4:], " ")})
	}
	return processes, nil
}

// findDevelPids finds the processes of `ops ide devel` in the process group: the
// command, the bun watcher it runs, the preview server and everything they
// started, such as a deploy in progress. The group leader is TruACP, never one
// of them.
func findDevelPids(pgid int) ([]int, error) {
	processes, err := groupProcesses(pgid)
	if err != nil {
		return nil, err
	}
	devel := make(map[int]bool)
	for _, p := range processes {
		if p.pid != pgid && (strings.Contains(p.args, "ops ide devel") ||
			strings.Contains(p.args, "ide/deploy/index.js") ||
			strings.Contains(p.args, "vite") ||
			strings.Contains(p.args, "5173")) {
			devel[p.pid] = true
		}
	}
	for grown := true; grown; {
		grown = false
		for _, p := range processes {
			if p.pid != pgid && !devel[p.pid] && devel[p.ppid] {
				devel[p.pid] = true
				grown = true
			}
		}
	}
	var pids []int
	for _, p := range processes {
		if devel[p.pid] {
			pids = append(pids, p.pid)
		}
	}
	return pids, nil
}

// stopDevelWatcher stops the `ops ide devel` processes of the group and leaves
// TruACP running. It reports whether there were any, and fails when one of them
// outlives SIGKILL.
func stopDevelWatcher(pgid int) (bool, error) {
	stopped := false
	// A watcher can start a child between the listing and the signal, so look
	// again until nothing is left.
	for attempt := 0; attempt < 3; attempt++ {
		pids, err := findDevelPids(pgid)
		if err != nil {
			return stopped, err
		}
		if len(pids) == 0 {
			return stopped, nil
		}
		stopped = true
		signalDevelPids(pids, pgid, syscall.SIGTERM)
		if !waitDevelPids(pids, pgid, 5*time.Second) {
			signalDevelPids(pids, pgid, syscall.SIGKILL)
			if !waitDevelPids(pids, pgid, 2*time.Second) {
				return stopped, errors.New("ops ide devel did not stop")
			}
		}
	}
	if pids, err := findDevelPids(pgid); err != nil || len(pids) > 0 {
		return stopped, errors.New("ops ide devel keeps starting new processes")
	}
	return stopped, nil
}

func signalDevelPids(pids []int, pgid int, sig syscall.Signal) {
	for _, pid := range pids {
		if processInGroup(pid, pgid) {
			_ = killProcess(pid, sig)
		}
	}
}

// waitDevelPids reports whether every pid left the group within timeout.
func waitDevelPids(pids []int, pgid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		processes, err := groupProcesses(pgid)
		alive := err != nil
		for _, p := range processes {
			alive = alive || slices.Contains(pids, p.pid)
		}
		if !alive {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// restartDevelWatcher starts `ops ide devel` again in the process group of a
// running TruACP. Without fast it first deploys every action. It fails when the
// command cannot start or exits within half a second.
func restartDevelWatcher(app, workbenchPath string, pgid int, fast bool) error {
	watcherLogPath, err := opsDevelLogPath(app)
	if err != nil {
		return fmt.Errorf("failed to resolve ops ide devel log: %w", err)
	}
	develLog, err := openRotatingRuntimeLog(watcherLogPath)
	if err != nil {
		return fmt.Errorf("failed to open ops ide devel log: %w", err)
	}
	develCmd := opsDevelCommand(workbenchPath, fast)
	fmt.Fprintf(develLog, "[trustant] restarting managed watcher (%s) at %s\n", strings.Join(develCmd.Args, " "), time.Now().Format(time.RFC3339))
	develOutput := io.MultiWriter(os.Stdout, develLog)
	develCmd.Stdout = develOutput
	develCmd.Stderr = develOutput
	develCmd.SysProcAttr = procJoinGroupAttr(pgid)

	if err := develCmd.Start(); err != nil {
		fmt.Fprintf(develLog, "[trustant] watcher failed to restart: %s\n", err)
		develLog.Close()
		return fmt.Errorf("failed to start ops ide devel: %w", err)
	}

	develExited := make(chan error, 1)
	go func() {
		waitErr := develCmd.Wait()
		fmt.Fprintf(develLog, "[trustant] watcher exited at %s: %v\n", time.Now().Format(time.RFC3339), waitErr)
		develLog.Close()
		develExited <- waitErr
	}()

	select {
	case err := <-develExited:
		if err != nil {
			return fmt.Errorf("ops ide devel exited with error: %w", err)
		}
		return errors.New("ops ide devel exited unexpectedly")
	case <-time.After(500 * time.Millisecond):
		return nil
	}
}

// develChangeMargin covers edits the watcher had not finished deploying when it
// was stopped: building a Python or Node action can take this long.
const develChangeMargin = time.Minute

// pausedWatcher is the `ops ide devel` of the app open in Edit while another
// operation uses `ops`. resume must always be called, because the development
// login has to be restored even when nothing was running.
type pausedWatcher struct {
	operation, app, workbenchPath string
	pgid                          int
	running, stopped              bool
	since                         time.Time
	// neverDeploy restarts the watcher without a full deploy, whatever changed.
	neverDeploy bool
	// alwaysDeploy restarts the watcher with a full deploy, whatever changed.
	alwaysDeploy bool
	// waitReady makes resume wait until the preview answers.
	waitReady bool
}

// editWatcher describes the watcher of the app open in Edit, if one is running.
func editWatcher(operation string) (*pausedWatcher, error) {
	watcher := &pausedWatcher{operation: operation, since: time.Now()}
	current, currentErr := readCurrentApp()
	pgid, pgidErr := readPgid()
	if currentErr != nil || pgidErr != nil || !namePattern.MatchString(current) {
		return watcher, nil
	}
	workbenchPath, err := canonicalWorkbenchPath(current)
	if err != nil {
		return nil, err
	}
	pids, err := findDevelPids(pgid)
	if err != nil {
		return nil, err
	}
	watcher.app, watcher.workbenchPath, watcher.pgid, watcher.running = current, workbenchPath, pgid, len(pids) > 0
	return watcher, nil
}

// pauseDevelWatcher stops the watcher and preview of the app open in Edit. The
// watcher deploys every saved file with the one global `ops` session, so it must
// not run while that session belongs to production or to another app.
// Callers must hold the runtime lifecycle lock until resume returns.
func pauseDevelWatcher(operation string) (*pausedWatcher, error) {
	watcher, err := editWatcher(operation)
	if err != nil || !watcher.running {
		return watcher, err
	}
	if _, err := stopDevelWatcher(watcher.pgid); err != nil {
		return nil, fmt.Errorf("could not stop the preview of %s: %w. Open the app, run Utils > Redeploy and retry", watcher.app, err)
	}
	watcher.stopped = true
	watcher.since = watcher.since.Add(-develChangeMargin)
	log.Printf("%s: stopped the watcher of %s", operation, watcher.app)
	return watcher, nil
}

// pauseForDeploy prepares the watcher of the app open in Edit for `ops ide
// clean`, `deploy` or `undeploy` of app, which terminate whatever watcher runs.
// For the app in Edit itself the session does not change, so the preview stays
// up and is restarted only at the end.
// Callers must hold the runtime lifecycle lock until resume returns.
func pauseForDeploy(operation, app string) (*pausedWatcher, error) {
	if current, err := readCurrentApp(); err == nil && current == app {
		return editWatcher(operation)
	}
	return pauseDevelWatcher(operation)
}

// resume logs the app in Edit back in to development and starts its watcher
// again. It returns a message for the user when either fails. A nil watcher has
// nothing to resume.
func (p *pausedWatcher) resume() string {
	if p == nil {
		return ""
	}
	loginErr := restoreCurrentDevelopmentLogin()
	if !p.running {
		if loginErr != nil {
			return "The app open in Edit is not logged in to development: " + loginErr.Error()
		}
		return ""
	}
	// Never start a watcher on a session that is not the development one.
	err := loginErr
	if err == nil {
		err = p.restart()
	}
	if err != nil {
		log.Printf("%s: the watcher of %s was not restarted: %s", p.operation, p.app, err)
		return fmt.Sprintf("The preview of %s did not restart: %s. Open the app and run Utils > Redeploy.", p.app, err)
	}
	return ""
}

// resumeAfterFailedLogin is resume for an operation that could not log in as app.
// Nothing was stopped for the app in Edit itself, and its login just failed.
func (p *pausedWatcher) resumeAfterFailedLogin(app string) string {
	if p.app == app {
		return ""
	}
	return p.resume()
}

func (p *pausedWatcher) restart() error {
	if !managedRuntimeOwnsGroup(p.app, p.workbenchPath, p.pgid) {
		return errors.New("the assistant is no longer running")
	}
	if !p.stopped {
		if _, err := stopDevelWatcher(p.pgid); err != nil {
			return err
		}
	}
	if err := waitForPortFree(develPreviewPort, scaledTimeout(30*time.Second)); err != nil {
		return err
	}
	// --fast skips the initial deploy, which would lose what was saved while
	// nothing was watching.
	fast := !p.alwaysDeploy && (p.neverDeploy || !packagesChangedSince(p.workbenchPath, p.since))
	if err := restartDevelWatcher(p.app, p.workbenchPath, p.pgid, fast); err != nil {
		return err
	}
	if p.waitReady {
		if err := waitForPort(develPreviewPort, scaledTimeout(120*time.Second)); err != nil {
			return err
		}
	}
	log.Printf("%s: restarted the watcher of %s (fast=%t)", p.operation, p.app, fast)
	return nil
}

// redeployWithNewVariables restarts the watcher of app with a full deploy when
// app is open in Edit and its watcher runs. Call it after the variables of app
// were saved and its .env files rewritten.
//
// WHY: the watcher gets the variables of the app in its environment when it
// starts (opsIDECommand) and the tasks then skip .env, so a saved value reached
// the actions only at the next Redeploy, while Vite already showed it. The full
// deploy gives every deployed action the new value at once, not only the next
// file saved. Another app, or one whose watcher is not running, picks the values
// up at its next start.
//
// It returns a message for the user when the restart fails. Callers must not
// hold the runtime lifecycle lock.
func redeployWithNewVariables(app string) string {
	if current, err := readCurrentApp(); err != nil || current != app {
		return ""
	}
	operation := "variables " + app
	unlock := lockRuntimeLifecycle(operation)
	defer unlock()
	watcher, err := editWatcher(operation)
	if err != nil {
		log.Printf("%s: cannot inspect the watcher: %s", operation, err)
		return fmt.Sprintf("Saved, but the preview of %s was not redeployed: %s. Run Utils > Redeploy.", app, err)
	}
	// The app in Edit may have changed while the lock was awaited.
	if watcher.app != app || !watcher.running {
		return ""
	}
	watcher.alwaysDeploy = true
	if warning := watcher.resume(); warning != "" {
		return "Saved, but the actions still have the previous values. " + warning
	}
	return ""
}

// withWarning appends the outcome of resume to a message for the user.
func withWarning(message, warning string) string {
	if warning == "" {
		return message
	}
	return message + "\n\n" + warning
}

// packagesChangedSince reports whether an action source changed after since. It
// skips what the watcher skips, archives, temporary files and dependencies, and
// the lock files a deploy may rewrite. A tree that cannot be read counts as
// changed.
func packagesChangedSince(workbenchPath string, since time.Time) bool {
	changed := false
	err := filepath.WalkDir(filepath.Join(workbenchPath, "packages"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "virtualenv", "node_modules", "__pycache__":
				return filepath.SkipDir
			}
			return nil
		}
		switch entry.Name() {
		case "bun.lock", "bun.lockb", "package-lock.json":
			return nil
		}
		if strings.HasSuffix(path, ".zip") || watcherTempFile.MatchString(path) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(since) {
			changed = true
			return filepath.SkipAll
		}
		return nil
	})
	return changed || (err != nil && !os.IsNotExist(err))
}

var watcherTempFile = regexp.MustCompile(`\.tmp\d*$`)

// opsDevelCommand builds the managed `ops ide devel` watcher command.
func opsDevelCommand(workbenchPath string, fast bool) *exec.Cmd {
	if fast {
		return opsIDECommand(workbenchPath, "devel", "--fast")
	}
	return opsIDECommand(workbenchPath, "devel")
}

// waitForHTTP waits for an HTTP server to respond to HEAD requests
func waitForHTTP(port int, timeout time.Duration) error {
	client := &http.Client{Timeout: 1 * time.Second}
	url := fmt.Sprintf("http://%s:%d/", localLoopbackHost, port)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := client.Head(url)
		if err == nil {
			resp.Body.Close()
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("http://%s:%d not responding after %v", localLoopbackHost, port, timeout)
}

// waitForPortFree waits for a port to stop accepting connections
func waitForPortFree(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isPortListening(port) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("port %d still listening after %v", port, timeout)
}

// managedRuntimeOwnsGroup checks the app marker against the live TruACP leader.
// The group ID alone can be stale or refer to another workbench.
func managedRuntimeOwnsGroup(app, workbenchPath string, pgid int) bool {
	current, err := readCurrentApp()
	if err != nil || current != app || pgid <= 0 {
		return false
	}
	if group, err := getpgid(pgid); err != nil || group != pgid {
		return false
	}
	procDir := filepath.Join("/proc", strconv.Itoa(pgid))
	cwd, err := os.Readlink(filepath.Join(procDir, "cwd"))
	if err != nil || cwd != workbenchPath {
		return false
	}
	command, err := os.ReadFile(filepath.Join(procDir, "cmdline"))
	if err != nil {
		return false
	}
	args := bytes.SplitN(command, []byte{0}, 3)
	// The installed TruACP launcher execs Node with truacp.cjs as its script.
	return len(args) >= 2 && filepath.Base(string(args[1])) == "truacp.cjs"
}

func processInGroup(pid, pgid int) bool {
	group, err := getpgid(pid)
	return err == nil && group == pgid
}

// handleRedeploy handles GET /api/redeploy?name=<app> - restarts ops ide devel, streaming progress via SSE
func handleRedeploy(w http.ResponseWriter, r *http.Request) {
	serveRedeploy(w, r, opsdevelPort)
}

// redeployKeepaliveInterval is how often an idle redeploy stream sends a comment.
var redeployKeepaliveInterval = 15 * time.Second

// sseWriter serializes event and keepalive writes, which come from different goroutines.
type sseWriter struct {
	mu      sync.Mutex
	w       io.Writer
	flusher http.Flusher
}

func (s *sseWriter) send(event, data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.w, "event: %s\n", event)
	for _, line := range strings.Split(data, "\n") {
		fmt.Fprintf(s.w, "data: %s\n", line)
	}
	fmt.Fprintf(s.w, "\n")
	s.flusher.Flush()
}

// keepalive writes an SSE comment every interval until the returned stop function is called.
// Comments carry no event, so the UI and the redeploy tool parsers ignore them.
func (s *sseWriter) keepalive(interval time.Duration) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				s.mu.Lock()
				fmt.Fprint(s.w, ": keepalive\n\n")
				s.flusher.Flush()
				s.mu.Unlock()
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

func serveRedeploy(w http.ResponseWriter, r *http.Request, previewPort int) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := r.URL.Query().Get("name")
	if name == "" || !namePattern.MatchString(name) {
		http.Error(w, "Invalid app name", http.StatusBadRequest)
		return
	}

	unlock := lockRuntimeLifecycle("redeploy " + name)
	defer unlock()

	req := struct{ Name string }{Name: name}

	workbenchPath, err := canonicalWorkbenchPath(req.Name)
	if err != nil {
		http.Error(w, "Failed to resolve workbench path", http.StatusInternalServerError)
		return
	}
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		http.Error(w, "Workbench not found", http.StatusNotFound)
		return
	}

	pgid, err := readPgid()
	if err != nil {
		http.Error(w, "No running session found", http.StatusBadRequest)
		return
	}

	// Stream progress as text/event-stream
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	stream := &sseWriter{w: w, flusher: flusher}
	send := stream.send
	// The deploy step runs for minutes without output; a periodic comment keeps the
	// stream and any proxy in front of it from timing out an idle connection.
	defer stream.keepalive(redeployKeepaliveInterval)()

	if !managedRuntimeOwnsGroup(name, workbenchPath, pgid) {
		send("error", "This application does not own the running session. Launch it before redeploying.")
		return
	}

	// Step 1: Terminate ops ide devel
	send("status", "Terminating ops ide devel...")
	log.Printf("Redeploy: stopping ops ide devel in process group %d...", pgid)
	if _, err := stopDevelWatcher(pgid); err != nil {
		send("error", err.Error())
		return
	}

	// Step 2: Wait for port free
	send("status", fmt.Sprintf("Waiting for port %d to be free...", previewPort))
	if err := waitForPortFree(previewPort, scaledTimeout(30*time.Second)); err != nil {
		send("error", fmt.Sprintf("Port %d did not free up: %s", previewPort, err))
		return
	}

	// Step 3: Deploy actions
	send("status", "Deploying actions (ops ide deploy)...")
	if err := ensureDevelopmentLogin(name); err != nil {
		send("error", err.Error())
		return
	}
	log.Printf("Redeploy: running ops ide deploy for %s...", req.Name)
	deployCmd := opsIDECommand(workbenchPath, "deploy")
	if deployOutput, err := deployCmd.CombinedOutput(); err != nil {
		send("error", fmt.Sprintf("ops ide deploy failed: %s\n%s", err, string(deployOutput)))
		return
	}
	log.Printf("Redeploy: ops ide deploy completed for %s", req.Name)

	// Step 4: Get action list
	send("status", "Getting action list...")
	actionCmd := opsCommand("action", "list")
	actionCmd.Dir = workbenchPath
	actionOutput, err := actionCmd.CombinedOutput()
	actionList := string(actionOutput)
	if err != nil {
		actionList = fmt.Sprintf("(ops action list failed: %s)\n%s", err, actionList)
	}
	log.Printf("Redeploy: action list:\n%s", actionList)

	// Step 5: Start ops ide devel --fast
	send("status", "Starting dev server (ops ide devel --fast)...")
	if err := restartDevelWatcher(req.Name, workbenchPath, pgid, true); err != nil {
		send("error", err.Error())
		return
	}

	// Step 6: Wait for dev server to respond
	send("status", "Waiting for dev server to be ready...")
	log.Printf("Redeploy: waiting for HTTP response on port %d...", previewPort)
	if err := waitForHTTP(previewPort, scaledTimeout(120*time.Second)); err != nil {
		send("error", fmt.Sprintf("Dev server not responding: %s", err))
		return
	}
	log.Printf("Redeploy: dev server on port %d is responding", previewPort)

	// Done - send action list as the data
	send("done", actionList)
	log.Printf("Redeploy: completed successfully for %s", req.Name)
}

// runOpsIdeInWorkbench runs a single `ops ide <subcommand>` in the workbench
// checkout of app and writes the JSON result. The workbench must already exist —
// both Undeploy and Clean operate on a launched app and never provision one.
func runOpsIdeInWorkbench(w http.ResponseWriter, r *http.Request, subcommand, doneMessage string) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if req.Name == "" || !namePattern.MatchString(req.Name) {
		http.Error(w, "Invalid name", http.StatusBadRequest)
		return
	}

	workbenchPath, err := canonicalWorkbenchPath(req.Name)
	if err != nil {
		writeGitJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	info, statErr := os.Stat(workbenchPath)
	if os.IsNotExist(statErr) || (statErr == nil && !info.IsDir()) {
		writeGitJSON(w, http.StatusBadRequest, map[string]string{
			"error": "workbench not found - launch the app first",
		})
		return
	}
	if statErr != nil {
		writeGitJSON(w, http.StatusInternalServerError, map[string]string{"error": statErr.Error()})
		return
	}

	unlock := lockRuntimeLifecycle(subcommand + " " + req.Name)
	defer unlock()

	var watcher *pausedWatcher
	if subcommand == "clean" {
		// `ops ide clean` terminates the process that deploys the actions but not
		// the Vite it started: stop both, whatever app is in Edit.
		watcher, err = pauseDevelWatcher(subcommand)
	} else {
		watcher, err = pauseForDeploy(subcommand, req.Name)
	}
	if err != nil {
		writeGitJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if watcher.app == req.Name {
		if subcommand == "clean" {
			// The preview stays down until the user runs Redeploy.
			watcher = nil
		} else {
			// A full deploy would put back what Undeploy removes.
			watcher.neverDeploy = true
		}
	}

	// Every card offers Undeploy, whatever app or cluster was logged in last.
	// `ops ide clean` only touches local files and needs no session.
	if subcommand != "clean" {
		if err := ensureDevelopmentLogin(req.Name); err != nil {
			writeGitJSON(w, http.StatusInternalServerError, map[string]string{"error": withWarning(err.Error(), watcher.resumeAfterFailedLogin(req.Name))})
			return
		}
	}

	log.Printf("Running ops ide %s for %s...", subcommand, req.Name)
	cmd := opsIDECommand(workbenchPath, subcommand)
	out, runErr := cmd.CombinedOutput()
	output := strings.TrimSpace(string(out))
	warning := watcher.resume()
	if runErr != nil {
		log.Printf("ops ide %s for %s failed: %s, output: %s", subcommand, req.Name, runErr, output)
		writeGitJSON(w, http.StatusInternalServerError, map[string]string{
			"error":  withWarning(fmt.Sprintf("ops ide %s failed: %s", subcommand, runErr), warning),
			"output": output,
		})
		return
	}
	log.Printf("ops ide %s for %s completed successfully", subcommand, req.Name)
	writeGitJSON(w, http.StatusOK, map[string]string{
		"message": withWarning(doneMessage, warning),
		"output":  output,
	})
}

// handleUndeploy handles POST /api/undeploy - removes the app's deployed actions
// and packages from OpenServerless via `ops ide undeploy`.
func handleUndeploy(w http.ResponseWriter, r *http.Request) {
	runOpsIdeInWorkbench(w, r, "undeploy", "undeploy completed")
}

// handleClean handles POST /api/clean - removes local build artifacts from the
// workbench via `ops ide clean`. It does not redeploy; the preview stays down
// until the user runs Utils > Redeploy.
func handleClean(w http.ResponseWriter, r *http.Request) {
	runOpsIdeInWorkbench(w, r, "clean", "clean completed")
}

// handleLaunch routes launch API requests
func handleLaunch(w http.ResponseWriter, r *http.Request) {
	// Extract app name from URL path /api/launch/<app>
	app := strings.TrimPrefix(r.URL.Path, "/api/launch/")
	app = strings.TrimPrefix(app, "/api/launch")

	switch r.Method {
	case http.MethodGet:
		if app == "" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"error": "App name is required"})
			return
		}
		unlock := lockRuntimeLifecycle("launch " + app)
		defer unlock()
		handleLaunchGet(w, r, app)
	case http.MethodDelete:
		unlock := lockRuntimeLifecycle("stop")
		defer unlock()
		handleLaunchDelete(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleActiveApp handles GET /api/active-app and reports which app the
// workbench currently runs. An Edit tab left open on app A polls it: the
// assistant and preview ports (4096/5173) are shared, so once another tab
// launches B the stale tab would otherwise drive B under A's labels.
func handleActiveApp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	current, err := readCurrentApp()
	if err != nil && !os.IsNotExist(err) {
		http.Error(w, "Could not read the active app", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]string{"current": current})
}

// appBootstrapNotebook returns apps.<app>.bootstrap from the workspace config.
func appBootstrapNotebook(app string) string {
	cfg, err := loadWorkspaceConfig()
	if err != nil || cfg.Apps == nil || cfg.Apps[app] == nil {
		return ""
	}
	return cfg.Apps[app].Bootstrap
}

// clearAppBootstrapNotebook makes the bootstrap one-shot: a relaunch must not
// re-run the conversion notebook.
func clearAppBootstrapNotebook(app string) {
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		if cfg.Apps == nil || cfg.Apps[app] == nil {
			return nil
		}
		cfg.Apps[app].Bootstrap = ""
		return nil
	}); err != nil {
		log.Printf("Warning: failed to clear bootstrap for %s: %s", app, err)
	}
}
