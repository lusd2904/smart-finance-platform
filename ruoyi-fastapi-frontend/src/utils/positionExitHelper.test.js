import test from 'node:test'
import assert from 'node:assert/strict'
import { mergePositionExitStates, normalizePositionKey, updatePositionExitDistance } from './positionExitHelper.js'

test('normalizes Longbridge suffixes and Hong Kong zero padding', () => {
  assert.equal(normalizePositionKey('US', 'AAPL.US'), normalizePositionKey('US', 'AAPL'))
  assert.equal(normalizePositionKey('HK', '00700.HK'), normalizePositionKey('HK', '700'))
  assert.equal(normalizePositionKey('CN', '600519.SH'), normalizePositionKey('SH', '600519'))
})

test('merges exit state and derives stop distance and holding thresholds', () => {
  const [position] = mergePositionExitStates(
    [{ market: 'HK', symbol: '700.HK', last: 100 }],
    [{ market: 'HK', symbol: '00700', entryDate: '2026-11-25', entryPrice: 80, highWaterMark: 110, tpStage: 1, lastAtr: 2, trailingStopPrice: 97 }],
    '2026-12-14'
  )
  assert.equal(position.distanceToStopPct, 3)
  assert.equal(position.tpStageLabel, '一档已止盈(12%)')
  assert.equal(position.holdingDays, 19)
  assert.equal(position.timeStopStatus, 'soon')
  assert.equal(position.highWaterMark, 110)
})

test('uses null for invalid prices and recalculates distance after live quotes', () => {
  const [position] = mergePositionExitStates(
    [{ market: 'US', symbol: 'AAPL.US', last: 0 }],
    [{ market: 'US', symbol: 'AAPL', entryDate: '2026-12-01', tpStage: 2, trailingStopPrice: 90 }],
    '2026-12-14'
  )
  assert.equal(position.distanceToStopPct, null)
  assert.equal(updatePositionExitDistance(position, 100).distanceToStopPct, 10)
  assert.equal(updatePositionExitDistance(position, 100).last, 100)
})
