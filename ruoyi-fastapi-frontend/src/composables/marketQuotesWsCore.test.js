import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  applyQuotePatch,
  buildMarketQuotesWsUrl,
  createQuotesHub,
  normalizeSubscribePairs,
  parseQuotesWsMessage,
} from './marketQuotesWsCore.js'

function createFakeEnv() {
  const sockets = []
  class FakeWebSocket {
    static OPEN = 1
    constructor(url) {
      this.url = url
      this.readyState = 0
      this.sent = []
      this.closed = false
      sockets.push(this)
    }
    open() {
      this.readyState = FakeWebSocket.OPEN
      if (this.onopen) this.onopen()
    }
    receive(payload) {
      if (this.onmessage) {
        this.onmessage({ data: typeof payload === 'string' ? payload : JSON.stringify(payload) })
      }
    }
    send(data) {
      this.sent.push(JSON.parse(data))
    }
    drop() {
      this.readyState = 3
      if (this.onclose) this.onclose()
    }
    close() {
      this.closed = true
      this.readyState = 3
      if (this.onclose) this.onclose()
    }
  }

  const listeners = new Map()
  const doc = {
    hidden: false,
    visibilityState: 'visible',
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set())
      listeners.get(type).add(fn)
    },
    removeEventListener(type, fn) {
      listeners.get(type)?.delete(fn)
    },
    setHidden(hidden) {
      this.hidden = hidden
      this.visibilityState = hidden ? 'hidden' : 'visible'
      for (const fn of listeners.get('visibilitychange') || []) fn()
    },
    listenerCount(type) {
      return listeners.get(type)?.size || 0
    },
  }

  return { sockets, FakeWebSocket, doc }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

describe('marketQuotesWsCore pure helpers', () => {
  it('builds ws url and clamps interval', () => {
    assert.equal(
      buildMarketQuotesWsUrl({ apiBase: '/docker-api', protocol: 'https:', host: 'sfp.example', intervalSec: 1 }),
      'wss://sfp.example/docker-api/ws/market/quotes?interval=3'
    )
    assert.equal(
      buildMarketQuotesWsUrl({ apiBase: 'http://127.0.0.1:9099', intervalSec: 120 }),
      'ws://127.0.0.1:9099/ws/market/quotes?interval=60'
    )
  })

  it('normalizes and deduplicates subscribe pairs', () => {
    assert.deepEqual(
      normalizeSubscribePairs(['aapl.us', { symbol: 'AAPL', market: 'US' }, '0700:HK']),
      [
        { symbol: 'AAPL', market: 'US' },
        { symbol: '0700', market: 'HK' },
      ]
    )
  })

  it('parses ws frames and applies quote patches', () => {
    assert.deepEqual(parseQuotesWsMessage('ping'), { kind: 'heartbeat', raw: 'ping' })
    assert.deepEqual(parseQuotesWsMessage(JSON.stringify({ data: { items: [1] } })), {
      kind: 'index',
      data: { items: [1] },
    })
    assert.deepEqual(parseQuotesWsMessage(JSON.stringify({ channel: 'quotes', quotes: { items: [{ symbol: 'AAPL' }] } })), {
      kind: 'quotes',
      data: { items: [{ symbol: 'AAPL' }] },
    })
    const patched = applyQuotePatch(
      [{ symbol: 'AAPL', market: 'US', price: 100, changeRate: 0 }],
      [{ symbol: 'AAPL', market: 'US', last: 105.5, changePct: 2.5 }]
    )
    assert.equal(patched[0].price, 105.5)
    assert.equal(patched[0].changeRate, 2.5)
    assert.equal(patched[0].quoteSource, 'live')
  })
})

describe('createQuotesHub首屏防抖与后台轮询门控', () => {
  it('avoids duplicate initial REST call when WS connects and pushes index frame in time', async () => {
    const { sockets, FakeWebSocket, doc } = createFakeEnv()
    let restCalls = 0
    const received = []
    const hub = createQuotesHub({
      initialRestDelayMs: 40,
      pollIntervalMs: 60,
      fetchIndex: async () => {
        restCalls += 1
        return { items: [{ symbol: 'NDX', last: 20000 }] }
      },
      getToken: () => 'tok-1',
      getWsUrl: () => 'ws://test/quotes',
      WebSocketCtor: FakeWebSocket,
      doc,
    })

    const unsub = hub.subscribeIndex((d) => received.push(d))
    assert.equal(sockets.length, 1)
    assert.equal(restCalls, 0)

    sockets[0].open()
    sockets[0].receive({ data: { items: [{ symbol: 'SPX', last: 5800 }] } })

    await sleep(70)
    assert.equal(restCalls, 0)
    assert.equal(received.length, 1)
    assert.equal(received[0].items[0].symbol, 'SPX')
    assert.deepEqual(sockets[0].sent[0], { type: 'auth', token: 'tok-1' })

    unsub()
    assert.equal(sockets[0].closed, true)
    assert.equal(doc.listenerCount('visibilitychange'), 0)
  })

  it('falls back to initial REST once if WS does not deliver index frame before debounce timeout', async () => {
    const { FakeWebSocket, doc } = createFakeEnv()
    let restCalls = 0
    const received = []
    const hub = createQuotesHub({
      initialRestDelayMs: 30,
      pollIntervalMs: 100,
      fetchIndex: async () => {
        restCalls += 1
        return { items: [{ symbol: 'SPX', last: 5790 }] }
      },
      getWsUrl: () => 'ws://test/quotes',
      WebSocketCtor: FakeWebSocket,
      doc,
    })

    const unsub = hub.subscribeIndex((d) => received.push(d))
    assert.equal(restCalls, 0)
    await sleep(55)
    assert.equal(restCalls, 1)
    assert.equal(received.length, 1)
    unsub()
  })

  it('does not fetch index REST when only subscribeQuotes is active', async () => {
    const { FakeWebSocket, doc } = createFakeEnv()
    let restCalls = 0
    const hub = createQuotesHub({
      initialRestDelayMs: 25,
      pollIntervalMs: 40,
      fetchIndex: async () => {
        restCalls += 1
        return { items: [] }
      },
      getWsUrl: () => 'ws://test/quotes',
      WebSocketCtor: FakeWebSocket,
      doc,
    })

    const unsub = hub.subscribeQuotes([{ symbol: 'AAPL', market: 'US' }], () => {})
    await sleep(60)
    assert.equal(restCalls, 0)
    unsub()
  })

  it('gates degraded REST polling on document.hidden and fetches once when returning visible', async () => {
    const { sockets, FakeWebSocket, doc } = createFakeEnv()
    let restCalls = 0
    const hub = createQuotesHub({
      initialRestDelayMs: 30,
      pollIntervalMs: 35,
      fetchIndex: async () => {
        restCalls += 1
        return { items: [{ symbol: 'SPX', last: 5800 + restCalls }] }
      },
      getWsUrl: () => 'ws://test/quotes',
      WebSocketCtor: FakeWebSocket,
      doc,
    })

    const unsub = hub.subscribeIndex(() => {})
    // WS connects and delivers first frame so initial REST is skipped
    sockets[0].open()
    sockets[0].receive({ data: { items: [{ symbol: 'SPX', last: 5800 }] } })
    assert.equal(restCalls, 0)

    // Hide tab BEFORE WS disconnects -> degraded polling must skip REST while hidden
    doc.setHidden(true)
    sockets[0].drop()
    await sleep(95)
    assert.equal(restCalls, 0, 'hidden tab must skip degraded REST poll ticks')

    // Returning to visible triggers an immediate catch-up REST fetch
    doc.setHidden(false)
    await sleep(10)
    assert.equal(restCalls, 1, 'becoming visible must fetch once immediately')

    // Subsequent visible poll tick fires normally
    await sleep(45)
    assert.ok(restCalls >= 2, 'visible degraded poll should resume normal cadence')

    // Cleanup removes timers and visibility listener
    unsub()
    const afterUnsub = restCalls
    await sleep(50)
    assert.equal(restCalls, afterUnsub)
    assert.equal(doc.listenerCount('visibilitychange'), 0)
  })
})
