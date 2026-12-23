<template>
  <div class="m-page sg">
    <PageBar fallback="/app/picks">信号</PageBar>
    <section v-if="highImpactMacro.length || macroDefenseActive || triggeredFalsifications.length || smartMoney || microstructure" class="sg-phase5">
      <div v-if="highImpactMacro.length || macroDefenseActive" class="sg-phase5__macro"><b>宏观防御{{ macroDefenseActive ? '已启用' : '' }}</b> · {{ highImpactMacro[0]?.title || highImpactMacro[0]?.name || highImpactMacro[0]?.event || '高影响事件' }} {{ highImpactMacro[0]?.eventDate || highImpactMacro[0]?.event_date || highImpactMacro[0]?.eventTime || highImpactMacro[0]?.date || '' }} · {{ highImpactMacro[0]?.impactLevel || highImpactMacro[0]?.impact_level || '--' }}</div>
      <div v-if="smartMoney || microstructure" class="sg-phase5__scores">
        <button v-if="smartMoney" type="button" class="sg-score-btn" @click="open(smartMoney)">
          <b>[{{ smartMoney.symbol || '--' }}]</b> 聪明钱 {{ smartMoney.smartMoneyScore ?? smartMoney.smart_money_score ?? smartMoney.score ?? '--' }} · LHB {{ smartMoney.lhbInstNetBuy ?? smartMoney.lhb_inst_net_buy ?? '--' }} · 南向5日 {{ smartMoney.southboundChg5d ?? smartMoney.southbound_chg5d ?? smartMoney.southbound_chg_5d ?? '--' }}
        </button>
        <button v-if="microstructure" type="button" class="sg-score-btn" @click="open(microstructure)">
          <b>[{{ microstructure.symbol || '--' }}]</b> 微观 {{ microstructure.microScore ?? microstructure.micro_score ?? '--' }} · 开收盘背离 {{ microstructure.openCloseDiv ?? microstructure.open_close_div ?? '--' }} · VWAP偏离 {{ microstructure.vwapDevPct ?? microstructure.vwap_dev_pct ?? '--' }}
        </button>
      </div>
      <div v-for="item in triggeredFalsifications.slice(0, 2)" :key="item.id || item.symbol + item.rule" class="sg-phase5__alert">逻辑证伪 · <b>{{ item.symbol || item.name || '' }}</b> {{ item.message || item.reason || item.rule || '触发预警' }}</div>
    </section>
    <div class="m-underline-tabs">
      <button v-for="t in tabs" :key="t.key" type="button" :class="{ 'is-on': tab === t.key }" @click="switchTab(t.key)">{{ t.label }}</button>
    </div>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <EmptyState v-if="tabError[tab] && !currentCount" :message="tabError[tab]" retry @retry="loadTab(tab, true)" />
      <template v-else-if="tab === 'bt'">
        <div class="m-chip-row">
          <button v-for="h in [1, 5, 20]" :key="h" type="button" class="m-chip" :class="{ 'is-on': horizon === h }" @click="horizon = h">{{ h }}日</button>
        </div>
        <div v-if="mlEval.length" class="sg-status">ML 门控 · {{ mlStatus }}</div>
        <section v-if="highRiskEvents.length" class="sg-risk">
          <b>ABSA 高危事件</b>
          <button v-for="event in highRiskEvents.slice(0, 5)" :key="event.clusterId || event.id" type="button" @click="open(event)">
            <b v-if="eventSymbolOf(event)">[{{ eventSymbolOf(event) }}] </b>
            {{ event.repTitle || event.summary || event.eventType }} · {{ event.market || event.entityImpacts?.[0]?.market || '多市场' }}
          </button>
        </section>
        <div v-for="g in btGroups" :key="g.ver" class="sg__grp">
          <div class="sg__h">{{ g.ver.startsWith('v2-') ? `新版 (${g.ver})` : (g.ver === 'v2' ? '新版 10-28 起' : `旧版 (${g.ver})`) }}</div>
          <div v-for="r in g.rows" :key="r.market + r.recommendation" class="sg__row">
            <span class="l">{{ mk(r.market) }} {{ r.recommendation }}</span>
            <span class="m-num">{{ r.n }}只</span>
            <span class="m-num">命中 {{ pct0(r.hitRate) }}</span>
            <span v-if="r.profitLossRatio != null" class="m-num sub1">比 {{ fx(r.profitLossRatio, 1) }}</span>
            <span class="m-num" :class="tone(r.avgExcess ?? r.avgRet)">{{ sp(r.avgExcess ?? r.avgRet) }}</span>
          </div>
        </div>
      </template>
      <template v-else-if="tab === 'ev'">
        <div v-for="r in events" :key="r.symbol + r.day" class="sg__row sg__row--2" @click="open(r)">
          <div class="top">
            <span class="l"><b class="sg__sym m-num">{{ r.symbol }}</b> {{ r.name || '' }}</span>
            <span class="m-num">{{ r.newsCount }}条 · {{ r.ratio }}×</span>
          </div>
          <div class="sub">{{ (r.day || '').slice(5) }} · {{ r.sampleTitle }}</div>
        </div>
      </template>
      <template v-else-if="tab === 'an'">
        <div v-for="r in anomalies" :key="r.market + r.symbol" class="sg__row" @click="open(r)">
          <span class="l"><b class="sg__sym m-num">{{ r.symbol }}</b> {{ r.name || '' }}</span>
          <span class="m-num">量比 {{ fx(r.volumeRatio, 1) }}</span>
          <span class="m-num" :class="tone(r.changePct)">{{ sp(r.changePct) }}</span>
        </div>
      </template>
      <template v-else>
        <div v-for="r in ratings" :key="r.symbol + r.versionNo" class="sg__row" @click="openResearch(r)">
          <span class="l"><b class="sg__sym m-num">{{ r.symbol }}</b> {{ r.name || '' }}</span>
          <span class="sub1">{{ r.oldRating }} → {{ r.newRating }}</span>
          <span class="m-num" :class="r.direction === 'up' ? 'm-up' : 'm-down'">{{ r.direction === 'up' ? '↑' : '↓' }}</span>
          <span class="m-num tm">{{ (r.changeTime || '').slice(5, 10) }}</span>
        </div>
      </template>
      <EmptyState v-if="!tabLoading[tab] && !tabError[tab] && !currentCount" message="暂无数据" retry @retry="loadTab(tab, true)" />
      <Skeleton v-if="tabLoading[tab] && !currentCount" :rows="6" />
    </PullRefresh>
  </div>
</template>

<script setup name="AppSignals">
import PageBar from '../components/PageBar.vue'
import PullRefresh from '@/app/components/PullRefresh.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { getAlgoBacktest, getAlgoEvents, getAlgoHeatAnomaly, getAlgoRatingChanges } from '@/api/market'
import { getAlgoEventClusters, getAlgoMlEval } from '../utils/phase4Api'
import { getSmartMoneySignals, getMicrostructureSignals, getMacroCalendar, getPickFalsification } from '@/api/market/phase5Signals'
import { unwrapList } from '@/app/utils/payload'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const route = useRoute()
const router = useRouter()
const tabs = [
  { key: 'bt', label: '回测' },
  { key: 'ev', label: '事件' },
  { key: 'an', label: '异动' },
  { key: 'rt', label: '评级' }
]
const tab = ref(tabs.some((t) => t.key === route.query.tab) ? route.query.tab : 'bt')
const horizon = ref(1)
const backtest = ref([])
const events = ref([])
const anomalies = ref([])
const ratings = ref([])
const highRiskEvents = ref([])
const mlEval = ref([])
const highImpactMacro = ref([])
const macroDefenseActive = ref(false)
const triggeredFalsifications = ref([])
const smartMoney = ref(null)
const microstructure = ref(null)
const refreshing = ref(false)

const tabLoaded = reactive({ bt: false, ev: false, an: false, rt: false })
const tabLoading = reactive({ bt: false, ev: false, an: false, rt: false })
const tabError = reactive({ bt: '', ev: '', an: '', rt: '' })

const headerReq = useLatestRequest()
const tabReq = useLatestRequest()

const mk = (m) => ({ US: '美', HK: '港', CN: 'A', 全部: '全部' }[m] || m)
const fx = (v, d = 2) => (v == null || v === '' ? '--' : Number(v).toFixed(d))
const sp = (v) => (v == null || v === '' ? '--' : (Number(v) > 0 ? '+' : '') + Number(v).toFixed(2) + '%')
const pct0 = (v) => (v == null ? '--' : Math.round(Number(v)) + '%')
const tone = (v) => (v == null ? '' : Number(v) > 0 ? 'm-up' : Number(v) < 0 ? 'm-down' : '')

function eventSymbolOf(r) {
  return r?.symbol || r?.primarySymbol || r?.entityImpacts?.[0]?.symbol || ''
}

function btVersionOrder(ver) {
  const s = String(ver || 'v1')
  const m = /^v2-m(\d+)$/.exec(s)
  if (m) return [3, Number(m[1])]
  if (s === 'v2') return [2, 0]
  if (s === 'v1') return [0, 0]
  return [1, 0]
}

const btGroups = computed(() => {
  const rows = backtest.value.filter((r) => Number(r.horizon) === horizon.value && r.market !== '全部')
  const vers = [...new Set(rows.map((r) => String(r.version || 'v1')))].sort((a, b) => {
    const [pa0, pa1] = btVersionOrder(a)
    const [pb0, pb1] = btVersionOrder(b)
    return pb0 - pa0 || pb1 - pa1
  })
  return vers
    .map((ver) => ({ ver, rows: rows.filter((r) => String(r.version || 'v1') === ver) }))
    .filter((g) => g.rows.length)
})

const currentCount = computed(() => ({ bt: btGroups.value.length, ev: events.value.length, an: anomalies.value.length, rt: ratings.value.length }[tab.value]))

const mlStatus = computed(() => {
  const row = mlEval.value[0]
  if (!row) return '数据不可用，规则信号继续展示'
  if (row.gatePassed === false || row.conceptDrift === true) return '异常拦截：门控未通过或检测到概念漂移'
  if (row.enabled === false || row.degraded || row.gated) return '已门控或降级，使用规则信号'
  return row.status || '正常'
})

function open(r) {
  const symbol = eventSymbolOf(r)
  if (!symbol) return
  const market = r.market || r.entityImpacts?.[0]?.market || 'US'
  router.push({ path: `/app/symbol/${encodeURIComponent(symbol)}`, query: { market } })
}

function openResearch(r) {
  const market = r.market || 'US'
  const indexCode = ({ HK: 'HK_CORE', CN: 'CN_CORE', US: 'SP500' })[market] || 'SP500'
  router.push({ path: `/app/research/${encodeURIComponent(r.symbol)}`, query: { market, indexCode } })
}

function pickList(res) {
  return res.status === 'fulfilled' ? unwrapList(res.value) : []
}

async function loadHeaderSignals() {
  const { signal, isLatest } = headerReq.next()
  const opts = { signal, silent: true }
  const [macroRes, falsRes] = await Promise.allSettled([
    getMacroCalendar({ highImpactOnly: 1, limit: 10 }, opts),
    getPickFalsification({ days: 5, limit: 20, onlyTriggered: 1 }, opts)
  ])
  if (!isLatest()) return
  const macroData = macroRes.status === 'fulfilled' ? (macroRes.value?.data ?? macroRes.value) : {}
  const defenseActive = macroData.defenseActive ?? macroData.defense_active
  macroDefenseActive.value = defenseActive === true || defenseActive === 1 || defenseActive === '1'
  highImpactMacro.value = (macroData.items || pickList(macroRes)).filter(
    (item) => item.highImpact !== false && (item.highImpact || ['high', 'critical'].includes(String(item.impact || item.impactLevel || '').toLowerCase()) || Number(item.impactLevel) >= 3)
  )
  triggeredFalsifications.value = pickList(falsRes).filter((item) => item.triggered === true || item.triggered === 1 || item.triggered === '1')
}

async function loadTab(targetTab, force = false) {
  if (!force && tabLoaded[targetTab]) return
  const { signal, isLatest } = tabReq.next()
  const opts = { signal, silent: true }
  tabLoading[targetTab] = true
  tabError[targetTab] = ''
  try {
    if (targetTab === 'bt') {
      const [btRes, riskRes, mlRes] = await Promise.allSettled([
        getAlgoBacktest(),
        getAlgoEventClusters({ hours: 48, highRiskOnly: true, limit: 30 }, opts),
        getAlgoMlEval(undefined, opts)
      ])
      if (!isLatest()) return
      if (btRes.status === 'rejected' && riskRes.status === 'rejected' && mlRes.status === 'rejected') {
        if (!isCanceledError(btRes.reason)) tabError.bt = btRes.reason?.message || '回测信号加载失败'
        return
      }
      backtest.value = pickList(btRes)
      highRiskEvents.value = pickList(riskRes)
      mlEval.value = pickList(mlRes)
      if (!mlEval.value.length && mlRes.status === 'fulfilled') {
        const evalRow = mlRes.value?.data ?? mlRes.value
        if (evalRow && typeof evalRow === 'object' && ('gatePassed' in evalRow || 'conceptDrift' in evalRow)) mlEval.value = [evalRow]
      }
      tabLoaded.bt = true
    } else if (targetTab === 'ev') {
      const res = await getAlgoEvents()
      if (!isLatest()) return
      events.value = unwrapList(res)
      tabLoaded.ev = true
    } else if (targetTab === 'an') {
      const [anRes, smRes, miRes] = await Promise.allSettled([
        getAlgoHeatAnomaly(),
        getSmartMoneySignals({ limit: 20 }, opts),
        getMicrostructureSignals({ limit: 20 }, opts)
      ])
      if (!isLatest()) return
      if (anRes.status === 'rejected' && !isCanceledError(anRes.reason)) {
        tabError.an = anRes.reason?.message || '异动信号加载失败'
        return
      }
      anomalies.value = pickList(anRes)
      smartMoney.value = pickList(smRes)[0] || null
      microstructure.value = pickList(miRes)[0] || null
      tabLoaded.an = true
    } else if (targetTab === 'rt') {
      const res = await getAlgoRatingChanges()
      if (!isLatest()) return
      ratings.value = unwrapList(res)
      tabLoaded.rt = true
    }
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    tabError[targetTab] = (e && e.message) || '加载失败，请重试'
  } finally {
    if (isLatest()) {
      tabLoading[targetTab] = false
      refreshing.value = false
    }
  }
}

function switchTab(next) {
  if (tab.value === next) return
  tab.value = next
  loadTab(next)
}

async function refresh() {
  refreshing.value = true
  await Promise.all([loadHeaderSignals(), loadTab(tab.value, true)])
  refreshing.value = false
}

onMounted(() => {
  loadHeaderSignals()
  loadTab(tab.value)
})
onBeforeUnmount(() => {
  headerReq.cancel()
  tabReq.cancel()
})
</script>

<style scoped>
.sg__grp { margin-bottom: 8px; }
.sg__h { padding: 10px 16px 4px; font-size: 12px; color: var(--m-muted); }
.sg__row { display: flex; align-items: center; gap: 10px; padding: 12px 16px; background: var(--m-card); border-bottom: 1px solid var(--m-line); font-size: 14px; }
.sg__row .l { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sg__sym { color: #111827; margin-right: 4px; }
.sg__row .sub1 { color: var(--m-muted); font-size: 13px; }
.sg__row .tm { color: var(--m-muted); font-size: 12px; }
.sg__row--2 { display: block; }
.sg__row--2 .top { display: flex; gap: 10px; }
.sg__row--2 .sub { margin-top: 4px; color: var(--m-muted); font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.m-chip-row { padding: 10px 16px 0; }
.sg-status { margin: 8px 16px; padding: 9px 11px; border-radius: 9px; background: #eff6ff; color: #1d4ed8; font-size: 12px; }
.sg-risk { margin: 10px 12px; padding: 10px; border-radius: 12px; background: #fff7ed; color: #9a3412; font-size: 12px; }
.sg-risk button { display: block; width: 100%; padding: 8px 0; border: 0; border-bottom: 1px solid #fed7aa; background: transparent; color: inherit; text-align: left; }
.sg-phase5 { display: grid; gap: 7px; margin: 8px 12px; padding: 10px; border-radius: 12px; background: var(--m-card); border: 1px solid var(--m-line); font-size: 12px; }
.sg-phase5__macro { padding: 8px; border-radius: 8px; background: #fff7e6; color: #8a5b14; }
.sg-phase5__scores { display: flex; flex-direction: column; gap: 4px; }
.sg-score-btn { border: 0; background: transparent; padding: 2px 0; text-align: left; color: var(--m-muted); font-size: 12px; }
.sg-score-btn b { color: #111827; }
.sg-phase5__alert { color: #b42318; }
</style>
