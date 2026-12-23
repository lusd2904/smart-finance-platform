import request from '@/utils/request'

export function getTradeAccount() {
  return request({ url: '/trade/account', method: 'get', timeout: 30000 })
}

export function getTradeQuoteDepth(query) {
  return request({ url: '/trade/quote/depth', method: 'get', params: query, timeout: 30000 })
}

export function getTradeQuoteTrades(query) {
  return request({ url: '/trade/quote/trades', method: 'get', params: query, timeout: 30000 })
}

export function getTradeQuoteKline(query) {
  return request({ url: '/trade/quote/kline', method: 'get', params: query, timeout: 30000 })
}

export function getTradeQuoteSnapshot(query) {
  return request({ url: '/trade/quote/snapshot', method: 'get', params: query, timeout: 30000 })
}

export function getTradePositions() {
  return request({ url: '/trade/positions', method: 'get', timeout: 30000 })
}

export function getTradePositionExitStates() {
  return request({ url: '/trade/positions/exit-states', method: 'get', timeout: 30000 })
}

export function getTradeOrders(scope = 'today') {
  return request({ url: '/trade/orders', method: 'get', params: { scope }, timeout: 30000 })
}

export function getTradeOrder(orderId) {
  return request({ url: '/trade/order/' + encodeURIComponent(orderId), method: 'get' })
}

function generateIdempotencyKey() {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    const bytes = new Uint8Array(16)
    crypto.getRandomValues(bytes)
    bytes[6] = (bytes[6] & 0x0f) | 0x40
    bytes[8] = (bytes[8] & 0x3f) | 0x80
    const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }
  return `ord-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`
}

export function submitTradeOrder(data, idempotencyKey) {
  const key = idempotencyKey || generateIdempotencyKey()
  return request({
    url: '/trade/order',
    method: 'post',
    data,
    headers: { 'Idempotency-Key': key },
    timeout: 60000
  })
}

export function cancelTradeOrder(orderId) {
  return request({ url: '/trade/order/' + encodeURIComponent(orderId) + '/cancel', method: 'post' })
}

export function listNotifications(limit = 50) {
  return request({ url: '/trade/notifications', method: 'get', params: { limit } })
}

export function readNotifications(id) {
  return request({ url: '/trade/notifications/read', method: 'post', data: id ? { id } : {} })
}

export function runBacktest(data) {
  return request({ url: '/trade/backtest/run', method: 'post', data, timeout: 120000 })
}

export function runPortfolioBacktest(data) {
  return request({ url: '/trade/backtest/portfolio', method: 'post', data, timeout: 120000 })
}

export function getExecutionSlippage(params) {
  return request({ url: '/trade/execution/slippage', method: 'get', params })
}

export function listBacktests() {
  return request({ url: '/trade/backtest/list', method: 'get' })
}

export function getBacktest(runId) {
  return request({ url: '/trade/backtest/' + runId, method: 'get' })
}

export function listAiTradeRuns(limit = 30) {
  return request({ url: '/trade/ai-trade-runs', method: 'get', params: { limit } })
}

export function getAutoTradeStatus() {
  return request({ url: '/trade/auto/status', method: 'get' })
}

export function getTradeHalt() {
  return request({ url: '/trade/halt', method: 'get' })
}

export function setTradeHalt(data) {
  return request({ url: '/trade/halt', method: 'put', data })
}

export function saveAutoTradeSettings(data) {
  return request({ url: '/trade/auto/settings', method: 'put', data })
}

export function runAutoTrade(data) {
  return request({ url: '/trade/auto/run', method: 'post', data, timeout: 180000 })
}

export function listAutoTradeDecisions(params) {
  return request({ url: '/trade/auto/decisions', method: 'get', params })
}

export function getHistoryCoverage() {
  return request({ url: '/trade/coverage', method: 'get', timeout: 120000 })
}
export function listStrategyProfiles() {
  return request({ url: '/trade/strategy-profiles', method: 'get' })
}
export function saveStrategyProfile(code, data) {
  return request({ url: '/trade/strategy-profiles/' + encodeURIComponent(code), method: 'put', data })
}
export function bindStrategyProfile(profileCode) {
  return request({ url: '/trade/strategy-bind', method: 'put', data: { profileCode } })
}
export function getRiskTearsheet(query) {
  return request({ url: '/trade/risk/tearsheet', method: 'get', params: query, timeout: 30000 })
}
export function listRiskRules() {
  return request({ url: '/trade/risk/rules', method: 'get' })
}
export function saveRiskRule(data) {
  return request({ url: '/trade/risk/rules', method: 'post', data })
}
export function deleteRiskRule(ruleId) {
  return request({ url: '/trade/risk/rules/' + ruleId, method: 'delete' })
}
export function listRiskEvents(limit = 50, status) {
  return request({ url: '/trade/risk/events', method: 'get', params: { limit, status } })
}
export function updateRiskEventStatus(eventId, data) {
  return request({ url: '/trade/risk/events/' + eventId + '/status', method: 'put', data })
}
export function evaluateRisk() {
  return request({ url: '/trade/risk/evaluate', method: 'post', timeout: 60000 })
}
export function listNoticesDb(limit = 50) {
  return request({ url: '/trade/notices', method: 'get', params: { limit } })
}
export function readNoticesDb(id) {
  return request({ url: '/trade/notices/read', method: 'post', data: id ? { id } : {} })
}
export function runAiBatch(data, options = {}) {
  return request({ url: '/trade/ai/batch', method: 'post', data, timeout: 30000, loadingText: '研判中…', ...options })
}
export function listAiBatches() {
  return request({ url: '/trade/ai/batches', method: 'get' })
}
export function listAiBatchItems(batchId) {
  return request({ url: '/trade/ai/batches/' + batchId + '/items', method: 'get' })
}
export function getFeishuConfig() {
  return request({ url: '/trade/feishu/config', method: 'get' })
}
export function saveFeishuConfig(data) {
  return request({ url: '/trade/feishu/config', method: 'put', data })
}
export function testFeishuPush(data) {
  return request({ url: '/trade/feishu/test', method: 'post', data: data || {} })
}
export function getBarkConfig() {
  return request({ url: '/trade/bark/config', method: 'get' })
}
export function saveBarkConfig(data) {
  return request({ url: '/trade/bark/config', method: 'put', data })
}
export function testBarkPush(data) {
  return request({ url: '/trade/bark/test', method: 'post', data: data || {} })
}
export function getBarkLogs(params) {
  return request({ url: '/trade/bark/logs', method: 'get', params })
}
