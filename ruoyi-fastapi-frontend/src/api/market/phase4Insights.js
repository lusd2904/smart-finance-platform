import request from '@/utils/request'

function algoGet(path, params) {
  return request({ url: `/market/algo/${path}`, method: 'get', params, timeout: 15000, silent: true })
}

export const getSectorRotation = (params) => request({ url: '/market/heat/sector-rotation', method: 'get', params, timeout: 15000, silent: true })
export const getAlgoEventImpactStats = (params) => algoGet('event-impact-stats', params)
export const getAlgoEventClusters = (params) => algoGet('event-clusters', params)
export const getAlgoEventCalibration = (params) => algoGet('event-calibration', params)
export const getAlgoEntityGraph = (params) => algoGet('entity-graph', params)
export const getAlgoMlEvalTrend = (params) => algoGet('ml-eval/trend', params)
export const getAlgoGovernance = (params) => algoGet('governance', params)
export const getFactorQcHistoryByKey = (params) => request({ url: '/quant/factor/qc/history', method: 'get', params, timeout: 15000, silent: true })

