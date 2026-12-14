const text = (value) => String(value ?? '').trim().toLocaleLowerCase()

export function filterRankingRows(rows, keyword = '', flag = '') {
  const needle = text(keyword)
  return (Array.isArray(rows) ? rows : []).filter((row) => {
    if (!row) return false
    const matchesKeyword = !needle || [row.symbol, row.code, row.name].some((value) => text(value).includes(needle))
    const remark = text(row.flag || row.recommendation)
    const matchesFlag = !flag || (flag === 'buy' ? /买入|buy/.test(remark) : /关注|watch/.test(remark))
    return matchesKeyword && matchesFlag
  })
}

export function normalizePickHistory(row = {}) {
  row = row || {}
  if (Array.isArray(row.pickHistory) && row.pickHistory.some(Boolean)) {
    return row.pickHistory.filter(Boolean).map((item) => ({
      ...item,
      tradeDate: item.tradeDate || item.recommendDate || item.date || '--',
      recommendation: item.recommendation || item.rating || '--',
      baseClose: item.baseClose ?? item.close ?? null,
      returnPct: item.returnPct ?? item.changePct ?? null,
      excessPct: item.excessPct ?? item.excessReturnPct ?? null
    }))
  }
  return [{
    tradeDate: row.firstTradeDate || row.tradeDate || '--',
    recommendation: row.recommendation || row.flag || '--',
    baseClose: row.baseClose ?? null,
    returnPct: row.returnPct ?? null,
    excessPct: row.excessPct ?? null,
    firstTradeDate: row.firstTradeDate || row.tradeDate || '--',
    lastTradeDate: row.lastTradeDate || row.firstTradeDate || row.tradeDate || '--'
  }]
}

function csvCell(value) {
  let cell = value == null ? '' : String(value)
  if (/^[=+\-@\t\r]|^\s+[=+\-@]/.test(cell)) cell = `'${cell}`
  return `"${cell.replaceAll('"', '""')}"`
}

export function buildRankingCsv(rows) {
  const columns = [
    ['排名', 'rank'], ['代码', 'symbol'], ['名称', 'name'], ['市场', 'market'],
    ['首次推荐时间', 'firstTradeDate'], ['最近推荐时间', 'lastTradeDate'],
    ['推荐次数', 'pickCount'], ['首次推荐收盘', 'baseClose'], ['最新收盘', 'lastClose'],
    ['涨跌幅', 'returnPct'], ['超额收益', 'excessPct'], ['备注', 'flag']
  ]
  const resolveValue = (row, key) => {
    if (key === 'flag') return row.flag || row.recommendation
    if (key === 'firstTradeDate') return row.firstTradeDate || row.tradeDate
    if (key === 'lastTradeDate') return row.lastTradeDate || row.firstTradeDate || row.tradeDate
    if (key === 'pickCount') return row.pickCount || 1
    return row[key]
  }
  const lines = [columns.map(([label]) => csvCell(label)).join(','), ...(Array.isArray(rows) ? rows : []).filter(Boolean).map((row) => columns.map(([, key]) => csvCell(resolveValue(row, key))).join(','))]
  return `\uFEFF${lines.join('\r\n')}`
}
