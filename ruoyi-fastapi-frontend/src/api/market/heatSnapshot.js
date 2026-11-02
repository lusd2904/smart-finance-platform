import request from '@/utils/request'

// 市场热度快照（market-worker 每 5 分钟预计算，接口只读快照表）
// market=CN|HK|US, tradeDate, industry(逗号分隔), capTier, chgMin, chgMax, flag, keyword, sort, order, pageNum, pageSize
export function listHeatSnapshot(query) {
  return request({ url: '/market/heat/snapshot/list', method: 'get', params: query, timeout: 15000 })
}

// 快照概要：汇总数据、8 段分析、行业列表、市值档、近 30 日热度
export function getHeatSnapshotMeta(query) {
  return request({ url: '/market/heat/snapshot/meta', method: 'get', params: query, timeout: 15000 })
}

// 行业热力图：板块→子行业→个股（随快照预计算，含市值/成交额与加权涨跌幅）
export function getHeatSnapshotTreemap(query) {
  return request({ url: '/market/heat/snapshot/treemap', method: 'get', params: query, timeout: 15000 })
}
