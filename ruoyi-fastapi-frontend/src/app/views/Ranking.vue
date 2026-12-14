<template>
  <div class="a-page a-ranking">
    <header class="a-top a-ranking__top">
      <button class="a-ranking__back" type="button" aria-label="返回" @click="router.back()">‹</button>
      <b>推荐排行</b>
    </header>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <div class="m-chip-row">
        <button v-for="item in markets" :key="item.key" type="button" class="m-chip" :class="{ 'is-on': market === item.key }" @click="selectMarket(item.key)">{{ item.label }}</button>
      </div>
      <div class="m-chip-row">
        <button v-for="item in periods" :key="item.days" type="button" class="m-chip" :class="{ 'is-on': days === item.days }" @click="selectDays(item.days)">{{ item.label }}</button>
      </div>
      <section v-if="summary" class="a-ranking__summary">
        <div><b>{{ summary.count ?? rows.length }}</b><span>标的</span></div>
        <div><b>{{ summary.totalPicks ?? '--' }}</b><span>推荐总次数</span></div>
        <div><b :class="tone(summary.avgReturn)">{{ pct(summary.avgReturn) }}</b><span>平均收益</span></div>
        <div><b>{{ percent(summary.winRate) }}</b><span>胜率</span></div>
        <div><b :class="tone(summary.avgExcess)">{{ pct(summary.avgExcess) }}</b><span>平均超额</span></div>
        <div><b>{{ percent(summary.excessWinRate) }}</b><span>跑赢指数</span></div>
      </section>
      <EmptyState v-if="error && !rows.length" :message="error" retry @retry="load" />
      <EmptyState v-else-if="!loading && !rows.length" message="暂无排行数据" retry @retry="load" />
      <article v-for="(row, index) in rows" :key="row.symbol + (row.market || '')" class="a-ranking__card" @click="openSymbol(row)">
        <div class="a-ranking__head"><div><b>{{ row.symbol }}</b><span>{{ row.name || '' }}</span></div><span class="a-ranking__market">{{ marketName(row.market) }}</span></div>
        <div class="a-ranking__meta">首次推荐 {{ row.firstTradeDate || row.tradeDate || '--' }} · {{ row.pickCount || 1 }} 次推荐</div>
        <div class="a-ranking__metrics">
          <div><small>涨跌幅</small><b :class="tone(row.returnPct)">{{ pct(row.returnPct) }}</b></div>
          <div><small>超额收益</small><b :class="tone(row.excessPct)">{{ pct(row.excessPct) }}</b></div>
          <div><small>排名</small><b>#{{ row.rank || index + 1 }}</b></div>
        </div>
      </article>
      <Skeleton v-if="loading && !rows.length" :rows="5" />
    </PullRefresh>
  </div>
</template>

<script setup name="AppRanking">
import { getStockPickRanking } from '@/api/market'
import PullRefresh from '@/app/components/PullRefresh.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { unwrapData } from '@/app/utils/payload'

const router = useRouter()
const markets = [{ key: '', label: '全部' }, { key: 'US', label: '美' }, { key: 'HK', label: '港' }, { key: 'CN', label: 'A' }]
const periods = [{ days: 7, label: '近 7 天' }, { days: 30, label: '近 30 天' }, { days: 90, label: '近 90 天' }, { days: 0, label: '全部' }]
const market = ref('')
const days = ref(30)
const rows = ref([])
const summary = ref(null)
const loading = ref(false)
const refreshing = ref(false)
const error = ref('')

function num(value) { return value == null || value === '' || Number.isNaN(Number(value)) ? null : Number(value) }
function pct(value) { const n = num(value); return n == null ? '--' : (n > 0 ? '+' : '') + n.toFixed(2) + '%' }
function percent(value) { const n = num(value); return n == null ? '--' : Math.round(n) + '%' }
function tone(value) { const n = num(value); return n == null || !n ? '' : n > 0 ? 'm-up' : 'm-down' }
function marketName(value) { return ({ US: '美股', HK: '港股', CN: 'A股' })[value] || value || '—' }
function openSymbol(row) { router.push({ path: '/app/symbol/' + encodeURIComponent(row.symbol), query: { market: row.market || 'US' } }) }
function selectMarket(value) { if (market.value !== value) { market.value = value; load() } }
function selectDays(value) { if (days.value !== value) { days.value = value; load() } }

let loadSequence = 0
async function load() {
  const current = ++loadSequence
  loading.value = true
  error.value = ''
  try {
    const data = unwrapData(await getStockPickRanking({ market: market.value || undefined, days: days.value }))
    if (current !== loadSequence) return
    rows.value = Array.isArray(data.items) ? data.items : []
    summary.value = data.summary || null
  } catch (e) {
    if (current !== loadSequence) return
    error.value = e?.message || '加载失败，请重试'
    rows.value = []
    summary.value = null
  } finally {
    if (current === loadSequence) {
      loading.value = false
      refreshing.value = false
    }
  }
}
async function refresh() { refreshing.value = true; await load() }
onMounted(load)
</script>

<style scoped>
.a-ranking__top { display: flex; align-items: center; gap: 8px; padding: 0 12px; }
.a-ranking__back { border: 0; background: none; font-size: 28px; color: #111827; }
.a-ranking__summary { display: grid; grid-template-columns: repeat(3, 1fr); gap: 12px 6px; margin: 8px 12px; padding: 14px; background: #fff; border: 1px solid #ececef; border-radius: 14px; }
.a-ranking__summary div, .a-ranking__metrics div { display: flex; flex-direction: column; gap: 3px; }
.a-ranking__summary b { font-size: 15px; }
.a-ranking__summary span, .a-ranking__metrics small { color: #8b8d98; font-size: 11px; }
.a-ranking__card { margin: 10px 12px; padding: 14px; background: #fff; border: 1px solid #ececef; border-radius: 14px; }
.a-ranking__head { display: flex; justify-content: space-between; align-items: center; }
.a-ranking__head div { display: flex; gap: 8px; align-items: baseline; }
.a-ranking__head span, .a-ranking__meta { color: #737783; font-size: 12px; }
.a-ranking__market { padding: 3px 7px; border-radius: 8px; background: #f3f4f6; }
.a-ranking__meta { margin-top: 6px; }
.a-ranking__metrics { display: grid; grid-template-columns: repeat(3, 1fr); gap: 8px; margin-top: 12px; }
.a-ranking__metrics b { font-size: 14px; }
.m-up { color: #e5484d; }
.m-down { color: #16a34a; }
</style>
