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
      <section v-if="active === 'events' && visited.events" class="events-panel">
        <div class="event-filters">
          <select v-model="eventMarket" @change="loadClusters"><option value="">全部市场</option><option value="US">美股</option><option value="HK">港股</option><option value="CN">A股</option></select>
          <select v-model="eventType" @change="loadClusters"><option value="">全部事件</option><option v-for="(label, key) in ABSA_EVENT_LABEL" :key="key" :value="key">{{ label }}</option></select>
          <label><input v-model="highRiskOnly" type="checkbox" @change="loadClusters">仅高危</label>
        </div>
        <p v-if="eventLoading && !clusters.length" class="event-empty">加载事件簇…</p>
        <div v-else-if="eventError && !clusters.length" class="event-empty">
          <p>{{ eventError }}</p>
          <button type="button" class="event-retry" @click="loadClusters">重试</button>
        </div>
        <p v-else-if="!clusters.length" class="event-empty">暂无 48 小时 ABSA 事件簇</p>
        <article v-for="row in clusters" :key="row.clusterId || row.id" class="event-card">
          <div class="event-card__title"><b>{{ row.repTitle || row.summary || '语义事件' }}</b><span v-if="row.hasHighRisk" class="risk">高危</span></div>
          <div class="event-card__meta">{{ eventLabel(row.eventType) }} · {{ row.repSource || '综合信源' }} · {{ row.sourceCount || 1 }} 源</div>
          <div class="event-card__meta">ABSA {{ row.absaStatus || '待验证' }} · {{ row.lifecycleStage ?? row.lifecycle ?? row.lifecycleStatus ?? '进行中' }} · {{ row.lastSeenAt || '--' }}</div>
          <div class="event-impacts"><button v-for="impact in (row.entityImpacts || []).slice(0, 5)" :key="impact.market + ':' + impact.symbol" type="button" @click="openSymbol(impact)">{{ impact.symbol }} · {{ impact.market || 'US' }}</button></div>
        </article>
      </section>
    </div>
  </div>
</template>

<script setup name="AppSentiment">
import DashboardPanel from '../components/sentiment/DashboardPanel.vue'
import NewsPanel from '../components/sentiment/NewsPanel.vue'
import AnalysisPanel from '../components/sentiment/AnalysisPanel.vue'
import { getAlgoEventClusters } from '../utils/phase4Api'
import { unwrapList } from '../utils/payload'
import { ABSA_EVENT_LABEL, eventLabel } from '../components/sentiment/direction'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const tabs = [
  { key: 'dashboard', label: '大盘' },
  { key: 'news', label: '资讯' },
  { key: 'analysis', label: '研判' },
  { key: 'events', label: '事件簇' }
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
  analysis: false,
  events: false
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
const eventMarket = ref('')
const eventType = ref('')
const highRiskOnly = ref(false)
const eventLoading = ref(false)
const eventError = ref('')
const clusters = ref([])
const clusterReq = useLatestRequest()
async function loadClusters() {
  const { signal, isLatest } = clusterReq.next()
  eventLoading.value = true
  eventError.value = ''
  try {
    clusters.value = unwrapList(await getAlgoEventClusters({ hours: 48, limit: 100, market: eventMarket.value || undefined, eventType: eventType.value || undefined, highRiskOnly: highRiskOnly.value || undefined }, { signal, silent: true }))
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    clusters.value = []
    eventError.value = e?.message || '事件簇加载失败，请重试'
  } finally {
    if (isLatest()) eventLoading.value = false
  }
}
onBeforeUnmount(() => clusterReq.cancel())
function openSymbol(row) {
  const symbol = row.symbol
  if (!symbol) return
  router.push({ path: `/app/symbol/${encodeURIComponent(symbol)}`, query: { market: row.market || 'US' } })
}
watch(active, (key) => { if (key === 'events' && !clusters.value.length) loadClusters() })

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
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 4px;
  padding: 8px 12px;
  background: rgba(245, 246, 248, 0.96);
  backdrop-filter: blur(8px);
  border-bottom: 1px solid #ececef;
}
.sent-tab {
  min-height: 40px;
  padding: 0 6px;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: #6b7280;
  font-size: 14px;
  font-weight: 600;
  white-space: nowrap;
  &.active {
    background: #111827;
    color: #fff;
  }
}
.sent-body {
  flex: 1;
  min-height: 0;
}
.events-panel { padding: 10px 12px 18px; }
.event-filters { display: grid; grid-template-columns: 1fr 1.4fr auto; gap: 6px; align-items: center; }
.event-filters select { min-width: 0; height: 40px; padding: 0 8px; border: 1px solid #e5e7eb; border-radius: 9px; background: #fff; }
.event-filters label { display: flex; align-items: center; gap: 4px; color: #6b7280; font-size: 11px; }
.event-empty { padding: 24px 8px; color: #8b8d98; text-align: center; font-size: 13px; }
.event-retry { margin-top: 8px; padding: 6px 14px; border: 1px solid #d1d5db; border-radius: 8px; background: #fff; color: #2563eb; font-size: 13px; }
.event-card { margin-top: 9px; padding: 12px; border: 1px solid #ececef; border-radius: 12px; background: #fff; }
.event-card__title { display: flex; align-items: flex-start; gap: 8px; justify-content: space-between; font-size: 14px; line-height: 1.45; }
.event-card__title b { min-width: 0; }
.event-card__meta { margin-top: 5px; color: #737783; font-size: 11px; }
.event-card .risk { flex: none; padding: 2px 7px; border-radius: 999px; background: #fee2e2; color: #b42318; }
.event-impacts { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 8px; }
.event-impacts button { min-height: 34px; padding: 0 9px; border: 1px solid #dbeafe; border-radius: 8px; background: #eff6ff; color: #1d4ed8; }
@media (max-width: 420px) {
  .sent-tabs { padding: 8px 8px; gap: 3px; }
  .sent-tab { font-size: 13px; padding: 0 4px; }
}
</style>
