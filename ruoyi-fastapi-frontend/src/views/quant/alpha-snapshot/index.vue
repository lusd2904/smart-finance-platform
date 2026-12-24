<template>
  <div class="app-container alpha-snapshot-page">
    <div class="page-hero">
      <div>
        <h2>Alpha 因子快照</h2>
        <p>全市场日扫读模型 · Alpha101 / Alpha158 落库台账</p>
      </div>
      <div class="acts">
        <el-button type="primary" :loading="scanLoading" @click="handleScan" v-hasPermi="['quant:strategy:run']">立即日扫</el-button>
        <el-button @click="$router.push('/trade/research/factor')">因子分析</el-button>
        <el-button :loading="loading" @click="load">刷新</el-button>
      </div>
    </div>

    <el-row :gutter="12" class="summary-row">
      <el-col :xs="12" :sm="6">
        <div class="sum-card">
          <div class="n">{{ displaySummary.count }}</div>
          <div class="l">{{ marketFilter ? `${marketLabel(marketFilter)}快照条数` : '快照条数' }}</div>
        </div>
      </el-col>
      <el-col :xs="12" :sm="6">
        <div class="sum-card">
          <div class="n">{{ displaySummary.alpha101Total ?? '--' }}</div>
          <div class="l">Alpha101 覆盖</div>
        </div>
      </el-col>
      <el-col :xs="12" :sm="6">
        <div class="sum-card">
          <div class="n">{{ displaySummary.alpha158Total ?? '--' }}</div>
          <div class="l">Alpha158 覆盖</div>
        </div>
      </el-col>
      <el-col :xs="12" :sm="6">
        <div class="sum-card">
          <div class="n muted">{{ displaySummary.asOf || '--' }}</div>
          <div class="l">最近扫描 {{ displaySummary.source || '落库快照' }}</div>
        </div>
      </el-col>
    </el-row>

    <div v-if="hint" class="snap-hint">{{ hint }}</div>

    <el-card shadow="never">
      <template #header>
        <div class="panel-header">
          <span>因子快照列表</span>
          <div class="header-filters">
            <el-radio-group v-model="marketFilter" size="small">
              <el-radio-button label="">全部</el-radio-button>
              <el-radio-button label="US">美股</el-radio-button>
              <el-radio-button label="HK">港股</el-radio-button>
              <el-radio-button label="CN">A股</el-radio-button>
            </el-radio-group>
            <el-radio-group v-model="limit" size="small" @change="loadSnapshots">
              <el-radio-button :label="40">40</el-radio-button>
              <el-radio-button :label="80">80</el-radio-button>
              <el-radio-button :label="120">120</el-radio-button>
            </el-radio-group>
          </div>
        </div>
      </template>
      <el-table :data="filteredSnapshots" v-loading="loading" size="small" max-height="560">
        <el-table-column prop="symbol" label="标的" width="100"/>
        <el-table-column prop="market" label="市场" width="76">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ marketLabel(row.market) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="total" label="综合分" width="88" align="right">
          <template #default="{ row }">{{ formatScore(row.total) }}</template>
        </el-table-column>
        <el-table-column prop="riskLevel" label="风险" width="92">
          <template #default="{ row }">
            <el-tag size="small" :type="riskTone(row.riskLevel)">{{ riskLabel(row.riskLevel) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="trendDirection" label="趋势" width="88">
          <template #default="{ row }">
            <el-tag size="small" :type="trendTone(row.trendDirection)" effect="plain">{{ trendLabel(row.trendDirection) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="alpha101Count" label="Alpha101" width="92" align="center"/>
        <el-table-column prop="alpha158Count" label="Alpha158" width="92" align="center"/>
        <el-table-column prop="asOf" label="快照日" width="110"/>
        <el-table-column prop="createTime" label="入库时间" min-width="160"/>
        <template #empty>
          <el-empty :description="marketFilter ? `当前市场（${marketLabel(marketFilter)}）暂无 Alpha 因子快照` : '尚未生成 Alpha 因子快照，可点击「立即日扫」或等待定时任务'" :image-size="72"/>
        </template>
      </el-table>
    </el-card>
  </div>
</template>

<script setup name="QuantAlphaSnapshot">
import { listFactorSnapshots, runDailyFactorScan, getReadmodelOverview } from '@/api/quant'

const { proxy } = getCurrentInstance()
const loading = ref(false)
const scanLoading = ref(false)
const snapshots = ref([])
const marketFilter = ref('')
const limit = ref(80)
const hint = ref('')
const overview = ref({
  asOf: '',
  source: '',
  alpha101Total: null,
  alpha158Total: null
})

const filteredSnapshots = computed(() => {
  if (!marketFilter.value) return snapshots.value
  return snapshots.value.filter(row => normalizeMarketCode(row.market) === marketFilter.value)
})

const displaySummary = computed(() => {
  const rows = filteredSnapshots.value
  const useOverview = !marketFilter.value && overview.value.alpha101Total != null
  const fallbackAlpha101 = rows.length
    ? rows.reduce((sum, it) => sum + Number(it.alpha101Count || 0), 0)
    : null
  const fallbackAlpha158 = rows.length
    ? rows.reduce((sum, it) => sum + Number(it.alpha158Count || 0), 0)
    : null
  let latestAsOf = ''
  for (const row of rows) {
    const candidate = String(row.asOf || row.createTime || '').trim()
    if (candidate && candidate > latestAsOf) latestAsOf = candidate
  }
  return {
    count: rows.length,
    alpha101Total: useOverview ? overview.value.alpha101Total : fallbackAlpha101,
    alpha158Total: useOverview ? overview.value.alpha158Total : fallbackAlpha158,
    asOf: (!marketFilter.value && overview.value.asOf) || latestAsOf || '',
    source: (!marketFilter.value && overview.value.asOf && overview.value.source) || (rows.length ? '落库快照' : '读模型')
  }
})

function normalizeMarketCode(m) {
  const u = String(m || '').trim().toUpperCase()
  if (u === 'A' || u === 'SH' || u === 'SZ' || u === 'CSI') return 'CN'
  if (u === 'HKEX') return 'HK'
  return u
}

function marketLabel(m) {
  return { US: '美股', HK: '港股', CN: 'A股' }[normalizeMarketCode(m)] || m || '--'
}

function formatScore(v) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isNaN(n) ? v : n.toFixed(1)
}

function riskTone(level) {
  const v = String(level || '').toLowerCase()
  if (v.includes('high') || v.includes('danger') || v.includes('高')) return 'danger'
  if (v.includes('medium') || v.includes('warn') || v.includes('中')) return 'warning'
  if (v.includes('low') || v.includes('safe') || v.includes('低')) return 'success'
  return 'info'
}

function riskLabel(level) {
  if (!level) return '--'
  const v = String(level).trim().toLowerCase()
  const map = {
    low: '低风险',
    safe: '低风险',
    medium: '中风险',
    med: '中风险',
    moderate: '中风险',
    warn: '中风险',
    high: '高风险',
    danger: '高风险',
    extreme: '极高风险',
    critical: '极高风险'
  }
  return map[v] || level
}

function trendLabel(dir) {
  if (!dir) return '--'
  const v = String(dir).trim().toLowerCase()
  const map = {
    up: '上行',
    uptrend: '上行',
    bullish: '偏多',
    strong_up: '强势上行',
    down: '下行',
    downtrend: '下行',
    bearish: '偏空',
    strong_down: '弱势下行',
    sideways: '震荡',
    neutral: '中性',
    flat: '横盘',
    consolidation: '震荡'
  }
  return map[v] || dir
}

function trendTone(dir) {
  const v = String(dir || '').trim().toLowerCase()
  if (v.includes('up') || v.includes('bull') || v.includes('多') || v.includes('升')) return 'danger'
  if (v.includes('down') || v.includes('bear') || v.includes('空') || v.includes('降')) return 'success'
  return 'info'
}

function applyOverview(data) {
  const factorScan = data?.factorScan || {}
  const items = factorScan.items || []
  const srcMap = { scheduled: '定时', db_snapshot: '落库快照' }
  const alpha101Total = factorScan.alpha101Total != null
    ? Number(factorScan.alpha101Total)
    : (items.length ? items.reduce((sum, it) => sum + Number(it.alpha101Count || 0), 0) : null)
  const alpha158Total = factorScan.alpha158Total != null
    ? Number(factorScan.alpha158Total)
    : (items.length ? items.reduce((sum, it) => sum + Number(it.alpha158Count || 0), 0) : null)
  overview.value = {
    asOf: factorScan.asOf || data?.refreshTime || '',
    source: srcMap[data?.source] || (items.length ? '实时' : ''),
    alpha101Total: Number.isFinite(alpha101Total) ? alpha101Total : null,
    alpha158Total: Number.isFinite(alpha158Total) ? alpha158Total : null
  }
}

async function loadSnapshots() {
  loading.value = true
  try {
    const res = await listFactorSnapshots(limit.value)
    snapshots.value = res.data || []
    if (snapshots.value.length) {
      hint.value = `已加载 ${snapshots.value.length} 条快照（最多 ${limit.value}）`
    } else {
      hint.value = '暂无落库快照 · 定时任务或手动日扫后会写入读模型'
    }
  } finally {
    loading.value = false
  }
}

async function loadOverview() {
  try {
    const res = await getReadmodelOverview()
    applyOverview(res.data || {})
  } catch {
    /* 读模型未就绪时保持空态 */
  }
}

async function load() {
  await Promise.all([loadSnapshots(), loadOverview()])
}

async function handleScan() {
  scanLoading.value = true
  try {
    const res = await runDailyFactorScan('balanced')
    const jobId = res.data && res.data.jobId
    if (jobId) {
      proxy.$modal.msgSuccess(res.msg || '已入队')
      const { pollMarketJob } = await import('@/api/market')
      const ticket = await pollMarketJob(jobId)
      if (ticket.status === 'failed') {
        proxy.$modal.msgError(ticket.error || '日扫失败')
        return
      }
    }
    proxy.$modal.msgSuccess(res.msg || '日扫完成')
    await load()
  } finally {
    scanLoading.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.page-hero{display:flex;justify-content:space-between;align-items:center;margin-bottom:16px;flex-wrap:wrap;gap:10px}
.page-hero h2{margin:0 0 4px;color:var(--text-emphasis)}
.page-hero p{margin:0;color:var(--text-muted);font-size:13px}
.acts{display:flex;gap:8px;flex-wrap:wrap}
.summary-row{margin-bottom:12px}
.sum-card{background:var(--el-bg-color);border:1px solid var(--el-border-color-lighter);border-radius:10px;padding:14px 16px;text-align:center}
.sum-card .n{font-size:24px;font-weight:700;color:var(--text-emphasis)}
.sum-card .n.muted{font-size:14px;font-weight:600}
.sum-card .l{margin-top:6px;font-size:12px;color:var(--text-muted)}
.snap-hint{font-size:12px;color:var(--text-muted);margin:-4px 0 12px}
.panel-header{display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap}
.header-filters{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
</style>
