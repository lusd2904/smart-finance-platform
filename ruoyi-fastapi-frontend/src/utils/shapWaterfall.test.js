import assert from 'node:assert/strict'
import test from 'node:test'
import { buildShapWaterfallData } from './shapWaterfall.js'

test('buildShapWaterfallData returns null for empty or invalid payloads', () => {
  assert.equal(buildShapWaterfallData(null), null)
  assert.equal(buildShapWaterfallData({}), null)
})

test('buildShapWaterfallData builds cumulative waterfall bars preserving base + sum(shap) == predictedValue', () => {
  const payload = {
    model: 'ensemble(0.4Ridge+0.6LGBM)',
    baseValue: -0.1,
    predictedValue: 0.45,
    items: [
      { feature: 'ret_20d', label: '20日趋势', value: 1.5, shap: 0.4 },
      { feature: 'sent_score', label: '个股舆情分', value: 0.8, shap: 0.25 },
      { feature: 'vol_20d', label: '20日波动率', value: 1.2, shap: -0.1 }
    ]
  }
  const wf = buildShapWaterfallData(payload, 8)
  assert.ok(wf)
  assert.deepEqual(wf.categories, ['基准均值', '20日趋势', '个股舆情分', '20日波动率', '模型预测Z'])
  assert.equal(wf.totalBars[0], -0.1)
  assert.equal(wf.posBars[1], 0.4)
  assert.equal(wf.assistBase[1], -0.1)
  assert.equal(wf.posBars[2], 0.25)
  assert.equal(wf.assistBase[2], 0.3)
  assert.equal(wf.negBars[3], 0.1)
  assert.equal(wf.assistBase[3], 0.45)
  assert.equal(wf.totalBars[4], 0.45)
  assert.ok(wf.shift > 0)
  assert.ok(wf.shiftedAssist.every((v) => v >= 0))
})

test('buildShapWaterfallData aggregates overflowing features into Others while keeping sum exact', () => {
  const items = Array.from({ length: 12 }, (_, idx) => ({
    feature: `f${idx}`,
    label: `因子${idx}`,
    value: 0.1 * idx,
    shap: idx % 2 === 0 ? 0.15 - idx * 0.01 : -(0.12 - idx * 0.005)
  }))
  const sum = items.reduce((acc, it) => acc + it.shap, 0)
  const wf = buildShapWaterfallData({ baseValue: 0.2, items }, 5)
  assert.equal(wf.categories.length, 1 + 5 + 1 + 1)
  assert.equal(wf.categories[6], '其他 7 项')
  assert.ok(Math.abs(wf.totalBars[wf.totalBars.length - 1] - (0.2 + sum)) < 1e-3)
})
