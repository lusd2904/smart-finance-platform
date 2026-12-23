import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { useLatestRequest, isCanceledError } from './useLatestRequest.js'

describe('useLatestRequest', () => {
  it('supersedes previous request token and aborts previous signal', () => {
    const latest = useLatestRequest()
    const first = latest.next()
    assert.equal(first.isLatest(), true)
    assert.equal(first.signal.aborted, false)

    const second = latest.next()
    assert.equal(first.isLatest(), false)
    assert.equal(first.signal.aborted, true)
    assert.equal(second.isLatest(), true)
    assert.equal(second.signal.aborted, false)

    latest.cancel()
    assert.equal(second.isLatest(), false)
    assert.equal(second.signal.aborted, true)
  })

  it('identifies axios and AbortController cancel errors', () => {
    assert.equal(isCanceledError({ code: 'ERR_CANCELED' }), true)
    assert.equal(isCanceledError({ name: 'AbortError' }), true)
    assert.equal(isCanceledError({ name: 'CanceledError' }), true)
    assert.equal(isCanceledError(new Error('network error')), false)
  })
})
