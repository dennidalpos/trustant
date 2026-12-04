import test from 'node:test'
import assert from 'node:assert/strict'
import { PassThrough } from 'node:stream'
import { readJsonLines } from '../../src/pi-rpc/process.js'

async function read(chunks: Buffer[]): Promise<string[]> {
  const stream = new PassThrough()
  const lines: string[] = []
  readJsonLines(stream, line => lines.push(line))
  for (const chunk of chunks) stream.write(chunk)
  stream.end()
  await new Promise(resolve => stream.once('end', resolve))
  return lines
}

test('readJsonLines: splits on LF only, not on U+2028, U+2029 or U+0085', async () => {
  const record = JSON.stringify({ text: 'a\u2028b\u2029c\u0085d' })
  assert.deepEqual(await read([Buffer.from(`${record}\n{"n":2}\r\n`)]), [record, '{"n":2}'])
})

test('readJsonLines: joins records and multi-byte characters cut by chunk borders', async () => {
  const record = JSON.stringify({ text: 'perché \u2028 €' })
  const bytes = Buffer.from(`${record}\n${record}\nlast`)
  const chunks = Array.from({ length: bytes.length }, (_, i) => bytes.subarray(i, i + 1))
  assert.deepEqual(await read(chunks), [record, record, 'last'])
})
