import test from 'node:test'
import assert from 'node:assert/strict'
import { PiAcpSession } from '../../src/acp/session.js'
import { FakeAgentSideConnection, FakePiRpcProcess, asAgentConn } from '../helpers/fakes.js'

class KillableFakeProc extends FakePiRpcProcess {
  killSignals: Array<string | number | undefined> = []
  private exitHandlers: Array<() => void> = []
  rejectAbort = false

  dispose(signal?: string | number) {
    this.killSignals.push(signal)
  }

  onExit(handler: () => void) {
    this.exitHandlers.push(handler)
  }

  exit() {
    for (const h of this.exitHandlers) h()
  }

  override async abort(): Promise<void> {
    if (this.rejectAbort) throw new Error('pi abort timed out after 5000ms')
    await super.abort()
  }
}

function makeSession(proc: KillableFakeProc, idleTimeoutMs: number) {
  return new PiAcpSession({
    sessionId: 's1',
    cwd: process.cwd(),
    mcpServers: [],
    proc: proc as any,
    conn: asAgentConn(new FakeAgentSideConnection()),
    fileCommands: [],
    idleTimeoutMs
  })
}

test('PiAcpSession: silent turn is abandoned, pi killed and queue dropped', async () => {
  const proc = new KillableFakeProc()
  const session = makeSession(proc, 60)

  const first = session.prompt('one')
  const second = session.prompt('two')

  assert.equal(await first, 'error')
  assert.equal(await second, 'error')
  assert.deepEqual(proc.killSignals, ['SIGKILL'])
})

test('PiAcpSession: events keep the turn alive', async () => {
  const proc = new KillableFakeProc()
  const session = makeSession(proc, 120)

  const turn = session.prompt('one')
  for (let i = 0; i < 4; i++) {
    await new Promise(r => setTimeout(r, 50))
    proc.emit({ type: 'agent_start' })
  }
  proc.emit({ type: 'agent_end' })

  assert.equal(await turn, 'end_turn')
  assert.deepEqual(proc.killSignals, [])
})

test('PiAcpSession: a running tool is not treated as a stall', async () => {
  const proc = new KillableFakeProc()
  const session = makeSession(proc, 60)

  const turn = session.prompt('one')
  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'tool_execution_start', toolCallId: 't1', toolName: 'bash', args: { command: 'sleep 1' } })
  await new Promise(r => setTimeout(r, 200))
  assert.deepEqual(proc.killSignals, [])

  proc.emit({ type: 'agent_end' })
  assert.equal(await turn, 'end_turn')
})

test('PiAcpSession: Stop on an unresponsive pi kills it and ends the turn as cancelled', async () => {
  const proc = new KillableFakeProc()
  proc.rejectAbort = true
  const session = makeSession(proc, 0)

  const turn = session.prompt('one')
  await session.cancel()

  assert.equal(await turn, 'cancelled')
  assert.deepEqual(proc.killSignals, ['SIGKILL'])
})

test('PiAcpSession: pi exiting mid-turn ends the turn', async () => {
  const proc = new KillableFakeProc()
  const session = makeSession(proc, 0)

  const turn = session.prompt('one')
  proc.exit()

  assert.equal(await turn, 'error')
})
