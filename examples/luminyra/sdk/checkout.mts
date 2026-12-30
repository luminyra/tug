import assert from 'node:assert/strict'
import { WardSession } from '@luminyra/ward'
import { MastRuntime } from '@luminyra/mast'
import { TillClient, paymentAction, waitForPayment } from '@luminyra/till'

const session = new WardSession({ appId: 'example', baseUrl: 'https://id.example.test' })
const authorized = (options?: RequestInit) =>
  assert.equal(new Headers(options?.headers).get('Authorization'), 'Bearer user-token')
const flags = new MastRuntime({
  appId: 'example', env: 'dev', baseUrl: 'https://flags.example.test', accessToken: session.accessToken,
  async fetch(url, options) {
    authorized(options)
    if (String(url).endsWith('/snapshot')) {
      return Response.json({ flags: { checkout: { value: true, variant: 'on' } }, release_version: 1, etag: 'one' })
    }
    const { events } = JSON.parse(String(options?.body))
    assert.deepEqual(events.map((e: { name: string }) => e.name), ['$mast.exposure', 'checkout_success'])
    return Response.json({ accepted: 2, rejected: 0, deduplicated: 0, errors: null })
  },
})
let polls = 0
const till = new TillClient({
  baseUrl: 'https://billing.example.test', accessToken: session.accessToken,
  async fetch(url, options) {
    authorized(options)
    if (String(url).endsWith('/payments')) {
      assert.equal(JSON.parse(String(options?.body)).idempotencyKey, 'order-1')
      return Response.json({ id: 'p1', status: 'PAYMENT_STATUS_REQUIRES_ACTION',
        flow: 'FLOW_CHECKOUT', checkoutUrl: 'https://checkout.example.test/p1' })
    }
    assert.equal(new URL(String(url)).pathname, '/v1/payments/p1')
    return Response.json({ id: 'p1', status: polls++ ? 'PAYMENT_STATUS_SUCCEEDED' : 'PAYMENT_STATUS_PENDING' })
  },
})
try {
  session.accept({ accessToken: 'user-token', accessTokenExpireTime: new Date(Date.now() + 600000).toISOString() })
  await flags.refresh()
  assert.ok(flags.bool('checkout'))
  const payment = await till.createPayment({
    purpose: 'PURPOSE_TOP_UP', flow: 'FLOW_CHECKOUT', idempotencyKey: 'order-1', currency: 'USD', amount: '500',
    successUrl: 'https://app.example.test/success', cancelUrl: 'https://app.example.test/cancel',
  })
  assert.deepEqual(paymentAction(payment), { kind: 'redirect', url: 'https://checkout.example.test/p1' })
  assert.ok(payment.id)
  // After returning from the provider only the authenticated payment status counts.
  const settled = await waitForPayment(till, payment.id, { intervalMs: 1, timeoutMs: 5000 })
  assert.equal(settled.status, 'PAYMENT_STATUS_SUCCEEDED')
  assert.equal(polls, 2)
  assert.ok(flags.track({ name: 'checkout_success' }))
  assert.equal((await flags.flush())[0].accepted, 2)
} finally {
  flags.close()
  session.clear()
}
