const MARKET_SUFFIXES = { US: 'US', HK: 'HK', SH: 'CN', SS: 'CN', SZ: 'CN' }

export function normalizePositionKey(market, symbol) {
  let code = String(symbol ?? '').trim().toUpperCase()
  let normalizedMarket = String(market ?? '').trim().toUpperCase()
  const suffix = code.match(/\.([A-Z]+)$/)?.[1]
  if (MARKET_SUFFIXES[suffix]) {
    normalizedMarket = MARKET_SUFFIXES[suffix]
    code = code.slice(0, -(suffix.length + 1))
  } else if (normalizedMarket === 'SH' || normalizedMarket === 'SS' || normalizedMarket === 'SZ') {
    normalizedMarket = 'CN'
  }
  if (normalizedMarket === 'HK' && /^\d+$/.test(code)) code = String(Number(code))
  return `${normalizedMarket || 'US'}:${code}`
}

function dateValue(value) {
  if (value instanceof Date) return Date.UTC(value.getFullYear(), value.getMonth(), value.getDate())
  const match = String(value ?? '').match(/^(\d{4})-(\d{2})-(\d{2})/)
  if (!match) return NaN
  const [year, month, day] = match.slice(1).map(Number)
  const date = new Date(Date.UTC(year, month - 1, day))
  return date.getUTCFullYear() === year && date.getUTCMonth() === month - 1 && date.getUTCDate() === day ? date.getTime() : NaN
}

function distanceToStopPct(last, stop) {
  const current = Number(last)
  const trailing = Number(stop)
  if (!Number.isFinite(current) || current <= 0 || !Number.isFinite(trailing) || trailing <= 0) return null
  return (current - trailing) / current * 100
}

export function mergePositionExitStates(positions = [], exitStates = [], nowDate = new Date()) {
  const states = new Map((Array.isArray(exitStates) ? exitStates : []).map(state => [
    normalizePositionKey(state.market, state.symbol), state
  ]))
  const today = dateValue(nowDate)
  return (Array.isArray(positions) ? positions : []).map(position => {
    const state = states.get(normalizePositionKey(position.market, position.symbol))
    if (!state) return { ...position, exitState: null, distanceToStopPct: null, tpStageLabel: '--', holdingDays: null, timeStopStatus: 'normal' }
    const entryDay = dateValue(state.entryDate)
    const holdingDays = Number.isFinite(today) && Number.isFinite(entryDay) ? Math.max(0, Math.floor((today - entryDay) / 86400000)) : null
    const stage = Number(state.tpStage)
    return {
      ...position,
      ...state,
      market: position.market,
      symbol: position.symbol,
      exitState: state,
      distanceToStopPct: distanceToStopPct(position.last, state.trailingStopPrice),
      tpStageLabel: ({ 0: '未触发', 1: '一档已止盈(12%)', 2: '二档已止盈(22%)' })[stage] || '未知',
      holdingDays,
      timeStopStatus: holdingDays >= 20 ? 'overdue' : holdingDays >= 16 ? 'soon' : 'normal'
    }
  })
}

export function updatePositionExitDistance(position, last) {
  return {
    ...position,
    last,
    distanceToStopPct: position.trailingStopPrice == null ? null : distanceToStopPct(last, position.trailingStopPrice)
  }
}
