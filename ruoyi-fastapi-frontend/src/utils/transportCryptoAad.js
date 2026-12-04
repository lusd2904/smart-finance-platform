export function canonicalizeAad(aad) {
  const src = aad && typeof aad === 'object' ? aad : {}
  const sorted = {}
  Object.keys(src)
    .sort()
    .forEach(key => {
      if (src[key] !== undefined && src[key] !== null) {
        sorted[key] = String(src[key])
      }
    })
  return sorted
}

export function buildBoundRequestAad({ method, nonce, path, ts }) {
  return canonicalizeAad({
    method: String(method || '').toUpperCase(),
    nonce: String(nonce || ''),
    path: String(path || ''),
    ts: String(ts || '')
  })
}

export function encodeCanonicalAad(aad) {
  return new TextEncoder().encode(JSON.stringify(canonicalizeAad(aad)))
}
