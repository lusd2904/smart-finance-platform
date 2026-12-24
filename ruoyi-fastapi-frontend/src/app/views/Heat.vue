<template>
  <div class="m-page">
    <header class="a-top">
      <div class="m-underline-tabs">
        <button v-for="m in markets" :key="m.key" type="button" :class="{ 'is-on': market === m.key }" @click="switchMarket(m.key)">{{ m.label }}</button>
      </div>
    </header>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <div v-if="indexes.length" class="m-strip">
        <div v-for="q in indexes" :key="q.symbol || q.indexName" class="m-strip__item">
          <div class="m-strip__name">{{ q.indexName || q.name }}</div>
          <div class="m-num" :class="'m-' + changeTone(q.indexChangePct ?? q.changePct)">{{ fmtPct(q.indexChangePct ?? q.changePct) }}</div>
        </div>
      </div>
      <div v-if="board === 'top'" class="m-heat-sum">
        <div>
          <div class="k">热度</div>
          <div class="v m-num">{{ fmtFixed1(heat.heatScore) }}</div>
        </div>
        <div>
          <div class="k">涨 / 跌</div>
          <div class="v m-num"><span class="m-up">{{ heat.advanceCount ?? '--' }}</span> / <span class="m-down">{{ heat.declineCount ?? '--' }}</span></div>
        </div>
        <div>
          <div class="k">成交额</div>
          <div class="v m-num">{{ fmtAmount(heat.totalTurnover) }}</div>
        </div>
        <div>
          <div class="k">截止</div>
          <div class="v">{{ fmtTime(heat.asOfTime) || '--' }}</div>
        </div>
      </div>
      <section v-if="board === 'top'" class="heat-snapshot">
        <div class="heat-snapshot__line">赚钱效应 <b>{{ snapshotMeta.advance ?? '--' }}</b> 涨 / <b>{{ snapshotMeta.decline ?? '--' }}</b> 跌 · 涨停 {{ snapshotMeta.limitUp ?? '--' }} · 快照 {{ snapshotMeta.snapTime || '--' }}</div>
        <div v-if="heatDimensions.length" class="heat-dimensions"><span v-for="item in heatDimensions" :key="item.key">{{ item.label }} <b>{{ fmtFixed1(item.value) }}</b></span></div>
        <div class="heat-regime">热度分位 {{ fmtFixed1(heatSummary.heatPctile) }} · Z-score {{ fmtFixed2(heatSummary.heatZscore) }} · {{ heatSummary.heatRegime || '--' }}<span v-if="heatSummary.divergences?.length"> · 背离 {{ heatSummary.divergences.join('、') }}</span></div>
        <div class="m-chip-row heat-flags">
          <button v-for="f in heatFlags" :key="f.key" type="button" class="m-chip" :class="{ 'is-on': heatFlag === f.key }" @click="setHeatFlag(f.key)">{{ f.label }}</button>
          <button v-if="selectedSector" type="button" class="m-chip is-on" @click="clearSectorFilter">板块：{{ selectedSector }} ×</button>
        </div>
        <div v-if="sectors.length" class="sector-strip">
          <b>领涨主线板块（点击筛选或查看龙头）</b>
          <button
            v-for="sector in sectors.slice(0, 5)"
            :key="sectorNameOf(sector)"
            type="button"
            :class="{ 'is-selected': selectedSector === sectorNameOf(sector) }"
            @click="openSector(sector)"
          >
            <span>{{ sectorNameOf(sector) }}</span>
            <span>
              <strong>{{ fmtPct(sector.turnWeightedChg ?? sector.changePct ?? sector.returnPct) }}</strong>
              · 主线 {{ fmtFixed1(sector.mainlineScore) }} · 动量 {{ fmtFixed1(sector.momAccel) }}
            </span>
          </button>
        </div>
      </section>
      <div class="m-underline-tabs">
        <button type="button" :class="{ 'is-on': board === 'top' }" @click="board = 'top'">Top</button>
        <button type="button" :class="{ 'is-on': board === 'watch' }" @click="board = 'watch'">自选</button>
      </div>

      <template v-if="board === 'watch'">
        <div class="m-watch-head">
          <div class="m-watch-stats">
            <div>
              <div class="k">自选</div>
              <div class="v m-num">{{ stats.count }}</div>
            </div>
            <div>
              <div class="k">偏多</div>
              <div class="v m-num m-up">{{ stats.bullish }}</div>
            </div>
            <div>
              <div class="k">偏空</div>
              <div class="v m-num m-down">{{ stats.bearish }}</div>
            </div>
            <div>
              <div class="k">中性</div>
              <div class="v m-num m-flat">{{ stats.neutral }}</div>
            </div>
          </div>
          <div class="m-watch-tools">
            <button type="button" class="m-watch-manage" @click="goSearch">管理</button>
            <button type="button" class="m-watch-search" aria-label="搜索加自选" @click="goSearch">
              <svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8"><circle cx="11" cy="11" r="6.5" /><path d="M16.5 16.5L21 21" /></svg>
            </button>
          </div>
        </div>
        <div class="m-chip-row">
          <button type="button" class="m-chip" :class="{ 'is-on': !activeGroup }" @click="activeGroup = ''">全部</button>
          <button
            v-for="g in groups"
            :key="g.name"
            type="button"
            class="m-chip"
            :class="{ 'is-on': activeGroup === g.name }"
            @click="activeGroup = g.name"
          >{{ g.name }} {{ g.count }}</button>
        </div>
      </template>

      <EmptyState v-if="error && !rows.length" :message="error || '加载失败'" retry @retry="load" />
      <EmptyState v-else-if="!loading && board === 'watch' && !watchItems.length" message="暂无自选">
        <button type="button" class="m-retry" @click="goSearch">添加</button>
      </EmptyState>
      <EmptyState v-else-if="!loading && board === 'watch' && !rows.length" message="暂无数据" />
      <EmptyState v-else-if="!loading && board === 'top' && !rows.length" :message="selectedSector ? `「${selectedSector}」暂无匹配股票` : '暂无热度榜'" retry @retry="load" />

      <template v-if="board === 'watch'">
        <div v-if="pendingDelete" class="a-inline-confirm">
          <span>移出 {{ pendingDelete.symbol }}？</span>
          <button type="button" @click="pendingDelete = null">取消</button>
          <button type="button" class="danger" @click="doDelete">移出</button>
        </div>
        <SwipeQuoteRow
          v-for="row in rows"
          :key="row.id || ((row.symbol || '') + (row.market || ''))"
          :symbol="row.symbol"
          :name="row.name"
          :market="row.market || market"
          :last="row.last"
          :change-pct="row.changePct ?? row.changeRate"
          :in-watchlist="true"
          @click="openSymbol(row)"
          @delete="askDelete(row)"
        />
      </template>
      <QuoteRow
        v-else
        v-for="row in rows"
        :key="(row.symbol || '') + (row.rankNo || '')"
        :symbol="row.symbol"
        :name="row.name"
        :market="row.market || market"
        :last="row.last"
        :change-pct="row.changePct ?? row.changeRate"
        :rank="row.rankNo"
        :in-watchlist="!!row.inWatchlist"
        @click="openSymbol(row)"
        @longpress="toggleWatch(row)"
      />
      <Skeleton v-if="loading && !rows.length" :rows="8" />
    </PullRefresh>
  </div>
</template>

<script setup name="AppHeat">
import { getMarketIndexQuotes, getMarketWatchlistOverview, listMarketWatchlist, delMarketWatchlist } from '@/api/market'
import { getHeatSnapshotMeta, listHeatSnapshot, getSectorRotation } from '../utils/phase4Api'
import PullRefresh from '@/app/components/PullRefresh.vue'
import QuoteRow from '@/app/components/QuoteRow.vue'
import SwipeQuoteRow from '@/app/components/SwipeQuoteRow.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { changeTone, fmtAmount, fmtPct, fmtTime } from '@/app/utils/format'
import { unwrapData, unwrapList, num, str } from '@/app/utils/payload'
import { inferMarket } from '@/app/utils/ticketQty'
import { filterItemsByGroup, isWatchlisted, itemGroups, overviewGroups, overviewStats, sameWatch, watchIdsParam } from '@/app/utils/watchlist'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const markets = [
  { key: 'US', label: '美股' },
  { key: 'HK', label: '港股' },
  { key: 'CN', label: 'A股' }
]

const router = useRouter()
const route = useRoute()
const market = ref('US')
const board = ref('top')
const heat = ref({})
const snapshotMeta = ref({})
const sectors = ref([])
const heatFlag = ref('')
const selectedSector = ref('')
const heatFlags = [{ key: '', label: '全部' }, { key: 'limitUp', label: '涨停' }, { key: 'volSpike', label: '放量' }]
const top50 = ref([])
const watchItems = ref([])
const watchOverview = ref({})
const activeGroup = ref('')
const indexes = ref([])
const loading = ref(false)
const refreshing = ref(false)
const error = ref('')
const pendingDelete = ref(null)

const loadReq = useLatestRequest()
const heatReq = useLatestRequest()

const stats = computed(() => overviewStats(watchOverview.value))
const heatSummary = computed(() => snapshotMeta.value.summary?.heat || {})
const heatDimensions = computed(() => {
  const components = heatSummary.value.components || {}
  return [['breadth', '广度'], ['activity', '活跃度'], ['momentum', '动量'], ['strength', '强度'], ['structure', '结构']]
    .map(([key, label]) => ({ key, label, value: components[key] }))
})
const groups = computed(() => overviewGroups(watchOverview.value))
const rows = computed(() => {
  if (board.value !== 'watch') return top50.value
  return filterItemsByGroup(watchItems.value, activeGroup.value)
})

function fmtFixed1(val) {
  const n = num(val)
  return n == null ? '--' : n.toFixed(1)
}

function fmtFixed2(val) {
  const n = num(val)
  return n == null ? '--' : n.toFixed(2)
}

function sectorNameOf(sector) {
  return sector?.sectorName || sector?.sector || sector?.industry || sector?.name || '--'
}

function switchMarket(next) {
  if (next === market.value) return
  market.value = next
  heatFlag.value = ''
  selectedSector.value = ''
  heat.value = {}
  snapshotMeta.value = {}
  sectors.value = []
  top50.value = []
  error.value = ''
  load()
}

function openSymbol(row) {
  const code = str(row.symbol)
  if (!code) return
  const mkt = str(row.market) || market.value
  router.push({ path: `/app/symbol/${encodeURIComponent(code)}`, query: { market: mkt } })
}

function askDelete(row) {
  pendingDelete.value = row
}

function goSearch() {
  router.push('/app/watch/search')
}

async function doDelete() {
  const row = pendingDelete.value
  pendingDelete.value = null
  if (!row) return
  const id = watchIdsParam(row.id)
  if (!id) return
  const prev = watchItems.value.slice()
  watchItems.value = prev.filter((r) => r !== row && r.id !== row.id)
  try {
    await delMarketWatchlist(id)
    await loadWatch()
  } catch (e) {
    watchItems.value = prev
    error.value = (e && e.message) || '删除失败'
  }
}

async function toggleWatch(row) {
  const match = (w) => sameWatch(w, { symbol: row.symbol, market: row.market || market.value })
  const id = row.id || watchItems.value.find(match)?.id
  if (row.inWatchlist || board.value === 'watch') {
    try {
      if (id) await delMarketWatchlist(id)
      row.inWatchlist = false
      watchItems.value = watchItems.value.filter((r) => !match(r))
      await loadWatch()
    } catch (e) {
      error.value = (e && e.message) || '自选操作失败'
    }
    return
  }
  if (isWatchlisted(watchItems.value, row.symbol, row.market || market.value)) return
  router.push({ path: '/app/watch/add', query: { symbol: row.symbol, market: row.market || market.value, name: row.name || '' } })
}

async function loadIndexes(targetMarket, isLatest) {
  try {
    const res = await getMarketIndexQuotes()
    if (isLatest && !isLatest()) return
    const items = unwrapList(res, ['items', 'data'])
    const m = targetMarket.toUpperCase()
    const matched = items.filter((q) => String(q.market || '').toUpperCase() === m)
    indexes.value = (matched.length ? matched : items).map((q) => ({
      ...q,
      indexName: q.indexName || q.name || q.symbol,
      indexChangePct: num(q.indexChangePct ?? q.changePct)
    }))
  } catch {
    if (!isLatest || isLatest()) indexes.value = []
  }
}

async function loadHeat() {
  const targetMarket = market.value
  const { signal, isLatest } = heatReq.next()
  const opts = { signal, silent: true }
  const params = {
    market: targetMarket,
    pageNum: 1,
    pageSize: 50,
    flag: heatFlag.value || undefined,
    industry: selectedSector.value || undefined
  }
  const [metaResult, listResult, sectorResult] = await Promise.allSettled([
    getHeatSnapshotMeta({ market: targetMarket }, opts),
    listHeatSnapshot(params, opts),
    getSectorRotation({ market: targetMarket, limit: 10 }, opts)
  ])
  if (!isLatest()) return

  if (metaResult.status === 'rejected' && listResult.status === 'rejected') {
    if (!isCanceledError(listResult.reason)) {
      error.value = listResult.reason?.message || metaResult.reason?.message || '热度数据加载失败，请重试'
    }
    top50.value = []
    return
  }

  const meta = metaResult.status === 'fulfilled' ? unwrapData(metaResult.value) : {}
  snapshotMeta.value = meta
  heat.value = {
    heatScore: meta.summary?.heat?.score ?? meta.heatScore,
    advanceCount: meta.advance,
    declineCount: meta.decline,
    totalTurnover: meta.turnoverTotal,
    asOfTime: meta.snapTime
  }
  const payload = listResult.status === 'fulfilled' ? unwrapData(listResult.value) : {}
  const list = Array.isArray(payload) ? payload : payload.rows || payload.items || []
  top50.value = list.map((r) => ({
    ...r,
    market: r.market || targetMarket,
    last: num(r.last ?? r.price ?? r.close),
    changePct: num(r.changePct ?? r.changeRate),
    inWatchlist: !!r.inWatchlist
  }))
  sectors.value = sectorResult.status === 'fulfilled' ? unwrapList(sectorResult.value) : []
  if (listResult.status === 'rejected' && !isCanceledError(listResult.reason)) {
    error.value = listResult.reason?.message || '热度列表加载失败，请重试'
  }
}

function setHeatFlag(value) {
  if (heatFlag.value !== value) {
    heatFlag.value = value
    error.value = ''
    loadHeat()
  }
}

function clearSectorFilter() {
  if (!selectedSector.value) return
  selectedSector.value = ''
  error.value = ''
  loadHeat()
}

function openSector(row) {
  const symbol = row.symbol || row.leaderSymbol
  if (symbol) {
    router.push({ path: `/app/symbol/${encodeURIComponent(symbol)}`, query: { market: row.market || market.value } })
    return
  }
  const name = sectorNameOf(row)
  if (!name || name === '--') return
  selectedSector.value = selectedSector.value === name ? '' : name
  error.value = ''
  loadHeat()
}

async function loadWatch() {
  try {
    const res = await getMarketWatchlistOverview()
    const payload = unwrapData(res)
    watchOverview.value = payload
    const items = payload.items || []
    if (items.length || payload.count != null) {
      watchItems.value = items.map(normalizeWatch)
      if (activeGroup.value && !groups.value.some((g) => g.name === activeGroup.value)) {
        activeGroup.value = ''
      }
      return
    }
  } catch { /* fall through to list */ }
  try {
    const res = await listMarketWatchlist({ pageNum: 1, pageSize: 200, enabled: '1' })
    const listed = unwrapList(res, ['rows', 'items'])
    watchItems.value = listed.map(normalizeWatch)
    watchOverview.value = { items: watchItems.value, count: watchItems.value.length, groups: [] }
  } catch {
    watchItems.value = []
    watchOverview.value = {}
  }
}

function normalizeWatch(row) {
  const analysis = row?.analysis && typeof row.analysis === 'object' ? row.analysis : {}
  const quote = row?.quote && typeof row.quote === 'object' ? row.quote : {}
  const last = num(row.last ?? row.price ?? quote.last ?? quote.price ?? analysis.price ?? analysis.last ?? analysis.close)
  let changePct = num(row.changePct ?? row.changeRate ?? quote.changePct ?? quote.changeRate ?? analysis.changePct ?? analysis.changeRate)
  if (changePct == null && last != null) {
    const prev = num(row.prevClose ?? row.preClose ?? quote.prevClose ?? analysis.prevClose)
    if (prev && prev > 0) changePct = ((last - prev) / prev) * 100
  }
  return {
    ...row,
    name: row.name || row.symbolName || analysis.name || row.symbol,
    market: row.market || inferMarket(row.symbol, market.value),
    last,
    changePct,
    changeRate: changePct,
    groups: itemGroups(row),
    inWatchlist: true
  }
}

async function load() {
  const targetMarket = market.value
  const { isLatest } = loadReq.next()
  loading.value = true
  error.value = ''
  try {
    await Promise.all([loadIndexes(targetMarket, isLatest), loadHeat(), loadWatch()])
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

onMounted(load)
onBeforeUnmount(() => {
  loadReq.cancel()
  heatReq.cancel()
})

watch(() => route.meta?.tab, (tab) => {
  if (tab !== 'heat') return
  if (sessionStorage.getItem('app-watch-dirty')) {
    sessionStorage.removeItem('app-watch-dirty')
    loadWatch()
    if (board.value === 'top') loadHeat()
    return
  }
  if (board.value === 'watch') loadWatch()
  else if (!top50.value.length) load()
})
watch(() => route.path, (p) => {
  if (p === '/app' && sessionStorage.getItem('app-watch-dirty')) {
    sessionStorage.removeItem('app-watch-dirty')
    loadWatch()
    if (board.value === 'top') loadHeat()
  }
})
</script>

<style scoped lang="scss">
.a-inline-confirm { display: flex; align-items: center; gap: 8px; margin: 8px 12px; padding: 10px 12px; border-radius: 12px; background: #fff5f5; border: 1px solid #fecaca; font-size: 14px; }
.a-inline-confirm span { flex: 1; }
.a-inline-confirm button { height: 32px; padding: 0 14px; border-radius: 8px; border: 1px solid #e5e7eb; background: #fff; font-size: 14px; }
.a-inline-confirm .danger { background: #e5484d; border-color: #e5484d; color: #fff; }
.heat-snapshot { margin: 8px 12px; padding: 10px; border: 1px solid #ececef; border-radius: 12px; background: #fff; }
.heat-snapshot__line { color: #6b7280; font-size: 12px; line-height: 1.5; }
.heat-snapshot__line b { color: #111827; }
.heat-dimensions { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 4px; margin-top: 8px; }
.heat-dimensions span { display: flex; flex-direction: column; gap: 2px; color: #8b8d98; font-size: 10px; text-align: center; }
.heat-dimensions b { color: #111827; font-size: 12px; }
.heat-regime { margin-top: 6px; font-size: 11px; color: #6b7280; }
.heat-flags { padding: 8px 0 0; }
.sector-strip { display: flex; flex-direction: column; gap: 5px; margin-top: 8px; color: #6b7280; font-size: 12px; }
.sector-strip button { display: flex; justify-content: space-between; align-items: center; gap: 8px; min-height: 36px; padding: 4px 8px; border: 1px solid #f0f1f3; border-radius: 8px; background: #fafafa; text-align: left; }
.sector-strip button.is-selected { border-color: #2563eb; background: #eff6ff; color: #1d4ed8; }
.sector-strip strong { color: #e5484d; }
.m-strip {
  display: flex;
  gap: 8px;
  padding: 10px 12px;
  overflow-x: auto;
  background: #fff;
  border-bottom: 1px solid #ececef;
}
.m-strip__item {
  flex: 1;
  min-width: 88px;
  text-align: center;
}
.m-strip__name {
  color: #6b7280;
  font-size: 11px;
  margin-bottom: 2px;
}
.m-heat-sum,
.m-watch-stats {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 4px;
  padding: 10px 12px;
  background: #fff;
}
.m-heat-sum {
  border-bottom: 1px solid #ececef;
}
.m-heat-sum .k,
.m-watch-stats .k {
  color: #8b8d98;
  font-size: 11px;
}
.m-heat-sum .v,
.m-watch-stats .v {
  margin-top: 2px;
  font-size: 13px;
  font-weight: 700;
}
.m-watch-head {
  display: flex;
  align-items: stretch;
  background: #fff;
  border-bottom: 1px solid #ececef;
}
.m-watch-stats {
  flex: 1;
  min-width: 0;
}
.m-watch-tools {
  display: flex;
  align-items: center;
  gap: 4px;
  padding-right: 8px;
}
.m-watch-manage,
.m-watch-search {
  border: 0;
  background: transparent;
  color: #111827;
  font-size: 13px;
  font-weight: 700;
}
.m-watch-search {
  width: 36px;
  height: 36px;
  display: flex;
  align-items: center;
  justify-content: center;
}
@media (max-width: 360px) {
  .m-watch-stats {
    grid-template-columns: repeat(2, 1fr);
  }
}
</style>
