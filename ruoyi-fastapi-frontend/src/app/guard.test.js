import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  FORCE_MOBILE_COOKIE,
  isAppPath,
  isForceMobileQuery,
  isForcePcQuery,
  isLegacyMobilePath,
  isMobilePath,
  mobileHomePath,
  mobileLoginPath,
  parseMFlag,
  persistShellForce,
  readShellForce,
  shellForceRedirect
} from './guard.js'

describe('isMobilePath / isAppPath / isLegacyMobilePath', () => {
  it('matches only the /app tree as active mobile paths and flags /m as legacy', () => {
    assert.equal(isMobilePath('/app'), true)
    assert.equal(isMobilePath('/app/login'), true)
    assert.equal(isMobilePath('/app/research'), true)
    assert.equal(isAppPath('/app/symbol/AAPL'), true)
    assert.equal(isMobilePath('/m'), false)
    assert.equal(isMobilePath('/m/login'), false)
    assert.equal(isMobilePath('/m/symbol/AAPL'), false)
    assert.equal(isLegacyMobilePath('/m'), true)
    assert.equal(isLegacyMobilePath('/m/login'), true)
    assert.equal(isLegacyMobilePath('/app'), false)
    assert.equal(isMobilePath('/login'), false)
    assert.equal(isMobilePath('/market/heat'), false)
    assert.equal(isMobilePath('/me'), false)
  })
})

describe('parseMFlag', () => {
  it('maps 1 / 0 and leaves other values alone', () => {
    assert.equal(parseMFlag('1'), 1)
    assert.equal(parseMFlag(1), 1)
    assert.equal(parseMFlag('true'), 1)
    assert.equal(parseMFlag('0'), 0)
    assert.equal(parseMFlag(0), 0)
    assert.equal(parseMFlag('false'), 0)
    assert.equal(parseMFlag(''), null)
    assert.equal(parseMFlag(undefined), null)
  })
})

describe('isForceMobileQuery / isForcePcQuery', () => {
  it('splits ?m=1 and ?m=0', () => {
    assert.equal(isForceMobileQuery({ m: '1' }), true)
    assert.equal(isForcePcQuery({ m: '0' }), true)
    assert.equal(isForceMobileQuery({ m: '0' }), false)
    assert.equal(isForcePcQuery({ m: '1' }), false)
    assert.equal(isForceMobileQuery({}), false)
  })
})

describe('readShellForce / persistShellForce', () => {
  it('lets the query win and writes sfp_m for later visits', () => {
    const store = { sfp_m: '0' }
    const jar = {
      get: (k) => store[k],
      set: (k, v, opts) => {
        store[k] = v
        jar.lastOpts = opts
      }
    }
    assert.equal(readShellForce({ m: '1' }, jar), 1)
    assert.equal(readShellForce({}, jar), 0)
    persistShellForce(1, jar)
    assert.equal(store[FORCE_MOBILE_COOKIE], '1')
    assert.equal(jar.lastOpts.path, '/')
    assert.equal(readShellForce({}, jar), 1)
    persistShellForce(0, jar)
    assert.equal(readShellForce({ m: '1' }, jar), 1)
    assert.equal(readShellForce({}, jar), 0)
  })

  it('adds Secure attribute to sfp_m cookie under HTTPS', () => {
    const prevDoc = globalThis.document
    const prevLoc = globalThis.location
    let written = ''
    globalThis.document = {
      get cookie() { return written },
      set cookie(v) { written = v }
    }
    globalThis.location = { protocol: 'https:', pathname: '/app' }
    try {
      persistShellForce(1)
      assert.match(written, /sfp_m=1/)
      assert.match(written, /;\s*Secure\b/)
    } finally {
      globalThis.document = prevDoc
      globalThis.location = prevLoc
    }
  })
})

describe('shellForceRedirect', () => {
  it('forces /app for m=1 and PC for m=0', () => {
    assert.equal(shellForceRedirect('/login', 1, false), '/app/login')
    assert.equal(shellForceRedirect('/portal', 1, true), '/app')
    assert.equal(shellForceRedirect('/m', 1, false), '/app/login')
    assert.equal(shellForceRedirect('/m', 1, true), '/app')
    assert.equal(shellForceRedirect('/m/picks', 0, false), '/login')
    assert.equal(shellForceRedirect('/m', 0, true), '/portal')
    assert.equal(shellForceRedirect('/login', 0, false), null)
    assert.equal(shellForceRedirect('/app', null, false), null)
    assert.equal(shellForceRedirect('/app', 1, true), null)
    assert.equal(shellForceRedirect('/app/picks', 1, false), null)
    assert.equal(shellForceRedirect('/app', 0, true), '/portal')
    assert.equal(shellForceRedirect('/app/picks', 0, false), '/login')
  })
})

describe('mobileLoginPath / mobileHomePath', () => {
  it('always resolves to /app/login and /app', () => {
    assert.equal(mobileLoginPath('/app'), '/app/login')
    assert.equal(mobileLoginPath('/m'), '/app/login')
    assert.equal(mobileHomePath('/app/picks'), '/app')
    assert.equal(mobileHomePath('/m/picks'), '/app')
  })
})
