import test from 'node:test'
import assert from 'node:assert/strict'
import { normalizePickInsight, normalizeRegimeRuns, normalizeResearchDetail, normalizePickTracking, normalizeDroppedPicks, emptyPicksMarketState, picksErrorPlacement } from './researchHelper.js'

test('normalizes regime runs and single pick portfolio/debate insight', () => {
  assert.deepEqual(normalizeRegimeRuns([{ market: 'US', regime: 'bear', regimeExposureMultiplier: 0.5 }])[0], {
    market: 'US', regime: 'bear', regimeLabel: 'bear', exposureMultiplier: 0.5, avgPairwiseCorr: null
  })
  assert.deepEqual(normalizePickInsight({ portfolio: { targetWeight: '0.12' }, debate: { verdict: '看多', bull: { thesis: '增长' } } }), {
    targetWeight: 0.12, regimeLabel: '', verdict: '看多', confidence: null, bull: '增长', bear: '', risk: ''
  })
})

test('normalizes financials and debate safely for missing data', () => {
  assert.deepEqual(normalizeResearchDetail({}), { financials: [], debate: {
    verdict: '', confidence: null, citationValid: false, numberCheckPassed: false,
    hallucinationWarnings: [], bull: null, bear: null, risk: null
  } })
  const result = normalizeResearchDetail({ financials: [{ revenue: '100', epsSurprisePct: 4 }], debate: { bull: { thesis: 'test' }, citationValid: true } })
  assert.equal(result.financials[0].revenue, 100)
  assert.equal(result.financials[0].epsSurprisePct, 4)
  assert.equal(result.debate.bull.thesis, 'test')
})

test('keeps zero exposure/weight and rejects malformed financial numbers', () => {
  assert.equal(normalizeRegimeRuns([{ regime: 'bear', regimeExposureMultiplier: 0 }])[0].exposureMultiplier, 0)
  assert.equal(normalizePickInsight({ portfolio: { targetWeight: 0 } }).targetWeight, 0)
  assert.equal(normalizeResearchDetail({ financials: [{ revenue: 'bad', netIncome: Infinity }] }).financials[0].netIncome, null)
  assert.equal(normalizePickInsight(null).targetWeight, null)
  assert.deepEqual(normalizeResearchDetail(null).financials, [])
})

test('normalizes backend citedSources and keyPoints for three debate roles', () => {
  const role = { thesis: '现金流改善', citedSources: ['src1'], keyPoints: ['利润增长'] }
  const debate = normalizeResearchDetail({ debate: { bull: role, bear: role, risk: role } }).debate
  assert.deepEqual(debate.bull.citations, ['src1'])
  assert.deepEqual(debate.risk.keyPoints, ['利润增长'])
  assert.equal(normalizePickInsight({ debate: { bull: role } }).bull, '现金流改善；利润增长')
})

test('normalizes streak, resonance, and previous dropped picks', () => {
  assert.deepEqual(normalizePickTracking({ entryStatus: 'new', ml: { mlResonance: true } }), { entryBadge: '新入选', resonance: true, resonanceText: '5D+10D共振' })
  assert.equal(normalizePickTracking({ consecutiveDays: 4 }).entryBadge, '连选4天')
  assert.deepEqual(normalizeDroppedPicks([{ symbol: 'ABC', market: 'US', prevRecommendation: '关注', prevPickScore: 76 }], 'US'), [
    { symbol: 'ABC', name: 'ABC', market: 'US', previous: '关注 · 分 76' }
  ])
  assert.deepEqual(normalizeDroppedPicks([{ symbol: '600900', market: 'CN', prevRecommendation: '关注', prevPickScore: 62.54746236559139 }], 'CN'), [
    { symbol: '600900', name: '600900', market: 'CN', previous: '关注 · 分 62.5' }
  ])
})

test('switching market clears every previous-market field with fresh containers', () => {
  const a = emptyPicksMarketState()
  assert.deepEqual(a, { items: [], droppedItems: [], regimeRuns: [], tradeDate: '', expanded: '', emptyMsg: '', error: '' })
  a.items.push({ symbol: 'OLD' })
  assert.deepEqual(emptyPicksMarketState().items, [])
})

test('picks errors are always visible: inline above a list, empty state otherwise', () => {
  assert.equal(picksErrorPlacement('', 0), 'none')
  assert.equal(picksErrorPlacement('', 5), 'none')
  assert.equal(picksErrorPlacement('加载失败', 0), 'empty')
  assert.equal(picksErrorPlacement('加载失败', 3), 'inline')
})
