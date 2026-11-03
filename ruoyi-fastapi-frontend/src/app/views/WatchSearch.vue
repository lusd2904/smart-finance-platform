<template>
  <div class="ws">
    <PageBar fallback="/app/heat">
      <input ref="inputEl" v-model="keyword" class="ws__inp" type="search" enterkeyhint="search" placeholder="代码 / 名称" />
    </PageBar>
    <div v-if="error && !rows.length" class="ws__state"><button type="button" @click="searchNow">搜索失败 · 重试</button></div>
    <div v-else-if="keyword.trim() && !loading && !rows.length" class="ws__state">无匹配</div>
    <div v-for="row in rows" :key="row.symbol + row.market" class="ws__row">
      <button type="button" class="ws__main" @click="openSymbol(row)">
        <b>{{ row.name || row.symbol }}</b>
        <span>{{ row.symbol }} · {{ marketLabel(row.market) }}</span>
      </button>
      <button type="button" class="ws__add" :disabled="already(row)" @click="add(row)">{{ already(row) ? '已加' : '+' }}</button>
    </div>
    <div v-if="loading && !rows.length" class="ws__state">搜索中…</div>
  </div>
</template>
<script setup name="AppWatchSearch">
import PageBar from '../components/PageBar.vue'
import { listInstrumentUniverse, listMarketWatchlist } from '@/api/market'
import { unwrapRows, str } from '@/mobile/utils/payload'
import { marketLabel } from '@/mobile/utils/format'
import { inferMarket } from '@/mobile/utils/ticketQty'
import { isWatchlisted } from '@/mobile/utils/watchlist'
const router = useRouter()
const route = useRoute()
const keyword = ref(String(route.query.q || ''))
const rows = ref([])
const loading = ref(false)
const error = ref('')
const watchItems = ref([])
const inputEl = ref(null)
let timer = 0
let seq = 0
function already(row) { return isWatchlisted(watchItems.value, row.symbol, row.market) }
async function loadWatch() {
  try { watchItems.value = unwrapRows(await listMarketWatchlist({ pageNum: 1, pageSize: 500, enabled: '1' })) } catch { /* ignore */ }
}
async function searchNow() {
  const kw = keyword.value.trim()
  router.replace({ query: kw ? { q: kw } : {} })
  if (!kw) { rows.value = []; error.value = ''; return }
  const ticket = ++seq
  loading.value = true
  error.value = ''
  try {
    const res = await listInstrumentUniverse({ keyword: kw, pageNum: 1, pageSize: 50 })
    if (ticket !== seq) return
    rows.value = unwrapRows(res).map((r) => ({ ...r, symbol: str(r.symbol), name: str(r.name || r.symbolName || r.symbol), market: str(r.market) || inferMarket(r.symbol, 'US') }))
  } catch (e) {
    if (ticket !== seq) return
    error.value = (e && e.message) || '搜索失败'
    rows.value = []
  } finally {
    if (ticket === seq) loading.value = false
  }
}
function openSymbol(row) { router.push({ path: `/app/symbol/${encodeURIComponent(row.symbol)}`, query: { market: row.market } }) }
function add(row) { router.push({ path: '/app/watch/add', query: { symbol: row.symbol, market: row.market, name: row.name } }) }
watch(keyword, () => { clearTimeout(timer); timer = setTimeout(searchNow, 300) })
loadWatch()
if (keyword.value) searchNow()
onMounted(() => { if (!keyword.value) inputEl.value && inputEl.value.focus() })
</script>
<style scoped>
.ws { min-height: 100dvh; background: #fff; }
.ws__inp { width: 100%; box-sizing: border-box; height: 36px; border: 0; background: #f3f4f6; border-radius: 10px; padding: 0 12px; font-size: 16px; font-weight: 400; }
.ws__row { display: flex; align-items: center; border-bottom: 1px solid #f3f4f6; padding: 0 12px; }
.ws__main { flex: 1; min-width: 0; display: flex; flex-direction: column; align-items: flex-start; gap: 2px; padding: 12px 0; border: 0; background: none; text-align: left; }
.ws__main b { font-size: 15px; }
.ws__main span { font-size: 12px; color: #8b8d98; }
.ws__add { width: 44px; height: 32px; border-radius: 8px; border: 1px solid #2563eb; color: #2563eb; background: #fff; font-size: 16px; }
.ws__add:disabled { border-color: #e5e7eb; color: #9ca3af; font-size: 12px; }
.ws__state { text-align: center; color: #8b8d98; padding: 40px 0; font-size: 14px; }
.ws__state button { border: 0; background: none; color: #2563eb; font-size: 14px; }
</style>
