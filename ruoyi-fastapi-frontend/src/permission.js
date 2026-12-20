import router from './router'
import { ElMessage } from 'element-plus'
import { hasSession } from '@/utils/auth'
import { isHttp, isPathMatch } from '@/utils/validate'
import { isRelogin } from '@/utils/request'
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

async function ensureSession(to, onFailPath) {
  if (useUserStore().roles.length !== 0) return true
  isRelogin.show = true
  try {
    await useUserStore().getInfo()
    isRelogin.show = false
    try {
      const accessRoutes = await usePermissionStore().generateRoutes()
      accessRoutes.forEach(route => {
        if (!isHttp(route.path)) {
          router.addRoute(route)
        }
      })
    } catch (menuErr) {
      // /app constant routes are already registered; a menu fetch failure must not block the phone shell.
      if (!isMobilePath(to.path)) throw menuErr
    }
    return { ...to, replace: true }
  } catch (err) {
    isRelogin.show = false
    try {
      await useUserStore().logOut()
    } catch {
      // 忽略登出清理阶段的二次异常，确保路由跳转不中断
    }
    ElMessage.error(err?.message || (typeof err === 'string' && err) || '登录状态已失效，请重新登录')
    if (isMobilePath(to.path) && to.path !== '/app/login') {
      return { path: onFailPath, query: { redirect: to.fullPath } }
    }
    return { path: onFailPath }
  }
}

router.beforeEach(async (to) => {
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
