/**
 * 云壳等可信入口免密直达令牌（?cd_token= / ?token=）解析与 URL 擦除工具。
 * 严禁将直达令牌保留在地址栏、历史记录、Referer 或控制台日志中。
 */

export const DIRECT_TOKEN_QUERY_KEYS = ['cd_token', 'token']

function firstValue(value) {
  if (Array.isArray(value)) {
    for (const item of value) {
      if (typeof item === 'string' && item.trim()) return item.trim()
    }
    return ''
  }
  return typeof value === 'string' ? value.trim() : ''
}

function hasOwn(obj, key) {
  return Boolean(obj) && Object.prototype.hasOwnProperty.call(obj, key)
}

/**
 * 判断路由 query 或浏览器 search 中是否存在 cd_token / token 参数（即使为空值）。
 */
export function hasDirectTokenParam(query, searchString = '') {
  for (const key of DIRECT_TOKEN_QUERY_KEYS) {
    if (hasOwn(query, key)) return true
  }
  if (searchString) {
    const params = new URLSearchParams(searchString)
    for (const key of DIRECT_TOKEN_QUERY_KEYS) {
      if (params.has(key)) return true
    }
  }
  return false
}

/**
 * 提取直达令牌明文：优先 cd_token，其次兼容 token；优先路由 query，其次回退浏览器 search。
 */
export function extractDirectToken(query, searchString = '') {
  for (const key of DIRECT_TOKEN_QUERY_KEYS) {
    if (hasOwn(query, key)) {
      const val = firstValue(query[key])
      if (val) return val
    }
  }
  if (searchString) {
    const params = new URLSearchParams(searchString)
    for (const key of DIRECT_TOKEN_QUERY_KEYS) {
      const val = (params.get(key) || '').trim()
      if (val) return val
    }
  }
  return ''
}

/**
 * 返回剔除 cd_token 与 token 后的浅拷贝 query 对象，保留其余业务参数。
 */
export function stripDirectTokenFromQuery(query) {
  const cleaned = {}
  if (!query || typeof query !== 'object') return cleaned
  for (const [key, val] of Object.entries(query)) {
    if (DIRECT_TOKEN_QUERY_KEYS.includes(key)) continue
    cleaned[key] = val
  }
  return cleaned
}

/**
 * 从 URL pathname/search/hash 构造已抹除 cd_token 与 token 的干净路径。
 */
export function buildCleanRelativeUrl(pathname = '/', searchString = '', hash = '') {
  const params = new URLSearchParams(searchString)
  for (const key of DIRECT_TOKEN_QUERY_KEYS) {
    params.delete(key)
  }
  const qs = params.toString()
  const base = pathname || '/'
  return `${base}${qs ? `?${qs}` : ''}${hash || ''}`
}

/**
 * 第一时间调用 history.replaceState 抹除浏览器地址栏与历史记录中的直达令牌。
 */
export function replaceBrowserUrl(cleanUrl, win = typeof window !== 'undefined' ? window : null) {
  if (!cleanUrl || !win || !win.history || typeof win.history.replaceState !== 'function') {
    return false
  }
  try {
    win.history.replaceState(win.history.state || {}, '', cleanUrl)
    return true
  } catch {
    return false
  }
}
