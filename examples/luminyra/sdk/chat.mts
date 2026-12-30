// Exercise the installed packages with deterministic HTTP and WebSocket transports.
import assert from 'node:assert/strict'
import { setImmediate } from 'node:timers/promises'
import { WardSession } from '@luminyra/ward'
import { PierSession, PierKind, decodeFrame, encodeFrame } from '@luminyra/pier'
import { LarkClient, LarkOutbox, LarkRealtime } from '@luminyra/lark'

const errors: unknown[] = []
const onError = (error: unknown) => errors.push(error)
let refreshes = 0
const session = new WardSession({
  baseUrl: 'https://id.example.test', appId: 'example', onError,
  async fetch(url, options) {
    assert.equal(new URL(String(url)).pathname, '/v1/sessions:refresh')
    assert.equal(options?.credentials, 'include')
    assert.equal(new Headers(options.headers).get('X-Ward-App'), 'example')
    refreshes++
    return Response.json({
      accessToken: 'user-token', accessTokenExpireTime: new Date(Date.now() + 600000).toISOString(),
    })
  },
})
let sent = 0
const client = new LarkClient({
  baseUrl: 'https://chat.example.test', accessToken: session.accessToken,
  async fetch(url, options) {
    assert.equal(new Headers(options?.headers).get('Authorization'), 'Bearer user-token')
    if (String(url).endsWith('/v1/sync')) return Response.json({ cursor: 'c1' })
    assert.equal(new URL(String(url)).pathname, '/v1/conversations/2/messages')
    assert.equal(JSON.parse(String(options?.body)).clientMsgId, 'stable')
    sent++
    return Response.json({ duplicate: false })
  },
})
const outbox = new LarkOutbox(client, 'example/user/device')
const pushes: string[] = []
const live = new LarkRealtime(client, { onError, onPush: p => pushes.push(p.type) })
let push: () => void = () => assert.fail('missing connection')
const pier = new PierSession({
  url: 'wss://push.example.test/ws', token: session.token, onError,
  socket() {
    const ws = {
      onopen() {}, onmessage(_event: { data: ArrayBuffer }) {}, close() {},
      send(bytes: Uint8Array) {
        const frame = decodeFrame(bytes)
        if (frame.kind === PierKind.close) return
        assert.equal(frame.kind, PierKind.auth)
        queueMicrotask(() => receive(PierKind.authOK, 0, frame.id, new Uint8Array(14)))
      },
    }
    function receive(kind: number, command: number, id: number, payload: Uint8Array) {
      ws.onmessage({ data: encodeFrame({ kind, command, id, payload, flags: 0 }).buffer })
    }
    // MessagePush.message { conversation_id: 2, seq: 1 }
    push = () => receive(PierKind.push, 98305, 0, Uint8Array.of(10, 4, 16, 2, 24, 1))
    queueMicrotask(() => ws.onopen())
    return ws as unknown as WebSocket
  },
})
try {
  await Promise.all([session.restore(), session.restore()])
  assert.equal(refreshes, 1)
  live.attach(pier)
  pier.start()
  await setImmediate()
  assert.equal(live.checkpoint.cursor, 'c1')
  push()
  push()
  await setImmediate()
  assert.deepEqual(pushes, ['MessagePush'])
  assert.equal(live.checkpoint.sequences?.['2'], '1')
  outbox.enqueue({ conversationId: '2', clientMsgId: 'stable', text: 'Hi' })
  await Promise.all([outbox.flush(), outbox.flush()])
  assert.equal(sent, 1)
  assert.deepEqual(errors, [])
} finally {
  live.close()
  pier.close()
  outbox.close()
  session.clear()
}
await assert.rejects(client.sync(), { status: 401 })
assert.equal(refreshes, 1)
