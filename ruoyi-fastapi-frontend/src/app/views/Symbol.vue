<template>
  <div class="a-page a-symbol" @touchstart.passive="onSwipeStart" @touchend="onSwipeEnd">
    <header class="a-symbol__head">
      <button type="button" class="a-back" @click="goBack">‹</button>
      <div class="a-symbol__id">
        <div class="name">{{ header.name || header.symbol }}</div>
        <div class="code">{{ header.symbol }} · {{ marketLabel(market) }}</div>
      </div>
    </header>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <EmptyState v-if="error && !header.symbol" :message="error || '加载失败'" retry @retry="load" />
      <template v-else>
        <div class="a-symbol__quote">
          <div class="last m-num" :class="'m-' + changeTone(header.changePct)">{{ fmtPrice(header.last) }}</div>
          <div class="chg m-num" :class="'m-' + changeTone(header.changePct)">{{ fmtPct(header.changePct) }}</div>
        </div>
        <div v-if="senti" class="a-symbol__senti">舆情 <b :class="senti.score > 0 ? 'm-up' : senti.score < 0 ? 'm-down' : ''">{{ senti.score > 0 ? '+' : '' }}{{ Math.round(senti.score) }}</b> · {{ senti.newsCount }}条/72h</div>
        <MetricsGrid
          :core="coreCells"
          :extra="extraCells"
          :expanded="moreOpen"
          :show-more="extraCells.length > 0 || !snapshotLoaded"
          @toggle="toggleMore"
        />
        <div class="m-underline-tabs">
          <button
            v-for="p in periods"
            :key="p.key"
            type="button"
            :class="{ 'is-on': period === p.key }"
            @click="changePeriod(p.key)"
          >{{ p.label }}</button>
        </div>
        <EmptyState v-if="klineError" :message="klineError" retry @retry="loadKline" />
        <KlineChart v-else-if="bars.length" :bars="bars" :period="period" />
        <EmptyState v-else-if="!klineLoading" message="暂无K线" retry @retry="loadKline" />
        <Skeleton v-else :rows="4" />
        <nav class="symbol-insight-tabs">
          <button v-for="t in insightTabs" :key="t.key" type="button" :class="{ active: insightTab === t.key }" @click="selectInsight(t.key)">{{ t.label }}</button>
        </nav>
        <section class="symbol-insight">
          <template v-if="insightTab === 'technical'">
            <b>技术与 AI</b>
            <p>{{ overview.latestAiAnalysis?.summary || overview.marketScan?.summary || '暂无技术与 AI 摘要' }}</p>
          </template>
          <template v-else-if="insightTab === 'ml'">
            <b>ML 与 SHAP</b>
            <EmptyState v-if="insightErrors.ml" :message="insightErrors.ml" retry @retry="selectInsight('ml', true)" />
            <p v-else-if="insightLoading.ml">加载中…</p>
            <template v-else-if="mlData">
              <p>校准胜率 {{ fmtProb(mlData.calibratedProb) }} · 预期 5D 超额 {{ pctPoints(mlData.predExcessPct) }} · PSI {{ mlData.psiStatus || '--' }}</p>
              <div v-if="shapBars.length" class="shap-list">
                <div class="shap-head">
                  <span>SHAP 因子贡献 Top {{ shapBars.length }}</span>
                  <span v-if="shapSummary.base != null" class="m-num">基准 {{ shapSummary.base }} → 预测 {{ shapSummary.pred }}</span>
                </div>
                <div v-for="item in shapBars" :key="item.label" class="shap-row">
                  <div class="shap-row__top">
                    <span class="shap-label">{{ item.label }}</span>
                    <span class="m-num" :class="item.delta >= 0 ? 'm-up' : 'm-down'">{{ item.delta >= 0 ? '+' : '' }}{{ item.delta.toFixed(3) }}</span>
                  </div>
                  <div class="shap-track">
                    <div
                      class="shap-fill"
                      :class="item.delta >= 0 ? 'is-pos' : 'is-neg'"
                      :style="{ width: `${item.widthPct}%` }"
                    />
                  </div>
                </div>
              </div>
              <p v-else>暂无 SHAP 因子明细</p>
            </template>
            <p v-else>暂无 ML 预测</p>
          </template>
          <template v-else-if="insightTab === 'sentiment'">
            <b>ABSA 舆情与传导</b>
            <p>{{ senti ? `舆情 ${senti.score} · ${senti.newsCount} 条/72h` : '暂无舆情' }}</p>
            <EmptyState v-if="insightErrors.sentiment" :message="insightErrors.sentiment" retry @retry="selectInsight('sentiment', true)" />
            <p v-else-if="insightLoading.sentiment">加载产业链传导中…</p>
            <p v-for="(edge, i) in linkage.slice(0, 6)" :key="i">{{ edge.sourceSymbol || edge.srcSymbol || code }} → {{ edge.targetSymbol || edge.dstSymbol || '--' }} · {{ edge.relationType || edge.relation_type || '关联' }}</p>
          </template>
          <template v-else-if="insightTab === 'phase5'">
            <b>聪明钱 · 分钟微观结构</b>
            <EmptyState v-if="insightErrors.phase5" :message="insightErrors.phase5" retry @retry="selectInsight('phase5', true)" />
            <p v-else-if="insightLoading.phase5">加载新信号中…</p>
            <template v-else>
              <p v-if="phase5Signals.smartMoney">聪明钱评分 {{ phase5Signals.smartMoney.smartMoneyScore ?? phase5Signals.smartMoney.smart_money_score ?? '--' }} · 龙虎榜机构净买 {{ phase5Signals.smartMoney.lhbInstNetBuy ?? phase5Signals.smartMoney.lhb_inst_net_buy ?? '--' }} · 内部人买入 {{ phase5Signals.smartMoney.insiderBuyUsd30d ?? phase5Signals.smartMoney.insider_buy_usd30d ?? phase5Signals.smartMoney.insider_buy_usd_30d ?? '--' }} · 南向5日 {{ phase5Signals.smartMoney.southboundChg5d ?? phase5Signals.smartMoney.southbound_chg5d ?? phase5Signals.smartMoney.southbound_chg_5d ?? '--' }}</p>
              <p v-if="phase5Signals.microstructure">微观结构评分 {{ phase5Signals.microstructure.microScore ?? phase5Signals.microstructure.micro_score ?? '--' }} · 开收盘背离 {{ phase5Signals.microstructure.openCloseDiv ?? phase5Signals.microstructure.open_close_div ?? '--' }} · VWAP偏离 {{ phase5Signals.microstructure.vwapDevPct ?? phase5Signals.microstructure.vwap_dev_pct ?? '--' }}</p>
              <p v-if="!phase5Signals.smartMoney && !phase5Signals.microstructure">暂无聪明钱或微观结构数据</p>
            </template>
          </template>
          <template v-else>
            <b>公告资讯</b>
            <EmptyState v-if="insightErrors.content" :message="insightErrors.content" retry @retry="selectInsight('content', true)" />
            <p v-else-if="insightLoading.content">加载公告资讯中…</p>
            <p v-else-if="!symbolContent.length">暂无公告资讯</p>
            <p v-for="item in symbolContent" :key="item.id || item.newsId || item.title">{{ item.title || item.summary || '--' }} · {{ item.sourceName || item.publishedAt || '' }}</p>
          </template>
        </section>
      </template>
    </PullRefresh>
    <div class="a-symbol__bar">
      <button type="button" class="ghost" @click="toggleWatch">{{ watched ? '已加自选' : '加自选' }}</button>
    </div>
  </div>
</template>

<script setup>
import { getKline, getSymbolOverview, getSymbolContent, delMarketWatchlist, getMarketWatchlistOverview, listMarketWatchlist, getAlgoSymbolSentiment } from '@/api/market'
import { getAlgoMlPredictions, getAlgoEntityGraphLinkage } from '../utils/phase4Api'
import { getSmartMoneySignals, getMicrostructureSignals } from '@/api/market/phase5Signals'
import { getTradeQuoteSnapshot } from '@/api/trade'
import PullRefresh from '@/app/components/PullRefresh.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import KlineChart from '@/app/components/KlineChart.vue'
import MetricsGrid from '@/app/components/MetricsGrid.vue'
import { changeTone, fmtPct, fmtPrice, marketLabel } from '@/app/utils/format'
import { unwrapData, unwrapList, num, str } from '@/app/utils/payload'
import { KLINE_PERIODS, pickKlineBars } from '@/app/utils/kline'
import { coreMetrics, extraMetrics, lastBar, needsTurnoverFallback } from '@/app/utils/metrics'
import { overviewGroups } from '@/app/utils/watchlist'
import { inferMarket } from '@/app/utils/ticketQty'
import { buildShapWaterfallData } from '@/utils/shapWaterfall'
import { fmtRatioAsPct } from '@/utils/symbolKey'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const route = useRoute()
const router = useRouter()

function parseSymbolRoute(rawParam, queryMarket) {
  let decoded = ''
  try {
    decoded = decodeURIComponent(String(rawParam || ''))
  } catch {
    decoded = String(rawParam || '')
  }
  let sym = decoded.trim().toUpperCase()
  let inferredMkt = ''
  if (sym.includes(':')) {
    const [prefix, rest] = sym.split(':', 2)
    if (['US', 'HK', 'CN', 'SH', 'SZ'].includes(prefix) && rest) {
      inferredMkt = (prefix === 'SH' || prefix === 'SZ') ? 'CN' : prefix
      sym = rest.trim()
    }
  }
  const suffixMatch = sym.match(/^(.+)\.(US|HK|SH|SZ|SS|BJ)$/)
  if (suffixMatch) {
    sym = suffixMatch[1].trim()
    const sfx = suffixMatch[2]
    inferredMkt = (sfx === 'SH' || sfx === 'SZ' || sfx === 'SS' || sfx === 'BJ') ? 'CN' : sfx
  }
  const qMkt = String(queryMarket || '').trim().toUpperCase()
  const normQ = (qMkt === 'SH' || qMkt === 'SZ' || qMkt === 'A') ? 'CN' : qMkt
  const mkt = (['US', 'HK', 'CN'].includes(normQ) ? normQ : '')
    || inferredMkt
    || inferMarket(sym, 'US')
  return { symbol: sym, market: mkt }
}

const parsedRoute = computed(() => parseSymbolRoute(route.params.code, route.query.market))
const code = computed(() => parsedRoute.value.symbol)
const market = computed(() => parsedRoute.value.market)
const periods = KLINE_PERIODS.filter((p) => p.key !== 'intraday')
const insightTabs = [{ key: 'technical', label: '技术与AI' }, { key: 'ml', label: 'ML与SHAP' }, { key: 'sentiment', label: 'ABSA与传导' }, { key: 'phase5', label: '新信号' }, { key: 'content', label: '公告资讯' }]
const insightTab = ref('technical')
const mlData = ref(null)
const linkage = ref([])
const symbolContent = ref([])
const loadedInsights = ref(new Set())
const insightLoading = reactive({ ml: false, sentiment: false, phase5: false, content: false })
const insightErrors = reactive({ ml: '', sentiment: '', phase5: '', content: '' })
const phase5Signals = ref({ smartMoney: null, microstructure: null })

const period = ref('daily')
const overview = ref({})
const snapshot = ref(null)
const bars = ref([])
const watched = ref(false)
const watchId = ref(null)
const error = ref('')
const klineError = ref('')
const klineLoading = ref(false)
const refreshing = ref(false)
const moreOpen = ref(false)
const groupOptions = ref([])
const snapshotLoaded = ref(false)
const senti = ref(null)

const mainReq = useLatestRequest()
const klineReq = useLatestRequest()
const insightReq = useLatestRequest()
const sentiReq = useLatestRequest()

const shapWaterfall = computed(() => buildShapWaterfallData(mlData.value?.shap, 8))
const shapSummary = computed(() => {
  const wf = shapWaterfall.value
  if (!wf) return { base: null, pred: null }
  return { base: wf.baseValue.toFixed(3), pred: wf.predictedValue.toFixed(3) }
})
const shapBars = computed(() => {
  const wf = shapWaterfall.value
  if (!wf) return []
  const items = (wf.meta || []).filter((m) => m.type === 'pos' || m.type === 'neg')
  const maxAbs = Math.max(1e-6, ...items.map((m) => Math.abs(m.delta)))
  return items.map((m) => ({
    label: m.label,
    delta: m.delta,
    widthPct: Math.max(6, Math.round((Math.abs(m.delta) / maxAbs) * 100))
  }))
})

const header = computed(() => {
  const ov = overview.value || {}
  const quote = ov.quote && typeof ov.quote === 'object' ? ov.quote : ov
  const snap = snapshot.value || {}
  const lastCandle = lastBar(bars.value)
  const prev = bars.value.length >= 2 ? bars.value[bars.value.length - 2] : null
  const last = num(quote.last ?? quote.price ?? quote.close ?? snap.last ?? lastCandle?.close)
  const prevClose = num(quote.prevClose ?? quote.preClose ?? snap.prevClose ?? prev?.close)
  let changePct = num(quote.changePct ?? quote.changeRate ?? snap.changeRate)
  if (changePct == null && last != null && prevClose) {
    changePct = ((last - prevClose) / prevClose) * 100
  }
  return {
    symbol: str(ov.symbol) || code.value,
    name: str(ov.name) || str(quote.name) || str(snap.name),
    last,
    changePct
  }
})

const coreCells = computed(() => coreMetrics({
  bar: lastBar(bars.value),
  overview: overview.value,
  snapshot: snapshot.value
}))

const extraCells = computed(() => extraMetrics({
  overview: overview.value,
  snapshot: snapshot.value
}))

async function loadOverview(isLatest) {
  const res = await getSymbolOverview(code.value, { market: market.value })
  if (isLatest && !isLatest()) return
  overview.value = unwrapData(res)
}

async function loadSnapshot() {
  const curCode = code.value
  const curMkt = market.value
  try {
    const res = await getTradeQuoteSnapshot({ symbol: curCode, market: curMkt })
    if (curCode !== code.value || curMkt !== market.value) return
    snapshot.value = unwrapData(res)
  } catch {
    if (curCode === code.value && curMkt === market.value) {
      snapshot.value = snapshot.value || {}
    }
  } finally {
    if (curCode === code.value && curMkt === market.value) {
      snapshotLoaded.value = true
    }
  }
}

async function loadKline() {
  const { isLatest } = klineReq.next()
  klineError.value = ''
  klineLoading.value = true
  try {
    const res = await getKline({ symbol: code.value, market: market.value, period: period.value })
    if (!isLatest()) return
    bars.value = pickKlineBars(res)
    if (needsTurnoverFallback(coreMetrics({ bar: lastBar(bars.value), overview: overview.value, snapshot: snapshot.value }))) {
      await loadSnapshot()
    }
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    bars.value = []
    klineError.value = (e && e.message) || 'K线加载失败'
  } finally {
    if (isLatest()) klineLoading.value = false
  }
}

async function loadWatchState(isLatest) {
  try {
    const res = await getMarketWatchlistOverview()
    if (isLatest && !isLatest()) return
    const payload = unwrapData(res)
    groupOptions.value = overviewGroups(payload)
    const items = payload.items || []
    const hit = items.find((i) => String(i.symbol || '').toUpperCase() === code.value.toUpperCase()
      && String(i.market || '').toUpperCase() === market.value)
    if (hit) {
      watched.value = true
      watchId.value = hit.id
      return
    }
  } catch { /* list fallback */ }
  try {
    const res = await listMarketWatchlist({ pageNum: 1, pageSize: 200, symbol: code.value })
    if (isLatest && !isLatest()) return
    const listed = unwrapList(res, ['rows', 'items'])
    const hit = listed.find((i) => String(i.symbol || '').toUpperCase() === code.value.toUpperCase())
    watched.value = !!hit
    watchId.value = hit?.id || null
  } catch {
    if (!isLatest || isLatest()) watched.value = false
  }
}

async function load() {
  const { isLatest } = mainReq.next()
  error.value = ''
  try {
    await Promise.all([loadOverview(isLatest), loadKline(), loadWatchState(isLatest)])
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    error.value = (e && e.message) || '加载失败'
  } finally {
    if (isLatest()) refreshing.value = false
  }
}

function fmtProb(v) {
  return fmtRatioAsPct(v, 1)
}
function pctPoints(v) {
  const n = num(v)
  return n == null ? '--' : `${n.toFixed(1)}%`
}

async function selectInsight(key, force = false) {
  insightTab.value = key
  if (key === 'technical') return
  if (!force && loadedInsights.value.has(key)) return
  const { signal, isLatest } = insightReq.next()
  const opts = { signal, silent: true }
  const q = { symbol: code.value, market: market.value }
  insightLoading[key] = true
  insightErrors[key] = ''
  try {
    if (key === 'ml') {
      const res = await getAlgoMlPredictions({ ...q, horizon: 5 }, opts)
      if (!isLatest()) return
      mlData.value = unwrapList(res)[0] || null
      loadedInsights.value.add(key)
    } else if (key === 'sentiment') {
      const res = await getAlgoEntityGraphLinkage(q, opts)
      if (!isLatest()) return
      linkage.value = unwrapList(res)
      loadedInsights.value.add(key)
    } else if (key === 'content') {
      const res = await getSymbolContent(code.value, { market: market.value, limit: 20 })
      if (!isLatest()) return
      symbolContent.value = unwrapList(res)
      loadedInsights.value.add(key)
    } else if (key === 'phase5') {
      const [smart, micro] = await Promise.allSettled([
        getSmartMoneySignals(q, opts),
        getMicrostructureSignals(q, opts)
      ])
      if (!isLatest()) return
      if (smart.status === 'rejected' && micro.status === 'rejected') {
        if (!isCanceledError(smart.reason)) {
          insightErrors[key] = smart.reason?.message || micro.reason?.message || '新信号加载失败'
        }
        return
      }
      const record = (result) => {
        if (result.status !== 'fulfilled') return null
        const data = unwrapData(result.value)
        const list = Array.isArray(data) ? data : data.items || data.rows || data.signals || [data]
        return list.find((item) => !item.symbol || String(item.symbol).toUpperCase() === code.value.toUpperCase()) || null
      }
      phase5Signals.value = { smartMoney: record(smart), microstructure: record(micro) }
      loadedInsights.value.add(key)
    }
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    insightErrors[key] = (e && e.message) || '加载失败，请重试'
  } finally {
    if (isLatest()) insightLoading[key] = false
  }
}

async function refresh() {
  refreshing.value = true
  await load()
}

async function changePeriod(next) {
  if (period.value === next) return
  period.value = next
  await loadKline()
}

async function toggleMore() {
  if (!snapshotLoaded.value) await loadSnapshot()
  if (!extraMetrics({ overview: overview.value, snapshot: snapshot.value }).length) {
    moreOpen.value = false
    return
  }
  moreOpen.value = !moreOpen.value
}

async function toggleWatch() {
  if (watched.value) {
    const prevId = watchId.value
    watched.value = false
    try {
      if (prevId) await delMarketWatchlist(prevId)
      sessionStorage.setItem('app-watch-dirty', '1')
      watchId.value = null
    } catch (e) {
      watched.value = true
      watchId.value = prevId
      error.value = (e && e.message) || '自选操作失败'
    }
    return
  }
  router.push({ path: '/app/watch/add', query: { symbol: code.value, market: market.value, name: (overview.value && overview.value.name) || '' } })
}

let swipeX = null
function onSwipeStart(e) {
  const x = e.touches && e.touches[0] ? e.touches[0].clientX : 0
  swipeX = x < 28 ? x : null
}
function onSwipeEnd(e) {
  if (swipeX == null) return
  const x = e.changedTouches && e.changedTouches[0] ? e.changedTouches[0].clientX : 0
  if (x - swipeX > 64) goBack()
  swipeX = null
}

function goBack() {
  if (typeof history !== 'undefined' && history.length > 1) router.back()
  else router.replace('/app')
}

async function loadSenti() {
  const { isLatest } = sentiReq.next()
  try {
    const r = unwrapList(await getAlgoSymbolSentiment({ symbol: code.value, market: market.value }))[0]
    if (!isLatest()) return
    senti.value = r && Number(r.newsCount) > 0 ? { score: Number(r.score), newsCount: Number(r.newsCount) } : null
  } catch {
    if (isLatest()) senti.value = null
  }
}

watch(() => [code.value, market.value], () => {
  loadedInsights.value = new Set()
  Object.keys(insightErrors).forEach((k) => { insightErrors[k] = '' })
  mlData.value = null
  linkage.value = []
  symbolContent.value = []
  phase5Signals.value = { smartMoney: null, microstructure: null }
  senti.value = null
  period.value = period.value && period.value !== 'intraday' ? period.value : 'daily'
  snapshot.value = null
  snapshotLoaded.value = false
  moreOpen.value = false
  load()
  loadSenti()
})

onMounted(() => { load(); loadSenti() })
onBeforeUnmount(() => {
  mainReq.cancel()
  klineReq.cancel()
  insightReq.cancel()
  sentiReq.cancel()
})
</script>

<style scoped lang="scss">
.a-symbol {
  padding-bottom: calc(64px + env(safe-area-inset-bottom, 0px));
}
.a-symbol__head {
  position: sticky;
  top: var(--sat);
  z-index: 5;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  background: #fff;
}
.a-back {
  width: 40px;
  height: 40px;
  border: 0;
  background: transparent;
  font-size: 26px;
  line-height: 1;
}
.a-symbol__id .name { font-weight: 800; font-size: 16px; }
.a-symbol__id .code { color: #8b8d98; font-size: 12px; }
.a-symbol__quote {
  position: sticky;
  top: calc(52px + var(--sat));
  z-index: 4;
  padding: 8px 16px 4px;
  background: #fff;
}
.a-symbol__quote .last { font-size: 32px; font-weight: 800; }
.a-symbol__quote .chg { font-size: 14px; font-weight: 700; }
.a-symbol__bar {
  position: fixed;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 30;
  display: flex;
  gap: 8px;
  padding: 8px 12px calc(8px + env(safe-area-inset-bottom, 0px));
  background: #fff;
  border-top: 1px solid #ececef;
}
.a-symbol__bar button {
  flex: 1;
  height: 44px;
  border: 0;
  border-radius: 10px;
  font-weight: 700;
  color: #fff;
}
.a-symbol__bar .ghost { background: #111827; }
.a-symbol__senti { padding: 0 16px 8px; font-size: 13px; color: var(--m-muted); }
.symbol-insight-tabs { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 4px; margin: 10px 12px 0; padding: 4px; border-radius: 10px; background: #e9edf2; }
.symbol-insight-tabs button { min-height: 38px; padding: 4px; border: 0; border-radius: 8px; background: transparent; color: #6b7280; font-size: 11px; }
.symbol-insight-tabs button.active { background: #fff; color: #111827; font-weight: 700; box-shadow: 0 1px 3px #0001; }
.symbol-insight { margin: 8px 12px 16px; padding: 12px; border: 1px solid #ececef; border-radius: 12px; background: #fff; font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; }
.symbol-insight p { margin: 6px 0 0; color: #6b7280; }
.shap-list { margin-top: 10px; display: flex; flex-direction: column; gap: 8px; }
.shap-head { display: flex; justify-content: space-between; font-size: 11px; color: #6b7280; }
.shap-row__top { display: flex; justify-content: space-between; font-size: 12px; color: #111827; margin-bottom: 3px; }
.shap-label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 72%; }
.shap-track { height: 6px; border-radius: 999px; background: #f3f4f6; overflow: hidden; }
.shap-fill { height: 100%; border-radius: 999px; }
.shap-fill.is-pos { background: #e5484d; }
.shap-fill.is-neg { background: #30a46c; }
@media (max-width: 360px) { .symbol-insight-tabs button { font-size: 10px; } }
</style>
