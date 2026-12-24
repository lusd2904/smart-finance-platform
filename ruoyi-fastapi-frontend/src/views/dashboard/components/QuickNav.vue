<template>
  <div class="quick-nav">
    <div v-for="nav in navItems" :key="nav.path" class="nav-item" @click="go(nav.path)">
      <el-icon :size="16" class="nav-icon"><component :is="nav.icon" /></el-icon>
      <span class="nav-title">{{ nav.title }}</span>
    </div>
  </div>
</template>

<script setup name="DashQuickNav">
const router = useRouter()

const navItems = [
  { title: '交易终端', path: '/trade/terminal', icon: 'Monitor' },
  { title: '舆情大盘', path: '/sentiment/dashboard', icon: 'DataAnalysis' },
  { title: '资讯列表', path: '/sentiment/news', icon: 'Reading' },
  { title: '行情中心', path: '/market/heat', icon: 'TrendCharts' },
  { title: '资金与日历', path: '/market/flow', icon: 'Money' },
  { title: '行情台', path: '/market/board', icon: 'DataLine' },
  { title: '智能选股', path: '/market/recommendations', icon: 'Select' },
  { title: '推荐排行', path: '/market/ranking', icon: 'Histogram' },
  { title: '深度研究', path: '/market/research', icon: 'Reading' },
  { title: '因子分析', path: '/trade/research/factor', icon: 'DataAnalysis' },
  { title: '财经简报', path: '/market/finance-news', icon: 'Notebook' },
  { title: '量化策略', path: '/trade/strategy/strategy', icon: 'Cpu' },
  { title: '自选清单', path: '/market/watchlist', icon: 'Star' },
  { title: '市场分析', path: '/market/review', icon: 'Notebook' },
  { title: '自动分析', path: '/analysis/jobs', icon: 'Clock' }
]

function go(path) {
  router.push(path).catch(() => {})
}
</script>

<style scoped lang="scss">
.quick-nav {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.nav-item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 8px 14px;
  border-radius: 999px;
  background: var(--surface-card, #fff);
  border: 1px solid var(--border-soft, #eef2ff);
  cursor: pointer;
  transition: all 0.15s ease;

  &:hover {
    background: var(--surface-hover, #eef2ff);
    transform: translateY(-1px);
  }

  .nav-icon {
    color: var(--el-color-primary);
  }
}

.nav-title {
  font-size: 13px;
  color: var(--text-emphasis, #0f172a);
}

/* 手机端：4 列宫格，图标在上，点击区域更大 */
@media (max-width: 767.98px) {
  .quick-nav {
    display: grid;
    grid-template-columns: repeat(4, 1fr);
    gap: 6px;
  }
  .nav-item {
    flex-direction: column;
    justify-content: center;
    gap: 4px;
    min-height: 58px;
    padding: 8px 2px;
    border-radius: 12px;
    border-color: transparent;
    background: var(--surface-hover, #f5f7ff);
    &:hover { transform: none; }
  }
  .nav-icon { font-size: 20px !important; }
  .nav-title { font-size: 12px; white-space: nowrap; }
}
</style>
