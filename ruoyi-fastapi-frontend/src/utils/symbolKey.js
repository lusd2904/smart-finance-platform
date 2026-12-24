/**
 * 全站统一的标的复合键、事件簇展开、比率格式化与买卖评级配色工具。
 * 纯函数实现，供 PC / H5 共享并直接通过 Node 单测验证。
 */

const KNOWN_MARKETS = new Set(['CN', 'HK', 'US'])
const TICKER_SYMBOL_RE = /^[A-Z0-9][A-Z0-9.\-_]{0,14}$/

/**
 * 规范化市场代码为 CN / HK / US（未知保持大写原串，非法占位符 `--` 返回空串）。
 * @param {*} market
 * @returns {string}
 */
export function normalizeMarket(market) {
  const m = String(market ?? '').trim().toUpperCase()
  if (!m || m === '--' || m === 'UNKNOWN' || m === 'MACRO') return ''
  if (m === 'A' || m === 'SH' || m === 'SZ' || m === 'SS' || m === 'CSI') return 'CN'
  if (m === 'HKEX') return 'HK'
  return m
}

/**
 * 拆分形如 `CN:001267` / `HK:00700` / `US:AAPL` 的复合标的串，
 * 返回 `{ market, symbol }`。若无有效标的则返回 `{ market: '', symbol: '' }`。
 *
 * @param {*} rawSymbol
 * @param {*} [fallbackMarket='']
 * @returns {{ market: string, symbol: string }}
 */
export function parseMarketSymbol(rawSymbol, fallbackMarket = '') {
  const raw = String(rawSymbol ?? '').trim()
  if (!raw || raw === '--') return { market: '', symbol: '' }
  let market = normalizeMarket(fallbackMarket)
  let sym = raw
  const colonIdx = raw.indexOf(':')
  if (colonIdx > 0) {
    const prefix = normalizeMarket(raw.slice(0, colonIdx))
    const rest = raw.slice(colonIdx + 1).trim()
    if (KNOWN_MARKETS.has(prefix) && rest) {
      market = prefix
      sym = rest
    } else if (!prefix) {
      // 例如 MACRO:FED 等非股票前缀，直接视为非个股标的
      return { market: '', symbol: '' }
    }
  }
  const cleanSym = sym.trim().toUpperCase()
  if (!cleanSym || cleanSym === '--') return { market: '', symbol: '' }
  return { market, symbol: cleanSym }
}

/**
 * 生成全站统一的标的复合键 `MARKET:SYMBOL`。
 * 支持 `symbolKey(market, symbol)` 或 `symbolKey({ market, symbol })`。
 * @param {string|Object} marketOrRow
 * @param {string} [symbol]
 * @returns {string}
 */
export function symbolKey(marketOrRow, symbol) {
  if (marketOrRow && typeof marketOrRow === 'object') {
    const parsed = parseMarketSymbol(marketOrRow.symbol, marketOrRow.market)
    return `${parsed.market}:${parsed.symbol}`
  }
  const parsed = parseMarketSymbol(symbol, marketOrRow)
  return `${parsed.market}:${parsed.symbol}`
}

function parseAnchorStock(anchor, fallbackMarket) {
  if (typeof anchor === 'string') {
    const raw = anchor.trim()
    if (!raw || raw === '--') return null
    const hasMarketPrefix = raw.includes(':')
    const parsed = parseMarketSymbol(raw, fallbackMarket)
    if (!parsed.symbol || !TICKER_SYMBOL_RE.test(parsed.symbol)) return null
    if (!hasMarketPrefix && !KNOWN_MARKETS.has(parsed.market)) return null
    return parsed.market ? parsed : null
  }
  if (anchor && typeof anchor === 'object') {
    const rawSym = anchor.symbol ?? anchor.ticker ?? ''
    if (!rawSym) return null
    const parsed = parseMarketSymbol(rawSym, anchor.market || fallbackMarket)
    if (!parsed.symbol || !TICKER_SYMBOL_RE.test(parsed.symbol)) return null
    return {
      market: parsed.market || normalizeMarket(fallbackMarket) || 'US',
      symbol: parsed.symbol
    }
  }
  return null
}

/**
 * 将 48h 语义事件簇按 `entityImpacts` 展开为逐标的影响行。
 * 若单条记录不含 `entityImpacts`，回退至 `symbol`/`primarySymbol` 或带有效 `MARKET:SYMBOL` 的 `entityAnchors`。
 * 自动拆分 `MARKET:SYMBOL` 并过滤无有效标的的纯宏观事件。
 *
 * @param {Array} clusters
 * @param {{ onlyHighRisk?: boolean }} [options]
 * @returns {Array}
 */
export function expandEventClusterImpacts(clusters, options = {}) {
  const list = Array.isArray(clusters) ? clusters : []
  const onlyHighRisk = Boolean(options.onlyHighRisk)
  const out = []

  for (const cluster of list) {
    if (!cluster || typeof cluster !== 'object') continue
    const impacts = Array.isArray(cluster.entityImpacts)
      ? cluster.entityImpacts
      : Array.isArray(cluster.entity_impacts)
        ? cluster.entity_impacts
        : []

    if (impacts.length > 0) {
      for (const imp of impacts) {
        if (!imp || typeof imp !== 'object') continue
        const isHighRisk = Boolean(imp.highRisk ?? imp.high_risk ?? cluster.hasHighRisk ?? cluster.has_high_risk)
        if (onlyHighRisk && !isHighRisk) continue
        const parsed = parseMarketSymbol(imp.symbol, imp.market || cluster.market)
        if (!parsed.symbol) continue
        out.push({
          ...cluster,
          symbol: parsed.symbol,
          market: parsed.market || 'US',
          impactSentiment: imp.sentiment ?? cluster.sentiment,
          impactRole: imp.role || '',
          impactSalience: imp.salience ?? null,
          highRisk: isHighRisk,
          confidence: imp.confidence ?? cluster.confidence ?? cluster.absaConfidence ?? null
        })
      }
      continue
    }

    const isHighRisk = Boolean(cluster.hasHighRisk ?? cluster.has_high_risk ?? cluster.highRisk)
    if (onlyHighRisk && !isHighRisk) continue

    const fallbackRaw = cluster.symbol ?? cluster.primarySymbol ?? ''
    const fallbackParsed = parseMarketSymbol(fallbackRaw, cluster.market)
    if (fallbackParsed.symbol) {
      out.push({
        ...cluster,
        symbol: fallbackParsed.symbol,
        market: fallbackParsed.market || 'US',
        highRisk: isHighRisk,
        confidence: cluster.confidence ?? cluster.absaConfidence ?? null
      })
      continue
    }

    const anchors = Array.isArray(cluster.entityAnchors) ? cluster.entityAnchors : []
    const seenAnchors = new Set()
    for (const anchor of anchors) {
      const parsed = parseAnchorStock(anchor, cluster.market)
      if (!parsed || !parsed.symbol || !parsed.market) continue
      const dedupKey = `${parsed.market}:${parsed.symbol}`
      if (seenAnchors.has(dedupKey)) continue
      seenAnchors.add(dedupKey)
      out.push({
        ...cluster,
        symbol: parsed.symbol,
        market: parsed.market,
        highRisk: isHighRisk,
        confidence: cluster.confidence ?? cluster.absaConfidence ?? null
      })
    }
  }
  return out
}

/**
 * 明确将 0~1 小数比率（如校准胜率、单边换手率、年化下行波动率、CVaR95）格式化为百分比，
 * 不做 `Math.abs(n) <= 1` 猜测。
 *
 * @param {*} value 小数比率（例如 0.2 -> "20.0%"，-0.05 -> "-5.0%"）
 * @param {number} [digits=1]
 * @returns {string}
 */
export function fmtRatioAsPct(value, digits = 1) {
  if (value == null || value === '' || typeof value === 'boolean') return '--'
  const n = Number(value)
  if (!Number.isFinite(n)) return '--'
  return `${(n * 100).toFixed(digits)}%`
}

/**
 * 明确将已是百分数点数的数值（如涨跌幅 3.25 表示 3.25%）格式化为百分比。
 *
 * @param {*} value
 * @param {number} [digits=2]
 * @param {boolean} [signed=true]
 * @returns {string}
 */
export function fmtPctPoints(value, digits = 2, signed = true) {
  if (value == null || value === '' || typeof value === 'boolean') return '--'
  const n = Number(value)
  if (!Number.isFinite(n)) return '--'
  const prefix = signed && n > 0 ? '+' : ''
  return `${prefix}${n.toFixed(digits)}%`
}

/**
 * PC 与 H5 全站统一的买卖评级配色标准（遵循中国市场红买/偏多、绿卖/回避语义）。
 */
export const RESEARCH_RATING_COLOR = {
  建议买入: '#dc2626',
  逢低关注: '#2563eb',
  持有观望: '#d97706',
  不建议买入: '#16a34a'
}

export const RESEARCH_RATING_TAG_TYPE = {
  建议买入: 'danger',
  逢低关注: 'primary',
  持有观望: 'warning',
  不建议买入: 'success'
}

export function getResearchRatingTagType(rating) {
  return RESEARCH_RATING_TAG_TYPE[rating] || 'info'
}

export function getPickRecommendationTagType(recommendation) {
  const r = String(recommendation || '').trim()
  if (r === '买入' || r === '关注' || r === '建议买入' || r === 'BUY') return 'danger'
  if (r === '回避' || r === '卖出' || r === '不建议买入' || r === 'SELL') return 'success'
  if (r === '观望' || r === '持有观望' || r === 'HOLD') return 'warning'
  return 'info'
}
