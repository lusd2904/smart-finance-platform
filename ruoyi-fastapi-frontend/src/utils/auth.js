import Cookies from 'js-cookie'

const LegacyTokenKey = 'Admin-Token'
export const CSRF_COOKIE_NAME = 'XSRF-TOKEN'
export const CSRF_HEADER_NAME = 'X-CSRF-Token'

export function getCsrfToken() {
  return Cookies.get(CSRF_COOKIE_NAME) || ''
}

export function getCsrfHeaders() {
  const token = getCsrfToken()
  return token ? { [CSRF_HEADER_NAME]: token } : {}
}

export function hasSession() {
  return Boolean(getCsrfToken())
}

export function clearClientSession() {
  Cookies.remove(CSRF_COOKIE_NAME, { path: '/' })
  Cookies.remove(CSRF_COOKIE_NAME)
  Cookies.remove(LegacyTokenKey, { path: '/' })
  Cookies.remove(LegacyTokenKey)
}

// JWT 现已迁移至后端 HttpOnly Cookie，前端 JS 禁止读取或写入会话令牌。
export function getToken() {
  return ''
}

export function setToken() {
  // no-op: 会话 Cookie 由后端 Set-Cookie(HttpOnly) 签发
}

export function removeToken() {
  clearClientSession()
}
