import assert from 'node:assert/strict'
import { CrateClient, uploadResumable, type UploadCheckpoint } from '@luminyra/crate'
import { CrateUploadClient, uploadSha256 } from '@luminyra/crate-upload'
import { MurmurClient, MurmurFeed, resolveMedia } from '@luminyra/murmur'
import { BerthClient } from '@luminyra/berth'

const baseUrl = 'https://app.example.test'
const key = 'demo/file'
const contentType = 'image/png'
const media = 'https://cdn.example.test/image'
const blob = new Blob(['abcdef'], { type: contentType })
const storage = 'https://storage.example.test/'
const part = (number: number) => ({ number, size: '3', offset: String(3 * (number - 1)), method: 'PUT', url: storage + number })
const transferred: string[] = []
let interrupted = false
const transport: typeof fetch = async (input, init) => {
  const url = new URL(String(input))
  const headers = new Headers(init?.headers)
  if (url.origin === new URL(storage).origin) {
    assert.equal(headers.has('Authorization'), false)
    assert.equal(init?.method, 'PUT')
    if (url.pathname === '/2' && !interrupted) {
      interrupted = true
      return new Response(null, { status: 503 })
    }
    assert.ok(init?.body instanceof Blob)
    transferred.push(await init.body.text())
    return new Response(null, { status: 204 })
  }
  assert.equal(headers.get('Authorization'), 'Bearer user-token')
  const body = JSON.parse(String(init?.body ?? '{}'))
  switch (url.pathname) {
    case '/v1/files/uploads':
      return Response.json({ file: { key, size: '6' }, partCount: 2, partSize: '3', parts: [part(1), part(2)] })
    case '/v1/files/demo/file:partAddresses':
      assert.deepEqual(body.numbers, [2])
      return Response.json({ parts: [part(2)] })
    case '/v1/files/demo/file:complete':
      assert.deepEqual(transferred, ['abc', 'def'])
      return Response.json({ key, contentType })
    case '/v1/feed/posts':
      assert.deepEqual(body.content.attachments, [{ key, contentType }])
      return Response.json({ post: { id: 'post', content: body.content } })
    case '/v1/files/downloads':
      assert.deepEqual(body.keys, [key])
      return Response.json({ downloads: [{ file: { key }, url: media }] })
    case '/v1/installs':
      return Response.json({ installs: [] })
    default: throw Error('Unexpected request')
  }
}
const options = { baseUrl, accessToken: 'user-token', fetch: transport }
const crate = new CrateClient(options)
const uploader = new CrateUploadClient({ baseUrl, fetch: transport })
const transfer = { sha256: uploadSha256, sendSession: uploader.sendSession.bind(uploader) }
let checkpoint: UploadCheckpoint | undefined
const upload = () => uploadResumable(crate, transfer, blob, {
  purpose: 'post', checkpoint, retries: 0, concurrency: 1,
  onCheckpoint: snapshot => { checkpoint = snapshot },
})
await assert.rejects(upload())
assert.deepEqual(checkpoint?.completed, [1])
const file = await upload()
const feed = new MurmurFeed(new MurmurClient(options))
const { post } = await feed.publish('draft-1', { attachments: [{ key: file.key, contentType: file.contentType }] })
assert.deepEqual(await resolveMedia(crate, post?.content?.attachments ?? []), [media])
assert.deepEqual((await new BerthClient(options).listInstalls()).installs, [])
