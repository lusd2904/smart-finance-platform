<template>
  <div class="sent-page">
    <header class="sent-tabs" role="tablist">
      <button
        v-for="t in tabs"
        :key="t.key"
        type="button"
        role="tab"
        class="sent-tab"
        :class="{ active: active === t.key }"
        :aria-selected="active === t.key"
        @click="switchTab(t.key)"
      >{{ t.label }}</button>
    </header>
    <div class="sent-body">
      <DashboardPanel v-show="active === 'dashboard'" v-if="visited.dashboard" />
      <NewsPanel v-show="active === 'news'" v-if="visited.news" />
      <AnalysisPanel v-show="active === 'analysis'" v-if="visited.analysis" />
    </div>
  </div>
</template>

<script setup name="AppSentiment">
import DashboardPanel from '../components/sentiment/DashboardPanel.vue'
import NewsPanel from '../components/sentiment/NewsPanel.vue'
import AnalysisPanel from '../components/sentiment/AnalysisPanel.vue'

const tabs = [
  { key: 'dashboard', label: '大盘' },
  { key: 'news', label: '资讯' },
  { key: 'analysis', label: '研判' }
]

const route = useRoute()
const router = useRouter()

function tabFromQuery() {
  const q = String(route.query.tab || '').toLowerCase()
  if (tabs.some((t) => t.key === q)) return q
  return 'dashboard'
}

const active = ref(tabFromQuery())
const visited = reactive({
  dashboard: false,
  news: false,
  analysis: false
})
visited[active.value] = true

function switchTab(key) {
  if (!tabs.some((t) => t.key === key)) return
  active.value = key
  visited[key] = true
  if (String(route.query.tab || '') !== key) {
    router.replace({ path: route.path, query: { ...route.query, tab: key } })
  }
}

watch(
  () => route.query.tab,
  () => {
    const next = tabFromQuery()
    if (next !== active.value) {
      active.value = next
      visited[next] = true
    }
  }
)
</script>

<style scoped lang="scss">
.sent-page {
  display: flex;
  flex-direction: column;
  min-height: 100%;
  background: #f5f6f8;
}
.sent-tabs {
  position: sticky;
  top: var(--sat);
  z-index: 5;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 4px;
  padding: 8px 12px;
  background: rgba(245, 246, 248, 0.96);
  backdrop-filter: blur(8px);
  border-bottom: 1px solid #ececef;
}
.sent-tab {
  min-height: 40px;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: #6b7280;
  font-size: 14px;
  font-weight: 600;
  &.active {
    background: #111827;
    color: #fff;
  }
}
.sent-body {
  flex: 1;
  min-height: 0;
}
</style>
