/** Phone App (/app) path helpers and gray-test force switches. UA routing stays at nginx. */

export const FORCE_MOBILE_COOKIE = 'sfp_m'

const defaultCookieJar = {
  get(name) {
    if (typeof document === 'undefined' || !document.cookie) return undefined
    const prefix = `${name}=`
    for (const part of document.cookie.split('; ')) {
      if (part.startsWith(prefix)) {
        try {
          return decodeURIComponent(part.slice(prefix.length))
        } catch {
          return part.slice(prefix.length)
        }
      }
    }
    return undefined
  },
  set(name, value, opts = {}) {
    if (typeof document === 'undefined') return
    let line = `${name}=${encodeURIComponent(String(value))}`
    if (typeof opts.expires === 'number') {
      const expiresAt = new Date(Date.now() + opts.expires * 864e5).toUTCString()
      line += `; expires=${expiresAt}`
    }
    line += `; path=${opts.path || '/'}`
    if (opts.sameSite) {
      line += `; SameSite=${opts.sameSite}`
    }
    if (opts.secure || (typeof location !== 'undefined' && location.protocol === 'https:')) {
      line += '; Secure'
    }
    document.cookie = line
  }
}

export function isAppPath(path) {
  if (!path) return false
  return path === '/app' || path.startsWith('/app/')
}

export function isLegacyMobilePath(path) {
  if (!path) return false
  return path === '/m' || path.startsWith('/m/')
}

export function isMobilePath(path) {
  return isAppPath(path)
}

/** @returns {1|0|null} */
export function parseMFlag(value) {
  if (value === '1' || value === 1 || value === true || value === 'true') return 1
  if (value === '0' || value === 0 || value === false || value === 'false') return 0
  return null
}

export function isForceMobileQuery(query) {
  return parseMFlag(query && query.m) === 1
}

export function isForcePcQuery(query) {
  return parseMFlag(query && query.m) === 0
}

const COOKIE_OPTS = { expires: 30, sameSite: 'lax', path: '/' }

/**
 * Query wins, then cookie. 1 = force /app, 0 = force PC, null = no override.
 * @returns {1|0|null}
 */
export function readShellForce(query, jar = defaultCookieJar) {
  const fromQuery = parseMFlag(query && query.m)
  if (fromQuery != null) return fromQuery
  return parseMFlag(jar.get(FORCE_MOBILE_COOKIE))
}

export function persistShellForce(flag, jar = defaultCookieJar) {
  if (flag === 1 || flag === 0) {
    const secure = typeof location !== 'undefined' && location.protocol === 'https:'
    jar.set(FORCE_MOBILE_COOKIE, String(flag), secure ? { ...COOKIE_OPTS, secure: true } : COOKIE_OPTS)
  }
}

/**
 * Where a gray-test force switch should send the current path.
 * force=1 targets /app (or /app/login when unauthenticated); force=0 targets PC.
 * @returns {string|null} destination, or null to keep navigating
 */
export function shellForceRedirect(path, force, hasToken) {
  if (force === 0 && (isMobilePath(path) || isLegacyMobilePath(path))) {
    return hasToken ? '/portal' : '/login'
  }
  if (force === 1 && !isMobilePath(path)) {
    return hasToken ? '/app' : '/app/login'
  }
  return null
}

export function isMobileLocation() {
  if (typeof location === 'undefined') return false
  return isMobilePath(location.pathname)
}

export function mobileLoginPath(_path) {
  return '/app/login'
}

export function mobileHomePath(_path) {
  return '/app'
}
