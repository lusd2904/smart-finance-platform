/**
 * 将 SHAP 归因结果转化为 ECharts 瀑布图系列数据，严格保持可加性：
 *   predictedValue = baseValue + sum(item.shap)
 * A 股视觉约定：正向贡献红（#dc2626），负向拖累绿（#059669），基准/预测柱中性蓝灰（#4f46e5 / #0f172a）。
 */
export function buildShapWaterfallData(shapPayload, maxFeatures = 8) {
  if (!shapPayload || typeof shapPayload !== 'object') return null
  const rawItems = Array.isArray(shapPayload.items) ? shapPayload.items : []
  const validItems = rawItems
    .filter((it) => it && Number.isFinite(Number(it.shap)))
    .map((it) => ({
      feature: String(it.feature || ''),
      label: String(it.label || it.feature || '特征'),
      value: Number.isFinite(Number(it.value)) ? Number(it.value) : null,
      shap: Number(it.shap)
    }))
    .sort((a, b) => Math.abs(b.shap) - Math.abs(a.shap))

  if (!validItems.length && !Number.isFinite(Number(shapPayload.baseValue))) {
    return null
  }

  const baseValue = Number.isFinite(Number(shapPayload.baseValue)) ? Number(shapPayload.baseValue) : 0
  const cap = Math.max(1, Number(maxFeatures) || 8)
  const shown = validItems.slice(0, cap)
  const rest = validItems.slice(cap)
  if (rest.length > 0) {
    const restSum = rest.reduce((acc, it) => acc + it.shap, 0)
    shown.push({
      feature: '__others__',
      label: `其他 ${rest.length} 项`,
      value: null,
      shap: Number(restSum.toFixed(4))
    })
  }

  const categories = ['基准均值']
  const assistBase = [0]
  const posBars = ['-']
  const negBars = ['-']
  const totalBars = [Number(baseValue.toFixed(4))]
  const meta = [{ type: 'base', label: '基准均值', value: null, delta: baseValue, cumulative: baseValue }]

  let cum = baseValue
  for (const item of shown) {
    const delta = item.shap
    const nextCum = cum + delta
    categories.push(item.label)
    totalBars.push('-')
    if (delta >= 0) {
      assistBase.push(Number(cum.toFixed(4)))
      posBars.push(Number(delta.toFixed(4)))
      negBars.push('-')
    } else {
      assistBase.push(Number(nextCum.toFixed(4)))
      posBars.push('-')
      negBars.push(Number(Math.abs(delta).toFixed(4)))
    }
    meta.push({
      type: delta >= 0 ? 'pos' : 'neg',
      feature: item.feature,
      label: item.label,
      value: item.value,
      delta: Number(delta.toFixed(4)),
      cumulative: Number(nextCum.toFixed(4))
    })
    cum = nextCum
  }

  const predictedValue = Number.isFinite(Number(shapPayload.predictedValue))
    ? Number(shapPayload.predictedValue)
    : Number(cum.toFixed(4))
  categories.push('模型预测Z')
  assistBase.push(0)
  posBars.push('-')
  negBars.push('-')
  totalBars.push(Number(predictedValue.toFixed(4)))
  meta.push({
    type: 'total',
    label: '模型预测Z',
    value: null,
    delta: predictedValue,
    cumulative: predictedValue
  })

  // 将可能跨越 0 轴的瀑布坐标统一平移到非负象限，避免 ECharts stack 在正负跨零时分柱错位
  const lows = [0, baseValue, predictedValue]
  for (let i = 1; i < assistBase.length - 1; i++) {
    lows.push(Number(assistBase[i]))
    lows.push(meta[i].cumulative)
  }
  const minVal = Math.min(...lows)
  const shift = minVal < 0 ? Number((-minVal + 0.1).toFixed(4)) : 0
  const shiftedAssist = assistBase.map((v, i) => {
    if (i === 0 || i === assistBase.length - 1) return 0
    return Number((Number(v) + shift).toFixed(4))
  })
  const shiftedTotal = totalBars.map((v) => {
    if (v === '-') return '-'
    return Number((Number(v) + shift).toFixed(4))
  })

  return {
    model: shapPayload.model || '',
    baseValue: Number(baseValue.toFixed(4)),
    predictedValue: Number(predictedValue.toFixed(4)),
    shift,
    categories,
    assistBase,
    shiftedAssist,
    posBars,
    negBars,
    totalBars,
    shiftedTotal,
    meta
  }
}
