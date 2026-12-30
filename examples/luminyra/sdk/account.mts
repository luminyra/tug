import assert from 'node:assert/strict'
import { WardSession } from '@luminyra/ward'
import { WeirClient } from '@luminyra/weir'
import { planMeetingSubscriptions } from '@luminyra/parley-react'
import { watchMediaDevices, setAudioOutput } from '@luminyra/parley-react/media'

assert.equal(typeof watchMediaDevices, 'function')
assert.equal(await setAudioOutput({} as HTMLMediaElement), false)
assert.deepEqual(planMeetingSubscriptions([], 'me', new Set(), new Set(['gone'])).unsubscribe, ['gone'])

const session = new WardSession({ appId: 'example', baseUrl: 'https://id.example.test' })
const client = new WeirClient({
  baseUrl: 'https://gateway.example.test', accessToken: session.accessToken,
  async fetch(input, options) {
    assert.equal(new Headers(options?.headers).get('Authorization'), 'Bearer user-token')
    const url = new URL(String(input))
    if (url.pathname === '/weir/v1/me/usage') {
      assert.equal(url.searchParams.get('project'), 'demo')
      return Response.json({ rows: [], total_cost: '0.000000000123', total_requests: 1 })
    }
    assert.equal(url.pathname, '/weir/v1/me/budgets')
    assert.equal(url.search, '')
    return Response.json({ budgets: [{ subject: 'me', limits: [{ window: 'month', max: '100' }] }] })
  },
})
try {
  session.accept({ accessToken: 'user-token', accessTokenExpireTime: new Date(Date.now() + 600000).toISOString() })
  const { usage, budgets } = await client.spending({ project: 'demo' })
  assert.equal(usage.total_cost, '0.000000000123')
  assert.equal(budgets[0].limits[0].max, '100')
} finally {
  session.clear()
}
