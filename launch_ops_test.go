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
)

// preconfiguredMongoDBURI decodes the "preconfigured" entry of the
// MDB_MCP_CONNECTION_STRINGS JSON object that launch passes to
// mongodb-mcp-server.
func preconfiguredMongoDBURI(t *testing.T, env map[string]string) string {
	t.Helper()
	raw, ok := env["MDB_MCP_CONNECTION_STRINGS"]
	if !ok {
		t.Fatalf("mongodb MCP environment lacks MDB_MCP_CONNECTION_STRINGS: %#v", env)
	}
	var strs map[string]string
	if err := json.Unmarshal([]byte(raw), &strs); err != nil {
		t.Fatalf("MDB_MCP_CONNECTION_STRINGS is not a JSON object of strings: %s", err)
	}
	if len(strs) != 1 {
		t.Fatalf("MDB_MCP_CONNECTION_STRINGS should hold only the preconfigured entry: %#v", strs)
	}
	return strs["preconfigured"]
}

func TestBuildLaunchMCPFromOpsConfig(t *testing.T) {
	var cfg opsConfig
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
	cfg.MongoDB.URI = "mongodb://app:pw@mongodb:27017/appdb"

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

	mongodb := mcp["mongodb"].(map[string]interface{})
	if cmd := mongodb["command"].([]string); len(cmd) != 1 || cmd[0] != "mongodb-mcp-server" {
		t.Fatalf("unexpected mongodb command: %#v", mongodb["command"])
	}
	mongodbEnv := mongodb["environment"].(map[string]string)
	if got := preconfiguredMongoDBURI(t, mongodbEnv); got != "mongodb://app:pw@mongodb:27017/appdb" {
		t.Fatalf("unexpected mongodb connection string: %#v", mongodbEnv)
	}
	if _, deprecated := mongodbEnv["MDB_MCP_CONNECTION_STRING"]; deprecated {
		t.Fatalf("mongodb MCP must not use the deprecated MDB_MCP_CONNECTION_STRING: %#v", mongodbEnv)
	}

	for _, name := range []string{"redis", "milvus", "mongodb"} {
		server := mcp[name].(map[string]interface{})
		if server["enabled"] != true {
			t.Fatalf("%s MCP should be enabled: %#v", name, server)
		}
	}

	// No service blocks -> no mcp section.
	if got := buildMCPFromOpsConfig(&opsConfig{}); got != nil {
		t.Fatalf("empty ops config should yield nil mcp, got %#v", got)
	}
}

func TestBuildLaunchMCPMongoDBFromOfficialConfigOnly(t *testing.T) {
	var cfg opsConfig
	cfg.MongoDB.Host = "mongodb"
	cfg.MongoDB.Port = 27017
	cfg.MongoDB.Database = "appdb"
	cfg.MongoDB.Username = "app"
	cfg.MongoDB.Password = "pw"
	cfg.MongoDB.AuthSource = "admin"

	mcp := buildMCPFromOpsConfig(&cfg)
	mongodb := mcp["mongodb"].(map[string]interface{})
	env := mongodb["environment"].(map[string]string)
	if got := preconfiguredMongoDBURI(t, env); got != "mongodb://app:pw@mongodb:27017/appdb?authSource=admin" {
		t.Fatalf("unexpected derived mongodb connection string: %s", got)
	}

	var noOfficialCapability opsConfig
	noOfficialCapability.MongoDB.Host = "mongodb"
	if got := buildMCPFromOpsConfig(&noOfficialCapability); got != nil {
		t.Fatalf("incomplete mongodb block should not enable MCP, got %#v", got)
	}
}
