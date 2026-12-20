import { describe, it, beforeEach } from 'node:test'
import assert from 'node:assert/strict'

function createFakeDocument() {
  const jar = new Map()
  return {
    jar,
    get cookie() {
      return [...jar.entries()].map(([k, v]) => `${k}=${v}`).join('; ')
    },
    set cookie(raw) {
      const parts = String(raw).split(';').map(s => s.trim())
      const [pair] = parts
      const eq = pair.indexOf('=')
      if (eq < 0) return
      const key = pair.slice(0, eq)
      const val = pair.slice(eq + 1)
      const isExpired = parts.some(p => {
        const lower = p.toLowerCase()
        if (lower === 'max-age=0' || lower.startsWith('max-age=-')) return true
        if (lower.startsWith('expires=')) {
          const ts = Date.parse(p.slice(8))
          return Number.isFinite(ts) && ts <= Date.now()
        }
        return false
      })
      if (isExpired) {
        jar.delete(key)
      } else {
        jar.set(key, val)
      }
    }
  }
}

const fakeDoc = createFakeDocument()
globalThis.document = fakeDoc

const {
  CSRF_COOKIE_NAME,
  CSRF_HEADER_NAME,
  getCsrfToken,
  getCsrfHeaders,
  hasSession,
  clearClientSession,
  getToken,
  setToken,
  removeToken
} = await import('./auth.js')

describe('auth cookie & CSRF helpers', () => {
  beforeEach(() => {
    fakeDoc.jar.clear()
  })

  it('never exposes or writes Admin-Token JWT from JS', () => {
    setToken('secret-jwt')
    assert.equal(fakeDoc.jar.has('Admin-Token'), false)
    assert.equal(getToken(), '')
  })

  it('reads XSRF-TOKEN cookie and builds CSRF header', () => {
    assert.equal(hasSession(), false)
    assert.deepEqual(getCsrfHeaders(), {})

    fakeDoc.jar.set(CSRF_COOKIE_NAME, 'csrf-abc-123')
    assert.equal(hasSession(), true)
    assert.equal(getCsrfToken(), 'csrf-abc-123')
    assert.deepEqual(getCsrfHeaders(), { [CSRF_HEADER_NAME]: 'csrf-abc-123' })
  })

  it('clears CSRF and any legacy Admin-Token cookie on logout', () => {
    fakeDoc.jar.set(CSRF_COOKIE_NAME, 'csrf-xyz')
    fakeDoc.jar.set('Admin-Token', 'legacy-tok')
    removeToken()
    assert.equal(fakeDoc.jar.has(CSRF_COOKIE_NAME), false)
    assert.equal(fakeDoc.jar.has('Admin-Token'), false)
    assert.equal(hasSession(), false)

    fakeDoc.jar.set(CSRF_COOKIE_NAME, 'csrf-xyz2')
    clearClientSession()
    assert.equal(fakeDoc.jar.has(CSRF_COOKIE_NAME), false)
  })
})
