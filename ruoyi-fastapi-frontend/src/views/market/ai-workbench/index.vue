<template>
  <div class="app-container">
    <div class="page-hero">
      <div>
        <h2>AI研判</h2>
        <p>单标的研判 + 批量扫描任务历史</p>
      </div>
    </div>
    <el-tabs v-model="tab">
      <el-tab-pane label="单标的" name="single">
        <el-form :inline="true" class="mb16 ai-form">
          <el-form-item label="标的">
            <el-select v-model="symbol" filterable class="sym-sel" style="width: 160px" @change="onSymbol">
              <el-option v-for="i in instruments" :key="i.symbol + '|' + (i.market || '')" :label="i.symbol + ' ' + i.name" :value="i.symbol" />
            </el-select>
          </el-form-item>
          <el-form-item label="市场">
            <el-select v-model="market" style="width: 100px" @change="onMarketChange">
              <el-option label="US" value="US" />
              <el-option label="HK" value="HK" />
              <el-option label="CN" value="CN" />
            </el-select>
          </el-form-item>
          <el-form-item label="天数"><el-input-number v-model="days" :min="30" :max="365" /></el-form-item>
          <el-form-item class="btn-item">
            <el-button type="primary" :loading="loading" @click="runAi">开始研判</el-button>
            <el-button type="success" plain :loading="oneshotLoading" @click="runOneshot">One-Shot 全景</el-button>
            <el-button @click="loadLatest">最新结论</el-button>
          </el-form-item>
        </el-form>
        <el-row :gutter="16">
          <el-col :md="10" :xs="24">
            <el-card shadow="never" v-loading="loading">
              <template #header>报价快照</template>
              <el-descriptions :column="1" border size="small">
                <el-descriptions-item label="标的">{{ symbol }} ({{ market }})</el-descriptions-item>
                <el-descriptions-item label="最新价">{{ snap.price ?? '--' }}</el-descriptions-item>
                <el-descriptions-item label="K线条数">{{ snap.klineCount ?? '--' }}</el-descriptions-item>
                <el-descriptions-item label="模型">{{ result.modelName || snap.modelName || '--' }}</el-descriptions-item>
                <el-descriptions-item label="研判时间">{{ displayAnalysisTime || '--' }}</el-descriptions-item>
              </el-descriptions>
            </el-card>
          </el-col>
          <el-col :md="14" :xs="24">
            <el-card shadow="never" v-loading="loading">
              <template #header>
                <div class="card-head">
                  <span>研判结论</span>
                  <span v-if="displayAnalysisTime" class="muted">研判时间 {{ displayAnalysisTime }}</span>
                </div>
              </template>
              <el-space wrap class="mb8">
                <el-tag v-if="result.recommendation || result.finalDecision">{{ result.recommendation || result.finalDecision }}</el-tag>
                <el-tag v-if="result.stance || result.trend" type="info" effect="plain">{{ result.stance || result.trend }}</el-tag>
                <span v-if="result.confidence != null || result.finalConfidence != null">置信度 {{ result.confidence ?? result.finalConfidence }}%</span>
              </el-space>
              <div class="sum">{{ result.summary || '暂无结论' }}</div>
              <div class="sub" v-if="result.indicatorReview"><b>指标：</b>{{ result.indicatorReview }}</div>
              <div class="sub" v-if="result.sentimentReview"><b>舆情：</b>{{ result.sentimentReview }}</div>
              <div class="sub" v-if="result.operationAdvice || result.advice"><b>操作：</b>{{ result.operationAdvice || result.advice }}</div>
              <div class="sub" v-if="result.riskWarning"><b>风险：</b>{{ result.riskWarning }}</div>
            </el-card>
          </el-col>
        </el-row>
      </el-tab-pane>
      <el-tab-pane label="投研顾问" name="consultant">
        <el-form class="mb16">
          <el-form-item label="问题">
            <el-input v-model="consultantQuestion" type="textarea" :rows="3" placeholder="例如：分析一下当前持仓风险与调仓建议" />
          </el-form-item>
          <el-form-item>
            <el-button type="primary" :loading="consultantLoading" @click="runConsultant">咨询顾问</el-button>
          </el-form-item>
        </el-form>
        <el-card shadow="never" v-loading="consultantLoading">
          <div class="sum" style="white-space: pre-wrap">{{ consultantReply || '顾问会结合长桥持仓给出建议' }}</div>
        </el-card>
      </el-tab-pane>
      <el-tab-pane label="批量扫描" name="batch">
        <el-form :inline="true" class="mb16">
          <el-form-item label="市场">
            <el-select v-model="batchMarket" style="width: 100px">
              <el-option label="US" value="US" />
              <el-option label="HK" value="HK" />
              <el-option label="CN" value="CN" />
            </el-select>
          </el-form-item>
          <el-form-item><span class="muted">默认该市场前 8 个非指数标的（耗时较长）</span></el-form-item>
          <el-form-item>
            <el-button type="primary" :loading="batchLoading" @click="runBatch">启动批量研判</el-button>
            <el-button @click="loadBatches">刷新历史</el-button>
          </el-form-item>
        </el-form>
        <el-row :gutter="16">
          <el-col :md="10" :xs="24">
            <el-table :data="batches" size="small" @row-click="showBatch" highlight-current-row class="batch-table">
              <el-table-column prop="batchId" label="批次" width="80" :fixed="isPhone ? 'left' : false" />
              <el-table-column prop="successCount" label="成功" width="70" />
              <el-table-column prop="symbolsCount" label="总数" width="70" />
              <el-table-column prop="summary" label="摘要" min-width="120" />
              <el-table-column prop="createTime" label="时间" width="160" />
            </el-table>
          </el-col>
          <el-col :md="14" :xs="24">
            <el-table :data="batchItems" size="small" v-loading="batchLoading">
              <el-table-column prop="symbol" label="标的" width="100" :fixed="isPhone ? 'left' : false" />
              <el-table-column prop="decision" label="结论" width="100" />
              <el-table-column prop="confidence" label="置信" width="80" />
              <el-table-column prop="summary" label="摘要" min-width="200" show-overflow-tooltip />
              <el-table-column prop="status" label="状态" width="70">
                <template #default="{ row }">
                  <el-tag size="small" :type="['0', 'ok', 'success'].includes(String(row.status)) ? 'success' : 'danger'">{{ ['0', 'ok', 'success'].includes(String(row.status)) ? 'OK' : '失败' }}</el-tag>
                </template>
              </el-table-column>
            </el-table>
          </el-col>
        </el-row>
      </el-tab-pane>
    </el-tabs>
  </div>
</template>

<script setup name="MarketAiWorkbench">
import { listInstrument, aiAnalyze, getLatestAi, getKline, pollMarketJob } from '@/api/market'
import { formatBeijingTime } from '@/utils/beijingTime'
import { useIsPhone } from '@/composables/useIsPhone'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'
const isPhone = useIsPhone()
const symbolReq = useLatestRequest()
import { runAiBatch, listAiBatches, listAiBatchItems } from '@/api/trade'
import { analyzeOneshot, chatConsultant } from '@/api/ai/chat'

const route = useRoute()
const { proxy } = getCurrentInstance()
const tab = ref('single')
const instruments = ref([])
const symbol = ref(route.query.symbol || 'AAPL')
const market = ref(route.query.market || 'US')
const days = ref(120)
const loading = ref(false)
const result = ref({})
const snap = ref({})
const batchMarket = ref('US')
const batchLoading = ref(false)
const batches = ref([])
const batchItems = ref([])
const oneshotLoading = ref(false)
const consultantLoading = ref(false)
const consultantQuestion = ref('分析一下我当前的持仓风险与调仓建议')
const consultantReply = ref('')

const displayAnalysisTime = computed(() => {
  const raw = result.value?.analysisTime || result.value?.createTime || result.value?.updateTime || ''
  if (!raw) return ''
  return formatBeijingTime(raw) || String(raw)
})

async function loadInst() {
  const res = await listInstrument()
  instruments.value = res.data || []
}
async function loadSymbolData() {
  const { isLatest } = symbolReq.next()
  loading.value = true
  try {
    const [klineRes, latestRes] = await Promise.allSettled([
      getKline({ symbol: symbol.value, market: market.value, start: '-' + days.value + 'd', stop: 'now()' }),
      getLatestAi(symbol.value, { market: market.value })
    ])
    if (!isLatest()) return
    if (klineRes.status === 'fulfilled') {
      const kl = (klineRes.value?.data && klineRes.value.data.klines) || []
      snap.value = { klineCount: kl.length, price: kl.length ? kl[kl.length - 1].close : null }
    } else if (!isCanceledError(klineRes.reason)) {
      snap.value = {}
    }
    if (latestRes.status === 'fulfilled') {
      const d = latestRes.value?.data || {}
      if (!d.summary && d.summaryText) d.summary = d.summaryText
      result.value = d
    } else if (!isCanceledError(latestRes.reason)) {
      result.value = {}
    }
  } finally {
    if (isLatest()) loading.value = false
  }
}
async function onSymbol() {
  const m = instruments.value.find(i => i.symbol === symbol.value)
  if (m && m.market) market.value = m.market
  snap.value = {}
  result.value = {}
  await loadSymbolData()
}
async function onMarketChange() {
  snap.value = {}
  result.value = {}
  await loadSymbolData()
}
async function loadSnap() {
  const res = await getKline({ symbol: symbol.value, market: market.value, start: '-' + days.value + 'd', stop: 'now()' })
  const kl = (res.data && res.data.klines) || []
  snap.value = { klineCount: kl.length, price: kl.length ? kl[kl.length - 1].close : null }
}
async function runAi() {
  loading.value = true
  try {
    await proxy.$modal.withLoading('研判中…', async () => {
      await loadSnap()
      const res = await aiAnalyze(
        { symbol: symbol.value, market: market.value, days: days.value },
        { skipPageLoading: true }
      )
      const data = res.data || {}
      if (data.accepted || data.jobId) {
        proxy.$modal.msgSuccess(res.msg || '已入队')
        if (data.jobId) {
          const ticket = await pollMarketJob(data.jobId)
          if (ticket.status === 'failed') {
            proxy.$modal.msgError(ticket.error || '研判失败')
            return
          }
        }
        await loadLatest()
        return
      }
      result.value = data
      snap.value = {
        ...snap.value,
        modelName: result.value.modelName,
        price: result.value.price ?? snap.value.price,
        klineCount: result.value.klineCount ?? snap.value.klineCount
      }
      proxy.$modal.msgSuccess(result.value.message || '完成')
    })
  } finally {
    loading.value = false
  }
}
async function runOneshot() {
  oneshotLoading.value = true
  try {
    const res = await proxy.$modal.withLoading('研判中…', () =>
      analyzeOneshot({ symbol: symbol.value, market: market.value }, { skipPageLoading: true })
    )
    const data = res.data || {}
    if (!data.ok) {
      proxy.$modal.msgError(data.message || 'One-Shot 失败')
      return
    }
    const parsed = data.result || {}
    result.value = {
      modelName: data.modelName,
      finalDecision: parsed.decision,
      trend: parsed.decision,
      summary: parsed.trend_summary,
      trendSummary: parsed.trend_summary,
      advice: parsed.operation_advice,
      operationAdvice: parsed.operation_advice,
      support: (parsed.support_levels || []).join(' / '),
      resistance: (parsed.resistance_levels || []).join(' / '),
      riskWarning: parsed.risk_level,
      confidence: parsed.confidence,
      score: parsed.score
    }
    proxy.$modal.msgSuccess('One-Shot 研判完成')
  } finally {
    oneshotLoading.value = false
  }
}
async function runConsultant() {
  consultantLoading.value = true
  try {
    const res = await chatConsultant({ message: consultantQuestion.value, history: [] })
    const data = res.data || {}
    if (!data.ok) {
      proxy.$modal.msgError(data.message || '顾问咨询失败')
      return
    }
    consultantReply.value = data.reply || ''
  } finally {
    consultantLoading.value = false
  }
}
async function loadLatest() {
  const { isLatest } = symbolReq.next()
  loading.value = true
  try {
    const res = await getLatestAi(symbol.value, { market: market.value })
    if (!isLatest()) return
    result.value = res.data || {}
    if (!result.value.summary && result.value.summaryText) result.value.summary = result.value.summaryText
  } finally {
    if (isLatest()) loading.value = false
  }
}
async function loadBatches() {
  const res = await listAiBatches()
  batches.value = res.data || []
}
async function runBatch() {
  batchLoading.value = true
  try {
    await proxy.$modal.withLoading('研判中…', async () => {
      const res = await runAiBatch({ market: batchMarket.value, days: 90 }, { skipPageLoading: true })
      const data = res.data || {}
      if (data.accepted || data.jobId) {
        proxy.$modal.msgSuccess(res.msg || '已入队')
        if (data.jobId) {
          const ticket = await pollMarketJob(data.jobId)
          if (ticket.status === 'failed') {
            proxy.$modal.msgError(ticket.error || '批量研判失败')
            return
          }
        }
        await loadBatches()
        return
      }
      proxy.$modal.msgSuccess(res.msg || '批量完成')
      await loadBatches()
      if (data.batchId) await showBatch({ batchId: data.batchId })
    })
  } finally {
    batchLoading.value = false
  }
}
async function showBatch(row) {
  if (!row || !row.batchId) return
  batchLoading.value = true
  try {
    const res = await listAiBatchItems(row.batchId)
    batchItems.value = res.data || []
  } finally {
    batchLoading.value = false
  }
}
onMounted(async () => {
  await loadInst()
  if (!route.query.market) {
    const m = instruments.value.find(i => i.symbol === symbol.value)
    if (m && m.market) market.value = m.market
  }
  await Promise.allSettled([loadSymbolData(), loadBatches()])
})
onBeforeUnmount(() => {
  symbolReq.cancel()
})
</script>

<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.page-hero { margin-bottom: 12px; }
.page-hero h2 { margin: 0 0 4px; color: var(--text-emphasis); }
.page-hero p { margin: 0; color: var(--text-muted); font-size: 13px; }
.mb16 { margin-bottom: 16px; }
.mb8 { margin-bottom: 8px; }
.sum { line-height: 1.7; color: var(--text-secondary); white-space: pre-wrap; }
.sub { margin-top: 10px; font-size: 13px; color: var(--text-muted); }
.muted { color: var(--text-muted); font-size: 12px; }
.card-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }

@include m.phone {
  .page-hero h2 { font-size: var(--m-fs-xl); }
  .mb16 { margin-bottom: 10px; }
  .sym-sel { width: 100% !important; }
  .btn-item :deep(.el-form-item__content) { display: grid; grid-template-columns: 1fr 1fr; gap: 8px;
    .el-button { margin-left: 0; height: var(--m-tap); }
    .el-button:first-child { grid-column: 1 / -1; }
  }
  :deep(.el-input-number) { width: 100%; }
  .el-row > .el-col + .el-col { margin-top: 10px; }
  .sum { font-size: 14px; }
  .sub { font-size: 13px; line-height: 1.6; }
  .batch-table { margin-bottom: 10px; }
}
</style>
