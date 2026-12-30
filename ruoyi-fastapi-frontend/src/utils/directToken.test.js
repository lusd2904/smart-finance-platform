import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  buildCleanRelativeUrl,
  extractDirectToken,
  hasDirectTokenParam,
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
