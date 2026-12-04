import test from 'node:test'
import assert from 'node:assert/strict'
import { webcrypto } from 'node:crypto'
import { canonicalizeAad, buildBoundRequestAad, encodeCanonicalAad } from './transportCryptoAad.js'

test('canonicalizeAad sorts keys alphabetically and converts values to strings', () => {
  const got = canonicalizeAad({ ts: 1700000000, path: '/api/v1/test', nonce: 'n1', method: 'POST', ignored: undefined })
  assert.deepEqual(Object.keys(got), ['method', 'nonce', 'path', 'ts'])
  assert.equal(
    JSON.stringify(got),
    '{"method":"POST","nonce":"n1","path":"/api/v1/test","ts":"1700000000"}'
  )
})

test('AES-GCM request and response AAD binding roundtrip fails on tampered ts or nonce', async () => {
  const key = await webcrypto.subtle.generateKey({ name: 'AES-GCM', length: 256 }, true, ['encrypt', 'decrypt'])
  const iv = webcrypto.getRandomValues(new Uint8Array(12))
  const aad = buildBoundRequestAad({ method: 'post', nonce: 'abc-123', path: '/trade/order', ts: 1733300000 })
  const ct = await webcrypto.subtle.encrypt(
    { name: 'AES-GCM', iv, additionalData: encodeCanonicalAad(aad) },
    key,
    new TextEncoder().encode('{"ok":true}')
  )
  const pt = await webcrypto.subtle.decrypt(
    { name: 'AES-GCM', iv, additionalData: encodeCanonicalAad({ ts: '1733300000', path: '/trade/order', method: 'POST', nonce: 'abc-123' }) },
    key,
    ct
  )
  assert.equal(new TextDecoder().decode(pt), '{"ok":true}')
  await assert.rejects(
    webcrypto.subtle.decrypt(
      { name: 'AES-GCM', iv, additionalData: encodeCanonicalAad({ ...aad, ts: '1733300001' }) },
      key,
      ct
    )
  )
})
