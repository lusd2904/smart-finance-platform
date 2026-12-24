<template>
  <div class="app-container risk-page">
    <div class="page-hero">
      <div>
        <h2>风险概览</h2>
        <p>组合尾部风险、熔断事件、模型漂移与系统治理聚合视图</p>
      </div>
      <div>
        <el-button type="primary" :loading="loading" icon="Refresh" @click="loadData">刷新</el-button>
        <el-button @click="$router.push('/trade/account/risk')">完整风控</el-button>
        <el-button @click="$router.push('/trade/strategy/strategy')">策略中心</el-button>
      </div>
    </div>

    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :sm="12" :lg="6" v-for="c in cards" :key="c.label">
        <div class="risk-card" :class="c.tone">
          <div class="label">{{ c.label }}</div>
          <div class="value">{{ c.value }}</div>
        </div>
      </el-col>
    </el-row>
    <el-alert
      v-if="hasMlAlert"
      type="error"
      show-icon
      :closable="false"
      :title="`ML 模型漂移告警：最近趋势中检测到 ${mlDriftStats.severe} 条严重漂移/概念漂移、${mlDriftStats.gateFailed} 条门控失败，请复核模型参数与特征稳定性。`"
      class="mb16"
    />
    <el-alert
      v-if="riskDataUnavailable"
      type="warning"
      show-icon
      :closable="false"
      title="部分风险数据接口请求失败；相关风险状态显示为未知，请点击下方对应模块或右上角刷新重试。"
      class="mb16"
    />

    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :lg="12">
        <el-card shadow="never">
          <template #header>
            <div class="panel-header">
              <span>近期高影响宏观事件</span>
              <div class="header-right">
                <el-tag :type="macroError ? 'danger' : 'warning'">{{ macroError ? '加载失败' : `${macroRows.length} 条` }}</el-tag>
                <el-button v-if="macroError" link type="primary" size="small" @click="loadData">重试</el-button>
              </div>
            </div>
          </template>
          <el-table v-if="macroRows.length" :data="macroRows" size="small">
            <el-table-column prop="eventDate" label="日期" width="120" />
            <el-table-column label="事件" min-width="180">
              <template #default="{ row }">{{ row.title || '--' }}</template>
            </el-table-column>
            <el-table-column prop="market" label="市场" width="90" />
            <el-table-column prop="impactLevel" label="影响" width="90" />
          </el-table>
          <el-empty v-else :description="macroError ? `宏观日历加载失败：${macroError}` : '暂无近期高影响事件'" :image-size="48">
            <el-button v-if="macroError" size="small" type="primary" plain @click="loadData">重新加载</el-button>
          </el-empty>
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="12">
        <el-card shadow="never">
          <template #header>
            <div class="panel-header">
              <span>选股逻辑证伪 / 止损触发</span>
              <el-button v-if="falsificationError" link type="primary" size="small" @click="loadData">重试</el-button>
            </div>
          </template>
          <el-table v-if="triggeredRows.length" :data="triggeredRows" size="small">
            <el-table-column prop="symbol" label="标的" width="100" />
            <el-table-column label="触发项" min-width="180">
              <template #default="{ row }">{{ row.reason || row.triggerMetric || '--' }}</template>
            </el-table-column>
            <el-table-column prop="checkDate" label="核验日期" width="150" />
          </el-table>
          <el-empty v-else :description="falsificationError ? `证伪数据加载失败：${falsificationError}` : '近期无已触发预警'" :image-size="48">
            <el-button v-if="falsificationError" size="small" type="primary" plain @click="loadData">重新加载</el-button>
          </el-empty>
        </el-card>
      </el-col>
    </el-row>

    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :lg="12">
        <el-card shadow="never" v-loading="loading">
          <template #header>
            <div class="panel-header">
              <span>24h 高危事件与熔断</span>
              <div class="header-right">
                <el-tag :type="eventsError ? 'warning' : circuitRows.length ? 'danger' : 'success'">
                  {{ eventsError ? '加载失败' : circuitRows.length ? `${circuitRows.length} 条高危` : '无活跃高危' }}
                </el-tag>
                <el-button v-if="eventsError" link type="primary" size="small" @click="loadData">重试</el-button>
              </div>
            </div>
          </template>
          <el-table v-if="circuitRows.length" :data="circuitRows" size="small">
            <el-table-column prop="symbol" label="标的" width="105" />
            <el-table-column prop="market" label="市场" width="68" />
            <el-table-column label="事件" min-width="140" show-overflow-tooltip>
              <template #default="{ row }">{{ row.repTitle || row.eventType || '--' }}</template>
            </el-table-column>
            <el-table-column label="Burst Z" width="84" align="right">
              <template #default="{ row }">{{ fmtNum(row.burstZscore) }}</template>
            </el-table-column>
            <el-table-column label="核验" width="96">
              <template #default="{ row }">{{ row.verificationState || '--' }}</template>
            </el-table-column>
          </el-table>
          <el-empty v-else :description="eventsError ? `高危事件加载失败：${eventsError}` : '最近24小时没有高危熔断事件'" :image-size="50">
            <el-button v-if="eventsError" size="small" type="primary" plain @click="loadData">重新加载</el-button>
          </el-empty>
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="12">
        <el-card shadow="never">
          <template #header>
            <div class="panel-header">
              <span>ML 漂移趋势</span>
              <div class="header-right">
                <span>{{ mlTrendAsOf || '--' }}</span>
                <el-button v-if="mlTrendError" link type="primary" size="small" @click="loadData">重试</el-button>
              </div>
            </div>
          </template>
          <el-table v-if="mlTrendRows.length" :data="mlTrendRows" size="small">
            <el-table-column prop="asOf" label="日期" width="110" />
            <el-table-column prop="market" label="市场" width="70" />
            <el-table-column label="PSI" width="85" align="right">
              <template #default="{ row }">{{ fmtNum(row.psiMax, 3) }}</template>
            </el-table-column>
            <el-table-column label="RankIC" width="90" align="right">
              <template #default="{ row }">{{ fmtNum(row.rankIcMean, 4) }}</template>
            </el-table-column>
            <el-table-column label="概念漂移" width="90" align="center">
              <template #default="{ row }">
                <el-tag v-if="toBool(row.conceptDrift) === true" size="small" type="danger" effect="plain">是</el-tag>
                <span v-else-if="toBool(row.conceptDrift) === false">否</span>
                <span v-else>--</span>
              </template>
            </el-table-column>
            <el-table-column label="门控" width="85" align="center">
              <template #default="{ row }">
                <el-tag v-if="toBool(row.gatePassed) === true" size="small" type="success" effect="plain">通过</el-tag>
                <el-tag v-else-if="toBool(row.gatePassed) === false" size="small" type="danger" effect="plain">失败</el-tag>
                <span v-else>未知</span>
              </template>
            </el-table-column>
            <el-table-column label="漂移状态" min-width="100">
              <template #default="{ row }">
                <el-tag size="small" :type="driftStatusTone(row)" effect="plain">{{ driftStatusLabel(row) }}</el-tag>
              </template>
            </el-table-column>
          </el-table>
          <el-empty v-else :description="mlTrendError ? `ML 漂移趋势加载失败：${mlTrendError}` : '暂无模型漂移趋势'" :image-size="50">
            <el-button v-if="mlTrendError" size="small" type="primary" plain @click="loadData">重新加载</el-button>
          </el-empty>
        </el-card>
      </el-col>
      <el-col :xs="24" class="mt12">
        <el-card shadow="never">
          <template #header>
            <div class="panel-header">
              <span>系统治理与 A/B 降级</span>
              <div class="header-right">
                <el-tag :type="governanceError || governanceDegraded ? 'warning' : 'success'">
                  {{ governanceError ? '加载失败' : governanceDegraded ? '降级中' : '正常' }}
                </el-tag>
                <el-button v-if="governanceError" link type="primary" size="small" @click="loadData">重试</el-button>
              </div>
            </div>
          </template>
          <el-empty v-if="governanceError" :description="`系统治理接口请求失败：${governanceError}`" :image-size="48">
            <el-button size="small" type="primary" plain @click="loadData">重新加载</el-button>
          </el-empty>
          <el-descriptions v-else :column="isPhone ? 1 : 3" border size="small">
            <el-descriptions-item label="治理状态">{{ governance.status || governance.state || (hasGovernanceRecords ? '正常' : '暂无治理记录') }}</el-descriptions-item>
            <el-descriptions-item label="A/B 状态">{{ governance.abStatus || governance.ab?.status || '--' }}</el-descriptions-item>
            <el-descriptions-item label="降级原因">{{ governance.degradeReason || governance.ab?.degradeReason || '--' }}</el-descriptions-item>
            <el-descriptions-item label="组合 CVaR95">{{ fmtRisk(governance.cvar95 ?? governance.portfolio?.cvar95) }}</el-descriptions-item>
            <el-descriptions-item label="Regime">{{ governance.regime || governance.portfolio?.regime || '--' }}</el-descriptions-item>
            <el-descriptions-item label="治理记录">Rollout {{ governance.rollout?.length || 0 }} · 情绪评估 {{ governance.sentimentEvaluations?.length || 0 }} · Universe {{ governance.universe?.length || 0 }}</el-descriptions-item>
            <el-descriptions-item label="数据时间">{{ governance.asOf || governance.updateTime || '--' }}</el-descriptions-item>
          </el-descriptions>
        </el-card>
      </el-col>
    </el-row>

    <el-card shadow="never" v-loading="loading">
      <template #header>
        <div class="panel-header">
          <span>最近策略信号</span>
          <div class="header-right">
            <el-button v-if="signalsError" link type="primary" size="small" @click="loadData">重试</el-button>
            <el-button link type="primary" @click="$router.push('/trade/research/scan-result')">扫描结果</el-button>
          </div>
        </div>
      </template>
      <el-table v-if="signals.length" :data="signals" stripe>
        <el-table-column :label="isPerSymbolSignals ? '编号' : '运行ID'" width="100">
          <template #default="{ row }">{{ row.runId ?? row.id ?? '--' }}</template>
        </el-table-column>
        <el-table-column :label="isPerSymbolSignals ? '标的' : '周期'" min-width="120">
          <template #default="{ row }">{{ row.cycleId || row.symbol || '--' }}</template>
        </el-table-column>
        <el-table-column label="策略配置" width="130">
          <template #default="{ row }">{{ profileLabel(row.strategyProfile || row.profile) }}</template>
        </el-table-column>
        <el-table-column :label="isPerSymbolSignals ? '信号' : '标的数'" width="100" align="center">
          <template #default="{ row }">
            <template v-if="row.symbolsCount != null">{{ row.symbolsCount }}</template>
            <el-tag v-else-if="row.signal" size="small" :type="signalTagType(row.signal)" effect="plain">{{ signalLabel(row.signal) }}</el-tag>
            <span v-else>--</span>
          </template>
        </el-table-column>
        <el-table-column :label="isPerSymbolSignals ? '评分' : '信号数'" width="100" align="right">
          <template #default="{ row }">{{ row.signalCount != null ? row.signalCount : (row.score != null ? fmtNum(row.score) : '--') }}</template>
        </el-table-column>
        <el-table-column v-if="isPerSymbolSignals" label="说明" min-width="180" show-overflow-tooltip>
          <template #default="{ row }">{{ row.reason || '--' }}</template>
        </el-table-column>
        <el-table-column label="运行时间" width="170">
          <template #default="{ row }">{{ row.createTime || '--' }}</template>
        </el-table-column>
      </el-table>
      <el-empty v-else-if="!loading" :description="signalsError ? `策略信号加载失败：${signalsError}` : '暂无信号，请先运行策略扫描'">
        <el-button v-if="signalsError" size="small" type="primary" plain @click="loadData">重新加载</el-button>
      </el-empty>
    </el-card>
  </div>
</template>

<script setup name="QuantRisk">
import { listStrategyHistory } from '@/api/quant'
import { getAlgoEventClusters, getAlgoMlEvalTrend, getAlgoGovernance } from '@/api/market/phase4Insights'
import { getMacroCalendar, getPickFalsification, field, isTriggered } from '@/api/market/phase5Signals'
import { useIsPhone } from '@/composables/useIsPhone'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'
import { expandEventClusterImpacts, fmtRatioAsPct } from '@/utils/symbolKey'

const loading = ref(false)
const isPhone = useIsPhone()
const signals = ref([])
const circuitRows = ref([])
const mlTrendRows = ref([])
const mlTrendAsOf = ref('')
const governance = ref({})
const macroRows = ref([])
const triggeredRows = ref([])

const eventsError = ref('')
const governanceError = ref('')
const macroError = ref('')
const falsificationError = ref('')
const mlTrendError = ref('')
const signalsError = ref('')

const latestReq = useLatestRequest()

function toBool(v) {
  if (typeof v === 'boolean') return v
  if (typeof v === 'number') return v !== 0
  if (v == null || v === '') return null
  const s = String(v).trim().toLowerCase()
  if (s === '1' || s === 'true' || s === 'yes') return true
  if (s === '0' || s === 'false' || s === 'no') return false
  return null
}

function driftStatusLabel(row) {
  const raw = String(row?.status || '').trim()
  if (raw) {
    const map = {
      ok: '正常',
      normal: '正常',
      healthy: '正常',
      warn: '轻度漂移',
      warning: '轻度漂移',
      drift: '严重漂移',
      severe: '严重漂移',
      severe_drift: '严重漂移',
      critical: '严重漂移',
      failed: '门控失败',
      gate_failed: '门控失败'
    }
    return map[raw.toLowerCase()] || raw
  }
  const psi = Number(row?.psiMax)
  const drift = toBool(row?.conceptDrift)
  const gate = toBool(row?.gatePassed)
  if ((Number.isFinite(psi) && psi >= 0.25) || drift === true) return '严重漂移'
  if (gate === false) return '门控失败'
  if (Number.isFinite(psi) && psi >= 0.1) return '轻度漂移'
  return '正常'
}

function driftStatusTone(row) {
  const lbl = driftStatusLabel(row)
  if (/严重|失败|危|fail|severe|critical|drift/i.test(lbl)) return 'danger'
  if (/轻度|警|warn/i.test(lbl)) return 'warning'
  return 'success'
}

function profileLabel(code) {
  const map = { conservative: '保守型', balanced: '均衡型', aggressive: '激进型' }
  return map[String(code || '').toLowerCase()] || code || '--'
}

function signalLabel(sig) {
  const s = String(sig || '').toUpperCase()
  if (s === 'BUY' || s === 'STRONG_BUY') return '买入'
  if (s === 'SELL' || s === 'STRONG_SELL') return '卖出'
  if (s === 'HOLD' || s === 'NEUTRAL') return '观望'
  return sig || '--'
}

function signalTagType(sig) {
  const s = String(sig || '').toUpperCase()
  if (s.includes('BUY')) return 'danger'
  if (s.includes('SELL')) return 'success'
  return 'info'
}

const isPerSymbolSignals = computed(() =>
  signals.value.some((r) => r && (r.symbol != null || r.profile != null || (r.id != null && r.runId == null)))
)

const mlDriftStats = computed(() => {
  let severe = 0
  let gateFailed = 0
  for (const row of mlTrendRows.value) {
    const psi = Number(row?.psiMax)
    const drift = toBool(row?.conceptDrift)
    const gate = toBool(row?.gatePassed)
    const st = String(row?.status || '')
    if (gate === false) gateFailed += 1
    if ((Number.isFinite(psi) && psi >= 0.25) || drift === true || /severe|critical|drift/i.test(st)) {
      severe += 1
    }
  }
  return { severe, gateFailed }
})

const hasMlAlert = computed(() => mlDriftStats.value.severe > 0 || mlDriftStats.value.gateFailed > 0)

const riskDataUnavailable = computed(() => Boolean(eventsError.value || governanceError.value || mlTrendError.value))
const hasGovernanceRecords = computed(() =>
  Boolean((governance.value.rollout || []).length || (governance.value.sentimentEvaluations || []).length || (governance.value.universe || []).length)
)
const governanceDegraded = computed(() =>
  Boolean(
    governance.value.degraded ||
    governance.value.ab?.degraded ||
    governance.value.rollout?.some(row => toBool(row.gatePassed) === false) ||
    /degrad|fallback|降级/i.test(String(governance.value.status || governance.value.state || ''))
  )
)

const cards = computed(() => {
  let driftCardVal = '监控中'
  let driftCardTone = 't-green'
  if (governanceError.value && mlTrendError.value) {
    driftCardVal = '未知'
    driftCardTone = 't-red'
  } else if (mlDriftStats.value.severe > 0) {
    driftCardVal = '严重漂移'
    driftCardTone = 't-red'
  } else if (mlDriftStats.value.gateFailed > 0) {
    driftCardVal = '门控失败'
    driftCardTone = 't-red'
  } else if (governanceDegraded.value) {
    driftCardVal = '需关注'
    driftCardTone = 't-red'
  } else if (governanceError.value || mlTrendError.value) {
    driftCardVal = '部分异常'
    driftCardTone = 't-red'
  }
  return [
    { label: '组合 CVaR95', value: governanceError.value ? '未知' : fmtRisk(governance.value.cvar95 ?? governance.value.portfolio?.cvar95), tone: 't-blue' },
    { label: 'Regime', value: governanceError.value ? '未知' : (governance.value.regime || governance.value.portfolio?.regime || '--'), tone: 't-purple' },
    { label: '24h 高危熔断', value: eventsError.value ? '未知' : circuitRows.value.length, tone: 't-red' },
    { label: '模型漂移状态', value: driftCardVal, tone: driftCardTone }
  ]
})

function fmtRisk(v) {
  return fmtRatioAsPct(v, 2)
}
function fmtNum(v, digits = 2) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(digits) : '--'
}
function rowsOf(res) {
  const d = res?.data
  return Array.isArray(d) ? d : (d?.items || d?.rows || d?.records || [])
}
function errText(result) {
  if (result.status !== 'rejected') return ''
  if (isCanceledError(result.reason)) return ''
  return result.reason?.message || '接口请求异常'
}

async function loadData() {
  const { signal, isLatest } = latestReq.next()
  loading.value = true
  const opts = { signal, silent: true }
  try {
    const [histResult, eventsResult, mlResult, govResult, macroResult, falsificationResult] = await Promise.allSettled([
      listStrategyHistory({ pageNum: 1, pageSize: 20 }),
      getAlgoEventClusters({ highRiskOnly: 1, hours: 24, limit: 50 }, opts),
      getAlgoMlEvalTrend({ limit: 30 }, opts),
      getAlgoGovernance(undefined, opts),
      getMacroCalendar({ highImpactOnly: 1, limit: 30 }, opts),
      getPickFalsification({ onlyTriggered: 1, days: 5, limit: 50 }, opts)
    ])
    if (!isLatest()) return

    signalsError.value = errText(histResult)
    eventsError.value = errText(eventsResult)
    mlTrendError.value = errText(mlResult)
    governanceError.value = errText(govResult)
    macroError.value = errText(macroResult)
    falsificationError.value = errText(falsificationResult)

    signals.value = histResult.status === 'fulfilled'
      ? (histResult.value?.rows || histResult.value?.data?.rows || (Array.isArray(histResult.value?.data) ? histResult.value.data : []))
      : []
    circuitRows.value = eventsResult.status === 'fulfilled'
      ? expandEventClusterImpacts(rowsOf(eventsResult.value), { onlyHighRisk: true })
      : []

    const mlData = mlResult.status === 'fulfilled' ? (mlResult.value?.data || {}) : {}
    mlTrendRows.value = mlResult.status === 'fulfilled' ? rowsOf(mlResult.value) : []
    mlTrendAsOf.value = mlData.asOf || mlTrendRows.value[0]?.asOf || ''

    const govData = govResult.status === 'fulfilled' ? (govResult.value?.data || {}) : {}
    governance.value = {
      ...govData,
      rollout: govData.rollout || [],
      sentimentEvaluations: govData.sentimentEvaluations || [],
      universe: govData.universe || []
    }

    macroRows.value = macroResult.status === 'fulfilled'
      ? rowsOf(macroResult.value).filter(row =>
        ['high', 'critical'].includes(String(field(row, 'impactLevel') || '').toLowerCase()) ||
        Number(field(row, 'impactLevel')) >= 3
      )
      : []
    triggeredRows.value = falsificationResult.status === 'fulfilled'
      ? rowsOf(falsificationResult.value).filter(row => isTriggered(field(row, 'triggered')))
      : []
  } finally {
    if (isLatest()) loading.value = false
  }
}

onMounted(loadData)
onBeforeUnmount(() => latestReq.cancel())
</script>

<style scoped lang="scss">
.page-hero {
  display: flex; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 16px;
  h2 { margin: 0 0 4px; }
  p { margin: 0; color: #909399; font-size: 13px; }
}
.mb16 { margin-bottom: 16px; }
.mt12 { margin-top: 12px; }
.risk-card {
  border-radius: 12px; padding: 14px;
  background: var(--surface-card, #fff);
  border: 1px solid var(--border-soft, #eef2ff);
  .label { font-size: 12px; color: var(--text-muted, #94a3b8); }
  .value { font-size: 24px; font-weight: 700; margin-top: 4px; color: var(--text-emphasis); }
  &.t-blue .value { color: #60a5fa; }
  &.t-red .value { color: var(--stat-up, #dc2626); }
  &.t-green .value { color: var(--stat-down, #059669); }
  &.t-purple .value { color: #a78bfa; }
}
.page-hero h2, .panel-header { color: var(--text-emphasis); }
.page-hero p { color: var(--text-muted); }
.panel-header { display: flex; justify-content: space-between; align-items: center; font-weight: 600; gap: 8px; }
.header-right { display: inline-flex; align-items: center; gap: 8px; }
</style>
