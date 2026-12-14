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
