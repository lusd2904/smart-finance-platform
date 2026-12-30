import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  FORCE_MOBILE_COOKIE,
  STANDALONE_SESSION_KEY,
  isAppPath,
  isCloudDockHost,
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

describe('isCloudDockHost', () => {
  const safariNav = {
    userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1'
  }
  const plainWin = { location: { search: '' } }

  it('returns false for regular Safari / Chrome browsers', () => {
    assert.equal(isCloudDockHost({}, { win: plainWin, nav: safariNav }), false)
    assert.equal(isCloudDockHost({ standalone: '0' }, { win: plainWin, nav: safariNav }), false)
  })

  it('detects CloudDock userAgent case-insensitively', () => {
    assert.equal(
      isCloudDockHost({}, { win: plainWin, nav: { userAgent: 'Mozilla/5.0 CloudDock/3.0 Mobile' } }),
      true
    )
    assert.equal(
      isCloudDockHost({}, { win: plainWin, nav: { userAgent: 'clouddock-ios/2.1' } }),
      true
    )
  })

  it('detects injected window.CloudShell bridge', () => {
    assert.equal(
      isCloudDockHost({}, { win: { CloudShell: {}, location: { search: '' } }, nav: safariNav }),
      true
    )
  })

  it('detects standalone=1 query from route query or location.search', () => {
    assert.equal(isCloudDockHost({ standalone: '1' }, { win: plainWin, nav: safariNav }), true)
    assert.equal(isCloudDockHost({ standalone: 'true' }, { win: plainWin, nav: safariNav }), true)
    assert.equal(
      isCloudDockHost({}, { win: { location: { search: '?standalone=1&tab=us' } }, nav: safariNav }),
      true
    )
  })

  it('persists standalone=1 in sessionStorage across navigations and exits on standalone=0/false', () => {
    const backing = new Map()
    const mockStorage = {
      getItem: (k) => (backing.has(k) ? backing.get(k) : null),
      setItem: (k, v) => { backing.set(k, String(v)) },
      removeItem: (k) => { backing.delete(k) }
    }
    const winWithStorage = { location: { search: '' }, sessionStorage: mockStorage }

    // Entering via query ?standalone=1 persists sticky flag
    assert.equal(isCloudDockHost({ standalone: '1' }, { win: winWithStorage, nav: safariNav }), true)
    assert.equal(backing.get(STANDALONE_SESSION_KEY), '1')

    // Subsequent navigations without standalone query stay embedded
    assert.equal(isCloudDockHost({}, { win: winWithStorage, nav: safariNav }), true)

    // Explicit standalone=0 clears sticky flag and exits embedded mode
    assert.equal(isCloudDockHost({ standalone: '0' }, { win: winWithStorage, nav: safariNav }), false)
    assert.equal(backing.has(STANDALONE_SESSION_KEY), false)
    assert.equal(isCloudDockHost({}, { win: winWithStorage, nav: safariNav }), false)

    // Also supports standalone=true via location.search and standalone=false exit
    assert.equal(
      isCloudDockHost({}, { win: { location: { search: '?standalone=true' }, sessionStorage: mockStorage }, nav: safariNav }),
      true
    )
    assert.equal(backing.get(STANDALONE_SESSION_KEY), '1')
    assert.equal(isCloudDockHost({ standalone: 'false' }, { win: winWithStorage, nav: safariNav }), false)
    assert.equal(backing.has(STANDALONE_SESSION_KEY), false)

    // Explicit query standalone=0 overrides stale location.search ?standalone=1
    assert.equal(isCloudDockHost({ standalone: '1' }, { win: winWithStorage, nav: safariNav }), true)
    assert.equal(
      isCloudDockHost({ standalone: '0' }, { win: { location: { search: '?standalone=1' }, sessionStorage: mockStorage }, nav: safariNav }),
      false
    )
    assert.equal(backing.has(STANDALONE_SESSION_KEY), false)
  })

  it('degrades gracefully when sessionStorage is unavailable or throws (private mode)', () => {
    const throwingStorage = {
      getItem() { throw new Error('SecurityError') },
      setItem() { throw new Error('QuotaExceededError') },
      removeItem() { throw new Error('SecurityError') }
    }
    assert.equal(isCloudDockHost({ standalone: '1' }, { win: plainWin, nav: safariNav, storage: throwingStorage }), true)
    assert.equal(isCloudDockHost({ standalone: '0' }, { win: plainWin, nav: safariNav, storage: throwingStorage }), false)
    assert.equal(isCloudDockHost({}, { win: plainWin, nav: safariNav, storage: throwingStorage }), false)

    const restrictedWin = { location: { search: '' } }
    Object.defineProperty(restrictedWin, 'sessionStorage', {
      get() { throw new Error('SecurityError') }
    })
    assert.equal(isCloudDockHost({}, { win: restrictedWin, nav: safariNav }), false)
    assert.equal(isCloudDockHost({ standalone: '1' }, { win: restrictedWin, nav: safariNav }), true)
  })
})
