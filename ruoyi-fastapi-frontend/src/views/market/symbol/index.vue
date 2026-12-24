<template>
  <div class="app-container symbol-detail" v-loading="coreLoading">
    <div class="top-bar">
      <el-button icon="ArrowLeft" text @click="goBack">返回</el-button>
      <el-select v-model="symbolKey" filterable class="sym-select" style="width: 280px" @change="onSymbolChange">
        <el-option
          v-for="it in instruments"
          :key="it.symbol + it.market"
          :label="`${it.name} (${it.symbol})`"
          :value="it.symbol + '|' + it.market"
        />
      </el-select>
      <el-button type="primary" plain icon="Refresh" :loading="coreLoading" @click="loadAll">刷新</el-button>
    </div>

    <!-- Hero -->
    <el-card shadow="never" class="panel mb16">
      <div class="hero">
        <div class="hero-main">
          <div class="hero-code">{{ overview.symbol || symbol }}</div>
          <div class="hero-name">{{ overview.name || '--' }}</div>
          <el-tag size="small">{{ marketLabel(overview.market || market) }}</el-tag>
          <el-tag size="small" type="info" v-if="overview.fundamentals?.category" style="margin-left: 6px">
            {{ overview.fundamentals.category }}
          </el-tag>
        </div>
        <div class="hero-price" :class="changeClass(quote.changeRate)">
          <div class="price">{{ fmt(quote.last) }}</div>
          <div class="chg">
            {{ fmt(quote.change) }} / {{ fmtPct(quote.changeRate) }}
            <el-tag size="small" effect="plain" style="margin-left: 8px">{{ quote.source || 'history' }}</el-tag>
            <el-tag v-if="quote.source === 'live' || quote.source === 'longbridge'" size="small" type="danger" effect="plain" style="margin-left: 6px">LIVE</el-tag>
          </div>
        </div>
      </div>
      <el-row :gutter="12" class="quote-grid">
        <el-col :xs="8" :sm="4"><div class="q-item"><span>今开</span><b>{{ fmt(quote.open) }}</b></div></el-col>
        <el-col :xs="8" :sm="4"><div class="q-item"><span>最高</span><b>{{ fmt(quote.high) }}</b></div></el-col>
        <el-col :xs="8" :sm="4"><div class="q-item"><span>最低</span><b>{{ fmt(quote.low) }}</b></div></el-col>
        <el-col :xs="8" :sm="4"><div class="q-item"><span>成交量</span><b>{{ fmtVol(quote.volume) }}</b></div></el-col>
        <el-col :xs="8" :sm="4"><div class="q-item"><span>日期</span><b>{{ quote.tradeDate || '--' }}</b></div></el-col>
        <el-col :xs="8" :sm="4"><div class="q-item"><span>来源</span><b>{{ quote.source || '--' }}</b></div></el-col>
      </el-row>
    </el-card>

    <el-card shadow="never" class="panel mb16">
      <template #header><div class="panel-header"><span class="panel-title">聪明钱 · 分钟微观结构 · 财报文本变化度</span><el-button size="small" :loading="phase5Loading" @click="loadPhase5Signals">{{ phase5Loaded ? '刷新信号' : '加载信号' }}</el-button></div></template>
      <el-alert v-if="phase5Error" type="warning" show-icon :closable="false" class="mb12" :title="`新信号加载失败：${phase5Error}`">
        <template #default>
          <el-button link type="primary" size="small" @click="loadPhase5Signals">重试</el-button>
        </template>
      </el-alert>
      <div v-if="!phase5Loaded && !phase5Loading && !phase5Error" class="muted">点击右上角「加载信号」按需查询聪明钱、分钟微观结构与财报文本变化度</div>
      <div v-else-if="phase5Loaded && !phase5Error && !smartMoney && !microstructure && !filingDiff" class="muted">暂无可用信号数据</div>
      <el-row v-else-if="phase5Loaded && (smartMoney || microstructure || filingDiff)" :gutter="12"><el-col :xs="24" :md="8"><div class="phase5-signal"><b>聪明钱</b><span>龙虎榜净买入 {{ fmt(signalValue(smartMoney, 'lhbInstNetBuy')) }}</span><span>内部人买入30日 {{ fmt(signalValue(smartMoney, 'insiderBuyUsd30d')) }}</span><span>南向5日变化 {{ fmt(signalValue(smartMoney, 'southboundChg5d')) }} · 评分 {{ fmt(signalValue(smartMoney, 'smartMoneyScore')) }}</span></div></el-col><el-col :xs="24" :md="8"><div class="phase5-signal"><b>分钟微观结构</b><span>评分 {{ fmt(signalValue(microstructure, 'microScore')) }}</span><span>开收盘背离 {{ fmt(signalValue(microstructure, 'openCloseDiv')) }}</span><span>VWAP 偏离 {{ fmt(signalValue(microstructure, 'vwapDevPct')) }}</span></div></el-col><el-col :xs="24" :md="8"><div class="phase5-signal"><b>财报文本变化度</b><span>变化分 {{ fmt(field(filingDiff, 'textChangeScore')) }}</span><span>相似度 {{ fmt(field(filingDiff, 'cosineSimilarity')) }} · 风险语调 {{ fmt(field(filingDiff, 'riskToneDelta')) }}</span></div></el-col></el-row>
    </el-card>

    <!-- 技术快照 -->
    <el-card shadow="never" class="panel mb16">
      <template #header><span class="panel-title">技术快照</span></template>
      <el-row :gutter="12">
        <el-col :xs="8" :sm="8" :md="4" v-for="cell in techCells" :key="cell.label">
          <div class="tech-cell">
            <div class="tech-label">{{ cell.label }}</div>
            <div class="tech-value">{{ cell.value }}</div>
          </div>
        </el-col>
      </el-row>
    </el-card>

    <!-- 个股舆情与异动 -->
    <el-card v-if="symbolSentiment" shadow="never" class="panel mb16">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">个股舆情与异动</span>
          <span class="panel-sub" v-if="symbolSentiment.asOf">截至 {{ symbolSentiment.asOf }} · 72h 匹配 {{ symbolSentiment.newsCount ?? 0 }} 条</span>
        </div>
      </template>
      <div class="sym-sent-bar">
        <el-tag v-if="symbolSentiment.score != null" :type="symSentTagType(symbolSentiment.score)" effect="dark">
          72h 舆情分 {{ Number(symbolSentiment.score).toFixed(1) }}（{{ symSentDirText(symbolSentiment.score) }}）
        </el-tag>
        <span v-if="symbolSentiment.lastTitle" class="sym-sent-title">最新：{{ symbolSentiment.lastTitle }}</span>
      </div>
      <el-descriptions :column="isPhone ? 2 : 4" size="small" border class="mt12">
        <el-descriptions-item label="ABSA 分">{{ fmt(symbolSentiment.absaScore) }}</el-descriptions-item>
        <el-descriptions-item label="ABSA Surprise">{{ fmt(symbolSentiment.absaSurprise) }}</el-descriptions-item>
        <el-descriptions-item label="新颖度">{{ fmt(symbolSentiment.absaNovelty) }}</el-descriptions-item>
        <el-descriptions-item label="传播分">{{ fmt(symbolSentiment.propagatedScore) }}</el-descriptions-item>
        <el-descriptions-item label="时序 Z">{{ fmt(symbolSentiment.tsZscore) }}</el-descriptions-item>
        <el-descriptions-item label="横截面排名">{{ fmt(symbolSentiment.csRank) }}</el-descriptions-item>
        <el-descriptions-item label="情绪背离">{{ fmt(symbolSentiment.divergence) }}</el-descriptions-item>
        <el-descriptions-item label="高风险事件">{{ symbolSentiment.highRiskCount ?? '--' }}</el-descriptions-item>
        <el-descriptions-item label="情绪动量">{{ fmt(symbolSentiment.sentMom) }}</el-descriptions-item>
        <el-descriptions-item label="情绪加速度">{{ fmt(symbolSentiment.sentAcc) }}</el-descriptions-item>
        <el-descriptions-item label="观点分歧">{{ fmt(symbolSentiment.disagreement) }}</el-descriptions-item>
      </el-descriptions>
      <div v-if="symbolSentiment.events && symbolSentiment.events.length" class="sym-events">
        <div class="sym-event-row" v-for="(ev, idx) in symbolSentiment.events" :key="(ev.day || '') + idx">
          <el-tag size="small" type="warning" effect="plain">
            资讯突增 {{ ev.day }} · {{ ev.newsCount }} 条（{{ Number(ev.ratio || 0).toFixed(1) }}x 均值）
          </el-tag>
          <span class="sym-event-sample" v-if="ev.sampleTitle">{{ ev.sampleTitle }}</span>
        </div>
      </div>
    </el-card>

    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :md="12">
        <el-card v-if="eventClusters.length" shadow="never" class="panel">
          <template #header><span class="panel-title">48h ABSA 事件簇</span></template>
          <el-timeline><el-timeline-item v-for="(event, idx) in eventClusters" :key="event.clusterId || event.eventId || idx" :timestamp="event.lastSeenAt || event.eventTime || event.occurredAt || event.createdAt || ''">{{ event.repTitle || event.multiSourceSummary || event.eventType || '事件簇' }} <span class="muted">{{ event.verificationState || '--' }} · {{ event.lifecycleStage || '--' }} · Burst {{ fmt(event.burstZscore) }}</span></el-timeline-item></el-timeline>
        </el-card>
      </el-col>
      <el-col :xs="24" :md="12">
        <el-card v-if="entityLinkage.length" shadow="never" class="panel">
          <template #header><span class="panel-title">产业链联动</span></template>
          <div v-for="(link, idx) in entityLinkage" :key="link.dstSymbol || link.entityId || idx" class="sym-event-row">{{ link.dstMarket || '--' }}:{{ link.dstSymbol || '--' }} · {{ relationTypeLabel(link.relationType) }} <span class="muted">权重 {{ fmt(link.effectiveWeight ?? link.weight) }} · {{ link.pathHops ?? '--' }} 跳 · 同步 {{ fmt(link.syncCorr) }} · 领先滞后 {{ fmt(link.leadLagCorr) }}</span></div>
        </el-card>
      </el-col>
    </el-row>

    <!-- K线 -->
    <el-card shadow="never" class="panel mb16" v-loading="allLoading">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">K线走势</span>
          <span class="panel-sub">近 {{ historyItems.length }} 日 · 截止 {{ historyEnd }}
            <el-button link type="primary" class="to-kline" @click="goKline">专业K线 ›</el-button>
          </span>
        </div>
      </template>
      <div ref="chartRef" class="kline-chart"></div>
    </el-card>

    <!-- ML 排序预测与 SHAP 因子归因 -->
    <el-card shadow="never" class="panel mb16" v-loading="mlLoading">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">
            ML 排序预测与 SHAP 因子归因
            <span v-if="activeMlPred?.tradeDate" class="panel-sub" style="margin-left: 8px">
              as-of {{ activeMlPred.tradeDate }} · {{ activeMlPred.modelVersion || 'p6' }}
            </span>
          </span>
          <div class="ml-head-acts">
            <el-tag v-if="activeMlPred" size="small" :type="psiTagType(activeMlPred.psiStatus)" effect="plain" style="margin-right: 8px">
              PSI {{ psiText(activeMlPred.psiStatus) }}
            </el-tag>
            <el-radio-group v-model="mlHorizon" size="small" @change="loadMlGate">
              <el-radio-button :label="5">5日</el-radio-button>
              <el-radio-button :label="10">10日</el-radio-button>
            </el-radio-group>
          </div>
        </div>
      </template>
      <el-alert v-if="mlGate" class="mb16" :closable="false" :type="mlGate.gatePassed === false ? 'warning' : 'success'" :title="`ML 门控：${mlGate.gatePassed === false ? '未通过' : '通过'}${mlGate.shadowMode ? ' · Shadow Mode，仅影子评估' : ''}${mlGate.gateReason ? ' · ' + mlGate.gateReason : ''}`" />
      <template v-if="activeMlPred">
        <el-row :gutter="12" class="quote-grid mb16">
          <el-col :xs="12" :sm="8" :md="4"><div class="q-item"><span>ML 融合分</span><b>{{ fmt(activeMlPred.ensembleScore) }}</b></div></el-col>
          <el-col :xs="12" :sm="8" :md="4"><div class="q-item"><span>Ridge 基线分</span><b>{{ fmt(activeMlPred.ridgeScore) }}</b></div></el-col>
          <el-col :xs="12" :sm="8" :md="4"><div class="q-item"><span>LGBM Ranker</span><b>{{ fmt(activeMlPred.lgbmScore) }}</b></div></el-col>
          <el-col :xs="12" :sm="8" :md="6">
            <div class="q-item">
              <span>预期行业中性超额</span>
              <b :class="changeClass(activeMlPred.predExcessPct)">{{ fmtPct(activeMlPred.predExcessPct) }}</b>
            </div>
          </el-col>
          <el-col :xs="24" :sm="16" :md="6">
            <div class="q-item">
              <span>校准胜率 ({{ activeMlPred.calibrationMethod || 'sigmoid' }})</span>
              <b>{{ activeMlPred.calibratedProb != null ? (Number(activeMlPred.calibratedProb) * 100).toFixed(1) + '%' : '--' }}</b>
            </div>
          </el-col>
        </el-row>
        <ShapWaterfallChart :shap="activeMlPred.shap || null" :height="isPhone ? 230 : 270" :compact="isPhone" />
      </template>
      <el-empty v-else :image-size="56" description="暂无该标的 ML 预计算特征，等待 sfp-algo 训练周期完成" />
    </el-card>

    <!-- AI 研判 -->
    <el-card shadow="never" class="panel mb16">
      <template #header>
        <div class="panel-header">
          <div class="ai-head-title">
            <span class="panel-title">AI 研判</span>
            <el-tag v-if="isAiStale" type="warning" effect="dark" size="small">历史研判（非最新 · {{ aiStaleDays }}天前）</el-tag>
          </div>
          <el-button type="success" size="small" icon="MagicStick" :loading="aiLoading" @click="handleAi" v-hasPermi="['market:ai:analyze']">
            {{ latestAi ? '重新研判' : '立即研判' }}
          </el-button>
        </div>
      </template>
      <div v-if="latestAi">
        <el-alert
          v-if="isAiStale"
          type="warning"
          show-icon
          :closable="false"
          class="mb12"
          :title="`当前研判生成于 ${aiAnalysisTimeDisplay}（已超过 ${aiStaleDays} 天），市场与行情可能已发生变化，建议点击「重新研判」获取最新结论。`"
        />
        <el-space wrap>
          <el-tag :type="decisionTag(latestAi.finalDecision || latestAi.recommendation)" effect="dark">{{ latestAi.finalDecision || latestAi.recommendation || '--' }}</el-tag>
          <el-tag v-if="latestAi.stance || latestAi.trend" type="info" effect="plain">{{ latestAi.stance || latestAi.trend }}</el-tag>
          <el-tag v-if="isAiStale" type="warning" effect="plain">历史研判（非最新）</el-tag>
          <span>置信度 {{ latestAi.finalConfidence ?? latestAi.confidence ?? '--' }}%</span>
          <span class="muted">{{ aiAnalysisTimeDisplay || '--' }}</span>
        </el-space>
        <div class="ai-summary">{{ latestAi.summary || latestAi.summaryText || '--' }}</div>
        <el-descriptions :column="1" border size="small" style="margin-top: 12px">
          <el-descriptions-item label="指标">{{ latestAi.indicatorReview || '--' }}</el-descriptions-item>
          <el-descriptions-item label="舆情">{{ latestAi.sentimentReview || '--' }}</el-descriptions-item>
          <el-descriptions-item label="操作">{{ latestAi.operationAdvice || latestAi.advice || '--' }}</el-descriptions-item>
          <el-descriptions-item label="风险">{{ latestAi.riskWarning || '--' }}</el-descriptions-item>
        </el-descriptions>
      </div>
      <el-empty v-else description="暂无研判记录，点击立即研判" :image-size="70" />
    </el-card>

    <!-- 市场联动 -->
    <el-row :gutter="16" class="mb16">
      <el-col :xs="24" :md="12">
        <el-card shadow="never" class="panel">
          <template #header><span class="panel-title">市场动态</span></template>
          <div v-if="marketInsight">
            <div class="link-title">{{ marketInsight.headline }}</div>
            <div class="link-body">{{ marketInsight.summary }}</div>
          </div>
          <el-empty v-else description="暂无市场动态" :image-size="60" />
        </el-card>
      </el-col>
      <el-col :xs="24" :md="12">
        <el-card shadow="never" class="panel">
          <template #header><span class="panel-title">市场扫描</span></template>
          <div v-if="marketScan">
            <div class="link-title">{{ marketScan.headline }}</div>
            <div class="link-body">{{ marketScan.summary }}</div>
          </div>
          <el-empty v-else description="暂无扫描摘要" :image-size="60" />
        </el-card>
      </el-col>
    </el-row>

    <!-- 公告/资讯/讨论 -->
    <el-card shadow="never" class="panel">
      <el-tabs v-model="contentTab" @tab-change="onContentTab">
        <el-tab-pane label="公告" name="announcement" />
        <el-tab-pane label="资讯" name="news" />
        <el-tab-pane label="讨论" name="topic" />
      </el-tabs>
      <div class="content-actions">
        <el-button size="small" icon="Refresh" :loading="contentLoading" @click="loadContent(true)" v-hasPermi="['market:symbol:content']">强制刷新</el-button>
      </div>
      <div v-if="isPhone" class="m-card-list content-mlist" v-loading="contentLoading">
        <div
          v-for="(row, i) in contentList"
          :key="row.id || row.sourceLink || i"
          class="m-card ct-card"
          @click="(row.sourceLink || row.content || row.summary) && openDrawer(row)"
        >
          <div class="ct-title">{{ row.title }}</div>
          <div v-if="row.summary && row.summary !== row.title" class="ct-sum">{{ row.summary }}</div>
          <div class="ct-meta">
            <span>{{ row.sourceName || '--' }}</span>
            <span>{{ row.bind === 'briefing' ? '简报' : row.bind === 'sentiment' ? '舆情' : '标的' }}</span>
            <span class="ct-time">{{ row.publishedAt || '' }}</span>
          </div>
        </div>
      </div>
      <el-table v-else v-loading="contentLoading" :data="contentList" style="width: 100%">
        <el-table-column label="标题" prop="title" min-width="220" show-overflow-tooltip />
        <el-table-column label="摘要" prop="summary" min-width="240" show-overflow-tooltip />
        <el-table-column label="来源" prop="sourceName" width="120" />
        <el-table-column label="绑定" width="90">
          <template #default="scope">{{ scope.row.bind === 'briefing' ? '简报' : scope.row.bind === 'sentiment' ? '舆情' : '标的' }}</template>
        </el-table-column>
        <el-table-column label="时间" prop="publishedAt" width="170" />
        <el-table-column label="操作" width="110" align="center">
          <template #default="scope">
            <el-button
              link
              type="primary"
              @click="openDrawer(scope.row)"
              :disabled="!scope.row.sourceLink && !(scope.row.content || scope.row.summary)"
            >查看内容</el-button>
          </template>
        </el-table-column>
      </el-table>
      <el-alert v-if="contentMsg" :title="contentMsg" type="warning" :closable="false" show-icon style="margin-top: 8px" />
      <el-empty v-if="!contentLoading && contentList.length === 0" description="暂无该标的资讯" :image-size="60" />
    </el-card>

    <el-drawer v-model="drawerOpen" :size="isPhone ? '85%' : '50%'" :direction="isPhone ? 'btt' : 'rtl'" :title="drawerTitle || '内容详情'">
      <div v-if="drawerContent" class="drawer-body">{{ drawerContent }}</div>
      <el-alert
        v-else-if="safeDrawerUrl"
        type="info"
        show-icon
        :closable="false"
        class="mb16"
        title="该资讯未缓存完整正文，出于安全策略已禁用内嵌预览，请点击下方安全外链在新窗口阅读原文。"
      />
      <el-empty v-else description="暂无正文" :image-size="60" />
      <div v-if="safeDrawerUrl" class="drawer-link">
        <el-link type="primary" :href="safeDrawerUrl" target="_blank" rel="noopener noreferrer">在新窗口打开原文链接</el-link>
      </div>
    </el-drawer>
  </div>
</template>

<script setup name="MarketSymbolIndex">
import echarts from '@/utils/echarts'
import { sanitizeHttpUrl } from '@/utils/validate'
import { formatBeijingTime } from '@/utils/beijingTime'
import { listInstrument, getSymbolOverview, symbolAiAnalyze, getSymbolContent, getLatestAi, pollMarketJob, getAlgoMlPredictions, getAlgoEventClusters, getAlgoEntityGraphLinkage, getAlgoMlEval } from '@/api/market'
import ShapWaterfallChart from '@/components/ShapWaterfallChart/index.vue'
import { getSmartMoneySignals, getMicrostructureSignals, getFilingDiff, field } from '@/api/market/phase5Signals'
import { getQuotesHub } from '@/composables/useMarketQuotesWs'
import { useIsPhone } from '@/composables/useIsPhone'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const { proxy } = getCurrentInstance()
const route = useRoute()
const router = useRouter()
const isPhone = useIsPhone()

const instruments = ref([])
const symbol = ref((route.query.symbol || route.params.symbol || 'AAPL') + '')
const market = ref((route.query.market || 'US') + '')
const symbolKey = ref(symbol.value + '|' + market.value)

const overview = ref({})
const quote = ref({})
const tech = ref({})
const symbolSentiment = ref(null)
const eventClusters = ref([])
const entityLinkage = ref([])
const mlGate = ref(null)
const phase5Loaded = ref(false)
const phase5Loading = ref(false)
const phase5Error = ref('')
const smartMoney = ref(null)
const microstructure = ref(null)
const filingDiff = ref(null)
const overviewReq = useLatestRequest()
const algoReq = useLatestRequest()
const mlReq = useLatestRequest()
const phase5Req = useLatestRequest()
const contentReq = useLatestRequest()
const latestAi = ref(null)
const mlHorizon = ref(5)
const mlLoading = ref(false)
const mlPreds = ref([])
const activeMlPred = computed(() => {
  const list = mlPreds.value || []
  return list.find((r) => Number(r.horizon) === Number(mlHorizon.value)) || list[0] || null
})
const marketInsight = ref(null)
const marketScan = ref(null)
const historyItems = ref([])
const coreLoading = ref(false)
const allLoading = ref(false)
const aiLoading = ref(false)
const contentTab = ref('news')
const contentList = ref([])
const contentMsg = ref('')
const contentLoading = ref(false)
const drawerOpen = ref(false)
const drawerUrl = ref('')
const safeDrawerUrl = computed(() => sanitizeHttpUrl(drawerUrl.value))
const drawerTitle = ref('')
const drawerContent = ref('')
const chartRef = ref(null)
let chart = null

const historyEnd = computed(() => {
  const items = historyItems.value
  return items.length ? items[items.length - 1].date : '--'
})

function parseAnalysisTimestamp(raw) {
  if (!raw) return null
  if (raw instanceof Date) return Number.isNaN(raw.getTime()) ? null : raw.getTime()
  const s = String(raw).trim()
  if (!s) return null
  const hasZone = /[zZ]$/.test(s) || /[+-]\d{2}:?\d{2}$/.test(s)
  if (hasZone) {
    const ms = Date.parse(s)
    return Number.isNaN(ms) ? null : ms
  }
  const matched = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[ T](\d{1,2}):(\d{1,2})(?::(\d{1,2}))?)?/)
  if (matched) {
    const [, y, m, d, hh = '0', mm = '0', ss = '0'] = matched
    return Date.UTC(Number(y), Number(m) - 1, Number(d), Number(hh) - 8, Number(mm), Number(ss))
  }
  const fallback = Date.parse(s)
  return Number.isNaN(fallback) ? null : fallback
}

const aiAnalysisTimeDisplay = computed(() => {
  const raw = latestAi.value?.analysisTime
  if (!raw) return ''
  return formatBeijingTime(raw) || String(raw)
})

const aiStaleDays = computed(() => {
  const ts = parseAnalysisTimestamp(latestAi.value?.analysisTime)
  if (ts == null) return 0
  const diffMs = Date.now() - ts
  if (diffMs <= 7 * 24 * 60 * 60 * 1000) return 0
  return Math.floor(diffMs / (24 * 60 * 60 * 1000))
})

const isAiStale = computed(() => aiStaleDays.value > 0)

function relationTypeLabel(value) {
  const key = String(value || '').trim().toLowerCase()
  return {
    upstream: '上游',
    downstream: '下游',
    competitor: '竞争对手',
    supply_chain: '供应链',
    supplier: '供应商',
    customer: '客户',
    peer: '同行',
    partner: '合作'
  }[key] || value || '关联'
}

const techCells = computed(() => {
  const t = tech.value || {}
  return [
    { label: '趋势', value: t.trendLabel || '--' },
    { label: 'RSI', value: fmt(t.rsi) },
    { label: '动量', value: t.momentumScore ?? '--' },
    { label: '支撑', value: fmt(t.supportPrice) },
    { label: '阻力', value: fmt(t.resistancePrice) },
    { label: 'ATR', value: fmt(t.atr) }
  ]
})

function marketLabel(m) {
  return { US: '美股', CN: 'A股', HK: '港股' }[m] || m || '--'
}
function fmt(v) {
  if (v === null || v === undefined || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(2) : String(v)
}
function fmtPct(v) {
  if (v === null || v === undefined || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(2) + '%' : String(v)
}
function fmtVol(v) {
  if (v === null || v === undefined) return '--'
  const n = Number(v)
  if (!Number.isFinite(n)) return String(v)
  if (n >= 1e8) return (n / 1e8).toFixed(2) + '亿'
  if (n >= 1e4) return (n / 1e4).toFixed(2) + '万'
  return n.toFixed(0)
}
function changeClass(rate) {
  const n = Number(rate)
  if (!Number.isFinite(n) || n === 0) return ''
  return n > 0 ? 'up' : 'down'
}
function decisionTag(d) {
  if (!d) return 'info'
  if (String(d).includes('买') || d === 'BUY') return 'danger'
  if (String(d).includes('卖') || d === 'SELL') return 'success'
  return 'warning'
}
function symSentTagType(score) {
  const n = Number(score)
  if (!Number.isFinite(n)) return 'info'
  if (n >= 15) return 'danger'
  if (n <= -15) return 'success'
  return 'info'
}
function symSentDirText(score) {
  const n = Number(score)
  if (!Number.isFinite(n)) return '中性'
  if (n >= 15) return '偏多'
  if (n <= -15) return '偏空'
  return '中性'
}
function goBack() {
  router.back()
}
function goKline() {
  router.push({ path: '/market/kline', query: { symbol: symbol.value, market: market.value || 'US' } })
}
function openDrawer(row) {
  drawerTitle.value = row.title || '内容详情'
  drawerContent.value = row.content || row.summary || ''
  drawerUrl.value = row.sourceLink || ''
  drawerOpen.value = true
}

function loadInstruments() {
  listInstrument().then(res => {
    instruments.value = res.data || []
  })
}

function resetSymbolTransientState() {
  contentList.value = []
  contentMsg.value = ''
  smartMoney.value = null
  microstructure.value = null
  filingDiff.value = null
  phase5Loaded.value = false
  phase5Loading.value = false
  phase5Error.value = ''
}

function onSymbolChange(val) {
  const [s, m] = String(val).split('|')
  if (!s) return
  symbol.value = s
  market.value = m || 'US'
  symbolKey.value = `${symbol.value}|${market.value}`
  resetSymbolTransientState()
  router.replace({ path: '/market/symbol', query: { symbol: s, market: m || 'US' } })
  loadAll()
}

let unsubQuotes = null
function quoteMatches(q, sym, mkt) {
  return String(q.symbol || '').toUpperCase() === String(sym || '').toUpperCase()
    && String(q.market || 'US').toUpperCase() === String(mkt || 'US').toUpperCase()
}
function dropQuoteSub() {
  if (unsubQuotes) { unsubQuotes(); unsubQuotes = null }
}
function syncQuoteSub() {
  dropQuoteSub()
  if (!symbol.value) return
  unsubQuotes = getQuotesHub().subscribeQuotes([{ symbol: symbol.value, market: market.value || 'US' }], (payload) => {
    const hit = ((payload && payload.items) || []).find(q => quoteMatches(q, symbol.value, market.value))
    if (!hit || hit.last == null) return
    const last = Number(hit.last)
    const prev = Number(quote.value.prevClose || quote.value.preClose)
    const chg = hit.changePct ?? hit.changeRate
    quote.value = {
      ...quote.value,
      last,
      changeRate: chg != null ? Number(chg) : (prev ? (last / prev - 1) * 100 : quote.value.changeRate),
      change: prev ? last - prev : quote.value.change,
      source: hit.source || 'live',
      quoteTime: hit.quoteTime || quote.value.quoteTime
    }
  })
}

function applyCore(data) {
  overview.value = data || {}
  quote.value = data.quote || {}
  tech.value = data.techSnapshot || {}
  symbolSentiment.value = data.symbolSentiment || null
  latestAi.value = data.latestAiAnalysis || null
  syncQuoteSub()
}

function applyAll(data) {
  historyItems.value = (data.history && data.history.items) || []
  marketInsight.value = data.marketInsight || null
  marketScan.value = data.marketScan || null
  const cache = data.contentCache || {}
  if (cache[contentTab.value]) {
    contentList.value = cache[contentTab.value]
  } else {
    // overview 未内嵌当前 Tab 内容时主动拉取，否则首屏内容 Tab 一直空白
    loadContent(false)
  }
  renderChart()
}

function loadAll() {
  const { isLatest } = overviewReq.next()
  coreLoading.value = true
  allLoading.value = true
  loadMlPredictions()
  loadAlgoContext()
  getSymbolOverview(symbol.value, { market: market.value, include: 'all', historyLimit: 120 })
    .then(res => {
      if (!isLatest()) return
      const data = res?.data || {}
      applyCore(data)
      applyAll(data)
    })
    .catch((err) => {
      if (!isLatest() || isCanceledError(err)) return
    })
    .finally(() => {
      if (isLatest()) {
        coreLoading.value = false
        allLoading.value = false
      }
    })
}
async function loadAlgoContext() {
  const { isLatest } = algoReq.next()
  const query = { symbol: symbol.value, market: market.value, hours: 48 }
  const results = await Promise.allSettled([
    getAlgoEventClusters(query),
    getAlgoEntityGraphLinkage(query),
    getAlgoMlEval({ market: market.value, horizon: mlHorizon.value })
  ])
  if (!isLatest()) return
  const dataOf = (result) => result.status === 'fulfilled' ? result.value?.data : null
  const clusters = dataOf(results[0]); eventClusters.value = Array.isArray(clusters?.items) ? clusters.items : Array.isArray(clusters) ? clusters : []
  const linkage = dataOf(results[1]); entityLinkage.value = Array.isArray(linkage?.items) ? linkage.items : Array.isArray(linkage) ? linkage : []
  const gates = dataOf(results[2]); mlGate.value = (Array.isArray(gates) ? gates : gates?.items || [gates]).find(row => row && (!row.symbol || row.symbol === symbol.value)) || null
}
async function loadMlGate() {
  const curSymbol = symbol.value
  const curMarket = market.value
  try {
    const res = await getAlgoMlEval({ market: curMarket, horizon: mlHorizon.value })
    if (curSymbol !== symbol.value || curMarket !== market.value) return
    const data = res?.data
    const rows = Array.isArray(data) ? data : data?.items || (data ? [data] : [])
    mlGate.value = rows.find(row => row && (!row.symbol || String(row.symbol).toUpperCase() === String(curSymbol).toUpperCase())) || null
  } catch { mlGate.value = null }
}
function signalRecord(res, symbolCode) {
  const data = res?.data ?? res
  const list = Array.isArray(data) ? data : data?.items || data?.rows || data?.signals || (data && typeof data === 'object' ? [data] : [])
  return list.find((row) => !row.symbol || String(row.symbol).toUpperCase() === String(symbolCode).toUpperCase()) || null
}
function signalValue(row, ...keys) { return keys.map((key) => field(row, key)).find((value) => value != null) }
async function loadPhase5Signals() {
  const { signal, isLatest } = phase5Req.next()
  phase5Loading.value = true
  phase5Error.value = ''
  const params = { symbol: symbol.value, market: market.value }
  const opts = { signal, silent: true }
  const results = await Promise.allSettled([
    getSmartMoneySignals(params, opts),
    getMicrostructureSignals(params, opts),
    getFilingDiff(params, opts)
  ])
  if (!isLatest()) return
  const allRejected = results.every((r) => r.status === 'rejected' && !isCanceledError(r.reason))
  if (allRejected) {
    phase5Error.value = results[0].reason?.message || '信号接口暂不可用'
    phase5Loading.value = false
    return
  }
  smartMoney.value = results[0].status === 'fulfilled' ? signalRecord(results[0].value, symbol.value) : null
  microstructure.value = results[1].status === 'fulfilled' ? signalRecord(results[1].value, symbol.value) : null
  filingDiff.value = results[2].status === 'fulfilled' ? signalRecord(results[2].value, symbol.value) : null
  phase5Loaded.value = true
  phase5Loading.value = false
}

function applyLatestAi(data) {
  latestAi.value = {
    finalDecision: data.finalDecision || data.recommendation,
    recommendation: data.recommendation || data.finalDecision,
    finalConfidence: data.finalConfidence ?? data.confidence,
    confidence: data.confidence ?? data.finalConfidence,
    stance: data.stance || data.trend,
    trend: data.trend || data.stance,
    summary: data.summary || data.summaryText,
    indicatorReview: data.indicatorReview,
    sentimentReview: data.sentimentReview,
    operationAdvice: data.operationAdvice || data.advice,
    advice: data.advice || data.operationAdvice,
    riskWarning: data.riskWarning,
    analysisTime: data.analysisTime || new Date().toLocaleString()
  }
}

async function handleAi() {
  aiLoading.value = true
  try {
    const res = await symbolAiAnalyze(symbol.value, { market: market.value, days: 120 })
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
      const latest = await getLatestAi(symbol.value, { market: market.value })
      applyLatestAi(latest.data || {})
      return
    }
    if (data.ok) {
      proxy.$modal.msgSuccess(data.message || '研判完成')
      applyLatestAi(data)
    } else {
      proxy.$modal.msgWarning(data.message || '研判失败')
    }
  } finally {
    aiLoading.value = false
  }
}

function loadContent(refresh = false) {
  const { isLatest } = contentReq.next()
  contentLoading.value = true
  getSymbolContent(symbol.value, {
    market: market.value,
    type: contentTab.value,
    limit: 20,
    refresh: !!refresh,
    related: contentTab.value === 'news'
  })
    .then(res => {
      if (!isLatest()) return
      contentList.value = (res.data && res.data.items) || []
      contentMsg.value = (res.data && res.data.message) || ''
    })
    .catch((err) => {
      if (!isLatest() || isCanceledError(err)) return
      contentList.value = []
      contentMsg.value = '资讯加载失败，请稍后点击强制刷新重试'
    })
    .finally(() => {
      if (isLatest()) contentLoading.value = false
    })
}

function onContentTab() {
  loadContent(false)
}

function renderChart() {
  if (!chartRef.value) return
  if (!chart) chart = echarts.init(chartRef.value)
  const items = historyItems.value || []
  const phone = isPhone.value
  chart.setOption({
    grid: phone ? { left: 44, right: 8, top: 12, bottom: 24 } : { left: 48, right: 16, top: 24, bottom: 32 },
    tooltip: { trigger: 'axis', confine: true },
    dataZoom: phone ? [{ type: 'inside' }] : [],
    xAxis: { type: 'category', data: items.map(i => i.date), boundaryGap: false },
    yAxis: { type: 'value', scale: true, splitLine: { lineStyle: { type: 'dashed' } } },
    series: [
      {
        type: 'line',
        data: items.map(i => i.close),
        smooth: true,
        showSymbol: false,
        areaStyle: { opacity: 0.12 },
        lineStyle: { width: 2 }
      }
    ]
  })
}

function psiTagType(st) {
  if (st === 'drift') return 'danger'
  if (st === 'warn') return 'warning'
  return 'success'
}
function psiText(st) {
  return { ok: '稳定', warn: '轻度偏移', drift: '显著漂移' }[st] || st || '稳定'
}
function loadMlPredictions() {
  if (!symbol.value) return
  const { isLatest } = mlReq.next()
  mlLoading.value = true
  getAlgoMlPredictions({ symbol: symbol.value, market: market.value })
    .then(res => {
      if (!isLatest()) return
      mlPreds.value = Array.isArray(res?.data) ? res.data : []
    })
    .catch((err) => {
      if (!isLatest() || isCanceledError(err)) return
      mlPreds.value = []
    })
    .finally(() => {
      if (isLatest()) mlLoading.value = false
    })
}

function handleResize() {
  chart && chart.resize()
}

watch(
  () => [route.path, route.query.symbol, route.query.market],
  ([p, qSym, qMkt]) => {
    if (p !== '/market/symbol' || !qSym) return
    const nextSym = String(qSym).trim()
    const nextMkt = String(qMkt || 'US').trim().toUpperCase()
    if (nextSym !== symbol.value || nextMkt !== market.value) {
      symbol.value = nextSym
      market.value = nextMkt
      symbolKey.value = `${nextSym}|${nextMkt}`
      resetSymbolTransientState()
      loadAll()
    }
  }
)

onMounted(() => {
  loadInstruments()
  loadAll()
  window.addEventListener('resize', handleResize)
})
onActivated(() => {
  syncQuoteSub()
  nextTick(handleResize)
})
onDeactivated(() => {
  dropQuoteSub()
  overviewReq.cancel()
  algoReq.cancel()
  mlReq.cancel()
  phase5Req.cancel()
  contentReq.cancel()
})
onBeforeUnmount(() => {
  dropQuoteSub()
  overviewReq.cancel()
  algoReq.cancel()
  mlReq.cancel()
  phase5Req.cancel()
  contentReq.cancel()
  window.removeEventListener('resize', handleResize)
  if (chart) {
    chart.dispose()
    chart = null
  }
})
</script>

<style lang="scss" scoped>
@use "@/assets/styles/mobile-mixins.scss" as m;
.symbol-detail {
  .top-bar {
    display: flex;
    gap: 12px;
    align-items: center;
    margin-bottom: 12px;
  }
  .panel {
    border-radius: 12px;
  }
  .panel-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .ai-head-title {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .mb12 {
    margin-bottom: 12px;
  }
  .panel-title {
    font-weight: 600;
  }
  .panel-sub {
    font-size: 12px;
    color: #909399;
  }
  .hero {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    margin-bottom: 16px;
    .hero-code {
      font-size: 24px;
      font-weight: 700;
    }
    .hero-name {
      color: #606266;
      margin: 4px 0 8px;
    }
    .hero-price {
      text-align: right;
      .price {
        font-size: 32px;
        font-weight: 700;
      }
      &.up .price,
      &.up .chg {
        color: #f56c6c;
      }
      &.down .price,
      &.down .chg {
        color: #67c23a;
      }
    }
  }
  .quote-grid .q-item {
    background: var(--el-fill-color-light);
    border-radius: 8px;
    padding: 10px;
    span {
      display: block;
      font-size: 12px;
      color: #909399;
      margin-bottom: 4px;
    }
    b {
      font-size: 14px;
      &.up { color: #f56c6c; }
      &.down { color: #67c23a; }
    }
  }
  .ml-head-acts {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 4px;
  }
  .tech-cell {
    background: var(--el-fill-color-light);
    border-radius: 10px;
    padding: 14px 12px;
    margin-bottom: 10px;
    text-align: center;
    .tech-label {
      font-size: 12px;
      color: #909399;
      margin-bottom: 6px;
    }
    .tech-value {
      font-size: 16px;
      font-weight: 600;
    }
  }
  .sym-sent-bar {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
    .sym-sent-title {
      font-size: 13px;
      color: #606266;
      line-height: 1.5;
    }
  }
  .sym-events {
    margin-top: 10px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .sym-event-row {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    .sym-event-sample {
      font-size: 12px;
      color: #606266;
    }
  }
  .kline-chart {
    height: 360px;
  }
  .ai-summary {
    margin-top: 12px;
    line-height: 1.7;
    color: var(--text-emphasis, #303133);
  }
  .muted {
    color: #909399;
    font-size: 12px;
  }
  .link-title {
    font-weight: 600;
    margin-bottom: 8px;
  }
  .link-body {
    color: #606266;
    line-height: 1.6;
    font-size: 13px;
  }
  .content-actions {
    margin-bottom: 8px;
  }
  .iframe-box {
    width: 100%;
    height: 80vh;
    border: 0;
  }
  .drawer-body {
    white-space: pre-wrap;
    line-height: 1.75;
    font-size: 14px;
    color: var(--text-emphasis, #303133);
    margin-bottom: 16px;
  }
  .drawer-link {
    margin-bottom: 12px;
  }
  .mb16 {
    margin-bottom: 16px;
  }
}

.symbol-detail .to-kline { margin-left: 6px; font-size: 12px; vertical-align: baseline; }
@include m.phone {
  .symbol-detail {
    .mb16 { margin-bottom: 10px; }
    .top-bar { gap: 8px; margin-bottom: 10px;
      .sym-select { flex: 1; width: auto !important; min-width: 0; }
      .el-button { margin-left: 0; height: var(--m-tap); }
    }
    .hero { margin-bottom: 10px; gap: 10px;
      .hero-code { font-size: var(--m-fs-xl); }
      .hero-name { margin: 2px 0 6px; font-size: 13px; }
      .hero-price { .price { font-size: 26px; line-height: 1.2; } .chg { font-size: 13px; display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 4px; .el-tag { margin-left: 0 !important; } } }
    }
    .quote-grid .q-item { padding: 6px 8px; margin-bottom: 8px; span { margin-bottom: 2px; font-size: 11px; } b { font-size: 13px; } }
    .tech-cell { padding: 8px 6px; margin-bottom: 8px; .tech-label { margin-bottom: 2px; font-size: 11px; } .tech-value { font-size: 14px; } }
    .panel-header { flex-wrap: wrap; gap: 4px; }
    .kline-chart { height: 240px; }
    .ai-summary { font-size: 14px; }
    :deep(.el-descriptions__label) { width: 52px; white-space: nowrap; }
    .el-row.mb16 > .el-col + .el-col { margin-top: 10px; }
    .content-mlist { min-height: 80px; }
    .ct-card { padding: 10px 12px; cursor: pointer; &:active { background: var(--el-fill-color-light); } }
    .ct-title { font-size: var(--m-fs-md); font-weight: 600; line-height: 1.45; }
    .ct-sum { margin-top: 4px; font-size: 13px; color: var(--el-text-color-regular); line-height: 1.5; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
    .ct-meta { display: flex; gap: 8px; margin-top: 6px; font-size: var(--m-fs-xs); color: var(--el-text-color-secondary); .ct-time { margin-left: auto; } }
    .iframe-box { height: 70vh; }
  }
}
</style>
