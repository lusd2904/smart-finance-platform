<template>
  <div class="app-container">
    <el-card shadow="never" class="mb16">
      <div class="rk-bar">
        <span class="rk-title">推荐排行</span>
        <el-radio-group v-model="market" @change="load">
          <el-radio-button label="">全部</el-radio-button>
          <el-radio-button label="CN">A股</el-radio-button>
          <el-radio-button label="HK">港股</el-radio-button>
          <el-radio-button label="US">美股</el-radio-button>
        </el-radio-group>
        <el-radio-group v-model="days" @change="load">
          <el-radio-button :label="7">近 7 天</el-radio-button>
          <el-radio-button :label="30">近 30 天</el-radio-button>
          <el-radio-button :label="90">近 90 天</el-radio-button>
          <el-radio-button :label="0">全部</el-radio-button>
        </el-radio-group>
        <el-button icon="Refresh" :loading="loading" @click="load">刷新</el-button>
      </div>
      <div v-if="sum" class="rk-sum">
        <span><b class="mono">{{ sum.count }}</b> 只标的<span v-if="sum.totalPicks && sum.totalPicks > sum.count" class="rk-muted">（共 {{ sum.totalPicks }} 次推荐）</span></span>
        <span>平均收益 <b class="mono" :class="cls(sum.avgReturn)">{{ pct(sum.avgReturn) }}</b></span>
        <span>胜率 <b class="mono">{{ Math.round(sum.winRate || 0) }}%</b></span>
        <span>平均超额 <b class="mono" :class="cls(sum.avgExcess)">{{ pct(sum.avgExcess) }}</b></span>
        <span>跑赢指数 <b class="mono">{{ Math.round(sum.excessWinRate || 0) }}%</b></span>
        <span v-if="sum.excluded" class="rk-muted">疑似除权/无行情 {{ sum.excluded }} 只未计入</span>
      </div>
    </el-card>
    <el-card shadow="never">
      <el-table :data="rows" v-loading="loading" size="small" border :default-sort="{ prop: 'returnPct', order: 'descending' }" @row-click="(r) => router.push({ path: '/market/symbol', query: { symbol: r.symbol, market: r.market } })">
        <el-table-column prop="rank" label="排名" width="70" align="right" sortable :sort-method="byNum('rank')" />
        <el-table-column label="代码/名称" min-width="170">
          <template #default="{ row }"><span class="mono">{{ row.symbol }}</span> {{ row.name }} <el-tag size="small" effect="plain">{{ mk(row.market) }}</el-tag></template>
        </el-table-column>
        <el-table-column prop="firstTradeDate" label="首次推荐时间" width="135" sortable :sort-method="byFirstDate">
          <template #default="{ row }">
            <span class="mono">{{ row.firstTradeDate || row.tradeDate || '--' }}</span>
            <div v-if="(row.pickCount || 1) > 1 && row.lastTradeDate && row.lastTradeDate !== (row.firstTradeDate || row.tradeDate)" class="rk-d">最近 {{ row.lastTradeDate }}</div>
          </template>
        </el-table-column>
        <el-table-column prop="pickCount" label="推荐次数" width="100" align="right" sortable :sort-method="byNum('pickCount')">
          <template #default="{ row }">
            <el-tag v-if="(row.pickCount || 1) > 1" size="small" type="info" effect="plain" class="mono">{{ row.pickCount }} 次</el-tag>
            <span v-else class="mono rk-muted">1 次</span>
          </template>
        </el-table-column>
        <el-table-column prop="baseClose" label="首次推荐收盘" width="120" align="right" sortable :sort-method="byNum('baseClose')">
          <template #default="{ row }"><span class="mono">{{ fmt(row.baseClose) }}</span></template>
        </el-table-column>
        <el-table-column prop="lastClose" label="最新收盘" width="130" align="right" sortable :sort-method="byNum('lastClose')">
          <template #default="{ row }"><span class="mono">{{ fmt(row.lastClose) }}</span><div class="rk-d">{{ row.lastDate || '' }}</div></template>
        </el-table-column>
        <el-table-column prop="returnPct" label="涨跌幅" width="110" align="right" sortable :sort-method="byNum('returnPct')">
          <template #default="{ row }"><b class="mono" :class="cls(row.returnPct)">{{ pct(row.returnPct) }}</b></template>
        </el-table-column>
        <el-table-column prop="days" label="持有天数" width="100" align="right" sortable :sort-method="byNum('days')" />
        <el-table-column prop="excessPct" label="超额(对指数)" width="125" align="right" sortable :sort-method="byNum('excessPct')">
          <template #default="{ row }"><span class="mono" :class="cls(row.excessPct)">{{ pct(row.excessPct) }}</span></template>
        </el-table-column>
        <el-table-column label="备注" min-width="90">
          <template #default="{ row }"><el-tag v-if="row.flag" size="small" type="warning" effect="plain">{{ row.flag }}</el-tag><span v-else class="rk-muted">{{ row.recommendation || '' }}</span></template>
        </el-table-column>
      </el-table>
      <div v-if="note" class="rk-muted rk-note">{{ note }}</div>
    </el-card>
  </div>
</template>

<script setup name="MarketPickRanking">
import { getStockPickRanking } from '@/api/market'

const router = useRouter()
const market = ref('')
const days = ref(30)
const rows = ref([])
const sum = ref(null)
const note = ref('')
const loading = ref(false)

const MK = { CN: 'A股', HK: '港股', US: '美股' }
function mk(m) { return MK[m] || m }
function n(v) { return v == null || v === '' || isNaN(Number(v)) ? null : Number(v) }
function pct(v) { const x = n(v); return x == null ? '--' : (x > 0 ? '+' : '') + x.toFixed(2) + '%' }
function fmt(v) { const x = n(v); return x == null ? '--' : String(x) }
function cls(v) { const x = n(v); return x == null || x === 0 ? '' : x > 0 ? 'rk-up' : 'rk-down' }
function byFirstDate(a, b) {
  const x = String(a.firstTradeDate || a.tradeDate || '')
  const y = String(b.firstTradeDate || b.tradeDate || '')
  return x.localeCompare(y)
}
function byNum(k) {
  return (a, b) => {
    const x = n(a[k]); const y = n(b[k])
    if (x == null && y == null) return 0
    if (x == null) return -1
    if (y == null) return 1
    return x - y
  }
}
let seq = 0
async function load() {
  const my = ++seq
  loading.value = true
  try {
    const res = await getStockPickRanking({ market: market.value || undefined, days: days.value })
    if (my !== seq) return
    const d = res.data || {}
    rows.value = d.items || []
    sum.value = d.summary && d.summary.count ? d.summary : null
    note.value = d.note || ''
  } catch {
    if (my === seq) { rows.value = []; sum.value = null; note.value = '加载失败，请重试。' }
  } finally {
    if (my === seq) loading.value = false
  }
}
onMounted(load)
</script>

<style scoped>
.mb16 { margin-bottom: 16px; }
.rk-bar { display: flex; flex-wrap: wrap; gap: 12px; align-items: center; }
.rk-title { font-size: 18px; font-weight: 600; margin-right: 8px; }
.rk-sum { display: flex; flex-wrap: wrap; gap: 18px; margin-top: 12px; font-size: 13px; }
.rk-d { font-size: 11px; color: #909399; }
.rk-muted { color: #909399; font-size: 12px; }
.rk-note { margin-top: 8px; }
.rk-up { color: #f56c6c; }
.rk-down { color: #2ba471; }
.mono { font-family: ui-monospace, Menlo, Consolas, monospace; }
:deep(.el-table__row) { cursor: pointer; }
</style>
