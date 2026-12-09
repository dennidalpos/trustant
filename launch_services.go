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
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"
)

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
