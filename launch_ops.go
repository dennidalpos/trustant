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
	"fmt"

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
