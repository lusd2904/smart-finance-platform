<template>
  <div class="m-page">
    <header class="a-top">
        <div class="m-chip-row">
          <button v-for="m in markets" :key="m.key" type="button" class="m-chip" :class="{ 'is-on': market === m.key }" @click="switchMarket(m.key)">{{ m.label }}</button>
        </div>
    </header>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <div v-if="tradeDate || btLine" class="m-date">
        <span>{{ tradeDate }}</span>
        <router-link v-if="btLine" class="bt" to="/app/signals">{{ btLine }} ›</router-link>
      </div>
      <EmptyState v-if="error && !items.length" :message="error || '加载失败'" retry @retry="load" />
      <EmptyState v-else-if="!loading && !items.length" :message="emptyMsg || '暂无选股单'" retry @retry="load" />
      <QuoteRow
        v-for="row in items"
        :key="row.symbol + (row.market || '')"
        :symbol="row.symbol"
        :name="row.name"
        :market="row.market"
        :last="row.last"
        :change-pct="row.changePct"
        :tag="row.recommendation"
        :tag-tone="recTone(row.recommendation)"
        :subtitle="expanded === row.symbol ? row.fullSubtitle : row.subtitle"
        expandable
        :expanded="expanded === row.symbol"
        @click="openSymbol(row)"
        @expand="expanded = expanded === row.symbol ? '' : row.symbol"
      />
      <Skeleton v-if="loading && !items.length" :rows="8" />
    </PullRefresh>
  </div>
</template>

<script setup name="AppPicks">
import { getStockPickLatest, getAlgoBacktest } from '@/api/market'
import PullRefresh from '@/app/components/PullRefresh.vue'
import QuoteRow from '@/app/components/QuoteRow.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { unwrapData, unwrapList, num, str } from '@/app/utils/payload'
import { inferMarket } from '@/app/utils/ticketQty'
import { sentimentDirection } from '@/app/utils/riskEvents'

const markets = [
  { key: '', label: '全部' },
  { key: 'US', label: '美' },
  { key: 'HK', label: '港' },
  { key: 'CN', label: 'A' }
]

const router = useRouter()
const route = useRoute()
const market = ref('')
const items = ref([])
const tradeDate = ref('')
const emptyMsg = ref('暂无选股单')
const error = ref('')
const loading = ref(false)
const refreshing = ref(false)
const expanded = ref('')

const backtest = ref([])
// 选股回测：优先匹配最新新版(v2-m* / v2)次日命中率，按当前市场；样本不足 5 只不展示
function versionPriority(ver) {
  const s = String(ver || '')
  const m = /^v2-m(\d+)$/.exec(s)
  if (m) return [2, Number(m[1])]
  if (s === 'v2') return [1, 0]
  if (s === 'v1') return [0, 0]
  return [-1, 0]
}
const btLine = computed(() => {
  const m = market.value || '全部'
  const cands = backtest.value
    .filter((r) => r.market === m && r.recommendation === '全部' && Number(r.horizon) === 1 && Number(r.n) >= 5)
    .sort((a, b) => {
      const [pa0, pa1] = versionPriority(a.version)
      const [pb0, pb1] = versionPriority(b.version)
      return pb0 - pa0 || pb1 - pa1
    })
  const r = cands[0]
  if (!r) return ''
  const ratio = r.profitLossRatio != null ? ` · 盈亏比 ${Number(r.profitLossRatio).toFixed(2)}` : ''
  return `次日命中 ${Math.round(Number(r.hitRate))}%${ratio}`
})
async function loadBacktest() {
  try { backtest.value = unwrapList(await getAlgoBacktest()) } catch { /* ignore */ }
}

function recTone(rec) {
  return sentimentDirection(rec)
}

function switchMarket(next) {
  if (next === market.value) return
  market.value = next
  load()
}

function openSymbol(row) {
  const code = str(row.symbol)
  if (!code) return
  router.push({ path: `/app/symbol/${encodeURIComponent(code)}`, query: { market: row.market || 'US' } })
}

function formatScore(v) {
  const n = num(v)
  if (n == null) return ''
  return n <= 1 ? String(Math.round(n * 100)) : n.toFixed(0)
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const res = await getStockPickLatest({ market: market.value || undefined })
    const data = unwrapData(res)
    tradeDate.value = str(data.tradeDate)
    const list = Array.isArray(data.items) ? data.items : []
    items.value = list.map((row) => {
      const parts = []
      const score = formatScore(row.pickScore)
      if (score) parts.push(score)
      if (row.stance) parts.push(row.stance)
      const summary = str(row.summary)
      const shortSum = summary.length > 18 ? summary.slice(0, 18) + '…' : summary
      if (shortSum) parts.push(shortSum)
      const full = []
      if (score) full.push(score)
      if (row.stance) full.push(row.stance)
      if (summary) full.push(summary)
      return {
        ...row,
        market: row.market || inferMarket(row.symbol, 'US'),
        last: num(row.last ?? row.price),
        changePct: num(row.changePct),
        subtitle: parts.join(' · '),
        fullSubtitle: full.join(' · ')
      }
    })
    if (data.empty === true || !items.value.length) {
      emptyMsg.value = str(data.message) || '暂无选股单'
    }
  } catch (e) {
    error.value = (e && e.message) || '加载失败，请重试'
  } finally {
    loading.value = false
    refreshing.value = false
  }
}

async function refresh() {
  refreshing.value = true
  await load()
}

onMounted(() => { load(); loadBacktest() })
watch(() => route.meta?.tab, (tab) => {
  if (tab === 'picks' && !items.value.length) load()
})
</script>

<style scoped>
.m-date {
  display: flex;
  justify-content: space-between;
  padding: 4px 16px 0;
  color: #8b8d98;
  font-size: 12px;
}
.m-date .bt {
  color: var(--m-brand);
  text-decoration: none;
}
</style>
