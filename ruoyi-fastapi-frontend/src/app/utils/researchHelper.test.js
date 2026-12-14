import test from 'node:test'
import assert from 'node:assert/strict'
import { normalizePickInsight, normalizeRegimeRuns, normalizeResearchDetail } from './researchHelper.js'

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
