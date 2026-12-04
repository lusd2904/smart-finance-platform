<template>
  <div class="m-page sg">
    <PageBar fallback="/app/picks">信号</PageBar>
    <div class="m-underline-tabs">
      <button v-for="t in tabs" :key="t.key" type="button" :class="{ 'is-on': tab === t.key }" @click="tab = t.key">{{ t.label }}</button>
    </div>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <template v-if="tab === 'bt'">
        <div class="m-chip-row">
          <button v-for="h in [1, 5, 20]" :key="h" type="button" class="m-chip" :class="{ 'is-on': horizon === h }" @click="horizon = h">{{ h }}日</button>
        </div>
        <div v-for="g in btGroups" :key="g.ver" class="sg__grp">
          <div class="sg__h">{{ g.ver.startsWith('v2-') ? `新版 (${g.ver})` : (g.ver === 'v2' ? '新版 10-28 起' : `旧版 (${g.ver})`) }}</div>
          <div v-for="r in g.rows" :key="r.market + r.recommendation" class="sg__row">
            <span class="l">{{ mk(r.market) }} {{ r.recommendation }}</span>
            <span class="m-num">{{ r.n }}只</span>
            <span class="m-num">命中 {{ pct0(r.hitRate) }}</span>
            <span v-if="r.profitLossRatio != null" class="m-num sub1">比 {{ fx(r.profitLossRatio, 1) }}</span>
            <span class="m-num" :class="tone(r.avgExcess ?? r.avgRet)">{{ sp(r.avgExcess ?? r.avgRet) }}</span>
          </div>
        </div>
      </template>
      <template v-else-if="tab === 'ev'">
        <div v-for="r in events" :key="r.symbol + r.day" class="sg__row sg__row--2" @click="open(r)">
          <div class="top"><span class="l">{{ r.name }}</span><span class="m-num">{{ r.newsCount }}条 · {{ r.ratio }}×</span></div>
          <div class="sub">{{ r.day.slice(5) }} · {{ r.sampleTitle }}</div>
        </div>
      </template>
      <template v-else-if="tab === 'an'">
        <div v-for="r in anomalies" :key="r.market + r.symbol" class="sg__row" @click="open(r)">
          <span class="l">{{ r.name }}</span>
          <span class="m-num">量比 {{ fx(r.volumeRatio, 1) }}</span>
          <span class="m-num" :class="tone(r.changePct)">{{ sp(r.changePct) }}</span>
        </div>
      </template>
      <template v-else>
        <div v-for="r in ratings" :key="r.symbol + r.versionNo" class="sg__row" @click="openResearch(r)">
          <span class="l">{{ r.symbol }}</span>
          <span class="sub1">{{ r.oldRating }} → {{ r.newRating }}</span>
          <span class="m-num" :class="r.direction === 'up' ? 'm-up' : 'm-down'">{{ r.direction === 'up' ? '↑' : '↓' }}</span>
          <span class="m-num tm">{{ (r.changeTime || '').slice(5, 10) }}</span>
        </div>
      </template>
      <EmptyState v-if="!loading && !currentCount" message="暂无数据" retry @retry="load" />
      <Skeleton v-if="loading && !currentCount" :rows="6" />
    </PullRefresh>
  </div>
</template>

<script setup name="AppSignals">
import PageBar from '../components/PageBar.vue'
import PullRefresh from '@/app/components/PullRefresh.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { getAlgoBacktest, getAlgoEvents, getAlgoHeatAnomaly, getAlgoRatingChanges } from '@/api/market'
import { unwrapList } from '@/app/utils/payload'

const route = useRoute()
const router = useRouter()
const tabs = [
  { key: 'bt', label: '回测' },
  { key: 'ev', label: '事件' },
  { key: 'an', label: '异动' },
  { key: 'rt', label: '评级' }
]
const tab = ref(tabs.some((t) => t.key === route.query.tab) ? route.query.tab : 'bt')
const horizon = ref(1)
const backtest = ref([])
const events = ref([])
const anomalies = ref([])
const ratings = ref([])
const loading = ref(false)
const refreshing = ref(false)

const mk = (m) => ({ US: '美', HK: '港', CN: 'A', 全部: '全部' }[m] || m)
const fx = (v, d = 2) => (v == null || v === '' ? '--' : Number(v).toFixed(d))
const sp = (v) => (v == null || v === '' ? '--' : (Number(v) > 0 ? '+' : '') + Number(v).toFixed(2) + '%')
const pct0 = (v) => (v == null ? '--' : Math.round(Number(v)) + '%')
const tone = (v) => (v == null ? '' : Number(v) > 0 ? 'm-up' : Number(v) < 0 ? 'm-down' : '')

function btVersionOrder(ver) {
  const s = String(ver || 'v1')
  const m = /^v2-m(\d+)$/.exec(s)
  if (m) return [3, Number(m[1])]
  if (s === 'v2') return [2, 0]
  if (s === 'v1') return [0, 0]
  return [1, 0]
}

const btGroups = computed(() => {
  const rows = backtest.value.filter((r) => Number(r.horizon) === horizon.value && r.market !== '全部')
  const vers = [...new Set(rows.map((r) => String(r.version || 'v1')))].sort((a, b) => {
    const [pa0, pa1] = btVersionOrder(a)
    const [pb0, pb1] = btVersionOrder(b)
    return pb0 - pa0 || pb1 - pa1
  })
  return vers
    .map((ver) => ({ ver, rows: rows.filter((r) => String(r.version || 'v1') === ver) }))
    .filter((g) => g.rows.length)
})
const currentCount = computed(() => ({ bt: btGroups.value.length, ev: events.value.length, an: anomalies.value.length, rt: ratings.value.length }[tab.value]))

function open(r) {
  if (!r.symbol) return
  router.push({ path: `/app/symbol/${encodeURIComponent(r.symbol)}`, query: { market: r.market || 'US' } })
}
function openResearch(r) {
  router.push({ path: `/app/research/${encodeURIComponent(r.symbol)}` })
}

async function load() {
  loading.value = true
  const [a, b, c, d] = await Promise.allSettled([getAlgoBacktest(), getAlgoEvents(), getAlgoHeatAnomaly(), getAlgoRatingChanges()])
  const pick = (x) => (x.status === 'fulfilled' ? unwrapList(x.value) : [])
  backtest.value = pick(a)
  events.value = pick(b)
  anomalies.value = pick(c)
  ratings.value = pick(d)
  loading.value = false
  refreshing.value = false
}
async function refresh() {
  refreshing.value = true
  await load()
}
onMounted(load)
</script>

<style scoped>
.sg__grp { margin-bottom: 8px; }
.sg__h { padding: 10px 16px 4px; font-size: 12px; color: var(--m-muted); }
.sg__row { display: flex; align-items: center; gap: 10px; padding: 12px 16px; background: var(--m-card); border-bottom: 1px solid var(--m-line); font-size: 14px; }
.sg__row .l { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sg__row .sub1 { color: var(--m-muted); font-size: 13px; }
.sg__row .tm { color: var(--m-muted); font-size: 12px; }
.sg__row--2 { display: block; }
.sg__row--2 .top { display: flex; gap: 10px; }
.sg__row--2 .sub { margin-top: 4px; color: var(--m-muted); font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.m-chip-row { padding: 10px 16px 0; }
</style>
