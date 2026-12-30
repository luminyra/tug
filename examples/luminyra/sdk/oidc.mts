import assert from 'node:assert/strict'
import { wardOidc } from '@luminyra/ward'
import { UserManager } from 'oidc-client-ts'

const auth = wardOidc(UserManager, 'https://id.example.test', 'example', 'https://app.example.test/return')
try {
  assert.equal(auth.manager.settings.disablePKCE, false)
  assert.equal(auth.manager.settings.automaticSilentRenew, true)
  await assert.rejects(auth.callback('https://app.example.test/return?iss=wrong'), /issuer/)
} finally {
  auth.manager.stopSilentRenew()
}
