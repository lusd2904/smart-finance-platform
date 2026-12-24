<template>
  <div class="app-container flow-page">
    <div class="page-hero">
      <div>
        <h2>资金与日历</h2>
        <p>A 股板块资金 / 涨停 / 龙虎榜（东财）· 宏观与美股财报日历（Nasdaq）</p>
      </div>
      <div class="acts">
        <el-radio-group v-model="sectorKind" size="small" @change="load">
          <el-radio-button label="industry">行业</el-radio-button>
          <el-radio-button label="concept">概念</el-radio-button>
        </el-radio-group>
        <el-tag v-if="board.tradeDate" size="small" effect="plain">交易日 {{ board.tradeDate }}</el-tag>
        <el-button type="primary" icon="Refresh" :loading="loading" @click="load">刷新</el-button>
      </div>
    </div>

    <el-row :gutter="12" class="mb16">
      <el-col :xs="12" :sm="6" v-for="card in statCards" :key="card.label">
        <div class="stat-card">
          <div class="stat-label">{{ card.label }}</div>
          <div class="stat-value" :class="card.tone">{{ card.value }}</div>
        </div>
      </el-col>
    </el-row>

    <el-row :gutter="12">
      <el-col :xs="24" :lg="14">
        <el-card shadow="never" class="mb16" v-loading="loading">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">板块资金净流入</span>
              <span class="panel-sub">面积越大净流入越大</span>
            </div>
          </template>
          <div v-show="sectors.length" ref="treeRef" class="tree-chart" />
          <el-empty v-if="!sectors.length && !loading" description="暂无板块资金数据" :image-size="64" />
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="10">
        <el-card shadow="never" class="mb16" v-loading="loading">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">涨停池</span>
              <span class="panel-sub">{{ limitUpTotal }} 只</span>
            </div>
          </template>
          <el-table v-if="limitUpList.length" :data="limitUpList" size="small" max-height="360" @row-click="openCn">
            <el-table-column prop="symbol" label="代码" width="90" :fixed="isPhone ? 'left' : false" />
            <el-table-column prop="name" label="名称" min-width="90" show-overflow-tooltip />
            <el-table-column prop="changePct" label="涨跌" width="80" align="right">
              <template #default="{ row }"><span :class="changeClass(row.changePct ?? row.change_pct)">{{ fmtPct(row.changePct ?? row.change_pct) }}</span></template>
            </el-table-column>
            <el-table-column label="连板" width="60" align="right">
              <template #default="{ row }">{{ row.boards ?? row.limitUpDays ?? row.continuousDays ?? '--' }}</template>
            </el-table-column>
            <el-table-column label="行业" min-width="80" show-overflow-tooltip>
              <template #default="{ row }">{{ row.industry || row.sector || '--' }}</template>
            </el-table-column>
          </el-table>
          <el-empty v-else-if="!loading" description="暂无涨停池数据" :image-size="56" />
        </el-card>
      </el-col>
    </el-row>

    <el-row :gutter="12">
      <el-col :xs="24" :lg="12">
        <el-card shadow="never" class="mb16" v-loading="loading">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">龙虎榜净买</span>
              <span class="panel-sub">营业部席位</span>
            </div>
          </template>
          <el-table v-if="lhbList.length" :data="lhbList" size="small" max-height="360" @row-click="openCn">
            <el-table-column prop="symbol" label="代码" width="90" :fixed="isPhone ? 'left' : false" />
            <el-table-column prop="name" label="名称" min-width="90" show-overflow-tooltip />
            <el-table-column prop="changePct" label="涨跌" width="80" align="right">
              <template #default="{ row }"><span :class="changeClass(row.changePct ?? row.change_pct)">{{ fmtPct(row.changePct ?? row.change_pct) }}</span></template>
            </el-table-column>
            <el-table-column label="净买额" width="110" align="right">
              <template #default="{ row }">{{ fmtAmount(row.netAmt ?? row.netBuy ?? row.lhbInstNetBuy) }}</template>
            </el-table-column>
            <el-table-column label="说明" min-width="140" show-overflow-tooltip>
              <template #default="{ row }">{{ row.explain || row.reason || '--' }}</template>
            </el-table-column>
          </el-table>
          <el-empty v-else-if="!loading" description="暂无龙虎榜数据" :image-size="56" />
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="12">
        <el-card shadow="never" class="mb16" v-loading="loading">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">宏观日历</span>
              <span class="panel-sub">{{ calendar.date || board.tradeDate || '--' }}</span>
            </div>
          </template>
          <el-empty v-if="!macroList.length && !earningsList.length && !loading" description="暂无宏观与财报日历数据" :image-size="56" />
          <template v-else-if="macroList.length || earningsList.length">
            <el-table v-if="macroList.length" :data="macroList" size="small" max-height="200">
              <el-table-column label="时间" width="92" :fixed="isPhone ? 'left' : false">
                <template #default="{ row }">{{ row.time || row.eventDate || row.date || '--' }}</template>
              </el-table-column>
              <el-table-column label="国家/市场" width="90" show-overflow-tooltip>
                <template #default="{ row }">{{ row.country || row.market || '--' }}</template>
              </el-table-column>
              <el-table-column label="事件" min-width="140" show-overflow-tooltip>
                <template #default="{ row }">{{ row.title || row.event || '--' }}</template>
              </el-table-column>
              <el-table-column label="公布" width="80">
                <template #default="{ row }">{{ row.actual ?? '--' }}</template>
              </el-table-column>
              <el-table-column label="预期/级别" width="88">
                <template #default="{ row }">{{ row.consensus ?? row.forecast ?? row.impactLevel ?? '--' }}</template>
              </el-table-column>
            </el-table>
            <div v-else class="cal-empty-hint">暂无宏观事件</div>
            <div class="sub-title">美股财报</div>
            <el-table v-if="earningsList.length" :data="earningsList" size="small" max-height="160" @row-click="openUs">
              <el-table-column prop="symbol" label="代码" width="90" :fixed="isPhone ? 'left' : false" />
              <el-table-column label="名称" min-width="120" show-overflow-tooltip>
                <template #default="{ row }">{{ row.name || row.nameCn || '--' }}</template>
              </el-table-column>
              <el-table-column label="时段/日期" width="110" show-overflow-tooltip>
                <template #default="{ row }">{{ row.time || row.expectedDate || row.date || '--' }}</template>
              </el-table-column>
              <el-table-column label="EPS预期" width="90">
                <template #default="{ row }">{{ row.epsForecast ?? row.fiscalPeriod ?? '--' }}</template>
              </el-table-column>
            </el-table>
            <div v-else class="cal-empty-hint">暂无美股财报</div>
          </template>
        </el-card>
      </el-col>
    </el-row>
  </div>
</template>

<script setup name="MarketFlowBoard">
import echarts from '@/utils/echarts'
import { getMarketFlowBoard } from '@/api/market'
import { applyChartTheme } from '@/utils/echartsTheme'
import { changeClass, fmtAmount, fmtPct } from '@/utils/format'
import { escapeHtml } from '@/utils/validate'
import { useIsPhone } from '@/composables/useIsPhone'
const isPhone = useIsPhone()

const router = useRouter()
const loading = ref(false)
const sectorKind = ref('industry')
const board = ref({ industry: [], concept: [], limitUp: [], lhb: [], calendar: {} })
const treeRef = ref()
let chart

const sectors = computed(() => {
  if (Array.isArray(board.value.sectors) && board.value.sectors.length) return board.value.sectors
  if (sectorKind.value === 'concept' && Array.isArray(board.value.concept)) return board.value.concept
  return board.value.industry || []
})
const limitUpList = computed(() => (Array.isArray(board.value.limitUp) ? board.value.limitUp : []))
const limitUpTotal = computed(() => {
  const n = board.value.limitUpCount
  return n != null && Number.isFinite(Number(n)) ? Number(n) : limitUpList.value.length
})
const lhbList = computed(() => (Array.isArray(board.value.lhb) ? board.value.lhb : []))
const calendar = computed(() => {
  const c = board.value.calendar
  if (Array.isArray(c)) return { date: board.value.tradeDate || '', macro: c, earnings: [] }
  return c && typeof c === 'object' ? c : {}
})
const macroList = computed(() => (Array.isArray(calendar.value.macro) ? calendar.value.macro : Array.isArray(calendar.value.events) ? calendar.value.events : []))
const earningsList = computed(() => (Array.isArray(calendar.value.earnings) ? calendar.value.earnings : []))

const statCards = computed(() => {
  const list = sectors.value
  const net = board.value.totalNetInflow != null && Number.isFinite(Number(board.value.totalNetInflow))
    ? Number(board.value.totalNetInflow)
    : list.reduce((s, r) => s + (Number(r.netInflow) || 0), 0)
  const fallbackUp = list.filter((r) => Number(r.changePct) > 0).length
  const up = board.value.upCount != null && Number.isFinite(Number(board.value.upCount))
    ? Number(board.value.upCount)
    : fallbackUp
  const totalSec = board.value.totalSectors != null && Number.isFinite(Number(board.value.totalSectors))
    ? Number(board.value.totalSectors)
    : (list.length || 0)
  return [
    { label: '交易日', value: board.value.tradeDate || '--', tone: '' },
    { label: '涨停家数', value: limitUpTotal.value, tone: 'up' },
    { label: '板块净流入', value: fmtAmount(net), tone: net >= 0 ? 'up' : 'down' },
    { label: '上涨板块', value: `${up}/${totalSec}`, tone: '' }
  ]
})

function openCn(row) {
  if (!row?.symbol) return
  router.push({ path: '/market/symbol', query: { symbol: row.symbol, market: 'CN' } })
}
function openUs(row) {
  if (!row?.symbol) return
  router.push({ path: '/market/symbol', query: { symbol: row.symbol, market: 'US' } })
}

function renderTree() {
  if (!sectors.value.length) {
    if (chart && !chart.isDisposed?.()) {
      chart.dispose()
      chart = null
    }
    return
  }
  const el = treeRef.value
  if (!el || el.clientWidth <= 0 || el.clientHeight <= 0) return
  if (!chart || chart.isDisposed?.() || chart.getDom?.() !== el) {
    if (chart && !chart.isDisposed?.()) chart.dispose()
    chart = echarts.init(el)
  } else {
    chart.resize()
  }
  const data = sectors.value.map((r) => ({
    name: r.name,
    value: Math.abs(Number(r.netInflow) || 0),
    changePct: r.changePct,
    netInflow: r.netInflow,
    itemStyle: { color: Number(r.netInflow) >= 0 ? '#ef5350aa' : '#26a69aaa' }
  }))
  chart.setOption(applyChartTheme({
    tooltip: {
      confine: true,
      formatter: (p) => {
        const d = p.data || {}
        return `${escapeHtml(p.name)}<br/>净流入 ${escapeHtml(fmtAmount(d.netInflow))}<br/>涨跌 ${escapeHtml(fmtPct(d.changePct))}`
      }
    },
    series: [{
      type: 'treemap',
      left: 0,
      top: 0,
      right: 0,
      bottom: 0,
      roam: false,
      breadcrumb: { show: false },
      data,
      nodeClick: false
    }]
  }), true)
}

async function load() {
  loading.value = true
  try {
    const res = await getMarketFlowBoard({ sectorKind: sectorKind.value, limit: 20 })
    board.value = res.data || {}
    await nextTick()
    renderTree()
  } catch {
    board.value = { industry: [], concept: [], limitUp: [], lhb: [], calendar: {} }
  } finally {
    loading.value = false
  }
}

function handleResize() {
  chart && chart.resize()
}

onMounted(() => {
  load()
  window.addEventListener('resize', handleResize)
})
onBeforeUnmount(() => {
  window.removeEventListener('resize', handleResize)
  if (chart) {
    chart.dispose()
    chart = null
  }
})
</script>

<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.page-hero { display: flex; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 16px; }
.page-hero h2 { margin: 0 0 4px; color: var(--text-emphasis); }
.page-hero p { margin: 0; color: var(--text-muted); font-size: 13px; }
.acts { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.mb16 { margin-bottom: 16px; }
.stat-card {
  background: var(--el-bg-color); border: 1px solid var(--el-border-color-lighter);
  border-radius: 8px; padding: 12px 14px; margin-bottom: 12px;
}
.stat-label { font-size: 12px; color: var(--text-muted); }
.stat-value { margin-top: 4px; font-size: 18px; font-weight: 600; color: var(--text-emphasis); font-variant-numeric: tabular-nums; }
.stat-value.up { color: var(--mc-up, #ef5350); }
.stat-value.down { color: var(--mc-down, #26a69a); }
.panel-header { display: flex; justify-content: space-between; align-items: baseline; gap: 8px; }
.panel-title { font-weight: 600; }
.panel-sub { font-size: 12px; color: var(--text-muted); }
.tree-chart { height: 360px; width: 100%; }
.sub-title { margin: 12px 0 8px; font-size: 13px; font-weight: 600; color: var(--text-emphasis); }
.cal-empty-hint { padding: 12px 0; font-size: 12px; color: var(--text-muted); text-align: center; }
.up { color: var(--mc-up, #ef5350); font-weight: 600; }
.down { color: var(--mc-down, #26a69a); font-weight: 600; }

@include m.phone {
  .page-hero { margin-bottom: 10px; gap: 8px; h2 { font-size: var(--m-fs-xl); } p { font-size: var(--m-fs-sm); } }
  .acts { width: 100%; .el-radio-group { flex: 1; display: flex; :deep(.el-radio-button) { flex: 1; } :deep(.el-radio-button__inner) { width: 100%; padding: 9px 0; } } .el-button { height: var(--m-tap); } }
  .mb16 { margin-bottom: 10px; }
  .stat-card { margin-bottom: 8px; }
  .tree-chart { height: 260px; }
  .panel-header { flex-wrap: wrap; }
}
</style>
