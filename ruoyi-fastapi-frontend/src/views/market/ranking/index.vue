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
        <el-input v-model="keyword" clearable placeholder="代码 / 名称" style="width: 180px" />
        <el-select v-model="remarkFilter" clearable placeholder="全部备注" style="width: 130px">
          <el-option label="全部" value="" />
          <el-option label="买入" value="buy" />
          <el-option label="关注" value="watch" />
        </el-select>
        <el-switch v-model="firstOnly" active-text="合并首次" inactive-text="逐次" @change="load" />
        <el-button @click="exportCsv">导出 CSV</el-button>
        <el-button icon="Refresh" :loading="loading" @click="load">刷新</el-button>
      </div>
      <div v-if="sum" class="rk-sum">
        <span><b class="mono">{{ sum.count }}</b> 只标的<span v-if="sum.totalPicks && sum.totalPicks > sum.count" class="rk-muted">（共 {{ sum.totalPicks }} 次推荐）</span></span>
        <el-tooltip content="毛收益：以推荐日（T0）收盘价为入场基准，未扣手续费与滑点" placement="top">
          <span>平均毛收益(T0收) <b class="mono" :class="cls(sum.avgReturn)">{{ pct(sum.avgReturn) }}</b></span>
        </el-tooltip>
        <span>胜率 <b class="mono">{{ Math.round(sum.winRate || 0) }}%</b></span>
        <span>平均毛超额 <b class="mono" :class="cls(sum.avgExcess)">{{ pct(sum.avgExcess) }}</b></span>
        <el-tooltip content="净收益：以次一交易日（T+1）开盘执行价为入场基准并扣除手续费与滑点，仅计入具备可成交开盘价的样本" placement="top">
          <span>平均净收益(T+1开扣费) <b class="mono" :class="cls(sum.avgNetReturn)">{{ pct(sum.avgNetReturn) }}</b></span>
        </el-tooltip>
        <span>净胜率 <b class="mono">{{ sum.netWinRate == null ? '--' : Math.round(sum.netWinRate) + '%' }}</b></span>
        <span>平均净超额 <b class="mono" :class="cls(sum.avgNetExcess)">{{ pct(sum.avgNetExcess) }}</b></span>
        <span>跑赢指数 <b class="mono">{{ Math.round(sum.excessWinRate || 0) }}%</b></span>
        <span v-if="sum.excluded" class="rk-muted">疑似除权/无行情 {{ sum.excluded }} 只未计入</span>
      </div>
    </el-card>
    <el-card shadow="never">
      <el-table :data="filteredRows" v-loading="loading" size="small" border :default-sort="{ prop: 'returnPct', order: 'descending' }" @row-click="openQuote">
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
            <el-tag size="small" type="info" effect="plain" class="mono rk-history" @click.stop="showHistory(row)">{{ row.pickCount || 1 }} 次</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="baseClose" label="首次推荐收盘" width="120" align="right" sortable :sort-method="byNum('baseClose')">
          <template #default="{ row }"><span class="mono">{{ fmt(row.baseClose) }}</span></template>
        </el-table-column>
        <el-table-column prop="lastClose" label="最新收盘" width="130" align="right" sortable :sort-method="byNum('lastClose')">
          <template #default="{ row }"><span class="mono">{{ fmt(row.lastClose) }}</span><div class="rk-d">{{ row.lastDate || '' }}</div></template>
        </el-table-column>
        <el-table-column prop="returnPct" width="126" align="right" sortable :sort-method="byNum('returnPct')">
          <template #header>
            <el-tooltip content="以推荐日（T0）收盘价计算的毛涨跌幅，未扣交易费用" placement="top">
              <span>毛涨跌幅(T0收)</span>
            </el-tooltip>
          </template>
          <template #default="{ row }"><b class="mono" :class="cls(row.returnPct)">{{ pct(row.returnPct) }}</b></template>
        </el-table-column>
        <el-table-column prop="netReturnPct" width="136" align="right" sortable :sort-method="byNum('netReturnPct')">
          <template #header>
            <el-tooltip content="以次一交易日（T+1）开盘执行价入场并扣除交易成本与滑点后的净收益" placement="top">
              <span>净收益(T+1开扣费)</span>
            </el-tooltip>
          </template>
          <template #default="{ row }"><span class="mono" :class="cls(row.netReturnPct)">{{ pct(row.netReturnPct) }}</span></template>
        </el-table-column>
        <el-table-column prop="netExcessPct" label="净超额" width="100" align="right" sortable :sort-method="byNum('netExcessPct')"><template #default="{ row }"><span class="mono" :class="cls(row.netExcessPct)">{{ pct(row.netExcessPct) }}</span></template></el-table-column>
        <el-table-column prop="execEntryPrice" label="执行入场价(T+1)" width="128" align="right"><template #default="{ row }"><span class="mono">{{ fmt(row.execEntryPrice) }}</span></template></el-table-column>
        <el-table-column prop="days" label="持有天数" width="100" align="right" sortable :sort-method="byNum('days')" />
        <el-table-column prop="excessPct" label="毛超额(对指数)" width="130" align="right" sortable :sort-method="byNum('excessPct')">
          <template #default="{ row }"><span class="mono" :class="cls(row.excessPct)">{{ pct(row.excessPct) }}</span></template>
        </el-table-column>
        <el-table-column label="备注" min-width="90">
          <template #default="{ row }"><el-tag v-if="row.flag" size="small" type="warning" effect="plain">{{ row.flag }}</el-tag><span v-else class="rk-muted">{{ row.recommendation || '' }}</span></template>
        </el-table-column>
      </el-table>
      <div class="rk-muted rk-note">
        口径注脚：毛收益/毛涨跌幅以推荐日（T0）收盘价为基准、未扣费用；净收益/净超额以次一交易日（T+1）开盘执行价为入场基准并扣除手续费与滑点（仅统计具备次日开盘价的样本）。因入场基准价与有效样本分母不同，平均净收益可能高于或低于平均毛收益。
        <span v-if="note"> · {{ note }}</span>
      </div>
    </el-card>
    <el-drawer v-model="historyOpen" :title="historyRow ? (historyRow.name || historyRow.symbol) + ' 推荐轨迹' : '推荐轨迹'" size="min(680px, 92vw)">
      <el-button type="primary" plain class="rk-drawer-link" @click="openQuote(historyRow)">查看个股行情</el-button>
      <p v-if="historyRow && !historyRow.pickHistory?.length" class="rk-muted">暂无逐次明细，展示首次推荐表现。首次 {{ historyRow.firstTradeDate || historyRow.tradeDate || '--' }} · 最近 {{ historyRow.lastTradeDate || '--' }}</p>
      <el-table :data="historyItems" size="small" border>
        <el-table-column prop="tradeDate" label="推荐日期" width="120" />
        <el-table-column prop="recommendation" label="评级" min-width="100" />
        <el-table-column label="当时收盘" width="105" align="right"><template #default="{ row }">{{ fmt(row.baseClose) }}</template></el-table-column>
        <el-table-column label="至今涨跌幅" width="110" align="right"><template #default="{ row }"><span :class="cls(row.returnPct)">{{ pct(row.returnPct) }}</span></template></el-table-column>
        <el-table-column label="超额收益" width="100" align="right"><template #default="{ row }"><span :class="cls(row.excessPct)">{{ pct(row.excessPct) }}</span></template></el-table-column>
      </el-table>
      <template #footer><el-button type="primary" @click="openQuote(historyRow)">查看个股行情</el-button></template>
    </el-drawer>
  </div>
</template>

<script setup name="MarketPickRanking">
import { getStockPickRanking } from '@/api/market'
import { buildRankingCsv, filterRankingRows, normalizePickHistory } from '@/utils/rankingHelper'

const router = useRouter()
const market = ref('')
const days = ref(30)
const rows = ref([])
const sum = ref(null)
const note = ref('')
const loading = ref(false)
const keyword = ref('')
const remarkFilter = ref('')
const firstOnly = ref(true)
const historyOpen = ref(false)
const historyRow = ref(null)
const historyItems = ref([])
const filteredRows = computed(() => filterRankingRows(rows.value, keyword.value, remarkFilter.value))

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
function openQuote(row) {
  if (!row) return
  router.push({ path: '/market/symbol', query: { symbol: row.symbol, market: row.market } })
}
function showHistory(row) {
  historyRow.value = row
  historyItems.value = normalizePickHistory(row)
  historyOpen.value = true
}
function exportCsv() {
  const blob = new Blob([buildRankingCsv(filteredRows.value)], { type: 'text/csv;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = 'recommendation-ranking-' + (days.value || 'all') + 'd.csv'
  anchor.click()
  URL.revokeObjectURL(url)
}
let seq = 0
async function load() {
  const my = ++seq
  loading.value = true
  try {
    const res = await getStockPickRanking({ market: market.value || undefined, days: days.value, firstOnly: firstOnly.value })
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
.rk-history { cursor: pointer; }
.rk-drawer-link { margin-bottom: 12px; }
.rk-up { color: #f56c6c; }
.rk-down { color: #2ba471; }
.mono { font-family: ui-monospace, Menlo, Consolas, monospace; }
:deep(.el-table__row) { cursor: pointer; }
</style>
