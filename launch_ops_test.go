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
	"reflect"
	"testing"

	"github.com/trustant/trustant/internal/opsconfig"
)

func TestBuildLaunchMCPFromOpsConfig(t *testing.T) {
	var cfg opsconfig.Config
	cfg.S3.Host = "seaweedfs"
	cfg.S3.Port = 9000
	cfg.S3.Bucket.Data = "app-data"
	cfg.S3.Bucket.Static = "app-web"
	cfg.S3.Access.Key = "key"
	cfg.S3.Secret.Key = "secret"
	cfg.Postgres.Database = "appdb"
	cfg.Postgres.URL = "postgresql://app:pw@pg:5432/appdb"
	cfg.Redis.URL = "redis://app:pw@redis:6379"
	cfg.Redis.Port = 6379
	cfg.Redis.Password = "pw"
	cfg.Redis.Service = "redis"
	cfg.Redis.Prefix = "app:"
	cfg.Milvus.Host = "milvus"
	cfg.Milvus.Port = 19530
	cfg.Milvus.Token = "app:tok"
	cfg.Milvus.DB.Name = "appdb"

	mcp := buildMCPFromOpsConfig(&cfg)

	s3 := mcp["s3"].(map[string]interface{})
	if cmd := s3["command"].([]string); len(cmd) != 1 || cmd[0] != "mcp-s3" {
		t.Fatalf("unexpected S3 command: %#v", s3["command"])
	}
	s3Env := s3["environment"].(map[string]string)
	if s3Env["S3_ENDPOINT"] != "http://seaweedfs:9000" {
		t.Fatalf("unexpected S3_ENDPOINT: %#v", s3Env)
	}
	if s3Env["S3_USE_PATH_STYLE"] != "true" {
		t.Fatalf("unexpected S3_USE_PATH_STYLE: %#v", s3Env)
	}
	if s3Env["S3_CONNECTION_NAME"] != "default" {
		t.Fatalf("S3 MCP must expose one stable default connection: %#v", s3Env)
	}

	postgres := mcp["postgres"].(map[string]interface{})
	if cmd := postgres["command"].([]string); len(cmd) != 2 || cmd[0] != "postgres-mcp" || cmd[1] != "--access-mode=unrestricted" {
		t.Fatalf("unexpected postgres command: %#v", postgres["command"])
	}
	postgresEnv := postgres["environment"].(map[string]string)
	if postgresEnv["DATABASE_URI"] != "postgresql://app:pw@pg:5432/appdb" {
		t.Fatalf("unexpected postgres DATABASE_URI: %#v", postgresEnv)
	}

	redis := mcp["redis"].(map[string]interface{})
	// Per spec/4-launch.md the Redis MCP runs behind the Trustant namespace
	// wrapper and receives the same prefix as the generated redis-cli.
	wantRedisCmd := []string{
		"trustant-redis-mcp",
		"--host", "redis",
		"--port", "6379",
		"--username", "app",
		"--password", "pw",
	}
	if cmd := redis["command"].([]string); !reflect.DeepEqual(cmd, wantRedisCmd) {
		t.Fatalf("unexpected redis command: %#v", redis["command"])
	}
	redisEnv := redis["environment"].(map[string]string)
	wantRedisEnv := map[string]string{
		"REDIS_USERNAME":        "app",
		"REDIS_HOST":            "redis",
		"REDIS_PORT":            "6379",
		"REDIS_PWD":             "pw",
		"TRUSTANT_REDIS_PREFIX": "app:",
	}
	if !reflect.DeepEqual(redisEnv, wantRedisEnv) {
		t.Fatalf("unexpected redis environment: %#v", redisEnv)
	}

	if _, ok := mcp["mongodb"]; ok {
		t.Fatalf("MongoDB MCP must never be generated (upstream trustant/trustant#230): %#v", mcp["mongodb"])
	}

	for _, name := range []string{"redis", "milvus"} {
		server := mcp[name].(map[string]interface{})
		if server["enabled"] != true {
			t.Fatalf("%s MCP should be enabled: %#v", name, server)
		}
	}

	// No service blocks -> no mcp section.
	if got := buildMCPFromOpsConfig(&opsconfig.Config{}); got != nil {
		t.Fatalf("empty ops config should yield nil mcp, got %#v", got)
	}
}

// Trustant never uses MongoDB (upstream trustant/trustant#230), even when
// ~/.ops/config.json carries a MongoDB block from the platform.
func TestBuildLaunchMCPNeverGeneratesMongoDB(t *testing.T) {
	var cfg opsconfig.Config
	raw := `{"mongodb":{"uri":"mongodb://app:pw@mongodb:27017/appdb","host":"mongodb","port":27017,"database":"appdb"},"MONGODB_URI":"mongodb://x/y"}`
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal ops config: %s", err)
	}
	if got := buildMCPFromOpsConfig(&cfg); got != nil {
		t.Fatalf("a MongoDB-only ops config must not yield any MCP server, got %#v", got)
	}
}
