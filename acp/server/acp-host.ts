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
 * Bridges the standalone config.json world to the portable ACP core.
 *
 * Builds the `AcpRuntimeConfig` (settings + secret resolver) and the per-agent
 * `AgentConfig` (command/args/env/cwd/apiKey) that `AcpClient` consumes, sourced
 * from config.json and process.env instead of Obsidian plugin settings + secret
 * storage.
 */
import type { AcpRuntimeConfig } from "../src/acp/acp-runtime";
import type { AgentConfig } from "../src/acp/acp-client";
import {
	type ConfigAgent,
	type StandaloneConfig,
	resolveProjectDir,
} from "./config-store";
import { PublicError } from "../src/utils/public-error";
import { resolveManagedPiRuntime } from "./managed-runtime";
import { globalPiExtensionPaths } from "./pi-extensions";
import {
	claudeAcpPath,
	claudeCliPath,
	isClaudeInstalled,
} from "./claude-install";

/**
 * Build the runtime the ACP layer needs from the loaded config.
 *
 * `resolveSecret(id)` treats the secret id as an environment variable name and
 * returns its value from process.env (populated from .env at server start),
 * matching the config.json `apiKeyEnvVar` convention.
 */
export function buildRuntime(
	config: StandaloneConfig,
	clientVersion: string,
): AcpRuntimeConfig {
	return {
		nodePath: config.nodePath,
		windowsWslMode: config.windows.wslMode,
		windowsWslDistribution: config.windows.wslDistribution,
		autoAllowPermissions: config.permissions.autoAllow,
		clientVersion,
		resolveSecret: (envVarName: string) => process.env[envVarName] ?? "",
	};
}

/**
 * Convert a config.json agent entry into an `AgentConfig` for spawning.
 *
 * The `apiKey` intent carries the env-var name in BOTH fields (secretId and
 * envVarName): `resolveSecret` reads process.env[secretId] and the resolved
 * value is injected under envVarName — which is the same name. Explicit `env`
 * entries are converted to a plain record and applied by AcpClient over
 * process.env.
 */
export function buildAgentConfig(
	agent: ConfigAgent,
	workingDirectory: string,
	thinkFile?: string,
): AgentConfig {
	const env: Record<string, string> = {};
	for (const { key, value } of agent.env) {
		env[key] = value;
	}

	const base: AgentConfig = {
		id: agent.id,
		displayName: agent.displayName,
		command: agent.command,
		args: [...agent.args],
		env,
		workingDirectory,
	};

	// Keep older copies of the built-in configuration on the installed pin.
	if (
		agent.id === "codex" &&
		agent.command === "npx" &&
		agent.args.length === 2 &&
		agent.args[0] === "-y" &&
		agent.args[1] === "@agentclientprotocol/codex-acp"
	) {
		base.command = "codex-acp";
		base.args = [];
	}

	if (agent.id === "claude") {
		// WHY: Claude Code is proprietary and is not shipped with Trustant. It
		// may only run from the on-demand install made after the user accepted
		// Anthropic's terms, so whatever config.json says (an older `npx -y`
		// entry would silently fetch an unpinned adapter) is overridden here.
		if (!isClaudeInstalled()) {
			throw new PublicError(
				"Claude Code is not installed. Select Claude Code again to review Anthropic's terms and install it.",
				409,
			);
		}
		base.command = claudeAcpPath();
		base.args = [];
		// Pin the adapter to the CLI installed next to it instead of the copy
		// bundled with its SDK dependency.
		base.env = { ...base.env, CLAUDE_CODE_EXECUTABLE: claudeCliPath() };
	}

	if (agent.apiKeyEnvVar) {
		base.apiKey = {
			secretId: agent.apiKeyEnvVar,
			envVarName: agent.apiKeyEnvVar,
		};
	}

	const managed = resolveManagedPiRuntime(workingDirectory);
	if (managed) {
		base.mcpServers = managed.mcpServers;
		base.redactionSecrets = managed.redactionSecrets;
		if (agent.id === "pi") {
			// WHY: only the server can turn the host-owned manifest into the
			// typed piLaunch contract. The browser and config.json cannot supply
			// extension paths or relax the selected workbench.
			base.piLaunch = {
				version: 1,
				workbench: managed.workbench.workspace,
				// The managed extension first: its checks run before the others.
				extensionPaths: [
					managed.extensionPath,
					...globalPiExtensionPaths(env.PI_CODING_AGENT_DIR || undefined),
				],
				mcpProjectServers: "allow",
			};
			// Pi's adapter consumes the credential-free .mcp.json. It receives
			// only the safe manifest path so trustant-mcp-launch can resolve
			// host-owned credentials without exposing them to project files.
			base.env = {
				...base.env,
				TRUSTANT_MANAGED_RUNTIME: "1",
				TRUSTANT_RUNTIME_CONFIG: managed.runtimeConfigPath,
				TRUSTANT_PI_EXTENSION_PATH: managed.extensionPath,
				// Read by the extension before every provider request, so the
				// toolbar Thinking selector applies without restarting Pi.
				...(thinkFile ? { TRUSTANT_THINK_FILE: thinkFile } : {}),
				// WHY: lets trustant_runtime_redeploy authenticate to the Trustant
				// server, which the assistant reaches without a browser session. Set
				// by the Trustant launcher; absent in standalone use.
				...(process.env.TRUSTANT_INTERNAL_TOKEN
					? { TRUSTANT_INTERNAL_TOKEN: process.env.TRUSTANT_INTERNAL_TOKEN }
					: {}),
			};
		}
	}

	return base;
}

/** Resolve the working directory an agent should be launched in. */
export function agentWorkingDirectory(config: StandaloneConfig): string {
	return resolveProjectDir(config);
}
