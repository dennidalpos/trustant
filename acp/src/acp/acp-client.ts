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
 *
 * Derived from obsidian-agent-client (Apache-2.0), Copyright 2025-2026 RAIT-09; modified by Nuvolaris Inc. (see legal/VENDORED.md).
 */

import { spawn, ChildProcess } from "child_process";
import * as acp from "@agentclientprotocol/sdk/unstable";
import { isAbsolute, relative, resolve } from "path";
import { Platform } from "../utils/platform-shim";

import type {
	InitializeResult,
	SessionConfigOption,
	SessionUpdate,
	ListSessionsResult,
	SessionResult,
} from "../types/session";
import type { PromptContent } from "../types/chat";
import type { ProcessError } from "../types/errors";
import { AcpTypeConverter } from "./type-converter";
import { TerminalManager } from "./terminal-handler";
import { PermissionManager } from "./permission-handler";
import { AcpHandler } from "./acp-handler";
import { getLogger, Logger } from "../utils/logger";
import { PublicError } from "../utils/public-error";
import type { AcpRuntimeConfig } from "./acp-runtime";
import {
	convertWindowsPathToWsl,
	getEnhancedWindowsEnv,
	prepareShellCommand,
	buildWslEnv,
} from "../utils/platform";
import { resolveNodeDirectory } from "../utils/paths";
import {
	extractStderrErrorHint,
	getSpawnErrorInfo,
	getCommandNotFoundSuggestion,
	isEmptyResponseError,
	isUserAbortedError,
} from "../utils/error-utils";

/**
 * Runtime configuration for launching an AI agent process.
 * Converted from BaseAgentSettings by toAgentConfig() in settings-service.
 */
export interface AgentConfig {
	id: string;
	displayName: string;
	command: string;
	args: string[];
	env?: Record<string, string>;
	workingDirectory: string;
	/**
	 * Optional API key injection intent.
	 * When present, AcpClient.initialize() resolves the secret value via the
	 * runtime's `resolveSecret(secretId)` and injects it into the spawn
	 * environment as `envVarName`. In the standalone client the secret id is an
	 * environment variable name. Custom agents typically don't set this (they
	 * use env vars directly).
	 */
	apiKey?: {
		/** Secret reference to look up at spawn time (env var name standalone) */
		secretId: string;
		/** Environment variable name to inject the resolved value into */
		envVarName: string;
	};
	/**
	 * Host-validated Pi launch contract for a Trustant-managed session.
	 *
	 * WHY: keeping policy paths out of browser/configured argv prevents an ACP
	 * request from injecting arbitrary Pi flags or escaping the selected
	 * workbench.
	 */
	piLaunch?: {
		version: 1;
		workbench: string;
		extensionPaths: string[];
		mcpProjectServers?: "allow";
	};
	/** Host-selected MCP servers passed over ACP to non-Pi agents. */
	mcpServers?: acp.McpServer[];
	/** Values removed from model-visible ACP/session output by the Node host. */
	redactionSecrets?: string[];
}

function pathIsWithin(root: string, target: string): boolean {
	const rel = relative(resolve(root), resolve(target));
	return rel === "" || (!rel.startsWith("..") && !isAbsolute(rel));
}

/**
 * Build the typed Pi session metadata from a host-validated AgentConfig.
 *
 * Exported for contract tests. Standalone Pi retains discovery-only behavior;
 * a managed config turns extension discovery off and names every extension in
 * separately typed paths accepted by the pinned pi-acp fork.
 */
export function buildPiSessionRequestMeta(
	config: AgentConfig | null,
	workingDirectory: string,
): Record<string, unknown> {
	if (config?.id !== "pi") return {};
	if (
		config.piLaunch &&
		!pathIsWithin(config.piLaunch.workbench, workingDirectory)
	) {
		throw new Error(
			`Trustant runtime blocked Pi session cwd outside the selected workbench: ${workingDirectory}`,
		);
	}
	return {
		_meta: {
			trustant: {
				piLaunch: {
					version: config.piLaunch?.version ?? 1,
					extensions: {
						// Discovery would also load the extensions of the project.
						discover: !config.piLaunch,
						paths: config.piLaunch?.extensionPaths ?? [],
					},
					skills: { discover: true },
						...(config.piLaunch?.mcpProjectServers
							? { mcpProjectServers: config.piLaunch.mcpProjectServers }
							: {}),
				},
			},
		},
	};
}

// Pi owns MCP through its pinned adapter and credential-free .mcp.json.
// Codex/Claude instead receive the same private host-selected servers through
// ACP session parameters, which keeps credentials out of project files and
// prevents agents from launching one-shot MCP processes manually.
export function buildSessionMcpServers(
	config: AgentConfig | null,
): acp.McpServer[] {
	if (!config || config.id === "pi") return [];
	return config.mcpServers ?? [];
}

/**
 * Result of polling terminal output.
 */
export interface TerminalOutputResult {
	output: string;
	truncated: boolean;
	exitStatus: {
		exitCode: number | null;
		signal: string | null;
	} | null;
}

/**
 * ACP client for agent communication and process lifecycle management.
 */
export class AcpClient {
	// Connection & process
	private connection: acp.ClientConnection | null = null;
	private agentProcess: ChildProcess | null = null;
	private currentConfig: AgentConfig | null = null;
	private isInitializedFlag = false;
	private currentAgentId: string | null = null;
	private currentSessionId: string | null = null;
	private sessionLoadsInFlight = 0;

	// Callbacks (none — all events flow through onSessionUpdate via AcpHandler)

	// Delegates
	private terminalManager: TerminalManager;
	private permissionManager: PermissionManager;
	private handler: AcpHandler;

	// Prompt state (reset per sendPrompt)
	private recentStderr = "";

	private logger: Logger;

	constructor(private runtime: AcpRuntimeConfig) {
		this.logger = getLogger();

		// Initialize managers
		this.terminalManager = new TerminalManager(runtime);
		this.permissionManager = new PermissionManager(
			{
				onSessionUpdate: (update) =>
					this.handler.emitSessionUpdate(update),
			},
			false, // autoAllow — updated in initialize()
		);

		// Initialize protocol handler
		this.handler = new AcpHandler(
			this.permissionManager,
			this.terminalManager,
			() => this.currentConfig?.workingDirectory ?? "",
			() => this.currentSessionId,
			this.logger,
			() => this.sessionLoadsInFlight > 0,
		);
	}

	/**
	 * Initialize connection to an AI agent.
	 * Spawns the agent process and establishes ACP connection.
	 */
	async initialize(config: AgentConfig): Promise<InitializeResult> {
		this.logger.log(
			"[AcpClient] Starting initialization with config:",
			this.getSafeConfigForLog(config),
		);
		this.logger.log(
			`[AcpClient] Current state - process: ${!!this.agentProcess}, PID: ${this.agentProcess?.pid}`,
		);

		// Clean up existing process if any (e.g., when switching agents)
		if (this.agentProcess) {
			this.killProcessTree();
		}

		// Clean up existing connection
		if (this.connection) {
			this.logger.log("[AcpClient] Cleaning up existing connection");
			this.connection = null;
		}

		this.currentConfig = config;

		// Update auto-allow permissions from plugin settings
		this.permissionManager.setAutoAllow(this.runtime.autoAllowPermissions);

		// Validate command
		if (!config.command || config.command.trim().length === 0) {
			throw new Error(
				`Command not configured for agent "${config.displayName}" (${config.id}). Please configure the agent command in settings.`,
			);
		}

		const command = config.command.trim();
		const args = config.args.length > 0 ? [...config.args] : [];

		this.logger.log(
			`[AcpClient] Active agent: ${config.displayName} (${config.id})`,
		);
		this.logger.log("[AcpClient] Command:", command);
		this.logger.log(
			"[AcpClient] Args:",
			args.length > 0 ? args.join(" ") : "(none)",
		);

		// Prepare environment variables
		const inheritedEnv: NodeJS.ProcessEnv = { ...process.env };
		// WHY: these variables point at host-owned policy/configuration. Codex
		// and Claude receive only the explicit MCP session contract; inheriting
		// the host paths would let ordinary agent shell commands bypass it.
		for (const name of [
			"TRUSTANT_RUNTIME_CONFIG",
			"TRUSTANT_PI_EXTENSION_PATH",
			// Redeploy credential: only Pi's managed extension receives it, through
			// the explicit agent env (acp-host.ts), never by inheritance.
			"TRUSTANT_INTERNAL_TOKEN",
			"TRUSTANT_MCP_CONFIG",
			"DATABASE_URI",
			"MDB_MCP_CONNECTION_STRING",
			// mongodb-mcp-server 3.x replacement of the variable above.
			"MDB_MCP_CONNECTION_STRINGS",
			"MONGODB_URI",
			"REDIS_PWD",
			"AWS_ACCESS_KEY_ID",
			"AWS_SECRET_ACCESS_KEY",
			"MILVUS_TOKEN",
		]) {
			delete inheritedEnv[name];
		}
		let baseEnv: NodeJS.ProcessEnv = {
			...inheritedEnv,
			...(config.env || {}),
		};

		// On Windows, enhance PATH with full system/user PATH from registry.
		// Electron apps launched from shortcuts don't inherit the full PATH,
		// which causes executables like python, node, etc. to not be found.
		if (Platform.isWin && !this.runtime.windowsWslMode) {
			baseEnv = getEnhancedWindowsEnv(baseEnv);
		}

		// Add Node.js directory to PATH only when nodePath is an explicit absolute path.
		// When nodePath is empty or a bare command name, the login shell handles it.
		const nodeDir = resolveNodeDirectory(this.runtime.nodePath);
		if (nodeDir) {
			const separator = Platform.isWin ? ";" : ":";
			baseEnv.PATH = baseEnv.PATH
				? `${nodeDir}${separator}${baseEnv.PATH}`
				: nodeDir;
			this.logger.log(
				"[AcpClient] Node.js directory added to PATH:",
				nodeDir,
			);
		}

		// Resolve API key secret just before spawn so the latest value is used.
		// Custom agents don't set config.apiKey and inject keys via env directly.
		if (config.apiKey) {
			const secretValue =
				this.runtime.resolveSecret(config.apiKey.secretId) ?? "";
			baseEnv[config.apiKey.envVarName] = secretValue;
		}

		// In WSL mode, forward the configured env var NAMES into WSL via WSLENV
		// (Windows env vars are otherwise invisible to the Linux agent process,
		// so the plugin's API key field would have no effect in WSL). Built-in
		// agents resolve the API key into baseEnv above — not into config.env —
		// so its var name must be added explicitly, or the key would never cross
		// into WSL. Must run AFTER the secret is injected into baseEnv. (#312)
		if (Platform.isWin && this.runtime.windowsWslMode) {
			const wslEnvNames = Object.keys(config.env || {});
			if (config.apiKey?.envVarName) {
				wslEnvNames.push(config.apiKey.envVarName);
			}
			baseEnv = buildWslEnv(baseEnv, wslEnvNames);
		}

		this.logger.log(
			"[AcpClient] Starting agent process in directory:",
			config.workingDirectory,
		);

		// Prepare command and args for spawning (platform-specific shell wrapping)
		const prepared = prepareShellCommand(
			command,
			args,
			config.workingDirectory,
			{
				wslMode: this.runtime.windowsWslMode,
				wslDistribution: this.runtime.windowsWslDistribution,
				nodeDir,
				alwaysEscape: true,
			},
		);
		const spawnCommand = prepared.command;
		const spawnArgs = prepared.args;
		const needsShell = prepared.needsShell;

		this.logger.log(
			"[AcpClient] Prepared spawn command:",
			spawnCommand,
			spawnArgs,
		);

		// Spawn the agent process
		// detached: true (Unix only) creates a new process group, allowing us to kill
		// the entire process tree (agent + child processes) with process.kill(-pid).
		// On Windows, detached: true opens a new console window, so we skip it
		// and use taskkill /T instead for tree kill.
		const agentProcess = spawn(spawnCommand, spawnArgs, {
			stdio: ["pipe", "pipe", "pipe"],
			env: baseEnv,
			cwd: config.workingDirectory,
			shell: needsShell,
			detached: !Platform.isWin,
		});
		this.agentProcess = agentProcess;

		const agentLabel = `${config.displayName} (${config.id})`;

		// Set up process event handlers
		agentProcess.on("spawn", () => {
			this.logger.log(
				`[AcpClient] ${agentLabel} process spawned successfully, PID:`,
				agentProcess.pid,
			);
		});

		agentProcess.on("error", (error) => {
			this.logger.error(
				`[AcpClient] ${agentLabel} process error:`,
				error,
			);

			const processError: ProcessError = {
				type: "spawn_failed",
				agentId: config.id,
				errorCode: (error as NodeJS.ErrnoException).code,
				originalError: error,
				...getSpawnErrorInfo(
					error,
					command,
					agentLabel,
					this.runtime.windowsWslMode,
				),
			};

			this.handler.emitSessionUpdate({
				type: "process_error",
				sessionId: this.currentSessionId ?? "",
				error: processError,
			});
		});

		agentProcess.on("exit", (code, signal) => {
			this.logger.log(
				`[AcpClient] ${agentLabel} process exited with code:`,
				code,
				"signal:",
				signal,
			);

			if (code === 127) {
				this.logger.error(`[AcpClient] Command not found: ${command}`);

				const processError: ProcessError = {
					type: "command_not_found",
					agentId: config.id,
					exitCode: code,
					title: "Command Not Found",
					message: `The command "${command}" could not be found. Please check the path configuration for ${agentLabel}.`,
					suggestion: getCommandNotFoundSuggestion(
						command,
						this.runtime.windowsWslMode,
					),
				};

				this.handler.emitSessionUpdate({
					type: "process_error",
					sessionId: this.currentSessionId ?? "",
					error: processError,
				});
			}
		});

		agentProcess.on("close", (code, signal) => {
			this.logger.log(
				`[AcpClient] ${agentLabel} process closed with code:`,
				code,
				"signal:",
				signal,
			);
		});

		agentProcess.stderr?.setEncoding("utf8");
		agentProcess.stderr?.on("data", (data) => {
			this.logger.log(`[AcpClient] ${agentLabel} stderr:`, data);
			// Keep a rolling window of recent stderr for error diagnostics
			this.recentStderr += data;
			if (this.recentStderr.length > 8192) {
				this.recentStderr = this.recentStderr.slice(-4096);
			}
		});

		// Create stream for ACP communication
		// stdio is configured as ["pipe", "pipe", "pipe"] so stdin/stdout are guaranteed to exist
		if (!agentProcess.stdin || !agentProcess.stdout) {
			throw new Error("Agent process stdin/stdout not available");
		}

		const stdin = agentProcess.stdin;
		const stdout = agentProcess.stdout;

		const input = new WritableStream<Uint8Array>({
			write(chunk: Uint8Array) {
				stdin.write(chunk);
			},
			close() {
				stdin.end();
			},
		});
		const output = new ReadableStream<Uint8Array>({
			start(controller) {
				stdout.on("data", (chunk: Uint8Array) => {
					controller.enqueue(chunk);
				});
				stdout.on("end", () => {
					controller.close();
				});
			},
		});

		this.logger.log(
			"[AcpClient] Using working directory:",
			config.workingDirectory,
		);

		const stream = acp.ndJsonStream(input, output);
		// Build the client app by registering handlers by ACP method name, then
		// hold the persistent connection. This is the same builder the deprecated
		// ClientSideConnection constructed internally (legacyClientApp), inlined.
		const app = acp
			.client({ name: "obsidian-agent-client" })
			.onNotification("session/update", (ctx) =>
				this.handler.sessionUpdate(ctx.params),
			)
			.onRequest("session/request_permission", (ctx) =>
				this.handler.requestPermission(ctx.params),
			)
			.onRequest("fs/read_text_file", (ctx) =>
				this.handler.readTextFile(ctx.params),
			)
			.onRequest("fs/write_text_file", (ctx) =>
				this.handler.writeTextFile(ctx.params),
			)
			.onRequest("terminal/create", (ctx) =>
				this.handler.createTerminal(ctx.params),
			)
			.onRequest("terminal/output", (ctx) =>
				this.handler.terminalOutput(ctx.params),
			)
			.onRequest("terminal/wait_for_exit", (ctx) =>
				this.handler.waitForTerminalExit(ctx.params),
			)
			.onRequest("terminal/kill", (ctx) =>
				this.handler.killTerminal(ctx.params),
			)
			.onRequest("terminal/release", (ctx) =>
				this.handler.releaseTerminal(ctx.params),
			);
		this.connection = app.connect(stream);

		try {
			this.logger.log("[AcpClient] Starting ACP initialization...");

			const initResult = await this.connection.agent.request(
				"initialize",
				{
					protocolVersion: acp.PROTOCOL_VERSION,
					clientCapabilities: {
						fs: {
							readTextFile: false,
							writeTextFile: false,
						},
						terminal: true,
					},
					clientInfo: {
						name: "obsidian-agent-client",
						title: "Agent Client for Obsidian",
						version: this.runtime.clientVersion,
					},
				},
			);

			this.logger.log(
				`[AcpClient] ✅ Connected to agent (protocol v${initResult.protocolVersion})`,
			);

			this.isInitializedFlag = true;
			this.currentAgentId = config.id;

			return AcpTypeConverter.toInitializeResult(initResult);
		} catch (error) {
			this.logger.error("[AcpClient] Initialization Error:", error);

			// Reset flags on failure
			this.isInitializedFlag = false;
			this.currentAgentId = null;

			throw error;
		}
	}

	private getSafeConfigForLog(config: AgentConfig): {
		id: string;
		displayName: string;
		command: string;
		args: string[];
		envKeys: string[];
		workingDirectory: string;
		apiKeyEnvVar?: string;
	} {
		return {
			id: config.id,
			displayName: config.displayName,
			command: config.command,
			args: [...config.args],
			envKeys: Object.keys(config.env || {}),
			workingDirectory: config.workingDirectory,
			// Log env var name only — never the secret ID or value
			apiKeyEnvVar: config.apiKey?.envVarName,
		};
	}

	/**
	 * Update the auto-allow permission setting on a live client.
	 * Called by the plugin when the setting changes at runtime.
	 */
	updateAutoAllow(autoAllow: boolean): void {
		this.permissionManager.setAutoAllow(autoAllow);
	}

	/**
	 * Versioned product extension passed only to the Pi adapter.
	 *
	 * WHY: Pi startup options must cross ACP as typed data rather than being
	 * concatenated into the configured command line. Other ACP agents never see
	 * this metadata and older pi-acp versions safely ignore it.
	 */
	private sessionRequestMeta(
		workingDirectory: string,
	): Record<string, unknown> {
		return buildPiSessionRequestMeta(this.currentConfig, workingDirectory);
	}

	/**
	 * Create a new chat session with the agent.
	 */
	async newSession(workingDirectory: string): Promise<SessionResult> {
		const connection = this.requireConnection();

		try {
			this.logger.log("[AcpClient] Creating new session...");

			const response = await connection.agent.request("session/new", {
				cwd: this.toSessionCwd(workingDirectory),
				mcpServers: buildSessionMcpServers(this.currentConfig),
				...this.sessionRequestMeta(workingDirectory),
			});

			this.logger.log(
				`[AcpClient] Created session: ${response.sessionId}`,
			);
			const result = AcpTypeConverter.toSessionResult(
				response.sessionId,
				response,
			);
			this.currentSessionId = result.sessionId;
			return result;
		} catch (error) {
			this.logger.error("[AcpClient] New Session Error:", error);
			throw error;
		}
	}

	/**
	 * Authenticate with the agent using a specific method.
	 */
	async authenticate(methodId: string): Promise<boolean> {
		const connection = this.requireConnection();

		try {
			await connection.agent.request("authenticate", { methodId });
			this.logger.log("[AcpClient] ✅ authenticate ok:", methodId);
			return true;
		} catch (error: unknown) {
			this.logger.error("[AcpClient] Authentication Error:", error);
			return false;
		}
	}

	/**
	 * Send a message to the agent in a specific session.
	 *
	 * Resolves with the agent's stop reason. Callers that only need completion
	 * can ignore it; template steps use it so a cancelled prompt is not marked
	 * run (trustant/trustant#315).
	 */
	async sendPrompt(
		sessionId: string,
		content: PromptContent[],
	): Promise<string> {
		const connection = this.requireConnection();

		this.handler.resetUpdateCount();
		this.recentStderr = "";

		try {
			// Convert domain PromptContent to ACP ContentBlock
			const acpContent = content.map((c) =>
				AcpTypeConverter.toAcpContentBlock(c),
			);

			this.logger.log(
				`[AcpClient] Sending prompt with ${content.length} content blocks`,
			);

			const promptResult = await connection.agent.request(
				"session/prompt",
				{
					sessionId: sessionId,
					prompt: acpContent,
				},
			);

			this.logger.log(
				`[AcpClient] Agent completed with: ${promptResult.stopReason}`,
			);

			// Detect silent failures: agent returned end_turn but sent no content.
			// Only surface an error when stderr contains a recognized error pattern
			// (e.g., missing API key). Some commands like /compact legitimately
			// return no session updates, so we avoid false positives.
			if (
				!this.handler.hasReceivedUpdates() &&
				promptResult.stopReason === "end_turn"
			) {
				// Allow pending stderr data events to flush before checking
				await new Promise((r) => setTimeout(r, 100));

				const stderrHint = extractStderrErrorHint(this.recentStderr);
				if (stderrHint) {
					this.logger.warn(
						"[AcpClient] Agent returned end_turn with no session updates — detected error in stderr",
					);
					throw new PublicError(
						`The agent returned an empty response. ${stderrHint}`,
						502,
					);
				} else {
					this.logger.log(
						"[AcpClient] Agent returned end_turn with no session updates (may be expected for some commands)",
					);
				}
			}
			return promptResult.stopReason;
		} catch (error: unknown) {
			// These stay non-fatal for the chat, but are reported as what they
			// are so a template step is not marked run.
			if (isUserAbortedError(error)) return "cancelled";
			if (isEmptyResponseError(error)) return "end_turn";
			this.logger.error("[AcpClient] Prompt Error:", error);
			throw error;
		}
	}

	/**
	 * Cancel the current operation in a session.
	 */
	async cancel(sessionId: string): Promise<void> {
		if (!this.connection) {
			this.cancelAllOperations();
			return;
		}
		try {
			this.logger.log(
				"[AcpClient] Sending session/cancel notification...",
			);
			await this.connection.agent.notify("session/cancel", { sessionId });
			this.logger.log(
				"[AcpClient] Cancellation request sent successfully",
			);
		} catch (error) {
			this.logger.warn("[AcpClient] Failed to send cancellation:", error);
		} finally {
			this.cancelAllOperations();
		}
	}

	/**
	 * Kill the agent process and its entire process tree.
	 * Uses process.kill(-pid) to send SIGTERM to the process group
	 * (requires detached: true on spawn). Falls back to regular kill.
	 * On Windows, uses taskkill /T for tree kill.
	 */
	private killProcessTree(): void {
		if (!this.agentProcess) return;

		const pid = this.agentProcess.pid;
		this.logger.log(`[AcpClient] Killing process tree (PID: ${pid})`);

		try {
			if (Platform.isWin && pid) {
				// Windows: taskkill /T kills the entire process tree
				spawn("taskkill", ["/PID", String(pid), "/T", "/F"], {
					stdio: "ignore",
				});
			} else if (pid) {
				// Unix: kill the entire process group (negative PID)
				// Requires detached: true on spawn to create a process group
				process.kill(-pid, "SIGTERM");
			} else {
				this.agentProcess.kill();
			}
		} catch {
			// Fallback: kill just the direct process
			try {
				this.agentProcess.kill();
			} catch {
				// Process may already be dead
			}
		}

		this.agentProcess = null;
	}

	/**
	 * Disconnect from the agent and clean up resources.
	 */
	disconnect(): Promise<void> {
		this.logger.log("[AcpClient] Disconnecting...");

		// Cancel all pending operations
		this.cancelAllOperations();

		// Kill the agent process tree
		this.killProcessTree();

		// Clear connection and config references
		this.connection = null;
		this.currentConfig = null;

		// Reset initialization state
		this.isInitializedFlag = false;
		this.currentAgentId = null;
		this.currentSessionId = null;

		this.logger.log("[AcpClient] Disconnected");
		return Promise.resolve();
	}

	/**
	 * Check if the agent connection is initialized and ready.
	 */
	isInitialized(): boolean {
		return (
			this.isInitializedFlag &&
			this.connection !== null &&
			this.agentProcess !== null
		);
	}

	/**
	 * Get the ID of the currently connected agent.
	 */
	getCurrentAgentId(): string | null {
		return this.currentAgentId;
	}

	/**
	 * Get the ID of the session currently owned by this client, if any.
	 * Used by hosts that route session-scoped requests to the right client.
	 */
	getCurrentSessionId(): string | null {
		return this.currentSessionId;
	}

	/**
	 * DEPRECATED: Use setSessionConfigOption instead.
	 */
	async setSessionMode(sessionId: string, modeId: string): Promise<void> {
		const connection = this.requireConnection();

		this.logger.log(
			`[AcpClient] Setting session mode to: ${modeId} for session: ${sessionId}`,
		);

		try {
			await connection.agent.request("session/set_mode", {
				sessionId,
				modeId,
			});
			this.logger.log(`[AcpClient] Session mode set to: ${modeId}`);
		} catch (error) {
			this.logger.error("[AcpClient] Failed to set session mode:", error);
			throw error;
		}
	}

	/**
	 * Set a session configuration option.
	 *
	 * Sends a config option change to the agent. The response contains the
	 * complete set of all config options with their current values, as changing
	 * one option may affect others.
	 */
	async setSessionConfigOption(
		sessionId: string,
		configId: string,
		value: string,
	): Promise<SessionConfigOption[]> {
		const connection = this.requireConnection();

		this.logger.log(
			`[AcpClient] Setting config option: ${configId}=${value} for session: ${sessionId}`,
		);

		try {
			const response = await connection.agent.request(
				"session/set_config_option",
				{
					sessionId,
					configId,
					value,
				},
			);
			this.logger.log(
				`[AcpClient] Config option set. Updated options:`,
				response.configOptions,
			);
			return AcpTypeConverter.toSessionConfigOptions(
				response.configOptions,
			);
		} catch (error) {
			this.logger.error(
				"[AcpClient] Failed to set config option:",
				error,
			);
			throw error;
		}
	}

	/**
	 * Register a callback to receive session updates from the agent.
	 *
	 * This unified callback receives all session update events:
	 * - agent_message_chunk: Text chunk from agent's response
	 * - agent_thought_chunk: Text chunk from agent's reasoning
	 * - tool_call: New tool call event
	 * - tool_call_update: Update to existing tool call
	 * - plan: Agent's task plan
	 * - available_commands_update: Slash commands changed
	 * - current_mode_update: Mode changed
	 */
	onSessionUpdate(callback: (update: SessionUpdate) => void): () => void {
		return this.handler.onSessionUpdate(callback);
	}

	/**
	 * Respond to a permission request from the agent.
	 */
	respondToPermission(requestId: string, optionId: string): Promise<void> {
		this.requireConnection();

		this.logger.log(
			"[AcpClient] Responding to permission request:",
			requestId,
			"with option:",
			optionId,
		);
		this.permissionManager.respond(requestId, optionId);
		return Promise.resolve();
	}

	// Helper methods

	/**
	 * Assert that the ACP connection is initialized and return it.
	 * @throws Error if connection is not available
	 */
	private requireConnection(): acp.ClientConnection {
		if (!this.connection) {
			throw new Error(
				"Connection not initialized. Call initialize() first.",
			);
		}
		return this.connection;
	}

	/**
	 * Convert working directory to WSL path if in WSL mode on Windows.
	 */
	private toSessionCwd(cwd: string): string {
		if (Platform.isWin && this.runtime.windowsWslMode) {
			return convertWindowsPathToWsl(cwd);
		}
		return cwd;
	}

	private cancelAllOperations(): void {
		this.permissionManager.cancelAll();
		this.terminalManager.killAllTerminals();
	}

	/**
	 * Get terminal output for UI rendering.
	 */
	getTerminalOutput(terminalId: string): Promise<TerminalOutputResult> {
		const result = this.terminalManager.getOutput(terminalId);
		if (!result) {
			throw new Error(`Terminal ${terminalId} not found`);
		}
		return Promise.resolve(result);
	}

	// ========================================================================
	// Session Management Methods
	// ========================================================================

	/**
	 * List available sessions (unstable).
	 *
	 * Only available if session.agentCapabilities.sessionCapabilities?.list is defined.
	 *
	 * @param cwd - Optional filter by working directory
	 * @param cursor - Pagination cursor from previous call
	 * @returns Promise resolving to sessions array and optional next cursor
	 */
	async listSessions(
		cwd?: string,
		cursor?: string,
	): Promise<ListSessionsResult> {
		const connection = this.requireConnection();

		try {
			this.logger.log("[AcpClient] Listing sessions...");

			const filterCwd = cwd ? this.toSessionCwd(cwd) : undefined;

			const response = await connection.agent.request("session/list", {
				cwd: filterCwd ?? null,
				cursor: cursor ?? null,
			});

			this.logger.log(
				`[AcpClient] Found ${response.sessions.length} sessions`,
			);

			return {
				sessions: response.sessions.map((s) => ({
					sessionId: s.sessionId,
					cwd: s.cwd,
					title: s.title ?? undefined,
					updatedAt: s.updatedAt ?? undefined,
				})),
				nextCursor: response.nextCursor ?? undefined,
			};
		} catch (error) {
			this.logger.error("[AcpClient] List Sessions Error:", error);
			throw error;
		}
	}

	/**
	 * Delete a persisted agent-owned session through standard ACP.
	 */
	async deleteSession(sessionId: string): Promise<void> {
		const connection = this.requireConnection();
		// WHY: the UI must create or load another session before deleting the
		// current one, otherwise its next prompt would target a removed Pi file.
		if (this.currentSessionId === sessionId) {
			throw new Error(
				"Cannot delete the active session. Start a new session first.",
			);
		}

		try {
			this.logger.log(`[AcpClient] Deleting session: ${sessionId}...`);
			// WHY: session/delete is still an optional ACP capability and the SDK
			// build used by the standalone runtime does not expose a generated
			// deleteSession() helper. The generic JSON-RPC request is the portable
			// protocol path, as it is for the other unstable session methods.
			await connection.agent.request("session/delete", { sessionId });
			this.logger.log(`[AcpClient] Session deleted: ${sessionId}`);
		} catch (error) {
			this.logger.error("[AcpClient] Delete Session Error:", error);
			throw error;
		}
	}

	/**
	 * Load a previous session with history replay (stable).
	 *
	 * Conversation history is received via onSessionUpdate callback
	 * as user_message_chunk, agent_message_chunk, tool_call, etc.
	 *
	 * @param sessionId - Session to load
	 * @param cwd - Working directory
	 * @returns Promise resolving to session result with modes and models
	 */
	async loadSession(sessionId: string, cwd: string): Promise<SessionResult> {
		const connection = this.requireConnection();

		// Set sessionId before await so replay updates pass the sessionId filter
		const previousSessionId = this.currentSessionId;
		this.currentSessionId = sessionId;
		this.sessionLoadsInFlight++;

		try {
			this.logger.log(`[AcpClient] Loading session: ${sessionId}...`);

			const response = await connection.agent.request("session/load", {
				sessionId,
				cwd: this.toSessionCwd(cwd),
				mcpServers: buildSessionMcpServers(this.currentConfig),
				...this.sessionRequestMeta(cwd),
			});

			this.logger.log(`[AcpClient] Session loaded: ${sessionId}`);
			const result = AcpTypeConverter.toSessionResult(
				sessionId,
				response,
			);
			this.currentSessionId = result.sessionId;
			return result;
		} catch (error) {
			this.restoreSessionId(sessionId, previousSessionId);
			this.logger.error("[AcpClient] Load Session Error:", error);
			throw error;
		} finally {
			this.sessionLoadsInFlight--;
		}
	}

	/**
	 * Go back to the session that was open before a failed load or resume.
	 *
	 * The client keeps using that session, and updates of any other id are
	 * filtered out, so its next replies would never be shown.
	 */
	private restoreSessionId(failed: string, previous: string | null): void {
		if (this.currentSessionId === failed) this.currentSessionId = previous;
	}

	/**
	 * Resume a session without history replay (unstable).
	 *
	 * Use when client manages its own history storage.
	 *
	 * @param sessionId - Session to resume
	 * @param cwd - Working directory
	 * @returns Promise resolving to session result with modes and models
	 */
	async resumeSession(
		sessionId: string,
		cwd: string,
	): Promise<SessionResult> {
		const connection = this.requireConnection();

		// Set sessionId before await so any updates pass the sessionId filter
		const previousSessionId = this.currentSessionId;
		this.currentSessionId = sessionId;

		try {
			this.logger.log(`[AcpClient] Resuming session: ${sessionId}...`);

			const response = await connection.agent.request("session/resume", {
				sessionId,
				cwd: this.toSessionCwd(cwd),
				mcpServers: buildSessionMcpServers(this.currentConfig),
				...this.sessionRequestMeta(cwd),
			});

			this.logger.log(`[AcpClient] Session resumed: ${sessionId}`);
			const result = AcpTypeConverter.toSessionResult(
				sessionId,
				response,
			);
			this.currentSessionId = result.sessionId;
			return result;
		} catch (error) {
			this.restoreSessionId(sessionId, previousSessionId);
			this.logger.error("[AcpClient] Resume Session Error:", error);
			throw error;
		}
	}

	/**
	 * Fork a session to create a new branch (unstable).
	 *
	 * Creates a new session with inherited context from the original.
	 *
	 * @param sessionId - Session to fork from
	 * @param cwd - Working directory
	 * @returns Promise resolving to session result with new sessionId
	 */
	async forkSession(sessionId: string, cwd: string): Promise<SessionResult> {
		const connection = this.requireConnection();

		try {
			this.logger.log(`[AcpClient] Forking session: ${sessionId}...`);

			const response = await connection.agent.request("session/fork", {
				sessionId,
				cwd: this.toSessionCwd(cwd),
				mcpServers: buildSessionMcpServers(this.currentConfig),
				...this.sessionRequestMeta(cwd),
			});

			this.logger.log(
				`[AcpClient] Session forked: ${sessionId} -> ${response.sessionId}`,
			);
			const result = AcpTypeConverter.toSessionResult(
				response.sessionId,
				response,
			);
			this.currentSessionId = result.sessionId;
			return result;
		} catch (error) {
			this.logger.error("[AcpClient] Fork Session Error:", error);
			throw error;
		}
	}
}
