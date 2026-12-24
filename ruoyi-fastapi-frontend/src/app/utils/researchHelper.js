export function normalizeRegimeRuns(runs) {
  return (Array.isArray(runs) ? runs : []).filter((run) => run && (run.regime || run.regimeState || run.regimeLabel)).map((run) => ({
    market: run?.market || '',
    regime: run?.regime || run?.regimeState || '',
    regimeLabel: run?.regimeLabel || run?.regimeName || run?.regime || run?.regimeState || '--',
    exposureMultiplier: numberOrNull(run?.regimeExposureMultiplier ?? run?.exposureMultiplier),
    avgPairwiseCorr: numberOrNull(run?.portfolio?.avgPairwiseCorr)
  }))
}

export function normalizePickInsight(row = {}) {
  const portfolio = row?.portfolio || {}
  const debate = row?.debate || {}
  return {
    targetWeight: numberOrNull(portfolio.targetWeight),
    regimeLabel: portfolio.regimeLabel || '',
    verdict: debate.verdict || '',
    confidence: numberOrNull(debate.confidence),
    bull: debateThesis(debate.bull),
    bear: debateThesis(debate.bear),
    risk: debateThesis(debate.risk)
  }
}

export function normalizePickTracking(row = {}) {
  const days = Number(row?.consecutiveDays)
  const entryBadge = row?.entryStatus === 'new' ? '新入选' : (Number.isFinite(days) && days >= 2 ? '连选' + days + '天' : '')
  const resonance = row?.ml?.mlResonance === true
  return { entryBadge, resonance, resonanceText: resonance ? '5D+10D共振' : '' }
}

export function normalizeDroppedPicks(items, market = '') {
  return (Array.isArray(items) ? items : []).filter((item) => item && (!market || item.market === market)).map((item) => {
    const scoreNum = item.prevPickScore == null || item.prevPickScore === '' ? NaN : Number(item.prevPickScore)
    const scoreLabel = Number.isFinite(scoreNum)
      ? '分 ' + (Number.isInteger(scoreNum) ? String(scoreNum) : scoreNum.toFixed(1))
      : ''
    return {
      symbol: item.symbol || '',
      name: item.name || item.symbol || '--',
      market: item.market || '',
      previous: [item.prevRecommendation, scoreLabel].filter(Boolean).join(' · ')
    }
  })
}

export function normalizeResearchDetail(data = {}) {
  const debate = data?.debate || {}
  return {
    financials: (Array.isArray(data?.financials) ? data.financials : []).filter(Boolean).map((item) => ({
      periodEnd: item?.periodEnd || '',
      fiscalPeriod: item?.fiscalPeriod || item?.periodType || '',
      revenue: numberOrNull(item?.revenue),
      revenueYoy: numberOrNull(item?.revenueYoy),
      netIncome: numberOrNull(item?.netIncome),
      grossMargin: numberOrNull(item?.grossMargin),
      freeCashFlow: numberOrNull(item?.freeCashFlow),
      epsActual: numberOrNull(item?.epsActual),
      epsSurprisePct: numberOrNull(item?.epsSurprisePct),
      source: item?.source || ''
    })),
    debate: {
      verdict: debate.verdict || '',
      confidence: numberOrNull(debate.confidence),
      citationValid: debate.citationValid === true,
      numberCheckPassed: debate.numberCheckPassed === true,
      hallucinationWarnings: Array.isArray(debate.hallucinationWarnings) ? debate.hallucinationWarnings : [],
      bull: normalizeDebater(debate.bull),
      bear: normalizeDebater(debate.bear),
      risk: normalizeDebater(debate.risk)
    }
  }
}

function normalizeDebater(item) {
  if (!item) return null
  return {
    thesis: item.thesis || '',
    keyPoints: Array.isArray(item.keyPoints) ? item.keyPoints.filter(Boolean) : [],
    citations: Array.isArray(item.citedSources) ? item.citedSources : (Array.isArray(item.citations) ? item.citations : []),
    keyNumbers: Array.isArray(item.keyNumbers) ? item.keyNumbers : []
  }
}

function debateThesis(item) {
  if (!item) return ''
  return [item.thesis, ...(Array.isArray(item.keyPoints) ? item.keyPoints : [])].filter(Boolean).join('；')
}

function numberOrNull(value) {
  return value == null || value === '' || typeof value === 'boolean' || !Number.isFinite(Number(value)) ? null : Number(value)
}

// 移动端选股切换市场时必须清空的状态，避免新市场请求失败时仍展示旧市场列表。
export function emptyPicksMarketState() {
  return { items: [], droppedItems: [], regimeRuns: [], tradeDate: '', expanded: '', emptyMsg: '', error: '' }
}

// 报错展示位置：有列表时在列表上方提示（inline），无列表时用空态（empty），确保失败始终可见。
export function picksErrorPlacement(error, itemCount) {
  if (!error) return 'none'
  return Number(itemCount) > 0 ? 'inline' : 'empty'
}
