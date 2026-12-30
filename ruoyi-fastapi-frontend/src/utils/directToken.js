/**
 * 云壳等可信入口免密直达令牌（?cd_token= / ?token=）解析与 URL 擦除工具。
 * 严禁将直达令牌保留在地址栏、历史记录、Referer 或控制台日志中。
 */

export const DIRECT_TOKEN_QUERY_KEYS = ['cd_token', 'token']
export const INITIAL_DIRECT_TOKEN_KEY = '__SFP_INITIAL_DIRECT_TOKEN__'
export const INITIAL_DIRECT_TOKEN_FLAG_KEY = '__SFP_HAD_DIRECT_TOKEN__'

function defaultWindow() {
  return typeof window !== 'undefined' ? window : null
}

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
 * 判断首包内联脚本是否已暂存直达令牌（含空值标记）。
 */
export function hasInitialDirectToken(win = defaultWindow()) {
  if (!win) return false
  if (win[INITIAL_DIRECT_TOKEN_FLAG_KEY] === true) return true
  return firstValue(win[INITIAL_DIRECT_TOKEN_KEY]).length > 0
}

/**
 * 读取首包内联脚本暂存的直达令牌明文（不清理全局变量）。
 */
export function readInitialDirectToken(win = defaultWindow()) {
  if (!win) return ''
  return firstValue(win[INITIAL_DIRECT_TOKEN_KEY])
}

/**
 * 立刻清除挂在 window 上的首包直达令牌全局变量，防止常驻内存。
 */
export function clearInitialDirectToken(win = defaultWindow()) {
  if (!win) return
  try {
    delete win[INITIAL_DIRECT_TOKEN_KEY]
  } catch {
    try {
      win[INITIAL_DIRECT_TOKEN_KEY] = undefined
    } catch {
      /* ignore */
    }
  }
  try {
    delete win[INITIAL_DIRECT_TOKEN_FLAG_KEY]
  } catch {
    try {
      win[INITIAL_DIRECT_TOKEN_FLAG_KEY] = undefined
    } catch {
      /* ignore */
    }
  }
}

/**
 * 一次性消费首包内联脚本暂存的直达令牌，并在读取后立刻 delete 清除内存全局变量。
 */
export function consumeInitialDirectToken(win = defaultWindow()) {
  const hadToken = hasInitialDirectToken(win)
  const token = readInitialDirectToken(win)
  if (win && (hasOwn(win, INITIAL_DIRECT_TOKEN_KEY) || hasOwn(win, INITIAL_DIRECT_TOKEN_FLAG_KEY))) {
    clearInitialDirectToken(win)
  }
  return { hadToken, token }
}

/**
 * 判断路由 query、浏览器 search 或首包暂存中是否存在 cd_token / token 参数（即使为空值）。
 */
export function hasDirectTokenParam(query, searchString = '', win = defaultWindow()) {
  for (const key of DIRECT_TOKEN_QUERY_KEYS) {
    if (hasOwn(query, key)) return true
  }
  if (searchString) {
    const params = new URLSearchParams(searchString)
    for (const key of DIRECT_TOKEN_QUERY_KEYS) {
      if (params.has(key)) return true
    }
  }
  return hasInitialDirectToken(win)
}

/**
 * 提取直达令牌明文：优先 cd_token，其次兼容 token；优先路由 query，其次浏览器 search，最后回退首包暂存。
 */
export function extractDirectToken(query, searchString = '', win = defaultWindow()) {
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
  return readInitialDirectToken(win)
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
