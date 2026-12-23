/**
 * 全站统一的标的复合键、事件簇展开、比率格式化与买卖评级配色工具。
 * 纯函数实现，供 PC / H5 共享并直接通过 Node 单测验证。
 */

/**
 * 规范化市场代码为 CN / HK / US（未知保持大写原串）。
 * @param {*} market
 * @returns {string}
 */
export function normalizeMarket(market) {
  const m = String(market ?? '').trim().toUpperCase()
  if (!m) return ''
  if (m === 'A' || m === 'SH' || m === 'SZ' || m === 'SS' || m === 'CSI') return 'CN'
  if (m === 'HKEX') return 'HK'
  return m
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
    const m = normalizeMarket(marketOrRow.market)
    const s = String(marketOrRow.symbol ?? '').trim().toUpperCase()
    return `${m}:${s}`
  }
  const m = normalizeMarket(marketOrRow)
  const s = String(symbol ?? '').trim().toUpperCase()
  return `${m}:${s}`
}

/**
 * 将 48h 语义事件簇按 `entityImpacts` 展开为逐标的影响行。
 * 若单条记录已扁平包含 `symbol` 且不含 `entityImpacts`，则原样保留。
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
        const sym = String(imp.symbol ?? '').trim()
        if (!sym) continue
        out.push({
          ...cluster,
          symbol: sym,
          market: normalizeMarket(imp.market || cluster.market) || 'US',
          impactSentiment: imp.sentiment ?? cluster.sentiment,
          impactRole: imp.role || '',
          impactSalience: imp.salience ?? null,
          highRisk: isHighRisk,
          confidence: imp.confidence ?? cluster.confidence ?? cluster.absaConfidence ?? null
        })
      }
      continue
    }

    const fallbackSymbol = String(cluster.symbol ?? cluster.primarySymbol ?? '').trim()
    const isHighRisk = Boolean(cluster.hasHighRisk ?? cluster.has_high_risk ?? cluster.highRisk)
    if (onlyHighRisk && !isHighRisk) continue
    if (fallbackSymbol) {
      out.push({
        ...cluster,
        symbol: fallbackSymbol,
        market: normalizeMarket(cluster.market) || 'US',
        highRisk: isHighRisk,
        confidence: cluster.confidence ?? cluster.absaConfidence ?? null
      })
    } else {
      const anchors = Array.isArray(cluster.entityAnchors) ? cluster.entityAnchors : []
      const firstAnchor = anchors[0]
      const anchorSymbol = typeof firstAnchor === 'string'
        ? firstAnchor
        : (firstAnchor?.symbol || firstAnchor?.label || firstAnchor?.name || '')
      const anchorMarket = typeof firstAnchor === 'object' && firstAnchor
        ? normalizeMarket(firstAnchor.market || cluster.market)
        : normalizeMarket(cluster.market)
      out.push({
        ...cluster,
        symbol: anchorSymbol || '--',
        market: anchorMarket || '--',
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
