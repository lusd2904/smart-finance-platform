/**
 * 行情 WS 单例：登录壳共用一条连接（对照 Open-Terminal / profitmaker）。
 * 指数默认推送；自选/交易台 {type:subscribe} 后再推个股最新价。
 */
import { getMarketIndexQuotes } from '@/api/market'
import { getToken } from '@/utils/auth'
import {
  buildMarketQuotesWsUrl,
  createQuotesHub,
} from '@/composables/marketQuotesWsCore'

export {
  applyQuotePatch,
  buildMarketQuotesWsUrl,
  createQuotesHub,
  normalizeSubscribePairs,
  parseQuotesWsMessage,
} from '@/composables/marketQuotesWsCore'

export function marketQuotesWsUrl(intervalSec = 15) {
  return buildMarketQuotesWsUrl({
    apiBase: import.meta.env.VITE_APP_BASE_API || '/docker-api',
    protocol: location.protocol,
    host: location.host,
    intervalSec,
  })
}

let hubSingleton = null

export function getQuotesHub(opts) {
  if (!hubSingleton) {
    hubSingleton = createQuotesHub({
      ...opts,
      fetchIndex: async () => {
        const res = await getMarketIndexQuotes()
        return res.data || {}
      },
      // 浏览器同源握手自动携带 HttpOnly Admin-Token Cookie；getToken 仅兼容非浏览器/测试环境
      getToken,
      getWsUrl: marketQuotesWsUrl,
    })
  }
  return hubSingleton
}

export function resetQuotesHub() {
  if (hubSingleton && typeof hubSingleton.forceDisconnect === 'function') {
    hubSingleton.forceDisconnect()
  }
  hubSingleton = null
}

/** 兼容旧调用：每页 bind 实际复用单例，只多一个指数监听。 */
export function bindMarketQuotesSocket({ onData, intervalSec = 15 } = {}) {
  const hub = getQuotesHub({ intervalSec })
  let unsub = null
  return {
    start() {
      if (unsub) unsub()
      unsub = hub.subscribeIndex(onData)
    },
    stop() {
      if (unsub) {
        unsub()
        unsub = null
      }
    },
    reload: () => hub.reloadIndex(),
  }
}
