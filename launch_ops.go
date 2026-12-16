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
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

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
		// WHY MDB_MCP_CONNECTION_STRINGS: mongodb-mcp-server 3.x deprecates
		// MDB_MCP_CONNECTION_STRING in favour of the "preconfigured" entry of
		// this JSON object, which keeps the same connectionId for the tools.
		// json.Marshal of a string map cannot fail.
		connectionStrings, _ := json.Marshal(map[string]string{"preconfigured": uri})
		mcp["mongodb"] = map[string]interface{}{
			"type":    "local",
			"command": []string{"mongodb-mcp-server"},
			"environment": map[string]string{
				"MDB_MCP_CONNECTION_STRINGS": string(connectionStrings),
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
