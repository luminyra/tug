import assert from 'node:assert/strict'
import { setImmediate } from 'node:timers/promises'
import { WardSession } from '@luminyra/ward'
import { BellInbox, BellClient, registerDevice, unregisterDevice } from '@luminyra/bell'
import { BeaconAttribution, BeaconClient } from '@luminyra/beacon'

const tokens: string[] = []
let unread = '0', bound = 0
const transport: typeof fetch = async (input, options) => {
  assert.equal(new Headers(options?.headers).get('Authorization'), 'Bearer user-token')
  const url = new URL(String(input))
  switch (url.pathname) {
    case '/v1/me:setPushToken':
      tokens.push(JSON.parse(String(options?.body)).token)
      return Response.json({})
    case '/v1/inbox':
      return Response.json({ unreadCount: unread, items: unread === '1' ? [{ id: 'item-1' }] : [] })
    case '/v1/inbox:markRead':
      assert.deepEqual(JSON.parse(String(options?.body)).ids, ['item-1'])
      unread = '0'
      return Response.json({ unreadCount: unread })
    case '/beacon/v1/bind':
      bound++
      return new Response(null, { status: 204 })
    default:
      throw Error('Unexpected request')
  }
}
const session = new WardSession({ appId: 'example', baseUrl: 'https://id.example.test', fetch: transport })
const options = { baseUrl: 'https://app.example.test', accessToken: session.accessToken, fetch: transport }
const attribution = new BeaconAttribution(new BeaconClient(options))
const landing = 'https://app.example.test/?bc=abcdefghijklmnopqrstuv'
assert.equal(attribution.capture(landing), false)
attribution.setConsent(true)
assert.ok(attribution.capture(landing))
let push: ((data: {notification_id?: string}) => void) | undefined
const counts: string[] = []
session.accept({ accessToken: 'user-token', accessTokenExpireTime: new Date(Date.now() + 600000).toISOString() })
const inbox = new BellInbox(new BellClient(options), {
  subscribePush(listener) { push = listener; return () => { push = undefined } },
  onChange(snapshot) { counts.push(snapshot.unreadCount) },
  onError(error) { throw error },
})
try {
  await inbox.refresh()
  assert.ok(await attribution.bind())
  attribution.setConsent(false)
  assert.equal(await attribution.bind(), false)
  assert.equal(bound, 1)
  await registerDevice(session.client, { provider: 'fcm', token: 'example-device' })
  unread = '1'
  assert.ok(push)
  push({ notification_id: 'n-1' })
  await setImmediate()
  await inbox.markRead(['item-1', 'item-1'])
  assert.deepEqual(counts, ['0', '1', '0'])
  await unregisterDevice(session.client, 'fcm')
  assert.deepEqual(tokens, ['example-device', ''])
} finally {
  inbox.close()
  session.clear()
}
assert.equal(push, undefined)
