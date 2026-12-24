<template>
  <div class="app-container">
    <el-tabs v-model="activeTab" @tab-change="onTabChange">
      <el-tab-pane label="单标的回测" name="single">
        <el-card shadow="never" class="mb16">
          <el-form :inline="true" :model="form">
            <el-form-item label="代码">
              <el-input v-model="form.symbol" style="width: 130px" placeholder="AAPL / 0700.HK" />
            </el-form-item>
            <el-form-item label="市场">
              <el-select v-model="form.market" style="width: 100px">
                <el-option label="美股" value="US" />
                <el-option label="港股" value="HK" />
                <el-option label="A股" value="CN" />
              </el-select>
            </el-form-item>
            <el-form-item label="天数">
              <el-input-number v-model="form.days" :min="40" :max="400" :step="20" />
            </el-form-item>
            <el-form-item label="策略档位">
              <el-select v-model="form.strategyProfile" style="width: 115px">
                <el-option label="稳健" value="conservative" />
                <el-option label="均衡" value="balanced" />
                <el-option label="积极" value="aggressive" />
              </el-select>
            </el-form-item>
            <el-form-item label="因子权重">
              <el-select v-model="form.weightMode" style="width: 135px">
                <el-option label="当前激活权重" value="active" />
                <el-option label="静态基准权重" value="static" />
              </el-select>
            </el-form-item>
            <el-form-item label="只读预览">
              <el-tooltip content="开启后仅计算并预览回测指标，不写入历史回测记录" placement="top">
                <el-switch v-model="form.dryRun" />
              </el-tooltip>
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :loading="running" @click="run">{{ form.dryRun ? '预览回测' : '运行回测' }}</el-button>
              <el-button @click="refreshList">刷新历史</el-button>
            </el-form-item>
          </el-form>
        </el-card>

        <el-alert
          v-if="current.inSampleWarning"
          type="warning"
          :closable="false"
          show-icon
          class="mb16"
          :title="current.inSampleWarning"
        />
        <el-alert
          v-if="current.sampleWarning"
          type="warning"
          :closable="false"
          show-icon
          class="mb16"
          :title="current.sampleWarning"
        />

        <el-row :gutter="12" class="mb16" v-if="hasSingleResult">
          <el-col :xs="12" :sm="8" :md="4">
            <el-card shadow="never">
              <div class="kpi-label">累计收益</div>
              <div class="kpi-val mono">{{ fmtNum(current.returnPct) }}%</div>
              <div class="kpi-sub">年化 {{ fmtOptional(current.annualReturnPct, '%') }}</div>
            </el-card>
          </el-col>
          <el-col :xs="12" :sm="8" :md="4">
            <el-card shadow="never">
              <div class="kpi-label">最大回撤</div>
              <div class="kpi-val mono">{{ fmtNum(current.maxDrawdown) }}%</div>
              <div class="kpi-sub">期末净值 {{ fmtOptional(current.finalEquity) }}</div>
            </el-card>
          </el-col>
          <el-col :xs="12" :sm="8" :md="4">
            <el-card shadow="never">
              <div class="kpi-label">胜率</div>
              <div class="kpi-val mono">{{ fmtOptional(current.winRate, '%') }}</div>
              <div class="kpi-sub">完整回合 {{ current.roundTrips ?? '--' }}</div>
            </el-card>
          </el-col>
          <el-col :xs="12" :sm="8" :md="4">
            <el-card shadow="never">
              <div class="kpi-label">Sharpe 夏普</div>
              <div class="kpi-val mono">{{ fmtOptional(current.sharpe ?? current.metrics?.sharpe) }}</div>
              <div class="kpi-sub">Sortino {{ fmtOptional(current.sortino ?? current.metrics?.sortino) }} · Calmar {{ fmtOptional(current.calmar ?? current.metrics?.calmar) }}</div>
            </el-card>
          </el-col>
          <el-col :xs="12" :sm="8" :md="4">
            <el-card shadow="never">
              <div class="kpi-label">成交笔数 / 换手</div>
              <div class="kpi-val mono">{{ current.trades ?? 0 }} 笔</div>
              <div class="kpi-sub">换手 {{ fmtOptional(current.turnover ?? current.metrics?.turnover, 'x') }}</div>
            </el-card>
          </el-col>
          <el-col :xs="12" :sm="8" :md="4">
            <el-card shadow="never">
              <div class="kpi-label">策略与权重</div>
              <div class="kpi-val mono">{{ current.days || form.days }} 日</div>
              <div class="kpi-sub">{{ current.strategy || form.strategyProfile }}</div>
            </el-card>
          </el-col>
        </el-row>

        <el-row :gutter="16" class="mb16">
          <el-col :xs="24" :md="14">
            <el-card shadow="never">
              <template #header>
                <span>净值曲线 {{ current.symbol || '' }}</span>
                <el-tag v-if="current.dryRun" class="ml8" type="warning" size="small" effect="plain">只读预览（未落库）</el-tag>
                <el-tag v-if="current.returnPct != null" class="ml8" :type="Number(current.returnPct) >= 0 ? 'success' : 'danger'" size="small">
                  收益 {{ fmtNum(current.returnPct) }}% / 回撤 {{ fmtNum(current.maxDrawdown) }}%
                </el-tag>
              </template>
              <div ref="chartRef" style="height: 320px" />
            </el-card>
          </el-col>
          <el-col :xs="24" :md="10">
            <el-card shadow="never">
              <template #header>回测历史</template>
              <el-table :data="list" size="small" @row-click="show">
                <el-table-column prop="symbol" label="标的" show-overflow-tooltip />
                <el-table-column prop="runType" label="类型" width="70">
                  <template #default="{ row }">{{ row.runType === 'portfolio' ? '组合' : '单股' }}</template>
                </el-table-column>
                <el-table-column prop="days" label="天数" width="60" />
                <el-table-column label="收益%" width="78">
                  <template #default="{ row }">{{ fmtNum(row.returnPct) }}</template>
                </el-table-column>
                <el-table-column label="胜率%" width="72">
                  <template #default="{ row }">{{ fmtOptional(row.winRate) }}</template>
                </el-table-column>
                <el-table-column label="时间" width="145">
                  <template #default="{ row }">{{ fmtTime(row.createTime) }}</template>
                </el-table-column>
              </el-table>
            </el-card>
          </el-col>
        </el-row>

        <el-card shadow="never" v-if="hasSingleResult">
          <template #header>
            <span>单股回测交易明细 ({{ singleTradeRows.length }})</span>
          </template>
          <el-table v-if="singleTradeRows.length" :data="singleTradeRows" size="small" border max-height="320">
            <el-table-column label="日期" width="115">
              <template #default="{ row }">{{ row.date || row.tradeDate || row.time || '--' }}</template>
            </el-table-column>
            <el-table-column label="方向" width="80" align="center">
              <template #default="{ row }">
                <el-tag size="small" :type="isBuyTrade(row) ? 'danger' : 'success'" effect="plain">{{ tradeSideLabel(row) }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column label="成交价" width="95" align="right">
              <template #default="{ row }">{{ fmtOptional(row.price ?? row.execPrice) }}</template>
            </el-table-column>
            <el-table-column label="数量" width="90" align="right">
              <template #default="{ row }">{{ row.shares ?? row.quantity ?? row.qty ?? '--' }}</template>
            </el-table-column>
            <el-table-column label="净额/费用" width="115" align="right">
              <template #default="{ row }">{{ fmtOptional(row.fee ?? row.cost ?? row.amount) }}</template>
            </el-table-column>
            <el-table-column label="单笔盈亏%" width="105" align="right">
              <template #default="{ row }">{{ fmtOptional(row.pnlPct ?? row.returnPct, '%') }}</template>
            </el-table-column>
            <el-table-column label="说明" min-width="180" show-overflow-tooltip>
              <template #default="{ row }">{{ row.reason || row.signal || row.note || '--' }}</template>
            </el-table-column>
          </el-table>
          <el-empty
            v-else
            :image-size="48"
            :description="Number(current.trades || 0) > 0
              ? `本次回测共成交 ${current.trades} 笔（当前历史记录未保存逐笔明细，可重新运行查看明细）`
              : '本次回测区间内无触发交易'"
          />
        </el-card>
      </el-tab-pane>

      <el-tab-pane label="多标的组合回测" name="portfolio">
        <el-card shadow="never" class="mb16">
          <el-form :inline="true" :model="portForm">
            <el-form-item label="标的池">
              <el-input v-model="portForm.symbolsText" style="width: 280px" placeholder="逗号分隔如 AAPL,MSFT,JPM,NVDA" />
            </el-form-item>
            <el-form-item label="默认市场">
              <el-select v-model="portForm.market" style="width: 95px">
                <el-option label="美股" value="US" />
                <el-option label="港股" value="HK" />
                <el-option label="A股" value="CN" />
              </el-select>
            </el-form-item>
            <el-form-item label="交易日">
              <el-input-number v-model="portForm.days" :min="40" :max="600" :step="20" style="width: 115px" />
            </el-form-item>
            <el-form-item label="调仓周期">
              <el-input-number v-model="portForm.rebalanceDays" :min="1" :max="30" style="width: 100px" />
            </el-form-item>
            <el-form-item label="滑点bps">
              <el-input-number v-model="portForm.slippageBps" :min="0" :max="50" :step="5" style="width: 100px" />
            </el-form-item>
            <el-form-item label="Regime调仓">
              <el-switch v-model="portForm.useRegime" />
            </el-form-item>
            <el-form-item label="Risk Parity">
              <el-switch v-model="portForm.useRiskParity" />
            </el-form-item>
            <el-form-item label="只读预览">
              <el-tooltip content="开启后仅计算并预览结果，不写入历史回测记录" placement="top">
                <el-switch v-model="portForm.dryRun" />
              </el-tooltip>
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :loading="portRunning" @click="runPortfolio">{{ portForm.dryRun ? '预览组合回测' : '运行组合回测' }}</el-button>
              <el-button size="small" @click="applyPreset('US')">美股示例</el-button>
              <el-button size="small" @click="applyPreset('HK')">港股示例</el-button>
              <el-button size="small" @click="applyPreset('CN')">A股示例</el-button>
            </el-form-item>
          </el-form>
        </el-card>

        <el-row :gutter="12" class="mb16" v-if="portRes.ok">
          <el-col :span="4"><el-card shadow="never"><div class="kpi-label">组合累计收益</div><div class="kpi-val mono">{{ fmtNum(portRes.returnPct) }}%</div><div class="kpi-sub">基准 {{ fmtNum(portRes.benchmarkReturnPct) }}%</div></el-card></el-col>
          <el-col :span="4"><el-card shadow="never"><div class="kpi-label">年化 / 最大回撤</div><div class="kpi-val mono">{{ fmtNum(portRes.annualReturnPct) }}%</div><div class="kpi-sub">回撤 {{ fmtNum(portRes.maxDrawdown) }}%</div></el-card></el-col>
          <el-col :span="4"><el-card shadow="never"><div class="kpi-label">Sharpe / Sortino</div><div class="kpi-val mono">{{ fmtNum(portRes.sharpe) }}</div><div class="kpi-sub">Sortino {{ fmtNum(portRes.sortino) }} · Calmar {{ fmtNum(portRes.calmar) }}</div></el-card></el-col>
          <el-col :span="4"><el-card shadow="never"><div class="kpi-label">Alpha / Beta / IR</div><div class="kpi-val mono">{{ fmtNum(portRes.alpha) }}%</div><div class="kpi-sub">Beta {{ fmtNum(portRes.beta) }} · IR {{ fmtNum(portRes.informationRatio) }}</div></el-card></el-col>
          <el-col :span="4"><el-card shadow="never"><div class="kpi-label">换手率 / 平均滑点</div><div class="kpi-val mono">{{ fmtNum(portRes.annualTurnover) }}x</div><div class="kpi-sub">{{ fmtNum(portRes.avgSlippageBps) }} bps · 费用 ${{ fmtNum(portRes.totalCostUsd) }}</div></el-card></el-col>
          <el-col :span="4"><el-card shadow="never"><div class="kpi-label">真实约束拦截</div><div class="kpi-val mono">{{ portRes.trades || 0 }} 笔</div><div class="kpi-sub">停牌 {{ portRes.skippedSuspendDays || 0 }} · 涨跌停 {{ portRes.skippedLimitDays || 0 }}</div></el-card></el-col>
        </el-row>

        <el-card shadow="never" class="mb16">
          <template #header>组合净值 vs 基准指数 ({{ portRes.benchmark || '默认基准' }})</template>
          <div ref="portChartRef" style="height: 320px" />
        </el-card>

        <el-row :gutter="16" v-if="portRes.ok">
          <el-col :span="12">
            <el-card shadow="never">
              <template #header>4 档滑点敏感性分析 (0 / 5 / 15 / 30 bps)</template>
              <el-table :data="portRes.sensitivity || []" size="small" border>
                <el-table-column prop="slippageBps" label="基准滑点(bps)" width="115" />
                <el-table-column label="累计收益%">
                  <template #default="{ row }">{{ fmtNum(row.returnPct) }}%</template>
                </el-table-column>
                <el-table-column label="年化收益%">
                  <template #default="{ row }">{{ fmtNum(row.annualReturnPct) }}%</template>
                </el-table-column>
                <el-table-column label="Sharpe">
                  <template #default="{ row }">{{ fmtNum(row.sharpe) }}</template>
                </el-table-column>
                <el-table-column label="总成本占比%">
                  <template #default="{ row }">{{ fmtNum(row.totalCostPct) }}%</template>
                </el-table-column>
              </el-table>
            </el-card>
          </el-col>
          <el-col :span="12">
            <el-card shadow="never">
              <template #header>组合权重与标的执行明细</template>
              <el-table :data="portRes.holdings || []" size="small" border>
                <el-table-column prop="symbol" label="标的" width="95" />
                <el-table-column prop="market" label="市场" width="60" />
                <el-table-column prop="industry" label="行业" show-overflow-tooltip />
                <el-table-column label="期末权重" width="90">
                  <template #default="{ row }">{{ (Number(row.finalWeight || 0) * 100).toFixed(1) }}%</template>
                </el-table-column>
                <el-table-column prop="trades" label="成交笔数" width="80" />
                <el-table-column label="平均滑点" width="88">
                  <template #default="{ row }">{{ fmtNum(row.avgSlipBps) }} bps</template>
                </el-table-column>
              </el-table>
            </el-card>
          </el-col>
        </el-row>
      </el-tab-pane>

      <el-tab-pane label="实盘执行滑点归因" name="slippage">
        <el-card shadow="never" class="mb16">
          <el-form :inline="true">
            <el-form-item label="统计窗口">
              <el-select v-model="slipDays" style="width: 120px" @change="loadSlippage">
                <el-option label="近 7 天" :value="7" />
                <el-option label="近 30 天" :value="30" />
                <el-option label="近 90 天" :value="90" />
              </el-select>
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :loading="slipLoading" @click="loadSlippage">刷新归因</el-button>
            </el-form-item>
          </el-form>
        </el-card>

        <el-row :gutter="12" class="mb16">
          <el-col :span="6"><el-card shadow="never"><div class="kpi-label">统计订单数</div><div class="kpi-val mono">{{ slipData.totalCount || 0 }}</div></el-card></el-col>
          <el-col :span="6"><el-card shadow="never"><div class="kpi-label">平均执行滑点</div><div class="kpi-val mono">{{ fmtNum(slipData.avgBps) }} bps</div></el-card></el-col>
          <el-col :span="6"><el-card shadow="never"><div class="kpi-label">中位执行滑点</div><div class="kpi-val mono">{{ fmtNum(slipData.medianBps) }} bps</div></el-card></el-col>
          <el-col :span="6"><el-card shadow="never"><div class="kpi-label">P95 尾部滑点</div><div class="kpi-val mono">{{ fmtNum(slipData.p95Bps) }} bps</div></el-card></el-col>
        </el-row>

        <el-row :gutter="16" class="mb16">
          <el-col :span="10">
            <el-card shadow="never">
              <template #header>分市场滑点汇总</template>
              <el-table :data="slipData.byMarket || []" size="small" border>
                <el-table-column prop="market" label="市场" width="75" />
                <el-table-column prop="count" label="笔数" width="65" />
                <el-table-column label="均值(bps)"><template #default="{ row }">{{ fmtNum(row.avgBps) }}</template></el-table-column>
                <el-table-column label="中位(bps)"><template #default="{ row }">{{ fmtNum(row.medianBps) }}</template></el-table-column>
                <el-table-column label="P95(bps)"><template #default="{ row }">{{ fmtNum(row.p95Bps) }}</template></el-table-column>
              </el-table>
            </el-card>
          </el-col>
          <el-col :span="14">
            <el-card shadow="never">
              <template #header>分标的滑点排行</template>
              <el-table :data="slipData.bySymbol || []" size="small" border>
                <el-table-column prop="symbol" label="标的" />
                <el-table-column prop="market" label="市场" width="70" />
                <el-table-column prop="count" label="笔数" width="70" />
                <el-table-column label="均值(bps)"><template #default="{ row }">{{ fmtNum(row.avgBps) }}</template></el-table-column>
                <el-table-column label="极值(bps)"><template #default="{ row }">{{ fmtNum(row.maxBps) }}</template></el-table-column>
              </el-table>
            </el-card>
          </el-col>
        </el-row>

        <el-card shadow="never">
          <template #header>订单滑点执行明细</template>
          <el-table :data="slipData.items || []" size="small" border>
            <el-table-column prop="tradeDate" label="日期" width="105" />
            <el-table-column prop="symbol" label="标的" width="95" />
            <el-table-column prop="market" label="市场" width="65" />
            <el-table-column prop="side" label="方向" width="65" />
            <el-table-column prop="quantity" label="数量" width="75" />
            <el-table-column prop="orderPrice" label="委托价" width="90" />
            <el-table-column prop="intentPrice" label="意图价" width="90" />
            <el-table-column prop="refAvgPrice" label="当日均价" width="90" />
            <el-table-column label="滑点(bps)" width="95">
              <template #default="{ row }">
                <el-tag size="small" :type="Math.abs(row.slippageBps) > 30 ? 'danger' : 'info'">{{ fmtNum(row.slippageBps) }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column prop="status" label="状态" width="85" />
          </el-table>
        </el-card>
      </el-tab-pane>
    </el-tabs>
  </div>
</template>

<script setup name="Backtest">
import { ref, computed, onMounted, onBeforeUnmount, getCurrentInstance, nextTick } from 'vue'
import echarts from '@/utils/echarts'
import {
  runBacktest,
  runPortfolioBacktest,
  getExecutionSlippage,
  listBacktests,
  getBacktest,
  listStrategyProfiles
} from '@/api/trade'
import { applyChartTheme } from '@/utils/echartsTheme'
import { formatBeijingTime } from '@/utils/beijingTime'

const { proxy } = getCurrentInstance()
const activeTab = ref('single')

const form = ref({ symbol: 'AAPL', market: 'US', days: 120, strategyProfile: 'balanced', weightMode: 'active', dryRun: false })
const running = ref(false)
const list = ref([])
const current = ref({})
const chartRef = ref()
let chart

const portForm = ref({
  symbolsText: 'AAPL,MSFT,JPM,NVDA',
  market: 'US',
  days: 180,
  rebalanceDays: 5,
  slippageBps: 5,
  useRegime: true,
  useRiskParity: true,
  dryRun: false
})
const portRunning = ref(false)
const portRes = ref({})
const portChartRef = ref()
let portChart

const slipDays = ref(30)
const slipLoading = ref(false)
const slipData = ref({ totalCount: 0, avgBps: 0, medianBps: 0, p95Bps: 0, byMarket: [], bySymbol: [], items: [] })

const hasSingleResult = computed(() => Boolean(current.value && (current.value.symbol || current.value.returnPct != null || (current.value.equity || []).length)))

const singleTradeRows = computed(() => {
  const c = current.value || {}
  const candidates = [c.tradeDetails, c.tradeLogs, c.tradesList, c.executions, c.metrics?.tradeDetails, c.metrics?.tradeLogs, c.metrics?.trades]
  for (const arr of candidates) {
    if (Array.isArray(arr)) return arr
  }
  return []
})

function fmtNum(v) {
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(2) : '0.00'
}

function fmtOptional(v, suffix = '') {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? `${n.toFixed(2)}${suffix}` : '--'
}

function fmtTime(raw) {
  if (!raw) return '--'
  return formatBeijingTime(raw) || String(raw)
}

function isBuyTrade(row) {
  const s = String(row?.side || row?.action || row?.type || '').toUpperCase()
  return s === 'BUY' || s === 'LONG' || s === 'OPEN'
}

function tradeSideLabel(row) {
  const s = String(row?.side || row?.action || row?.type || '').toUpperCase()
  if (s === 'BUY' || s === 'LONG' || s === 'OPEN') return '买入'
  if (s === 'SELL' || s === 'SHORT' || s === 'CLOSE') return '卖出'
  return row?.side || row?.action || '--'
}

async function refreshList() {
  const res = await listBacktests()
  list.value = res.data || []
}

async function run() {
  running.value = true
  try {
    const res = await runBacktest({ ...form.value, dryRun: Boolean(form.value.dryRun) })
    current.value = { ...(res.data || {}), dryRun: Boolean(res.data?.dryRun ?? form.value.dryRun) }
    if (current.value.ok === false) proxy.$modal.msgWarning(current.value.message || '回测未运行')
    else proxy.$modal.msgSuccess(res.msg || (form.value.dryRun ? '回测预览完成（未写入历史）' : '回测完成'))
    if (!form.value.dryRun) {
      await refreshList()
    }
    await nextTick()
    render()
  } finally {
    running.value = false
  }
}

async function show(row) {
  const res = await getBacktest(row.id)
  const detail = res.data || row
  if (detail.runType === 'portfolio' && detail.metrics) {
    portRes.value = {
      ok: true,
      ...detail.metrics,
      returnPct: detail.returnPct,
      maxDrawdown: detail.maxDrawdown,
      trades: detail.trades,
      equityCurve: detail.equity || []
    }
    activeTab.value = 'portfolio'
    await nextTick()
    renderPortfolio()
    return
  }
  current.value = detail
  render()
}

function render() {
  if (!chartRef.value) return
  if (!chart || chart.isDisposed?.() || chart.getDom?.() !== chartRef.value) {
    if (chart && !chart.isDisposed?.()) chart.dispose()
    chart = echarts.init(chartRef.value)
  }
  const eq = current.value.equity || []
  const opt = applyChartTheme({
    tooltip: { trigger: 'axis' },
    xAxis: { type: 'category', data: eq.map((x) => x.date) },
    yAxis: { type: 'value', scale: true },
    series: [{ type: 'line', name: '净值', data: eq.map((x) => x.equity), smooth: true, areaStyle: { opacity: 0.15 } }]
  })
  chart.setOption(opt, true)
}

function applyPreset(mkt) {
  portForm.value.market = mkt
  if (mkt === 'HK') portForm.value.symbolsText = '0700.HK,9988.HK,3690.HK,1299.HK'
  else if (mkt === 'CN') portForm.value.symbolsText = '600519.SH,000858.SZ,300750.SZ,601318.SH'
  else portForm.value.symbolsText = 'AAPL,MSFT,JPM,NVDA'
}

async function runPortfolio() {
  const parts = String(portForm.value.symbolsText || '')
    .split(/[,，\s]+/)
    .map((s) => s.trim().toUpperCase())
    .filter(Boolean)
  if (!parts.length) {
    proxy.$modal.msgWarning('请输入至少 1 个标的代码')
    return
  }
  portRunning.value = true
  try {
    const payload = {
      symbols: parts.map((sym) => ({ symbol: sym, market: portForm.value.market })),
      market: portForm.value.market,
      days: portForm.value.days,
      rebalanceDays: portForm.value.rebalanceDays,
      slippageBps: portForm.value.slippageBps,
      useRegime: portForm.value.useRegime,
      useRiskParity: portForm.value.useRiskParity,
      dryRun: Boolean(portForm.value.dryRun)
    }
    const res = await runPortfolioBacktest(payload)
    portRes.value = { ...(res.data || {}), dryRun: Boolean(res.data?.dryRun ?? portForm.value.dryRun) }
    if (portRes.value.ok === false) {
      proxy.$modal.msgWarning(portRes.value.message || '组合回测失败')
    } else {
      proxy.$modal.msgSuccess(res.msg || (portForm.value.dryRun ? '组合回测预览完成（未写入历史）' : '组合回测完成'))
      await nextTick()
      renderPortfolio()
      if (!portForm.value.dryRun) {
        await refreshList()
      }
    }
  } finally {
    portRunning.value = false
  }
}

function renderPortfolio() {
  if (!portChartRef.value) return
  if (!portChart || portChart.isDisposed?.() || portChart.getDom?.() !== portChartRef.value) {
    if (portChart && !portChart.isDisposed?.()) portChart.dispose()
    portChart = echarts.init(portChartRef.value)
  }
  const curve = portRes.value.equityCurve || []
  const opt = applyChartTheme({
    tooltip: { trigger: 'axis' },
    legend: { data: ['组合净值', '基准指数'] },
    xAxis: { type: 'category', data: curve.map((x) => x.date) },
    yAxis: { type: 'value', scale: true },
    series: [
      { type: 'line', name: '组合净值', data: curve.map((x) => x.equity), smooth: true },
      { type: 'line', name: '基准指数', data: curve.map((x) => x.benchmark), smooth: true, lineStyle: { type: 'dashed' } }
    ]
  })
  portChart.setOption(opt, true)
}

async function loadSlippage() {
  slipLoading.value = true
  try {
    const res = await getExecutionSlippage({ days: slipDays.value })
    slipData.value = res.data || { totalCount: 0, byMarket: [], bySymbol: [], items: [] }
  } finally {
    slipLoading.value = false
  }
}

function onTabChange(name) {
  nextTick(() => {
    if (name === 'single' && chart) chart.resize()
    if (name === 'portfolio') {
      if (portRes.value.ok) renderPortfolio()
      if (portChart) portChart.resize()
    }
    if (name === 'slippage' && !(slipData.value.items && slipData.value.items.length)) {
      loadSlippage()
    }
  })
}

function onResize() {
  chart && chart.resize()
  portChart && portChart.resize()
}

onMounted(async () => {
  window.addEventListener('resize', onResize)
  try {
    const pf = await listStrategyProfiles()
    const active = (pf.data || []).find((p) => p.active)
    const activeCode = active?.profileCode || active?.code
    if (activeCode) form.value.strategyProfile = activeCode
  } catch {
    // fallback default balanced profile
  }
  await refreshList()
  if (list.value.length) show(list.value[0])
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', onResize)
  if (chart) {
    chart.dispose()
    chart = null
  }
  if (portChart) {
    portChart.dispose()
    portChart = null
  }
})
</script>

<style scoped>
.mb16 {
  margin-bottom: 16px;
}
.ml8 {
  margin-left: 8px;
}
.kpi-label {
  font-size: 12px;
  color: var(--el-text-color-secondary);
}
.kpi-val {
  font-size: 20px;
  font-weight: 600;
  margin: 4px 0;
}
.kpi-sub {
  font-size: 12px;
  color: var(--el-text-color-regular);
}
.mono {
  font-variant-numeric: tabular-nums;
}
</style>
