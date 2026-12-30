import router from './router'
import { ElMessage } from 'element-plus'
import { hasSession, clearClientSession } from '@/utils/auth'
import {
  consumeInitialDirectToken,
  extractDirectToken,
  hasDirectTokenParam,
  replaceBrowserUrl,
  stripDirectTokenFromQuery
} from '@/utils/directToken'
import { isHttp, isPathMatch } from '@/utils/validate'
import { isRelogin } from '@/utils/request'
import { getRouters } from '@/api/menu'
import modal from '@/plugins/modal'
import useUserStore from '@/store/modules/user'
import useSettingsStore from '@/store/modules/settings'
import usePermissionStore from '@/store/modules/permission'
import {
  isMobilePath,
  parseMFlag,
  persistShellForce,
  readShellForce,
  shellForceRedirect,
  mobileLoginPath,
  mobileHomePath
} from '@/app/guard'

// 顶部 NProgress 进度条已移除：纯动画，登录/切页时一直在顶部跑，没有实际作用

const whiteList = ['/login', '/register', '/app/login']
const isWhiteList = (path) => {
  return whiteList.some(pattern => isPathMatch(pattern, path))
}

let pcRoutesLoaded = false

function registerAccessRoutes(accessRoutes) {
  ;(accessRoutes || []).forEach(route => {
    if (!isHttp(route.path)) {
      router.addRoute(route)
    }
  })
}

async function ensureSession(to, onFailPath) {
  const userStore = useUserStore()
  const permissionStore = usePermissionStore()
  const mobile = isMobilePath(to.path)

  if (userStore.roles.length === 0) {
    pcRoutesLoaded = false
  }

  // /app/* 移动端页面仅使用 constantRoutes，绝不阻塞等待 PC 端 getRouters()
  if (mobile) {
    if (userStore.roles.length !== 0) return true
    isRelogin.show = true
    try {
      await userStore.getInfo()
      isRelogin.show = false
      return true
    } catch (err) {
      isRelogin.show = false
      pcRoutesLoaded = false
      try {
        await userStore.logOut()
      } catch {
        // 忽略登出清理阶段的二次异常，确保路由跳转不中断
      }
      ElMessage.error(err?.message || (typeof err === 'string' && err) || '登录状态已失效，请重新登录')
      if (to.path !== '/app/login') {
        return { path: onFailPath, query: { redirect: to.fullPath } }
      }
      return { path: onFailPath }
    }
  }

  const needUserInfo = userStore.roles.length === 0
  const needPcRoutes = !pcRoutesLoaded && permissionStore.addRoutes.length === 0
  if (!needUserInfo && !needPcRoutes) return true

  isRelogin.show = true
  try {
    if (needUserInfo && needPcRoutes) {
      // PC 端冷启动并行拉取 getInfo() 与 getRouters()，缩短首屏瀑布耗时；
      // 待两者均就绪后再调用 generateRoutes，保证 filterDynamicRoutes 读取到完整权限。
      const [, routersRes] = await Promise.all([userStore.getInfo(), getRouters()])
      isRelogin.show = false
      const accessRoutes = await permissionStore.generateRoutes(undefined, routersRes)
      registerAccessRoutes(accessRoutes)
      pcRoutesLoaded = true
      return { ...to, replace: true }
    }
    if (needUserInfo) {
      await userStore.getInfo()
    }
    isRelogin.show = false
    if (needPcRoutes) {
      const accessRoutes = await permissionStore.generateRoutes()
      registerAccessRoutes(accessRoutes)
      pcRoutesLoaded = true
      return { ...to, replace: true }
    }
    return true
  } catch (err) {
    isRelogin.show = false
    pcRoutesLoaded = false
    try {
      await userStore.logOut()
    } catch {
      // 忽略登出清理阶段的二次异常，确保路由跳转不中断
    }
    ElMessage.error(err?.message || (typeof err === 'string' && err) || '登录状态已失效，请重新登录')
    return { path: onFailPath }
  }
}

async function handleDirectTokenEntry(to) {
  const browserSearch = typeof window !== 'undefined' && window.location ? window.location.search : ''
  const hasQueryParam = hasDirectTokenParam(to.query, '', null)
  const hasUrlParam = hasDirectTokenParam(to.query, browserSearch, null)
  const initialDirect = consumeInitialDirectToken()

  if (!hasUrlParam && !initialDirect.hadToken) {
    return null
  }

  const directToken = extractDirectToken(to.query, browserSearch, null) || initialDirect.token
  const cleanQuery = stripDirectTokenFromQuery(to.query)
  const cleanLocation = { path: to.path, query: cleanQuery, hash: to.hash }
  const cleanFullPath = router.resolve(cleanLocation).fullPath

  // 若 URL 仍携带令牌（如 SPA 内跳转），第一时间调用 replaceState 抹除地址栏与历史记录中的直达令牌
  if (hasUrlParam) {
    replaceBrowserUrl(cleanFullPath)
  }

  const userStore = useUserStore()
  const mobile = isMobilePath(to.path)
  const loginPath = mobile ? mobileLoginPath(to.path) : '/login'
  const homePath = mobile ? mobileHomePath(to.path) : '/portal'

  const resolveSuccessTarget = () => {
    if (to.path === '/app/login' || to.path === '/login') {
      return { path: homePath, replace: true }
    }
    if (hasQueryParam) {
      return { ...cleanLocation, replace: true }
    }
    // 首包已被 index.html 提前擦除时 route.query 已干净，直接返回 null 续走本次导航，避免同路径重定向与闪烁
    return null
  }

  const resolveFailureTarget = () => {
    if (to.path === loginPath) {
      return hasQueryParam ? { ...cleanLocation, replace: true } : null
    }
    return { path: loginPath, query: { redirect: cleanFullPath }, replace: true }
  }

  // 本地已有有效会话时直接放行，避免重复换票；若本地会话已过期则静默降级为直达令牌换票
  if (hasSession()) {
    if (userStore.roles.length > 0) {
      return resolveSuccessTarget()
    }
    try {
      await userStore.getInfo({ skipUnauthorizedHandler: true, silent: true })
      return resolveSuccessTarget()
    } catch {
      clearClientSession()
      userStore.authenticated = false
    }
  }

  if (!directToken) {
    ElMessage.error('快捷令牌已失效，请重新登录')
    return resolveFailureTarget()
  }

  try {
    await userStore.loginByDirectToken(directToken)
    return resolveSuccessTarget()
  } catch (err) {
    clearClientSession()
    userStore.authenticated = false
    const code = Number(err?.status ?? err?.code)
    if (code === 429) {
      ElMessage.warning('请求过于频繁，请稍后再试')
    } else {
      ElMessage.error('快捷令牌已失效，请重新登录')
    }
    return resolveFailureTarget()
  }
}

router.beforeEach(async (to) => {
  const directResult = await handleDirectTokenEntry(to)
  if (directResult) {
    return directResult
  }

  // Gray-test force switches. Query wins and is persisted to sfp_m; nginx UA routing comes later.
  const queryFlag = parseMFlag(to.query && to.query.m)
  if (queryFlag != null) persistShellForce(queryFlag)
  const shellForce = queryFlag != null ? queryFlag : readShellForce(to.query)
  const forced = shellForceRedirect(to.path, shellForce, hasSession())
  if (forced) {
    return { path: forced }
  }

  if (isMobilePath(to.path)) {
    const loginPath = mobileLoginPath(to.path)
    const homePath = mobileHomePath(to.path)
    if (hasSession()) {
      to.meta.title && useSettingsStore().setTitle(to.meta.title)
      if (to.path === '/app/login') {
        return { path: homePath }
      }
      return ensureSession(to, loginPath)
    }
    if (to.path === '/app/login') {
      return true
    }
    return `${loginPath}?redirect=${encodeURIComponent(to.fullPath)}`
  }

  if (hasSession()) {
    to.meta.title && useSettingsStore().setTitle(to.meta.title)
    if (to.path === '/login') {
      return { path: '/portal' }
    }
    return ensureSession(to, '/')
  }
  if (isWhiteList(to.path)) {
    return true
  }
  return `/login?redirect=${encodeURIComponent(to.fullPath)}`
})

router.afterEach(() => {
  // 切换页面时清掉上一页遗留的全屏遮罩
  modal.resetLoading()
})
