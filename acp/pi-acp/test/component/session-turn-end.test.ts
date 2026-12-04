import test from 'node:test'
import assert from 'node:assert/strict'
import { PiAcpSession, type StopReason } from '../../src/acp/session.js'
import { FakeAgentSideConnection, FakePiRpcProcess, asAgentConn } from '../helpers/fakes.js'

class StatefulFakeProc extends FakePiRpcProcess {
  disposition: string | undefined = 'started'
  state: { isStreaming: boolean; isCompacting: boolean } = { isStreaming: false, isCompacting: false }
  stateCalls = 0
  onPrompt: (() => void) | null = null
  private exitHandlers: Array<() => void> = []

  override async prompt(message: string, attachments: unknown[] = []): Promise<any> {
    await super.prompt(message, attachments)
    this.onPrompt?.()
    return this.disposition
  }

  override async getState(): Promise<any> {
    this.stateCalls += 1
    return this.state
  }

  dispose() {}

  onExit(handler: () => void) {
    this.exitHandlers.push(handler)
  }

  exit() {
    for (const h of this.exitHandlers) h()
  }
}

function setup(proc = new StatefulFakeProc()) {
  const conn = new FakeAgentSideConnection()
  const session = new PiAcpSession({
    sessionId: 's1',
    cwd: process.cwd(),
    mcpServers: [],
    proc: proc as any,
    conn: asAgentConn(conn),
    fileCommands: [],
    idleTimeoutMs: 0,
    idleCheckMs: 10
  })
  return { conn, proc, session }
}

const wait = (ms: number) => new Promise(resolve => setTimeout(resolve, ms))

function track(turn: Promise<StopReason>) {
  const result: { reason?: StopReason } = {}
  void turn.then(reason => (result.reason = reason))
  return result
}

test('PiAcpSession: a provider retry does not end the turn or lose the next prompt', async () => {
  const { proc, session } = setup()
  const first = session.prompt('one')
  const firstResult = track(first)
  proc.state.isStreaming = true
  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: true })
  proc.emit({ type: 'auto_retry_start', attempt: 1, maxAttempts: 3, delayMs: 2000 })
  await wait(40)
  assert.equal(firstResult.reason, undefined)

  const second = session.prompt('two')
  assert.equal(proc.prompts.length, 1, 'pi refuses a prompt while it is busy, so it must wait')

  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: false })
  await wait(40)
  assert.equal(firstResult.reason, undefined, 'pi is still busy until it settles')

  proc.state.isStreaming = false
  proc.emit({ type: 'agent_settled', aborted: false })
  assert.equal(await first, 'end_turn')
  assert.deepEqual(
    proc.prompts.map(p => p.message),
    ['one', 'two']
  )

  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: false })
  proc.emit({ type: 'agent_settled', aborted: false })
  assert.equal(await second, 'end_turn')
})

test('PiAcpSession: compaction after the answer keeps the turn open and is shown', async () => {
  const { conn, proc, session } = setup()
  const turn = session.prompt('one')
  const result = track(turn)
  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: false })
  proc.state.isCompacting = true
  proc.emit({ type: 'compaction_start', reason: 'threshold' })
  await wait(40)
  assert.equal(result.reason, undefined)

  proc.state.isCompacting = false
  proc.emit({ type: 'compaction_end', reason: 'threshold' })
  proc.emit({ type: 'agent_settled', aborted: false })
  assert.equal(await turn, 'end_turn')

  const states = conn.updates.map(u => (u.update as any)?._meta?.piAcp?.activity?.state).filter(Boolean)
  assert.deepEqual(states, ['thinking', 'compacting', 'thinking', 'idle'])
})

test('PiAcpSession: pi that reports willRetry but never settles still ends the turn', async () => {
  const { proc, session } = setup()
  const turn = session.prompt('one')
  proc.state.isStreaming = true
  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: false })
  setTimeout(() => (proc.state.isStreaming = false), 25)
  assert.equal(await turn, 'end_turn')
  assert.ok(proc.stateCalls >= 2)
})

test('PiAcpSession: Stop during a retry ends the turn as cancelled', async () => {
  for (const settles of [true, false]) {
    const { proc, session } = setup()
    const turn = session.prompt('one')
    proc.emit({ type: 'agent_start' })
    proc.emit({ type: 'agent_end', willRetry: true })
    proc.emit({ type: 'auto_retry_start', attempt: 1, maxAttempts: 3, delayMs: 60_000 })
    await session.cancel()
    if (settles) proc.emit({ type: 'agent_settled', aborted: true })
    assert.equal(await turn, 'cancelled')
  }
})

test('PiAcpSession: pi dying during a retry ends the turn', async () => {
  const { proc, session } = setup()
  const turn = session.prompt('one')
  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: true })
  proc.exit()
  assert.equal(await turn, 'error')
})

test('PiAcpSession: an extension command that runs no agent ends the turn', async () => {
  const { proc, session } = setup()
  proc.disposition = 'handled'
  assert.equal(await session.prompt('/mcp-auth'), 'end_turn')
})

test('PiAcpSession: an extension command that starts a run ends with that run', async () => {
  const { proc, session } = setup()
  proc.disposition = 'handled'
  proc.onPrompt = () => {
    proc.state.isStreaming = true
    proc.emit({ type: 'agent_start' })
  }
  const turn = session.prompt('/plan')
  const result = track(turn)
  await wait(40)
  assert.equal(result.reason, undefined)

  proc.state.isStreaming = false
  proc.emit({ type: 'agent_end', willRetry: false })
  proc.emit({ type: 'agent_settled', aborted: false })
  assert.equal(await turn, 'end_turn')
})

test('PiAcpSession: agent_settled of an earlier run does not end a turn that has not started', async () => {
  const { proc, session } = setup()
  proc.state.isStreaming = true
  const turn = session.prompt('one')
  const result = track(turn)
  proc.emit({ type: 'agent_settled', aborted: false })
  await wait(40)
  assert.equal(result.reason, undefined)

  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end', willRetry: false })
  proc.emit({ type: 'agent_settled', aborted: false })
  assert.equal(await turn, 'end_turn')
})
