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

// Package opsconfig reads the service blocks of ~/.ops/config.json.
package opsconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Config mirrors the service blocks of ~/.ops/config.json that drive MCP
// server generation and CLI tooling at launch time (see spec/4-launch.md).
type Config struct {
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
}

// Path returns the path to ~/.ops/config.json.
func Path() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ops", "config.json")
}

// Load reads and parses ~/.ops/config.json. A missing file is not an
// error — it returns a zero-value config so the caller emits no MCP servers.
func Load() (*Config, error) {
	path := Path()
	if path == "" {
		return &Config{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{}, nil
		}
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

// RedisUsername derives the Redis user from the config prefix: the prefix with
// its trailing char (the ":") removed, e.g. "trureact:" -> "trureact". This is
// the "current user" used both for the redis MCP server's REDIS_USERNAME and as
// the redis-cli --user argument (see spec/4-launch.md).
func RedisUsername(cfg *Config) string {
	user := cfg.Redis.Prefix
	if user != "" {
		user = user[:len(user)-1]
	}
	return user
}
