<template>
  <div class="m-page">
    <header class="a-top">
        <router-link class="a-picks__ranking" to="/app/ranking">推荐排行 ›</router-link>
        <div class="m-chip-row">
          <button v-for="m in markets" :key="m.key" type="button" class="m-chip" :class="{ 'is-on': market === m.key }" @click="switchMarket(m.key)">{{ m.label }}</button>
        </div>
    </header>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <div v-if="regimeRuns.length" class="a-picks__regime">
        <div v-for="run in regimeRuns" :key="run.market" class="a-picks__regime-row">
          <span>{{ marketName(run.market) }} · {{ run.regimeLabel }}</span>
          <b>仓位上限 {{ run.exposureMultiplier == null ? '--' : Math.round(run.exposureMultiplier * 100) + '%' }}</b>
        </div>
      </div>
      <div class="a-picks__health">
        <label>历史交易日<select v-model="selectedDate" @change="load(); loadHealth()"><option value="">最新</option><option v-for="d in dates" :key="d.tradeDate" :value="d.tradeDate">{{ d.tradeDate }}</option></select></label>
        <span>换手率 <b>{{ fmtPctValue(health.turnoverRate) }}</b></span><span>续持数 <b>{{ health.retainedCount ?? '--' }}</b></span>
        <span>CVaR95 <b>{{ fmtPctValue(health.avgCvar95 ?? health.cvar95) }}</b></span><span>辩论 ΔAlpha <b>{{ fmtPctPoints(debateDelta) }}</b></span>
      </div>
      <section v-if="highImpactMacro.length || macroDefenseActive" class="p5-alert"><b>宏观事件防御提示{{ macroDefenseActive ? ' · 防御已启用' : '' }}</b><span v-for="event in highImpactMacro.slice(0, 2)" :key="event.id || event.eventId || event.title">{{ event.title || event.name || event.event || '高影响宏观事件' }} · {{ event.eventDate || event.event_date || event.eventTime || event.time || event.date || '' }} · {{ event.impactLevel || event.impact_level || '--' }}</span></section>
      <section v-if="triggeredFalsifications.length" class="p5-falsification"><b>逻辑证伪提醒</b><span v-for="item in triggeredFalsifications.slice(0, 3)" :key="item.id || item.symbol + item.rule">{{ item.name || item.symbol || '选股逻辑' }} · {{ item.message || item.reason || item.rule || '触发预警' }}</span></section>
      <div v-if="tradeDate || btLine" class="m-date">
        <span>{{ tradeDate }}</span>
        <router-link v-if="btLine" class="bt" to="/app/signals">{{ btLine }} ›</router-link>
      </div>
      <div v-if="droppedItems.length" class="a-picks__dropped">较上期调出：<span v-for="(item, index) in droppedItems" :key="(item.market || '') + ':' + item.symbol">{{ index ? '、' : '' }}{{ item.name }}（{{ item.symbol }}）{{ item.previous ? ' · ' + item.previous : '' }}</span></div>
      <div v-if="picksErrorPlacement(error, items.length) === 'inline'" class="a-picks__error" role="alert">
        <span>{{ error }}</span>
        <button type="button" @click="load">重试</button>
      </div>
      <EmptyState v-if="picksErrorPlacement(error, items.length) === 'empty'" :message="error || '加载失败'" retry @retry="load" />
      <EmptyState v-else-if="!loading && !items.length" :message="emptyMsg || '暂无选股单'" retry @retry="load" />
      <div v-for="row in items" :key="`${row.market}:${row.symbol}`">
        <div v-if="row.tracking.entryBadge || row.tracking.resonance || row.guardBadge" class="a-picks__badges">
          <span v-if="row.tracking.entryBadge" class="a-picks__badge" :class="{ 'is-continued': row.entryStatus === 'continued' }">{{ row.tracking.entryBadge }}</span>
          <span v-if="row.resonanceBadge" class="a-picks__badge" :title="row.resonanceBadge.tip">{{ row.resonanceBadge.text }} · {{ row.resonanceBadge.tip }}</span>
          <span v-if="row.guardBadge" class="a-picks__badge is-risk" :title="row.guardBadge.tip">{{ row.guardBadge.text }} · {{ row.guardBadge.tip }}</span>
        </div>
        <QuoteRow
        :symbol="row.symbol"
        :name="row.name"
        :market="row.market"
        :last="row.last"
        :change-pct="row.changePct"
        :tag="row.recommendation"
        :tag-tone="recTone(row.recommendation)"
        :subtitle="expanded === `${row.market}:${row.symbol}` ? row.fullSubtitle : row.subtitle"
        expandable
        :expanded="expanded === `${row.market}:${row.symbol}`"
        @click="openSymbol(row)"
        @expand="toggleDetail(row)"
        />
        <section v-if="expanded === `${row.market}:${row.symbol}`" class="a-picks__detail">
          <div>ML 胜率 <b>{{ pctValue(row.ml?.mlCalibratedProb ?? row.ml?.calibratedProb ?? mlPredictions[`${row.market}:${row.symbol}`]?.calibratedProb) }}</b> · 预期 5D 超额 <b>{{ fmtPctPoints(row.ml?.mlPredExcess5d ?? mlPredictions[`${row.market}:${row.symbol}`]?.predExcessPct) }}</b></div>
          <div>下行波动 <b>{{ fmtPctValue(row.portfolio?.downsideVol20 ?? row.metrics?.downsideVol20) }}</b> · CVaR95 <b>{{ fmtPctValue(row.portfolio?.cvar95 ?? row.metrics?.cvar95) }}</b></div>
          <div>ATR 止盈/止损 <b>{{ row.atrTakeProfit1 ?? row.atrTakeProfit ?? row.metrics?.atrTakeProfit ?? '--' }} / {{ row.atrStopLoss ?? row.metrics?.atrStopLoss ?? '--' }}</b></div>
          <div>三方辩论 · {{ row.debate?.verdict || row.debateVerdict || '--' }}{{ [row.debate?.bull?.thesis, row.debate?.bear?.thesis, row.debate?.risk?.thesis].filter(Boolean).length ? '：' + [row.debate?.bull?.thesis, row.debate?.bear?.thesis, row.debate?.risk?.thesis].filter(Boolean).join(' / ') : '' }}</div>
          <div v-if="earningsRisk(row)">财报控仓 · {{ earningsRisk(row) }}</div>
          <div v-if="row.tags?.length">风控标签 · {{ row.tags.join(' · ') }}</div>
        </section>
      </div>
      <Skeleton v-if="loading && !items.length" :rows="8" />
    </PullRefresh>
  </div>
</template>

<script setup name="AppPicks">
import { getAlgoBacktest } from '@/api/market'
import { getMacroCalendar, getPickFalsification } from '@/api/market/phase5Signals'
import { getStockPickLatest, getStockPickDates, getAlgoMlPredictions, getAlgoDebateAb } from '../utils/phase4Api'
import PullRefresh from '@/app/components/PullRefresh.vue'
import QuoteRow from '@/app/components/QuoteRow.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { unwrapData, unwrapList, num, str } from '@/app/utils/payload'
import { inferMarket } from '@/app/utils/ticketQty'
import { sentimentDirection } from '@/app/utils/riskEvents'
import { normalizePickInsight, normalizeRegimeRuns, normalizePickTracking, normalizeDroppedPicks, emptyPicksMarketState, picksErrorPlacement } from '@/app/utils/researchHelper'
import { formatDebateGuardBadge, formatMlResonanceBadge } from '@/utils/pickStreakHelper'
import { fmtRatioAsPct } from '@/utils/symbolKey'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const markets = [
  { key: '', label: '全部' },
  { key: 'US', label: '美' },
  { key: 'HK', label: '港' },
  { key: 'CN', label: 'A' }
]

const router = useRouter()
const route = useRoute()
const market = ref('')
const items = ref([])
const tradeDate = ref('')
const selectedDate = ref('')
const dates = ref([])
const health = ref({})
const mlPredictions = ref({})
const debateDelta = ref(null)
const highImpactMacro = ref([])
const macroDefenseActive = ref(false)
const triggeredFalsifications = ref([])
const emptyMsg = ref('暂无选股单')
const error = ref('')
const loading = ref(false)
const refreshing = ref(false)
const expanded = ref('')

const backtest = ref([])
const regimeRuns = ref([])
const droppedItems = ref([])
// 选股回测：优先匹配最新新版(v2-m* / v2)次日命中率，按当前市场；样本不足 5 只不展示
function versionPriority(ver) {
  const s = String(ver || '')
  const m = /^v2-m(\d+)$/.exec(s)
  if (m) return [2, Number(m[1])]
  if (s === 'v2') return [1, 0]
  if (s === 'v1') return [0, 0]
  return [-1, 0]
}
const btLine = computed(() => {
  const m = market.value || '全部'
  const cands = backtest.value
    .filter((r) => r.market === m && r.recommendation === '全部' && Number(r.horizon) === 1 && Number(r.n) >= 5)
    .sort((a, b) => {
      const [pa0, pa1] = versionPriority(a.version)
      const [pb0, pb1] = versionPriority(b.version)
      return pb0 - pa0 || pb1 - pa1
    })
  const r = cands[0]
  if (!r) return ''
  const ratio = r.profitLossRatio != null ? ` · 盈亏比 ${Number(r.profitLossRatio).toFixed(2)}` : ''
  return `次日命中 ${Math.round(Number(r.hitRate))}%${ratio}`
})
async function loadBacktest() {
  try { backtest.value = unwrapList(await getAlgoBacktest()) } catch { /* ignore */ }
}

function recTone(rec) {
  return sentimentDirection(rec)
}
function marketName(value) { return ({ US: '美股', HK: '港股', CN: 'A股' })[value] || value || '全部' }

const latestReq = useLatestRequest()
const healthReq = useLatestRequest()
const phase5Req = useLatestRequest()

function switchMarket(next) {
  if (next === market.value) return
  market.value = next
  const marketRefs = { items, droppedItems, regimeRuns, tradeDate, expanded, emptyMsg, error }
  for (const [key, value] of Object.entries(emptyPicksMarketState())) marketRefs[key].value = value
  load()
  loadHealth()
  loadPhase5()
}
function fmtPctValue(value) { return fmtRatioAsPct(value, 1) }
function fmtPctPoints(value) { const n = num(value); return n == null ? '--' : n.toFixed(1) + '%' }
function pctValue(value) { return fmtRatioAsPct(value, 1) }
function earningsRisk(row) { return row.upcomingEarningsDate || row.metrics?.upcomingEarningsDate || (row.tags || []).find((tag) => String(tag).includes('财报')) || '' }
function toggleDetail(row) {
  const key = `${row.market}:${row.symbol}`
  expanded.value = expanded.value === key ? '' : key
  if (expanded.value === key && !mlPredictions.value[key]) {
    getAlgoMlPredictions({ symbol: row.symbol, market: row.market, horizon: 5 }).then((res) => { const pred = unwrapList(res)[0]; if (pred) mlPredictions.value = { ...mlPredictions.value, [key]: pred } }).catch(() => {})
  }
}

function openSymbol(row) {
  const code = str(row.symbol)
  if (!code) return
  router.push({ path: `/app/symbol/${encodeURIComponent(code)}`, query: { market: row.market || 'US' } })
}

function formatScore(v) {
  const n = num(v)
  if (n == null) return ''
  return n.toFixed(0)
}

async function load() {
  const { signal, isLatest } = latestReq.next()
  loading.value = true
  error.value = ''
  try {
    const res = await getStockPickLatest({ market: market.value || undefined, tradeDate: selectedDate.value || undefined }, { signal, silent: true })
    const data = unwrapData(res)
    if (!isLatest()) return
    tradeDate.value = str(data.tradeDate)
    const selectedRun = data.run || (Array.isArray(data.runs) ? data.runs.find((run) => !market.value || run.market === market.value) : null)
    health.value = selectedRun?.portfolio || data.health || data.portfolio || {}
    regimeRuns.value = normalizeRegimeRuns(data.runs)
    droppedItems.value = normalizeDroppedPicks(data.droppedItems, market.value)
    const list = Array.isArray(data.items) ? data.items : []
    items.value = list.map((row) => {
      const parts = []
      const score = formatScore(row.pickScore)
      if (score) parts.push(score)
      if (row.stance) parts.push(row.stance)
      const summary = str(row.summary)
      const shortSum = summary.length > 18 ? summary.slice(0, 18) + '…' : summary
      if (shortSum) parts.push(shortSum)
      const full = []
      if (score) full.push(score)
      if (row.stance) full.push(row.stance)
      if (summary) full.push(summary)
      const insight = normalizePickInsight(row)
      const tracking = normalizePickTracking(row)
      const insightTags = []
      if (insight.targetWeight != null) insightTags.push('目标仓位 ' + (insight.targetWeight * 100).toFixed(1) + '%')
      if (insight.verdict) insightTags.push('辩论裁决 ' + insight.verdict)
      if (insightTags.length) parts.push(insightTags.join(' · '))
      if (insightTags.length) full.push(insightTags.join(' · '))
      if (insight.bull) full.push('Bull：' + insight.bull)
      if (insight.bear) full.push('Bear：' + insight.bear)
      if (insight.risk) full.push('Risk：' + insight.risk)
      return {
        ...row,
        tracking,
        guardBadge: formatDebateGuardBadge(row),
        resonanceBadge: formatMlResonanceBadge(row),
        market: row.market || inferMarket(row.symbol, 'US'),
        last: num(row.last ?? row.price),
        changePct: num(row.changePct),
        subtitle: parts.join(' · '),
        fullSubtitle: full.join(' · ')
      }
    })
    if (data.empty === true || !items.value.length) {
      emptyMsg.value = str(data.message) || '暂无选股单'
    }
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    error.value = (e && e.message) || '加载失败，请重试'
  } finally {
    if (isLatest()) {
      loading.value = false
      refreshing.value = false
    }
  }
}

async function refresh() {
  refreshing.value = true
  await load()
}

async function loadDates() { try { const data = unwrapData(await getStockPickDates({ limit: 60 }, { silent: true })); dates.value = data.dates || [] } catch { dates.value = [] } }
async function loadHealth() {
  const { signal, isLatest } = healthReq.next()
  try {
    const data = unwrapList(await getAlgoDebateAb({ market: market.value || undefined, tradeDate: selectedDate.value || undefined }, { signal, silent: true }))[0] || {}
    if (!isLatest()) return
    debateDelta.value = data.deltaAlpha ?? data.deltaAlphaPct ?? data.alphaDelta
  } catch (e) {
    if (isLatest() && !isCanceledError(e)) debateDelta.value = null
  }
}
async function loadPhase5() {
  const { signal, isLatest } = phase5Req.next()
  const opts = { signal, silent: true }
  const [macro, falsification] = await Promise.allSettled([
    getMacroCalendar({ highImpactOnly: 1, limit: 10 }, opts),
    getPickFalsification({ days: 5, market: market.value || undefined, onlyTriggered: 1 }, opts)
  ])
  if (!isLatest()) return
  const rows = (result) => { const data = result.status === 'fulfilled' ? (result.value?.data ?? result.value) : []; return Array.isArray(data) ? data : (data?.items || data?.rows || data?.events || []) }
  const macroData = macro.status === 'fulfilled' ? (macro.value?.data ?? macro.value) : {}
  const defenseActive = macroData.defenseActive ?? macroData.defense_active
  macroDefenseActive.value = defenseActive === true || defenseActive === 1 || defenseActive === '1'
  highImpactMacro.value = (macroData.items || rows(macro)).filter((item) => item.highImpact !== false && (item.highImpact || ['high', 'critical'].includes(String(item.impact || item.impactLevel || '').toLowerCase()) || Number(item.impactLevel) >= 3))
  triggeredFalsifications.value = rows(falsification).filter((item) => item.triggered === true || item.triggered === 1 || item.triggered === '1')
}
onMounted(() => { loadDates(); load(); loadBacktest(); loadHealth(); loadPhase5() })
onBeforeUnmount(() => {
  latestReq.cancel()
  healthReq.cancel()
  phase5Req.cancel()
})
watch(() => route.meta?.tab, (tab) => {
  if (tab === 'picks' && !items.value.length) load()
})
</script>

<style scoped>
.m-date {
  display: flex;
  justify-content: space-between;
  padding: 4px 16px 0;
  color: #8b8d98;
  font-size: 12px;
}
.m-date .bt {
  color: var(--m-brand);
  text-decoration: none;
}
.a-picks__ranking { margin-left: auto; color: var(--m-brand); text-decoration: none; font-size: 13px; font-weight: 700; }
.a-picks__regime { margin: 8px 12px; padding: 10px 12px; background: #fff; border: 1px solid #ececef; border-radius: 12px; }
.a-picks__regime-row { display: flex; justify-content: space-between; gap: 8px; font-size: 12px; padding: 3px 0; }
.a-picks__dropped { margin: 8px 12px; padding: 8px 10px; border-radius: 10px; background: #fff7e8; color: #8a5b14; font-size: 12px; line-height: 1.5; }
.a-picks__error { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin: 8px 12px; padding: 10px 12px; border-radius: 10px; background: #fff0f0; color: #b42318; font-size: 13px; }
.a-picks__error button { border: 0; background: transparent; color: #b42318; font: inherit; font-weight: 700; }
.a-picks__badges { display: flex; flex-wrap: wrap; gap: 4px; padding: 8px 16px 0; background: #fff; }
.a-picks__badge { padding: 2px 6px; border-radius: 4px; background: #e7f7ef; color: #19724c; font-size: 11px; }
.a-picks__badge.is-continued { background: #fff7e8; color: #8a5b14; }
.a-picks__badge.is-risk { background: #fff0f0; color: #b42318; }
.a-picks__health { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 7px; margin: 8px 12px; padding: 10px; border: 1px solid #e8ebf0; border-radius: 12px; background: #fff; color: #737783; font-size: 11px; }
.a-picks__health label { grid-column: 1 / -1; display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.a-picks__health select { min-height: 36px; flex: 1; padding: 0 8px; border: 1px solid #e5e7eb; border-radius: 8px; background: #fff; }
.a-picks__health b { color: #111827; }
.a-picks__detail { display: grid; gap: 7px; margin: -1px 12px 8px; padding: 12px; border: 1px solid #ececef; border-radius: 0 0 12px 12px; background: #fff; color: #6b7280; font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
.a-picks__detail b { color: #111827; }
.p5-alert, .p5-falsification { display: grid; gap: 5px; margin: 8px 12px; padding: 10px 12px; border-radius: 10px; font-size: 12px; }
.p5-alert { background: #fff7e6; color: #8a5b14; }
.p5-falsification { background: #fff1f0; color: #a4262c; }
</style>
