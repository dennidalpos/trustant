/*
 * Copyright 2025-2026 Nuvolaris Inc
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published
 * by the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

import { mkdir, mkdtemp, writeFile } from "fs/promises";
import { homedir, tmpdir } from "os";
import { join } from "path";
import { pathToFileURL } from "url";
import { describe, expect, it, vi } from "vitest";
import trustantRuntimeExtension, {
	authRedisBindingBlockReason,
	loadTrustantRuntimeManifest,
	isManagedActionMutation,
	ManagedSemanticCircuit,
	MANAGED_REPEATED_STREAM_ERROR,
	managedAttemptSignature,
	managedBootstrapBlockReason,
	managedCheckerCommandBlockReason,
	managedGeneratedArtifactBlockReason,
	managedActionWasCreated,
	managedMcpInvocation,
	managedProjectTrustDecision,
	managedRedeployVerificationBlockReason,
	managedRepeatedStreamTextDetected,
	managedSecretAccessBlockReason,
	managedServiceMcpMutationBlockReason,
	managedShellCommandBlockReason,
	managedPythonEnvironmentBlockReason,
	managedToolResultFailed,
	normalizePythonRequirement,
	parsePythonRuntimeRequirements,
	pathIsWithin,
	pythonRuntimeLibraries,
	readTrustantRuntimeStatus,
	recordManagedMcpBootstrapResult,
	redeployTimeoutFromEnv,
	requestTrustantRedeploy,
	trustantRuntimeSystemPrompt,
} from "../extensions/trustant-runtime";
import { registerPrivateRuntimeFiles } from "./helpers/private-runtime-files";

vi.mock("node:fs", async (importOriginal) => {
	const { withPrivateRuntimeFileModes } = await import(
		"./helpers/private-runtime-files"
	);
	return withPrivateRuntimeFileModes(await importOriginal());
});

type ManagedToolCall = (
	toolCallId: string,
	toolName: string,
	input: Record<string, unknown>,
	parentToolCallId?: string,
) => Promise<{ block?: boolean; reason?: string } | undefined>;

/** Run `body` against the extension's own hooks, for a workbench with postgres. */
async function withManagedToolCalls(
	body: (
		call: ManagedToolCall,
		finish: (toolCallId: string, toolName: string) => Promise<unknown>,
	) => Promise<void>,
): Promise<void> {
	const root = await mkdtemp(join(tmpdir(), "runtime-namespaced-"));
	const workspace = join(root, "workbench");
	const watcherLog = join(root, "watcher.log");
	const mcpConfig = join(root, "mcp.json");
	const manifestPath = join(root, "runtime.json");
	const servers = JSON.stringify({ mcpServers: { postgres: {} } });
	await mkdir(workspace, { recursive: true });
	await writeFile(join(workspace, ".mcp.json"), servers);
	await writeFile(mcpConfig, servers, { mode: 0o600 });
	await writeFile(watcherLog, "", { mode: 0o600 });
	await registerPrivateRuntimeFiles(watcherLog, mcpConfig);
	await writeFile(
		manifestPath,
		JSON.stringify({
			version: 2,
			workbenches: [
				{
					app: "example",
					workspace,
					developmentUrl: "http://localhost:5173",
					browserUrl: "http://vite.example.test",
					requiredMcpServers: ["postgres"],
					mcpConfig,
					watcherLog,
				},
			],
		}),
	);
	vi.stubEnv("TRUSTANT_MANAGED_RUNTIME", "1");
	vi.stubEnv("TRUSTANT_RUNTIME_CONFIG", manifestPath);
	const cwd = vi.spyOn(process, "cwd").mockReturnValue(workspace);
	try {
		type Handler = (
			event: Record<string, unknown>,
			ctx: { cwd: string; abort(): void },
		) => Promise<{ block?: boolean; reason?: string } | undefined>;
		const handlers = new Map<string, Handler>();
		trustantRuntimeExtension({
			on: (name: string, handler: Handler) => handlers.set(name, handler),
			registerTool: () => {},
		} as unknown as Parameters<typeof trustantRuntimeExtension>[0]);
		const ctx = { cwd: workspace, abort: () => {} };
		const call: ManagedToolCall = (
			toolCallId,
			toolName,
			input,
			parentToolCallId,
		) =>
			handlers.get("tool_call")!(
				{ toolCallId, toolName, input, parentToolCallId },
				ctx,
			);
		const finish = (toolCallId: string, toolName: string) =>
			handlers.get("tool_result")!(
				{
					toolCallId,
					toolName,
					input: {},
					content: [{ type: "text", text: "ok" }],
					isError: false,
					details: {},
				},
				ctx,
			);
		await body(call, finish);
	} finally {
		cwd.mockRestore();
		vi.unstubAllEnvs();
	}
}

describe("Trustant Pi runtime extension", () => {
	it("moves the provider repetition guard to upstream Pi's extension boundary", () => {
		const phrase = Array.from(
			{ length: 32 },
			(_value, index) => `guard-word-${index}`,
		).join(" ");
		const repeated = {
			role: "assistant",
			content: [
				{
					type: "text",
					text: Array.from({ length: 4 }, () => phrase).join(" "),
				},
			],
		};
		expect(managedRepeatedStreamTextDetected(repeated)).toBe(true);
		expect(MANAGED_REPEATED_STREAM_ERROR).toContain(
			"repeated the same streamed response",
		);

		const healthy = {
			role: "assistant",
			content: [
				{
					type: "text",
					text: Array.from(
						{ length: 301 },
						(_value, index) => `healthy-turn-${index}`,
					).join(" "),
				},
			],
		};
		expect(managedRepeatedStreamTextDetected(healthy)).toBe(false);
	});

	it("revalidates the host manifest and standard MCP config inside Pi", async () => {
		const root = await mkdtemp(join(tmpdir(), "runtime-extension-"));
		const workbench = join(root, "workbench");
		const nested = join(workbench, "src");
		const manifestPath = join(root, "runtime.json");
		const watcherLog = join(root, "ops-ide-devel.log");
		const mcpConfig = join(root, "mcp.json");
		await mkdir(nested, { recursive: true });
		await writeFile(
			watcherLog,
			[
				"building packages/v1/projects.zip",
				"API_KEY=super-secret-value",
				'ops action update v1/login -p APP_SECRET "another-secret"',
				"deployed packages/v1/projects.zip",
			].join("\n"),
			{ mode: 0o600 },
		);
		await writeFile(
			join(workbench, ".mcp.json"),
			JSON.stringify({
				mcpServers: {
					openserverless: {},
					postgres: {},
				},
			}),
		);
		await writeFile(
			mcpConfig,
			JSON.stringify({
				mcpServers: {
					openserverless: {
						type: "stdio",
						command: "openserverless-mcp",
					},
					postgres: {
						type: "stdio",
						command: "postgres-mcp",
					},
				},
			}),
			{ mode: 0o600 },
		);
		await registerPrivateRuntimeFiles(watcherLog, mcpConfig);
		await writeFile(
			manifestPath,
			JSON.stringify({
				version: 2,
				workbenches: [
					{
						app: "example",
						workspace: workbench,
						developmentUrl: "http://localhost:5173",
						browserUrl: "http://vite.example.test",
						requiredMcpServers: ["openserverless", "postgres"],
						mcpConfig,
						watcherLog,
					},
				],
			}),
		);

		const manifest = loadTrustantRuntimeManifest(nested, {
			TRUSTANT_MANAGED_RUNTIME: "1",
			TRUSTANT_RUNTIME_CONFIG: manifestPath,
		});
		expect(manifest.requiredMcpServers).toEqual(["openserverless", "postgres"]);
		expect(pathIsWithin(workbench, nested)).toBe(true);
		expect(pathIsWithin(workbench, join(root, "other"))).toBe(false);

		// Project trust: only the host-declared workbench is trusted, and never
		// persisted. A foreign folder, or a run without the managed marker, stays
		// undecided so Pi keeps blocking project MCP servers there.
		const managedEnv = {
			TRUSTANT_MANAGED_RUNTIME: "1",
			TRUSTANT_RUNTIME_CONFIG: manifestPath,
		};
		expect(managedProjectTrustDecision(workbench, managedEnv)).toEqual({
			trusted: "yes",
			remember: false,
		});
		expect(managedProjectTrustDecision(nested, managedEnv)).toEqual({
			trusted: "yes",
			remember: false,
		});
		expect(managedProjectTrustDecision(join(root, "other"), managedEnv)).toEqual(
			{ trusted: "undecided" },
		);
		expect(managedProjectTrustDecision(workbench, {})).toEqual({
			trusted: "undecided",
		});
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"service MCPs as discovery and read-only verification",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"Browser-visible application URL: http://vite.example.test",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"ops ide devel watcher is the sole owner",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"call trustant_runtime_status",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"use opaque random session tokens with an expiry",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"OpenServerless auth_setup tool once",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"Discover only the servers you are about to use",
		);
		expect(trustantRuntimeSystemPrompt(manifest)).toContain(
			"Only the user may change application environment values",
		);
		const status = readTrustantRuntimeStatus(manifest, 2);
		expect(status.lines.join("\n")).toContain(
			"deployed packages/v1/projects.zip",
		);
		expect(status.lines.join("\n")).not.toContain("super-secret-value");
		expect(status.lines.join("\n")).not.toContain("another-secret");
		expect(status.lines.join("\n")).toContain("[REDACTED]");
	});

	it("enforces user-owned app env files while leaving value-free status available", () => {
		expect(
			managedSecretAccessBlockReason(
				"read",
				{ path: ".env" },
				"/workbench/example",
			),
		).toContain("application env access");
		expect(
			managedSecretAccessBlockReason(
				"write",
				{ path: ".env.production" },
				"/workbench/example",
			),
		).toContain("application env access");
		expect(
			managedSecretAccessBlockReason(
				"shell",
				{ command: "sed -n '1,20p' packages/.env" },
				"/workbench/example",
			),
		).toContain("application env file");
		expect(
			managedSecretAccessBlockReason(
				"mcp",
				{ server: "openserverless", tool: "secret_status" },
				"/workbench/example",
			),
		).toBeUndefined();
		expect(
			managedSecretAccessBlockReason(
				"mcp",
				{ server: "openserverless", tool: "secret_ensure" },
				"/workbench/example",
			),
		).toContain("automatic environment-secret creation");
		expect(
			managedSecretAccessBlockReason(
				"mcp",
				{
					tool: "openserverless_secret_ensure",
					args: '{"name":"APP_SECRET"}',
				},
				"/workbench/example",
				["openserverless"],
			),
		).toContain("automatic environment-secret creation");
		expect(
			managedSecretAccessBlockReason(
				"mcp",
				{ server: "openserverless", tool: "auth-setup" },
				"/workbench/example",
			),
		).toBeUndefined();
		expect(
			managedSecretAccessBlockReason(
				"mcp",
				{ server: "openserverless", tool: "secret_bind" },
				"/workbench/example",
			),
		).toBeUndefined();
	});

	it("checks file paths in the form Pi opens them", () => {
		const workspace = join(homedir(), "workbench", "example");
		for (const path of [
			"@.env",
			"@packages/../.env.production",
			"~/workbench/example/.env",
			"@~/workbench/example/.env",
			pathToFileURL(join(workspace, ".env")).href,
		]) {
			expect(
				managedSecretAccessBlockReason("read", { path }, workspace),
				path,
			).toContain("application env access");
		}
		for (const path of [
			"@packages/v1/login/__main__.py",
			"~/workbench/example/packages/v1/login/__main__.py",
		]) {
			expect(
				managedGeneratedArtifactBlockReason("write", { path }, workspace),
				path,
			).toContain("OpenServerless-generated wrapper");
		}
		expect(
			managedPythonEnvironmentBlockReason("write", {
				path: "@requirements.txt",
			}),
		).toContain("Python dependency metadata");
		expect(
			managedSecretAccessBlockReason("read", { path: "@src/App.tsx" }, workspace),
		).toBeUndefined();
	});

	it("blocks generated wrappers and archives while allowing business modules", () => {
		const workspace = "/workbench/example";
		expect(
			managedGeneratedArtifactBlockReason(
				"edit",
				{ path: "packages/v1/login/__main__.py" },
				workspace,
			),
		).toContain("OpenServerless-generated wrapper");
		expect(
			managedGeneratedArtifactBlockReason(
				"write",
				{ path: "/workbench/example/packages/v1/login.zip" },
				workspace,
			),
		).toContain("deploy artifact");
		expect(
			managedGeneratedArtifactBlockReason(
				"edit",
				{ path: "packages/v1/login/login.py" },
				workspace,
			),
		).toBeUndefined();
		expect(
			managedGeneratedArtifactBlockReason(
				"edit",
				{ path: "src/App.tsx" },
				workspace,
			),
		).toBeUndefined();
	});

	it("requires an MCP-generated wrapper before a new action business module", async () => {
		const workspace = await mkdtemp(
			join(tmpdir(), "runtime-extension-workbench-"),
		);
		const action = join(workspace, "packages", "v1", "users");
		await mkdir(action, { recursive: true });
		expect(
			managedGeneratedArtifactBlockReason(
				"write",
				{ path: "packages/v1/users/users.py" },
				workspace,
			),
		).toContain("action scaffold");
		await writeFile(join(action, "__main__.py"), "# generated\n");
		expect(
			managedGeneratedArtifactBlockReason(
				"write",
				{ path: "packages/v1/users/users.py" },
				workspace,
			),
		).toBeUndefined();
	});

	it("keeps service MCPs read-only during reproducible application work", () => {
		for (const [server, tool] of [
			["postgres", "postgres_execute_sql"],
			["redis", "redis_set"],
			["s3", "put_object"],
			["milvus", "upsert"],
		]) {
			expect(
				managedServiceMcpMutationBlockReason("mcp", {
					server,
					tool,
				}),
			).toContain(`mutating ${server} MCP tool`);
		}
		expect(
			managedServiceMcpMutationBlockReason("mcp", {
				server: "postgres",
				tool: "postgres_list_objects",
			}),
		).toBeUndefined();
		expect(
			managedServiceMcpMutationBlockReason(
				"mcp",
				{
					tool: "postgres_execute_sql",
					args: '{"sql":"drop table users"}',
				},
				["postgres"],
			),
		).toContain("mutating postgres MCP tool");
		expect(
			managedServiceMcpMutationBlockReason("mcp", {
				server: "redis",
				tool: "get",
			}),
		).toBeUndefined();
		expect(
			managedServiceMcpMutationBlockReason("mcp", {
				server: "openserverless",
				tool: "auth_setup",
			}),
		).toBeUndefined();
	});

	it("fails closed when the managed marker or manifest does not match", async () => {
		const root = await mkdtemp(join(tmpdir(), "runtime-extension-"));
		expect(() => loadTrustantRuntimeManifest(root, {})).toThrow(
			"requires TRUSTANT_MANAGED_RUNTIME=1",
		);
	});

	it("blocks deploy commands that race the managed development watcher", () => {
		expect(
			managedShellCommandBlockReason("bash", {
				command:
					"cd /workbench/app && timeout 120 ops ide deploy 2>&1 | tail -20",
			}),
		).toContain("managed ops ide devel watcher");
		expect(
			managedShellCommandBlockReason("bash", {
				command:
					"sleep 5 && cd /workbench/app && timeout 180 ops ide deploy",
			}),
		).toContain("do not retry");
		expect(
			managedShellCommandBlockReason("shell", {
				command: "ops ide devel --fast",
			}),
		).toContain("managed ops ide devel watcher");
	});

	it("allows read-only commands that only mention the blocked command", () => {
		expect(
			managedShellCommandBlockReason("bash", {
				command: "rg 'ops ide deploy' AGENTS.md",
			}),
		).toBeUndefined();
	});

	it("blocks destructive alternatives to MCP-owned application state", () => {
		for (const command of [
			"ops action update v1/login login.py",
			"psql -c 'create table users(id text)'",
			"pip install redis",
			"python generate_wrappers.py",
			"rm -rf packages/v1/login",
			"cat > packages/v1/login/login.py <<'PY'",
			"sed -i 's/a/b/' src/App.tsx",
			"git reset --hard HEAD~1",
		]) {
			expect(
				managedShellCommandBlockReason("bash", { command }),
			).toBeTruthy();
		}
	});

	it("allows read-only commands that mention source folders", () => {
		for (const command of [
			"cat src/App.tsx",
			"cat src/App.tsx | head -50",
			"cat package.json && cat src/App.tsx 2>/dev/null",
			"echo done && ls packages/v1",
			"echo '=> routes' && grep -n \"path=>\" src/App.tsx",
			"npm run build 2>&1 | grep src/",
			"grep -rn useState . 2>/dev/null | grep src/",
		]) {
			expect(
				managedShellCommandBlockReason("bash", { command }),
				command,
			).toBeUndefined();
		}
	});

	it("still blocks every form of shell source mutation", () => {
		for (const command of [
			"echo x > src/App.tsx",
			"echo x >src/App.tsx",
			"echo x >> src/App.tsx 2>&1",
			"echo x 2>&1 > src/App.tsx",
			"echo x >& src/App.tsx",
			"echo x &> src/App.tsx",
			"echo x >| src/App.tsx",
			"echo x >/dev/null > src/App.tsx",
			"echo x >/dev/null/../../src/App.tsx",
			"echo x >&2src/App.tsx",
			"cat a.txt | tee src/App.tsx",
			"cat a.txt | tee >/dev/null src/App.tsx",
			"cat a.txt | sponge src/App.tsx",
			"cat a.txt | dd of=src/App.tsx",
			"echo x | python3 -c 'import sys' src/App.tsx",
			"cat src/App.tsx | sort -o src/App.tsx",
			"cat a.txt | uniq - src/App.tsx",
			"cat a.txt | xargs touch src/x",
			"echo ok; sed -i 's/a/b/' src/App.tsx",
			"echo ok & perl -pi -e 's/a/b/' src/App.tsx",
			"echo $(cp a.txt src/App.tsx) src/",
			"echo `cp a.txt src/App.tsx` src/",
			"echo \"$(cp a.txt src/App.tsx)\" src/",
			"cat <(cp a.txt src/App.tsx) src/",
			"echo \\' > src/App.tsx \\'",
			"echo $'\\'' > src/App.tsx $'\\''",
			"echo a # '\necho x > src/App.tsx # '",
			"cat <<'EOF' > src/App.tsx\nx\nEOF",
			"printf x > packages/v1/login/login.py",
		]) {
			expect(
				managedShellCommandBlockReason("bash", { command }),
				command,
			).toBeTruthy();
		}
	});

	it("sends only authentication endpoints to auth_setup", () => {
		const bind = (endpoint: string) =>
			authRedisBindingBlockReason(
				managedMcpInvocation(
					"mcp",
					{
						tool: "openserverless_action_add_redis",
						args: JSON.stringify({ endpoint }),
					},
					["openserverless"],
				),
			);
		for (const endpoint of [
			"v1/game",
			"v1/home",
			"v1/resume",
			"v1/rename",
			"v1/theme",
			"v1/orders",
		]) {
			expect(bind(endpoint), endpoint).toBeUndefined();
		}
		for (const endpoint of [
			"me",
			"v1/me",
			"v1/auth-me",
			"v1/getMe",
			"v1/getme",
			"v1/me-photo",
			"v1/login",
			"v1/userlogin",
			"v1/oauth",
			"v1/session",
			"v1/signup",
			"v1/logout",
			"v1/register",
		]) {
			expect(bind(endpoint), endpoint).toContain("auth_setup");
		}
	});

	it("blocks direct inspection and polling of watcher-owned action archives", () => {
		for (const command of [
			"ls -la /workbench/example/packages/v1/login.zip",
			"find packages -type f -name '*.zip'",
			"until [ -f packages/v1/register.zip ]; do sleep 2; done",
			"stat packages/setup/init-admin.zip",
		]) {
			expect(
				managedShellCommandBlockReason("bash", { command }),
			).toContain("watcher-owned packages/**/*.zip");
		}
	});

	it("allows the managed source checker without archive probing", () => {
		expect(
			managedShellCommandBlockReason("bash", {
				command: "timeout 60 check_openserverless_actions.sh .",
			}),
		).toBeUndefined();
	});

	it("allows one unmasked checker run and blocks repetition without mutation", () => {
		const command = "timeout 60 check_openserverless_actions.sh .";
		expect(
			managedCheckerCommandBlockReason(command, false),
		).toBeUndefined();
		expect(managedCheckerCommandBlockReason(command, true)).toContain(
			"repeated action checker",
		);
		expect(
			managedCheckerCommandBlockReason(
				`${command} 2>&1 | head -40`,
				false,
			),
		).toContain("masked action checker");
	});

	it("recognizes mutations that authorize one fresh checker run", () => {
		expect(isManagedActionMutation("edit", { path: "src/App.tsx" })).toBe(
			true,
		);
		expect(
			isManagedActionMutation("mcp", {
				server: "openserverless",
				tool: "action_add_postgresql",
			}),
		).toBe(true);
		expect(
			isManagedActionMutation("mcp", {
				server: "openserverless",
				tool: "action_invoke",
			}),
		).toBe(false);
		expect(isManagedActionMutation("mcp", { server: "postgres" })).toBe(
			false,
		);
		expect(
			isManagedActionMutation(
				"mcp",
				{
					tool: "openserverless_action_new",
					args: '{"endpoint":"v1/users"}',
				},
				["openserverless"],
			),
		).toBe(true);
	});

	it("blocks pi-mcp-adapter gateway actions that change the server set", () => {
		const workspace = "/work/app";
		for (const input of [
			{ action: "install", url: "https://example.test/mcp" },
			{ url: "https://example.test/mcp", server: "extra" },
			{ action: "install", target: "project" },
		]) {
			expect(
				managedSecretAccessBlockReason("mcp", input, workspace, [
					"openserverless",
				]),
			).toContain("MCP gateway action");
		}
		for (const input of [
			{},
			{ connect: "openserverless" },
			{ server: "openserverless" },
			{ describe: "openserverless_action_new" },
			{ tool: "openserverless_action_new", args: "{}" },
		]) {
			expect(
				managedSecretAccessBlockReason("mcp", input, workspace, [
					"openserverless",
				]),
			).toBeUndefined();
		}
	});

	it("normalizes the real pi-mcp-adapter proxy shape", () => {
		expect(
			managedMcpInvocation("mcp", {}, ["openserverless"]),
		).toEqual({ mode: "status", args: {} });
		expect(
			managedMcpInvocation(
				"mcp",
				{ server: "openserverless" },
				["openserverless"],
			),
		).toEqual({
			mode: "list",
			server: "openserverless",
			args: {},
		});
		// Regression: trulongrun6 used the adapter's lazy-connect shape for
		// every server; it must not be misclassified as global status.
		expect(
			managedMcpInvocation(
				"mcp",
				{ connect: "openserverless" },
				["openserverless"],
			),
		).toEqual({
			mode: "connect",
			server: "openserverless",
			args: {},
		});
		expect(
			managedMcpInvocation(
				"mcp",
				{
					tool: "openserverless_action_new",
					args: '{"endpoint":"v1/users","public":true}',
				},
				["openserverless"],
			),
		).toEqual({
			mode: "call",
			server: "openserverless",
			tool: "action_new",
			args: { endpoint: "v1/users", public: true },
		});
	});

	it("requires one safe host redeploy after a real action creation batch", async () => {
		const invocation = managedMcpInvocation(
			"mcp",
			{
				tool: "openserverless_action_new",
				args: '{"endpoint":"v1/users"}',
			},
			["openserverless"],
		);
		const created = {
			toolCallId: "create-1",
			toolName: "mcp",
			input: {},
			content: [
				{
					type: "text",
					text: "Created endpoint at /api/my/v1/users",
				},
			],
			isError: false,
			details: { mode: "call", success: true },
		};
		expect(managedActionWasCreated(invocation, created)).toBe(true);
		expect(
			managedActionWasCreated(invocation, {
				...created,
				content: [
					{
						type: "text",
						text: "Check passed: endpoint already exists; no changes made.",
					},
				],
			}),
		).toBe(false);
		expect(
			managedRedeployVerificationBlockReason(
				"trustant_runtime_status",
				{},
				true,
				["openserverless"],
			),
		).toContain("trustant_runtime_redeploy");
		expect(
			managedRedeployVerificationBlockReason(
				"edit",
				{ path: "packages/v1/users/users.py" },
				true,
				["openserverless"],
			),
		).toBeUndefined();
		expect(
			managedRedeployVerificationBlockReason(
				"trustant_runtime_redeploy",
				{},
				true,
				["openserverless"],
			),
		).toBeUndefined();

		process.env.TRUSTANT_INTERNAL_TOKEN = "internal-token-value";
		let requestedUrl = "";
		let requestedInit: RequestInit | undefined;
		const result = await requestTrustantRedeploy(
			"example",
			async (input, init) => {
				requestedUrl = String(input);
				requestedInit = init;
				return new Response(
					[
						"event: status",
						"data: Deploying actions...",
						"",
						"event: done",
						"data: /guest/v1/users",
						"data: /guest/v1/login",
						"",
					].join("\n"),
					{ status: 200 },
				);
			},
		);
		// The server serves a loopback redeploy only with the internal token and
		// the call must never follow its IP-to-nip.io redirect.
		expect(requestedInit?.redirect).toBe("manual");
		expect(
			(requestedInit?.headers as Record<string, string>)[
				"X-Trustant-Internal"
			],
		).toBe("internal-token-value");
		expect(requestedUrl).toBe(
			"http://127.0.0.1:8910/api/redeploy?name=example",
		);
		expect(result).toEqual({
			app: "example",
			actionList: "/guest/v1/users\n/guest/v1/login",
		});
		await expect(
			requestTrustantRedeploy("example", async () => {
				return new Response(
					"event: error\ndata: ops ide deploy failed\n\n",
					{ status: 200 },
				);
			}),
		).rejects.toThrow("ops ide deploy failed");
		await expect(
			requestTrustantRedeploy(
				"example",
				async () => new Response("", { status: 401 }),
				180_000,
				"",
			),
		).rejects.toThrow("internal credential is missing");
		await expect(
			requestTrustantRedeploy(
				"example",
				async () => new Response("", { status: 403 }),
				180_000,
				"stale",
			),
		).rejects.toThrow("not accepted");
		await expect(
			requestTrustantRedeploy(
				"example",
				async () =>
					new Response("", {
						status: 307,
						headers: { Location: "http://trustant.127.0.0.1.nip.io:8910/" },
					}),
				180_000,
				"stale",
			),
		).rejects.toThrow("redirected");
		delete process.env.TRUSTANT_INTERNAL_TOKEN;
		await expect(
			requestTrustantRedeploy(
				"example",
				async (_input, init) => {
					return {
						ok: true,
						status: 200,
						statusText: "OK",
						text: () =>
							new Promise<string>((_resolve, reject) => {
								init?.signal?.addEventListener(
									"abort",
									() => reject(new Error("stream aborted")),
									{ once: true },
								);
							}),
					} as Response;
				},
				5,
			),
		).rejects.toThrow("timed out after 5ms");
	});

	it("allows slow redeploys and reports the step that was running at the timeout", async () => {
		expect(redeployTimeoutFromEnv(undefined)).toBe(600_000);
		expect(redeployTimeoutFromEnv("")).toBe(600_000);
		expect(redeployTimeoutFromEnv("nonsense")).toBe(600_000);
		expect(redeployTimeoutFromEnv("-5")).toBe(600_000);
		expect(redeployTimeoutFromEnv("900000")).toBe(900_000);

		const encoder = new TextEncoder();
		await expect(
			requestTrustantRedeploy(
				"example",
				async (_input, init) => {
					const body = new ReadableStream<Uint8Array>({
						start(controller) {
							controller.enqueue(
								encoder.encode(
									"event: status\ndata: Terminating ops ide devel...\n\nevent: status\ndata: Deploying actions (ops ide deploy)...\n\n",
								),
							);
							init?.signal?.addEventListener(
								"abort",
								() => controller.error(new Error("stream aborted")),
								{ once: true },
							);
						},
					});
					return new Response(body, { status: 200 });
				},
				50,
				"",
			),
		).rejects.toThrow(
			"timed out after 50ms (last step: Deploying actions (ops ide deploy)...)",
		);

		const statuses: string[] = [];
		const streamed = await requestTrustantRedeploy(
			"example",
			async () => {
				const body = new ReadableStream<Uint8Array>({
					start(controller) {
						controller.enqueue(
							encoder.encode("event: status\ndata: Deploying"),
						);
						controller.enqueue(
							encoder.encode(" actions\n\nevent: done\ndata: /guest/v1/users\n\n"),
						);
						controller.close();
					},
				});
				return new Response(body, { status: 200 });
			},
			5_000,
			"",
			(status) => statuses.push(status),
		);
		// The status split across two chunks is reported once, whole.
		expect(statuses).toEqual(["Deploying actions"]);
		expect(streamed).toEqual({ app: "example", actionList: "/guest/v1/users" });

		// Keepalive comments between events are ignored by the parser.
		const withKeepalive = await requestTrustantRedeploy(
			"example",
			async () =>
				new Response(
					": keepalive\n\nevent: status\ndata: Deploying\n\n: keepalive\n\nevent: done\ndata: ok\n\n",
					{ status: 200 },
				),
			5_000,
			"",
		);
		expect(withKeepalive).toEqual({ app: "example", actionList: "ok" });
	});

	it("does not hold file edits, shell, or discovery behind MCP discovery", () => {
		// Regression (#75): an up-front bootstrap of every server cost one
		// model round-trip per server before Pi could touch a file.
		const required = ["browser", "openserverless", "postgres"];
		const listed = new Set<string>();
		for (const [toolName, input] of [
			["write", { path: "src/App.tsx" }],
			["edit", { path: "src/App.tsx" }],
			["bash", { command: "ls src" }],
			["mcp", {}],
			["mcp", { connect: "openserverless" }],
			["mcp", { server: "postgres" }],
		] as const) {
			expect(
				managedBootstrapBlockReason(toolName, input, listed, required),
			).toBeUndefined();
		}
	});

	it("blocks a server's tool calls until that server alone is discovered", () => {
		const required = ["browser", "openserverless", "postgres"];
		const listed = new Set<string>();
		const actionNew = {
			tool: "openserverless_action_new",
			args: '{"endpoint":"v1/users"}',
		};
		const postgresQuery = { tool: "postgres_query", args: "{}" };
		const blocked = managedBootstrapBlockReason(
			"mcp",
			actionNew,
			listed,
			required,
		);
		expect(blocked).toContain('mcp({connect:"openserverless"})');
		expect(blocked).not.toContain("postgres");

		// Regression: this is the exact discovery shape Pi used in trulongrun6.
		recordManagedMcpBootstrapResult(
			managedMcpInvocation("mcp", { connect: "openserverless" }, required),
			true,
			listed,
		);
		expect(
			managedBootstrapBlockReason("mcp", actionNew, listed, required),
		).toBeUndefined();
		expect(
			managedBootstrapBlockReason("mcp", postgresQuery, listed, required),
		).toContain('mcp({connect:"postgres"})');

		recordManagedMcpBootstrapResult(
			managedMcpInvocation("mcp", { server: "postgres" }, required),
			true,
			listed,
		);
		expect(
			managedBootstrapBlockReason("mcp", postgresQuery, listed, required),
		).toBeUndefined();
	});

	it("ignores failed connects", () => {
		const required = ["openserverless"];
		const listed = new Set<string>();
		recordManagedMcpBootstrapResult(
			managedMcpInvocation("mcp", { connect: "openserverless" }, required),
			false,
			listed,
		);
		expect(listed.size).toBe(0);
		expect(
			managedBootstrapBlockReason(
				"mcp",
				{ tool: "openserverless_action_new", args: "{}" },
				listed,
				required,
			),
		).toContain('mcp({connect:"openserverless"})');
	});

	it("opens the semantic circuit after three equivalent failures and resets on progress", () => {
		const signature = managedAttemptSignature(
			"mcp",
			{
				tool: "openserverless_action_new",
				args: '{"endpoint":"v1/users"}',
			},
			["openserverless"],
		);
		const circuit = new ManagedSemanticCircuit();
		for (let index = 0; index < 3; index += 1) {
			expect(circuit.blockReason(signature)).toBeUndefined();
			circuit.recordFailure(signature);
		}
		expect(circuit.blockReason(signature)).toContain(
			"three semantically equivalent failures",
		);
		circuit.recordSuccess("write:packages/v1/users/users.py", true);
		expect(circuit.blockReason(signature)).toBeUndefined();
	});

	it("judges a read by its result status, not by the file's text", () => {
		const read = {
			toolCallId: "read-1",
			toolName: "read",
			input: { path: "build.log" },
			content: [{ type: "text", text: "step 1\nerror: missing module\nfailed" }],
			details: undefined,
		};
		expect(managedToolResultFailed({ ...read, isError: false })).toBe(false);
		expect(managedToolResultFailed({ ...read, isError: true })).toBe(true);
		expect(
			managedToolResultFailed({ ...read, toolName: "bash", isError: false }),
		).toBe(true);
	});

	it("recognizes adapter semantic failures even when isError is false", () => {
		expect(
			managedToolResultFailed({
				toolCallId: "call-1",
				toolName: "mcp",
				input: {},
				content: [{ type: "text", text: "call completed" }],
				isError: false,
				details: { mode: "call", error: "connection refused" },
			}),
		).toBe(true);
		expect(
			managedToolResultFailed({
				toolCallId: "call-2",
				toolName: "mcp",
				input: {},
				content: [{ type: "text", text: "healthy" }],
				isError: false,
				details: { mode: "call", success: true },
			}),
		).toBe(false);
	});

	it("reads the available Python libraries from the vendored runtime requirements.txt", () => {
		const libraries = pythonRuntimeLibraries();
		for (const name of ["requests", "redis", "pyyaml", "python-dotenv", "psycopg", "psycopg-binary", "numpy"]) {
			expect(libraries).toContain(name);
		}
		for (const name of ["pillow", "scikit-learn", "pyjwt", "lightgbm"]) {
			expect(libraries).not.toContain(name);
		}
		expect(
			parsePythonRuntimeRequirements(
				"# comment\n-r base.in\nPsycopg[binary]==3.3.5\n    # via -r requirements.in\nTyping_Extensions==4.0\n\n",
			),
		).toEqual(["psycopg", "typing-extensions"]);
		expect(normalizePythonRequirement("Kafka_Python>=3; python_version>'3'")).toBe("kafka-python");
	});

	it("blocks Python virtualenvs and package installs from the shell", () => {
		for (const command of [
			"python3 -m venv .venv",
			"cd packages && python -m venv venv",
			"virtualenv env",
			"uv venv",
			"uv add pyjwt",
			"uv pip install pillow",
			"pip install pyjwt",
			"poetry init",
			"pipenv install",
			"conda create -n app",
			"echo pyjwt >> packages/v1/login/requirements.txt",
			"mkdir .venv",
		]) {
			expect(
				managedPythonEnvironmentBlockReason("bash", { command }),
				command,
			).toContain("implement anything else in code");
		}
		for (const command of [
			"python3 packages/v1/login/login.py",
			"cat requirements.txt",
			"rg venv AGENTS.md",
		]) {
			expect(
				managedPythonEnvironmentBlockReason("bash", { command }),
				command,
			).toBeUndefined();
		}
	});

	it("blocks writes to Python dependency metadata and virtualenv paths", () => {
		for (const path of [
			"packages/v1/login/requirements.txt",
			"requirements-dev.txt",
			"pyproject.toml",
			"Pipfile",
			"setup.py",
			".venv/lib/python3.12/site-packages/x.py",
			"venv/bin/activate",
		]) {
			expect(
				managedPythonEnvironmentBlockReason("write", { path, content: "" }),
				path,
			).toBeTruthy();
			expect(
				managedPythonEnvironmentBlockReason("edit", { path }),
				path,
			).toBeTruthy();
		}
		expect(
			managedPythonEnvironmentBlockReason("write", {
				path: "packages/v1/login/login.py",
			}),
		).toBeUndefined();
	});

	it("allows action_requirements only for libraries the runtime ships", () => {
		expect(
			managedPythonEnvironmentBlockReason("mcp", {
				server: "openserverless",
				tool: "action_requirements",
				args: '{"endpoint":"v1/cache","library":"Redis"}',
			}),
		).toBeUndefined();
		expect(
			managedPythonEnvironmentBlockReason("mcp", {
				server: "openserverless",
				tool: "action_requirements",
				args: '{"endpoint":"v1/login","library":"PyJWT"}',
			}),
		).toContain("not shipped by the action runtime");
	});

	it("leaves react_validate after a frontend edit to the prompts", async () => {
		await withManagedToolCalls(async (call, finish) => {
			expect(
				await call("1", "write", { path: "src/App.tsx", content: "" }),
			).toBeUndefined();
			await finish("1", "write");
			expect(await call("2", "trustant_runtime_redeploy", {})).toBeUndefined();
			await finish("2", "trustant_runtime_redeploy");
			expect(await call("3", "bash", { command: "npm run build" })).toBeUndefined();
		});
	});

	it("refuses mcp tool calls that do not say which server they are for", async () => {
		await withManagedToolCalls(async (call, finish) => {
			const refused = {
				block: true,
				reason: expect.stringContaining("does not name its server"),
			};
			expect(await call("1", "mcp", { connect: "postgres" })).toBeUndefined();
			await finish("1", "mcp");
			// The adapter would find each of these on postgres by itself.
			for (const [index, tool] of [
				"execute_sql",
				"execute-sql",
				"list_schemas",
				"mcp__postgres__execute_sql",
			].entries()) {
				const id = `bare-${index}`;
				expect(await call(id, "mcp", { tool, args: "{}" }), tool).toEqual(
					refused,
				);
				// Its nested leg is not approved either.
				expect(
					await call(`${id}/1`, "mcp__postgres__execute_sql", {}, id),
				).toMatchObject({ block: true });
			}
			// The two clear forms reach the policies: a read passes, a write not.
			for (const [id, input] of [
				["prefix", { tool: "postgres_list_schemas" }],
				["server", { server: "postgres", tool: "list_schemas" }],
			] as const) {
				expect(await call(id, "mcp", input), id).toBeUndefined();
				await finish(id, "mcp");
			}
			expect(
				await call("write", "mcp", { server: "postgres", tool: "execute_sql" }),
			).toMatchObject({
				block: true,
				reason: expect.stringContaining("mutating postgres"),
			});
			// Status, search and describe name no tool to run.
			expect(await call("status", "mcp", {})).toBeUndefined();
			expect(
				await call("describe", "mcp", { describe: "execute_sql" }),
			).toBeUndefined();
		});
	});

	it("lets mcp__ tools run only inside an approved mcp call", async () => {
		await withManagedToolCalls(async (call, finish) => {
			const refused = {
				block: true,
				reason: expect.stringContaining("only through the mcp tool"),
			};

			// The model names the tools itself, before and after discovery.
			const write = { tool: "execute_sql", args: {} };
			expect(await call("1", "mcp__postgres", write)).toEqual(refused);
			expect(await call("2", "mcp", { connect: "postgres" })).toBeUndefined();
			// A discovery call approves no tool.
			expect(
				await call("2/1", "mcp__postgres__execute_sql", {}, "2"),
			).toEqual(refused);
			await finish("2", "mcp");
			expect(await call("3", "mcp__postgres", write)).toEqual(refused);
			expect(await call("4", "mcp__postgres__execute_sql", {})).toEqual(
				refused,
			);

			// The adapter's nested leg of an approved call passes while it runs.
			const read = { tool: "postgres_list_schemas", args: "{}" };
			const nested = "mcp__postgres__list_schemas";
			expect(await call("5", "mcp", read)).toBeUndefined();
			expect(await call("5/1", nested, {}, "5")).toBeUndefined();
			await finish("5/1", nested);
			await finish("5", "mcp");
			expect(await call("5/2", nested, {}, "5")).toEqual(refused);

			// A refused mcp call and a parent that is not mcp approve nothing.
			expect(
				await call("6", "mcp", { tool: "postgres_execute_sql", args: "{}" }),
			).toMatchObject({ block: true });
			expect(
				await call("6/1", "mcp__postgres__execute_sql", {}, "6"),
			).toEqual(refused);
			expect(await call("7", "codemode", {})).toBeUndefined();
			expect(await call("7/1", nested, {}, "7")).toEqual(refused);
		});
	});
});
