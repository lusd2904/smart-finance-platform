import { defineComponent, h, markRaw } from 'vue'
import auth from '@/plugins/auth'
import router, { constantRoutes, dynamicRoutes } from '@/router'
import { getRouters } from '@/api/menu'
import Layout from '@/layout/index'
import ParentView from '@/components/ParentView'
import InnerLink from '@/layout/components/InnerLink'
import { getNormalPath } from '@/utils/ruoyi'

// 行情中心隐藏页仍可从列表点入，侧栏高亮对应入口
const HIDDEN_PAGE_ACTIVE_MENU = {
  '/market/kline': '/market/board',
  '/market/symbol': '/market/board',
  '/market/tradingview': '/market/board',
  '/market/terminal': '/trade/terminal',
  '/trade/trading': '/trade/terminal',
  '/trade/desk': '/trade/terminal',
  '/market/stock-pool': '/market/board',
  '/market/dashboard': '/market/heat',
  '/market/coverage': '/market/board'
}

// 匹配views里面所有的.vue文件
const modules = import.meta.glob('./../../views/**/*.vue')
const wrappedViewCache = new Map()

function buildRoutesFromPayload(store, rawData) {
  const sdata = JSON.parse(JSON.stringify(rawData))
  const rdata = JSON.parse(JSON.stringify(rawData))
  const defaultData = JSON.parse(JSON.stringify(rawData))
  const sidebarRoutes = filterAsyncRouter(sdata)
  const rewriteRoutes = filterAsyncRouter(rdata, false, true)
  const defaultRoutes = filterAsyncRouter(defaultData)
  applyHiddenPageActiveMenu(rewriteRoutes)
  applyHiddenPageActiveMenu(sidebarRoutes)
  applyHiddenPageActiveMenu(defaultRoutes)
  const asyncRoutes = filterDynamicRoutes(dynamicRoutes)
  asyncRoutes.forEach(route => { router.addRoute(route) })
  store.setRoutes(rewriteRoutes)
  store.setSidebarRouters(constantRoutes.concat(sidebarRoutes))
  store.setDefaultRoutes(sidebarRoutes)
  store.setTopbarRoutes(defaultRoutes)
  return rewriteRoutes
}

const usePermissionStore = defineStore(
  'permission',
  {
    state: () => ({
      routes: [],
      addRoutes: [],
      defaultRoutes: [],
      topbarRouters: [],
      sidebarRouters: []
    }),
    actions: {
      setRoutes(routes) {
        this.addRoutes = routes
        this.routes = constantRoutes.concat(routes)
      },
      setDefaultRoutes(routes) {
        this.defaultRoutes = constantRoutes.concat(routes)
      },
      setTopbarRoutes(routes) {
        this.topbarRouters = routes
      },
      setSidebarRouters(routes) {
        this.sidebarRouters = routes
      },
      generateRoutes(_roles, prefetchedRes = null) {
        return new Promise((resolve, reject) => {
          const source = prefetchedRes ? Promise.resolve(prefetchedRes) : getRouters()
          source.then(res => {
            const rewriteRoutes = buildRoutesFromPayload(this, res?.data || [])
            resolve(rewriteRoutes)
          }).catch(error => {
            reject(error)
          })
        })
      }
    }
  })

// 遍历后台传来的路由字符串，转换为组件对象
export function filterAsyncRouter(asyncRouterMap, _lastRouter = false, type = false, viewLoader = loadView) {
  return asyncRouterMap.filter(route => {
    if (type && route.children) {
      route.children = filterChildren(route.children)
    }
    if (route.component) {
      // Layout ParentView 组件特殊处理
      if (route.component === 'Layout') {
        route.component = Layout
      } else if (route.component === 'ParentView') {
        route.component = ParentView
      } else if (route.component === 'InnerLink') {
        route.component = InnerLink
      } else {
        route.component = viewLoader(route.component, route.name)
      }
    }
    if (route.children != null && route.children && route.children.length) {
      route.children = filterAsyncRouter(route.children, route, type, viewLoader)
    } else {
      delete route['children']
      delete route['redirect']
    }
    return true
  })
}

function applyHiddenPageActiveMenu(routes, parentPath = '') {
  (routes || []).forEach(route => {
    const full = getNormalPath((parentPath || '') + '/' + (route.path || ''))
    if (HIDDEN_PAGE_ACTIVE_MENU[full] && route.meta) {
      route.meta.activeMenu = HIDDEN_PAGE_ACTIVE_MENU[full]
    }
    if (route.children && route.children.length) {
      applyHiddenPageActiveMenu(route.children, full)
    }
  })
}

function filterChildren(childrenMap, lastRouter = false) {
  var children = []
  childrenMap.forEach(el => {
    el.path = lastRouter ? lastRouter.path + '/' + el.path : el.path
    if (el.children && el.children.length && el.component === 'ParentView') {
      children = children.concat(filterChildren(el.children, el))
    } else {
      children.push(el)
    }
  })
  return children
}

// 动态路由遍历，验证是否具备权限
export function filterDynamicRoutes(routes) {
  const res = []
  routes.forEach(route => {
    if (route.permissions) {
      if (auth.hasPermiOr(route.permissions)) {
        res.push(route)
      }
    } else if (route.roles) {
      if (auth.hasRoleOr(route.roles)) {
        res.push(route)
      }
    }
  })
  return res
}

/**
 * 按 (view, routeName) 对齐视图组件名称，确保 tagsView <keep-alive :include> 与 route.name 严格匹配。
 * - 若原组件 name 已与 routeName 一致（或未指定 routeName），直接复用原组件；
 * - 否则生成并缓存带 name: routeName 的轻量包装组件（含共享同一 SFC 如 guide/index.vue 的多路由场景）。
 */
export function wrapViewComponent(resolvedModule, view, routeName, cache = wrappedViewCache) {
  const comp = resolvedModule?.default || resolvedModule
  if (!comp) return comp
  const normalizedName = typeof routeName === 'string' ? routeName.trim() : ''
  const existingName = comp.name || comp.__name || ''
  if (!normalizedName || existingName === normalizedName) {
    return comp
  }
  const cacheKey = `${view}::${normalizedName}`
  if (cache.has(cacheKey)) {
    return cache.get(cacheKey)
  }
  const wrapped = markRaw(defineComponent({
    name: normalizedName,
    inheritAttrs: false,
    setup(_props, { attrs, slots }) {
      return () => h(comp, attrs, slots)
    }
  }))
  cache.set(cacheKey, wrapped)
  return wrapped
}

export function createViewLoader(moduleMap, fallbackLoader, cache = wrappedViewCache) {
  return (view, routeName) => {
    let rawLoader
    for (const path in moduleMap) {
      const idx = path.indexOf('views/')
      if (idx < 0) continue
      const dir = path.slice(idx + 'views/'.length).replace(/\.vue$/, '')
      if (dir === view) {
        rawLoader = moduleMap[path]
        break
      }
    }
    if (!rawLoader) {
      console.error('[loadView] 未找到视图组件:', view)
      return fallbackLoader
    }
    return () => Promise.resolve(rawLoader()).then((mod) => wrapViewComponent(mod, view, routeName, cache))
  }
}

export const loadView = createViewLoader(
  modules,
  () => import('@/views/error/404.vue'),
  wrappedViewCache
)

export default usePermissionStore
