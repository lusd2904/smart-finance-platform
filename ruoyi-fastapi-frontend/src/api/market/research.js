import request from '@/utils/request'

// 美股研究：批次列表
export function listResearchBatches(query) {
  return request({ url: '/market/research/batches', method: 'get', params: query })
}

// 美股研究：公司评级分页（indexCode/batchId/sector/rating/keyword/sortBy/order）
export function listResearch(query) {
  return request({ url: '/market/research/list', method: 'get', params: query })
}

// 美股研究：行业 × 评级统计
export function getResearchSectors(query) {
  return request({ url: '/market/research/sectors', method: 'get', params: query })
}

// 美股研究：单家公司详情（评级 + 报告 + 历史批次）
export function getResearchDetail(symbol, query) {
  return request({ url: '/market/research/detail/' + encodeURIComponent(symbol), method: 'get', params: query })
}

// 多市场结构化财务三表与 EPS 预期差
export function getResearchFinancials(symbol, query) {
  return request({ url: '/market/research/financials/' + encodeURIComponent(symbol), method: 'get', params: query })
}

export function getResearchEarningsCalendar(query) {
  return request({ url: '/market/research/earnings-calendar', method: 'get', params: query, timeout: 15000, silent: true })
}

export function getResearchVersions(symbol, query) {
  return request({ url: '/market/research/versions/' + encodeURIComponent(symbol), method: 'get', params: query, timeout: 15000, silent: true })
}

export function getResearchReanalysisTasks(query) {
  return request({ url: '/market/research/reanalysis-tasks', method: 'get', params: query, timeout: 15000, silent: true })
}
