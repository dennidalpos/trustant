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

/**
 * Trustant Pi execution contract — version 2.
 *
 * This file is installed beside the TruACP server and passed to Pi through the
 * typed `_meta.trustant.piLaunch` contract. It deliberately has no dependency
 * on trustant-acp source files so the packaged VM/pod artifact is complete.
 */
import { existsSync, readFileSync, realpathSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

export interface TrustantRuntimeWorkbench {
	app: string;
	workspace: string;
	developmentUrl: string;
	browserUrl: string;
	requiredMcpServers: string[];
	mcpConfig?: string;
	watcherLog: string;
}

interface BeforeAgentStartEvent {
	systemPrompt: string;
}

interface ManagedAgentMessage {
	role: string;
	content: Array<{
		type: string;
		text?: string;
		thinking?: string;
		[key: string]: unknown;
	}>;
	stopReason?: string;
	errorMessage?: string;
	[key: string]: unknown;
}

interface MessageEvent {
	message: ManagedAgentMessage;
}

interface MessageUpdateEvent extends MessageEvent {
	assistantMessageEvent: {
		type: string;
		[key: string]: unknown;
	};
}

interface ToolCallEvent {
	toolCallId: string;
	/** Set by Pi, never by the model, when another tool made this call. */
	parentToolCallId?: string;
	toolName: string;
	input: Record<string, unknown>;
}

export interface ToolResultEvent {
	toolCallId: string;
	toolName: string;
	input: Record<string, unknown>;
	content: Array<{ type: string; text?: string }>;
	isError: boolean;
	details: unknown;
}

export interface ManagedMcpInvocation {
	mode: "status" | "connect" | "list" | "call";
	server?: string;
	tool?: string;
	args: Record<string, unknown>;
}

interface PendingToolAttempt {
	signature: string;
	mutation: boolean;
	frontendMutation: boolean;
	invocation?: ManagedMcpInvocation;
	actionCreation: boolean;
	redeploy: boolean;
	checker: boolean;
	reactValidation: boolean;
}

export interface TrustantRedeployResult {
	app: string;
	actionList: string;
}

export type TrustantRedeployFetch = (
	input: string | URL,
	init?: RequestInit,
) => Promise<Response>;

interface ExtensionContext {
	cwd: string;
	abort(): void;
}

interface TrustantExtensionApi {
	on(
		event: "project_trust",
		handler: (event: { cwd: string }) => ManagedProjectTrustDecision,
	): void;
	on(
		event: "before_agent_start",
		handler: (
			event: BeforeAgentStartEvent,
			ctx: ExtensionContext,
		) => Promise<{ systemPrompt: string } | undefined>,
	): void;
	on(
		event: "message_start",
		handler: (
			event: MessageEvent,
			ctx: ExtensionContext,
		) => Promise<void> | void,
	): void;
	on(
		event: "message_update",
		handler: (
			event: MessageUpdateEvent,
			ctx: ExtensionContext,
		) => Promise<void> | void,
	): void;
	on(
		event: "message_end",
		handler: (
			event: MessageEvent,
			ctx: ExtensionContext,
		) =>
			| Promise<{ message?: ManagedAgentMessage } | undefined>
			| { message?: ManagedAgentMessage }
			| undefined,
	): void;
	registerTool(tool: {
		name: string;
		label: string;
		description: string;
		promptSnippet?: string;
		promptGuidelines?: string[];
		parameters: unknown;
		execute(
			toolCallId: string,
			params: { lines?: number },
			signal?: AbortSignal,
			onUpdate?: (partial: {
				content: Array<{ type: "text"; text: string }>;
				details: unknown;
			}) => void,
		): Promise<{
			content: Array<{ type: "text"; text: string }>;
			details: unknown;
		}>;
	}): void;
	on(
		event: "tool_call",
		handler: (
			event: ToolCallEvent,
			ctx: ExtensionContext,
		) => Promise<{ block: true; reason: string } | undefined>,
	): void;
	on(
		event: "before_provider_request",
		handler: (event: BeforeProviderRequestEvent) => unknown,
	): void;
	on(
		event: "tool_result",
		handler: (
			event: ToolResultEvent,
			ctx: ExtensionContext,
		) => Promise<
			{ content?: ToolResultEvent["content"]; details?: unknown; isError?: boolean } | undefined
		>,
	): void;
}

export const MANAGED_REPEATED_STREAM_ERROR =
	"Agent stopped because the provider repeated the same streamed response.";

export function managedRepeatedStreamTextDetected(
	message: ManagedAgentMessage,
	repetitions = 4,
	windowWords = 32,
): boolean {
	if (repetitions < 2 || windowWords < 8) {
		return false;
	}
	const words = message.content
		.flatMap((entry) => (entry.type === "text" ? [entry.text ?? ""] : []))
		.join(" ")
		.toLocaleLowerCase()
		.replace(/[^\p{L}\p{N}_-]+/gu, " ")
		.trim()
		.split(/\s+/)
		.filter(Boolean);
	if (words.length < repetitions * windowWords) {
		return false;
	}

	// WHY: this is the fork's reviewed invariant moved to the upstream
	// extension boundary. Exact normalized word windows ignore formatting
	// deltas and avoid a global turn/step budget that would stop healthy runs.
	const occurrences = new Map<string, number>();
	for (let index = 0; index <= words.length - windowWords; index += 1) {
		const signature = words.slice(index, index + windowWords).join(" ");
		const count = (occurrences.get(signature) ?? 0) + 1;
		if (count >= repetitions) {
			return true;
		}
		occurrences.set(signature, count);
	}
	return false;
}

function nonEmptyString(value: unknown, field: string): string {
	if (typeof value !== "string" || !value.trim()) {
		throw new Error(
			`Trustant runtime ${field} must be a non-empty string`,
		);
	}
	return value;
}

export function pathIsWithin(root: string, target: string): boolean {
	const rel = relative(root, target);
	return rel === "" || (!rel.startsWith("..") && !isAbsolute(rel));
}

function canonicalDirectory(path: string, field: string): string {
	const value = nonEmptyString(path, field);
	if (!isAbsolute(value)) {
		throw new Error(
			`Trustant runtime ${field} must be absolute: ${value}`,
		);
	}
	const canonical = realpathSync(value);
	if (!statSync(canonical).isDirectory()) {
		throw new Error(
			`Trustant runtime ${field} is not a directory: ${value}`,
		);
	}
	return canonical;
}

/**
 * Revalidate the host contract inside Pi.
 *
 * WHY: TruACP validates before constructing session metadata, but the policy
 * extension must not trust process cwd or a manifest that changed between
 * adapter startup and Pi loading.
 */
export type ManagedProjectTrustDecision =
	| { trusted: "yes"; remember: false }
	| { trusted: "undecided" };

/**
 * Decide Pi's project trust for a managed launch.
 *
 * WHY: a workbench with project `.agents/skills` needs a trust decision, and a
 * headless RPC session has nobody to ask, so Pi declined it and
 * pi-mcp-adapter then blocked the host-owned servers ("blocked by project
 * trust"). The host manifest names exactly the workbench it created, so only a
 * cwd inside that workbench is trusted, and only for this process
 * (`remember: false` writes nothing to Pi's trust store). Any other folder
 * stays undecided and follows Pi's normal policy, so untrusted projects keep
 * blocking project MCP servers.
 */
export function managedProjectTrustDecision(
	cwd: string,
	env: NodeJS.ProcessEnv = process.env,
): ManagedProjectTrustDecision {
	try {
		loadTrustantRuntimeManifest(cwd, env);
		return { trusted: "yes", remember: false };
	} catch {
		return { trusted: "undecided" };
	}
}

export function loadTrustantRuntimeManifest(
	workingDirectory = process.cwd(),
	env: NodeJS.ProcessEnv = process.env,
): TrustantRuntimeWorkbench {
	if (env.TRUSTANT_MANAGED_RUNTIME !== "1") {
		throw new Error(
			"Trustant runtime extension requires TRUSTANT_MANAGED_RUNTIME=1",
		);
	}
	const manifestPath = nonEmptyString(
		env.TRUSTANT_RUNTIME_CONFIG,
		"manifest path",
	);
	const raw = JSON.parse(readFileSync(manifestPath, "utf8")) as Record<
		string,
		unknown
	>;
	if (raw.version !== 2) {
		throw new Error(
			`Unsupported Trustant Pi runtime version ${String(raw.version)} (expected 2)`,
		);
	}
	const cwd = canonicalDirectory(workingDirectory, "working directory");
	if (!Array.isArray(raw.workbenches) || raw.workbenches.length === 0) {
		throw new Error(
			"Trustant Pi runtime manifest must declare at least one workbench",
		);
	}
	const workbenches = raw.workbenches.map(
		(rawWorkbench, index): TrustantRuntimeWorkbench => {
			if (
				!rawWorkbench ||
				typeof rawWorkbench !== "object" ||
				Array.isArray(rawWorkbench)
			) {
				throw new Error(
					`Trustant runtime workbenches[${index}] must be a JSON object`,
				);
			}
			const record = rawWorkbench as Record<string, unknown>;
			const workspace = canonicalDirectory(
				nonEmptyString(
					record.workspace,
					`workbenches[${index}].workspace`,
				),
				`workbenches[${index}].workspace`,
			);
			const watcherLog = canonicalPrivateFile(
				nonEmptyString(
					record.watcherLog,
					`workbenches[${index}].watcherLog`,
				),
				`workbenches[${index}].watcherLog`,
			);
			if (pathIsWithin(workspace, watcherLog)) {
				throw new Error(
					`Trustant runtime workbenches[${index}].watcherLog must remain outside the workbench`,
				);
			}
			const mcpConfig = canonicalPrivateFile(
				nonEmptyString(
					record.mcpConfig,
					`workbenches[${index}].mcpConfig`,
				),
				`workbenches[${index}].mcpConfig`,
			);
			if (pathIsWithin(workspace, mcpConfig)) {
				throw new Error(
					`Trustant runtime workbenches[${index}].mcpConfig must remain outside the workbench`,
				);
			}
			return {
				app: nonEmptyString(record.app, `workbenches[${index}].app`),
				workspace,
				developmentUrl: validHttpUrl(
					record.developmentUrl,
					`workbenches[${index}].developmentUrl`,
				),
				browserUrl: validHttpUrl(
					record.browserUrl,
					`workbenches[${index}].browserUrl`,
				),
				requiredMcpServers: requiredServerNames(
					record.requiredMcpServers,
					index,
				),
				mcpConfig,
				watcherLog,
			};
		},
	);
	const matches = workbenches.filter((workbench) =>
		pathIsWithin(workbench.workspace, cwd),
	);
	if (matches.length !== 1) {
		throw new Error(
			`Trustant runtime expected one workbench for ${cwd}, found ${matches.length}`,
		);
	}
	const selected = matches[0];

	// Re-read the standard project config at Pi load time. WHY: a stale cached
	// server list must not satisfy the host contract after .mcp.json changed.
	const mcpPath = join(selected.workspace, ".mcp.json");
	const mcp = JSON.parse(readFileSync(mcpPath, "utf8")) as {
		mcpServers?: Record<string, unknown>;
	};
	const configured = new Set(Object.keys(mcp.mcpServers ?? {}));
	const missing = selected.requiredMcpServers.filter(
		(name) => !configured.has(name),
	);
	if (missing.length > 0) {
		throw new Error(
			`Managed MCP config is missing required servers: ${missing.join(", ")}`,
		);
	}
	return selected;
}

function canonicalPrivateFile(path: string, field: string): string {
	const value = nonEmptyString(path, field);
	if (!isAbsolute(value)) {
		throw new Error(
			`Trustant runtime ${field} must be absolute: ${value}`,
		);
	}
	const canonical = realpathSync(value);
	const info = statSync(canonical);
	if (!info.isFile()) {
		throw new Error(`Trustant runtime ${field} is not a file: ${value}`);
	}
	if ((info.mode & 0o077) !== 0) {
		throw new Error(
			`Trustant runtime ${field} must be private (expected mode 0600): ${value}`,
		);
	}
	return canonical;
}

function validHttpUrl(value: unknown, field: string): string {
	const raw = nonEmptyString(value, field);
	const parsed = new URL(raw);
	if (
		!parsed.hostname ||
		(parsed.protocol !== "http:" && parsed.protocol !== "https:")
	) {
		throw new Error(
			`Trustant runtime ${field} must use HTTP or HTTPS: ${raw}`,
		);
	}
	return raw;
}

function requiredServerNames(value: unknown, index: number): string[] {
	if (
		!Array.isArray(value) ||
		value.some((entry) => typeof entry !== "string" || !entry.trim())
	) {
		throw new Error(
			`Trustant runtime workbenches[${index}].requiredMcpServers must be an array of non-empty strings`,
		);
	}
	const names = [...new Set(value as string[])].sort();
	if (names.length === 0) {
		throw new Error(
			`Trustant runtime workbenches[${index}] declares no required MCP servers`,
		);
	}
	return names;
}

function jsonObject(value: unknown): Record<string, unknown> {
	if (value && typeof value === "object" && !Array.isArray(value)) {
		return value as Record<string, unknown>;
	}
	if (typeof value !== "string" || !value.trim()) {
		return {};
	}
	try {
		const parsed = JSON.parse(value) as unknown;
		return parsed && typeof parsed === "object" && !Array.isArray(parsed)
			? (parsed as Record<string, unknown>)
			: {};
	} catch {
		return {};
	}
}

/**
 * Normalize both pi-mcp-adapter call shapes into one policy-facing contract.
 *
 * WHY: current Pi calls the proxy as
 * `mcp({tool:"openserverless_action_new", args:"{...}"})`, while early
 * Trustant tests used `{server:"openserverless", tool:"action_new"}`. Server
 * discovery also has two real shapes: `{server:"..."}` lists cached tools,
 * while `{connect:"..."}` performs lazy connection plus metadata refresh. A
 * guardrail that recognizes only the early test shapes is visible in tests but
 * absent from real sessions.
 */
export function managedMcpInvocation(
	toolName: string,
	input: Record<string, unknown>,
	knownServers: string[] = [],
): ManagedMcpInvocation | undefined {
	if (toolName !== "mcp") {
		return undefined;
	}
	const explicitServer =
		typeof input.server === "string" && input.server.trim()
			? input.server.trim().toLowerCase()
			: undefined;
	const connectedServer =
		typeof input.connect === "string" && input.connect.trim()
			? input.connect.trim().toLowerCase()
			: undefined;
	const requestedTool =
		typeof input.tool === "string" && input.tool.trim()
			? input.tool.trim().toLowerCase().replaceAll("-", "_")
			: undefined;
	if (!requestedTool) {
		// WHY: pi-mcp-adapter 2.11 emits `connect` during real capability
		// bootstrap. trulongrun6 proved that treating it as global status left
		// every required server "unlisted" and blocked all subsequent work.
		if (connectedServer) {
			return {
				mode: "connect",
				server: connectedServer,
				args: {},
			};
		}
		return explicitServer
			? { mode: "list", server: explicitServer, args: {} }
			: { mode: "status", args: {} };
	}
	const candidates = [
		...new Set([
			...knownServers.map((name) => name.toLowerCase()),
			"openserverless",
			"agentireact",
			"browser",
			"react",
			"postgres",
			"redis",
			// "mongodb" is gone: Trustant never uses MongoDB (trustant#230), so
			// the host never generates that server and no tool may infer it.
			"milvus",
			"s3",
		]),
	].sort((left, right) => right.length - left.length);
	const inferredServer = candidates.find((name) =>
		requestedTool.startsWith(`${name}_`),
	);
	const server = explicitServer ?? inferredServer;
	const normalizedTool =
		server && requestedTool.startsWith(`${server}_`)
			? requestedTool.slice(server.length + 1)
			: requestedTool;
	return {
		mode: "call",
		server,
		tool: normalizedTool,
		args: jsonObject(input.args),
	};
}

/**
 * Refuse an `mcp` tool call that does not say which server it is for.
 *
 * WHY: without `server`, pi-mcp-adapter looks a bare tool name up on every
 * server, so `mcp({tool:"execute_sql"})` ran on postgres while the per-server
 * policies here, which know the server only from `server` or the name's prefix,
 * let it pass. An unknown explicit `server` is rejected by the adapter itself.
 */
export function managedUnclearMcpServerBlockReason(
	invocation: ManagedMcpInvocation | undefined,
): string | undefined {
	if (invocation?.mode !== "call" || invocation.server) {
		return undefined;
	}
	return `Trustant blocked the MCP tool '${invocation.tool}' because the call does not name its server. Use the full name returned by discovery, mcp({tool:"<server>_<tool>", args:"{...}"}), or add server:"<name>".`;
}

/**
 * Refuse MCP tools reached under their own `mcp__*` name.
 *
 * WHY: pi-mcp-adapter 7 can register `mcp__<server>` and
 * `mcp__<server>__<tool>` tools, and the MCP policies here read only the `mcp`
 * proxy shape, so such a call reached the server unchecked. The adapter also
 * runs every `mcp` call as a nested `mcp__<server>__<tool>` call: that one
 * passes, because its parent `mcp` call was already approved.
 */
export function managedNamespacedMcpBlockReason(
	toolName: string,
	parent: ManagedMcpInvocation | undefined,
): string | undefined {
	if (!toolName.startsWith("mcp__") || parent?.mode === "call") {
		return undefined;
	}
	return `Trustant blocked the MCP tool '${toolName}'. Reach MCP servers only through the mcp tool: mcp({connect:"<name>"}), then mcp({tool:"<exact name>", args:"{...}"}).`;
}

export function trustantRuntimeSystemPrompt(
	workbench: TrustantRuntimeWorkbench,
): string {
	return [
		'<trustant_runtime version="2" priority="mandatory">',
		"  This process is managed by Trustant. This host contract has priority over repository guidance.",
		`  Current application: ${workbench.app}`,
		`  Workbench root: ${workbench.workspace}`,
		`  Local development URL: ${workbench.developmentUrl}`,
		`  Browser-visible application URL: ${workbench.browserUrl}`,
		`  Required MCP servers: ${workbench.requiredMcpServers.join(", ")}`,
		"  Operate only inside the declared workbench.",
		"  MCP discovery is host-managed and credential-free. Never read the private MCP config, inspect managed-process environments, or start MCP server commands manually.",
		"  Before calling a server's tools for the first time, discover that server with mcp({connect:\"<name>\"}) and use the exact tool names and schemas it returns. Discover only the servers you are about to use; file edits and shell checks need no MCP discovery. Do not infer tool availability from memory or repository prose.",
		"  Treat service MCPs as discovery and read-only verification interfaces. Application schemas, seed data, and writes belong in reproducible setup/actions created through the OpenServerless MCP, never in direct service-MCP repair calls.",
		"  Run the deterministic React MCP react_validate after frontend mutations. Agentic React is optional selection context, not source validation.",
		"  The existing ops ide devel watcher is the sole owner of live action deployment. Never run ops ide deploy or start another ops ide devel process.",
		"  After one or more successful action_new creations, finish the coherent action/wiring/source batch and call trustant_runtime_redeploy exactly once before watcher status, the action checker, or HTTP checks. This invokes the same safe redeploy workflow as the Trustant UI without racing the watcher.",
		"  After redeploy, call trustant_runtime_status to read the managed watcher evidence, then run the action checker once and perform real HTTP checks. In managed live mode the checker validates source contracts without using sibling ZIP freshness.",
		"  Never inspect, search, stat, or poll packages/**/*.zip. Do not infer watcher state from archive paths, process searches, repeated checker calls, or longer timeouts.",
		"  Use the local development URL for verification and the browser-visible URL only for external verification; do not infer another host.",
		"  Application .env and .env.production files are immutable agent boundaries. Never read, create, edit, import, synchronize, or regenerate them. Only the user may change application environment values through the Trustant configuration interface; report a missing value without attempting to create it.",
		"  For authenticated application pages, create all endpoints first and call the OpenServerless auth_setup tool once with the complete token, protected/session, and logout endpoint sets. It atomically adds Redis wiring; use opaque random session tokens with an expiry, build every key from ctx.REDIS_PREFIX, validate the Redis session on every protected request, and delete it on logout. Never use JWT or an application secret as the session foundation.",
		"  Never create or edit generated packages/<package>/<action>/__main__.py wrappers or packages/**/*.zip artifacts. Use the exposed OpenServerless action and connector tools; never invent commands such as ops ide action invoke.",
		"  Never create a Python virtualenv or environment (venv, virtualenv, uv, poetry, pipenv, conda), never install packages, and never create or edit requirements*.txt or pyproject.toml. Python actions may import only the standard library and these runtime libraries: " +
			pythonRuntimeLibraries().join(", ") +
			" (import names: bs4, yaml, dateutil, Crypto, dotenv, psycopg). Anything else (e.g. JWT, Pillow, scikit-learn) must be implemented in code; never add a requirement.",
		"  Execute available bounded checks yourself instead of delegating shell commands to the user.",
		"</trustant_runtime>",
	].join("\n");
}

function redactWatcherLog(value: string): string {
	return value
		.replace(
			/\b(authorization|api[_-]?key|token|password|secret)\b(\s*[:=]\s*)([^\s,;]+)/gi,
			"$1$2[REDACTED]",
		)
		.replace(
			/([a-z][a-z0-9+.-]*:\/\/[^:\s/@]+:)[^@\s/]+@/gi,
			"$1[REDACTED]@",
		)
		.replace(
			/(\b[A-Z][A-Z0-9_]*(?:SECRET|TOKEN|PASSWORD|API_KEY)\b)(\s*[:=]\s*)([^\s,;]+)/g,
			"$1$2[REDACTED]",
		)
		.replace(
			/(\s(?:-p|--param)\s+[A-Z][A-Z0-9_]*(?:SECRET|TOKEN|PASSWORD|API_KEY)\s+)(?:"[^"]*"|'[^']*'|[^\s]+)/g,
			"$1[REDACTED]",
		);
}

const UNICODE_SPACES = /[\u00A0\u2000-\u200A\u202F\u205F\u3000]/g;

/**
 * Rewrite a file-tool path the way Pi does before it opens the file.
 *
 * WHY: Pi drops a leading `@` and expands `~` and `file://`, so checking the
 * path as written let `@.env` or `~/other/file` pass while Pi opened the
 * protected file. Keep in step with normalizePath() in Pi's utils/paths.
 */
function piToolPath(path: string): string {
	let value = path.replace(UNICODE_SPACES, " ");
	if (value.startsWith("@")) {
		value = value.slice(1);
	}
	if (value === "~") {
		return homedir();
	}
	if (value.startsWith("~/")) {
		return join(homedir(), value.slice(2));
	}
	if (value.startsWith("file://")) {
		try {
			return fileURLToPath(value);
		} catch {
			// Pi rejects the same URL itself.
		}
	}
	return value;
}

function isSecretPath(
	path: string,
	workspace: string,
	privateMcpConfig?: string,
): boolean {
	const absolute = resolve(workspace, piToolPath(path));
	const secretConfig =
		privateMcpConfig === undefined
			? []
			: [resolve(privateMcpConfig), realTarget(resolve(privateMcpConfig))];
	const matches = (candidate: string): boolean => {
		const name = basename(candidate);
		return (
			secretConfig.includes(candidate) ||
			name === ".env" ||
			name.startsWith(".env.") ||
			candidate.includes(`${sep}.trustant${sep}secrets${sep}`)
		);
	};
	// WHY: a symlink with an innocent name (or in an innocent directory)
	// pointing at `.env` or the secrets directory passed the check by name.
	return matches(absolute) || matches(realTarget(absolute));
}

/** The real path of `path`, or of its directory when it does not exist yet. */
function realTarget(path: string): string {
	try {
		return realpathSync.native(path);
	} catch {
		try {
			return join(realpathSync.native(dirname(path)), basename(path));
		} catch {
			return path;
		}
	}
}

/**
 * Block every direct application env access and every MCP operation that can
 * synthesize a value without the user-facing Trustant configuration flow.
 *
 * WHY: a captured long run printed APP_SECRET after Pi inspected `.env`.
 * The environment editor is also the sole configuration owner, so prompt
 * guidance alone cannot protect credentials or prevent configuration drift.
 */
export function managedSecretAccessBlockReason(
	toolName: string,
	input: Record<string, unknown>,
	workspace: string,
	knownServers: string[] = [],
	privateMcpConfig?: string,
): string | undefined {
	if (
		(toolName === "read" || toolName === "write" || toolName === "edit") &&
		typeof input.path === "string" &&
		isSecretPath(input.path, workspace, privateMcpConfig)
	) {
		return "Trustant blocked direct application env access. Only the user may change .env values through the Trustant configuration interface; report the missing variable without reading or modifying the file.";
	}
	if (
		(toolName === "bash" || toolName === "shell") &&
		typeof input.command === "string" &&
		/(?:^|[\s"'\/])\.env(?:\.[A-Za-z0-9_-]+)?(?:$|[\s"'\/])/m.test(
			input.command,
		)
	) {
		return "Trustant blocked shell access to an application env file. Only the user may change environment values through the Trustant configuration interface.";
	}
	if (
		(toolName === "bash" || toolName === "shell") &&
		typeof input.command === "string" &&
		((privateMcpConfig !== undefined &&
			input.command.includes(privateMcpConfig)) ||
			/TRUSTANT_(?:RUNTIME|MCP)_CONFIG|\.config\/trustant\/runtime\/[^\s"']*mcp\.json/i.test(
				input.command,
			))
	) {
		return "Trustant blocked access to host-private MCP configuration. Use the managed MCP tools and credential-free server list; never inspect or launch their private process configuration.";
	}
	if (
		(toolName === "bash" || toolName === "shell") &&
		typeof input.command === "string" &&
		/(?:^|[;&|]\s*|\b(?:exec|env|timeout|command)\s+)(?:trustant-mcp-launch|trustant-react-mcp|openserverless-mcp|postgres-mcp|redis-mcp-server|mcp-server-milvus|mongodb-mcp-server|mcp-s3)\b/m.test(
			input.command,
		)
	) {
		return "Trustant blocked direct startup of a managed MCP server. Use the host-selected MCP tools so lifecycle, ordering, reconnection, and credential injection remain managed.";
	}
	// WHY: pi-mcp-adapter 7 adds gateway actions to the `mcp` proxy tool, such as
	// installing a server from a URL. Trustant owns the MCP server set, so any
	// action, endpoint URL, or install target is refused instead of being read as
	// harmless status.
	if (
		toolName === "mcp" &&
		["action", "url", "target"].some(
			(key) =>
				typeof input[key] === "string" && input[key].trim().length > 0,
		)
	) {
		return "Trustant blocked an MCP gateway action. MCP servers are host-managed; use mcp({connect:\"<name>\"}) and the exact tools it returns.";
	}
	const invocation = managedMcpInvocation(toolName, input, knownServers);
	if (
		invocation?.mode === "call" &&
		invocation.server === "openserverless" &&
		invocation.tool === "secret_ensure"
	) {
		return "Trustant blocked automatic environment-secret creation. Application env values are user-managed in the Trustant configuration interface; use Redis-backed opaque sessions for page authentication.";
	}
	return undefined;
}

function managedTargetPath(
	path: string,
	workspace: string,
	workingDirectory: string,
): string {
	return resolve(workingDirectory, piToolPath(path));
}

/**
 * Reject edits to OpenServerless-generated action wrappers and deploy archives.
 *
 * WHY: the trulongrun3 session rewrote generated `__main__.py` files and then
 * polled sibling ZIPs. That bypassed connector ownership and left actions with
 * inconsistent Redis bindings even though their business modules looked valid.
 */
export function managedGeneratedArtifactBlockReason(
	toolName: string,
	input: Record<string, unknown>,
	workspace: string,
	workingDirectory = workspace,
): string | undefined {
	if (toolName !== "write" && toolName !== "edit") {
		return undefined;
	}
	const requestedPath = input.path;
	if (typeof requestedPath !== "string" || !requestedPath.trim()) {
		return undefined;
	}
	const target = managedTargetPath(
		requestedPath,
		workspace,
		workingDirectory,
	);
	if (!pathIsWithin(workspace, target)) {
		return undefined;
	}
	const parts = relative(workspace, target).split(sep);
	if (parts[0] !== "packages") {
		return undefined;
	}
	if (basename(target) === "__main__.py" || target.endsWith(".zip")) {
		return "Trustant blocked a write to an OpenServerless-generated wrapper or deploy artifact. Create actions and add Redis/service wiring with the exposed OpenServerless MCP tools (use auth_setup for the complete authentication endpoint set), then edit only the generated business module.";
	}
	if (
		existsSync(workspace) &&
		target.endsWith(".py") &&
		parts.length >= 4 &&
		!existsSync(join(workspace, parts[0], parts[1], parts[2], "__main__.py"))
	) {
		return "Trustant blocked creation of a business module before its OpenServerless action scaffold exists. Call the discovered OpenServerless action_new tool first, then edit only the business module it generated.";
	}
	return undefined;
}

const SERVICE_MCP_MUTATIONS: Record<string, RegExp> = {
	postgres:
		/(?:^|_)(?:execute_sql|create|alter|drop|truncate|insert|update|delete|grant|revoke)(?:_|$)/,
	redis:
		/(?:^|_)(?:set|delete|del|hset|hdel|lpush|rpush|sadd|srem|zadd|zrem|expire|persist|rename|flush|incr|decr)(?:_|$)/,
	// No mongodb entry: the host no longer generates a MongoDB MCP server
	// (trustant#230). Direct `mongodb-mcp-server`/`mongosh` launches stay blocked
	// below as defense in depth for workbenches created by older builds.
	s3: /(?:^|_)(?:put|upload|delete|copy|create)(?:_|$)/,
	milvus:
		/(?:^|_)(?:insert|upsert|delete|create|drop|load|release|compact|flush)(?:_|$)/,
};

/**
 * Keep service MCPs diagnostic during application generation.
 *
 * WHY: trulongrun3 used `postgres_execute_sql` to patch the live database.
 * That made the current run appear healthier while a clean app still lacked
 * the schema/seed action needed to reproduce the state.
 */
export function managedServiceMcpMutationBlockReason(
	toolName: string,
	input: Record<string, unknown>,
	knownServers: string[] = [],
): string | undefined {
	const invocation = managedMcpInvocation(
		toolName,
		input,
		knownServers,
	);
	if (
		invocation?.mode !== "call" ||
		!invocation.server ||
		!invocation.tool
	) {
		return undefined;
	}
	const server = invocation.server;
	const mutation = SERVICE_MCP_MUTATIONS[server];
	if (!mutation) {
		return undefined;
	}
	if (!mutation.test(invocation.tool)) {
		return undefined;
	}
	return `Trustant blocked the mutating ${server} MCP tool '${invocation.tool}' during application generation. Put schema and seed changes in an idempotent setup action and application writes in OpenServerless actions; service MCPs remain available for read-only verification.`;
}

/**
 * The OpenServerless Python 3.12 action runtime's requirements.txt, vendored
 * verbatim beside this file (setup.sh installs both together). Source — refresh
 * this copy and mcp/requirements.txt together:
 * https://raw.githubusercontent.com/trustable-ai/openserverless-runtimes/refs/heads/0.9.0/runtime/python/v3.12/requirements.txt
 */
export const PYTHON_RUNTIME_REQUIREMENTS_FILE = "requirements.txt";

/**
 * PEP 503 names of every pinned distribution in a pip-compile output. Direct
 * and transitive entries are all importable in the runtime, so all count.
 */
export function parsePythonRuntimeRequirements(text: string): string[] {
	const names = new Set<string>();
	for (const raw of text.split("\n")) {
		const line = raw.trim();
		if (!line || line.startsWith("#") || line.startsWith("-")) {
			continue;
		}
		const name = normalizePythonRequirement(line);
		if (name) {
			names.add(name);
		}
	}
	return [...names].sort();
}

function extensionDirectory(): string {
	// WHY: Pi loads this file as .ts (import.meta.url is set), while the TruACP
	// server bundles it as CJS for a few constants and never calls this.
	const url = (import.meta as { url?: string }).url;
	if (typeof url === "string" && url.startsWith("file:")) {
		return dirname(fileURLToPath(url));
	}
	if (typeof __dirname === "string") {
		return __dirname;
	}
	throw new Error("Trustant cannot locate the runtime extension directory.");
}

let pythonRuntimeLibrariesCache: readonly string[] | undefined;

/**
 * Libraries the action runtime ships, read once from the vendored file. A
 * missing or empty file throws: an unguarded "everything allowed" fallback
 * would silently reintroduce the problem this policy exists for.
 */
export function pythonRuntimeLibraries(
	path = join(extensionDirectory(), PYTHON_RUNTIME_REQUIREMENTS_FILE),
): readonly string[] {
	if (pythonRuntimeLibrariesCache) {
		return pythonRuntimeLibrariesCache;
	}
	const libraries = parsePythonRuntimeRequirements(readFileSync(path, "utf8"));
	if (libraries.length === 0) {
		throw new Error(`Trustant Python runtime requirements are empty: ${path}`);
	}
	pythonRuntimeLibrariesCache = libraries;
	return libraries;
}

/** PEP 503 name of a requirement spec, without extras, markers or version. */
export function normalizePythonRequirement(spec: string): string {
	const name = spec.trim().match(/^[A-Za-z0-9][A-Za-z0-9._-]*/)?.[0] ?? "";
	return name.toLowerCase().replace(/[-_.]+/g, "-");
}

const PYTHON_ENVIRONMENT_ADVICE =
	"Actions run on the OpenServerless Python runtime, which already ships every allowed library; use only those (see the trustant_runtime system prompt) and implement anything else in code with the standard library.";

const PYTHON_ENVIRONMENT_COMMAND =
	/(?:^|[;&|(]\s*)(?:sudo\s+)?(?:(?:python3?(?:\.\d+)?|py)\s+-m\s+(?:venv|virtualenv|pip\s+install)\b|virtualenv\b|uv\s+(?:venv|sync|add|pip|init)\b|pip3?\s+install\b|poetry\b|pipenv\b|pdm\b|(?:conda|mamba|micromamba)\s+(?:create|install|env)\b)/i;

const PYTHON_ENVIRONMENT_FILE =
	/(?:^|\/)(?:requirements[^/]*\.txt|pyproject\.toml|Pipfile(?:\.lock)?|setup\.py|setup\.cfg|poetry\.lock|uv\.lock)$/;

const PYTHON_ENVIRONMENT_DIR = /(?:^|\/)(?:\.venv|venv|site-packages)(?:\/|$)/;

/**
 * Forbid local Python environments and libraries outside the action runtime.
 *
 * WHY: Pi repeatedly created virtualenvs and requirements files despite the
 * AGENTS.md rule. They are never used at runtime (actions build server-side),
 * and a library the runtime does not ship fails only after deploy.
 */
export function managedPythonEnvironmentBlockReason(
	toolName: string,
	input: Record<string, unknown>,
	knownServers: string[] = [],
): string | undefined {
	if (toolName === "bash" || toolName === "shell") {
		const command = input.command;
		if (typeof command !== "string") {
			return undefined;
		}
		if (PYTHON_ENVIRONMENT_COMMAND.test(command)) {
			return `Trustant blocked creating a Python environment or installing packages. Never create a virtualenv or install libraries. ${PYTHON_ENVIRONMENT_ADVICE}`;
		}
		if (
			/(?:>{1,2}|\btee\b|\bcp\b|\bmv\b|\btouch\b|\bmkdir\b)[^\n;&|]*(?:requirements[^\s/]*\.txt|(?:^|[\s/])\.?venv(?:\/|\s|$))/i.test(
				command,
			)
		) {
			return `Trustant blocked writing a requirements file or virtualenv directory. ${PYTHON_ENVIRONMENT_ADVICE}`;
		}
		return undefined;
	}
	if (toolName === "write" || toolName === "edit") {
		const path =
			typeof input.path === "string" ? piToolPath(input.path) : undefined;
		if (
			path !== undefined &&
			(PYTHON_ENVIRONMENT_FILE.test(path) || PYTHON_ENVIRONMENT_DIR.test(path))
		) {
			return `Trustant blocked a write to Python dependency metadata or a virtualenv (${path}). ${PYTHON_ENVIRONMENT_ADVICE}`;
		}
		return undefined;
	}
	const invocation = managedMcpInvocation(toolName, input, knownServers);
	if (
		invocation?.mode !== "call" ||
		invocation.server !== "openserverless" ||
		invocation.tool !== "action_requirements"
	) {
		return undefined;
	}
	const library = invocation.args.library;
	const name =
		typeof library === "string" ? normalizePythonRequirement(library) : "";
	if (name && pythonRuntimeLibraries().includes(name)) {
		return undefined;
	}
	return `Trustant blocked adding the Python library '${String(library ?? "")}': it is not shipped by the action runtime and new requirements are not allowed. ${PYTHON_ENVIRONMENT_ADVICE}`;
}

export function readTrustantRuntimeStatus(
	workbench: TrustantRuntimeWorkbench,
	requestedLines = 80,
): {
	app: string;
	watcher: "ops ide devel";
	updatedAt: string;
	lines: string[];
} {
	const lines = Math.max(1, Math.min(200, Math.trunc(requestedLines)));
	const info = statSync(workbench.watcherLog);
	const content = redactWatcherLog(
		readFileSync(workbench.watcherLog, "utf8"),
	);
	return {
		app: workbench.app,
		watcher: "ops ide devel",
		updatedAt: info.mtime.toISOString(),
		lines: content.split(/\r?\n/).slice(-lines),
	};
}

/** Drop redirections that cannot create a file: `2>&1`, `>&2`, `>/dev/null`. */
function withoutHarmlessRedirects(command: string): string {
	return command.replace(
		/(?:\b[12]|&)?>{1,2}\s*(?:\/dev\/null|&[12])(?=[\s;&|]|$)/g,
		" ",
	);
}

// Only commands without any option that writes a file or runs another program
// (so not sort, uniq, find, sed, awk, xargs or rg).
const READ_ONLY_SHELL_COMMAND =
	/^(?:cat|echo|printf|ls|head|tail|grep|wc|cut|tr|nl|stat|cd|pwd|true)(?:\s|$)/;

/**
 * Recognize a one-line command made only of plain readers such as
 * `cat src/App.tsx | head`. Anything not understood counts as not read-only, so
 * the source-mutation check still applies to it.
 */
function isReadOnlyShellCommand(command: string): boolean {
	if (/[\r\n`]|\$\(|\$['"]/.test(command)) {
		return false;
	}
	const unquoted = withoutHarmlessRedirects(
		command.replace(/'[^']*'|"(?:[^"\\]|\\.)*"/g, "Q"),
	);
	if (/[\\'"<>(){}]/.test(unquoted)) {
		return false;
	}
	return unquoted
		.split(/&&|\|\||[;|&]/)
		.map((segment) => segment.trim())
		.filter(Boolean)
		.every((segment) => READ_ONLY_SHELL_COMMAND.test(segment));
}

/**
 * Return a deterministic managed-runtime rejection for deployment commands.
 *
 * WHY: `ops ide devel` packages and deploys action changes continuously. A
 * concurrent `ops ide deploy` races that watcher, can leave two deploy tasks
 * waiting on the same artifacts, and previously sent Pi into timeout/retry
 * loops. Read-only searches that merely mention the command remain allowed.
 */
export function managedShellCommandBlockReason(
	toolName: string,
	input: Record<string, unknown>,
): string | undefined {
	if (toolName !== "bash" && toolName !== "shell") {
		return undefined;
	}
	const command = input.command;
	if (typeof command !== "string" || !command.trim()) {
		return undefined;
	}
	// WHY: ZIPs are derived watcher state, not an application-facing contract.
	// Direct archive inspection caused Pi to turn one deployment failure into
	// repeated ls/find/test polling instead of reading the canonical log.
	if (
		/(?:^|[/"'\s])packages(?:\/|\s)/i.test(command) &&
		/(?:\.zip\b|\*\.zip\b)/i.test(command)
	) {
		return "Trustant blocked direct inspection or mutation of watcher-owned packages/**/*.zip artifacts. Read trustant_runtime_status, run check_openserverless_actions.sh once for source-contract validation, and verify the real HTTP endpoint.";
	}
	// WHY: these commands mutate the managed VM or bypass connector-owned
	// scaffolding. Long runs previously used them to repair only the current
	// instance, leaving a clean checkout broken.
	if (
		/(?:^|[;&|]\s*)(?:timeout\s+\S+\s+)?(?:wsk|ops)\s+action\b/i.test(
			command,
		)
	) {
		return "Trustant blocked direct action administration. Discover and use the OpenServerless MCP action tools so generated wrappers, bindings, and source remain reproducible.";
	}
	if (
		/(?:^|[;&|]\s*)(?:timeout\s+\S+\s+)?(?:psql|redis-cli|mongosh|mongo|minio|mc|milvus_cli)\b/i.test(
			command,
		)
	) {
		return "Trustant blocked a direct service CLI. Service MCPs are read-only verification interfaces; implement schema, seed, and application writes in reproducible OpenServerless setup/actions.";
	}
	if (
		/(?:^|[;&|]\s*)(?:sudo\s+)?(?:apt(?:-get)?\s+install|pip3?\s+install|uv\s+pip\s+install|npm\s+install\s+-g)\b/i.test(
			command,
		)
	) {
		return "Trustant blocked an ad-hoc dependency installation. Frontend dependencies belong in package.json; Python actions use only the libraries the action runtime ships. Do not mutate the managed VM.";
	}
	if (
		/(?:generate_wrappers?\.py|__main__\.py)/i.test(command) ||
		/\b(?:rm\s+-[^\n;]*r[^\n;]*|mkdir|touch|cp|mv)\b[^\n;]*\bpackages\//i.test(
			command,
		)
	) {
		return "Trustant blocked manual OpenServerless scaffolding or generated-wrapper manipulation. Create the action with the OpenServerless MCP, then edit only its generated business module.";
	}
	if (
		!isReadOnlyShellCommand(command) &&
		/(?:\b(?:sed\s+-i|perl\s+-pi|tee)\b|(?:^|[;&|]\s*)(?:cat|printf|echo)\b|>{1,2})[^\n]*(?:packages|src)\//i.test(
			withoutHarmlessRedirects(command),
		)
	) {
		return "Trustant blocked a shell-based source mutation. Use the typed write/edit tools so workbench boundaries, generated artifacts, frontend validation, and semantic progress are enforced.";
	}
	if (/\bgit\s+(?:checkout|restore|reset|clean)\b/i.test(command)) {
		return "Trustant blocked a destructive Git recovery command. Inspect the current diff and repair only the intended files without discarding application work.";
	}
	const managedCommand =
		/^(?:timeout\s+\S+\s+)?(?:env\s+(?:[^\s=]+=\S*\s+)*)?(?:command\s+)?ops\s+ide\s+(deploy|devel)\b/;
	const blocked = command
		.split(/&&|\|\||;|\||\r?\n/)
		.map((segment) => segment.trim())
		.find((segment) => managedCommand.test(segment));
	if (!blocked) {
		return undefined;
	}
	return "Trustant blocked a manual ops ide deploy/devel command because the existing managed ops ide devel watcher owns live action deployment. Read trustant_runtime_status, run check_openserverless_actions.sh once and perform HTTP checks; do not retry with a longer timeout.";
}

export function managedCheckerCommandBlockReason(
	command: string,
	checkerAlreadyRan: boolean,
): string | undefined {
	if (!/\bcheck_openserverless_actions\.sh\b/.test(command)) {
		return undefined;
	}
	// WHY: output truncation hid the first actionable watcher/checker error in
	// the captured long run and made a failed check appear inconclusive.
	if (/\|\||\|\s*(?:head|tail)\b/.test(command)) {
		return "Trustant blocked a masked action checker command. Run timeout 60 check_openserverless_actions.sh . once without ||, head, or tail so the complete source-contract result remains visible.";
	}
	if (checkerAlreadyRan) {
		return "Trustant blocked a repeated action checker call without a relevant source or OpenServerless wiring change. Read trustant_runtime_status and verify the real HTTP endpoint; rerun the checker only after a new mutation.";
	}
	return undefined;
}

export function isManagedActionMutation(
	toolName: string,
	input: Record<string, unknown>,
	knownServers: string[] = [],
): boolean {
	if (toolName === "write" || toolName === "edit") {
		return true;
	}
	const invocation = managedMcpInvocation(
		toolName,
		input,
		knownServers,
	);
	if (
		invocation?.mode !== "call" ||
		invocation.server !== "openserverless"
	) {
		return false;
	}
	const tool = invocation.tool;
	return (
		typeof tool === "string" &&
		/^(?:action_new|action_requirements|action_add_|secret_(?:ensure|bind|unbind)|auth_setup)/.test(
			tool,
		)
	);
}

function stableValue(value: unknown): string {
	if (Array.isArray(value)) {
		return `[${value.map(stableValue).join(",")}]`;
	}
	if (value && typeof value === "object") {
		return `{${Object.entries(value as Record<string, unknown>)
			.sort(([left], [right]) => left.localeCompare(right))
			.map(([key, entry]) => `${JSON.stringify(key)}:${stableValue(entry)}`)
			.join(",")}}`;
	}
	return JSON.stringify(value);
}

function semanticShellStrategy(command: string): string {
	const normalized = command
		.toLowerCase()
		.replace(/\btimeout\s+\d+(?:\.\d+)?/g, "timeout")
		.replace(/\s+/g, " ")
		.trim();
	if (/\bcheck_openserverless_actions\.sh\b/.test(normalized)) {
		return "checker";
	}
	if (/\bcurl\b/.test(normalized)) {
		const endpoint =
			normalized.match(/https?:\/\/[^\s"'|;&]+/)?.[0] ?? normalized;
		return `http:${endpoint}`;
	}
	return normalized;
}

export function managedAttemptSignature(
	toolName: string,
	input: Record<string, unknown>,
	knownServers: string[] = [],
): string {
	const invocation = managedMcpInvocation(
		toolName,
		input,
		knownServers,
	);
	if (invocation?.mode === "call") {
		return `mcp:${invocation.server ?? "unknown"}:${invocation.tool ?? "unknown"}:${stableValue(invocation.args)}`;
	}
	if (
		(toolName === "bash" || toolName === "shell") &&
		typeof input.command === "string"
	) {
		return `shell:${semanticShellStrategy(input.command)}`;
	}
	if (
		(toolName === "write" || toolName === "edit" || toolName === "read") &&
		typeof input.path === "string"
	) {
		return `${toolName}:${input.path}`;
	}
	return `${toolName}:${stableValue(input)}`;
}

function nonEmptyFailureValue(value: unknown): boolean {
	if (value === false) {
		return true;
	}
	if (typeof value === "string") {
		return Boolean(value.trim());
	}
	if (Array.isArray(value)) {
		return value.length > 0;
	}
	return value !== undefined && value !== null;
}

function detailsReportFailure(value: unknown): boolean {
	if (!value || typeof value !== "object" || Array.isArray(value)) {
		return false;
	}
	const record = value as Record<string, unknown>;
	if (
		("error" in record && nonEmptyFailureValue(record.error)) ||
		record.ok === false ||
		record.success === false ||
		record.connected === false
	) {
		return true;
	}
	return Object.values(record).some((entry) => detailsReportFailure(entry));
}

export function managedToolResultFailed(event: ToolResultEvent): boolean {
	if (event.isError || detailsReportFailure(event.details)) {
		return true;
	}
	// WHY: the text of a successful read is the file itself. A log or source line
	// starting with "error" is not a failure; Pi sets isError when a read fails.
	if (event.toolName === "read") {
		return false;
	}
	const text = event.content
		.filter((part) => part.type === "text")
		.map((part) => part.text ?? "")
		.join("\n");
	return /(?:^|\n)\s*(?:error|failed|failure|traceback)\b|(?:connection refused|access denied|permission denied)/i.test(
		text,
	);
}

export class ManagedSemanticCircuit {
	private revision = 0;
	private readonly failures = new Map<
		string,
		{ failures: number; revision: number }
	>();

	resetForUserTurn(): void {
		this.failures.clear();
	}

	blockReason(signature: string): string | undefined {
		const state = this.failures.get(signature);
		if (
			!state ||
			state.revision !== this.revision ||
			state.failures < 3
		) {
			return undefined;
		}
		return "Trustant stopped a repeated no-progress strategy after three semantically equivalent failures. Read the concrete MCP/watcher evidence, change the hypothesis or inputs, and make a relevant source/wiring change before trying again.";
	}

	recordFailure(signature: string): void {
		const previous = this.failures.get(signature);
		this.failures.set(signature, {
			failures:
				previous?.revision === this.revision
					? previous.failures + 1
					: 1,
			revision: this.revision,
		});
	}

	recordSuccess(signature: string, mutation: boolean): void {
		this.failures.delete(signature);
		if (!mutation) {
			return;
		}
		this.revision += 1;
		this.failures.clear();
	}
}

/**
 * Block an MCP tool call until its own server has been discovered.
 *
 * WHY (issue #75): gating every write/edit/bash and every tool on discovery of
 * all required servers cost one model round-trip per server (6-9 on a typical
 * workbench) before any work, and each blocked call added a re-plan; slow
 * models sat "reasoning" for minutes. Discovery only protects tool names and
 * schemas, so it is enforced per server, right where those schemas are used.
 */
export function managedBootstrapBlockReason(
	toolName: string,
	input: Record<string, unknown>,
	listedServers: ReadonlySet<string>,
	requiredServers: string[],
): string | undefined {
	const invocation = managedMcpInvocation(
		toolName,
		input,
		requiredServers,
	);
	// An unrecognized server is left to the adapter, which rejects it itself.
	if (
		invocation?.mode !== "call" ||
		!invocation.server ||
		!requiredServers.includes(invocation.server) ||
		listedServers.has(invocation.server)
	) {
		return undefined;
	}
	const server = JSON.stringify(invocation.server);
	return `Trustant blocked this ${invocation.server} tool call until the server is discovered. Call mcp({connect:${server}}) or mcp({server:${server}}) once and use its exact returned tool schemas.`;
}

/**
 * Apply only successful adapter discovery evidence to the per-server gate.
 *
 * WHY: a `connect` proves the proxy reaches the server and refreshes its tool
 * metadata; a `server` listing returns its cached schemas. Either is enough
 * to use that server's tools, while a failed attempt must unlock nothing.
 */
export function recordManagedMcpBootstrapResult(
	invocation: ManagedMcpInvocation | undefined,
	succeeded: boolean,
	listedServers: Set<string>,
): void {
	if (
		succeeded &&
		(invocation?.mode === "list" || invocation?.mode === "connect") &&
		invocation.server
	) {
		listedServers.add(invocation.server);
	}
}

function toolResultText(event: ToolResultEvent): string {
	return event.content
		.filter((part) => part.type === "text")
		.map((part) => part.text ?? "")
		.join("\n");
}

export function managedActionWasCreated(
	invocation: ManagedMcpInvocation | undefined,
	event: ToolResultEvent,
): boolean {
	return (
		invocation?.mode === "call" &&
		invocation.server === "openserverless" &&
		invocation.tool === "action_new" &&
		/(?:^|\n)Created endpoint at\b/.test(toolResultText(event))
	);
}

export function managedRedeployVerificationBlockReason(
	toolName: string,
	input: Record<string, unknown>,
	redeployRequired: boolean,
	knownServers: string[] = [],
): string | undefined {
	if (!redeployRequired || toolName === "trustant_runtime_redeploy") {
		return undefined;
	}
	const invocation = managedMcpInvocation(toolName, input, knownServers);
	const command =
		(toolName === "bash" || toolName === "shell") &&
		typeof input.command === "string"
			? input.command
			: "";
	const verification =
		toolName === "trustant_runtime_status" ||
		(invocation?.mode === "call" &&
			(invocation.server === "browser" ||
				(invocation.server === "openserverless" &&
					invocation.tool === "action_invoke"))) ||
		/\b(?:check_openserverless_actions\.sh|curl|wget)\b/.test(command);
	if (!verification) {
		return undefined;
	}
	return "Trustant requires one safe redeploy after the latest successful action_new batch. Finish the coherent action/wiring/source changes, then call trustant_runtime_redeploy before watcher status, checker, HTTP, or browser verification.";
}

interface TrustantRedeployEvent {
	event: string;
	data: string;
}

export function parseTrustantRedeployEvents(
	body: string,
): TrustantRedeployEvent[] {
	const events: TrustantRedeployEvent[] = [];
	let event = "";
	let data: string[] = [];
	const flush = () => {
		if (event || data.length > 0) {
			events.push({ event: event || "message", data: data.join("\n") });
		}
		event = "";
		data = [];
	};
	for (const line of `${body}\n`.split(/\r?\n/)) {
		if (line === "") {
			flush();
			continue;
		}
		if (line.startsWith("event:")) {
			event = line.slice("event:".length).trim();
		} else if (line.startsWith("data:")) {
			data.push(line.slice("data:".length).trimStart());
		}
	}
	return events;
}

// WHY: a real redeploy of a large app (ops ide deploy, then the watcher and the
// preview port) was measured at up to 180 s, the former hard limit, so slow runs
// failed after the host had already finished the work. TRUSTANT_REDEPLOY_TIMEOUT_MS
// overrides the default for slower machines.
const DEFAULT_REDEPLOY_TIMEOUT_MS = 600_000;

export function redeployTimeoutFromEnv(
	raw: string | undefined = process.env.TRUSTANT_REDEPLOY_TIMEOUT_MS,
): number {
	const value = Number(raw);
	return raw && Number.isFinite(value) && value > 0
		? value
		: DEFAULT_REDEPLOY_TIMEOUT_MS;
}

// Reads the event stream as it arrives so a timeout can say which step was
// running. Responses without a stream body fall back to reading the whole text.
async function readRedeployBody(
	response: Response,
	onStatus: (status: string) => void,
): Promise<string> {
	const reader = response.body?.getReader?.();
	if (!reader) return response.text();
	const decoder = new TextDecoder();
	let text = "";
	let reported = "";
	for (;;) {
		const { done, value } = await reader.read();
		if (done) break;
		text += decoder.decode(value, { stream: true });
		// Only whole events: a chunk can end in the middle of a status line.
		const complete = text.slice(0, text.lastIndexOf("\n\n") + 2);
		const last = parseTrustantRedeployEvents(complete)
			.filter((entry) => entry.event === "status")
			.pop();
		if (last && last.data !== reported) {
			reported = last.data;
			onStatus(last.data);
		}
	}
	return text + decoder.decode();
}

export async function requestTrustantRedeploy(
	app: string,
	fetchImpl: TrustantRedeployFetch = fetch,
	timeoutMs = redeployTimeoutFromEnv(),
	internalToken: string | undefined = process.env.TRUSTANT_INTERNAL_TOKEN,
	onStatus?: (status: string) => void,
): Promise<TrustantRedeployResult> {
	const url = new URL("http://127.0.0.1:8910/api/redeploy");
	url.searchParams.set("name", app);
	const controller = new AbortController();
	const timeout = setTimeout(() => controller.abort(), timeoutMs);
	let lastStatus = "";
	try {
		let response: Response;
		try {
			// WHY: this call has no browser session. The server accepts a loopback
			// GET /api/redeploy that carries the per-installation internal token
			// and serves it directly, without the IP-to-nip.io redirect and without
			// the session/CSRF check (spec/authentication.md).
			response = await fetchImpl(url, {
				headers: {
					Accept: "text/event-stream",
					...(internalToken
						? { "X-Trustant-Internal": internalToken }
						: {}),
				},
				redirect: "manual",
				signal: controller.signal,
			});
		} catch (error) {
			const detail =
				error instanceof Error ? error.message : String(error);
			throw new Error(`Trustant redeploy request failed: ${detail}`);
		}
		if (response.status >= 300 && response.status < 400) {
			throw new Error(
				`Trustant redeploy was redirected (HTTP ${response.status}) instead of served: the server does not recognise the internal credential. Relaunch the app from Trustant so it receives a current one.`,
			);
		}
		if (response.status === 401 || response.status === 403) {
			throw new Error(
				`Trustant redeploy was refused (HTTP ${response.status}): the internal credential is ${internalToken ? "not accepted" : "missing"}. Relaunch the app from Trustant so it receives a current one.`,
			);
		}
		if (!response.ok) {
			throw new Error(
				`Trustant redeploy returned HTTP ${response.status} ${response.statusText}`.trim(),
			);
		}
		const events = parseTrustantRedeployEvents(
			await readRedeployBody(response, (status) => {
				lastStatus = status;
				onStatus?.(status);
			}),
		);
		const failure = events.find((entry) => entry.event === "error");
		if (failure) {
			throw new Error(
				`Trustant redeploy failed: ${failure.data || "missing error detail"}`,
			);
		}
		const done = [...events]
			.reverse()
			.find((entry) => entry.event === "done");
		if (!done) {
			throw new Error(
				"Trustant redeploy ended without a completion event",
			);
		}
		return { app, actionList: done.data };
	} catch (error) {
		if (controller.signal.aborted) {
			throw new Error(
				`Trustant redeploy timed out after ${timeoutMs}ms${lastStatus ? ` (last step: ${lastStatus})` : ""}`,
			);
		}
		throw error;
	} finally {
		clearTimeout(timeout);
	}
}

export function authRedisBindingBlockReason(
	invocation: ManagedMcpInvocation | undefined,
): string | undefined {
	if (
		invocation?.mode !== "call" ||
		invocation.server !== "openserverless" ||
		invocation.tool !== "action_add_redis"
	) {
		return undefined;
	}
	const endpoint = Object.values(invocation.args)
		.filter((value) => typeof value === "string")
		.join(" ")
		// Keep the word border of camelCase names such as `whoIsMe`.
		.replace(/([a-z0-9])([A-Z])/g, "$1-$2")
		.toLowerCase();
	// `me` must be a word of its own: v1/game, v1/home and v1/resume are not
	// authentication endpoints.
	if (
		!/(?:auth|login|logout|session|register|signup|(?:^|[^a-z0-9]|get|fetch)me)\b/.test(
			endpoint,
		)
	) {
		return undefined;
	}
	return "Trustant blocked piecemeal Redis binding for authentication endpoints. Create the complete endpoint set first, then call the discovered OpenServerless auth_setup tool once with all token, protected/session, and logout endpoints.";
}

interface BeforeProviderRequestEvent {
	payload: unknown;
}

/** Toolbar Thinking values; the server writes one of these to TRUSTANT_THINK_FILE. */
export const TRUSTANT_THINKING_VALUES = [
	"none",
	"true",
	"false",
	"low",
	"medium",
	"high",
] as const;
export type TrustantThinking = (typeof TRUSTANT_THINKING_VALUES)[number];
export const DEFAULT_TRUSTANT_THINKING: TrustantThinking = "true";

/**
 * Read the Thinking value chosen in the TruACP toolbar. Re-read on every
 * request so a toolbar change applies to the next provider call without a Pi
 * restart. Missing, unreadable, or invalid state means the default.
 */
export function readTrustantThinking(
	path: string | undefined = process.env.TRUSTANT_THINK_FILE,
): TrustantThinking {
	if (!path) return DEFAULT_TRUSTANT_THINKING;
	try {
		const raw = JSON.parse(readFileSync(path, "utf8")) as { think?: unknown };
		return (TRUSTANT_THINKING_VALUES as readonly unknown[]).includes(raw.think)
			? (raw.think as TrustantThinking)
			: DEFAULT_TRUSTANT_THINKING;
	} catch {
		return DEFAULT_TRUSTANT_THINKING;
	}
}

/**
 * Apply the Thinking value to an OpenAI chat-completions payload.
 *
 * WHY: Pi talks the OpenAI API to every provider, where only the standard
 * `reasoning_effort` field is honoured (Ollama's `/v1` ignores `think`). GLM on
 * Ollama intermittently returns tool calls as raw text while thinking is on, so
 * the user needs a way to send `reasoning_effort: "none"`. `true` keeps what Pi
 * computed; `none` guarantees the field is absent. Returns undefined when the
 * payload is left untouched.
 */
export function applyTrustantThinking(
	payload: unknown,
	thinking: TrustantThinking,
): Record<string, unknown> | undefined {
	if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
		return undefined;
	}
	const record = payload as Record<string, unknown>;
	// Only chat-completions payloads carry `messages`; leave other APIs alone.
	if (!Array.isArray(record.messages)) return undefined;
	if (thinking === "true") return undefined;
	const next = { ...record };
	if (thinking === "none") {
		if (!("reasoning_effort" in next)) return undefined;
		delete next.reasoning_effort;
		return next;
	}
	next.reasoning_effort = thinking === "false" ? "none" : thinking;
	return next;
}

export default function trustantRuntimeExtension(
	pi: TrustantExtensionApi,
): void {
	// Throwing during extension load is deliberate: managed Pi must never fall
	// back to an unguarded session when the host contract is unavailable.
	const manifest = loadTrustantRuntimeManifest();
	pythonRuntimeLibraries();
	let checkerRanSinceMutation = false;
	let reactValidationRequired = false;
	let redeployRequired = false;
	const listedMcpServers = new Set<string>();
	const pendingAttempts = new Map<string, PendingToolAttempt>();
	const semanticCircuit = new ManagedSemanticCircuit();
	let repeatedStreamAborted = false;

	pi.registerTool({
		name: "trustant_runtime_status",
		label: "Trustant runtime status",
		description:
			"Read the authoritative, redacted tail of the Trustant-managed ops ide devel watcher log for the current application.",
		promptSnippet:
			"Read managed ops ide devel state and recent redacted watcher output.",
		promptGuidelines: [
			"Use this before diagnosing action packaging/deployment or declaring the managed watcher stale.",
		],
		// WHY: the extension is installed outside Pi's npm package tree. Keep
		// its TypeBox-compatible JSON schema self-contained so loading it never
		// relies on package resolution from the Trustant installation path.
		parameters: {
			type: "object",
			properties: {
				lines: {
					type: "integer",
					minimum: 1,
					maximum: 200,
					description: "Number of recent watcher log lines to return",
				},
			},
			additionalProperties: false,
		},
		async execute(_toolCallId, params) {
			const current = loadTrustantRuntimeManifest();
			const status = readTrustantRuntimeStatus(current, params.lines);
			return {
				content: [
					{
						type: "text",
						text: JSON.stringify(status, null, 2),
					},
				],
				details: status,
			};
		},
	});

	pi.registerTool({
		name: "trustant_runtime_redeploy",
		label: "Trustant redeploy",
		description:
			"Safely stop the managed watcher, deploy all current actions, and restart the watcher through the same Trustant workflow used by the UI Redeploy action.",
		promptSnippet:
			"Redeploy the current coherent action batch through the Trustant host.",
		promptGuidelines: [
			"Call once after one or more action_new creations and after finishing their coherent wiring/source batch.",
			"Do not replace this tool with ops ide deploy or another ops ide devel process.",
		],
		parameters: {
			type: "object",
			properties: {},
			additionalProperties: false,
		},
		async execute(_toolCallId, _params, _signal, onUpdate) {
			const current = loadTrustantRuntimeManifest();
			// WHY: a redeploy takes minutes and its deploy step is silent, so the
			// step in progress is the only sign of life the user can see.
			const result = await requestTrustantRedeploy(
				current.app,
				undefined,
				undefined,
				undefined,
				(status) =>
					onUpdate?.({
						content: [{ type: "text", text: `Redeploy: ${status}` }],
						details: { ok: false, inProgress: true, step: status },
					}),
			);
			return {
				content: [
					{
						type: "text",
						text: `Trustant redeploy completed for ${result.app}.\n${result.actionList}`,
					},
				],
				details: {
					ok: true,
					app: result.app,
					actionList: result.actionList,
				},
			};
		},
	});

	pi.on("project_trust", (event) => managedProjectTrustDecision(event.cwd));

	pi.on("before_provider_request", (event) =>
		applyTrustantThinking(event.payload, readTrustantThinking()),
	);

	pi.on("before_agent_start", async (event, ctx) => {
		const current = loadTrustantRuntimeManifest(ctx.cwd);
		// WHY: keep capability discovery for this managed runtime, but let a new
		// user turn intentionally replace a failed strategy.
		semanticCircuit.resetForUserTurn();
		pendingAttempts.clear();
		return {
			systemPrompt: `${event.systemPrompt}\n\n${trustantRuntimeSystemPrompt(current)}`,
		};
	});

	pi.on("message_start", (event) => {
		if (event.message.role === "assistant") {
			repeatedStreamAborted = false;
		}
	});

	pi.on("message_update", (event, ctx) => {
		if (
			repeatedStreamAborted ||
			event.message.role !== "assistant" ||
			event.assistantMessageEvent.type !== "text_delta"
		) {
			return;
		}
		if (managedRepeatedStreamTextDetected(event.message)) {
			repeatedStreamAborted = true;
			// Upstream Pi routes this extension action to the active RPC abort
			// handler. It cancels the current provider run without invalidating
			// the durable session or imposing any budget on later turns.
			ctx.abort();
		}
	});

	pi.on("message_end", (event) => {
		if (!repeatedStreamAborted || event.message.role !== "assistant") {
			return undefined;
		}
		repeatedStreamAborted = false;
		return {
			message: {
				...event.message,
				stopReason: "error",
				errorMessage: MANAGED_REPEATED_STREAM_ERROR,
			},
		};
	});

	pi.on("tool_call", async (event, ctx) => {
		const current = loadTrustantRuntimeManifest(ctx.cwd);
		// Only approved calls that are still running are in pendingAttempts.
		const namespacedBlockReason = managedNamespacedMcpBlockReason(
			event.toolName,
			event.parentToolCallId === undefined
				? undefined
				: pendingAttempts.get(event.parentToolCallId)?.invocation,
		);
		if (namespacedBlockReason) {
			return { block: true, reason: namespacedBlockReason };
		}
		const invocation = managedMcpInvocation(
			event.toolName,
			event.input,
			current.requiredMcpServers,
		);
		const secretBlockReason = managedSecretAccessBlockReason(
			event.toolName,
			event.input,
			current.workspace,
			current.requiredMcpServers,
			current.mcpConfig,
		);
		if (secretBlockReason) {
			return { block: true, reason: secretBlockReason };
		}
		const unclearServerBlockReason =
			managedUnclearMcpServerBlockReason(invocation);
		if (unclearServerBlockReason) {
			return { block: true, reason: unclearServerBlockReason };
		}
		const bootstrapBlockReason = managedBootstrapBlockReason(
			event.toolName,
			event.input,
			listedMcpServers,
			current.requiredMcpServers,
		);
		if (bootstrapBlockReason) {
			return { block: true, reason: bootstrapBlockReason };
		}
		const redeployBlockReason =
			managedRedeployVerificationBlockReason(
				event.toolName,
				event.input,
				redeployRequired,
				current.requiredMcpServers,
			);
		if (redeployBlockReason) {
			return { block: true, reason: redeployBlockReason };
		}
		const generatedArtifactBlockReason =
			managedGeneratedArtifactBlockReason(
				event.toolName,
				event.input,
				current.workspace,
				ctx.cwd,
			);
		if (generatedArtifactBlockReason) {
			return { block: true, reason: generatedArtifactBlockReason };
		}
		const serviceMutationBlockReason =
			managedServiceMcpMutationBlockReason(
				event.toolName,
				event.input,
				current.requiredMcpServers,
			);
		if (serviceMutationBlockReason) {
			return { block: true, reason: serviceMutationBlockReason };
		}
		const pythonEnvironmentBlockReason =
			managedPythonEnvironmentBlockReason(
				event.toolName,
				event.input,
				current.requiredMcpServers,
			);
		if (pythonEnvironmentBlockReason) {
			return { block: true, reason: pythonEnvironmentBlockReason };
		}
		const authBlockReason = authRedisBindingBlockReason(invocation);
		if (authBlockReason) {
			return { block: true, reason: authBlockReason };
		}
		const shellBlockReason = managedShellCommandBlockReason(
			event.toolName,
			event.input,
		);
		if (shellBlockReason) {
			return { block: true, reason: shellBlockReason };
		}
		if (
			(event.toolName === "bash" || event.toolName === "shell") &&
			typeof event.input.command === "string"
		) {
			const checkerBlockReason = managedCheckerCommandBlockReason(
				event.input.command,
				checkerRanSinceMutation,
			);
			if (checkerBlockReason) {
				return { block: true, reason: checkerBlockReason };
			}
		}
		const signature = managedAttemptSignature(
			event.toolName,
			event.input,
			current.requiredMcpServers,
		);
		const circuitBlockReason = semanticCircuit.blockReason(signature);
		if (circuitBlockReason) {
			return {
				block: true,
				reason: circuitBlockReason,
			};
		}
		let frontendMutation = false;
		if (event.toolName === "write" || event.toolName === "edit") {
			const requestedPath = event.input.path;
			if (typeof requestedPath !== "string" || !requestedPath.trim()) {
				return {
					block: true,
					reason: `Trustant runtime blocked ${event.toolName} without a valid path`,
				};
			}
			const absoluteTarget = managedTargetPath(
				requestedPath,
				current.workspace,
				ctx.cwd,
			);
			if (!pathIsWithin(current.workspace, absoluteTarget)) {
				return {
					block: true,
					reason: `Trustant runtime blocked a write outside the workbench: ${absoluteTarget}`,
				};
			}
			frontendMutation = pathIsWithin(
				join(current.workspace, "src"),
				absoluteTarget,
			);
		}
		pendingAttempts.set(event.toolCallId, {
			signature,
			mutation: isManagedActionMutation(
				event.toolName,
				event.input,
				current.requiredMcpServers,
			),
			frontendMutation,
			invocation,
			actionCreation:
				invocation?.mode === "call" &&
				invocation.server === "openserverless" &&
				invocation.tool === "action_new",
			redeploy: event.toolName === "trustant_runtime_redeploy",
			checker:
				(event.toolName === "bash" || event.toolName === "shell") &&
				typeof event.input.command === "string" &&
				/\bcheck_openserverless_actions\.sh\b/.test(
					event.input.command,
				),
			reactValidation:
				invocation?.mode === "call" &&
				invocation.server === "react" &&
				invocation.tool === "react_validate",
		});
		return undefined;
	});

	pi.on("tool_result", async (event) => {
		const attempt = pendingAttempts.get(event.toolCallId);
		pendingAttempts.delete(event.toolCallId);
		if (!attempt) {
			return undefined;
		}
		const failed = managedToolResultFailed(event);
		recordManagedMcpBootstrapResult(
			attempt.invocation,
			!failed,
			listedMcpServers,
		);
		if (failed) {
			semanticCircuit.recordFailure(attempt.signature);
			return undefined;
		}
		semanticCircuit.recordSuccess(attempt.signature, attempt.mutation);
		if (
			attempt.actionCreation &&
			managedActionWasCreated(attempt.invocation, event)
		) {
			redeployRequired = true;
		}
		if (attempt.redeploy) {
			redeployRequired = false;
		}
		if (attempt.checker) {
			checkerRanSinceMutation = true;
		}
		if (attempt.reactValidation) {
			reactValidationRequired = false;
		}
		if (attempt.mutation) {
			// WHY: only a successful source/wiring mutation is progress. A failed
			// call cannot reset the no-progress circuit or checker requirement.
			checkerRanSinceMutation = false;
			if (attempt.frontendMutation) {
				reactValidationRequired = true;
			}
		}
		return undefined;
	});

	// Keep the validated object live so a malformed load cannot be optimized
	// away and startup logs identify the selected app without exposing secrets.
	if (!manifest.app) {
		throw new Error("Trustant runtime selected no application");
	}
}
