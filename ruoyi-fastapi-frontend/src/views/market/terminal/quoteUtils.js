/**
 * 行情交易终端纯逻辑与格式化工具。
 * 不依赖 Vue / Element Plus，可供组件复用并直接通过 Node 单测验证。
 */
import { formatBeijingTime } from '../../../utils/beijingTime.js'

export const PERIOD_OPTIONS = [
  { label: '分时', value: 'intraday' },
  { label: '5日', value: '5d' },
  { label: '日K', value: 'daily' },
  { label: '周K', value: 'weekly' },
  { label: '月K', value: 'monthly' },
  { label: '5分', value: 'm5' }
]

export function stockGroupsOf(s) {
  if (Array.isArray(s?.groups) && s.groups.length) return s.groups
  if (s?.group) return [s.group]
  return []
}

export function collectWatchGroupNames(list) {
  const names = ['全部']
  const seen = new Set(names)
  ;(list || []).forEach((s) => {
    stockGroupsOf(s).forEach((g) => {
      if (g && !seen.has(g)) {
        seen.add(g)
        names.push(g)
      }
    })
  })
  return names
}

export function computeWatchStats(list) {
  const rows = list || []
  let up = 0
  let down = 0
  let flat = 0
  let sum = 0
  let n = 0
  rows.forEach((s) => {
    const r = Number(s.changeRate)
    if (!Number.isFinite(r)) {
      flat += 1
      return
    }
    sum += r
    n += 1
    if (r > 0.0001) up += 1
    else if (r < -0.0001) down += 1
    else flat += 1
  })
  const total = Math.max(1, rows.length)
  return {
    up,
    down,
    flat,
    avg: n ? sum / n : 0,
    upPct: Math.round((up / total) * 100),
    downPct: Math.round((down / total) * 100)
  }
}

export function filterWatchStocks(stocks, group, keyword) {
  let list = stocks || []
  if (group && group !== '全部') {
    list = list.filter((s) => {
      const gs = Array.isArray(s.groups) && s.groups.length ? s.groups : []
      if (gs.includes(group)) return true
      return s.group === group
    })
  }
  const kw = String(keyword || '').trim().toUpperCase()
  if (kw) {
    list = list.filter((s) => String(s.symbol || '').includes(kw) || String(s.name || '').includes(kw))
  }
  return list
}

export function sortWatchStocks(stocks, field, order) {
  const list = [...(stocks || [])]
  list.sort((a, b) => {
    let vA = a[field]
    let vB = b[field]
    if (typeof vA === 'string') vA = parseFloat(vA) || 0
    if (typeof vB === 'string') vB = parseFloat(vB) || 0
    return order === 'desc' ? vB - vA : vA - vB
  })
  return list
}

export function stockIdentity(s) {
  return `${String(s?.symbol || '').toUpperCase()}.${String(s?.market || 'US').toUpperCase()}`
}

export function matchStockQuery(s, q) {
  if (!q) return true
  const kw = q.toLowerCase()
  return String(s.symbol || '').toLowerCase().includes(kw)
    || String(s.name || '').toLowerCase().includes(kw)
}

export function calc52WeekPosition(stock) {
  if (!stock) return 50
  const range = stock.high52 - stock.low52
  if (range <= 0) return 50
  const pos = ((stock.price - stock.low52) / range) * 100
  return Math.min(100, Math.max(0, Math.round(pos)))
}

export function renderSparklinePath(arr) {
  if (!arr || arr.length < 2) return ''
  const min = Math.min(...arr)
  const max = Math.max(...arr)
  const range = max - min || 1
  const width = 60
  const height = 20
  const step = width / (arr.length - 1)

  return arr.reduce((acc, val, idx) => {
    const x = idx * step
    const y = height - ((val - min) / range) * (height - 4) - 2
    return `${acc} ${idx === 0 ? 'M' : 'L'} ${x.toFixed(1)} ${y.toFixed(1)}`
  }, '')
}

export function formatVolume(vol) {
  if (vol >= 100000000) return `${(vol / 100000000).toFixed(2)} 亿`
  if (vol >= 10000) return `${(vol / 10000).toFixed(2)} 万`
  return String(vol)
}

export function formatTurnover(turnover) {
  if (turnover >= 100000000) return `${(turnover / 100000000).toFixed(2)} 亿`
  if (turnover >= 10000) return `${(turnover / 10000).toFixed(2)} 万`
  return String(turnover)
}

export function pickNum(...vals) {
  for (const v of vals) {
    if (v == null || v === '') continue
    const n = Number(v)
    if (Number.isFinite(n)) return n
  }
  return 0
}

export function fmtNum(v, d = 2) {
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(d) : '--'
}

export function fmtPx(v, d = 2) {
  const n = Number(v)
  if (!Number.isFinite(n) || n === 0) return '--'
  return n.toFixed(d)
}

export function fmtSigned(v, d = 2) {
  const n = Number(v)
  if (!Number.isFinite(n)) return '--'
  return `${n >= 0 ? '+' : ''}${n.toFixed(d)}`
}

export function dash(v) {
  if (v === 0) return '0'
  if (v == null || v === '' || v === '--') return '--'
  return v
}

/** 展示北京时间；带 Z/偏移才换算，朴素字符串当墙上时钟。 */
export function toBeijingDisplay(raw, pattern = '{y}-{m}-{d} {h}:{i}:{s}') {
  if (raw == null || raw === '') return ''
  const s = String(raw).trim()
  if (!s) return ''
  if (/^\d{4}[-/]\d{1,2}[-/]\d{1,2}$/.test(s)) return s.replace(/\//g, '-')
  return formatBeijingTime(s, pattern) || s.replace('T', ' ').replace(/[zZ]$/, '')
}

export function axisTimeLabel(raw, fallback) {
  const shown = toBeijingDisplay(raw, '{h}:{i}')
  if (shown) {
    const m = String(shown).match(/(\d{1,2}:\d{2})/)
    if (m) return m[1].padStart(5, '0')
    return shown
  }
  return fallback != null ? String(fallback) : ''
}

export function axisDateLabel(raw) {
  return toBeijingDisplay(raw) || String(raw || '')
}

export function currencyOf(market) {
  const m = String(market || 'US').toUpperCase()
  if (m === 'HK') return 'HKD'
  if (m === 'CN' || m === 'SH' || m === 'SZ') return 'CNY'
  return 'USD'
}

/**
 * 解析每手交易股数；若缺失或非法则按市场规则兜底：CN=100、HK=100、US=1。
 * @param {*} rawLotSize 如 400 / "400股" / "--"
 * @param {string} [market='US']
 * @returns {number}
 */
export function parseLotSize(rawLotSize, market = 'US') {
  if (rawLotSize != null && rawLotSize !== '' && rawLotSize !== '--') {
    const match = String(rawLotSize).match(/\d+/)
    if (match) {
      const n = Number(match[0])
      if (Number.isInteger(n) && n > 0) return n
    }
  }
  const m = String(market || 'US').toUpperCase()
  if (m === 'CN' || m === 'SH' || m === 'SZ') return 100
  if (m === 'HK') return 100
  return 1
}

/**
 * 按盘口卖一与买一实时计算买卖价差（asks 按价格降序，卖一在末项；bids 按价格降序，买一在首项）。
 * @param {Array} asks
 * @param {Array} bids
 * @returns {number|null}
 */
export function calcOrderbookSpread(asks, bids) {
  const askList = Array.isArray(asks) ? asks : []
  const bidList = Array.isArray(bids) ? bids : []
  const askPrices = askList.map((a) => Number(a?.price)).filter((n) => Number.isFinite(n) && n > 0)
  const bidPrices = bidList.map((b) => Number(b?.price)).filter((n) => Number.isFinite(n) && n > 0)
  if (!askPrices.length || !bidPrices.length) return null
  const bestAsk = Math.min(...askPrices)
  const bestBid = Math.max(...bidPrices)
  const spread = bestAsk - bestBid
  return Number.isFinite(spread) ? Number(spread.toFixed(4)) : null
}

export function splitBrokerSymbol(raw) {
  const text = String(raw || '').trim()
  const m = text.match(/^(.*)\.(US|HK|SH|SZ|CN)$/i)
  if (!m) return { symbol: text, market: 'US' }
  const suffix = m[2].toUpperCase()
  const market = suffix === 'SH' || suffix === 'SZ' ? 'CN' : suffix
  return { symbol: m[1], market }
}

export function blankStock(r = {}) {
  const market = String(r.market || 'US').toUpperCase()
  return {
    symbol: r.symbol || '',
    name: r.name || r.symbol || '',
    market,
    currency: r.currency || currencyOf(market),
    watchId: r.id ?? r.watchId ?? null,
    inWatchlist: r.inWatchlist === true,
    category: r.category || '',
    groups: Array.isArray(r.groups)
      ? r.groups.map((g) => String(g).trim()).filter(Boolean)
      : (r.group && r.group !== '全部' ? [r.group] : []),
    group: (r.groups && r.groups[0]) || r.note || r.group || '全部',
    price: 0,
    prevClose: 0,
    open: 0,
    high: 0,
    low: 0,
    change: 0,
    changeRate: 0,
    volume: 0,
    turnover: 0,
    turnoverRate: '--',
    amplitude: '--',
    volumeRatio: '--',
    pe: '--',
    peTTM: '--',
    peStatic: '--',
    peDynamic: '--',
    pb: '--',
    marketCap: '--',
    floatMarketCap: '--',
    totalShares: '--',
    floatShares: '--',
    weibi: '--',
    dividendTTM: '--',
    dividendYield: '--',
    dividendYieldTTM: '--',
    lotSize: r.lotSize != null && r.lotSize !== '' ? (typeof r.lotSize === 'number' ? `${r.lotSize}股` : r.lotSize) : '--',
    lotSizeRaw: Number.isFinite(Number(r.lotSize)) && Number(r.lotSize) > 0 ? Number(r.lotSize) : null,
    avgPrice: 0,
    beta: '--',
    historyHigh: 0,
    historyLow: 0,
    high52: 0,
    low52: 0,
    aiScore: null,
    aiVerdict: '',
    aiSummary: '',
    factors: [],
    news: [],
    capitalFlow: { superIn: 0, superOut: 0, largeIn: 0, largeOut: 0, midIn: 0, midOut: 0, smallIn: 0, smallOut: 0, netInflow: 0, _live: false },
    sparkline: [],
    trades: [],
    bids: [],
    asks: [],
    liveBars: [],
    liveBarsKind: '',
    quoteTime: toBeijingDisplay(r.tradeDate) || r.tradeDate || '',
    analysis: r.analysis || null
  }
}

export function applyQuoteMath(s, src = {}) {
  const last = pickNum(src.last, src.price, src.close, s.price)
  let changeRate = pickNum(src.changeRate, src.changePct)
  let prevClose = pickNum(src.prevClose)
  let change = pickNum(src.change)
  if (!prevClose && last && changeRate) prevClose = last / (1 + changeRate / 100)
  if (!change && last && prevClose) change = last - prevClose
  if (!changeRate && last && prevClose) changeRate = ((last / prevClose) - 1) * 100
  s.price = last
  s.prevClose = prevClose || last
  s.change = change
  s.changeRate = changeRate
  s.open = pickNum(src.open, s.open, last)
  s.high = pickNum(src.high, s.high, last)
  s.low = pickNum(src.low, s.low, last)
  s.volume = pickNum(src.volume, s.volume)
  s.turnover = pickNum(src.turnover, s.turnover)
  if (src.tradeDate || src.date) s.quoteTime = toBeijingDisplay(src.tradeDate || src.date)
  return s
}

export function mapWatchRow(r) {
  const s = blankStock(r)
  applyQuoteMath(s, r)
  const a = r.analysis || {}
  if (a.confidence != null) s.aiScore = pickNum(a.confidence)
  s.aiVerdict = a.recommendation || a.stance || ''
  s.aiSummary = a.summary || a.operationAdvice || r.summary || ''
  return s
}

export function fillIfEmpty(obj, key, val) {
  if (val == null || val === '' || val === '--') return
  const cur = obj[key]
  const empty = cur == null || cur === '' || cur === '--' || cur === 0
  if (empty) obj[key] = val
}

export function fmtCap(v) {
  const n = Number(v)
  if (!Number.isFinite(n) || n <= 0) return null
  if (n >= 1e12) return `${(n / 1e12).toFixed(2)}万亿`
  if (n >= 1e8) return `${(n / 1e8).toFixed(2)}亿`
  if (n >= 1e4) return `${(n / 1e4).toFixed(2)}万`
  return String(Math.round(n))
}

export function fmtRate(v) {
  const n = Number(v)
  if (!Number.isFinite(n)) return null
  // 长桥换手/振幅/股息率多为百分数；仅极小值按小数换算
  const p = Math.abs(n) < 0.05 ? n * 100 : n
  return `${p.toFixed(2)}%`
}

export function toWan(v) {
  const n = Number(v)
  if (!Number.isFinite(n)) return 0
  return Math.round(n / 10000)
}

export function fmtPe(v) {
  const n = Number(v)
  if (!Number.isFinite(n) || n === 0) return null
  return n.toFixed(2)
}

export function guessNewsSentiment(title) {
  const t = String(title || '')
  if (/利好|大涨|超预期|买入|upgrade|beat/i.test(t)) return 'bull'
  if (/利空|大跌|下调|卖出|downgrade|miss/i.test(t)) return 'bear'
  return 'neutral'
}

export function applyBrokerSnapshot(s, snap) {
  if (!s || !snap || snap.available === false) return
  fillIfEmpty(s, 'name', snap.name)
  fillIfEmpty(s, 'currency', snap.currency)
  // 现价/今开/高低/量额：长桥实时优先于日K昨收，避免盘后仍停在历史收盘
  if (snap.last) {
    applyQuoteMath(s, snap)
  } else {
    fillIfEmpty(s, 'open', snap.open)
    fillIfEmpty(s, 'high', snap.high)
    fillIfEmpty(s, 'low', snap.low)
    fillIfEmpty(s, 'volume', snap.volume)
    fillIfEmpty(s, 'turnover', snap.turnover)
    fillIfEmpty(s, 'prevClose', snap.prevClose)
    fillIfEmpty(s, 'change', snap.change)
    fillIfEmpty(s, 'changeRate', snap.changeRate)
    fillIfEmpty(s, 'price', snap.last)
  }
  const peTtm = fmtPe(snap.peTtm)
  const peStatic = fmtPe(snap.peStatic)
  fillIfEmpty(s, 'pe', peTtm)
  fillIfEmpty(s, 'peTTM', peTtm)
  fillIfEmpty(s, 'peStatic', peStatic || peTtm)
  fillIfEmpty(s, 'pb', snap.pb != null && Number.isFinite(Number(snap.pb)) ? Number(snap.pb).toFixed(3) : null)
  fillIfEmpty(s, 'marketCap', fmtCap(snap.marketCap))
  fillIfEmpty(s, 'floatMarketCap', fmtCap(snap.floatMarketCap || (snap.static?.circulatingShares && snap.last ? snap.last * snap.static.circulatingShares : null)))
  fillIfEmpty(s, 'turnoverRate', fmtRate(snap.turnoverRate))
  fillIfEmpty(s, 'volumeRatio', snap.volumeRatio != null ? Number(snap.volumeRatio).toFixed(2) : null)
  fillIfEmpty(s, 'amplitude', fmtRate(snap.amplitude))
  fillIfEmpty(s, 'avgPrice', snap.avgPrice)
  fillIfEmpty(s, 'dividendYield', fmtRate(snap.dividendYield))
  fillIfEmpty(s, 'dividendYieldTTM', fmtRate(snap.dividendYield))
  fillIfEmpty(s, 'dividendTTM', snap.dividendTtm != null && Number.isFinite(Number(snap.dividendTtm)) ? Number(snap.dividendTtm).toFixed(3) : null)
  fillIfEmpty(s, 'lotSize', snap.lotSize != null ? `${snap.lotSize}股` : null)
  if (snap.lotSize != null && Number.isFinite(Number(snap.lotSize)) && Number(snap.lotSize) > 0) {
    s.lotSizeRaw = Number(snap.lotSize)
  }
  fillIfEmpty(s, 'totalShares', fmtCap(snap.static?.totalShares))
  fillIfEmpty(s, 'floatShares', fmtCap(snap.static?.circulatingShares))
  fillIfEmpty(s, 'high52', snap.high52)
  fillIfEmpty(s, 'low52', snap.low52)
  fillIfEmpty(s, 'historyHigh', snap.historyHigh)
  fillIfEmpty(s, 'historyLow', snap.historyLow)
  fillIfEmpty(s, 'peDynamic', fmtPe(snap.peDynamic))
  fillIfEmpty(s, 'beta', snap.beta != null && Number.isFinite(Number(snap.beta)) ? Number(snap.beta).toFixed(3) : null)
  fillIfEmpty(s, 'category', snap.category)
  if (snap.timestamp) fillIfEmpty(s, 'quoteTime', toBeijingDisplay(snap.timestamp))
  const cap = snap.capital || {}
  if (cap.in || cap.out || cap.net != null) {
    const inn = cap.in || {}
    const out = cap.out || {}
    s.capitalFlow = {
      superIn: 0,
      superOut: 0,
      largeIn: toWan(inn.large),
      largeOut: toWan(out.large),
      midIn: toWan(inn.medium),
      midOut: toWan(out.medium),
      smallIn: toWan(inn.small),
      smallOut: toWan(out.small),
      netInflow: toWan(cap.net),
      _live: true
    }
  }
  if (Array.isArray(snap.news) && snap.news.length && !(s.news && s.news.length)) {
    s.news = snap.news.map((n) => ({
      id: n.id || n.title,
      title: n.title,
      source: n.source || '长桥',
      time: toBeijingDisplay(n.time, '{m}-{d} {h}:{i}') || toBeijingDisplay(n.time),
      sentiment: guessNewsSentiment(n.title)
    }))
  }
}

export function barNum(b, keys) {
  for (const k of keys) {
    const n = Number(b?.[k])
    if (Number.isFinite(n)) return n
  }
  return 0
}

export function liveKlinesFromBars(bars) {
  if (!Array.isArray(bars) || !bars.length) return null
  const out = []
  for (const b of bars) {
    const open = barNum(b, ['open', 'o'])
    const close = barNum(b, ['close', 'c', 'price', 'last'])
    const high = barNum(b, ['high', 'h'])
    const low = barNum(b, ['low', 'l'])
    const volume = barNum(b, ['volume', 'vol', 'v'])
    if (!open && !close) continue
    out.push({
      date: String(b.date || b.time || b.tradeDate || ''),
      open,
      close,
      high: high || Math.max(open, close),
      low: low || Math.min(open, close),
      volume
    })
  }
  return out.length ? out : null
}

export function liveIntradayFromBars(bars, kind) {
  const klines = liveKlinesFromBars(bars)
  if (!klines || !klines.length) return null
  const clocked = klines.filter((k) => /\d{1,2}:\d{2}/.test(String(k.date)))
  // 分钟 OHLC 用收盘价画分时，不要求 8 根带时分的 bar；日 K 回退仍走蜡烛图
  const rows = kind === 'minute' ? klines : clocked
  if (!rows.length) return null
  let sum = 0
  return rows.map((k, i) => {
    const price = k.close || k.open
    sum += price
    return {
      time: axisTimeLabel(k.date, i),
      price: Number(price.toFixed(3)),
      avgPrice: Number((sum / (i + 1)).toFixed(3)),
      volume: k.volume
    }
  })
}

export function applyBarsToQuote(s, bars) {
  const klines = liveKlinesFromBars(bars)
  if (!klines || !klines.length) return
  const last = klines[klines.length - 1]
  const prev = klines.length > 1 ? klines[klines.length - 2] : null
  const isMinute = s.liveBarsKind === 'minute'
  if (isMinute) {
    const highs = klines.map((k) => k.high).filter((n) => n > 0)
    const lows = klines.map((k) => k.low).filter((n) => n > 0)
    applyQuoteMath(s, {
      last: last.close,
      open: klines[0].open,
      high: highs.length ? Math.max(...highs) : last.high,
      low: lows.length ? Math.min(...lows) : last.low,
      volume: klines.reduce((sum, k) => sum + (Number(k.volume) || 0), 0),
      prevClose: s.prevClose,
      tradeDate: last.date
    })
  } else {
    fillIfEmpty(s, 'open', last.open)
    fillIfEmpty(s, 'high', last.high)
    fillIfEmpty(s, 'low', last.low)
    fillIfEmpty(s, 'volume', last.volume)
    if (!s.price) {
      applyQuoteMath(s, {
        last: last.close,
        open: last.open,
        high: last.high,
        low: last.low,
        volume: last.volume,
        prevClose: prev ? prev.close : s.prevClose,
        tradeDate: last.date
      })
    }
  }
  s.sparkline = klines.slice(-24).map((k) => k.close)
}

export function klineRangeFor(period) {
  if (period === 'intraday' || period === '1min') return '-1d'
  if (period === 'm5' || period === '5min') return '-5d'
  if (period === '5d') return '-10d'
  if (period === 'weekly') return '-2y'
  if (period === 'monthly') return '-5y'
  return '-80d'
}

export function isMinutePeriod(period) {
  return ['intraday', '1min', '5min', 'm5', '15min'].includes(period)
}

export function normalizeBook(rows, side) {
  const list = (Array.isArray(rows) ? rows : [])
    .map((r, i) => ({
      price: pickNum(r.price),
      volume: pickNum(r.volume, r.size, r.qty),
      position: pickNum(r.position) || i + 1
    }))
    .filter((x) => x.price > 0)
  list.sort((a, b) => b.price - a.price)
  const maxVol = Math.max(1, ...list.map((x) => x.volume))
  if (side === 'ask') {
    return list.map((x, i) => ({
      level: `卖${list.length - i}`,
      price: x.price,
      volume: x.volume,
      percent: (x.volume / maxVol) * 100
    }))
  }
  return list.map((x, i) => ({
    level: `买${i + 1}`,
    price: x.price,
    volume: x.volume,
    percent: (x.volume / maxVol) * 100
  }))
}

export function normalizeTrades(rows) {
  return (Array.isArray(rows) ? rows : []).map((t) => ({
    time: toBeijingDisplay(t.time || t.tradeTime, '{h}:{i}:{s}') || toBeijingDisplay(t.time || t.tradeTime),
    price: pickNum(t.price),
    volume: pickNum(t.volume, t.size, t.qty),
    side: String(t.side || '').toLowerCase().includes('sell') ? 'sell' : 'buy'
  }))
}

export function quoteMatches(q, sym, mkt) {
  return String(q.symbol || '').toUpperCase() === String(sym || '').toUpperCase()
    && String(q.market || 'US').toUpperCase() === String(mkt || 'US').toUpperCase()
}

export function lastBarIsRecent(dateStr, nowMs = Date.now()) {
  const day = String(dateStr || '').slice(0, 10)
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day)) return true
  const t = Date.parse(`${day}T00:00:00`)
  if (!Number.isFinite(t)) return false
  return nowMs - t < 48 * 3600 * 1000
}

export function extractAccountBalance(accData = {}) {
  const configured = accData.configured === true
  const bals = Array.isArray(accData.balances) ? accData.balances : []
  const usd = bals.find((b) => String(b.currency || '').toUpperCase() === 'USD')
  const pick = usd || bals[0] || accData
  const cash = pickNum(
    pick.availableCash,
    pick.buyPower,
    pick.maxFinanceAmount,
    pick.netAssets,
    pick.totalCash,
    accData.availableCash,
    accData.cash
  )
  const currency = pick.currency || accData.currency || 'USD'
  return { configured, cash, currency }
}

export function mapBrokerPositions(positions, stockUniverse) {
  if (!Array.isArray(positions) || !positions.length) return null
  const universe = stockUniverse || []
  return positions.map((p) => {
    const parsed = splitBrokerSymbol(p.symbol)
    const q = universe.find((s) => s.symbol === parsed.symbol)
    const last = pickNum(q?.price, p.last, p.currentPrice, p.costPrice)
    const cost = pickNum(p.costPrice)
    const qty = pickNum(p.quantity, p.qty)
    const pnl = cost && last ? (last - cost) * qty : pickNum(p.unrealizedPnl, p.pnl)
    const pnlRate = cost ? ((last / cost) - 1) * 100 : pickNum(p.unrealizedPnlPct)
    return {
      symbol: p.symbol,
      code: parsed.symbol,
      market: parsed.market,
      quantity: qty,
      costPrice: cost,
      currentPrice: last,
      pnl,
      pnlRate: Number.isFinite(pnlRate) ? pnlRate.toFixed(2) : ''
    }
  })
}

export function mapBrokerOrders(orders) {
  if (!Array.isArray(orders)) return null
  return orders.map((o) => ({
    id: o.orderId || o.id,
    symbol: o.symbol,
    side: String(o.side || '').toUpperCase().includes('SELL') ? 'SELL' : 'BUY',
    quantity: pickNum(o.quantity, o.qty),
    price: pickNum(o.price),
    orderType: o.orderType || o.order_type || '',
    status: o.statusLabel || o.status || '--',
    open: o.open === true,
    time: o.submittedAt || o.createTime || ''
  }))
}

export function mergeMarketIndices(prevIndices, data) {
  const items = (data && data.items) || []
  if (!items.length) return null
  const mapped = items.map((q) => ({
    symbol: q.symbol,
    name: q.name || q.symbol,
    price: pickNum(q.last, q.price, q.close),
    change: pickNum(q.change),
    changeRate: pickNum(q.changePct, q.changeRate),
    market: String(q.market || 'US').toUpperCase()
  }))
  const liveUs = mapped.filter((x) => x.market === 'US')
  const liveAsia = mapped.filter((x) => x.market !== 'US')
  const fallbackUs = (prevIndices || []).filter((x) => String(x.market || 'US').toUpperCase() === 'US')
  return [
    ...(liveUs.length ? liveUs : fallbackUs),
    ...liveAsia
  ]
}
