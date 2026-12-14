/** Independent phone App route tree at /app. */

export const appRoutes = [
  {
    path: '/app/login',
    name: 'AppLogin',
    component: () => import('@/app/views/Login.vue'),
    hidden: true,
    meta: { title: '登录', mobile: true, app: true }
  },
  {
    path: '/app',
    component: () => import('@/app/components/AppShell.vue'),
    hidden: true,
    meta: { mobile: true, app: true },
    children: [
      {
        path: '',
        name: 'AppHeat',
        component: () => import('@/app/views/Heat.vue'),
        meta: { title: '热度', tab: 'heat', mobile: true, app: true }
      },
      {
        path: 'heat',
        redirect: '/app'
      },
      {
        path: 'picks',
        name: 'AppPicks',
        component: () => import('@/app/views/Picks.vue'),
        meta: { title: '选股', tab: 'picks', mobile: true, app: true }
      },
      {
        path: 'ranking',
        name: 'AppRanking',
        component: () => import('@/app/views/Ranking.vue'),
        meta: { title: '推荐排行', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'research',
        name: 'AppResearch',
        component: () => import('@/app/views/Research.vue'),
        meta: { title: '研究', tab: 'research', mobile: true, app: true }
      },
      {
        path: 'sentiment',
        name: 'AppSentiment',
        component: () => import('@/app/views/Sentiment.vue'),
        meta: { title: '舆情', tab: 'sentiment', mobile: true, app: true }
      },
      {
        path: 'me',
        name: 'AppMe',
        component: () => import('@/app/views/Me.vue'),
        meta: { title: '我的', tab: 'me', mobile: true, app: true }
      },
      {
        path: 'sentiment/news/:id',
        name: 'AppSentimentNewsDetail',
        component: () => import('@/app/views/SentimentNewsDetail.vue'),
        meta: { title: '资讯', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'sentiment/analysis/:id',
        name: 'AppSentimentAnalysisDetail',
        component: () => import('@/app/views/SentimentAnalysisDetail.vue'),
        meta: { title: '研判详情', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'watch/search',
        name: 'AppWatchSearch',
        component: () => import('@/app/views/WatchSearch.vue'),
        meta: { title: '搜索', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'watch/add',
        name: 'AppWatchAdd',
        component: () => import('@/app/views/WatchAdd.vue'),
        meta: { title: '加入自选', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'research/:symbol',
        name: 'AppResearchReport',
        component: () => import('@/app/views/ResearchReport.vue'),
        meta: { title: '研究报告', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'signals',
        name: 'AppSignals',
        component: () => import('@/app/views/Signals.vue'),
        meta: { title: '信号', hideTab: true, mobile: true, app: true }
      },
      {
        path: 'symbol/:code',
        name: 'AppSymbol',
        component: () => import('@/app/views/Symbol.vue'),
        meta: { title: '标的', hideTab: true, mobile: true, app: true }
      }
    ]
  }
]
