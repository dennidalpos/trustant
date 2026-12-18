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
 * Lean standalone browser chat UI.
 *
 * Builds its view model from streamed session updates over the browser
 * transport. It renders agent selection, assistant text, thoughts, tool calls,
 * permission prompts, notebooks and the composer.
 */
import React, {
	useCallback,
	useEffect,
	useLayoutEffect,
	useMemo,
	useRef,
	useState,
} from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import type {
	SessionUpdate,
	SessionConfigOption,
	SessionInfo,
} from "../src/types/session";
import {
	AcpTransport,
	type AgentInfo,
	type SessionStreamStatus,
} from "./transport";
import { modelChoicesForAgent } from "./model-options";
import { copyText } from "./clipboard";
import {
	createPromptHistoryCursor,
	navigatePromptHistory,
} from "./prompt-history";
import {
	applyManagedSessionConfig,
	managedReasoningConfig,
	readReasoningPreference,
	writeReasoningPreference,
	readThinkingPreference,
	writeThinkingPreference,
	isPiThinking,
	PI_THINKING_VALUES,
	type ManagedReasoningEffort,
	type PiThinking,
} from "./session-config";
import type {
	NotebookIndexEntry,
	NotebookIndexResponse,
	NotebookNode,
	NotebookSessionState,
	TemplateFrontMatter,
} from "../src/types/notebook";
import type { NotebookRunResult } from "../src/services/notebook";
import {
	advanceNotebookSelection,
	dropEmptyAssistantOutput,
	EMPTY_TEMPLATE_FRONT_MATTER,
	insertAdHocNode,
	moveNotebookNode,
	notebookPromptsForSave,
	pinNotebookNode,
	notebookStepOutcome,
	removeNotebookNode,
	shouldContinueRunAll,
} from "../src/services/notebook";

/** The workbench working copy as the local/select routes return it. */
interface LocalTemplate {
	frontMatter: TemplateFrontMatter;
	prompts: string[];
}
import { NotebookPanel } from "./NotebookPanel";
import { NotebookNodeView } from "./NotebookNodeView";
import { ToolOutputDisclosure } from "./ToolOutputDisclosure";
import {
	classifyComposerSubmission,
	formatShellFailure,
	formatShellResult,
	READY_COMPOSER_PLACEHOLDER,
} from "./shell-command";
import { headerConnectionState } from "./connection-status";
import { isChatNearBottom } from "./chat-scroll";
import {
	dequeuePermission,
	enqueuePermission,
	type PendingPermission,
} from "./permission-queue";
import { HeaderActionButton } from "./HeaderActionButton";
import { Modal } from "./Modal";
import { toolStatusPresentation } from "./tool-status";
import {
	classifyProviderError,
	classifySendError,
	type ProviderNotice,
} from "./provider-error";
import {
	contextNotice,
	formatTurnProgress,
	slowTurnHint,
} from "./turn-progress";
import { mcpBlockNotice, silentTurnNotice } from "./turn-diagnostics";

// ---- view model -----------------------------------------------------------

interface UserTurn {
	kind: "user";
	id: string;
	text: string;
}
interface AssistantTurn {
	kind: "assistant";
	id: string;
	text: string;
	thoughts: string;
}
interface ToolTurn {
	kind: "tool";
	id: string; // toolCallId
	title: string;
	status: string;
}
interface ShellTurn {
	kind: "shell";
	id: string;
	text: string;
}
type Turn = UserTurn | AssistantTurn | ToolTurn | ShellTurn;

interface ActivityState {
	state: string;
	label: string;
	active: boolean;
	timestamp: string;
}

/**
 * OpenAI-compatible endpoint form (base URL + API key + model) for agents
 * configured through their own native config file: **pi** (models.json).
 * `agent` selects which. `pendingConnect` = opened during agent select
 * (connect after save).
 */
interface EndpointConfigModal {
	agent: "pi";
	baseUrl: string;
	apiKey: string;
	pendingConnect: boolean;
	saving: boolean;
}

/** codex device-auth prompt. `pendingConnect` = opened during agent select. */
interface CodexAuthModal {
	url: string;
	code: string;
	pendingConnect: boolean;
	checking: boolean;
}

/**
 * claude OAuth prompt: show the authorize URL, user pastes the returned code.
 * `pendingConnect` = opened during agent select.
 */
interface ClaudeAuthModal {
	url: string;
	code: string;
	pendingConnect: boolean;
	submitting: boolean;
}

/**
 * Claude Code license gate: Claude Code is not shipped with Trustant, so the
 * first selection shows Anthropic's Commercial Terms and installs it only
 * after the user ticks the acceptance box.
 */
interface ClaudeLicenseModal {
	termsUrl: string;
	specs: string[];
	accepted: boolean;
	installing: boolean;
}

// ---- component ------------------------------------------------------------

const transport = new AcpTransport("");
const MANAGED_PI_CONFIG_MESSAGE =
	"Pi is configured by Trustant. Return to the Trustant application list and use Configure to change the endpoint, API key, or model.";

function browserPreferenceStorage(): Storage | null {
	try {
		return window.localStorage;
	} catch {
		return null;
	}
}

let localId = 0;

function nextId(prefix: string): string {
	localId += 1;
	return `${prefix}-${Date.now()}-${localId}`;
}

/**
 * ACP adapters do not all emit the same runtime shape for optional tool
 * display metadata. Keep malformed metadata out of React and the notebook
 * sidecar without discarding the structural tool-call event.
 */
function toolDisplayText(
	value: unknown,
	fallback: string,
	max: number,
): string {
	if (typeof value !== "string" || value.trim() === "") return fallback;
	return value.slice(0, max);
}

function nodesFromPrompts(prompts: string[]): NotebookNode[] {
	return prompts.map((prompt) => ({
		id: nextId("notebook"),
		kind: "notebook",
		prompt,
		outputs: [],
	}));
}

export function ChatApp(): React.ReactElement {
	const [agents, setAgents] = useState<AgentInfo[]>([]);
	const [agentLoadState, setAgentLoadState] = useState<"loading" | "error" | "loaded">("loading");
	const [agentId, setAgentId] = useState<string>("");
	const [defaultAgentId, setDefaultAgentId] = useState<string>("");
	const [projectDir, setProjectDir] = useState<string>("");
	const [ready, setReady] = useState(false);
	const [busy, setBusy] = useState(false);
	const [running, setRunning] = useState(false);
	const [shellRunning, setShellRunning] = useState(false);
	const [stopping, setStopping] = useState(false);
	const [activity, setActivity] = useState<ActivityState | null>(null);
	// True between a "New session" click and the server's answer (1-2 s on a
	// warm pi). The old transcript is hidden at once and restored on failure:
	// a disabled button alone looked like an ignored click (#257).
	const [startingSession, setStartingSession] = useState(false);
	const [streamStatus, setStreamStatus] =
		useState<SessionStreamStatus>("live");
	const [elapsedSeconds, setElapsedSeconds] = useState(0);
	const [turnProgress, setTurnProgress] = useState("");
	const [contextUsage, setContextUsage] = useState<{
		sessionId: string;
		used: number;
		size: number;
	} | null>(null);
	const [error, setError] = useState<string | null>(null);
	// WHY: provider failures (Ollama session quota, unreachable host, bad key)
	// get their own actionable banner instead of the generic red error box,
	// which before showed nothing at all for a failed Pi turn (trustant#206).
	const [providerNotice, setProviderNotice] = useState<ProviderNotice | null>(
		null,
	);
	// A failed send is routed to the provider banner only when it is clearly
	// an auth/connection/quota problem; anything else stays a generic error.
	// Only stable state setters are used, so callers need no extra deps.
	function reportSendError(message: string): void {
		const notice = classifySendError(message);
		if (notice) setProviderNotice(notice);
		else setError(message);
	}
	const [turns, setTurns] = useState<Turn[]>([]);
	// Keep ACP text out of notebook state, which is saved to disk.
	const [liveToolText, setLiveToolText] = useState<ReadonlyMap<string, string>>(
		() => new Map(),
	);
	const [permissions, setPermissions] = useState<PendingPermission[]>([]);
	const permission = permissions[0] ?? null;
	const [input, setInput] = useState("");
	const [piManaged, setPiManaged] = useState<boolean | null>(null);
	const [piThinking, setPiThinkingState] = useState<PiThinking>(() =>
		readThinkingPreference(browserPreferenceStorage()),
	);
	const [historyOpen, setHistoryOpen] = useState(false);
	const [historyLoading, setHistoryLoading] = useState(false);
	const [sessions, setSessions] = useState<SessionInfo[]>([]);
	const [deleteCandidate, setDeleteCandidate] = useState<SessionInfo | null>(
		null,
	);
	const [deletingSessionId, setDeletingSessionId] = useState<string | null>(
		null,
	);
	const [historyError, setHistoryError] = useState<string | null>(null);
	const [notebookPanelOpen, setNotebookPanelOpen] = useState(false);
	const [notebookIndex, setNotebookIndex] =
		useState<NotebookIndexResponse | null>(null);
	const [notebook, setNotebook] = useState<NotebookSessionState | null>(null);
	const [notebookBusy, setNotebookBusy] = useState(false);
	const [editingNotebookNode, setEditingNotebookNode] = useState<string | null>(
		null,
	);
	const [movingNotebookNode, setMovingNotebookNode] = useState<string | null>(
		null,
	);
	// The node order captured when a move started, restored by Esc. A ref, not
	// state: it is never rendered, and re-rendering on capture would be wasted.
	const moveOriginRef = useRef<NotebookNode[] | null>(null);
	// The workbench working copy (template.md), or null when none exists.
	const [localTemplate, setLocalTemplate] = useState<LocalTemplate | null>(
		null,
	);
	// Set while "Run all" walks the remaining steps; cleared to stop the walk
	// after the current step when a run fails, the user stops, or the user
	// starts a new session.
	const runAllRef = useRef(false);
	// Mirrors runAllRef for rendering. The ref is what the loop reads between
	// awaits; this state is what makes the Stop button appear, since a ref
	// change does not re-render. Keep the two assigned together.
	const [runAllActive, setRunAllActive] = useState(false);
	// Set by stop() so the in-flight step knows its turn was cancelled rather
	// than completed: a cancelled ACP turn resolves successfully, so the send
	// path alone cannot tell the difference. Cleared when a step starts.
	const cancelRequestedRef = useRef(false);
	// True while a step's prompt is in flight. Guards re-entry within a single
	// render, which the `busy` state cannot do during a sequential run-all.
	const notebookRunningRef = useRef(false);
	// Messages, thoughts and tool calls streamed into the running step. A step
	// that returns with none did not run (trustant/trustant#315).
	const notebookContentUpdatesRef = useRef(0);
	// True while an ordinary chat prompt is in flight, so a WebSocket reconnect
	// knows whether a missed "idle" can be cleared.
	const chatPromptInFlightRef = useRef(false);

	// Session config options (model/mode/…) exposed by the agent after connect.
	const [configOptions, setConfigOptions] = useState<SessionConfigOption[]>(
		[],
	);

	// Gear config / auth popups.
	const [endpointCfg, setEndpointCfg] = useState<EndpointConfigModal | null>(
		null,
	);
	const [codexAuth, setCodexAuth] = useState<CodexAuthModal | null>(null);
	const [claudeAuth, setClaudeAuth] = useState<ClaudeAuthModal | null>(null);
	const [claudeLicense, setClaudeLicense] =
		useState<ClaudeLicenseModal | null>(null);

	const sessionRef = useRef<string | null>(null);
	const configReconcileRef = useRef(false);
	const activityStartedAtRef = useRef<number | null>(null);
	// Output received and time of the last update for the running turn, kept in
	// refs so streaming does not re-render; the elapsed timer publishes them.
	const turnReceivedCharsRef = useRef(0);
	const lastTurnUpdateAtRef = useRef(0);
	const scrollRef = useRef<HTMLDivElement>(null);
	const followOutputRef = useRef(true);
	const textareaRef = useRef<HTMLTextAreaElement>(null);
	const stopButtonRef = useRef<HTMLButtonElement>(null);
	const permissionRef = useRef<HTMLDivElement>(null);
	const permissionResponseRef = useRef<string | null>(null);
	const restoreComposerFocusRef = useRef(false);
	const promptHistoryRef = useRef(createPromptHistoryCursor());
	const connectionState = headerConnectionState(ready, busy);

	// The composer starts at one row and grows with its content (issue #186).
	// CSS cannot size a textarea to its content in every browser we support,
	// so the height is measured here; the 1- and 5-row bounds stay in
	// styles.css (min-/max-height), which caps the measured value. Keyed on
	// `input` so Send and prompt-history recall resize it too.
	useLayoutEffect(() => {
		const el = textareaRef.current;
		if (!el) return;
		el.style.height = "auto";
		el.style.height = `${el.scrollHeight + el.offsetHeight - el.clientHeight}px`;
	}, [input]);

	const userPrompts = useMemo(
		() =>
			turns
				.filter((turn): turn is UserTurn => turn.kind === "user")
				.map((turn) => turn.text)
				.filter((text) => text.trim() !== ""),
		[turns],
	);

	const resetPromptHistory = useCallback((draft = "") => {
		promptHistoryRef.current = createPromptHistoryCursor(draft);
	}, []);

	const handleComposerChange = useCallback(
		(value: string) => {
			// WHY: editing a recalled prompt starts a new draft. Continuing to
			// treat it as a historical entry would make the next arrow key jump
			// unpredictably and could discard what the user just changed.
			resetPromptHistory(value);
			setInput(value);
		},
		[resetPromptHistory],
	);
	const activeNotebookNodeRef = useRef<string | null>(null);
	// Mirrors activeNotebookNodeRef as state: the ref routes streamed output
	// without re-rendering, but the running node also has to be visible.
	const [runningNotebookNode, setRunningNotebookNode] = useState<string | null>(
		null,
	);
	const activeNotebookOutputRef = useRef<string | null>(null);
	// Mirrors `notebook` so the run-all loop reads the current prompts between
	// awaits without re-creating the callback on every state change.
	const notebookRef = useRef<NotebookSessionState | null>(null);
	notebookRef.current = notebook;

	// Load agent catalog. The server's defaultAgentId (pi by default) is
	// preselected and auto-connected below; the pull-down still lets the user
	// switch or fall back to the "Select agent" placeholder.
	const autoSelectedRef = useRef(false);
	// A failed catalog is distinct from an empty one and can be retried in place.
	const loadAgents = useCallback(async () => {
		setAgentLoadState("loading");
		try {
			const info = await transport.getAgents();
			setAgents(info.agents);
			setProjectDir(info.projectDir);
			setDefaultAgentId(info.defaultAgentId);
			setAgentLoadState("loaded");
		} catch {
			setAgentLoadState("error");
		}
	}, []);
	useEffect(() => {
		void loadAgents();
	}, [loadAgents]);

	function retryAgents() {
		// The catalog prompt can disappear while loading or auto-connecting.
		scrollRef.current?.focus();
		void loadAgents();
	}

	// Subscribe to the streamed updates once.
	useEffect(() => {
		return transport.onSessionUpdate(
			(u) => applyUpdate(u),
			(status) => {
				setStreamStatus(status);
				if (status === "reconnecting") {
					// A missed activity update can leave an obsolete attempt visible.
					setActivity((previous) =>
						previous?.state === "retrying" ? null : previous,
					);
				}
			},
		);
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, []);

	const handleChatScroll = useCallback(() => {
		const el = scrollRef.current;
		if (el) followOutputRef.current = isChatNearBottom(el);
	}, []);

	// Follow streamed output only while the reader remains near the bottom.
	// Scrolling upward pauses the follow mode until they return there.
	useEffect(() => {
		const el = scrollRef.current;
		if (el && followOutputRef.current) el.scrollTop = el.scrollHeight;
	}, [turns, permission, notebook]);

	const permissionRequestId = permission?.requestId;
	useLayoutEffect(() => {
		// A permission blocks the turn. Focus its label before the actions, while
		// respecting any dialog the user already has open.
		if (permissionRequestId && !document.activeElement?.closest('[aria-modal="true"]')) {
			permissionRef.current?.focus();
		}
	}, [permissionRequestId]);

	const returnToComposer = useCallback(() => {
		restoreComposerFocusRef.current = true;
		scrollRef.current?.focus({ preventScroll: true });
	}, []);

	const returnFromPermission = useCallback((requestId: string) => {
		const panel = permissionRef.current;
		if (panel?.dataset.requestId === requestId && panel.contains(document.activeElement)) {
			returnToComposer();
		}
	}, [returnToComposer]);

	useLayoutEffect(() => {
		const composer = textareaRef.current;
		if (permissionRequestId || !restoreComposerFocusRef.current || !composer || composer.disabled) return;
		restoreComposerFocusRef.current = false;
		// A long-running tool can outlast the user's stay in the conversation.
		if (document.activeElement === scrollRef.current) composer.focus();
	}, [permissionRequestId, ready, busy, running, notebookBusy]);

	// WHY: provider silence is normal during long reasoning. A local elapsed
	// clock proves the request is still active without inventing a completion
	// percentage or adding heartbeat text to the transcript.
	useEffect(() => {
		if (!running) {
			activityStartedAtRef.current = null;
			setElapsedSeconds(0);
			setTurnProgress("");
			return;
		}
		if (activityStartedAtRef.current === null) {
			activityStartedAtRef.current = Date.now();
			turnReceivedCharsRef.current = 0;
			lastTurnUpdateAtRef.current = Date.now();
		}
		const updateElapsed = () => {
			setElapsedSeconds(
				Math.max(
					0,
					Math.floor(
						(Date.now() -
							(activityStartedAtRef.current ?? Date.now())) /
							1000,
					),
				),
			);
			setTurnProgress(
				formatTurnProgress({
					receivedChars: turnReceivedCharsRef.current,
					idleSeconds: Math.max(
						0,
						Math.floor((Date.now() - lastTurnUpdateAtRef.current) / 1000),
					),
				}),
			);
		};
		updateElapsed();
		const timer = window.setInterval(updateElapsed, 1000);
		return () => window.clearInterval(timer);
	}, [running]);

	// WHY (trustant/trustant#315): updates sent while the socket was down are
	// lost, including the final "idle" of a turn, which left the activity bar
	// on "Working" and every Run control disabled. With no prompt of this page
	// in flight there is no turn to wait for, so clear it.
	useEffect(
		() =>
			transport.onReconnect(() => {
				if (
					notebookRunningRef.current ||
					chatPromptInFlightRef.current
				) {
					return;
				}
				setRunning(false);
				setStopping(false);
				setActivity(null);
			}),
		[],
	);

	const applyUpdate = useCallback((u: SessionUpdate) => {
		const notebookNodeId = activeNotebookNodeRef.current;
		lastTurnUpdateAtRef.current = Date.now();
		if (u.type === "agent_message_chunk" || u.type === "agent_thought_chunk") {
			turnReceivedCharsRef.current += u.text.length;
		}
		if (
			(u.type === "tool_call" || u.type === "tool_call_update") &&
			u.sessionId === sessionRef.current &&
			u.liveText !== undefined
		) {
			const { toolCallId, liveText } = u;
			setLiveToolText((previous) => {
				if ((previous.get(toolCallId) ?? "") === liveText) return previous;
				const next = new Map(previous);
				if (liveText) next.set(toolCallId, liveText);
				else next.delete(toolCallId);
				return next;
			});
		}
		switch (u.type) {
			case "user_message_chunk":
				setTurns((prev) => [
					...prev,
					{ kind: "user", id: `u-${prev.length}`, text: u.text },
				]);
				break;
			case "agent_message_chunk":
				if (notebookNodeId) {
					notebookContentUpdatesRef.current++;
					appendNotebookAssistant(notebookNodeId, u.text, "text");
				} else {
					appendAssistant(u.text, "text");
				}
				break;
			case "agent_thought_chunk":
				if (notebookNodeId) {
					notebookContentUpdatesRef.current++;
					appendNotebookAssistant(notebookNodeId, u.text, "thoughts");
				} else {
					appendAssistant(u.text, "thoughts");
				}
				break;
			case "tool_call":
				if (notebookNodeId) {
					notebookContentUpdatesRef.current++;
					setNotebook((state) =>
						state
							? {
									...state,
									nodes: state.nodes.map((node) =>
										node.id === notebookNodeId
											? {
													...node,
													outputs: [
														...node.outputs,
														{
															kind: "tool",
															id: u.toolCallId,
															title: toolDisplayText(
																u.title,
																"(tool)",
																2_000,
															),
															status: toolDisplayText(
																u.status,
																"unknown",
																200,
															),
														},
													],
												}
											: node,
									),
								}
							: state,
					);
				} else {
					setTurns((prev) => [
						...prev,
						{
							kind: "tool",
							id: u.toolCallId,
							title: toolDisplayText(u.title, "(tool)", 2_000),
							status: toolDisplayText(u.status, "unknown", 200),
						},
					]);
				}
				if (u.sessionId === sessionRef.current && u.permissionRequest && !u.permissionRequest.isCancelled) {
					const request: PendingPermission = {
						requestId: u.permissionRequest.requestId,
						title: toolDisplayText(
							u.title,
							"Permission required",
							2_000,
						),
						options: u.permissionRequest.options.map((o) => ({
							optionId: o.optionId,
							name: o.name,
						})),
					};
					setPermissions((current) => enqueuePermission(current, request));
				}
				break;
			case "tool_call_update":
				if (
					u.sessionId === sessionRef.current &&
					(u.permissionRequest?.isCancelled || u.permissionRequest?.selectedOptionId)
				) {
					const { requestId } = u.permissionRequest;
					returnFromPermission(requestId);
					setPermissions((current) => dequeuePermission(current, requestId));
				}
				setNotebook((state) =>
					state
						? {
								...state,
								nodes: state.nodes.map((node) => ({
									...node,
									outputs: node.outputs.map((output) =>
										output.kind === "tool" &&
										output.id === u.toolCallId
											? {
													...output,
													status:
														u.status == null
															? output.status
															: toolDisplayText(
																	u.status,
																	"unknown",
																	200,
																),
													title:
														u.title == null
															? output.title
															: toolDisplayText(
																	u.title,
																	"(tool)",
																	2_000,
																),
												}
											: output,
									),
								})),
							}
						: state,
				);
				setTurns((prev) =>
					prev.map((t) =>
						t.kind === "tool" && t.id === u.toolCallId
							? {
									...t,
									status:
										u.status == null
											? t.status
											: toolDisplayText(
													u.status,
													"unknown",
													200,
												),
									title:
										u.title == null
											? t.title
											: toolDisplayText(
													u.title,
													"(tool)",
													2_000,
												),
								}
							: t,
					),
				);
				break;
			case "config_option_update":
				setConfigOptions(u.configOptions);
				break;
			case "usage_update":
				setContextUsage({
					sessionId: u.sessionId,
					used: u.used,
					size: u.size,
				});
				break;
			case "session_info_update":
				if (u.providerError) {
					setProviderNotice(classifyProviderError(u.providerError.message));
				}
				if (u.activity) {
					setActivity(u.activity);
					setRunning(u.activity.active);
					if (!u.activity.active) setStopping(false);
				}
				break;
			case "process_error":
				setError(`${u.error.title}: ${u.error.message}`);
				setRunning(false);
				setStopping(false);
				break;
			default:
				break;
		}
	}, [returnFromPermission]);

	function appendNotebookAssistant(
		nodeId: string,
		value: string,
		field: "text" | "thoughts",
	): void {
		const outputId = activeNotebookOutputRef.current;
		if (!outputId) return;
		setNotebook((state) =>
			state
				? {
						...state,
						nodes: state.nodes.map((node) =>
							node.id === nodeId
								? {
										...node,
										outputs: node.outputs.map((output) =>
											output.kind === "assistant" &&
											output.id === outputId
												? {
														...output,
														[field]: output[field] + value,
													}
												: output,
										),
									}
								: node,
						),
					}
				: state,
		);
	}

	/** Append streamed text to the trailing assistant turn (create if needed). */
	function appendAssistant(text: string, field: "text" | "thoughts"): void {
		setTurns((prev) => {
			const last = prev[prev.length - 1];
			if (last && last.kind === "assistant") {
				const updated: AssistantTurn = {
					...last,
					[field]: (last[field] as string) + text,
				} as AssistantTurn;
				return [...prev.slice(0, -1), updated];
			}
			return [
				...prev,
				{
					kind: "assistant",
					id: `a-${prev.length}`,
					text: field === "text" ? text : "",
					thoughts: field === "thoughts" ? text : "",
				},
			];
		});
	}

	// Endpoint-config helpers for agents that follow the "hello probe +
	// native-config write" contract (currently pi).
	const endpointHello = useCallback(
		(_agent: "pi") => transport.piHello(),
		[],
	);
	const endpointConfigGet = useCallback(
		(_agent: "pi") => transport.piConfigGet(),
		[],
	);
	const endpointConfigSet = useCallback(
		(_agent: "pi", cfg: { baseUrl: string; apiKey: string }) =>
			transport.piConfigSet(cfg),
		[],
	);

	/**
	 * Apply managed config before exposing a session as ready. The ACP adapter
	 * remains the capability source: this path uses its real config ids and
	 * verifies returned state instead of writing provider-specific config files.
	 */
	const configureSession = useCallback(
		async (
			id: string,
			sessionId: string,
			options: SessionConfigOption[],
		): Promise<SessionConfigOption[]> => {
			const result = await applyManagedSessionConfig({
				agentId: id,
				configOptions: options,
				savedReasoningEffort: readReasoningPreference(
					id,
					browserPreferenceStorage(),
				),
				setConfigOption: (configId, value) =>
					transport.setSessionConfigOption(
						sessionId,
						configId,
						value,
					),
			});
			if (result.reasoningEffort) {
				writeReasoningPreference(
					id,
					result.reasoningEffort,
					browserPreferenceStorage(),
				);
			}
			if (id === "pi") {
				// The server state file starts empty on every TruACP start, so
				// re-send the stored choice whenever a Pi session becomes ready.
				await transport.setPiThinking(
					readThinkingPreference(browserPreferenceStorage()),
				);
			}
			return result.configOptions;
		},
		[],
	);

	useEffect(() => {
		const sessionId = sessionRef.current;
		if (
			!ready ||
			busy ||
			running ||
			!agentId ||
			!sessionId ||
			configReconcileRef.current
		) {
			return;
		}

		// WHY: adapters can publish model/config changes independently of the
		// dropdown response (for example after a slash command). Reconcile those
		// updates once the active turn is idle so unsupported xhigh or a reverted
		// read-only mode never remains as silently inconsistent UI state.
		configReconcileRef.current = true;
		void configureSession(agentId, sessionId, configOptions)
			.then((updated) => setConfigOptions(updated))
			.catch((cause: unknown) =>
				setError(String((cause as Error).message ?? cause)),
			)
			.finally(() => {
				configReconcileRef.current = false;
			});
	}, [agentId, busy, configOptions, configureSession, ready, running]);

	/** Initialize + open a session for `id`, flipping the chat to ready. */
	const doConnect = useCallback(
		async (id: string) => {
			setError(null);
			setBusy(true);
			try {
				await transport.initialize(id);
				const session = await transport.newSession(id);
				const configured = await configureSession(
					id,
					session.sessionId,
					session.configOptions ?? [],
				);
				sessionRef.current = session.sessionId;
				setConfigOptions(configured);
				setNotebook(
					await transport
						.loadNotebookSession(session.sessionId)
						.catch(() => null),
				);
				setReady(true);
			} catch (e) {
				const msg = String((e as Error).message ?? e);
				// pi with a saved-but-invalid endpoint: reopen config.
				if (
					id === "pi" &&
					/auth|api key|unauthor|invalid|provider/i.test(msg)
				) {
					const agent = id as "pi";
					const hello = await endpointHello(agent).catch(() => null);
					setPiManaged(hello?.managed ?? null);
					if (hello?.managed) {
						setBusy(false);
						setError(`${MANAGED_PI_CONFIG_MESSAGE} (${msg})`);
						return;
					}
					const cfg = await endpointConfigGet(agent).catch(() => ({
						baseUrl: undefined,
						apiKey: undefined,
						model: undefined,
					}));
					setBusy(false);
					setError(`${agent} connection failed: ${msg}`);
					setEndpointCfg({
						agent,
						baseUrl: cfg.baseUrl ?? "",
						apiKey: cfg.apiKey ?? "",
						pendingConnect: true,
						saving: false,
					});
					return;
				}
				setError(msg);
			} finally {
				setBusy(false);
			}
		},
		[configureSession, endpointConfigGet, endpointHello],
	);

	/**
	 * Select an agent from the pull-down. The pull-down stays active, so this
	 * also handles switching: prior session/turns are cleared first.
	 *
	 * Before connecting, agents with prerequisites are gated:
	 *  - **claude** needs a login (or ANTHROPIC_API_KEY). If not authenticated,
	 *    the paste-code OAuth popup opens.
	 *  - **pi** must expose its configured model catalog: a hello probe runs
	 *    first; if it fails,
	 *    the endpoint config popup (base URL + API key + model) opens and, on
	 *    save, writes the agent's native config and retries.
	 *  - **codex** needs a ChatGPT login. If `codex login status` reports not
	 *    logged in, the device-auth popup opens and connection waits until the
	 *    user confirms completion.
	 * Selecting the empty placeholder tears the chat back down.
	 */
	const selectAgent = useCallback(
		async (id: string) => {
			setAgentId(id);
			setError(null);
			setPermissions([]);
			setTurns([]);
			setLiveToolText(new Map());
			setNotebook(null);
			setEditingNotebookNode(null);
			setMovingNotebookNode(null);
			sessionRef.current = null;
			setReady(false);
			setConfigOptions([]);
			setRunning(false);
			setStopping(false);
			setActivity(null);
			setEndpointCfg(null);
			setCodexAuth(null);
			setClaudeAuth(null);
			setClaudeLicense(null);
			setPiManaged(null);
			setInput("");
			resetPromptHistory();

			if (!id) return; // placeholder — leave chat disabled

			setBusy(true);
			try {
				if (id === "claude") {
					// Install gate first: Claude Code is installed on demand,
					// only after the user accepts Anthropic's terms.
					const install = await transport.claudeInstallStatus();
					if (!install.installed) {
						setBusy(false);
						setClaudeLicense({
							termsUrl: install.termsUrl,
							specs: install.specs,
							accepted: false,
							installing: false,
						});
						return;
					}
					const status = await transport.claudeLoginStatus();
					if (!status.loggedIn) {
						setBusy(false);
						const { url } = await transport.claudeLoginStart();
						setClaudeAuth({
							url,
							code: "",
							pendingConnect: true,
							submitting: false,
						});
						return;
					}
				} else if (id === "pi") {
					// Probe endpoint reachability/auth through /models; avoid a real
					// completion here because cold coding models can stall the UI.
					const agent = id as "pi";
					const hello = await endpointHello(agent);
					setPiManaged(hello.managed);
					if (!hello.ok) {
						// Trustant owns provider credentials in managed mode. Opening
						// TruACP's standalone form would duplicate or expose that secret.
						if (hello.managed) {
							setBusy(false);
							setError(
								`${MANAGED_PI_CONFIG_MESSAGE} (${hello.detail})`,
							);
							return;
						}
						const cfg = await endpointConfigGet(agent).catch(
							() => ({
								baseUrl: undefined,
								apiKey: undefined,
								model: undefined,
							}),
						);
						setBusy(false);
						setEndpointCfg({
							agent,
							baseUrl: cfg.baseUrl ?? "",
							apiKey: cfg.apiKey ?? "",
							pendingConnect: true,
							saving: false,
						});
						return;
					}
				} else if (id === "codex") {
					const status = await transport.codexLoginStatus();
					if (!status.loggedIn) {
						setBusy(false);
						const auth = await transport.codexLoginDevice();
						setCodexAuth({
							url: auth.url,
							code: auth.code,
							pendingConnect: true,
							checking: false,
						});
						return;
					}
				}
			} catch (e) {
				setBusy(false);
				setError(String((e as Error).message ?? e));
				return;
			}

			await doConnect(id);
		},
		[doConnect, endpointHello, endpointConfigGet, resetPromptHistory],
	);

	// Auto-connect to the server's default agent (pi by default) once the agent
	// catalog is loaded, so a new session starts on pi without a manual pick.
	// Runs once; the user can still switch agents afterward.
	useEffect(() => {
		if (autoSelectedRef.current) return;
		if (!defaultAgentId || agents.length === 0) return;
		if (!agents.some((a) => a.id === defaultAgentId)) return;
		autoSelectedRef.current = true;
		void selectAgent(defaultAgentId);
	}, [defaultAgentId, agents, selectAgent]);

	/**
	 * Run one step. Resolves true when the step failed, so a sequential run-all
	 * can stop instead of firing the remaining prompts into a broken session.
	 *
	 * The in-flight guard is a ref rather than the `busy` state because run-all
	 * calls this repeatedly within one render, where the captured state value
	 * would still describe the previous step.
	 */
	const executeNotebookNode = useCallback(
		async (
			nodeId: string,
			prompt: string,
			advance: boolean,
		): Promise<NotebookRunResult> => {
			const sessionId = sessionRef.current;
			// WHY (trustant/trustant#315): these refusals used to be silent, so a
			// Run click before the agent connected, or during another step,
			// looked like a step that ran and did nothing.
			if (!sessionId) {
				setError(
					"The agent is not connected yet. Run the step again once it is.",
				);
				return "failed";
			}
			if (notebookRunningRef.current) {
				setError(
					"Another step is still running. Wait for it, or press Stop.",
				);
				return "failed";
			}
			notebookRunningRef.current = true;
			notebookContentUpdatesRef.current = 0;
			const outputId = nextId("notebook-output");
			activeNotebookNodeRef.current = nodeId;
			activeNotebookOutputRef.current = outputId;
			setRunningNotebookNode(nodeId);
			setNotebook((state) =>
				state
					? {
							...state,
							nodes: state.nodes.map((node) =>
								node.id === nodeId
									? {
											...node,
											outputs: [
												...node.outputs,
												{
													kind: "assistant",
													id: outputId,
													text: "",
													thoughts: "",
												},
											],
										}
									: node,
							),
						}
					: state,
			);
			setBusy(true);
			setError(null);
			setProviderNotice(null);
			// A stop from a previous step must not be read as cancelling this
			// one.
			cancelRequestedRef.current = false;
			// Drop the placeholder output when nothing streamed into it, so a step
			// that did not run is not shown as already run.
			const dropPlaceholder = () =>
				setNotebook((state) =>
					state
						? {
								...state,
								nodes: dropEmptyAssistantOutput(
									state.nodes,
									nodeId,
									outputId,
								),
							}
						: state,
				);
			try {
				const stopReason = await transport.sendPrompt(sessionId, [
					{ type: "text", text: prompt },
				]);
				// A cancelled turn resolves normally, so stop()'s recorded intent
				// counts as well as the stop reason. A turn that streamed nothing
				// did not run (pi refused it, or its updates were lost).
				const outcome = notebookStepOutcome({
					stopReason,
					cancelRequested: cancelRequestedRef.current,
					contentUpdates: notebookContentUpdatesRef.current,
				});
				if (outcome.result !== "ok") {
					dropPlaceholder();
					if (outcome.error) setError(outcome.error);
					// Leave the selection where it is, so Run all resumes from
					// the stopped or failed step.
					return outcome.result;
				}
				if (advance) {
					setNotebook((state) =>
						state
							? {
									...state,
									selectedNodeId: advanceNotebookSelection(
										state.nodes,
										nodeId,
									),
								}
							: state,
					);
				}
				return "ok";
			} catch (e) {
				// A stop can also surface as a rejection depending on where the
				// turn was aborted; that is still a cancel, not a failure.
				dropPlaceholder();
				if (cancelRequestedRef.current) return "cancelled";
				reportSendError(String((e as Error).message ?? e));
				return "failed";
			} finally {
				activeNotebookNodeRef.current = null;
				activeNotebookOutputRef.current = null;
				notebookRunningRef.current = false;
				setRunningNotebookNode(null);
				setBusy(false);
				// WHY (trustant/trustant#315): the activity bar is driven only by
				// streamed updates. If the final "idle" was lost on the
				// WebSocket, it stayed on "Working" and blocked every Run
				// control. The prompt request returning is the authoritative end
				// of the turn, as in send().
				setRunning(false);
				setStopping(false);
				setActivity(null);
			}
		},
		[],
	);

	const send = useCallback(async () => {
		const submission = classifyComposerSubmission(input);
		const text = submission.display;
		const sessionId = sessionRef.current;
		// While busy another session is being opened: the text would go to the old one.
		if (!text || !sessionId || busy || running) return;
		setInput("");
		resetPromptHistory();
		if (notebook) {
			// WHY: prompts are edited in place on the node now, so composer input
			// while a template is loaded is always an ad-hoc step.
			const inputNode: NotebookNode = {
				id: nextId("input"),
				kind: "input",
				prompt: text,
				outputs: [],
			};
			setNotebook((state) =>
				state
					? {
							...state,
							nodes: insertAdHocNode(
								state.nodes,
								inputNode,
								state.selectedNodeId,
							),
						}
					: state,
			);
			await executeNotebookNode(inputNode.id, text, false);
			return;
		}
		setTurns((prev) => [
			...prev,
			{ kind: "user", id: `u-${prev.length}`, text },
		]);
		setRunning(true);
		chatPromptInFlightRef.current = true;
		setShellRunning(submission.kind === "shell");
		setActivity({
			state: submission.kind === "shell" ? "shell" : "thinking",
			label:
				submission.kind === "shell" ? "Running shell command" : "Thinking",
			active: true,
			timestamp: new Date().toISOString(),
		});
		setError(null);
		setProviderNotice(null);
		try {
			// WHY: a leading `!` is an explicit user shell action, not agent
			// context. Keeping it off sendPrompt prevents model/tool interception
			// and preserves the ordinary ACP path for every non-shell submission.
			if (submission.kind === "shell") {
				const result = await transport.executeShell(
					sessionId,
					submission.command,
				);
				setTurns((prev) => [
					...prev,
					{
						kind: "shell",
						id: `s-${Date.now()}-${prev.length}`,
						text: formatShellResult(submission.command, result),
					},
				]);
			} else {
				await transport.sendPrompt(sessionId, [
					{ type: "text", text: submission.prompt },
				]);
			}
		} catch (e) {
			const message = String((e as Error).message ?? e);
			if (submission.kind === "shell") {
				setTurns((prev) => [
					...prev,
					{
						kind: "shell",
						id: `s-${Date.now()}-${prev.length}`,
						text: formatShellFailure(submission.command, message),
					},
				]);
			} else {
				reportSendError(message);
			}
		} finally {
			chatPromptInFlightRef.current = false;
			setRunning(false);
			setShellRunning(false);
			setStopping(false);
			setActivity({
				state: "idle",
				label: "Idle",
				active: false,
				timestamp: new Date().toISOString(),
			});
		}
	}, [busy, input, resetPromptHistory, running, notebook, executeNotebookNode]);

	const navigateComposerHistory = useCallback(
		(e: React.KeyboardEvent<HTMLTextAreaElement>): boolean => {
			if (
				(e.key !== "ArrowUp" && e.key !== "ArrowDown") ||
				e.nativeEvent.isComposing ||
				e.altKey ||
				e.ctrlKey ||
				e.metaKey ||
				e.shiftKey
			) {
				return false;
			}

			const textarea = e.currentTarget;
			if (textarea.selectionStart !== textarea.selectionEnd) return false;

			const inHistory = promptHistoryRef.current.index !== -1;
			if (
				e.key === "ArrowUp" &&
				!inHistory &&
				input !== "" &&
				textarea.selectionStart !== 0
			) {
				// WHY: a non-empty multiline composer keeps native cursor
				// movement. History starts from an empty composer or the first
				// character, then owns Up/Down until the draft is restored.
				return false;
			}
			if (e.key === "ArrowDown" && !inHistory) return false;

			const result = navigatePromptHistory(
				userPrompts,
				input,
				promptHistoryRef.current,
				e.key === "ArrowUp" ? "older" : "newer",
			);
			if (!result.handled) return false;

			e.preventDefault();
			promptHistoryRef.current = result.cursor;
			setInput(result.value);
			window.requestAnimationFrame(() => {
				const current = textareaRef.current;
				if (!current) return;
				current.focus();
				current.setSelectionRange(
					result.value.length,
					result.value.length,
				);
			});
			return true;
		},
		[input, userPrompts],
	);

	const stop = useCallback(async () => {
		const sessionId = sessionRef.current;
		// A run-all counts as in flight even when no turn is: `running` is false
		// in the gap between two steps, and Stop must work there too.
		if (!sessionId || (!running && !runAllRef.current) || stopping) return;

		// Clear the loop flag BEFORE awaiting the cancel: the loop checks it as
		// soon as the current step settles, so clearing it late would let the
		// next step's prompt fire.
		runAllRef.current = false;
		setRunAllActive(false);
		cancelRequestedRef.current = true;

		if (document.activeElement === stopButtonRef.current) returnToComposer();
		setStopping(true);
		setActivity({
			state: "stopping",
			label: "Stopping",
			active: true,
			timestamp: new Date().toISOString(),
		});
		try {
			// Only cancel when a turn is actually in flight. Stopping in the
			// between-steps gap has nothing to cancel, and calling anyway would
			// surface a spurious "Stop failed".
			if (running) {
				await transport.cancel(sessionId);
			} else {
				// No turn to cancel, so no activity event will arrive to clear
				// the stopping state.
				setStopping(false);
				setActivity(null);
			}
		} catch (e) {
			setStopping(false);
			setError(`Stop failed: ${String((e as Error).message ?? e)}`);
		}
	}, [returnToComposer, running, stopping]);

	const newChat = useCallback(async () => {
		if (!agentId || busy || running) return;
		setBusy(true);
		setStartingSession(true);
		setError(null);
		try {
			const session = await transport.newSession(agentId, projectDir);
			// The server has switched already, so follow it before configuring:
			// a failed configuration must not leave the two on different sessions.
			sessionRef.current = session.sessionId;
			setNotebook(null);
			// Stop an in-flight run-all: its remaining steps belong to the
			// template of the session being replaced.
			runAllRef.current = false;
			setRunAllActive(false);
			setEditingNotebookNode(null);
			setMovingNotebookNode(null);
			setTurns([]);
			setLiveToolText(new Map());
			setPermissions([]);
			setConfigOptions(session.configOptions ?? []);
			setActivity(null);
			setInput("");
			resetPromptHistory();
			setConfigOptions(
				await configureSession(
					agentId,
					session.sessionId,
					session.configOptions ?? [],
				),
			);
			setReady(true);
		} catch (e) {
			setError(String((e as Error).message ?? e));
		} finally {
			setStartingSession(false);
			setBusy(false);
		}
	}, [
		agentId,
		busy,
		configureSession,
		projectDir,
		resetPromptHistory,
		running,
	]);

	const openHistory = useCallback(async () => {
		if (!agentId || !ready || running) return;
		setHistoryOpen(true);
		setHistoryLoading(true);
		setDeleteCandidate(null);
		setHistoryError(null);
		setError(null);
		try {
			const result = await transport.listSessions(agentId, projectDir);
			setSessions(result.sessions);
		} catch (e) {
			setError(String((e as Error).message ?? e));
		} finally {
			setHistoryLoading(false);
		}
	}, [agentId, projectDir, ready, running]);

	const closeHistory = useCallback(() => {
		if (deletingSessionId) return;
		setHistoryOpen(false);
		setDeleteCandidate(null);
		setHistoryError(null);
	}, [deletingSessionId]);

	const deleteHistorySession = useCallback(async () => {
		if (!agentId || !deleteCandidate || deletingSessionId || running)
			return;
		const sessionId = deleteCandidate.sessionId;
		if (sessionRef.current === sessionId) {
			setHistoryError(
				"Start a new session before deleting the active session.",
			);
			return;
		}

		setDeletingSessionId(sessionId);
		setHistoryError(null);
		try {
			// WHY: delete through the agent-owned ACP session API first. The
			// server removes TruACP's secondary index only after Pi succeeds.
			await transport.deleteAgentSession(agentId, sessionId);
			setSessions((current) =>
				current.filter((session) => session.sessionId !== sessionId),
			);
			setDeleteCandidate(null);
		} catch (e) {
			setHistoryError(String((e as Error).message ?? e));
		} finally {
			setDeletingSessionId(null);
		}
	}, [agentId, deleteCandidate, deletingSessionId, running]);

	const loadHistorySession = useCallback(
		async (selected: SessionInfo) => {
			if (!agentId || running) return;
			setHistoryOpen(false);
			setDeleteCandidate(null);
			setHistoryError(null);
			setBusy(true);
			setTurns([]);
			setLiveToolText(new Map());
			setPermissions([]);
			setError(null);
			setInput("");
			resetPromptHistory();
			try {
				const session = await transport.loadSession(
					agentId,
					selected.sessionId,
					selected.cwd,
				);
				// As in newChat: follow the server before configuring.
				sessionRef.current = session.sessionId;
				setNotebook(
					await transport
						.loadNotebookSession(session.sessionId)
						.catch(() => null),
				);
				setConfigOptions(session.configOptions ?? []);
				setConfigOptions(
					await configureSession(
						agentId,
						session.sessionId,
						session.configOptions ?? [],
					),
				);
				setReady(true);
			} catch (e) {
				setError(String((e as Error).message ?? e));
			} finally {
				setBusy(false);
			}
		},
		[agentId, configureSession, resetPromptHistory, running],
	);


	// Persist notebook workflow state as a server-side session sidecar. It
	// contains prompts and execution output, never NOTEBOOK_GITHUB_TOKEN.
	useEffect(() => {
		const sessionId = sessionRef.current;
		if (!sessionId || !notebook) return;
		const timer = window.setTimeout(() => {
			void transport
				.saveNotebookSession(sessionId, notebook)
				.catch((e) => setError(String((e as Error).message ?? e)));
		}, 150);
		return () => window.clearTimeout(timer);
	}, [notebook]);

	const refreshNotebookIndex = useCallback(async () => {
		setNotebookBusy(true);
		setError(null);
		try {
			const index = await transport.listNotebooks();
			setNotebookIndex(index);
		} catch (e) {
			setError(String((e as Error).message ?? e));
		} finally {
			setNotebookBusy(false);
		}
		// WHY: the working copy is independent of the GitHub catalog and must
		// stay visible even when the repository read fails, so it is fetched
		// separately and never surfaces its own error.
		try {
			const local = await transport.loadLocalTemplate();
			setLocalTemplate(
				local.exists
					? { frontMatter: local.frontMatter, prompts: local.prompts }
					: null,
			);
		} catch {
			setLocalTemplate(null);
		}
	}, []);

	/**
	 * Write the working copy to disk.
	 *
	 * Every mutation of the persisted prompt set routes through here, so an
	 * edit is durable the moment it is made rather than depending on a panel
	 * button — which previously did not exist at all without a write token.
	 */
	const persistWorkingCopy = useCallback(
		async (nodes: NotebookNode[], overrides: Partial<TemplateFrontMatter> = {}) => {
			const state = notebookRef.current;
			if (!state) return;
			const frontMatter: TemplateFrontMatter = {
				...state.template,
				...overrides,
				edited: true,
			};
			const prompts = notebookPromptsForSave(nodes);
			try {
				await transport.saveLocalTemplate(frontMatter, prompts);
				setLocalTemplate({ frontMatter, prompts });
				setNotebook((current) =>
					current ? { ...current, template: frontMatter, dirty: false } : current,
				);
			} catch (e) {
				// Leave `dirty` set so the unsaved state stays visible.
				setError(String((e as Error).message ?? e));
			}
		},
		[],
	);

	/**
	 * First-launch bootstrap (TRUSTANT_BOOTSTRAP_NOTEBOOK=1): once the chat is
	 * ready, load the working copy into the notebook and run every step. The
	 * server answers true a single time, so a reload never repeats the run.
	 */
	const bootstrapAskedRef = useRef(false);
	const [bootstrapRunPending, setBootstrapRunPending] = useState(false);
	useEffect(() => {
		if (!ready || bootstrapAskedRef.current) return;
		bootstrapAskedRef.current = true;
		void (async () => {
			try {
				const { pending } = await transport.bootstrapNotebook();
				if (!pending) return;
				const local = await transport.loadLocalTemplate();
				if (!local.exists) return;
				const nodes = nodesFromPrompts(local.prompts);
				setNotebook({
					version: 1,
					source: { repository: local.frontMatter.repo, ref: "" },
					notebookName: local.frontMatter.name,
					path: local.frontMatter.file,
					fileSha: "",
					readmeSha: "",
					nodes,
					selectedNodeId: nodes[0]?.id ?? null,
					dirty: false,
					template: local.frontMatter,
				});
				setLocalTemplate({
					frontMatter: local.frontMatter,
					prompts: local.prompts,
				});
				setBootstrapRunPending(true);
			} catch (e) {
				setError(String((e as Error).message ?? e));
			}
		})();
	}, [ready]);
	const openNotebookPanel = useCallback(() => {
		setNotebookPanelOpen(true);
		if (!notebookIndex) void refreshNotebookIndex();
	}, [notebookIndex, refreshNotebookIndex]);

	/**
	 * Copy a catalog entry into the workbench and load it.
	 *
	 * Replacing a working copy that has unsaved edits would discard them, so
	 * the server refuses and the user is asked before it is retried with force.
	 */
	const selectNotebook = useCallback(
		async (entry: NotebookIndexEntry) => {
			if (!notebookIndex) return;
			setNotebookBusy(true);
			setError(null);
			try {
				let local;
				try {
					local = await transport.selectNotebook(notebookIndex, entry);
				} catch (e) {
					const message = String((e as Error).message ?? e);
					if (!message.startsWith("Conflict:")) throw e;
					if (
						!window.confirm(
							"The working copy has unsaved changes that will be lost. Replace it?",
						)
					) {
						return;
					}
					local = await transport.selectNotebook(notebookIndex, entry, true);
				}
				const nodes = nodesFromPrompts(local.prompts);
				setNotebook({
					version: 1,
					source: notebookIndex.source,
					notebookName: local.frontMatter.name,
					path: local.frontMatter.file,
					fileSha: "",
					readmeSha: "",
					nodes,
					selectedNodeId: nodes[0]?.id ?? null,
					dirty: false,
					template: local.frontMatter,
				});
				setLocalTemplate({
					frontMatter: local.frontMatter,
					prompts: local.prompts,
				});
				setEditingNotebookNode(null);
				setMovingNotebookNode(null);
			} catch (e) {
				setError(String((e as Error).message ?? e));
			} finally {
				setNotebookBusy(false);
			}
		},
		[notebookIndex],
	);

	/**
	 * Publish the working copy to the template repository under the name and
	 * file the user chose, then mark it no longer edited.
	 */
	const saveTemplateToGitHub = useCallback(
		async (name: string, file: string) => {
			setNotebookBusy(true);
			setError(null);
			try {
				const saved = await transport.saveTemplate(name, file);
				setNotebookIndex(saved.index);
				setLocalTemplate((current) =>
					current ? { ...current, frontMatter: saved.frontMatter } : current,
				);
				setNotebook((state) =>
					state
						? {
								...state,
								notebookName: saved.frontMatter.name,
								path: saved.frontMatter.file,
								template: saved.frontMatter,
								dirty: false,
							}
						: state,
				);
			} catch (e) {
				setError(String((e as Error).message ?? e));
			} finally {
				setNotebookBusy(false);
			}
		},
		[],
	);

	/**
	 * Promote an ordinary chat message into a template step.
	 *
	 * This is how a template starts from nothing: with none loaded there are no
	 * ad-hoc nodes to pin, so the first pin creates an unnamed working copy and
	 * switches the conversation into template mode. The turn's assistant reply
	 * is carried across so pinning does not discard what the step produced.
	 */
	const pinTurnAsTemplateStep = useCallback(
		(turn: Turn) => {
			if (turn.kind !== "user") return;
			const reply = turns.find(
				(candidate, index) =>
					candidate.kind === "assistant" &&
					index > turns.findIndex((t) => t.id === turn.id),
			);
			const node: NotebookNode = {
				id: nextId("notebook"),
				kind: "notebook",
				prompt: turn.text,
				outputs:
					reply && reply.kind === "assistant"
						? [
								{
									kind: "assistant",
									id: nextId("notebook-output"),
									text: reply.text ?? "",
									thoughts: reply.thoughts ?? "",
								},
							]
						: [],
			};
			const state = notebookRef.current;
			const nodes = state ? [...state.nodes, node] : [node];
			const frontMatter: TemplateFrontMatter =
				state?.template ?? { ...EMPTY_TEMPLATE_FRONT_MATTER, extra: {} };
			setNotebook((current) =>
				current
					? { ...current, nodes, dirty: true }
					: {
							version: 1,
							source: notebookIndex?.source ?? { repository: "", ref: "" },
							notebookName: "",
							path: "",
							fileSha: "",
							readmeSha: "",
							nodes,
							selectedNodeId: node.id,
							dirty: true,
							template: frontMatter,
						},
			);
			// notebookRef is assigned during render, so seed it here to let the
			// persist helper see the template that was just created.
			notebookRef.current = {
				version: 1,
				source: notebookIndex?.source ?? { repository: "", ref: "" },
				notebookName: state?.notebookName ?? "",
				path: state?.path ?? "",
				fileSha: "",
				readmeSha: "",
				nodes,
				selectedNodeId: state?.selectedNodeId ?? node.id,
				dirty: true,
				template: frontMatter,
			};
			void persistWorkingCopy(nodes);
		},
		[turns, notebookIndex, persistWorkingCopy],
	);

	/** Load the workbench working copy as the active template. */
	const openWorkingCopy = useCallback(() => {
		if (!localTemplate) return;
		const nodes = nodesFromPrompts(localTemplate.prompts);
		setNotebook({
			version: 1,
			source: notebookIndex?.source ?? { repository: "", ref: "" },
			notebookName: localTemplate.frontMatter.name,
			path: localTemplate.frontMatter.file,
			// SHAs are read server-side at save time; the working copy is the
			// source of truth for content.
			fileSha: "",
			readmeSha: "",
			nodes,
			selectedNodeId: nodes[0]?.id ?? null,
			dirty: false,
			template: localTemplate.frontMatter,
		});
		setEditingNotebookNode(null);
		setMovingNotebookNode(null);
	}, [localTemplate, notebookIndex]);

	const removeRemoteNotebook = useCallback(
		async (entry: NotebookIndexEntry) => {
			if (!notebookIndex) return;
			if (!window.confirm(`Remove template "${entry.name}" from GitHub?`)) {
				return;
			}
			setNotebookBusy(true);
			setError(null);
			try {
				const result = await transport.removeNotebook(
					notebookIndex,
					entry,
				);
				setNotebookIndex(result.index);
				// The working copy is deliberately left alone: removing a
				// catalog entry unpublishes the template, it does not delete
				// the user's copy of it in this application.
			} catch (e) {
				setError(String((e as Error).message ?? e));
			} finally {
				setNotebookBusy(false);
			}
		},
		[notebookIndex, notebook],
	);

	const runNextNotebookNode = useCallback(() => {
		if (!notebook?.selectedNodeId) return;
		const node = notebook.nodes.find(
			(candidate) => candidate.id === notebook.selectedNodeId,
		);
		if (node?.kind === "notebook") {
			void executeNotebookNode(node.id, node.prompt, true);
		}
	}, [notebook, executeNotebookNode]);

	/**
	 * Run every remaining step in order, starting at the selection (or the first
	 * step when nothing is selected). Steps are awaited one at a time because
	 * they share a single ACP session, and ad-hoc unpinned inputs are skipped so
	 * a run-all reproduces the template itself.
	 */
	const runAllNotebookNodes = useCallback(async () => {
		const state = notebookRef.current;
		if (!state || runAllRef.current) return;
		const steps = state.nodes.filter((node) => node.kind === "notebook");
		const startIndex = state.selectedNodeId
			? steps.findIndex((node) => node.id === state.selectedNodeId)
			: 0;
		if (startIndex < 0) return;
		runAllRef.current = true;
		setRunAllActive(true);
		try {
			for (const step of steps.slice(startIndex)) {
				if (!runAllRef.current) break;
				// Re-read the prompt each iteration so an edit applied mid-run is
				// the version that executes.
				const current = notebookRef.current?.nodes.find(
					(node) => node.id === step.id,
				);
				if (!current) continue;
				const result = await executeNotebookNode(
					current.id,
					current.prompt,
					true,
				);
				// The result covers a stop during the step; runAllRef covers one
				// that landed in the gap between two steps.
				if (!shouldContinueRunAll(result, runAllRef.current)) break;
			}
		} finally {
			runAllRef.current = false;
			setRunAllActive(false);
		}
	}, [executeNotebookNode]);

	// Start the bootstrap run once the loaded working copy is in `notebook`.
	useEffect(() => {
		if (!bootstrapRunPending || !ready || !notebook) return;
		setBootstrapRunPending(false);
		void runAllNotebookNodes();
	}, [bootstrapRunPending, ready, notebook, runAllNotebookNodes]);

	// WHY: editing happens in the node itself rather than in the composer, so
	// starting an edit no longer moves text into the shared input; the composer
	// stays free for ad-hoc prompts while a step is being edited.
	const editNotebookNode = useCallback((node: NotebookNode) => {
		setNotebook((state) =>
			state ? { ...state, selectedNodeId: node.id } : state,
		);
		setEditingNotebookNode(node.id);
	}, []);

	const cancelEditNotebookNode = useCallback(() => {
		setEditingNotebookNode(null);
	}, []);

	/**
	 * Commit an in-place edit: update the node and write the working copy.
	 * Saving does not run the step — running stays on Run / Run next / Run all.
	 */
	const saveEditedNotebookNode = useCallback(
		(nodeId: string, prompt: string) => {
			const state = notebookRef.current;
			if (!state) return;
			const nodes = state.nodes.map((candidate) =>
				candidate.id === nodeId ? { ...candidate, prompt } : candidate,
			);
			setNotebook((current) =>
				current ? { ...current, nodes, dirty: true } : current,
			);
			setEditingNotebookNode(null);
			void persistWorkingCopy(nodes);
		},
		[persistWorkingCopy],
	);

	/**
	 * Enter move mode, capturing the order Esc will restore.
	 *
	 * Move and edit are both modal on a single node, so starting one ends the
	 * other rather than leaving a node in two modes at once.
	 */
	const startMoveNotebookNode = useCallback((nodeId: string) => {
		const state = notebookRef.current;
		if (!state) return;
		moveOriginRef.current = state.nodes;
		setNotebook((current) =>
			current ? { ...current, selectedNodeId: nodeId } : current,
		);
		setEditingNotebookNode(null);
		setMovingNotebookNode(nodeId);
	}, []);

	/**
	 * Drive a move from the keyboard.
	 *
	 * WHY arrows do not persist: an in-flight move is not yet a decision, so
	 * only Enter writes `template.md`. Esc restores the captured order and
	 * writes nothing, which is what makes it a cancel rather than a second
	 * edit. The session sidecar still follows `notebook` as it changes — that
	 * is session state, and a restore travels through the same state object.
	 */
	const handleMoveKey = useCallback(
		(nodeId: string, key: string) => {
			const state = notebookRef.current;
			if (!state) return;
			if (key === "ArrowUp" || key === "ArrowDown") {
				const nodes = moveNotebookNode(
					state.nodes,
					nodeId,
					key === "ArrowUp" ? -1 : 1,
				);
				setNotebook((current) => (current ? { ...current, nodes } : current));
				return;
			}
			if (key === "Enter") {
				setMovingNotebookNode(null);
				moveOriginRef.current = null;
				setNotebook((current) =>
					current ? { ...current, dirty: true } : current,
				);
				void persistWorkingCopy(state.nodes);
				return;
			}
			if (key === "Escape") {
				const origin = moveOriginRef.current;
				setMovingNotebookNode(null);
				moveOriginRef.current = null;
				if (origin)
					setNotebook((current) =>
						current ? { ...current, nodes: origin } : current,
					);
			}
		},
		[persistWorkingCopy],
	);

	const pinNode = useCallback(
		(nodeId: string) => {
			const state = notebookRef.current;
			if (!state) return;
			const nodes = pinNotebookNode(state.nodes, nodeId);
			setNotebook((current) =>
				current ? { ...current, nodes, dirty: true } : current,
			);
			void persistWorkingCopy(nodes);
		},
		[persistWorkingCopy],
	);

	const removeNode = useCallback(
		(node: NotebookNode) => {
			const state = notebookRef.current;
			if (!state) return;
			const removed = removeNotebookNode(
				state.nodes,
				node.id,
				state.selectedNodeId,
			);
			setNotebook((current) =>
				current ? { ...current, ...removed, dirty: true } : current,
			);
			setEditingNotebookNode((current) =>
				current === node.id ? null : current,
			);
			// Removing an ad-hoc input changes nothing persisted, but removing a
			// step does; persisting unconditionally keeps disk and view in step.
			void persistWorkingCopy(removed.nodes);
		},
		[persistWorkingCopy],
	);

	const respond = useCallback(
		async (optionId: string) => {
			if (!permission || permissionResponseRef.current === permission.requestId) return;
			const { requestId } = permission;
			permissionResponseRef.current = requestId;
			setError(null);
			try {
				await transport.respondToPermission(requestId, optionId);
				returnFromPermission(requestId);
				setPermissions((current) => dequeuePermission(current, requestId));
			} catch (e) {
				setError(String((e as Error).message ?? e));
			} finally {
				if (permissionResponseRef.current === requestId) permissionResponseRef.current = null;
			}
		},
		[permission, returnFromPermission],
	);

	/**
	 * Save the endpoint config (pi models.json), verify with a hello probe,
	 * then connect if the popup was gating one.
	 */
	const saveEndpointConfig = useCallback(async () => {
		if (!endpointCfg) return;
		const { agent, baseUrl, apiKey, pendingConnect } = endpointCfg;
		setEndpointCfg({ ...endpointCfg, saving: true });
		try {
			await endpointConfigSet(agent, {
				baseUrl: baseUrl.trim(),
				apiKey: apiKey.trim(),
			});
			const hello = await endpointHello(agent);
			setPiManaged(hello.managed);
			if (!hello.ok) {
				setError(
					`${agent} did not respond: ${hello.detail || "unknown error"}`,
				);
				setEndpointCfg((c) => (c ? { ...c, saving: false } : c));
				return;
			}
			setEndpointCfg(null);
			if (pendingConnect) await doConnect(agent);
		} catch (e) {
			setError(String((e as Error).message ?? e));
			setEndpointCfg((c) => (c ? { ...c, saving: false } : c));
		}
	}, [endpointCfg, doConnect, endpointConfigSet, endpointHello]);

	/** Re-check codex login after the user completes device-auth in the browser. */
	const confirmCodexLogin = useCallback(async () => {
		if (!codexAuth) return;
		setCodexAuth({ ...codexAuth, checking: true });
		try {
			const status = await transport.codexLoginStatus();
			if (!status.loggedIn) {
				setError(
					"Codex still not logged in — finish the browser sign-in, then retry.",
				);
				setCodexAuth((c) => (c ? { ...c, checking: false } : c));
				return;
			}
			const pending = codexAuth.pendingConnect;
			setCodexAuth(null);
			if (pending) await doConnect("codex");
		} catch (e) {
			setError(String((e as Error).message ?? e));
			setCodexAuth((c) => (c ? { ...c, checking: false } : c));
		}
	}, [codexAuth, doConnect]);

	/**
	 * Accept Anthropic's terms and install Claude Code, then continue exactly
	 * as a fresh selection would (login check, then connect).
	 */
	const installClaude = useCallback(async () => {
		if (!claudeLicense?.accepted) return;
		setClaudeLicense({ ...claudeLicense, installing: true });
		setError(null);
		try {
			await transport.claudeInstall();
		} catch (e) {
			setError(String((e as Error).message ?? e));
			setClaudeLicense((c) => (c ? { ...c, installing: false } : c));
			return;
		}
		setClaudeLicense(null);
		await selectAgent("claude");
	}, [claudeLicense, selectAgent]);

	/** Declining the terms leaves no agent selected. */
	const cancelClaudeLicense = useCallback(() => {
		if (claudeLicense?.installing) return;
		void selectAgent("");
	}, [claudeLicense, selectAgent]);

	/** Submit the pasted claude code; connect if the popup was gating one. */
	const submitClaudeCode = useCallback(async () => {
		if (!claudeAuth || !claudeAuth.code.trim()) return;
		setClaudeAuth({ ...claudeAuth, submitting: true });
		try {
			const status = await transport.claudeLoginComplete(claudeAuth.code);
			if (!status.loggedIn) {
				setError(
					status.detail === "Invalid code"
						? "Invalid code — copy the full code and try again."
						: "Claude login not completed — try again.",
				);
				setClaudeAuth((c) =>
					c ? { ...c, submitting: false, code: "" } : c,
				);
				return;
			}
			const pending = claudeAuth.pendingConnect;
			setClaudeAuth(null);
			if (pending) await doConnect("claude");
		} catch (e) {
			setError(String((e as Error).message ?? e));
			setClaudeAuth((c) => (c ? { ...c, submitting: false } : c));
		}
	}, [claudeAuth, doConnect]);

	/**
	 * Gear action: reconfigure/re-authenticate the current agent WITHOUT
	 * reconnecting (pendingConnect=false). pi reopens the endpoint form
	 * (base URL + API key); codex/claude restart their login flow.
	 */
	const openConfig = useCallback(async () => {
		setError(null);
		try {
			if (agentId === "pi") {
				const agent = agentId as "pi";
				const hello = await endpointHello(agent);
				if (hello.managed) {
					setError(MANAGED_PI_CONFIG_MESSAGE);
					return;
				}
				const cfg = await endpointConfigGet(agent).catch(() => ({
					baseUrl: undefined,
					apiKey: undefined,
					model: undefined,
				}));
				setEndpointCfg({
					agent,
					baseUrl: cfg.baseUrl ?? "",
					apiKey: cfg.apiKey ?? "",
					pendingConnect: false,
					saving: false,
				});
			} else if (agentId === "codex") {
				const auth = await transport.codexLoginDevice();
				setCodexAuth({
					url: auth.url,
					code: auth.code,
					pendingConnect: false,
					checking: false,
				});
			} else if (agentId === "claude") {
				const { url } = await transport.claudeLoginStart();
				setClaudeAuth({
					url,
					code: "",
					pendingConnect: false,
					submitting: false,
				});
			}
		} catch (e) {
			setError(String((e as Error).message ?? e));
		}
	}, [agentId, endpointConfigGet, endpointHello]);

	const agentName = useMemo(
		() => agents.find((a) => a.id === agentId)?.displayName ?? agentId,
		[agents, agentId],
	);

	// The model config option (a `select` of category/id "model"), if the agent
	// exposes one. Drives the header model dropdown.
	const modelOption = useMemo(() => {
		const opt = configOptions.find(
			(o) =>
				o.type === "select" &&
				(o.category === "model" || o.id === "model"),
		);
		return opt && opt.type === "select" ? opt : null;
	}, [configOptions]);

	// WHY: only managed Pi needs provider-prefix filtering. Codex, Claude, and
	// custom agents must keep the complete model catalog advertised over ACP.
	const modelChoices = useMemo(
		() => modelChoicesForAgent(modelOption, agentId, piManaged),
		[agentId, modelOption, piManaged],
	);

	const reasoningConfig = useMemo(
		() => managedReasoningConfig(configOptions),
		[configOptions],
	);

	/**
	 * Set the model through ACP, then re-apply the managed reasoning preference.
	 * Model changes can replace the advertised reasoning choices, so retaining
	 * stale configOptions here could display or submit an unsupported xhigh.
	 */
	const setModel = useCallback(
		async (value: string) => {
			const sessionId = sessionRef.current;
			if (!sessionId || !modelOption) return;
			try {
				const updated = await transport.setSessionConfigOption(
					sessionId,
					modelOption.id,
					value,
				);
				setConfigOptions(
					await configureSession(agentId, sessionId, updated),
				);
			} catch (e) {
				setError(String((e as Error).message ?? e));
			}
		},
		[agentId, configureSession, modelOption],
	);

	/** Persist and verify a user-selected reasoning effort via its real ACP id. */
	const setReasoningEffort = useCallback(
		async (value: ManagedReasoningEffort) => {
			const sessionId = sessionRef.current;
			if (
				!sessionId ||
				!reasoningConfig ||
				!reasoningConfig.choices.some(
					(choice) => choice.value === value,
				)
			) {
				return;
			}
			try {
				const updated = await transport.setSessionConfigOption(
					sessionId,
					reasoningConfig.option.id,
					value,
				);
				const confirmed = managedReasoningConfig(updated);
				if (!confirmed || confirmed.option.currentValue !== value) {
					throw new Error(
						`The ACP adapter did not apply reasoning effort ${value}.`,
					);
				}
				// WHY: preferences are intentionally per agent. A Codex choice
				// must never become the implicit Pi or Claude default.
				writeReasoningPreference(
					agentId,
					value,
					browserPreferenceStorage(),
				);
				setConfigOptions(updated);
			} catch (e) {
				setError(String((e as Error).message ?? e));
			}
		},
		[agentId, reasoningConfig],
	);

	/** Store the Thinking choice; Pi applies it on its next provider request. */
	const setPiThinking = useCallback(async (value: string) => {
		if (!isPiThinking(value)) return;
		try {
			await transport.setPiThinking(value);
			writeThinkingPreference(value, browserPreferenceStorage());
			setPiThinkingState(value);
		} catch (e) {
			setError(String((e as Error).message ?? e));
		}
	}, []);

	// WHY: managed Pi gets the Thinking selector instead of High/Extra high;
	// its `true` value keeps whatever effort Pi computed from that baseline.
	const showPiThinking = ready && agentId === "pi" && piManaged === true;

	return (
		<div className="app">
			<header className="topbar">
				{/* Keep agent/model/config changes frozen during a live turn:
				    switching the transport underneath an in-flight Pi request
				    would make Stop target the wrong ACP session. */}
				<select
					className="agent-select"
					aria-label="Agent"
					value={agentId}
					disabled={busy || running || agentLoadState !== "loaded" || agents.length === 0}
					onChange={(e) => void selectAgent(e.target.value)}
				>
					<option value="">Select agent</option>
					{agents.map((a) => (
						<option key={a.id} value={a.id}>
							{a.displayName}
						</option>
					))}
				</select>
				{connectionState === "connecting" ? (
					<span className="status">Connecting…</span>
				) : connectionState === "connected" ? (
					<span className="status">● {agentName}</span>
				) : null}
				{/* Model selector (config options exposed after connect). */}
				{ready && modelOption && modelChoices.length > 0 && (
					<select
						className="model-select"
						title="Model"
						value={modelOption.currentValue}
						disabled={busy || running}
						onChange={(e) => void setModel(e.target.value)}
					>
						{modelChoices.map((o) => (
							<option key={o.value} value={o.value}>
								{o.name}
							</option>
						))}
					</select>
				)}
				{showPiThinking && (
					<select
						className="reasoning-select"
						title="Thinking (reasoning_effort sent to the model)"
						aria-label="Thinking"
						value={piThinking}
						disabled={busy || running}
						onChange={(e) => void setPiThinking(e.target.value)}
					>
						{PI_THINKING_VALUES.map((value) => (
							<option key={value} value={value}>
								Thinking: {value}
							</option>
						))}
					</select>
				)}
				{ready && reasoningConfig && !showPiThinking && (
					<select
						className="reasoning-select"
						title="Reasoning effort"
						aria-label="Reasoning effort"
						value={reasoningConfig.option.currentValue}
						disabled={busy || running}
						onChange={(e) =>
							void setReasoningEffort(
								e.target.value as ManagedReasoningEffort,
							)
						}
					>
						{reasoningConfig.choices.map((choice) => (
							<option key={choice.value} value={choice.value}>
								{choice.name}
							</option>
						))}
					</select>
				)}
				{/* Gear: reconfigure endpoint (pi) or renew login
				    (codex/claude) for the selected agent. */}
				{/* WHY: Trustant Configure is the only credential/model owner
				    for managed Pi. Hiding its redundant gear avoids a control
				    that can only produce an error, while standalone Pi and the
				    Codex/Claude login-renewal actions remain available. */}
				{((agentId === "pi" && piManaged === false) ||
					agentId === "codex" ||
					agentId === "claude") && (
					<HeaderActionButton
						icon="settings"
						className="gear"
						label={
							agentId === "codex" || agentId === "claude"
								? `Renew ${agentName} login`
								: "Reconfigure Pi endpoint"
						}
						disabled={busy || running}
						onClick={() => void openConfig()}
					/>
				)}
				{ready && (
					<>
						<HeaderActionButton
							icon="new-session"
							label="New session"
							className="secondary header-action new-session-action"
							aria-busy={startingSession}
							disabled={busy || running}
							onClick={() => void newChat()}
						/>
						{agentId === "pi" && (
							<HeaderActionButton
								icon="history"
								label="Resume session"
								className="secondary header-action"
								disabled={busy || running}
								onClick={() => void openHistory()}
							/>
						)}
					</>
				)}
				<HeaderActionButton
					icon="notebook"
					label="Open templates"
					className="notebook-toggle"
					data-tour="notebook-toggle"
					disabled={notebookBusy}
					onClick={openNotebookPanel}
				/>
				<HeaderActionButton
					icon="run-next"
					label="Run next step"
					className="run-next"
					data-tour="run-next"
					// runAllActive is checked alongside busy, which flickers false
					// between steps and would otherwise let a sequence be
					// restarted on top of itself.
					// `running` too: pi queues a prompt sent during a turn, so a step
					// started then would wait silently behind it (#315).
					disabled={
						!ready ||
						busy ||
						running ||
						runAllActive ||
						notebookBusy ||
						!notebook?.selectedNodeId
					}
					onClick={runNextNotebookNode}
				/>
				<HeaderActionButton
					icon="run-all"
					label="Run all steps"
					className="run-all"
					data-tour="run-all"
					disabled={
						!ready ||
						busy ||
						running ||
						runAllActive ||
						notebookBusy ||
						!notebook?.nodes.some((node) => node.kind === "notebook")
					}
					onClick={() => void runAllNotebookNodes()}
				/>
			</header>

			{notebookPanelOpen && (
				<NotebookPanel
					index={notebookIndex}
					activeNotebook={notebook}
					localTemplate={localTemplate?.frontMatter ?? null}
					busy={notebookBusy}
					onRefresh={() => void refreshNotebookIndex()}
					onSelect={(entry) => void selectNotebook(entry)}
					onOpenLocal={openWorkingCopy}
					onSaveToGitHub={(name, file) =>
						void saveTemplateToGitHub(name, file)
					}
					onRemove={(entry) => void removeRemoteNotebook(entry)}
					onClose={() => setNotebookPanelOpen(false)}
				/>
			)}

			{providerNotice && (
				<div
					className={`provider-notice provider-notice--${providerNotice.kind}`}
					role="alert"
				>
					<div className="provider-notice__body">
						<strong className="provider-notice__title">
							{providerNotice.title}
						</strong>
						<span className="provider-notice__hint">{providerNotice.hint}</span>
						<code className="provider-notice__detail">
							{providerNotice.detail}
						</code>
					</div>
					<button
						type="button"
						className="provider-notice__close"
						aria-label="Dismiss"
						onClick={() => setProviderNotice(null)}
					>
						×
					</button>
				</div>
			)}

			{error && (
				// WHY: role="alert" makes screen readers announce the failure when it
				// appears, and the keyboard handler lets non-pointer users dismiss it.
				<div
					className="error"
					role="alert"
					tabIndex={0}
					onClick={() => setError(null)}
					onKeyDown={(e) => {
						if (e.key === "Enter" || e.key === " " || e.key === "Escape") {
							e.preventDefault();
							setError(null);
						}
					}}
				>
					{error}
				</div>
			)}

			{endpointCfg && (
				<Modal title="Configure Pi" onClose={() => setEndpointCfg(null)}>
					<p className="modal-desc">
						Couldn't connect. Enter an OpenAI-compatible
						endpoint: server base URL and API key.
					</p>
					<label className="modal-field">
						<span>Base URL</span>
						<input
							type="text"
							placeholder="https://api.openai.com/v1"
							value={endpointCfg.baseUrl}
							onChange={(e) =>
								setEndpointCfg({
									...endpointCfg,
									baseUrl: e.target.value,
								})
							}
						/>
					</label>
					<label className="modal-field">
						<span>API Key</span>
						<input
							type="password"
							placeholder="sk-…"
							value={endpointCfg.apiKey}
							onChange={(e) =>
								setEndpointCfg({
									...endpointCfg,
									apiKey: e.target.value,
								})
							}
						/>
					</label>
					<div className="modal-actions">
						<button
							className="secondary"
							onClick={() => setEndpointCfg(null)}
						>
							Cancel
						</button>
						<button
							onClick={() => void saveEndpointConfig()}
							disabled={
								endpointCfg.saving ||
								!endpointCfg.baseUrl.trim() ||
								!endpointCfg.apiKey.trim()
							}
						>
							{endpointCfg.saving
								? "Testing…"
								: endpointCfg.pendingConnect
									? "Save & Connect"
									: "Save"}
						</button>
					</div>
				</Modal>
			)}

			{codexAuth && (
				<Modal title="Sign in to Codex" onClose={() => setCodexAuth(null)}>
					<p className="modal-desc">
						Open this URL and enter the one-time code to
						authenticate with ChatGPT:
					</p>
					<div className="modal-field">
						<span>URL</span>
						<a
							href={codexAuth.url}
							target="_blank"
							rel="noreferrer"
						>
							{codexAuth.url}
						</a>
					</div>
					<div className="modal-field">
						<span>Code</span>
						<code className="auth-code">{codexAuth.code}</code>
					</div>
					<div className="modal-actions">
						<button
							className="secondary"
							onClick={() => setCodexAuth(null)}
						>
							Cancel
						</button>
						<button
							onClick={() => void confirmCodexLogin()}
							disabled={codexAuth.checking}
						>
							{codexAuth.checking
								? "Checking…"
								: "Ho completato"}
						</button>
					</div>
				</Modal>
			)}

			{claudeLicense && (
				<Modal title="Install Claude Code" onClose={cancelClaudeLicense}>
					<p className="modal-desc">
						Claude Code is Anthropic software and is not
						included in Trustant. To use it, review and accept
						Anthropic&apos;s Commercial Terms; Trustant then
						installs it from npm on this machine.
					</p>
					{/* Not an iframe: anthropic.com forbids framing
					    (X-Frame-Options: SAMEORIGIN), so it would render
					    blank. The terms open in a new tab instead. */}
					<div className="modal-field">
						<span>Terms</span>
						<a
							href={claudeLicense.termsUrl}
							target="_blank"
							rel="noreferrer"
						>
							Anthropic Commercial Terms of Service
						</a>
					</div>
					<div className="modal-field">
						<span>Packages</span>
						<code>{claudeLicense.specs.join(", ")}</code>
					</div>
					<label className="modal-field">
						<input
							type="checkbox"
							checked={claudeLicense.accepted}
							disabled={claudeLicense.installing}
							onChange={(e) =>
								setClaudeLicense({
									...claudeLicense,
									accepted: e.target.checked,
								})
							}
						/>
						<span>
							I have read and accept Anthropic&apos;s
							Commercial Terms
						</span>
					</label>
					<div className="modal-actions">
						<button
							className="secondary"
							onClick={cancelClaudeLicense}
							disabled={claudeLicense.installing}
						>
							Cancel
						</button>
						<button
							onClick={() => void installClaude()}
							disabled={
								!claudeLicense.accepted ||
								claudeLicense.installing
							}
						>
							{claudeLicense.installing
								? "Installing…"
								: "Accept and install"}
						</button>
					</div>
				</Modal>
			)}

			{claudeAuth && (
				<Modal title="Sign in to Claude" onClose={() => setClaudeAuth(null)}>
					<p className="modal-desc">
						Open this URL, sign in, then paste the code shown by
						the browser:
					</p>
					<div className="modal-field">
						<span>URL</span>
						<a
							href={claudeAuth.url}
							target="_blank"
							rel="noreferrer"
						>
							{claudeAuth.url}
						</a>
					</div>
					<label className="modal-field">
						<span>Code</span>
						<input
							type="text"
							placeholder="Paste code here"
							value={claudeAuth.code}
							autoFocus
							onChange={(e) =>
								setClaudeAuth({
									...claudeAuth,
									code: e.target.value,
								})
							}
							onKeyDown={(e) => {
								if (e.key === "Enter")
									void submitClaudeCode();
							}}
						/>
					</label>
					<div className="modal-actions">
						<button
							className="secondary"
							onClick={() => setClaudeAuth(null)}
						>
							Cancel
						</button>
						<button
							onClick={() => void submitClaudeCode()}
							disabled={
								claudeAuth.submitting ||
								!claudeAuth.code.trim()
							}
						>
							{claudeAuth.submitting
								? "Signing in…"
								: "Complete"}
						</button>
					</div>
				</Modal>
			)}

			{historyOpen && (
				<Modal title="Pi sessions" onClose={closeHistory} className="history-modal">
					<p className="modal-desc">
						Resume a session stored by Pi for this workbench.
					</p>
					{historyError && (
						<div className="session-error" role="alert">
							{historyError}
						</div>
					)}
					<div className="session-list">
						{historyLoading ? (
							<div className="empty">Loading sessions…</div>
						) : sessions.length === 0 ? (
							<div className="empty">
								No resumable sessions found.
							</div>
						) : (
							sessions.map((session) => (
								<div
									key={session.sessionId}
									className="session-row"
								>
									<button
										className="session-resume"
										disabled={Boolean(
											deletingSessionId,
										)}
										onClick={() =>
											void loadHistorySession(session)
										}
									>
										<span>
											{session.title ||
												"Untitled session"}
										</span>
										<small>
											{session.updatedAt
												? new Date(
														session.updatedAt,
													).toLocaleString()
												: session.sessionId}
										</small>
									</button>
									<button
										className="session-delete"
										aria-label={`Delete session ${
											session.title ||
											"Untitled session"
										}`}
										title={
											session.sessionId ===
											sessionRef.current
												? "Start a new session before deleting the active session"
												: "Delete session"
										}
										disabled={
											Boolean(deletingSessionId) ||
											session.sessionId ===
												sessionRef.current
										}
										onClick={() => {
											setDeleteCandidate(session);
											setHistoryError(null);
										}}
									>
										×
									</button>
								</div>
							))
						)}
					</div>
					{deleteCandidate && (
						<div className="session-delete-confirm">
							<span>
								Delete “
								{deleteCandidate.title ||
									"Untitled session"}
								” permanently?
							</span>
							<div>
								<button
									className="secondary"
									disabled={Boolean(deletingSessionId)}
									onClick={() => setDeleteCandidate(null)}
								>
									Cancel
								</button>
								<button
									className="danger"
									disabled={Boolean(deletingSessionId)}
									onClick={() =>
										void deleteHistorySession()
									}
								>
									{deletingSessionId
										? "Deleting…"
										: "Delete"}
								</button>
							</div>
						</div>
					)}
					<div className="modal-actions">
						<button
							className="secondary"
							disabled={Boolean(deletingSessionId)}
							onClick={closeHistory}
						>
							Close
						</button>
					</div>
				</Modal>
			)}

			<div
				className="messages"
				ref={scrollRef}
				role="region"
				aria-label="Conversation"
				tabIndex={-1}
				onScroll={handleChatScroll}
			>
				{startingSession && (
					<div className="empty">Starting a new session…</div>
				)}
				{!startingSession && turns.map((t, index) => (
					<TurnView
						key={t.id}
						turn={t}
						liveToolText={liveToolText.get(t.id)}
						laterTurns={turns.slice(index + 1)}
						active={running}
						onPin={
							t.kind === "user" && !busy
								? () => pinTurnAsTemplateStep(t)
								: undefined
						}
						// Pinning is the only way to start a template, so the
						// control says which of the two it is about to do.
						pinLabel={notebook ? "Add to template" : "New template"}
					/>
				))}
				{notebook?.nodes.map((node) => (
					<NotebookNodeView
						key={node.id}
						node={node}
						liveToolText={liveToolText}
						selected={notebook.selectedNodeId === node.id}
						editing={editingNotebookNode === node.id}
						running={runningNotebookNode === node.id}
						moving={movingNotebookNode === node.id}
						// `running` disables step Run while an agent turn is live,
						// which pi would otherwise queue behind it (#315).
						busy={busy || notebookBusy || running}
						onSelect={() =>
							setNotebook((state) =>
								state
									? { ...state, selectedNodeId: node.id }
									: state,
							)
						}
						onRun={() =>
							void executeNotebookNode(node.id, node.prompt, true)
						}
						onEdit={() => editNotebookNode(node)}
						onSaveEdit={(prompt) =>
							saveEditedNotebookNode(node.id, prompt)
						}
						onCancelEdit={cancelEditNotebookNode}
						onRemove={() => removeNode(node)}
						onPin={() => pinNode(node.id)}
						onMove={() => startMoveNotebookNode(node.id)}
						onMoveKey={(key) => handleMoveKey(node.id, key)}
					/>
				))}
				{permission && (
					<div
						className="permission"
						ref={permissionRef}
						data-request-id={permission.requestId}
						role="group"
						aria-labelledby="permission-title"
						tabIndex={-1}
					>
						<div className="perm-title" id="permission-title">Permission required: {permission.title}</div>
						<div className="perm-options">
							{permission.options.map((o) => (
								<button
									key={o.optionId}
									onClick={(event) => {
										// The second click of a double click must not answer
										// the request that takes this one's place.
										if (event.detail <= 1) void respond(o.optionId);
									}}
								>
									{o.name}
								</button>
							))}
						</div>
					</div>
				)}
				{!ready && !busy && turns.length === 0 && (
					<div className="empty">
						{agentLoadState === "loading" ? (
							<span role="status">Loading agents…</span>
						) : agentLoadState === "error" ? (
							<>
								<span role="alert">Could not load agents. Try again.</span>{" "}
								<button type="button" onClick={retryAgents}>Retry</button>
							</>
						) : agents.length === 0 ? (
							<>
								<span role="status">No agents available. Configure an agent and try again.</span>{" "}
								<button type="button" onClick={retryAgents}>Retry</button>
							</>
						) : (
							"Please Select Agent"
						)}
					</div>
				)}
				{ready && !startingSession && turns.length === 0 && !notebook && (
					<div className="empty">
						Connected to {agentName}. Send a message to start.
					</div>
				)}
			</div>

			<div className="activity" role="status" aria-live="polite">
				{startingSession && !running && !permission && (
					<>
						<span className="activity-spinner" aria-hidden="true" />
						<span>Starting a new session…</span>
					</>
				)}
				{(running || permission) && (
					<>
						{!permission && <span className="activity-spinner" aria-hidden="true" />}
						<span>
							{permission
								? "Waiting for permission"
								: !shellRunning && streamStatus === "reconnecting"
									? "Reconnecting…"
									: !shellRunning && streamStatus === "waiting"
										? "Waiting for an update…"
										: activity?.label || "Working"}
						</span>
						{turnProgress && !permission && (
							<span className="activity-progress" aria-hidden="true">
								{turnProgress}
							</span>
						)}
						{/* Keep per-second timer updates out of the status announcement. */}
						<span className="activity-elapsed" aria-hidden="true">
							{formatElapsed(elapsedSeconds)}
						</span>
					</>
				)}
			</div>

			{(() => {
				const notices = [
					contextUsage && contextUsage.sessionId === sessionRef.current
						? contextNotice(contextUsage.used, contextUsage.size)
						: "",
					running && !permission ? slowTurnHint(elapsedSeconds) : "",
					mcpBlockNotice([
						...liveToolText.values(),
						...turns.flatMap((t) => (t.kind === "tool" ? [t.title] : [])),
					]),
					silentTurnNotice(
						turns.map((t) => ({
							kind: t.kind,
							id: t.id,
							title: t.kind === "tool" ? t.title : undefined,
							status: t.kind === "tool" ? t.status : undefined,
							text: t.kind === "tool" ? undefined : t.text,
						})),
						liveToolText,
						// `busy` covers a history that is still being replayed.
						busy || running || shellRunning,
					),
				].filter(Boolean);
				return notices.length > 0 ? (
					<div className="activity-notices" role="status">
						{notices.map((text) => (
							<div key={text}>{text}</div>
						))}
					</div>
				) : null;
			})()}

			<footer className="composer">
				<textarea
					ref={textareaRef}
					aria-label="Message the agent"
					rows={1}
					value={input}
					placeholder={
						ready ? READY_COMPOSER_PLACEHOLDER : agentLoadState === "loading" ? "Loading agents…" : agentLoadState === "error" ? "Agent list unavailable" : agents.length === 0 ? "No agents available" : "Please Select Agent"
					}
					disabled={!ready || busy || running || notebookBusy}
					onChange={(e) => handleComposerChange(e.target.value)}
					onKeyDown={(e) => {
						if (navigateComposerHistory(e)) return;
						if (e.key === "Enter" && !e.shiftKey) {
							e.preventDefault();
							void send();
						}
					}}
				/>
				{running && shellRunning ? (
					<button disabled>Running…</button>
				) : running || runAllActive ? (
					// runAllActive keeps Stop reachable in the gap between two
					// steps, where `running` is false but the sequence is still
					// in flight.
					<button
						className="stop"
						ref={stopButtonRef}
						onClick={() => void stop()}
						disabled={stopping}
					>
						{stopping ? "Stopping…" : "Stop"}
					</button>
				) : (
					<button
						onClick={() => void send()}
						disabled={!ready || busy || notebookBusy || !input.trim()}
					>
						Send
					</button>
				)}
			</footer>
		</div>
	);
}

function formatElapsed(seconds: number): string {
	const minutes = Math.floor(seconds / 60);
	const remainder = seconds % 60;
	return minutes > 0
		? `${minutes}:${String(remainder).padStart(2, "0")}`
		: `${remainder}s`;
}

// ---- turn rendering -------------------------------------------------------

type CopyState = "idle" | "copied" | "failed";

function CopyAction({
	text,
	code = false,
}: {
	text: string;
	code?: boolean;
}): React.ReactElement {
	const [state, setState] = useState<CopyState>("idle");
	const resetTimerRef = useRef<number | null>(null);

	useEffect(
		() => () => {
			if (resetTimerRef.current !== null) {
				window.clearTimeout(resetTimerRef.current);
			}
		},
		[],
	);

	const handleCopy = useCallback(async () => {
		const copied = await copyText(text);
		setState(copied ? "copied" : "failed");
		if (resetTimerRef.current !== null) {
			window.clearTimeout(resetTimerRef.current);
		}
		resetTimerRef.current = window.setTimeout(
			() => setState("idle"),
			copied ? 1600 : 3000,
		);
	}, [text]);

	const label =
		state === "copied"
			? "Copied"
			: state === "failed"
				? "Copy failed"
				: "Copy";
	return (
		<button
			type="button"
			className={`copy-action${code ? " code-copy-action" : ""} state-${state}`}
			aria-label={code ? "Copy code block" : "Copy message"}
			title={label}
			onClick={() => void handleCopy()}
		>
			{label}
		</button>
	);
}

function reactNodeText(node: React.ReactNode): string {
	if (typeof node === "string" || typeof node === "number") {
		return String(node);
	}
	if (Array.isArray(node)) return node.map(reactNodeText).join("");
	if (React.isValidElement(node)) {
		const props = node.props as { children?: React.ReactNode };
		return reactNodeText(props.children);
	}
	return "";
}

function CopyablePre({
	children,
}: {
	children?: React.ReactNode;
}): React.ReactElement {
	const code = reactNodeText(children).replace(/\n$/, "");
	return (
		<div className="markdown-code-block">
			{code && <CopyAction text={code} code />}
			<pre>{children}</pre>
		</div>
	);
}

function TurnView({
	turn,
	liveToolText,
	laterTurns,
	active,
	onPin,
	pinLabel = "New template",
}: {
	turn: Turn;
	liveToolText?: string;
	laterTurns: Turn[];
	active: boolean;
	/** Promote this message into a template step; absent when unavailable. */
	onPin?: () => void;
	/** Wording for the pin control; the caller knows whether one is loaded. */
	pinLabel?: string;
}): React.ReactElement | null {
	if (turn.kind === "user") {
		return (
			<div className="turn user">
				<div className="bubble">{turn.text}</div>
				<div className="turn-actions">
					<CopyAction text={turn.text} />
					{onPin && (
						// Same affordance as Copy: a quiet inline action on the
						// message, not a primary control.
						<button
							className="copy-action"
							title={pinLabel}
							onClick={onPin}
						>
							{pinLabel}
						</button>
					)}
				</div>
			</div>
		);
	}
	if (turn.kind === "assistant") {
		return (
			<div className="turn assistant">
				{turn.thoughts && (
					<details className="thoughts">
						<summary>Reasoning</summary>
						<div className="thought-body">{turn.thoughts}</div>
					</details>
				)}
				{turn.text && (
					<div className="bubble markdown">
						<ReactMarkdown
							remarkPlugins={[remarkGfm]}
							components={{ pre: CopyablePre }}
						>
							{turn.text}
						</ReactMarkdown>
					</div>
				)}
				{turn.text && (
					<div className="turn-actions">
						{/* Copy the source Markdown, not rendered innerText, so
						    fenced code and structure survive the round-trip. */}
						<CopyAction text={turn.text} />
					</div>
				)}
			</div>
		);
	}
	if (turn.kind === "shell") {
		return (
			<div className="turn assistant shell">
				<div className="bubble markdown">
					<CopyablePre>{turn.text}</CopyablePre>
				</div>
			</div>
		);
	}
	// tool
	const presentation = toolStatusPresentation(
		turn,
		laterTurns.filter(
			(candidate): candidate is ToolTurn => candidate.kind === "tool",
		),
		active,
	);
	return (
		<div
			className={`turn tool status-${presentation.status}`}
			data-acp-status={presentation.rawStatus}
			title={`${turn.title} - ACP status: ${presentation.rawStatus}`}
		>
			<span className="tool-icon">🛠</span>
			<span className="tool-title">{turn.title}</span>
			<span className="tool-status">{presentation.label}</span>
			<ToolOutputDisclosure text={liveToolText} />
		</div>
	);
}
