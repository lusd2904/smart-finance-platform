import request from '@/utils/request'

function get(url, params, options = {}) {
  return request({ url, method: 'get', params, timeout: 15000, ...options })
}

function algo(path, params, options = {}) {
  return get(`/market/algo/${path}`, params, options)
}

export const getStockPickDates = (params, options = {}) => get('/market/picks/dates', params, options)
export const getStockPickLatest = (params, options = {}) => get('/market/picks/latest', params, options)
export const getStockPickPerformance = (params, options = {}) => get('/market/picks/performance', params, options)
export const getStockPickRanking = (params, options = {}) => get('/market/picks/ranking', params, options)
export const getSectorRotation = (params, options = {}) => get('/market/heat/sector-rotation', params, options)
export const getAlgoEventClusters = (params, options = {}) => algo('event-clusters', params, options)
export const getAlgoEntityGraphLinkage = (params, options = {}) => algo('entity-graph/linkage', params, options)
export const getAlgoMlPredictions = (params, options = {}) => algo('ml-predictions', params, options)
export const getAlgoMlEval = (params, options = {}) => algo('ml-eval', params, options)
export const getAlgoDebateAb = (params, options = {}) => algo('debate-ab', params, options)
export const getHeatSnapshotMeta = (params, options = {}) => get('/market/heat/snapshot/meta', params, options)
export const listHeatSnapshot = (params, options = {}) => get('/market/heat/snapshot/list', params, options)
