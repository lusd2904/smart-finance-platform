import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  symbolKey,
  normalizeMarket,
  expandEventClusterImpacts,
  fmtRatioAsPct,
  fmtPctPoints,
  RESEARCH_RATING_COLOR,
  getResearchRatingTagType,
  getPickRecommendationTagType
} from './symbolKey.js'
import { sanitizeHttpUrl, sanitizeSafeLinkUrl } from './validate.js'
import { calcIndicators } from './techIndicators.js'

describe('symbolKey & event cluster impact expansion', () => {
  it('normalizes market and builds canonical MARKET:SYMBOL keys', () => {
    assert.equal(normalizeMarket('sh'), 'CN')
    assert.equal(normalizeMarket('hkex'), 'HK')
    assert.equal(symbolKey('us', 'aapl'), 'US:AAPL')
    assert.equal(symbolKey({ market: 'sz', symbol: '000001' }), 'CN:000001')
  })

  it('expands entityImpacts from clusters and supports onlyHighRisk filtering', () => {
    const clusters = [
      {
        clusterId: 'c1',
        eventType: 'regulatory_probe',
        burstZscore: 4.2,
        verificationState: 'verified',
        hasHighRisk: true,
        entityImpacts: [
          { symbol: 'NVDA', market: 'US', sentiment: -0.8, highRisk: true, role: 'primary' },
          { symbol: 'AMD', market: 'US', sentiment: -0.3, highRisk: false, role: 'peer' }
        ]
      }
    ]
    const all = expandEventClusterImpacts(clusters)
    assert.equal(all.length, 2)
    assert.equal(all[0].symbol, 'NVDA')
    assert.equal(all[0].burstZscore, 4.2)
    assert.equal(all[1].symbol, 'AMD')

    const highOnly = expandEventClusterImpacts(clusters, { onlyHighRisk: true })
    assert.equal(highOnly.length, 1)
    assert.equal(highOnly[0].symbol, 'NVDA')
  })

  it('formats explicit ratio vs percentage points without guessing units', () => {
    assert.equal(fmtRatioAsPct(0.005, 2), '0.50%')
    assert.equal(fmtRatioAsPct(0.684, 1), '68.4%')
    assert.equal(fmtRatioAsPct(-0.0425, 2), '-4.25%')
    assert.equal(fmtRatioAsPct(null), '--')
    assert.equal(fmtPctPoints(0.5, 2), '+0.50%')
    assert.equal(fmtPctPoints(-1.25, 2), '-1.25%')
    assert.equal(fmtPctPoints(null), '--')
  })

  it('aligns PC and H5 rating palette to red-buy / green-sell', () => {
    assert.equal(RESEARCH_RATING_COLOR['建议买入'], '#dc2626')
    assert.equal(RESEARCH_RATING_COLOR['不建议买入'], '#16a34a')
    assert.equal(getResearchRatingTagType('建议买入'), 'danger')
    assert.equal(getResearchRatingTagType('不建议买入'), 'success')
    assert.equal(getPickRecommendationTagType('买入'), 'danger')
    assert.equal(getPickRecommendationTagType('回避'), 'success')
  })
})

describe('URL sanitization & techIndicators', () => {
  it('blocks dangerous protocols and allows valid http/https and same-origin links', () => {
    assert.equal(sanitizeHttpUrl('javascript:alert(1)'), '')
    assert.equal(sanitizeHttpUrl('data:text/html,<script>alert(1)</script>'), '')
    assert.equal(sanitizeHttpUrl('https://example.com/news?a=1'), 'https://example.com/news?a=1')
    assert.equal(sanitizeSafeLinkUrl('/docker-api/profile/a.pdf'), '/docker-api/profile/a.pdf')
    assert.equal(sanitizeSafeLinkUrl('//evil.com/a.pdf'), '')
    assert.equal(sanitizeSafeLinkUrl('javascript:void(0)'), '')
  })

  it('computes EMA, BOLL, MACD, RSI, KDJ and VOLMA from bars', () => {
    const bars = Array.from({ length: 30 }, (_, i) => ({
      date: `2026-08-${String(i + 1).padStart(2, '0')}`,
      open: 100 + i,
      high: 103 + i,
      low: 98 + i,
      close: 101 + i,
      volume: 1000 + i * 50
    }))
    const ind = calcIndicators(bars)
    assert.equal(ind.ma.ma5.length, 30)
    assert.ok(ind.ema.ema12[29] > 100)
    assert.ok(ind.boll.upper[29] > ind.boll.mid[29])
    assert.ok(ind.boll.mid[29] > ind.boll.lower[29])
    assert.equal(ind.macd.macd.length, 30)
    assert.ok(ind.rsi.rsi6[29] > 50)
    assert.ok(ind.kdj.k[29] != null)
  })
})
