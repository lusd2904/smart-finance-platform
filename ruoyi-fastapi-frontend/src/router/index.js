import { createWebHistory, createRouter } from 'vue-router'
/* Layout */
import Layout from '@/layout'
import { appRoutes } from '@/app/routes'

/**
 * Note: 路由配置项
 *
 * hidden: true                     // 当设置 true 的时候该路由不会再侧边栏出现 如401，login等页面，或者如一些编辑页面/edit/1
 * alwaysShow: true                 // 当你一个路由下面的 children 声明的路由大于1个时，自动会变成嵌套的模式--如组件页面
 *                                  // 只有一个时，会将那个子路由当做根路由显示在侧边栏--如引导页面
 *                                  // 若你想不管路由下面的 children 声明的个数都显示你的根路由
 *                                  // 你可以设置 alwaysShow: true，这样它就会忽略之前定义的规则，一直显示根路由
 * redirect: noRedirect             // 当设置 noRedirect 的时候该路由在面包屑导航中不可被点击
 * name:'router-name'               // 设定路由的名字，一定要填写不然使用<keep-alive>时会出现各种问题
 * query: '{"id": 1, "name": "ry"}' // 访问路由的默认传递参数
 * roles: ['admin', 'common']       // 访问路由的角色权限
 * permissions: ['a:a:a', 'b:b:b']  // 访问路由的菜单权限
 * meta : {
    noCache: true                   // 如果设置为true，则不会被 <keep-alive> 缓存(默认 false)
    title: 'title'                  // 设置该路由在侧边栏和面包屑中展示的名字
    icon: 'svg-name'                // 设置该路由的图标，对应路径src/assets/icons/svg
    breadcrumb: false               // 如果设置为false，则不会在breadcrumb面包屑中显示
    activeMenu: '/system/user'      // 当路由设置了该属性，则会高亮相对应的侧边栏。
  }
 */

function redirectWithQuery(targetPath) {
  return (to) => (to.query && Object.keys(to.query).length ? { path: targetPath, query: to.query } : targetPath)
}

// 公共路由
export const constantRoutes = [
  // Independent phone App tree. Registered first so /app/* never hits the PC catch-all.
  ...appRoutes,
  // Legacy /m/* bookmarks smoothly redirect to /app/* instead of 404.
  {
    path: '/m/login',
    redirect: redirectWithQuery('/app/login'),
    hidden: true
  },
  {
    path: '/m',
    redirect: redirectWithQuery('/app'),
    hidden: true
  },
  {
    path: '/m/:pathMatch(.*)*',
    redirect: redirectWithQuery('/app'),
    hidden: true
  },
  // Legacy /quant/* & /trade/risk bookmarks redirect to current /trade/* or /market/* paths preserving query.
  {
    path: '/quant/scan-result',
    redirect: redirectWithQuery('/trade/research/scan-result'),
    hidden: true
  },
  {
    path: '/quant/factor',
    redirect: redirectWithQuery('/trade/research/factor'),
    hidden: true
  },
  {
    path: '/quant/longbridge',
    redirect: redirectWithQuery('/trade/account/longbridge'),
    hidden: true
  },
  {
    path: '/quant/strategy',
    redirect: redirectWithQuery('/trade/strategy/strategy'),
    hidden: true
  },
  {
    path: '/quant/risk',
    redirect: redirectWithQuery('/trade/strategy/risk'),
    hidden: true
  },
  {
    path: '/quant/watchlist',
    redirect: redirectWithQuery('/market/watchlist'),
    hidden: true
  },
  {
    path: '/quant/alpha-snapshot',
    redirect: redirectWithQuery('/trade/research/alpha-snapshot'),
    hidden: true
  },
  {
    path: '/quant/strategy-config',
    redirect: redirectWithQuery('/trade/strategy/strategy-config'),
    hidden: true
  },
  {
    path: '/quant/daily-list',
    redirect: redirectWithQuery('/trade/strategy/daily-list'),
    hidden: true
  },
  {
    path: '/trade/risk',
    redirect: redirectWithQuery('/trade/account/risk'),
    hidden: true
  },
  {
    path: '/redirect',
    component: Layout,
    hidden: true,
    children: [
      {
        path: '/redirect/:path(.*)',
        component: () => import('@/views/redirect/index.vue')
      }
    ]
  },
  {
    path: '/login',
    component: () => import('@/views/login'),
    hidden: true
  },
  {
    path: '/register',
    component: () => import('@/views/register'),
    hidden: true
  },
  {
    path: '/portal',
    component: () => import('@/views/portal/index.vue'),
    hidden: true
  },
  {
    path: '/trade/backtest',
    redirect: to => (to.query && Object.keys(to.query).length ? { path: '/trade/notify/backtest', query: to.query } : '/trade/notify/backtest'),
    hidden: true
  },
  {
    path: '/trade',
    component: Layout,
    hidden: true,
    children: [
      {
        path: 'terminal',
        component: () => import('@/views/market/terminal/index.vue'),
        name: 'TradeTerminalDirect',
        meta: { title: '行情交易', activeMenu: '/trade/terminal' }
      }
    ]
  },
  {
    path: '/market',
    component: Layout,
    hidden: true,
    children: [
      {
        path: 'symbol',
        component: () => import('@/views/market/symbol/index.vue'),
        name: 'MarketSymbolDirect',
        meta: { title: '标的详情', activeMenu: '/market/board' }
      },
      {
        path: 'kline',
        component: () => import('@/views/market/kline/index.vue'),
        name: 'MarketKlineDirect',
        meta: { title: '行情K线', activeMenu: '/market/board' }
      },
      {
        path: 'research',
        component: () => import('@/views/market/research/index.vue'),
        name: 'MarketResearchDirect',
        meta: { title: '美股研究', activeMenu: '/market/research' }
      },
      {
        path: 'tradingview',
        component: () => import('@/views/market/tradingview/index.vue'),
        name: 'MarketTradingviewDirect',
        meta: { title: '高级图表', activeMenu: '/market/board' }
      },
      {
        path: 'terminal',
        component: () => import('@/views/market/terminal/index.vue'),
        name: 'MarketTerminalDirect',
        meta: { title: '行情交易', activeMenu: '/trade/terminal' }
      }
    ]
  },
  {
    path: "/:pathMatch(.*)*",
    component: () => import('@/views/error/404'),
    hidden: true
  },
  {
    path: '/401',
    component: () => import('@/views/error/401'),
    hidden: true
  },
  {
    path: '',
    component: Layout,
    redirect: '/portal',
    children: [
      {
        path: '/index',
        component: () => import('@/views/dashboard/index'),
        name: 'Index',
        meta: { title: '工作台', icon: 'dashboard', affix: true }
      }
    ]
  },
  {
    path: '/user',
    component: Layout,
    hidden: true,
    redirect: 'noredirect',
    children: [
      {
        path: 'profile/:activeTab?',
        component: () => import('@/views/system/user/profile/index'),
        name: 'Profile',
        meta: { title: '个人中心', icon: 'user' }
      }
    ]
  }
]

// 动态路由，基于用户权限动态去加载
export const dynamicRoutes = [
  {
    path: '/system/user-auth',
    component: Layout,
    hidden: true,
    permissions: ['system:user:edit'],
    children: [
      {
        path: 'role/:userId(\\d+)',
        component: () => import('@/views/system/user/authRole'),
        name: 'AuthRole',
        meta: { title: '分配角色', activeMenu: '/system/user' }
      }
    ]
  },
  {
    path: '/system/role-auth',
    component: Layout,
    hidden: true,
    permissions: ['system:role:edit'],
    children: [
      {
        path: 'user/:roleId(\\d+)',
        component: () => import('@/views/system/role/authUser'),
        name: 'AuthUser',
        meta: { title: '分配用户', activeMenu: '/system/role' }
      }
    ]
  },
]

const router = createRouter({
  history: createWebHistory(),
  routes: constantRoutes,
  scrollBehavior(to, from, savedPosition) {
    if (savedPosition) {
      return savedPosition
    }
    return { top: 0 }
  },
});

export default router;
