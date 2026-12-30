import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  INITIAL_DIRECT_TOKEN_FLAG_KEY,
  INITIAL_DIRECT_TOKEN_KEY,
  buildCleanRelativeUrl,
  consumeInitialDirectToken,
  extractDirectToken,
  hasDirectTokenParam,
  hasInitialDirectToken,
  replaceBrowserUrl,
  stripDirectTokenFromQuery
} from './directToken.js'

describe('directToken helpers', () => {
  it('prefers cd_token over token alias and trims whitespace', () => {
    assert.equal(extractDirectToken({ cd_token: '  tok-primary  ', token: 'tok-alias' }), 'tok-primary')
    assert.equal(extractDirectToken({ token: '  tok-alias  ' }), 'tok-alias')
    assert.equal(extractDirectToken({ cd_token: ['', 'tok-second'] }), 'tok-second')
    assert.equal(extractDirectToken({}, '?cd_token=tok-search&tab=us'), 'tok-search')
    assert.equal(extractDirectToken({}, '?token=tok-search-alias'), 'tok-search-alias')
    assert.equal(extractDirectToken({ tab: 'us' }, '?tab=us'), '')
  })

  it('detects presence even for empty cd_token parameter so URL can be scrubbed', () => {
    assert.equal(hasDirectTokenParam({ cd_token: '' }), true)
    assert.equal(hasDirectTokenParam({}, '?token='), true)
    assert.equal(hasDirectTokenParam({ tab: 'picks' }, '?tab=picks'), false)
  })

  it('reads initial direct token stashed by index.html with proper fallback priority', () => {
    const stashedWin = {
      [INITIAL_DIRECT_TOKEN_KEY]: '  tok-initial  ',
      [INITIAL_DIRECT_TOKEN_FLAG_KEY]: true
    }
    assert.equal(hasInitialDirectToken(stashedWin), true)
    assert.equal(hasDirectTokenParam({}, '', stashedWin), true)
    assert.equal(extractDirectToken({}, '', stashedWin), 'tok-initial')
    // Route query and browser search win over stashed initial token
    assert.equal(extractDirectToken({ cd_token: 'tok-query' }, '', stashedWin), 'tok-query')
    assert.equal(extractDirectToken({}, '?token=tok-search', stashedWin), 'tok-search')
    // Empty initial token still marks presence via flag
    const emptyFlagWin = {
      [INITIAL_DIRECT_TOKEN_KEY]: '',
      [INITIAL_DIRECT_TOKEN_FLAG_KEY]: true
    }
    assert.equal(hasInitialDirectToken(emptyFlagWin), true)
    assert.equal(hasDirectTokenParam({}, '', emptyFlagWin), true)
    assert.equal(extractDirectToken({}, '', emptyFlagWin), '')
  })

  it('consumes and immediately deletes initial direct token globals from window', () => {
    const fakeWin = {
      [INITIAL_DIRECT_TOKEN_KEY]: '  tok-once  ',
      [INITIAL_DIRECT_TOKEN_FLAG_KEY]: true
    }
    const first = consumeInitialDirectToken(fakeWin)
    assert.deepEqual(first, { hadToken: true, token: 'tok-once' })
    assert.equal(Object.prototype.hasOwnProperty.call(fakeWin, INITIAL_DIRECT_TOKEN_KEY), false)
    assert.equal(Object.prototype.hasOwnProperty.call(fakeWin, INITIAL_DIRECT_TOKEN_FLAG_KEY), false)
    assert.equal(INITIAL_DIRECT_TOKEN_KEY in fakeWin, false)
    assert.equal(INITIAL_DIRECT_TOKEN_FLAG_KEY in fakeWin, false)

    // Subsequent consumption returns empty and never replays
    assert.deepEqual(consumeInitialDirectToken(fakeWin), { hadToken: false, token: '' })
  })

  it('consumes empty-token flag and gracefully handles null or non-configurable globals', () => {
    const emptyWin = {
      [INITIAL_DIRECT_TOKEN_KEY]: '   ',
      [INITIAL_DIRECT_TOKEN_FLAG_KEY]: true
    }
    assert.deepEqual(consumeInitialDirectToken(emptyWin), { hadToken: true, token: '' })
    assert.equal(INITIAL_DIRECT_TOKEN_KEY in emptyWin, false)
    assert.equal(INITIAL_DIRECT_TOKEN_FLAG_KEY in emptyWin, false)

    assert.deepEqual(consumeInitialDirectToken(null), { hadToken: false, token: '' })

    const lockedWin = {}
    Object.defineProperty(lockedWin, INITIAL_DIRECT_TOKEN_KEY, {
      value: 'tok-locked',
      writable: true,
      configurable: false
    })
    Object.defineProperty(lockedWin, INITIAL_DIRECT_TOKEN_FLAG_KEY, {
      value: true,
      writable: true,
      configurable: false
    })
    assert.deepEqual(consumeInitialDirectToken(lockedWin), { hadToken: true, token: 'tok-locked' })
    assert.equal(lockedWin[INITIAL_DIRECT_TOKEN_KEY], undefined)
    assert.equal(lockedWin[INITIAL_DIRECT_TOKEN_FLAG_KEY], undefined)
  })

  it('strips cd_token and token while preserving all business query parameters', () => {
    const cleaned = stripDirectTokenFromQuery({
      cd_token: 'secret-a',
      token: 'secret-b',
      tab: 'us',
      symbol: 'AAPL'
    })
    assert.deepEqual(cleaned, { tab: 'us', symbol: 'AAPL' })
    assert.equal(
      buildCleanRelativeUrl('/app/picks', '?cd_token=secret&tab=us&token=alias', '#top'),
      '/app/picks?tab=us#top'
    )
    assert.equal(
      buildCleanRelativeUrl('/app/sentiment', '?cd_token=secret', ''),
      '/app/sentiment'
    )
  })

  it('erases token from browser history via replaceState safely', () => {
    const calls = []
    const fakeWin = {
      history: {
        state: { back: null },
        replaceState(state, title, url) {
          calls.push({ state, title, url })
        }
      }
    }
    assert.equal(replaceBrowserUrl('/app/picks?tab=us', fakeWin), true)
    assert.equal(calls.length, 1)
    assert.equal(calls[0].url, '/app/picks?tab=us')
    assert.deepEqual(calls[0].state, { back: null })

    // Gracefully handles missing or throwing history API
    assert.equal(replaceBrowserUrl('/app/picks', null), false)
    assert.equal(
      replaceBrowserUrl('/app/picks', {
        history: {
          replaceState() {
            throw new Error('SecurityError')
          }
        }
      }),
      false
    )
  })
})
