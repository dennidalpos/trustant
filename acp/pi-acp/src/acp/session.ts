import type {
  ContentBlock,
  McpServer,
  PermissionOption,
  SessionUpdate,
  ToolCallContent,
  ToolCallLocation,
  ToolKind
} from '@agentclientprotocol/sdk'
import { RequestError } from '@agentclientprotocol/sdk'
import type { AgentSideConnection } from './sdk-compat.js'
import { readFileSync } from 'node:fs'
import { isAbsolute, resolve as resolvePath } from 'node:path'
import { PiRpcProcess, PiRpcSpawnError, type PiRpcEvent } from '../pi-rpc/process.js'
import type { EffectivePiLaunchConfig } from '../pi-rpc/launch-config.js'
import { maybeAuthRequiredError } from './auth-required.js'
import { SessionStore } from './session-store.js'
import { expandSlashCommand, type FileSlashCommand } from './slash-commands.js'
import {
  bashCommand,
  bashExitCode,
  bashOutputDelta,
  bashResultText,
  bashTerminalContent,
  bashTerminalExitMeta,
  bashTerminalInfoMeta,
  bashTerminalOutputMeta,
  isBashTool
} from './translate/bash.js'
import { toolResultToText } from './translate/pi-tools.js'

type SessionCreateParams = {
  cwd: string
  mcpServers: McpServer[]
  conn: AgentSideConnection
  fileCommands?: import('./slash-commands.js').FileSlashCommand[]
  piCommand?: string
  launchConfig?: EffectivePiLaunchConfig
}

export type StopReason = 'end_turn' | 'cancelled' | 'error'

// Slow local models can stay silent for minutes, hence the generous default. 0 disables the watchdog.
const DEFAULT_TURN_IDLE_TIMEOUT_MS = 10 * 60_000

function turnIdleTimeoutFromEnv(): number {
  const raw = process.env.PI_ACP_TURN_IDLE_TIMEOUT_MS
  if (raw === undefined || raw.trim() === '') return DEFAULT_TURN_IDLE_TIMEOUT_MS
  const value = Number(raw)
  return Number.isFinite(value) && value >= 0 ? value : DEFAULT_TURN_IDLE_TIMEOUT_MS
}

// How often pi is asked whether it is idle when its events do not announce the end of a turn.
const DEFAULT_IDLE_CHECK_MS = 2_000

type PendingTurn = {
  resolve: (reason: StopReason) => void
  reject: (err: unknown) => void
  /** pi answered the prompt command; before that an idle pi may still be about to start the run. */
  accepted: boolean
  /** An agent run started during this turn. */
  started: boolean
}

type QueuedTurn = {
  message: string
  images: unknown[]
  resolve: (reason: StopReason) => void
  reject: (err: unknown) => void
}

type PermissionResponse = Awaited<ReturnType<AgentSideConnection['requestPermission']>>

const CONFIRM_PERMISSION_OPTIONS: PermissionOption[] = [
  { optionId: 'yes', name: 'Yes', kind: 'allow_once' },
  { optionId: 'no', name: 'No', kind: 'reject_once' }
]
const EXTENSION_UI_RAW_INPUT_KEYS = ['title', 'message', 'options', 'placeholder', 'prefill'] as const
const CHOICE_OPTION_PREFIX = 'choice-'

function findUniqueLineNumber(text: string, needle: string): number | undefined {
  if (!needle) return undefined

  const first = text.indexOf(needle)
  if (first < 0) return undefined

  const second = text.indexOf(needle, first + needle.length)
  if (second >= 0) return undefined

  let line = 1
  for (let i = 0; i < first; i += 1) {
    if (text.charCodeAt(i) === 10) line += 1
  }
  return line
}

function getToolPath(args: unknown): string | undefined {
  const record = args as { path?: unknown; file_path?: unknown } | null | undefined
  if (typeof record?.path === 'string') return record.path
  if (typeof record?.file_path === 'string') return record.file_path
  return undefined
}

// Match pi's current edit schema: { path, edits: [{ oldText, newText }] }, with
// legacy top-level oldText/newText still accepted. Pi also normalizes stringified edits.
// https://github.com/badlogic/pi-mono/blob/main/packages/coding-agent/src/core/tools/edit.ts
function getParsedEdits(args: unknown): Array<{ oldText: string; newText: string }> {
  const record = args as { oldText?: unknown; newText?: unknown; edits?: unknown } | null | undefined
  const parsed: Array<{ oldText: string; newText: string }> = []

  if (typeof record?.oldText === 'string' && typeof record?.newText === 'string') {
    parsed.push({ oldText: record.oldText, newText: record.newText })
  }

  let edits = record?.edits
  if (typeof edits === 'string') {
    try {
      edits = JSON.parse(edits) as unknown
    } catch {
      edits = undefined
    }
  }

  if (Array.isArray(edits)) {
    for (const edit of edits) {
      const item = edit as { oldText?: unknown; newText?: unknown } | null | undefined
      if (typeof item?.oldText === 'string' && typeof item?.newText === 'string') {
        parsed.push({ oldText: item.oldText, newText: item.newText })
      }
    }
  }

  return parsed
}

function getEditOldTexts(args: unknown): string[] {
  const record = args as { oldText?: unknown; edits?: unknown } | null | undefined
  const oldTexts = getParsedEdits(args).map(edit => edit.oldText)

  if (typeof record?.oldText === 'string' && !oldTexts.includes(record.oldText)) oldTexts.push(record.oldText)

  let edits = record?.edits
  if (typeof edits === 'string') {
    try {
      edits = JSON.parse(edits) as unknown
    } catch {
      edits = undefined
    }
  }

  if (Array.isArray(edits)) {
    for (const edit of edits) {
      const oldText = (edit as { oldText?: unknown } | null | undefined)?.oldText
      if (typeof oldText === 'string' && !oldTexts.includes(oldText)) oldTexts.push(oldText)
    }
  }

  return oldTexts
}

function toToolCallLocations(args: unknown, cwd: string, line?: number): ToolCallLocation[] | undefined {
  const path = getToolPath(args)
  if (!path) return undefined

  const resolvedPath = isAbsolute(path) ? path : resolvePath(cwd, path)
  return [{ path: resolvedPath, ...(typeof line === 'number' ? { line } : {}) }]
}

export class SessionManager {
  private sessions = new Map<string, PiAcpSession>()
  private readonly store = new SessionStore()

  /** Dispose all sessions and their underlying pi subprocesses. */
  disposeAll(): void {
    for (const [id] of this.sessions) this.close(id)
  }

  /** Get a registered session if it exists (no throw). */
  maybeGet(sessionId: string): PiAcpSession | undefined {
    return this.sessions.get(sessionId)
  }

  /**
   * Dispose a session's underlying pi process and remove it from the manager.
   * Used when clients explicitly reload a session and we want a fresh pi subprocess.
   */
  close(sessionId: string): void {
    const s = this.sessions.get(sessionId)
    if (!s) return
    try {
      s.proc.dispose?.()
    } catch {
      // ignore
    }
    this.sessions.delete(sessionId)
  }

  /** Close all sessions except the one with `keepSessionId`. */
  closeAllExcept(keepSessionId: string): void {
    for (const [id] of this.sessions) {
      if (id === keepSessionId) continue
      this.close(id)
    }
  }

  async create(params: SessionCreateParams): Promise<PiAcpSession> {
    // Let pi manage session persistence in its default location (~/.pi/agent/sessions/...)
    // so sessions are visible to the regular `pi` CLI.
    let proc: PiRpcProcess
    try {
      proc = await PiRpcProcess.spawn({
        cwd: params.cwd,
        piCommand: params.piCommand,
        launchConfig: params.launchConfig
      })
    } catch (e) {
      if (e instanceof PiRpcSpawnError) {
        throw RequestError.internalError({ code: e.code }, e.message)
      }
      throw e
    }

    let state: any
    try {
      state = (await proc.getState()) as any
    } catch {
      state = null
    }

    const sessionId = typeof state?.sessionId === 'string' ? state.sessionId : crypto.randomUUID()
    const sessionFile = typeof state?.sessionFile === 'string' ? state.sessionFile : null

    if (sessionFile) {
      this.store.upsert({ sessionId, cwd: params.cwd, sessionFile })
    }

    const session = new PiAcpSession({
      sessionId,
      cwd: params.cwd,
      mcpServers: params.mcpServers,
      proc,
      conn: params.conn,
      fileCommands: params.fileCommands ?? [],
      launchConfig: params.launchConfig
    })

    this.sessions.set(sessionId, session)
    return session
  }

  get(sessionId: string): PiAcpSession {
    const s = this.sessions.get(sessionId)
    if (!s) throw RequestError.invalidParams(`Unknown sessionId: ${sessionId}`)
    return s
  }

  /**
   * Used by session/load: create a session object bound to an existing sessionId/proc
   * if it isn't already registered.
   */
  getOrCreate(sessionId: string, params: SessionCreateParams & { proc: PiRpcProcess }): PiAcpSession {
    const existing = this.sessions.get(sessionId)
    if (existing) return existing

    const session = new PiAcpSession({
      sessionId,
      cwd: params.cwd,
      mcpServers: params.mcpServers,
      proc: params.proc,
      conn: params.conn,
      fileCommands: params.fileCommands ?? [],
      launchConfig: params.launchConfig
    })

    this.sessions.set(sessionId, session)
    return session
  }
}

export class PiAcpSession {
  readonly sessionId: string
  readonly cwd: string
  readonly mcpServers: McpServer[]

  private startupInfo: string | null = null
  private startupInfoSent = false

  readonly proc: PiRpcProcess
  private readonly conn: AgentSideConnection
  private readonly fileCommands: FileSlashCommand[]

  // Used to map abort semantics to ACP stopReason.
  // Applies to the currently running turn.
  private cancelRequested = false

  // Current in-flight turn (if any). Additional prompts are queued.
  private pendingTurn: PendingTurn | null = null
  private readonly turnQueue: QueuedTurn[] = []
  // Track tool call statuses and ensure they are monotonic (pending -> in_progress -> completed).
  // Some pi events can arrive out of order (e.g. late toolcall_* deltas after execution starts),
  // and clients may hide progress if we ever downgrade back to `pending`.
  private currentToolCalls = new Map<string, 'pending' | 'in_progress'>()

  // pi can emit multiple `turn_end` events for a single user prompt (e.g. after tool_use).
  // The overall agent loop completes when `agent_settled` is emitted (`agent_end` on pi before 0.75.4).
  private inAgentLoop = false
  private activityState = 'idle'
  // Last provider error of the running turn (assistant message_end with
  // stopReason "error"). Published once, when the turn finishes, so a failed
  // attempt that pi later retries successfully never reaches the UI
  // (trustant-pi-acp 0ce307a, trustant#206).
  private lastProviderError: string | null = null

  // For ACP diff support: capture file contents before edit/write mutations,
  // then emit ToolCallContent {type:"diff"}. Compatible structured edit/write
  // events may need to be implemented in pi in the future.
  private fileSnapshots = new Map<string, { path: string; oldText: string | null }>()
  private fileMutationToolCallIds = new Set<string>()
  private bashToolCallIds = new Set<string>()
  private bashOutputSnapshots = new Map<string, string>()

  // Ensure `session/update` notifications are sent in order and can be awaited
  // before completing a `session/prompt` request.
  private lastEmit: Promise<void> = Promise.resolve()

  // Launch options this session's pi was started with; reused when pi is respawned after a stall.
  readonly launchConfig?: EffectivePiLaunchConfig
  private readonly idleTimeoutMs: number
  private lastEventAt = Date.now()
  private watchdog: NodeJS.Timeout | null = null
  private readonly idleCheckMs: number
  private idleCheck: NodeJS.Timeout | null = null

  constructor(opts: {
    sessionId: string
    cwd: string
    mcpServers: McpServer[]
    proc: PiRpcProcess
    conn: AgentSideConnection
    fileCommands?: FileSlashCommand[]
    launchConfig?: EffectivePiLaunchConfig
    idleTimeoutMs?: number
    idleCheckMs?: number
  }) {
    this.sessionId = opts.sessionId
    this.cwd = opts.cwd
    this.mcpServers = opts.mcpServers
    this.proc = opts.proc
    this.conn = opts.conn
    this.fileCommands = opts.fileCommands ?? []
    this.launchConfig = opts.launchConfig
    this.idleTimeoutMs = opts.idleTimeoutMs ?? turnIdleTimeoutFromEnv()
    this.idleCheckMs = opts.idleCheckMs ?? DEFAULT_IDLE_CHECK_MS

    this.proc.onEvent(ev => {
      this.lastEventAt = Date.now()
      this.handlePiEvent(ev)
    })
    this.proc.onExit?.(() => {
      void this.abandonTurn('error', 'Pi stopped unexpectedly. It will restart with your next message.')
    })
  }

  /**
   * WHY: a wedged pi (no provider connection, no events) would keep the turn in "Thinking" and
   * Stop in "Stopping" forever. The turn is abandoned and pi is killed; the agent respawns it
   * on the next prompt from the persisted session file.
   */
  private startWatchdog(): void {
    this.stopWatchdog()
    this.lastEventAt = Date.now()
    if (this.idleTimeoutMs <= 0) return

    const interval = Math.min(Math.max(Math.floor(this.idleTimeoutMs / 10), 20), 5_000)
    this.watchdog = setInterval(() => {
      if (!this.pendingTurn) return this.stopWatchdog()
      // A running tool (e.g. a long build) is silent by nature; only model/provider silence is a stall.
      for (const status of this.currentToolCalls.values()) if (status === 'in_progress') return
      if (Date.now() - this.lastEventAt < this.idleTimeoutMs) return

      const minutes = Math.max(1, Math.round(this.idleTimeoutMs / 60_000))
      void this.abandonTurn(
        'error',
        `Pi did not respond for ${this.idleTimeoutMs >= 60_000 ? `${minutes} min` : `${Math.round(this.idleTimeoutMs / 1000)} s`}, so the turn was stopped. Pi will restart with your next message.`
      )
    }, interval)
    this.watchdog.unref?.()
  }

  private stopWatchdog(): void {
    if (this.watchdog) clearInterval(this.watchdog)
    this.watchdog = null
  }

  private stopIdleCheck(): void {
    if (this.idleCheck) clearTimeout(this.idleCheck)
    this.idleCheck = null
  }

  private scheduleIdleCheck(): void {
    const turn = this.pendingTurn
    this.stopIdleCheck()
    if (!turn) return
    this.idleCheck = setTimeout(() => void this.finishIfIdle(turn), this.idleCheckMs)
    this.idleCheck.unref?.()
  }

  /**
   * Ends `turn` once pi reports that it is idle, and asks again later while it is not.
   *
   * WHY: not every turn ends with `agent_settled`: an extension command runs no agent at all, and
   * pi before 0.80.4 does not send the event. Pi counts a run as streaming until it settles, so the
   * check never ends a turn that is still retrying or compacting.
   */
  private async finishIfIdle(turn: PendingTurn): Promise<void> {
    let busy = true
    try {
      const state = (await this.proc.getState()) as { isStreaming?: unknown; isCompacting?: unknown } | null
      busy = state?.isStreaming === true || state?.isCompacting === true
    } catch {
      // Ask again; the exit handler or the watchdog ends the turn if pi is gone.
    }
    if (this.pendingTurn !== turn) return
    if (busy || !turn.accepted) this.scheduleIdleCheck()
    else this.finishTurn()
  }

  /** Ends the running turn normally and starts the next queued prompt, if any. */
  private finishTurn(): void {
    const turn = this.pendingTurn
    this.stopIdleCheck()
    // trustant#206: publish the provider error of the run once, at its real end.
    const providerError = this.cancelRequested ? null : this.lastProviderError
    this.lastProviderError = null
    if (providerError && turn) this.emitProviderError(providerError)
    this.emitActivity('idle', 'Idle', false)
    // Ensure all updates derived from pi events are delivered before we resolve
    // the ACP `session/prompt` request.
    void this.flushEmits().finally(() => {
      // Already finished or abandoned while the updates were being delivered.
      if (this.pendingTurn !== turn) return

      const reason: StopReason = this.cancelRequested ? 'cancelled' : 'end_turn'
      turn?.resolve(reason)
      this.pendingTurn = null
      this.stopWatchdog()
      this.inAgentLoop = false
      void this.emitContextUsage()

      // Start next queued prompt, if any.
      const next = this.turnQueue.shift()
      if (next) {
        this.emit({
          sessionUpdate: 'agent_message_chunk',
          content: { type: 'text', text: `Starting queued message. (${this.turnQueue.length} remaining)` }
        })
        this.startTurn(next)
      } else {
        this.emit({
          sessionUpdate: 'session_info_update',
          _meta: { piAcp: { queueDepth: 0, running: false } }
        })
      }
    })
  }

  /** Ends the running turn with `reason`, kills pi and drops queued prompts. No-op without a running turn. */
  private async abandonTurn(reason: StopReason, text: string): Promise<void> {
    const turn = this.pendingTurn
    if (!turn) return
    this.pendingTurn = null
    this.stopWatchdog()
    this.stopIdleCheck()
    this.inAgentLoop = false
    this.currentToolCalls.clear()

    try {
      this.proc.dispose?.('SIGKILL')
    } catch {
      // already gone
    }

    const queued = this.turnQueue.splice(0, this.turnQueue.length)
    this.emit({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } })
    this.activityState = 'idle'
    this.emitActivity('idle', 'Idle', false)
    this.emit({ sessionUpdate: 'session_info_update', _meta: { piAcp: { queueDepth: 0, running: false } } })
    await this.flushEmits()

    turn.resolve(reason)
    for (const t of queued) t.resolve(reason)
  }

  setStartupInfo(text: string) {
    this.startupInfo = text
    this.startupInfoSent = false
  }

  /**
   * Best-effort attempt to send startup info outside of a prompt turn.
   * Some clients (e.g. Zed) may only render agent messages once the UI is ready;
   * callers can invoke this shortly after session/new returns.
   */
  sendStartupInfoIfPending(): void {
    if (this.startupInfoSent || !this.startupInfo) return
    this.startupInfoSent = true

    this.emit({
      sessionUpdate: 'agent_message_chunk',
      content: { type: 'text', text: this.startupInfo }
    })
  }

  async prompt(message: string, images: unknown[] = []): Promise<StopReason> {
    // pi RPC mode disables slash command expansion, so we do it here.
    const expandedMessage = expandSlashCommand(message, this.fileCommands)

    const turnPromise = new Promise<StopReason>((resolve, reject) => {
      const queued: QueuedTurn = { message: expandedMessage, images, resolve, reject }

      // If a turn is already running, enqueue.
      if (this.pendingTurn) {
        this.turnQueue.push(queued)

        // Best-effort: notify client that a prompt was queued.
        // This doesn't work in Zed yet, needs to be revisited
        this.emit({
          sessionUpdate: 'agent_message_chunk',
          content: {
            type: 'text',
            text: `Queued message (position ${this.turnQueue.length}).`
          }
        })

        // Also publish queue depth via session info metadata.
        // This also not visible in the client
        this.emit({
          sessionUpdate: 'session_info_update',
          _meta: { piAcp: { queueDepth: this.turnQueue.length, running: true } }
        })

        return
      }

      // No turn is running; start immediately.
      this.startTurn(queued)
    })

    return turnPromise
  }

  async cancel(): Promise<void> {
    // Cancel current and clear any queued prompts.
    this.cancelRequested = true
    this.emitActivity('stopping', 'Stopping', true)

    if (this.turnQueue.length) {
      const queued = this.turnQueue.splice(0, this.turnQueue.length)
      for (const t of queued) t.resolve('cancelled')

      this.emit({
        sessionUpdate: 'agent_message_chunk',
        content: { type: 'text', text: 'Cleared queued prompts.' }
      })
      this.emit({
        sessionUpdate: 'session_info_update',
        _meta: { piAcp: { queueDepth: 0, running: Boolean(this.pendingTurn) } }
      })
    }

    // Abort the currently running turn (if any). If nothing is running, this is a no-op.
    try {
      await this.proc.abort()
      // Pi without `agent_settled` can end a run aborted between retries without any further event.
      this.scheduleIdleCheck()
    } catch (err) {
      // WHY: an unresponsive pi must not leave Stop on "Stopping"; kill it and end the turn.
      if (!this.pendingTurn) throw err
      await this.abandonTurn(
        'cancelled',
        'Pi did not respond to Stop, so it was terminated. It will restart with your next message.'
      )
    }
  }

  wasCancelRequested(): boolean {
    return this.cancelRequested
  }

  private emit(update: SessionUpdate): void {
    // Serialize update delivery.
    this.lastEmit = this.lastEmit
      .then(() =>
        this.conn.sessionUpdate({
          sessionId: this.sessionId,
          update
        })
      )
      .catch(() => {
        // Ignore notification errors (client may have gone away). We still want
        // prompt completion.
      })
  }

  private async flushEmits(): Promise<void> {
    await this.lastEmit
  }

  private emitBashToolCall(params: {
    sessionUpdate: 'tool_call' | 'tool_call_update'
    toolCallId: string
    toolName: string
    args: unknown
    status: 'pending' | 'in_progress'
    locations?: ToolCallLocation[]
    includeTerminal: boolean
  }): void {
    this.bashToolCallIds.add(params.toolCallId)
    this.emit({
      sessionUpdate: params.sessionUpdate,
      toolCallId: params.toolCallId,
      title: bashCommand(params.args) ?? params.toolName,
      kind: 'execute',
      status: params.status,
      locations: params.locations,
      ...(params.includeTerminal ? { content: bashTerminalContent(params.toolCallId) } : {}),
      ...(params.includeTerminal ? { _meta: bashTerminalInfoMeta(params.toolCallId, this.cwd) } : {})
    })
  }

  private emitBashOutputUpdate(params: {
    toolCallId: string
    status: 'in_progress' | 'completed' | 'failed'
    result: unknown
    isError?: boolean
  }): void {
    const text = bashResultText(params.result)
    const previous = this.bashOutputSnapshots.get(params.toolCallId) ?? ''
    const delta = bashOutputDelta(previous, text)
    this.bashOutputSnapshots.set(params.toolCallId, text)

    this.emit({
      sessionUpdate: 'tool_call_update',
      toolCallId: params.toolCallId,
      status: params.status,
      _meta: {
        ...(delta ? bashTerminalOutputMeta(params.toolCallId, delta) : {}),
        ...(params.status === 'completed' || params.status === 'failed'
          ? bashTerminalExitMeta(params.toolCallId, bashExitCode(params.result, Boolean(params.isError)))
          : {})
      }
    })
  }

  private cleanupToolCall(toolCallId: string): void {
    this.currentToolCalls.delete(toolCallId)
    this.fileSnapshots.delete(toolCallId)
    this.fileMutationToolCallIds.delete(toolCallId)
    this.bashToolCallIds.delete(toolCallId)
    this.bashOutputSnapshots.delete(toolCallId)
  }

  private startTurn(t: QueuedTurn): void {
    this.cancelRequested = false
    this.inAgentLoop = false
    this.lastProviderError = null

    const turn: PendingTurn = { resolve: t.resolve, reject: t.reject, accepted: false, started: false }
    this.pendingTurn = turn
    this.startWatchdog()
    this.emitActivity('thinking', 'Thinking', true)

    // Publish queue depth (0 because we're starting the turn now).
    this.emit({
      sessionUpdate: 'session_info_update',
      _meta: { piAcp: { queueDepth: this.turnQueue.length, running: true } }
    })

    // Kick off pi, but completion is determined by pi events, not the RPC response.
    // Important: pi may emit multiple `turn_end` events (e.g. when the model requests tools).
    // The full prompt is finished when we see `agent_settled`.
    const accepted = this.proc.prompt(t.message, t.images).then(disposition => {
      turn.accepted = true
      // An extension command consumed the prompt, so no run will announce its end. The command may
      // still have started a run of its own, hence the check instead of ending the turn right away.
      if (disposition === 'handled' && this.pendingTurn === turn) void this.finishIfIdle(turn)
    })
    accepted.catch(err => {
      // If the subprocess errors before we get an `agent_settled`, treat as error unless cancelled.
      // Also ensure we flush any already-enqueued updates first.
      void this.flushEmits().finally(() => {
        // WHY: the turn may have ended (exit handler, watchdog) and a queued one started while the
        // updates were flushed; acting on `this.pendingTurn` then failed that other turn.
        if (this.pendingTurn !== turn) return

        const reason: StopReason = this.cancelRequested ? 'cancelled' : 'error'
        // If this looks like an auth/config issue, surface AUTH_REQUIRED so clients can offer terminal login.
        const authErr = maybeAuthRequiredError(err)
        if (authErr) {
          turn.reject(authErr)
        } else {
          turn.resolve(reason)
        }

        this.pendingTurn = null
        this.stopWatchdog()
        this.stopIdleCheck()
        this.inAgentLoop = false
        this.emitActivity('idle', 'Idle', false)

        // If the prompt failed, do not automatically proceed—pi may be unhealthy. End the queued
        // prompts as abandonTurn does, so none of them waits forever for a turn that never starts.
        const queued = this.turnQueue.splice(0, this.turnQueue.length)
        for (const t of queued) t.resolve(reason)
        this.emit({
          sessionUpdate: 'session_info_update',
          _meta: { piAcp: { queueDepth: 0, running: false } }
        })
      })
      void err
    })
  }

  private handlePiEvent(ev: PiRpcEvent) {
    const type = String((ev as any).type ?? '')

    switch (type) {
      case 'message_update': {
        const ame = (ev as any).assistantMessageEvent

        // Stream assistant text.
        if (ame?.type === 'text_delta' && typeof ame.delta === 'string') {
          this.emitActivity('responding', 'Writing response', true)
          this.emit({
            sessionUpdate: 'agent_message_chunk',
            content: { type: 'text', text: ame.delta } satisfies ContentBlock
          })
          break
        }

        if (ame?.type === 'thinking_delta' && typeof ame.delta === 'string') {
          this.emitActivity('thinking', 'Thinking', true)
          this.emit({
            sessionUpdate: 'agent_thought_chunk',
            content: { type: 'text', text: ame.delta } satisfies ContentBlock
          })
          break
        }

        // Surface tool calls ASAP so clients (e.g. Zed) can show a tool-in-use/loading UI
        // while the model is still streaming tool call args.
        if (ame?.type === 'toolcall_start' || ame?.type === 'toolcall_delta' || ame?.type === 'toolcall_end') {
          const toolCall =
            // pi sometimes includes the tool call directly on the event
            (ame as any)?.toolCall ??
            // ...and always includes it in the partial assistant message at contentIndex
            (ame as any)?.partial?.content?.[(ame as any)?.contentIndex ?? 0]

          const toolCallId = String((toolCall as any)?.id ?? '')
          const toolName = String((toolCall as any)?.name ?? 'tool')

          if (toolCallId) {
            const rawInput =
              (toolCall as any)?.arguments && typeof (toolCall as any).arguments === 'object'
                ? (toolCall as any).arguments
                : (() => {
                    const s = String((toolCall as any)?.partialArgs ?? '')
                    if (!s) return undefined
                    try {
                      return JSON.parse(s)
                    } catch {
                      return { partialArgs: s }
                    }
                  })()

            const locations = toToolCallLocations(rawInput, this.cwd)
            const existingStatus = this.currentToolCalls.get(toolCallId)
            // IMPORTANT: never downgrade status (e.g. if we already marked in_progress via tool_execution_start).
            const status = existingStatus ?? 'pending'

            if (isBashTool(toolName)) {
              if (!existingStatus) this.currentToolCalls.set(toolCallId, 'pending')
              this.emitBashToolCall({
                sessionUpdate: existingStatus ? 'tool_call_update' : 'tool_call',
                toolCallId,
                toolName,
                args: rawInput,
                status,
                locations,
                includeTerminal: !existingStatus
              })
            } else if (!existingStatus) {
              this.currentToolCalls.set(toolCallId, 'pending')
              this.emit({
                sessionUpdate: 'tool_call',
                toolCallId,
                title: toolName,
                kind: toToolKind(toolName),
                status,
                locations,
                rawInput
              })
            } else {
              // Best-effort: keep rawInput updated while args are streaming.
              // Keep the existing status (pending or in_progress).
              this.emit({
                sessionUpdate: 'tool_call_update',
                toolCallId,
                status,
                locations,
                rawInput
              })
            }
          }

          break
        }

        // Ignore other delta/event types for now.
        break
      }

      case 'tool_execution_start': {
        const toolCallId = String((ev as any).toolCallId ?? crypto.randomUUID())
        const toolName = String((ev as any).toolName ?? 'tool')
        const args = (ev as any).args
        this.emitActivity(toolActivityState(toolName), toolActivityLabel(toolName), true)
        let line: number | undefined

        if (isBashTool(toolName)) {
          const locations = toToolCallLocations(args, this.cwd)
          const existingStatus = this.currentToolCalls.get(toolCallId)
          this.currentToolCalls.set(toolCallId, 'in_progress')
          this.emitBashToolCall({
            sessionUpdate: existingStatus ? 'tool_call_update' : 'tool_call',
            toolCallId,
            toolName,
            args,
            status: 'in_progress',
            locations,
            includeTerminal: !existingStatus
          })
          break
        }

        // Capture pre-mutation file contents so we can emit a structured ACP diff.
        const isFileMutation = toolName === 'edit' || toolName === 'write'
        let snapshotOldText: string | null | undefined
        if (isFileMutation) {
          this.fileMutationToolCallIds.add(toolCallId)
          const p = getToolPath(args)
          if (p) {
            try {
              const abs = isAbsolute(p) ? p : resolvePath(this.cwd, p)
              snapshotOldText = readFileSync(abs, 'utf8')
              this.fileSnapshots.set(toolCallId, { path: p, oldText: snapshotOldText })

              if (toolName === 'edit') {
                for (const needle of getEditOldTexts(args)) {
                  line = findUniqueLineNumber(snapshotOldText, needle)
                  if (typeof line === 'number') break
                }
              }
            } catch {
              this.fileSnapshots.set(toolCallId, { path: p, oldText: null })
            }
          }
        }

        const locations = toToolCallLocations(args, this.cwd, line)

        // If we already surfaced the tool call while the model streamed it, just transition.
        if (!this.currentToolCalls.has(toolCallId)) {
          this.currentToolCalls.set(toolCallId, 'in_progress')
          this.emit({
            sessionUpdate: 'tool_call',
            toolCallId,
            title: toolName,
            kind: toToolKind(toolName),
            status: 'in_progress',
            locations,
            rawInput: args
          })
        } else {
          this.currentToolCalls.set(toolCallId, 'in_progress')
          this.emit({
            sessionUpdate: 'tool_call_update',
            toolCallId,
            status: 'in_progress',
            locations,
            rawInput: args
          })
        }

        break
      }

      case 'tool_execution_update': {
        const toolCallId = String((ev as any).toolCallId ?? '')
        if (!toolCallId) break

        const partial = (ev as any).partialResult
        if (this.bashToolCallIds.has(toolCallId)) {
          this.emitBashOutputUpdate({ toolCallId, status: 'in_progress', result: partial })
          break
        }

        const text = this.fileMutationToolCallIds.has(toolCallId) ? '' : toolResultToText(partial)

        this.emit({
          sessionUpdate: 'tool_call_update',
          toolCallId,
          status: 'in_progress',
          content: text
            ? ([{ type: 'content', content: { type: 'text', text } }] satisfies ToolCallContent[])
            : undefined,
          ...(this.fileMutationToolCallIds.has(toolCallId) ? {} : { rawOutput: partial })
        })
        break
      }

      case 'tool_execution_end': {
        const toolCallId = String((ev as any).toolCallId ?? '')
        if (!toolCallId) break

        const result = (ev as any).result
        const isError = Boolean((ev as any).isError)
        if (this.bashToolCallIds.has(toolCallId)) {
          this.emitBashOutputUpdate({
            toolCallId,
            status: isError ? 'failed' : 'completed',
            result,
            isError
          })
          this.cleanupToolCall(toolCallId)
          break
        }

        const text = toolResultToText(result)

        const snapshot = this.fileSnapshots.get(toolCallId)
        let content: ToolCallContent[] | undefined
        let hasStructuredDiff = false

        if (!isError && snapshot) {
          try {
            const abs = isAbsolute(snapshot.path) ? snapshot.path : resolvePath(this.cwd, snapshot.path)
            const newText = readFileSync(abs, 'utf8')
            if (snapshot.oldText === null || newText !== snapshot.oldText) {
              hasStructuredDiff = true
              content = [
                {
                  type: 'diff',
                  path: snapshot.path,
                  oldText: snapshot.oldText,
                  newText
                }
              ]
            }
          } catch {
            // ignore; fall back to text only
          }
        }

        if (!content && !hasStructuredDiff && text) {
          content = [{ type: 'content', content: { type: 'text', text } }] satisfies ToolCallContent[]
        }

        this.emit({
          sessionUpdate: 'tool_call_update',
          toolCallId,
          status: isError ? 'failed' : 'completed',
          content,
          ...(hasStructuredDiff ? {} : { rawOutput: result })
        })

        this.cleanupToolCall(toolCallId)
        // WHY: after the concrete tool has completed, keep the user-visible
        // activity aligned with Pi returning to its model reasoning loop.
        this.emitActivity('thinking', 'Thinking', true)
        break
      }

      case 'extension_ui_request': {
        void this.handleExtensionUiRequest(ev).catch(() => {
          const id = stringProp(ev, 'id')
          if (!id) {
            return
          }

          void this.proc.sendExtensionUiResponse({ id, cancelled: true }).catch(() => {})
        })
        break
      }

      case 'auto_retry_start': {
        // WHY: retry is control-plane state, not assistant-authored prose.
        // Publishing metadata keeps the transcript clean while still making
        // provider recovery visible in Trustant.
        this.emitActivity('retrying', formatAutoRetryMessage(ev), true)
        break
      }

      case 'auto_retry_end': {
        this.emitActivity('thinking', 'Thinking', true)
        break
      }

      // `auto_compaction_*` are the names used by older pi releases.
      case 'compaction_start':
      case 'auto_compaction_start': {
        this.emitActivity('compacting', 'Compacting context', true)
        break
      }

      case 'compaction_end':
      case 'auto_compaction_end': {
        this.emitActivity('thinking', 'Thinking', true)
        break
      }

      case 'agent_start': {
        this.inAgentLoop = true
        this.stopIdleCheck()
        if (this.pendingTurn) this.pendingTurn.started = true
        this.emitActivity('thinking', 'Thinking', true)
        break
      }

      case 'message_end': {
        // WHY: a provider failure (quota exhausted, unreachable host, bad key)
        // ends the turn with an assistant message carrying stopReason "error".
        // Without forwarding it the turn just stops silently in the UI. A later
        // assistant message of the same turn (a retry that worked) clears it.
        const msg = (ev as any).message
        if (msg?.role === 'assistant') {
          this.lastProviderError =
            msg.stopReason === 'error' && typeof msg.errorMessage === 'string' && msg.errorMessage.trim()
              ? msg.errorMessage
              : null
        }
        break
      }

      case 'turn_end': {
        // pi uses `turn_end` for sub-steps (e.g. tool_use) and will often start another turn.
        // Do NOT resolve the ACP `session/prompt` here; wait for `agent_settled`.
        break
      }

      case 'agent_end': {
        const willRetry = (ev as any).willRetry
        // Pi before 0.75.4 has neither `willRetry` nor `agent_settled`: the run is over.
        if (typeof willRetry !== 'boolean') {
          this.finishTurn()
          break
        }
        // WHY: after `agent_end` pi can still retry, compact and continue. Ending the turn here
        // returned an empty answer and lost the next prompt, which pi refuses while it is busy.
        this.inAgentLoop = false
        if (!willRetry) this.scheduleIdleCheck()
        break
      }

      case 'agent_settled': {
        // Without a run in this turn the event belongs to an earlier one, or the run failed to start.
        if (!this.pendingTurn || this.pendingTurn.started) this.finishTurn()
        else this.scheduleIdleCheck()
        break
      }

      default:
        break
    }
  }

  /**
   * WHY: every turn re-reads the whole context, so a nearly full window makes turns slow and
   * eventually fails them. Pi reports usage and window in its session stats; publish them as the
   * standard ACP usage_update so clients can warn before that point. Best effort: a pi without
   * the field, or a stats call that hangs, only means no update.
   */
  private async emitContextUsage(): Promise<void> {
    try {
      const stats = (await Promise.race([
        this.proc.getSessionStats?.(),
        new Promise<undefined>(resolve => setTimeout(() => resolve(undefined), 5_000).unref?.())
      ])) as { contextUsage?: { tokens?: number | null; contextWindow?: number } } | undefined
      const usage = stats?.contextUsage
      if (typeof usage?.tokens !== 'number' || typeof usage.contextWindow !== 'number' || usage.contextWindow <= 0) {
        return
      }
      this.emit({ sessionUpdate: 'usage_update', used: usage.tokens, size: usage.contextWindow })
    } catch {
      // stats are optional
    }
  }

  private emitProviderError(message: string): void {
    // Versioned metadata extension, like activity: ACP has no standard field
    // for a provider failure that ends a turn.
    this.emit({
      sessionUpdate: 'session_info_update',
      _meta: {
        piAcp: {
          providerError: {
            version: 1,
            message,
            timestamp: new Date().toISOString()
          }
        }
      }
    })
  }

  private emitActivity(state: string, label: string, active: boolean): void {
    // Ignore replay/diagnostic events that arrive without an active prompt;
    // activity is a live execution signal, not persisted conversation content.
    if (active && !this.pendingTurn) return
    if (this.activityState === state && state !== 'retrying') return
    this.activityState = state
    this.emit({
      sessionUpdate: 'session_info_update',
      _meta: {
        piAcp: {
          activity: {
            version: 1,
            state,
            label,
            active,
            timestamp: new Date().toISOString()
          }
        }
      }
    })
  }

  private async handleExtensionUiRequest(ev: PiRpcEvent): Promise<void> {
    const id = stringProp(ev, 'id')
    const method = stringProp(ev, 'method')
    if (!id) {
      return
    }

    if (method === 'select') {
      await this.handleExtensionSelect(ev, id)
      return
    }

    if (method === 'confirm') {
      await this.handleExtensionConfirm(ev, id)
      return
    }

    if (method === 'input' || method === 'editor') {
      this.emit({
        sessionUpdate: 'agent_message_chunk',
        content: {
          type: 'text',
          text: `Pi ${method} UI request is not supported in ACP yet; cancelling it.`
        } satisfies ContentBlock
      })
      await this.proc.sendExtensionUiResponse({ id, cancelled: true })
      return
    }

    if (method === 'notify') {
      // Outside a turn an information message, such as the MCP startup summary
      // after a resume, is control-plane state: as a chunk it would be glued to
      // the last replayed answer. Warnings and errors are always shown.
      const type = stringProp(ev, 'notifyType') ?? 'info'
      if (this.pendingTurn || type !== 'info') {
        const message = stringProp(ev, 'message') ?? 'Pi notification'
        this.emit({
          sessionUpdate: 'agent_message_chunk',
          content: { type: 'text', text: `\n\n${message}\n\n` } satisfies ContentBlock
        })
      }
      await this.proc.sendExtensionUiResponse({ id, cancelled: true })
      return
    }

    await this.proc.sendExtensionUiResponse({ id, cancelled: true })
  }

  private async handleExtensionSelect(ev: PiRpcEvent, id: string): Promise<void> {
    const rawOptions = ev.options
    const options = Array.isArray(rawOptions) ? rawOptions.map(option => String(option)) : []
    if (!options.length) {
      await this.proc.sendExtensionUiResponse({ id, cancelled: true })
      return
    }

    const permissionOptions: PermissionOption[] = options.map((name, index) => ({
      optionId: `${CHOICE_OPTION_PREFIX}${index}`,
      name,
      kind: 'allow_once'
    }))

    const selected = await this.requestExtensionPermission(id, ev, permissionOptions)
    if (selected === null) {
      return
    }

    const selectedOptionId = selected.outcome.outcome === 'selected' ? selected.outcome.optionId : null
    const index = selectedOptionId === null ? null : optionIndex(selectedOptionId)
    const value = index === null ? null : (options.at(index) ?? null)
    await this.proc.sendExtensionUiResponse(value === null ? { id, cancelled: true } : { id, value })
  }

  private async handleExtensionConfirm(ev: PiRpcEvent, id: string): Promise<void> {
    const selected = await this.requestExtensionPermission(id, ev, CONFIRM_PERMISSION_OPTIONS)
    if (selected === null) {
      return
    }

    if (selected.outcome.outcome === 'cancelled') {
      await this.proc.sendExtensionUiResponse({ id, cancelled: true })
      return
    }

    await this.proc.sendExtensionUiResponse({ id, confirmed: selected.outcome.optionId === 'yes' })
  }

  private async requestExtensionPermission(
    id: string,
    ev: PiRpcEvent,
    options: PermissionOption[]
  ): Promise<PermissionResponse | null> {
    try {
      return await this.conn.requestPermission({
        sessionId: this.sessionId,
        toolCall: extensionUiToolCall(id, ev),
        options
      })
    } catch {
      await this.proc.sendExtensionUiResponse({ id, cancelled: true })
      return null
    }
  }
}

function extensionUiToolCall(id: string, ev: PiRpcEvent) {
  const method = stringProp(ev, 'method') ?? 'ui'
  const title = stringProp(ev, 'title') ?? `Pi ${method}`
  const rawInput: Record<string, unknown> = { method }

  for (const key of EXTENSION_UI_RAW_INPUT_KEYS) {
    if (Object.hasOwn(ev, key)) rawInput[key] = ev[key]
  }

  return {
    toolCallId: `pi-ui-${id}`,
    title,
    kind: 'other' as const,
    status: 'pending' as const,
    rawInput
  }
}

function stringProp(source: Record<string, unknown>, key: string): string | null {
  const value = source[key]
  return typeof value === 'string' ? value : null
}

function optionIndex(optionId: string): number | null {
  if (!optionId.startsWith(CHOICE_OPTION_PREFIX)) {
    return null
  }

  const rawIndex = optionId.slice(CHOICE_OPTION_PREFIX.length)
  if (!rawIndex) {
    return null
  }

  const index = Number(rawIndex)
  return Number.isSafeInteger(index) && index >= 0 && String(index) === rawIndex ? index : null
}

function formatAutoRetryMessage(ev: PiRpcEvent): string {
  const attempt = Number((ev as any).attempt)
  const maxAttempts = Number((ev as any).maxAttempts)
  const delayMs = Number((ev as any).delayMs)

  if (!Number.isFinite(attempt) || !Number.isFinite(maxAttempts) || !Number.isFinite(delayMs)) {
    return 'Retrying...'
  }

  let delaySeconds = Math.round(delayMs / 1000)
  if (delayMs > 0 && delaySeconds === 0) delaySeconds = 1

  return `Retrying (attempt ${attempt}/${maxAttempts}, waiting ${delaySeconds}s)...`
}

function toolActivityState(toolName: string): string {
  if (toolName === 'read' || toolName === 'grep' || toolName === 'find' || toolName === 'ls') return 'reading'
  if (toolName === 'edit' || toolName === 'write') return 'editing'
  if (toolName === 'bash') return 'running'
  if (toolName.includes('mcp') || toolName.includes('_')) return 'calling_mcp'
  return 'using_tool'
}

function toolActivityLabel(toolName: string): string {
  switch (toolActivityState(toolName)) {
    case 'reading':
      return 'Reading files'
    case 'editing':
      return 'Editing code'
    case 'running':
      return 'Running command'
    case 'calling_mcp':
      return 'Calling MCP'
    default:
      return `Using ${toolName}`
  }
}

function toToolKind(toolName: string): ToolKind {
  switch (toolName) {
    case 'read':
      return 'read'
    case 'write':
    case 'edit':
      return 'edit'
    case 'bash':
      return 'execute'
    default:
      return 'other'
  }
}
