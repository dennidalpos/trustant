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
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/opsconfig"
)

// buildMCPFromOpsConfig maps a parsed opsconfig.Config to the app's MCP servers, per
// spec/4-launch.md. Each server is added only when its backing config block is
// present; returns nil when nothing is configured.
func buildMCPFromOpsConfig(cfg *opsconfig.Config) map[string]interface{} {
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
				"--username", opsconfig.RedisUsername(cfg),
				"--password", cfg.Redis.Password,
			},
			"environment": map[string]string{
				"REDIS_USERNAME":        opsconfig.RedisUsername(cfg),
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
// and AUTH.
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

// errNoOpsSession is a login that ended well and left no session.
var errNoOpsSession = errors.New("login finished without creating a session")

// openOpsSession runs login, which must run `ops ide login` in any mode, and
// verifies that it left a session: the command exits 0 even when its inner login
// fails. What an earlier login left is removed first, so the session of another
// app cannot pass for this one and no stale service block survives in the
// global ~/.ops/config.json, which the command merges into.
func openOpsSession(login func() error) error {
	path := wskPropsPath()
	if path != "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("Warning: failed to remove %s before ops ide login: %s", path, err)
		}
	}
	removeOpsConfig()
	if err := login(); err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	if data, err := os.ReadFile(path); err != nil || !wskPropsHasSession(data) {
		// Only in the log: the path on the server says nothing to the user.
		log.Printf("ops ide login left no session: %s has no APIHOST/AUTH", path)
		return errNoOpsSession
	}
	return nil
}

// loginUserWait bounds how long a login waits for the operator to finish
// creating a user; loginUserRetry is the pause between attempts. Variables so
// tests can shorten them.
var (
	loginUserWait  = 5 * time.Minute
	loginUserRetry = 10 * time.Second
)

// errOpsUserNotReady is a login of a user that opsUserNotReady reports.
var errOpsUserNotReady = errors.New("not ready")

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
// session (openOpsSession). While the user is not ready yet, or the login action
// has not answered in time (opsLoginPending), the login is repeated for up to
// loginUserWait, calling onWait with pending set for the second case before each
// pause; a nil onWait means the caller cannot show the wait, so it fails at
// once. A login that otherwise succeeded only in appearance is retried once; if
// it still left no session the error says so, instead of the deploy failing
// later with "please run ops ide login first". The returned output is for the user
// and the log: the password of dir/.env is masked in it.
func runOpsIDELogin(dir, user string, onWait func(pending bool)) ([]byte, error) {
	deadline := time.Now().Add(loginUserWait)
	password := parseEnvFile(filepath.Join(dir, ".env"))["OPS_PASSWORD"]
	for attempt := 1; ; {
		var output []byte
		err := openOpsSession(func() (err error) {
			output, err = opsIDECommand(dir, "login").CombinedOutput()
			return err
		})
		notReady, pending := opsUserNotReady(output, user), opsLoginPending(output)
		output = []byte(maskSecret(string(output), password))
		if err == nil {
			return output, nil
		}
		if notReady || pending {
			what := fmt.Errorf("user %s is %w", user, errOpsUserNotReady)
			if pending {
				what = errors.New("the login action did not answer in time")
			}
			if onWait == nil {
				return output, what
			}
			if !time.Now().Before(deadline) {
				return output, fmt.Errorf("%w, still after %s", what, loginUserWait)
			}
			log.Printf("ops ide login for %s: %s, retrying in %s", user, what, loginUserRetry)
			onWait(pending)
			time.Sleep(loginUserRetry)
			continue
		}
		if !errors.Is(err, errNoOpsSession) {
			return output, err
		}
		log.Printf("ops ide login for %s, attempt %d: %s, output: %s", user, attempt, err, string(output))
		if attempt == 2 {
			return output, err
		}
		attempt++
	}
}

// logOpsServiceBlocks reports which service blocks are present in
// ~/.ops/config.json after `ops ide login`. The MCP servers and CLI wrappers are
// generated only for present blocks (see buildMCPFromOpsConfig), so a missing
// block here is the root cause of a skipped/empty MCP server. Purely diagnostic.
func logOpsServiceBlocks(app string) {
	cfg, err := opsconfig.Load()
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
	} {
		if s.present {
			log.Printf("  - service %q configured for %s; MCP server will be generated", s.name, app)
		} else {
			log.Printf("  - service %q absent from ~/.ops/config.json for %s; MCP server will be skipped", s.name, app)
		}
	}
}

// appServiceRuntimeEnv is the environment of the assistant, the watcher and
// the ops commands of an app. They run model-driven code: the login secrets of
// this server must not be in their environment. Trustant never uses MongoDB
// (ported from upstream trustant/trustant#230), so no MONGODB_URI is added any
// more; the service credentials reach the agent only through the generated MCP
// servers.
func appServiceRuntimeEnv(base []string) []string {
	return envsafe.WithoutAuthEnvironment(base)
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
