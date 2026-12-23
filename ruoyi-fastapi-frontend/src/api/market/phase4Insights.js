import request from '@/utils/request'

function algoGet(path, params, options = {}) {
  return request({ url: `/market/algo/${path}`, method: 'get', params, timeout: 15000, ...options })
}

export const getSectorRotation = (params, options = {}) =>
  request({ url: '/market/heat/sector-rotation', method: 'get', params, timeout: 15000, ...options })
export const getAlgoEventImpactStats = (params, options = {}) => algoGet('event-impact-stats', params, options)
export const getAlgoEventClusters = (params, options = {}) => algoGet('event-clusters', params, options)
export const getAlgoEventCalibration = (params, options = {}) => algoGet('event-calibration', params, options)
export const getAlgoEntityGraph = (params, options = {}) => algoGet('entity-graph', params, options)
export const getAlgoMlEvalTrend = (params, options = {}) => algoGet('ml-eval/trend', params, options)
export const getAlgoGovernance = (params, options = {}) => algoGet('governance', params, options)
export const getFactorQcHistoryByKey = (params, options = {}) =>
  request({ url: '/quant/factor/qc/history', method: 'get', params, timeout: 15000, ...options })
