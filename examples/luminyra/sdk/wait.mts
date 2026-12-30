import assert from 'node:assert/strict'
import { AtollClient, streamOutput } from '@luminyra/atoll'
import { CofferClient, waitForApproval } from '@luminyra/coffer'

const options = { baseUrl: 'https://gateway.example.test', accessToken: 'user-token' }
const atoll = new AtollClient({
  ...options,
  async fetch(input) {
    const url = new URL(String(input))
    assert.equal(url.pathname, '/v1/leases/lease/commands/command/output')
    assert.equal(url.searchParams.get('cursor'), '2')
    return Response.json({ data: btoa('ok'), cursor: 4, done: true })
  },
})
const chunks = []
for await (const { bytes, cursor } of streamOutput(atoll, 'lease', 'command', { cursor: 2 })) {
  chunks.push([new TextDecoder().decode(bytes), cursor])
}
assert.deepEqual(chunks, [['ok', 4]])

let polls = 0
const coffer = new CofferClient({
  ...options,
  async fetch(input, options) {
    assert.equal(options?.method, 'GET')
    assert.equal(new URL(String(input)).pathname, '/v1/invocations/request')
    return Response.json({ id: 'request', state: polls++ ? 'approved' : 'waiting', approval: { digest: 'reviewed' } })
  },
})
const result = await waitForApproval(coffer, 'request', { digest: 'reviewed', intervalMs: 1, timeoutMs: 5000 })
assert.equal(result.state, 'approved')
assert.equal(polls, 2)
