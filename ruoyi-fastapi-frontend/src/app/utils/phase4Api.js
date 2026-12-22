import request from '@/utils/request'

function get(url, params) {
  return request({ url, method: 'get', params, timeout: 15000, silent: true })
}

function algo(path, params) {
  return get(`/market/algo/${path}`, params)
}

export const getStockPickDates = (params) => get('/market/picks/dates', params)
export const getStockPickLatest = (params) => get('/market/picks/latest', params)
export const getStockPickPerformance = (params) => get('/market/picks/performance', params)
export const getStockPickRanking = (params) => get('/market/picks/ranking', params)
export const getSectorRotation = (params) => get('/market/heat/sector-rotation', params)
export const getAlgoEventClusters = (params) => algo('event-clusters', params)
export const getAlgoEntityGraphLinkage = (params) => algo('entity-graph/linkage', params)
export const getAlgoMlPredictions = (params) => algo('ml-predictions', params)
export const getAlgoMlEval = (params) => algo('ml-eval', params)
export const getAlgoDebateAb = (params) => algo('debate-ab', params)
export const getHeatSnapshotMeta = (params) => get('/market/heat/snapshot/meta', params)
export const listHeatSnapshot = (params) => get('/market/heat/snapshot/list', params)
