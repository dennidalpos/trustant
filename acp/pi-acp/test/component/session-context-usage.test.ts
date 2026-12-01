import test from 'node:test'
import assert from 'node:assert/strict'
import { PiAcpSession } from '../../src/acp/session.js'
import { FakeAgentSideConnection, FakePiRpcProcess, asAgentConn } from '../helpers/fakes.js'

class StatsFakeProc extends FakePiRpcProcess {
  stats: unknown = {}

  async getSessionStats(): Promise<unknown> {
    return this.stats
  }
}

async function finishTurn(proc: StatsFakeProc, conn: FakeAgentSideConnection) {
  const session = new PiAcpSession({
    sessionId: 's1',
    cwd: process.cwd(),
    mcpServers: [],
    proc: proc as any,
    conn: asAgentConn(conn),
    fileCommands: [],
    idleTimeoutMs: 0
  })
  const turn = session.prompt('hello')
  proc.emit({ type: 'agent_start' })
  proc.emit({ type: 'agent_end' })
  await turn
  await new Promise(resolve => setTimeout(resolve, 20))
}

const usageUpdates = (conn: FakeAgentSideConnection) =>
  conn.updates.map(m => m.update as any).filter(u => u.sessionUpdate === 'usage_update')

test('PiAcpSession: publishes context usage after a turn', async () => {
  const conn = new FakeAgentSideConnection()
  const proc = new StatsFakeProc()
  proc.stats = { contextUsage: { tokens: 105_000, contextWindow: 131_072, percent: 80.1 } }

  await finishTurn(proc, conn)

  assert.deepEqual(usageUpdates(conn), [{ sessionUpdate: 'usage_update', used: 105_000, size: 131_072 }])
})

test('PiAcpSession: no usage update when pi does not know the usage yet', async () => {
  const conn = new FakeAgentSideConnection()
  const proc = new StatsFakeProc()
  proc.stats = { contextUsage: { tokens: null, contextWindow: 131_072, percent: null } }

  await finishTurn(proc, conn)

  assert.deepEqual(usageUpdates(conn), [])
})

test('PiAcpSession: a pi without session stats does not break the turn', async () => {
  const conn = new FakeAgentSideConnection()
  const proc = new FakePiRpcProcess() as StatsFakeProc

  await finishTurn(proc, conn)

  assert.deepEqual(usageUpdates(conn), [])
})
