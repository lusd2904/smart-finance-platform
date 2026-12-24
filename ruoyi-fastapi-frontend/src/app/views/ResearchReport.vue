<template>
  <div class="rr">
    <header class="rr__bar">
      <button type="button" class="rr__back" aria-label="返回" @click="back">‹</button>
      <div class="rr__title">
        <b>{{ symbol }}</b>
        <span v-if="c.nameCn || c.nameEn">{{ c.nameCn || c.nameEn }}</span>
      </div>
      <span v-if="c.rating" class="tag" :class="ratingClass(c.rating)">{{ c.rating }}</span>
    </header>

    <div v-if="loading" class="rr__state">加载中…</div>
    <button v-else-if="error" type="button" class="rr__state rr__retry" @click="load">加载失败 · 重试</button>

    <main v-else-if="data" class="rr__main">
      <section class="rr__card rr__head">
        <div class="rr__score">
          <div><b class="m-num">{{ fmt(c.totalScore, 0) }}</b><small>/30</small></div>
          <div class="muted">
            排名 #{{ c.rankNo ?? '--' }}
            <template v-if="c.prevRank"> · 上期 #{{ c.prevRank }}{{ c.prevRating ? ' ' + c.prevRating : '' }}</template>
          </div>
        </div>
        <div class="rr__sub">{{ [c.sector, c.subIndustry].filter(Boolean).join(' · ') }}</div>
        <div class="rr__dims">
          <span v-for="d in dims" :key="d.k">{{ d.k }} <b>{{ c[d.f] ?? '-' }}</b></span>
        </div>
        <div v-if="algoLine" class="muted rr__meta">{{ algoLine }}</div>
        <div v-if="batch.batchCode" class="muted rr__meta">{{ batch.batchCode }} · {{ batch.asOfDate }}<template v-if="report && report.updateTime"> · 更新 {{ report.updateTime }}</template></div>
      </section>

      <section class="rr__card">
        <div class="rr__grid">
          <div v-for="m in metrics" :key="m.k">
            <span class="k">{{ m.k }}</span>
            <span class="v m-num" :class="m.tone ? tone(m.raw) : ''">{{ m.v }}</span>
          </div>
        </div>
      </section>

      <section v-if="c.conclusion || c.actionPlan || c.accountRule" class="rr__card">
        <p v-if="c.conclusion" class="rr__p"><b>结论</b>{{ c.conclusion }}</p>
        <p v-if="c.actionPlan" class="rr__p"><b>操作计划</b>{{ c.actionPlan }}</p>
        <p v-if="c.accountRule" class="rr__p"><b>账户规则</b>{{ c.accountRule }}</p>
      </section>

      <section v-if="financials.length" class="rr__card">
        <div class="rr__h">结构化财务与 EPS 预期差</div>
        <div v-for="item in financials" :key="item.periodEnd + item.fiscalPeriod" class="rr__financial">
          <b>{{ item.periodEnd || item.fiscalPeriod || '财务指标' }}</b>
          <span>营收(亿) {{ fmtYi(item.revenue) }}</span>
          <span>营收 YoY {{ pctPoints(item.revenueYoy) }}</span>
          <span>净利(亿) {{ fmtYi(item.netIncome) }}</span>
          <span>毛利率 {{ pctPoints(item.grossMargin) }}</span>
          <span>FCF(亿) {{ fmtYi(item.freeCashFlow) }}</span>
          <span>EPS {{ fmt(item.epsActual) }}</span>
          <span :class="tone(item.epsSurprisePct)">预期差 {{ pctPoints(item.epsSurprisePct) }}</span>
          <small>{{ item.source || '' }}</small>
          <small v-if="item.filed_date || item.filedDate">披露日期 {{ item.filed_date || item.filedDate }}</small>
        </div>
      </section>

      <section v-if="hasDebate" class="rr__card">
        <div class="rr__debate-head">
          <div class="rr__h">Bull / Bear / Risk 辩论</div>
          <span class="tag">{{ debate.verdict || '--' }} · {{ debate.confidence ?? '--' }}分</span>
        </div>
        <div class="rr__badges">
          <span class="tag" :class="debate.citationValid ? 'is-buy' : 'is-hold'">{{ debate.citationValid ? '引用已核验' : '引用待核验' }}</span>
          <span class="tag" :class="debate.numberCheckPassed ? 'is-buy' : 'is-hold'">{{ debate.numberCheckPassed ? '数字已核验' : '数字待核验' }}</span>
        </div>
        <p v-for="side in debateSides" :key="side.label" class="rr__debate"><b>{{ side.label }}</b>{{ side.item.thesis || '--' }}
          <span v-for="point in side.item.keyPoints" :key="point" class="rr__cite">{{ point }}</span>
          <span v-if="side.item.citations.length" class="rr__cite">引用：{{ side.item.citations.map(citationText).join(' · ') }}</span>
          <span v-if="side.item.keyNumbers.length" class="rr__cite">数字：{{ side.item.keyNumbers.map(numberText).join(' · ') }}</span>
        </p>
        <p v-for="warning in debate.hallucinationWarnings" :key="warning" class="rr__warning">{{ warning }}</p>
      </section>

      <section v-for="(rp, i) in reports" :key="i" class="rr__card rr__md">
        <MarkdownRender
          :content="sanitizeResearchMd(rp.contentMd)"
          :custom-markdown-it="disableResearchMath"
          :is-dark="false"
        />
      </section>
      <div v-if="!reports.length" class="rr__state">暂无报告</div>

      <section v-if="history.length > 1" class="rr__card">
        <div class="rr__h">历史批次</div>
        <div class="rr__hist" v-for="h in history" :key="h.batchId">
          <span>{{ h.asOfDate }}</span>
          <span class="tag" :class="ratingClass(h.rating)">{{ h.rating }}</span>
          <span class="m-num">{{ h.totalScore }}/30 · #{{ h.rankNo }}</span>
        </div>
      </section>
    </main>

    <footer v-if="data" class="rr__foot">
      <button type="button" @click="goSymbol">看行情</button>
    </footer>
  </div>
</template>

<script setup name="AppResearchReport">
import { MarkdownRender } from 'markstream-vue'
import 'markstream-vue/index.css'
import { getResearchDetail } from '@/api/market/research'
import { getAlgoSymbolSentiment, getAlgoRatingChanges } from '@/api/market'
import { unwrapList } from '@/app/utils/payload'
import { normalizeResearchDetail } from '@/app/utils/researchHelper'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const route = useRoute()
const router = useRouter()
const symbol = computed(() => String(route.params.symbol || '').toUpperCase())
const loading = ref(false)
const error = ref(false)
const data = ref(null)
const c = computed(() => (data.value && data.value.company) || {})
const batch = computed(() => (data.value && data.value.batch) || {})
const reports = computed(() => (data.value && data.value.reports) || [])
const report = computed(() => reports.value[0])
const history = computed(() => (data.value && data.value.history) || [])
const researchMarket = computed(() => {
  const indexCode = String(batch.value.indexCode || route.query.indexCode || '')
  return indexCode === 'HK_CORE' ? 'HK' : indexCode === 'CN_CORE' ? 'CN' : (route.query.market || c.value.market || 'US')
})
const currencyLabel = computed(() => ({ HK: 'HKD', CN: 'CNY', US: 'USD' })[researchMarket.value] || '')
const normalizedResearch = computed(() => normalizeResearchDetail(data.value || {}))
const financials = computed(() => normalizedResearch.value.financials.map((item, index) => ({
  ...item,
  filed_date: data.value?.financials?.[index]?.filed_date || data.value?.financials?.[index]?.filedDate || ''
})))
const debate = computed(() => normalizedResearch.value.debate)
const hasDebate = computed(() => Boolean(data.value && data.value.debate))
const debateSides = computed(() => [
  { label: '看多 (Bull)：', item: debate.value.bull },
  { label: '看空 (Bear)：', item: debate.value.bear },
  { label: '风控 (Risk)：', item: debate.value.risk }
].filter((side) => side.item))

const dims = [
  { k: '财务', f: 'scoreFinancial' }, { k: '成长', f: 'scoreGrowth' }, { k: '护城河', f: 'scoreMoat' },
  { k: '估值', f: 'scoreValuation' }, { k: '催化', f: 'scoreCatalyst' }, { k: '回报', f: 'scoreReturn' }
]

function disableResearchMath(md) {
  try { md.inline.ruler.disable(['math']) } catch { /* ignore */ }
  try { md.block.ruler.disable(['math_block', 'explicit_math_block']) } catch { /* ignore */ }
  return md
}

function sanitizeResearchMd(raw) {
  const text = String(raw || '')
  if (!text.includes('$')) return text
  // 跳过围栏代码块与行内代码，对研报中的货币符号 $（如 $12.5B / $485.20）做转义，避免触发行内 LaTeX 解析
  return text
    .split(/(```[\s\S]*?```|`[^`\n]+`)/g)
    .map((segment, idx) => (idx % 2 === 1 ? segment : segment.replace(/(?<!\\)\$(?=\s*\d)/g, '\\$')))
    .join('')
}

function fmt(v, d = 2) {
  if (v == null || v === '' || Number.isNaN(Number(v))) return '--'
  return Number(v).toFixed(d)
}
function pct(v) {
  if (v == null || Number.isNaN(Number(v))) return '--'
  const n = Number(v) * 100
  return (n > 0 ? '+' : '') + n.toFixed(1) + '%'
}
function citationText(item) { return typeof item === 'string' ? item : item?.title || item?.source || item?.url || JSON.stringify(item) }
function numberText(item) { return typeof item === 'string' ? item : [item?.name, item?.value, item?.unit].filter(Boolean).join(' ') || JSON.stringify(item) }
function pctPoints(value) { return value == null ? '--' : (Number(value) > 0 ? '+' : '') + Number(value).toFixed(1) + '%' }
function fmtYi(value) { return value == null ? '--' : fmt(Number(value) / 1e8) }
function tone(v) {
  if (v == null || Number(v) === 0 || Number.isNaN(Number(v))) return ''
  return Number(v) > 0 ? 'up' : 'down'
}
function ratingClass(r) {
  return { 建议买入: 'is-buy', 逢低关注: 'is-watch', 持有观望: 'is-hold', 不建议买入: 'is-avoid' }[r] || ''
}

const metrics = computed(() => {
  const x = c.value
  return [
    { k: '现价(' + currencyLabel.value + ')', v: fmt(x.price) },
    { k: '目标价(' + currencyLabel.value + ')', v: fmt(x.targetPrice) },
    { k: '目标空间', v: pct(x.targetUpside), raw: x.targetUpside, tone: true },
    { k: '距52周高', v: pct(x.off52wHigh), raw: x.off52wHigh, tone: true },
    { k: '1年涨跌', v: pct(x.chg1y), raw: x.chg1y, tone: true },
    { k: '5年涨跌', v: pct(x.chg5y), raw: x.chg5y, tone: true },
    { k: '市值(十亿)', v: fmt(x.marketCapB, 1) },
    { k: '营收增速', v: pct(x.revGrowth), raw: x.revGrowth, tone: true },
    { k: 'EPS增速', v: pct(x.epsGrowth), raw: x.epsGrowth, tone: true },
    { k: '营业利润率', v: pct(x.opMargin) },
    { k: '远期PE', v: fmt(x.fwdPe, 1) },
    { k: 'TTM PE', v: fmt(x.ttmPe, 1) },
    { k: '历史PE', v: x.histPe || '--' },
    { k: 'EV/EBITDA', v: fmt(x.evEbitda, 1) },
    { k: 'FCF收益率', v: pct(x.fcfYield) },
    { k: '净债/EBITDA', v: fmt(x.netDebtEbitda, 2) },
    { k: '股息率', v: x.divYieldPct != null ? fmt(x.divYieldPct, 2) + '%' : '--' },
    { k: '分析师', v: x.analystRating || '--' },
    { k: '下次财报', v: x.nextEarnings || '--' }
  ]
})

// 舆情分 + 最近一次评级变化（只读预计算表）
const algoLine = ref('')
const detailReq = useLatestRequest()
const algoReq = useLatestRequest()

async function loadAlgo() {
  const { isLatest } = algoReq.next()
  const parts = []
  try {
    const r = unwrapList(await getAlgoSymbolSentiment({ symbol: symbol.value, market: researchMarket.value }))[0]
    if (!isLatest()) return
    if (r && Number(r.newsCount) > 0) parts.push(`舆情 ${r.score > 0 ? '+' : ''}${Math.round(r.score)} · ${r.newsCount}条/72h`)
  } catch { /* ignore */ }
  try {
    const c = unwrapList(await getAlgoRatingChanges({ symbol: symbol.value }))[0]
    if (!isLatest()) return
    if (c) parts.push(`${(c.changeTime || '').slice(5, 10)} ${c.oldRating}→${c.newRating}`)
  } catch { /* ignore */ }
  if (isLatest()) algoLine.value = parts.join(' · ')
}

async function load() {
  if (!symbol.value) return
  const { isLatest } = detailReq.next()
  loadAlgo()
  loading.value = true
  error.value = false
  try {
    const fallbackIndexCode = ({ HK: 'HK_CORE', CN: 'CN_CORE', US: 'SP500' })[String(route.query.market || '').toUpperCase()]
    const q = { ...(route.query.batchId ? { batchId: route.query.batchId } : {}), indexCode: route.query.indexCode || fallbackIndexCode }
    const res = await getResearchDetail(symbol.value, q)
    if (!isLatest()) return
    data.value = res.data
    window.scrollTo(0, 0)
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    error.value = true
  } finally {
    if (isLatest()) loading.value = false
  }
}

onBeforeUnmount(() => {
  detailReq.cancel()
  algoReq.cancel()
})

function back() {
  if (window.history.length > 1) router.back()
  else router.replace('/app/research')
}
function goSymbol() {
  router.push({ path: '/app/symbol/' + encodeURIComponent(symbol.value), query: { market: researchMarket.value } })
}

watch(() => [route.params.symbol, route.query.batchId, route.query.indexCode, route.query.market], () => {
  if (route.name === 'AppResearchReport') load()
}, { immediate: true })
</script>

<style scoped lang="scss">
.rr { min-height: 100dvh; background: #f4f5f7; padding-bottom: calc(76px + env(safe-area-inset-bottom)); }
.rr__bar {
  position: sticky; top: var(--sat); z-index: 10;
  display: flex; align-items: center; gap: 8px;
  height: 48px; padding: 0 12px 0 4px;
  background: rgba(255,255,255,.96); backdrop-filter: blur(8px);
  border-bottom: 1px solid #ececef;
}
.rr__back { width: 40px; height: 40px; border: 0; background: none; font-size: 28px; line-height: 1; color: #111827; }
.rr__title { flex: 1; min-width: 0; display: flex; align-items: baseline; gap: 6px; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.rr__title b { font-size: 16px; }
.rr__title span { color: #6b7280; font-size: 13px; overflow: hidden; text-overflow: ellipsis; }
.rr__state { display: block; width: 100%; padding: 48px 0; text-align: center; color: #8b8d98; font-size: 14px; border: 0; background: none; }
.rr__retry { color: #2563eb; }
.rr__main { padding: 10px 12px; }
.rr__card { background: #fff; border-radius: 14px; padding: 14px; margin-bottom: 10px; }
.rr__score { display: flex; align-items: baseline; justify-content: space-between; }
.rr__score b { font-size: 30px; font-weight: 800; }
.rr__score small { color: #8b8d98; margin-left: 2px; }
.rr__sub { color: #6b7280; font-size: 13px; margin-top: 4px; }
.rr__dims { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 10px; }
.rr__dims span { font-size: 12px; color: #6b7280; background: #f3f4f6; border-radius: 8px; padding: 4px 8px; }
.rr__dims b { color: #111827; }
.rr__meta { margin-top: 10px; font-size: 12px; }
.muted { color: #8b8d98; font-size: 12px; }
.rr__grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 12px 8px; }
.rr__grid div { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.rr__grid .k { color: #8b8d98; font-size: 11px; }
.rr__grid .v { font-size: 14px; font-weight: 600; overflow-wrap: anywhere; }
.up { color: #e5484d; }
.down { color: #16a34a; }
.rr__p { margin: 0 0 10px; font-size: 15px; line-height: 1.7; }
.rr__p:last-child { margin-bottom: 0; }
.rr__p b { display: block; font-size: 13px; color: #6b7280; margin-bottom: 2px; }
.rr__financial { display: flex; flex-wrap: wrap; gap: 7px 10px; padding: 9px 0; border-top: 1px solid #f3f4f6; font-size: 12px; }
.rr__financial b { width: 100%; font-size: 13px; }
.rr__financial small { color: #8b8d98; }
.rr__debate-head, .rr__badges { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 6px; }
.rr__badges { justify-content: flex-start; margin: 8px 0; }
.rr__debate { margin: 8px 0; font-size: 13px; line-height: 1.55; }
.rr__debate b { display: block; color: #6b7280; }
.rr__cite { display: block; margin-top: 4px; color: #6b7280; font-size: 11px; overflow-wrap: anywhere; }
.rr__warning { margin: 6px 0; color: #b45309; font-size: 12px; }
.rr__h { font-weight: 700; margin-bottom: 8px; }
.rr__hist { display: flex; justify-content: space-between; align-items: center; padding: 6px 0; font-size: 13px; border-top: 1px solid #f3f4f6; }
.tag { flex: none; display: inline-block; padding: 2px 8px; border-radius: 999px; font-size: 12px; font-weight: 700; background: #f3f4f6; color: #374151; }
.tag.is-buy { background: #fee2e2; color: #e5484d; }
.tag.is-watch { background: #dbeafe; color: #2563eb; }
.tag.is-hold { background: #ffedd5; color: #d97706; }
.tag.is-avoid { background: #dcfce7; color: #15803d; }
.rr__md { font-size: 15px; line-height: 1.7; overflow-wrap: anywhere; }
.rr__md :deep(h1) { font-size: 19px; line-height: 1.4; margin: 4px 0 10px; }
.rr__md :deep(h2) { font-size: 17px; margin: 18px 0 8px; }
.rr__md :deep(h3) { font-size: 16px; margin: 14px 0 6px; }
.rr__md :deep(p), .rr__md :deep(li) { font-size: 15px; line-height: 1.7; }
.rr__md :deep(table) { display: block; max-width: 100%; overflow-x: auto; -webkit-overflow-scrolling: touch; border-collapse: collapse; font-size: 13px; white-space: nowrap; }
.rr__md :deep(th), .rr__md :deep(td) { border: 1px solid #ececef; padding: 6px 8px; }
.rr__md :deep(pre) { overflow-x: auto; }
.rr__foot {
  position: fixed; left: 0; right: 0; bottom: 0; z-index: 10;
  padding: 10px 16px calc(10px + env(safe-area-inset-bottom));
  background: rgba(255,255,255,.96); border-top: 1px solid #ececef;
}
.rr__foot button { width: 100%; height: 46px; border: 0; border-radius: 12px; background: #111827; color: #fff; font-size: 16px; font-weight: 700; }
</style>
