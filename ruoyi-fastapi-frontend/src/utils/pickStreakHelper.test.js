import test from 'node:test'
import assert from 'node:assert/strict'
import { formatEntryBadge, formatMlResonanceBadge, formatDebateGuardBadge, groupDroppedItems } from './pickStreakHelper.js'

test('formats new and continued entry badges', () => {
  assert.deepEqual(formatEntryBadge({ entryStatus: 'new' }), { text: '新入选', type: 'success' })
  assert.deepEqual(formatEntryBadge({ consecutiveDays: 3 }), { text: '连选3天', type: 'warning' })
  assert.equal(formatEntryBadge({ consecutiveDays: 1 }), null)
})

test('formats resonance and debate guard hints', () => {
  assert.deepEqual(formatMlResonanceBadge({ ml: { mlResonance: true, mlEnsemble10d: 0.72 } }), { text: '5D+10D共振', type: 'success', tip: '10D评分：0.72' })
  assert.equal(formatMlResonanceBadge({ ml: { mlResonance: false } }), null)
  assert.equal(formatDebateGuardBadge({ debateGuard: { downgraded: true, riskNote: '风险' } }).tip, '风险')
})

test('filters and formats dropped picks', () => {
  const rows = groupDroppedItems([{ symbol: 'A', name: '甲', market: 'CN', prevRecommendation: '买入', prevPickScore: 82 }, { symbol: 'B', market: 'US' }], 'CN')
  assert.equal(rows.length, 1)
  assert.equal(rows[0].displayPrevious, '买入 · 分数 82')
})
