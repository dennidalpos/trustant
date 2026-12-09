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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeActionDeployArtifact(t *testing.T, actionDir string) string {
	t.Helper()
	archive := actionDir + ".zip"
	if err := os.WriteFile(archive, []byte("ops ide deploy artifact\n"), 0644); err != nil {
		t.Fatalf("write deploy artifact: %s", err)
	}
	deployedAt := time.Now().Add(time.Second)
	if err := os.Chtimes(archive, deployedAt, deployedAt); err != nil {
		t.Fatalf("set deploy artifact time: %s", err)
	}
	return archive
}

func TestOpenServerlessCheckerPassesValidActionShape(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "hello")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from hello import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "hello.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should pass, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "OpenServerless action contract check passed") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsManagedRuntimeParameters(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack-status")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
#--param OPS_APIHOST "$OPS_APIHOST"
import stack_status
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "stack_status.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject Trustant-managed action parameters, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Trustant-managed runtime variables must not be bound into actions") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func runCheckerWithEnv(t *testing.T, envFile, wrapper string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(envFile), 0644); err != nil {
		t.Fatalf("write env: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "turn")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "turn.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	out, err := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("checker should pass with warnings only, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	return string(out)
}

func TestOpenServerlessCheckerWarnsOnEnvNamesNoActionBinds(t *testing.T) {
	out := runCheckerWithEnv(t, "QWEN_API_KEY=secret-value\nOPS_USER=x\nPOSTGRES_URL=y\n", "#--kind python:default\nimport turn\n")
	if !strings.Contains(out, "WARN  .env: QWEN_API_KEY") {
		t.Fatalf("expected a warning for the unbound variable, output=%s", out)
	}
	if strings.Contains(out, "secret-value") {
		t.Fatalf("checker must never print Env values, output=%s", out)
	}
	for _, managed := range []string{"OPS_USER", "POSTGRES_URL"} {
		if strings.Contains(out, ".env: "+managed) {
			t.Fatalf("%s is Trustant-managed or service-bound and must not warn, output=%s", managed, out)
		}
	}
}

func TestOpenServerlessCheckerAcceptsBoundEnvNames(t *testing.T) {
	out := runCheckerWithEnv(t, "QWEN_API_KEY=secret-value\n", "#--kind python:default\n#--param QWEN_API_KEY \"$QWEN_API_KEY\"\nimport turn\n")
	if strings.Contains(out, ".env:") {
		t.Fatalf("a bound variable must not warn, output=%s", out)
	}
}

func TestOpenServerlessCheckerIgnoresVendoredPythonDependencies(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "cache")
	if err := os.MkdirAll(filepath.Join(actionDir, "virtualenv", "lib", "python3.12", "site-packages", "redis"), 0755); err != nil {
		t.Fatalf("mkdir action dependencies: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from cache import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := "def main(args, ctx=None):\n    return {'ok': True}\n"
	if err := os.WriteFile(filepath.Join(actionDir, "cache.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	vendored := "def get(key):\n    return REDIS.get(key)\n"
	if err := os.WriteFile(filepath.Join(actionDir, "virtualenv", "lib", "python3.12", "site-packages", "redis", "client.py"), []byte(vendored), 0644); err != nil {
		t.Fatalf("write vendored module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should ignore vendored dependencies, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "OpenServerless action contract check passed") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsMongoMilvusSubstitution(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from stack import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `from pymilvus import MilvusClient

def main(args, ctx=None):
    return {"component": "MongoDB", "client": MilvusClient}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject MongoDB implemented with Milvus, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Do not use Milvus/vector tooling as a MongoDB substitute") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerAllowsIndependentMongoDBAndMilvusChecks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "monitor")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `from monitor import main

def init_mongodb(args, ctx):
    ctx.MONGODB_CLIENT = object()

def init_milvus(args, ctx):
    ctx.MILVUS = object()
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def check_mongodb(ctx):
    return ctx.MONGODB_CLIENT.admin.command("ping")

def check_milvus(ctx):
    return ctx.MILVUS.list_collections()

def main(args, ctx=None):
    return {"mongodb": check_mongodb(ctx), "milvus": check_milvus(ctx)}
`
	if err := os.WriteFile(filepath.Join(actionDir, "monitor.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should allow independent MongoDB and Milvus checks, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "OpenServerless action contract check passed") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsMongoMCPRuntimeEnv(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from stack import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `import os

def main(args, ctx=None):
    uri = os.getenv("MDB_MCP_CONNECTION_STRING")
    return {"component": "MongoDB", "uri": uri}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject MongoDB MCP runtime env usage, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "MDB_MCP_CONNECTION_STRING is private to the MongoDB MCP server") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsGuessedMongoRuntimeEnvWithoutBinding(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from stack import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `import os

def main(args, ctx=None):
    uri = os.getenv("MONGODB_URI") or os.getenv("MDB_CONNECTION_STRING")
    return {"component": "MongoDB", "uri": uri}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject guessed MongoDB runtime env usage, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "MongoDB runtime environment was guessed in action code") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsRedisKeysWithoutPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
def init_redis(args, ctx):
    ctx.REDIS = object()
    ctx.REDIS_PREFIX = "user:"
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    value = ctx.REDIS.get("stack-e2e-key")
    ctx.REDIS.set("stack-e2e-key", "stack-ok-42")
    return {"value": value}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject Redis keys without prefix, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Redis action code uses Redis keys without the generated ctx.REDIS_PREFIX") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsRedisModuleWithoutWrapperConnector(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "me")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
## build-context ##
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def redis_key(ctx, name):
    return f"{getattr(ctx, 'REDIS_PREFIX', '') or ''}{name}"

def main(args, ctx=None):
    return {"session": ctx.REDIS.get(redis_key(ctx, "session:token"))}
`
	if err := os.WriteFile(filepath.Join(actionDir, "me.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject missing Redis wrapper connector, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "generated wrapper has no Redis connector") ||
		!strings.Contains(string(out), "auth_setup") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerAllowsRedisKeysWithPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
def init_redis(args, ctx):
    ctx.REDIS = object()
    ctx.REDIS_PREFIX = "user:"
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def redis_key(ctx, name):
    return f"{getattr(ctx, 'REDIS_PREFIX', '') or ''}{name}"

def main(args, ctx=None):
    key = redis_key(ctx, "stack-e2e-key")
    ctx.REDIS.set(key, "stack-ok-42")
    return {"value": ctx.REDIS.get(key)}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should allow prefixed Redis keys, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsS3ListBuckets(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
def init_s3(args, ctx):
    ctx.S3_CLIENT = object()
    ctx.S3_DATA = "app-data"
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    return {"buckets": ctx.S3_CLIENT.list_buckets()}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject S3 list_buckets, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "S3 action code must never call list_buckets()") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsS3ReadWriteClaimWithoutRealOperations(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
def init_s3(args, ctx):
    ctx.S3_CLIENT = object()
    ctx.S3_DATA = "app-data"
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    ctx.S3_CLIENT.head_bucket(Bucket=ctx.S3_DATA)
    return {"connected": True, "read_write": "OK"}
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject an unproved S3 read/write claim, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "S3 read/write status requires a real ctx.S3_DATA check") {
		t.Fatalf("unexpected checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerAllowsRealS3ReadWriteVerification(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "stack")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
def init_s3(args, ctx):
    ctx.S3_CLIENT = object()
    ctx.S3_DATA = "app-data"
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    expected = b"trustant-s3-ok"
    key = "trustant-check/unique.txt"
    try:
        ctx.S3_CLIENT.put_object(Bucket=ctx.S3_DATA, Key=key, Body=expected)
        actual = ctx.S3_CLIENT.get_object(Bucket=ctx.S3_DATA, Key=key)["Body"].read()
        if actual != expected:
            raise RuntimeError("S3 read-back mismatch")
        return {"connected": True, "read_write": "OK"}
    finally:
        ctx.S3_CLIENT.delete_object(Bucket=ctx.S3_DATA, Key=key)
`
	if err := os.WriteFile(filepath.Join(actionDir, "stack.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should allow a real S3 read/write check, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerAllowsGeneratedPostgresWrapper(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "contacts")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `#--kind python:default
#--web true
#--timeout 300000
import types
import os
import contacts

def init_postgresql(args, ctx):
    dburl = args.get("POSTGRES_URL") or os.getenv("POSTGRES_URL")
    import psycopg
    ctx.POSTGRESQL = psycopg.connect(dburl)

def main(args, ctx=None):
    if ctx is None:
        ctx = types.SimpleNamespace()
        init_postgresql(args, ctx)
    return {"body": contacts.main(args, ctx=ctx)}
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    data = dict(args)
    ignored = {"body", "POSTGRES_URL", "__ow_method", "__ow_headers", "__ow_path"}
    merged = {k: v for k, v in data.items() if k not in ignored}
    return {"ok": True, "merged": merged}
`
	if err := os.WriteFile(filepath.Join(actionDir, "contacts.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should allow generated postgres wrappers, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	output := string(out)
	if strings.Contains(output, "Generated wrapper appears") || strings.Contains(output, "POSTGRES_URL") {
		t.Fatalf("checker should not report standard wrapper wiring or ignored POSTGRES_URL, got=%s", strings.TrimSpace(output))
	}
}

func TestOpenServerlessCheckerFailsManualWrapperWithoutGeneratedMarkers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "contacts")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := `import contacts

def main(args, ctx=None):
    return contacts.main(args, ctx=ctx)
`
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte(wrapper), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "contacts.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should fail manual wrapper drift, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "lacks generated action/service markers") {
		t.Fatalf("checker should explain manual wrapper drift, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerFailsActionModuleWithoutWrapper(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "contacts")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "contacts.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should fail module without wrapper, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Action module exists without generated __main__.py") {
		t.Fatalf("checker should explain missing wrapper, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerFailsNestedActionShape(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "auth", "register")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir nested action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("print('bad shape')\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should fail for nested action, output=%s", strings.TrimSpace(string(out)))
	}
	output := string(out)
	if !strings.Contains(output, "Invalid nested action path") || !strings.Contains(output, ".openserverless-contract.md") {
		t.Fatalf("checker output should explain nested action and contract recovery, got=%s", strings.TrimSpace(output))
	}
}

func TestOpenServerlessCheckerIgnoresOpsIdeDeployZips(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "hello")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from hello import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "hello.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checker should ignore deploy zips, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if strings.Contains(string(out), "zip") {
		t.Fatalf("checker should not report generated zip artifacts, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRejectsManualNestedActionZip(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "hello")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from hello import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "hello.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)
	if err := os.WriteFile(filepath.Join(actionDir, "hello.zip"), []byte("manual archive\n"), 0644); err != nil {
		t.Fatalf("write manual zip: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should reject a nested action zip, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "must not be created or edited inside an action source directory") {
		t.Fatalf("checker should explain manual ZIP drift, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRequiresMissingDeployArchive(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "hello")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from hello import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "hello.py"), []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should require a missing deploy archive, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Deploy archive is missing") {
		t.Fatalf("checker should require ops ide deploy, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerRequiresDeployAfterActionChange(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "hello")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	wrapper := filepath.Join(actionDir, "__main__.py")
	module := filepath.Join(actionDir, "hello.py")
	if err := os.WriteFile(wrapper, []byte("from hello import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	if err := os.WriteFile(module, []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	archive := writeActionDeployArtifact(t, actionDir)
	changedAt := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(module, changedAt, changedAt); err != nil {
		t.Fatalf("set changed source time: %s", err)
	}
	if err := os.Chtimes(archive, time.Now(), time.Now()); err != nil {
		t.Fatalf("reset deploy artifact time: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("checker should require deploy after an action change, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Action source is newer than its deploy archive") {
		t.Fatalf("checker should require ops ide deploy, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerManagedLiveModeIgnoresDeployArchiveState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	for _, name := range []string{"missing", "stale"} {
		actionDir := filepath.Join(dir, "packages", "v1", name)
		if err := os.MkdirAll(actionDir, 0755); err != nil {
			t.Fatalf("mkdir action %s: %s", name, err)
		}
		wrapper := filepath.Join(actionDir, "__main__.py")
		module := filepath.Join(actionDir, name+".py")
		if err := os.WriteFile(wrapper, []byte("#--kind python:default\nfrom "+name+" import main\n"), 0644); err != nil {
			t.Fatalf("write wrapper %s: %s", name, err)
		}
		if err := os.WriteFile(module, []byte("def main(args, ctx=None):\n    return {'ok': True}\n"), 0644); err != nil {
			t.Fatalf("write module %s: %s", name, err)
		}
		if name == "stale" {
			archive := writeActionDeployArtifact(t, actionDir)
			changedAt := time.Now().Add(2 * time.Second)
			if err := os.Chtimes(module, changedAt, changedAt); err != nil {
				t.Fatalf("set changed source time: %s", err)
			}
			if err := os.Chtimes(archive, time.Now(), time.Now()); err != nil {
				t.Fatalf("reset deploy artifact time: %s", err)
			}
		}
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	cmd.Env = append(os.Environ(), "TRUSTANT_MANAGED_RUNTIME=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("managed live checker should validate source without ZIP freshness, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if strings.Contains(string(out), "Deploy archive is missing") ||
		strings.Contains(string(out), "newer than its deploy archive") {
		t.Fatalf("managed live checker must not use archive state, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerWarnsOnFragileRouteIDParsing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "contacts")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from contacts import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    method = args.get("__ow_method", "GET")
    path = args.get("__ow_path", "")
    if method == "DELETE":
        return {"ok": True, "path": path}
    return {"ok": True}
`
	if err := os.WriteFile(filepath.Join(actionDir, "contacts.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fragile route-id parsing should warn, not fail, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "route-id extraction helper") {
		t.Fatalf("checker should warn about fragile route id parsing, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerWarnsOnHTMLReturnedAsJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	actionDir := filepath.Join(dir, "packages", "v1", "invoice")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("mkdir action: %s", err)
	}
	if err := os.WriteFile(filepath.Join(actionDir, "__main__.py"), []byte("from invoice import main\n"), 0644); err != nil {
		t.Fatalf("write wrapper: %s", err)
	}
	module := `def main(args, ctx=None):
    html = "<!DOCTYPE html><html><body>Invoice</body></html>"
    return {"ok": True, "html": html}
`
	if err := os.WriteFile(filepath.Join(actionDir, "invoice.py"), []byte(module), 0644); err != nil {
		t.Fatalf("write module: %s", err)
	}
	writeActionDeployArtifact(t, actionDir)

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("HTML-as-JSON should warn, not fail, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "return it as application JSON") {
		t.Fatalf("checker should warn about HTML returned as JSON, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestOpenServerlessCheckerWarnsOnDirectWindowOpenAPI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".openserverless-contract.md"), []byte("contract\n"), 0644); err != nil {
		t.Fatalf("write contract: %s", err)
	}
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	ui := "export function InvoiceButton() {\n" +
		"  return <button onClick={() => window.open(`/api/my/v1/invoice/${id}`, \"_blank\")}>Invoice</button>\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(srcDir, "InvoiceButton.tsx"), []byte(ui), 0644); err != nil {
		t.Fatalf("write ui: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_openserverless_actions.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("window.open /api/my should warn, not fail, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "opens a /api/my action URL directly") {
		t.Fatalf("checker should warn about direct window.open API target, got=%s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerRejectsRootAnchorsWithHashRouter(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	app := "import { HashRouter } from 'react-router-dom';\nexport const App = () => <HashRouter><a href=\"/login\">Login</a></HashRouter>;\n"
	if err := os.WriteFile(filepath.Join(srcDir, "App.tsx"), []byte(app), 0644); err != nil {
		t.Fatalf("write app: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("HashRouter root anchor should fail, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "HashRouter internal navigation") {
		t.Fatalf("unexpected frontend checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerAcceptsRouterLinks(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	app := "import { HashRouter, Link } from 'react-router-dom';\nexport const App = () => <HashRouter><Link to=\"/login\">Login</Link></HashRouter>;\n"
	if err := os.WriteFile(filepath.Join(srcDir, "App.tsx"), []byte(app), 0644); err != nil {
		t.Fatalf("write app: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("router Link should pass, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerRejectsHashPrefixedRouterLinks(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	app := "import { HashRouter, Link, useNavigate } from 'react-router-dom';\n" +
		"export const App = () => <HashRouter><Link to=\"#/login\">Login</Link></HashRouter>;\n" +
		"export const Button = () => { const navigate = useNavigate(); return <button onClick={() => navigate('#/register')}>Register</button>; };\n"
	if err := os.WriteFile(filepath.Join(srcDir, "App.tsx"), []byte(app), 0644); err != nil {
		t.Fatalf("write app: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("hash-prefixed router targets should fail, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "HashRouter APIs receive logical paths") {
		t.Fatalf("unexpected frontend checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerRejectsPasswordInQueryString(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	api := "export const login = (email, password) => fetch(`/api/auth?email=${email}&password=${password}`, { method: 'POST' });\n"
	if err := os.WriteFile(filepath.Join(srcDir, "api.ts"), []byte(api), 0644); err != nil {
		t.Fatalf("write api: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("password query should fail, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Do not put passwords in URLs") {
		t.Fatalf("unexpected frontend checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerRejectsBrowserControlledIdentity(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	api := "export const hardcoded = () => fetch('/api/profile?user_id=1');\n" +
		"export const dynamic = (token, user) => fetch(`/api/profile?user_id=${user.id}`, { headers: { Authorization: `Bearer ${token}` } });\n"
	if err := os.WriteFile(filepath.Join(srcDir, "api.ts"), []byte(api), 0644); err != nil {
		t.Fatalf("write api: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("browser-controlled identity should fail, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Do not hardcode browser-visible user_id") {
		t.Fatalf("hardcoded identity error missing: %s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "frontend authentication identity") {
		t.Fatalf("bearer plus browser user_id error missing: %s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerRejectsAsyncIdentityRedirectBeforeLoad(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	page := "import { useEffect, useState } from 'react';\n" +
		"import { Navigate } from 'react-router-dom';\n" +
		"export const Dashboard = () => {\n" +
		"  const [currentUser, setCurrentUser] = useState<User | null>(null);\n" +
		"  useEffect(() => { fetch('/api/me').then(r => r.json()).then(setCurrentUser); }, []);\n" +
		"  if (!currentUser) return <Navigate to='/login' replace />;\n" +
		"  return <p>{currentUser.email}</p>;\n};\n"
	if err := os.WriteFile(filepath.Join(srcDir, "Dashboard.tsx"), []byte(page), 0644); err != nil {
		t.Fatalf("write dashboard: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("premature async identity redirect should fail, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "explicit loading state") {
		t.Fatalf("unexpected frontend checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerAcceptsAsyncIdentityWithLoadingGate(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	page := "import { useEffect, useState } from 'react';\n" +
		"import { Navigate } from 'react-router-dom';\n" +
		"export const Dashboard = () => {\n" +
		"  const [currentUser, setCurrentUser] = useState<User | null>(null);\n" +
		"  const [loading, setLoading] = useState(true);\n" +
		"  useEffect(() => { fetch('/api/me').then(r => r.json()).then(setCurrentUser).finally(() => setLoading(false)); }, []);\n" +
		"  if (loading) return <p>Loading</p>;\n" +
		"  if (!currentUser) return <Navigate to='/login' replace />;\n" +
		"  return <p>{currentUser.email}</p>;\n};\n"
	if err := os.WriteFile(filepath.Join(srcDir, "Dashboard.tsx"), []byte(page), 0644); err != nil {
		t.Fatalf("write dashboard: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("loading-gated async identity should pass, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerRejectsCachedUserAsAuthoritativeSession(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	page := "import { useState } from 'react';\n" +
		"export const AuthProvider = () => {\n" +
		"  const [user, setUser] = useState(() => JSON.parse(localStorage.getItem('auth_user') || 'null'));\n" +
		"  const isAuthenticated = !!user;\n" +
		"  return <button onClick={() => logout()}>Logout</button>;\n};\n"
	if err := os.WriteFile(filepath.Join(srcDir, "AuthProvider.tsx"), []byte(page), 0644); err != nil {
		t.Fatalf("write auth provider: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("cached browser identity should not establish a session, output=%s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "cached user/profile") {
		t.Fatalf("unexpected frontend checker output: %s", strings.TrimSpace(string(out)))
	}
}

func TestFrontendCheckerAcceptsCachedProfileAfterBackendSessionValidation(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %s", err)
	}
	page := "import { useEffect, useState } from 'react';\n" +
		"export const AuthProvider = () => {\n" +
		"  const [user, setUser] = useState(() => JSON.parse(localStorage.getItem('auth_user') || 'null'));\n" +
		"  const [loading, setLoading] = useState(true);\n" +
		"  useEffect(() => { fetch('/api/my/v1/auth', { method: 'POST', body: JSON.stringify({ operation: 'me' }) }).then(r => r.json()).then(setUser).finally(() => setLoading(false)); }, []);\n" +
		"  const isAuthenticated = !loading && !!user;\n" +
		"  return <button onClick={() => logout()}>Logout</button>;\n};\n"
	if err := os.WriteFile(filepath.Join(srcDir, "AuthProvider.tsx"), []byte(page), 0644); err != nil {
		t.Fatalf("write auth provider: %s", err)
	}

	cmd := exec.Command("bash", "assets/checkers/check_trustant_frontend.sh", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("backend-validated cached profile should pass, err=%s output=%s", err, strings.TrimSpace(string(out)))
	}
}
