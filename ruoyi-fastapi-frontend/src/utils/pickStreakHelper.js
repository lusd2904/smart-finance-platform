export function formatEntryBadge(item) {
  if (item?.entryStatus === 'new') return { text: '新入选', type: 'success' }
  const days = Number(item?.consecutiveDays)
  if (Number.isFinite(days) && days >= 2) return { text: '连选' + days + '天', type: 'warning' }
  return null
}

export function formatMlResonanceBadge(item) {
  if (item?.ml?.mlResonance !== true) return null
  const score = item.ml.mlEnsemble10d
  return { text: '5D+10D共振', type: 'success', tip: '10D评分：' + (score == null ? '--' : score) }
}

export function formatDebateGuardBadge(item) {
  if (item?.debateGuard?.downgraded !== true) return null
  return { text: '辩论风控降级', type: 'danger', tip: item.debateGuard.riskNote || '辩论风险触发降级' }
}

export function groupDroppedItems(droppedItems, marketFilter = '') {
  return (Array.isArray(droppedItems) ? droppedItems : []).filter((item) => item && (!marketFilter || item.market === marketFilter)).map((item) => ({
    ...item,
    displayName: item.name || item.symbol || '--',
    displayPrevious: [item.prevRecommendation, item.prevPickScore == null ? '' : '分数 ' + item.prevPickScore].filter(Boolean).join(' · ')
  }))
}
