<template>
  <div class="app-container risk-page">
    <div class="page-hero">
      <div>
        <h2>风险概览</h2>
        <p>组合尾部风险、熔断事件、模型漂移与系统治理聚合视图</p>
      </div>
      <div>
        <el-button type="primary" :loading="loading" icon="Refresh" @click="loadData">刷新</el-button>
        <el-button @click="$router.push('/trade/risk')">完整风控</el-button>
        <el-button @click="$router.push('/quant/strategy')">策略中心</el-button>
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
    <el-alert v-if="riskDataUnavailable" type="warning" show-icon :closable="false" title="风险数据接口暂不可用；相关风险状态显示为未知，请先恢复数据后再判断组合风险。" class="mb16" />
    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :lg="12"><el-card shadow="never"><template #header><div class="panel-header"><span>近期高影响宏观事件</span><el-tag type="warning">{{ macroRows.length }} 条</el-tag></div></template><el-table :data="macroRows" size="small"><el-table-column prop="eventDate" label="日期" width="120"/><el-table-column label="事件" min-width="180"><template #default="{ row }">{{ row.title || '--' }}</template></el-table-column><el-table-column prop="market" label="市场" width="90"/><el-table-column prop="impactLevel" label="影响" width="90"/></el-table><el-empty v-if="!macroRows.length" :description="macroUnavailable ? '宏观日历暂不可用' : '暂无近期高影响事件'" :image-size="48"/></el-card></el-col>
      <el-col :xs="24" :lg="12"><el-card shadow="never"><template #header><span class="panel-header">选股逻辑证伪 / 止损触发</span></template><el-table :data="triggeredRows" size="small"><el-table-column prop="symbol" label="标的" width="100"/><el-table-column label="触发项" min-width="180"><template #default="{ row }">{{ row.reason || row.triggerMetric || '--' }}</template></el-table-column><el-table-column prop="checkDate" label="核验日期" width="150"/></el-table><el-empty v-if="!triggeredRows.length" :description="falsificationUnavailable ? '证伪数据暂不可用' : '近期无已触发预警'" :image-size="48"/></el-card></el-col>
    </el-row>

    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :lg="12"><el-card shadow="never" v-loading="loading">
        <template #header><div class="panel-header"><span>24h 高危事件与熔断</span><el-tag :type="eventsUnavailable ? 'warning' : circuitRows.length ? 'danger' : 'success'">{{ eventsUnavailable ? '状态未知' : circuitRows.length ? `${circuitRows.length} 条高危` : '无活跃高危' }}</el-tag></div></template>
        <el-table :data="circuitRows" size="small"><el-table-column prop="symbol" label="标的" width="100"/><el-table-column prop="eventType" label="事件" min-width="120"/><el-table-column prop="burstZscore" label="Burst Z" width="90"/><el-table-column prop="verificationState" label="核验" width="100"/></el-table>
        <el-empty v-if="!circuitRows.length" :description="eventsUnavailable ? '风险数据不可用，无法确认熔断状态' : '最近24小时没有高危熔断事件'" :image-size="50"/>
      </el-card></el-col>
      <el-col :xs="24" :lg="12"><el-card shadow="never">
        <template #header><div class="panel-header"><span>ML 漂移趋势</span><span>{{ mlTrendAsOf || '--' }}</span></div></template>
        <el-table :data="mlTrendRows" size="small"><el-table-column prop="asOf" label="日期" width="110"/><el-table-column prop="market" label="市场" width="70"/><el-table-column prop="psiMax" label="PSI" width="85"/><el-table-column prop="rankIcMean" label="RankIC" width="90"/><el-table-column label="概念漂移" width="100"><template #default="{ row }">{{ row.conceptDrift ? '是' : '否' }}</template></el-table-column><el-table-column label="门控" width="90"><template #default="{ row }">{{ row.gatePassed === true ? '通过' : row.gatePassed === false ? '失败' : '未知' }}</template></el-table-column><el-table-column prop="status" label="漂移状态" min-width="100"/></el-table>
        <el-empty v-if="!mlTrendRows.length" description="暂无模型漂移趋势" :image-size="50"/>
      </el-card></el-col>
      <el-col :xs="24"><el-card shadow="never">
        <template #header><div class="panel-header"><span>系统治理与 A/B 降级</span><el-tag :type="governanceUnavailable || governanceDegraded ? 'warning' : 'success'">{{ governanceUnavailable ? '状态未知' : governanceDegraded ? '降级中' : '正常' }}</el-tag></div></template>
        <el-descriptions :column="isPhone ? 1 : 3" border size="small"><el-descriptions-item label="治理状态">{{ governanceUnavailable ? '状态未知（数据不完整）' : governance.status || governance.state || '--' }}</el-descriptions-item><el-descriptions-item label="A/B 状态">{{ governance.abStatus || governance.ab?.status || '--' }}</el-descriptions-item><el-descriptions-item label="降级原因">{{ governance.degradeReason || governance.ab?.degradeReason || '--' }}</el-descriptions-item><el-descriptions-item label="组合 CVaR95">{{ fmtRisk(governance.cvar95 ?? governance.portfolio?.cvar95) }}</el-descriptions-item><el-descriptions-item label="Regime">{{ governance.regime || governance.portfolio?.regime || '--' }}</el-descriptions-item><el-descriptions-item label="治理记录">Rollout {{ governance.rollout?.length || 0 }} · 情绪评估 {{ governance.sentimentEvaluations?.length || 0 }} · Universe {{ governance.universe?.length || 0 }}</el-descriptions-item><el-descriptions-item label="数据时间">{{ governance.asOf || governance.updateTime || '--' }}</el-descriptions-item></el-descriptions>
      </el-card></el-col>
    </el-row>

    <el-card shadow="never" v-loading="loading">
      <template #header>
        <div class="panel-header">
          <span>最近策略信号</span>
          <el-button link type="primary" @click="$router.push('/quant/scan-result')">扫描结果</el-button>
        </div>
      </template>
        <el-table :data="signals" stripe>
        <el-table-column prop="runId" label="运行ID" width="120" />
        <el-table-column prop="cycleId" label="周期" width="110" />
        <el-table-column prop="strategyProfile" label="策略配置" width="150" />
        <el-table-column prop="symbolsCount" label="标的数" width="90" />
        <el-table-column prop="signalCount" label="信号数" width="90" />
        <el-table-column prop="createTime" label="运行时间" width="170" />
      </el-table>
      <el-empty v-if="!loading && !signals.length" description="暂无信号，请先运行策略扫描" />
    </el-card>
  </div>
</template>

<script setup name="QuantRisk">
import { listStrategyHistory } from '@/api/quant'
import { getAlgoEventClusters, getAlgoMlEvalTrend, getAlgoGovernance } from '@/api/market/phase4Insights'
import { getMacroCalendar, getPickFalsification, field, isTriggered } from '@/api/market/phase5Signals'
import { useIsPhone } from '@/composables/useIsPhone'

const loading = ref(false)
const isPhone = useIsPhone()
const signals = ref([])
const circuitRows = ref([])
const mlTrendRows = ref([])
const mlTrendAsOf = ref('')
const governance = ref({})
const eventsUnavailable = ref(false)
const governanceUnavailable = ref(false)
const macroRows = ref([])
const triggeredRows = ref([])
const macroUnavailable = ref(false)
const falsificationUnavailable = ref(false)
const riskDataUnavailable = computed(() => eventsUnavailable.value || governanceUnavailable.value)
const governanceDegraded = computed(() => governanceUnavailable.value || Boolean(governance.value.degraded || governance.value.ab?.degraded || governance.value.rollout?.some(row => row.gatePassed === false) || /degrad|fallback|降级/i.test(String(governance.value.status || governance.value.state || ''))))

const cards = computed(() => {
  return [
    { label: '组合 CVaR95', value: fmtRisk(governance.value.cvar95 ?? governance.value.portfolio?.cvar95), tone: 't-blue' },
    { label: 'Regime', value: governance.value.regime || governance.value.portfolio?.regime || '--', tone: 't-purple' },
    { label: '24h 高危熔断', value: circuitRows.value.length, tone: 't-red' },
    { label: '模型漂移状态', value: governanceUnavailable.value ? '未知' : governanceDegraded.value ? '需关注' : '监控中', tone: governanceDegraded.value ? 't-red' : 't-green' }
  ]
})

function fmtRisk(v) { if (v == null || v === '' || !Number.isFinite(Number(v))) return '--'; const n = Number(v); return `${(Math.abs(n) <= 1 ? n * 100 : n).toFixed(2)}%` }
function rowsOf(res) { const d = res?.data; return Array.isArray(d) ? d : (d?.items || d?.rows || d?.records || []) }

async function loadData() {
  loading.value = true
  try {
    const [histResult, eventsResult, mlResult, govResult, macroResult, falsificationResult] = await Promise.allSettled([
      listStrategyHistory({ pageNum: 1, pageSize: 20 }),
      getAlgoEventClusters({ highRiskOnly: 1, hours: 24, limit: 50 }),
      getAlgoMlEvalTrend({ limit: 30 }),
      getAlgoGovernance(),
      getMacroCalendar({ highImpactOnly: 1, limit: 30 }),
      getPickFalsification({ onlyTriggered: 1, days: 5, limit: 50 })
    ])
    const hist = histResult.status === 'fulfilled' ? histResult.value : { rows: [] }
    const events = eventsResult.status === 'fulfilled' ? eventsResult.value : { data: [] }
    const ml = mlResult.status === 'fulfilled' ? mlResult.value : { data: [] }
    const gov = govResult.status === 'fulfilled' ? govResult.value : { data: {} }
    eventsUnavailable.value = eventsResult.status !== 'fulfilled'
    governanceUnavailable.value = govResult.status !== 'fulfilled'
    macroUnavailable.value = macroResult.status !== 'fulfilled'
    falsificationUnavailable.value = falsificationResult.status !== 'fulfilled'
    signals.value = hist.rows || []
    circuitRows.value = rowsOf(events)
    const mlData = ml?.data || {}
    mlTrendRows.value = rowsOf(ml)
    mlTrendAsOf.value = mlData.asOf || mlTrendRows.value[0]?.asOf || ''
    const govData = gov?.data || {}
    governance.value = { ...govData, rollout: govData.rollout || [], sentimentEvaluations: govData.sentimentEvaluations || [], universe: govData.universe || [] }
    governanceUnavailable.value ||= !governance.value.rollout.length || !governance.value.sentimentEvaluations.length || !governance.value.universe.length
    macroRows.value = rowsOf(macroResult.status === 'fulfilled' ? macroResult.value : {}).filter(row => ['high', 'critical'].includes(String(field(row, 'impactLevel') || '').toLowerCase()) || Number(field(row, 'impactLevel')) >= 3)
    triggeredRows.value = rowsOf(falsificationResult.status === 'fulfilled' ? falsificationResult.value : {}).filter(row => isTriggered(field(row, 'triggered')))
  } finally {
    loading.value = false
  }
}

onMounted(loadData)
</script>

<style scoped lang="scss">
.page-hero {
  display: flex; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 16px;
  h2 { margin: 0 0 4px; }
  p { margin: 0; color: #909399; font-size: 13px; }
}
.mb16 { margin-bottom: 16px; }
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
.panel-header { display: flex; justify-content: space-between; align-items: center; font-weight: 600; }
</style>
