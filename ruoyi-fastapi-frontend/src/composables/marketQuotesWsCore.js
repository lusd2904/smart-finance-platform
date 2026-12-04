/**
 * 行情 WS 纯函数：URL、订阅归一化、载荷分流、自选价补丁。
 * 不依赖 Vue，可供 Node 单测直接 import。
 */

export const MAX_SUBSCRIBE_SYMBOLS = 80

export function buildMarketQuotesWsUrl({ apiBase, protocol, host, intervalSec = 15 } = {}) {
  const clamped = Math.max(3, Math.min(60, Number(intervalSec) || 15))
  const base = apiBase || '/docker-api'
  const suffix = `/ws/market/quotes?interval=${clamped}`
  if (/^https?:\/\//i.test(base)) {
    const u = new URL(String(base).replace(/\/$/, '') + suffix)
    u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:'
    return u.toString()
  }
  const proto = protocol === 'https:' ? 'wss:' : 'ws:'
  const path = `${String(base).replace(/\/$/, '')}${suffix}`
  return `${proto}//${host}${path}`
}

export function quoteKey(symbol, market) {
  return `${String(market || 'US').toUpperCase()}:${String(symbol || '').toUpperCase()}`
}

export function normalizeSubscribePairs(pairs) {
  const out = []
  const seen = new Set()
  for (const item of pairs || []) {
    let symbol = ''
    let market = 'US'
    if (typeof item === 'string') {
      const text = item.trim()
      if (text.includes(':')) {
        const [s, m] = text.split(':')
        symbol = s
        market = m || 'US'
      } else if (text.includes('.')) {
        const i = text.lastIndexOf('.')
        symbol = text.slice(0, i)
        market = text.slice(i + 1)
      } else {
        symbol = text
      }
    } else if (item && typeof item === 'object') {
      symbol = item.symbol
      market = item.market || 'US'
    }
    symbol = String(symbol || '').trim().toUpperCase()
    market = String(market || 'US').trim().toUpperCase()
    if (symbol.endsWith('.US')) {
      symbol = symbol.slice(0, -3)
      market = 'US'
    } else if (symbol.endsWith('.HK')) {
      symbol = symbol.slice(0, -3)
      market = 'HK'
    }
    if (!symbol) continue
    const key = quoteKey(symbol, market)
    if (seen.has(key)) continue
    seen.add(key)
    out.push({ symbol, market })
    if (out.length >= MAX_SUBSCRIBE_SYMBOLS) break
  }
  return out
}

export function parseQuotesWsMessage(raw) {
  if (raw === 'ping' || raw === 'pong') return { kind: 'heartbeat', raw }
  let msg
  try {
    msg = typeof raw === 'string' ? JSON.parse(raw) : raw
  } catch {
    return { kind: 'raw', raw }
  }
  if (!msg || typeof msg !== 'object') return { kind: 'raw', raw }
  if (msg.channel === 'quotes') {
    return { kind: 'quotes', data: msg.quotes || {} }
  }
  if (msg.data) {
    return { kind: 'index', data: msg.data }
  }
  return { kind: 'other', data: msg }
}

export function applyQuotePatch(rows, liveItems) {
  if (!Array.isArray(rows) || !Array.isArray(liveItems) || !liveItems.length) return rows
  const map = new Map()
  for (const quote of liveItems) {
    if (!quote || !quote.symbol) continue
    map.set(quoteKey(quote.symbol, quote.market), quote)
  }
  return rows.map((row) => {
    const quote = map.get(quoteKey(row.symbol, row.market))
    if (!quote) return row
    const last = quote.last
    const changePct = quote.changePct ?? quote.changeRate
    return {
      ...row,
      last: last ?? row.last,
      price: last ?? row.price,
      changeRate: changePct ?? row.changeRate,
      changePct: changePct ?? row.changePct,
      quoteTime: quote.quoteTime || row.quoteTime,
      quoteSource: 'live',
    }
  })
}

const WS_OPEN = 1

/**
 * 可注入依赖的行情 WS 单例中心，纯 JS 实现以便 Node 单测直接覆盖连接/防抖/后台降级轮询状态机。
 */
export function createQuotesHub({
  intervalSec = 15,
  pollIntervalMs = 60000,
  initialRestDelayMs = 1500,
  fetchIndex,
  getToken = () => '',
  getWsUrl,
  WebSocketCtor = typeof WebSocket !== 'undefined' ? WebSocket : null,
  doc = typeof document !== 'undefined' ? document : null,
} = {}) {
  const indexListeners = new Set()
  const quoteSubs = new Map()
  let seq = 0
  let ws = null
  let pollTimer = null
  let retryTimer = null
  let initialRestTimer = null
  let closed = true
  let attempt = 0
  let polling = false
  let hasReceivedIndexFrame = false
  let pendingVisibleRest = false
  let visibilityBound = false
  let lastIndex = null
  let lastQuotes = null

  function isHidden() {
    return Boolean(doc && (doc.hidden === true || doc.visibilityState === 'hidden'))
  }

  function mergedPairs() {
    const all = []
    for (const sub of quoteSubs.values()) all.push(...sub.pairs)
    return normalizeSubscribePairs(all)
  }

  function clearInitialRestTimer() {
    if (initialRestTimer) {
      clearTimeout(initialRestTimer)
      initialRestTimer = null
    }
  }

  function emitIndex(data) {
    hasReceivedIndexFrame = true
    pendingVisibleRest = false
    clearInitialRestTimer()
    lastIndex = data
    for (const cb of indexListeners) {
      try {
        cb(data)
      } catch {
        /* listener 异常不影响通道 */
      }
    }
  }

  function emitQuotes(data) {
    lastQuotes = data
    const items = (data && data.items) || []
    for (const sub of quoteSubs.values()) {
      try {
        sub.cb({ items })
      } catch {
        /* listener 异常不影响通道 */
      }
    }
  }

  function isWsOpen() {
    const openState = (WebSocketCtor && WebSocketCtor.OPEN) || WS_OPEN
    return Boolean(ws && ws.readyState === openState)
  }

  function sendJson(payload) {
    if (isWsOpen()) {
      ws.send(JSON.stringify(payload))
    }
  }

  function sendSubscribe() {
    sendJson({ type: 'subscribe', symbols: mergedPairs() })
  }

  async function loadRest() {
    if (typeof fetchIndex !== 'function') return
    try {
      const data = await fetchIndex()
      emitIndex(data || {})
    } catch {
      /* 保留上次快照 */
    }
  }

  function scheduleInitialRest() {
    if (closed || hasReceivedIndexFrame || indexListeners.size === 0 || initialRestTimer) return
    initialRestTimer = setTimeout(() => {
      initialRestTimer = null
      if (closed || hasReceivedIndexFrame || indexListeners.size === 0) return
      if (isHidden()) {
        pendingVisibleRest = true
        return
      }
      loadRest()
    }, initialRestDelayMs)
  }

  function pollTick() {
    if (closed || !polling || indexListeners.size === 0) return
    if (isHidden()) {
      pendingVisibleRest = true
      return
    }
    pendingVisibleRest = false
    loadRest()
  }

  function resetPollInterval() {
    if (pollTimer) {
      clearInterval(pollTimer)
      pollTimer = null
    }
    if (polling && !closed) {
      pollTimer = setInterval(pollTick, pollIntervalMs)
    }
  }

  function stopPoll() {
    polling = false
    if (pollTimer) {
      clearInterval(pollTimer)
      pollTimer = null
    }
  }

  function startPoll() {
    stopPoll()
    if (closed) return
    polling = true
    if (!hasReceivedIndexFrame && indexListeners.size > 0) {
      clearInitialRestTimer()
      if (isHidden()) {
        pendingVisibleRest = true
      } else {
        loadRest()
      }
    }
    resetPollInterval()
  }

  function handleVisibilityChange() {
    if (closed || isHidden()) return
    if (!ws && !retryTimer && (indexListeners.size > 0 || quoteSubs.size > 0)) {
      connect()
    }
    if (indexListeners.size === 0) return
    if (polling || pendingVisibleRest) {
      pendingVisibleRest = false
      clearInitialRestTimer()
      loadRest()
      if (polling) resetPollInterval()
    }
  }

  function bindVisibility() {
    if (visibilityBound || !doc || typeof doc.addEventListener !== 'function') return
    doc.addEventListener('visibilitychange', handleVisibilityChange)
    visibilityBound = true
  }

  function unbindVisibility() {
    if (!visibilityBound || !doc || typeof doc.removeEventListener !== 'function') return
    doc.removeEventListener('visibilitychange', handleVisibilityChange)
    visibilityBound = false
  }

  function connect() {
    if (closed) return
    if (!WebSocketCtor || typeof getWsUrl !== 'function') {
      startPoll()
      return
    }
    try {
      ws = new WebSocketCtor(getWsUrl(intervalSec))
    } catch {
      startPoll()
      return
    }
    ws.onopen = () => {
      attempt = 0
      stopPoll()
      pendingVisibleRest = false
      const token = getToken()
      if (token && isWsOpen()) {
        ws.send(JSON.stringify({ type: 'auth', token }))
      }
      sendSubscribe()
    }
    ws.onmessage = (ev) => {
      const parsed = parseQuotesWsMessage(ev.data)
      if (parsed.kind === 'index') emitIndex(parsed.data)
      else if (parsed.kind === 'quotes') emitQuotes(parsed.data)
    }
    ws.onerror = () => {}
    ws.onclose = (ev) => {
      ws = null
      if (closed) return
      if (ev && ev.code === 4401) {
        closed = true
        stopPoll()
        return
      }
      startPoll()
      if (!isHidden()) {
        const delay = Math.min(30000, 2000 * 2 ** Math.min(attempt, 4))
        attempt += 1
        retryTimer = setTimeout(connect, delay)
      }
    }
  }

  function ensureStarted() {
    if (!closed) return
    closed = false
    hasReceivedIndexFrame = false
    pendingVisibleRest = false
    bindVisibility()
    connect()
    if (indexListeners.size > 0 && !polling) {
      scheduleInitialRest()
    }
  }

  function maybeStop() {
    if (indexListeners.size || quoteSubs.size) return
    closed = true
    stopPoll()
    clearInitialRestTimer()
    pendingVisibleRest = false
    unbindVisibility()
    if (retryTimer) {
      clearTimeout(retryTimer)
      retryTimer = null
    }
    if (ws) {
      ws.onclose = null
      ws.close()
      ws = null
    }
  }

  return {
    subscribeIndex(cb) {
      if (typeof cb !== 'function') return () => {}
      indexListeners.add(cb)
      ensureStarted()
      if (lastIndex) cb(lastIndex)
      if (!hasReceivedIndexFrame && !polling) {
        scheduleInitialRest()
      }
      return () => {
        indexListeners.delete(cb)
        maybeStop()
      }
    },
    subscribeQuotes(pairs, cb) {
      if (typeof cb !== 'function') return () => {}
      const id = ++seq
      quoteSubs.set(id, { pairs: normalizeSubscribePairs(pairs), cb })
      ensureStarted()
      sendSubscribe()
      if (lastQuotes) cb({ items: lastQuotes.items || [] })
      return () => {
        quoteSubs.delete(id)
        sendSubscribe()
        maybeStop()
      }
    },
    reloadIndex: loadRest,
    forceDisconnect() {
      indexListeners.clear()
      quoteSubs.clear()
      maybeStop()
    },
  }
}
