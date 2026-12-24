<template>
  <div class="a-page a-research">
    <header class="a-top">
        <div class="m-underline-tabs">
          <button type="button" :class="{ 'is-on': indexCode === 'SP500' }" @click="switchIndex('SP500')">标普500</button>
          <button type="button" :class="{ 'is-on': indexCode === 'NDX100_EX_SP' }" @click="switchIndex('NDX100_EX_SP')">纳指非标普</button>
          <button type="button" :class="{ 'is-on': indexCode === 'HK_CORE' }" @click="switchIndex('HK_CORE')">港股核心</button>
          <button type="button" :class="{ 'is-on': indexCode === 'CN_CORE' }" @click="switchIndex('CN_CORE')">A股核心</button>
        </div>
    </header>
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <div v-if="batch" class="a-research__meta">
        {{ batch.batchCode }} · {{ batch.asOfDate }} · {{ batch.companyCount || total }} 家
      </div>
      <div class="m-chip-row">
        <button
          v-for="r in ratingChips"
          :key="r.rating"
          type="button"
          class="m-chip"
          :class="{ 'is-on': query.rating === r.rating }"
          @click="toggleRating(r.rating)"
        >{{ r.rating }}<span class="m-chip__n">{{ r.cnt }}</span></button>
      </div>
      <div class="a-research__search">
        <input
          v-model.trim="query.keyword"
          type="search"
          placeholder="代码 / 公司"
          @keyup.enter="search"
        />
        <button type="button" @click="search">搜索</button>
      </div>

      <EmptyState v-if="error && !rows.length" :message="error" retry @retry="reloadAll" />
      <EmptyState v-else-if="!loading && !rows.length" message="暂无研究数据" retry @retry="reloadAll" />

      <article
        v-for="row in rows"
        :key="row.symbol + '-' + (row.batchId || '')"
        class="a-rcard"
        @click="openDetail(row)"
      >
        <div class="a-rcard__top">
          <div>
            <div class="a-rcard__sym">
              <span class="code">{{ row.symbol }}</span>
              <span v-if="row.hasFeatured" class="star" title="精选">★</span>
            </div>
            <div class="a-rcard__name">{{ row.nameCn || row.nameEn || '--' }}</div>
          </div>
          <div class="a-rcard__score">
            <div class="n m-num">{{ fmtNum(row.totalScore, 0) }}</div>
            <div class="l">分 / 30</div>
          </div>
        </div>
        <div class="a-rcard__mid">
          <span class="tag" :class="ratingClass(row.rating)">{{ row.rating || '--' }}</span>
          <span class="muted">#{{ row.rankNo || '--' }}</span>
          <span class="muted">{{ row.sector || '' }}</span>
        </div>
        <div class="a-rcard__metrics">
          <div>
            <div class="k">现价（{{ currencyLabel }}）</div>
            <div class="v m-num">{{ fmtNum(row.price) }}</div>
          </div>
          <div>
            <div class="k">营收增速</div>
            <div class="v m-num" :class="toneClass(row.revGrowth)">{{ fmtPctFrac(row.revGrowth) }}</div>
          </div>
          <div>
            <div class="k">1年涨跌</div>
            <div class="v m-num" :class="toneClass(row.chg1y)">{{ fmtPctFrac(row.chg1y) }}</div>
          </div>
          <div>
            <div class="k">目标空间</div>
            <div class="v m-num" :class="toneClass(row.targetUpside)">{{ fmtPctFrac(row.targetUpside) }}</div>
          </div>
        </div>
      </article>

      <Skeleton v-if="loading && !rows.length" :rows="6" />
      <button
        v-if="rows.length && rows.length < total"
        type="button"
        class="a-research__more"
        :disabled="loadingMore"
        @click="loadMore"
      >{{ loadingMore ? '加载中…' : '加载更多' }}</button>
    </PullRefresh>

  </div>
</template>

<script setup name="AppResearch">
import { listResearch, getResearchSectors } from '@/api/market/research'
import PullRefresh from '@/app/components/PullRefresh.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const RATING_ORDER = ['建议买入', '逢低关注', '持有观望', '不建议买入']

const router = useRouter()
const route = useRoute()
const INDEX_CODES = ['SP500', 'NDX100_EX_SP', 'HK_CORE', 'CN_CORE']
const initialIndexCode = String(route.query.indexCode || route.query.index || '').toUpperCase()
const indexCode = ref(INDEX_CODES.includes(initialIndexCode) ? initialIndexCode : 'SP500')
const batchId = ref(null)
const batch = ref(null)
const ratings = ref([])
const rows = ref([])
const total = ref(0)
const query = reactive({ keyword: '', rating: '', sortBy: 'rankNo', order: 'asc', pageNum: 1, pageSize: 20 })
const loading = ref(true)
const loadingMore = ref(false)
const refreshing = ref(false)
const error = ref('')
const currencyLabel = computed(() => indexCode.value === 'HK_CORE' ? 'HKD' : indexCode.value === 'CN_CORE' ? 'CNY' : 'USD')
const sectorsReq = useLatestRequest()
const listReq = useLatestRequest()


const ratingChips = computed(() => {
  const m = {}
  for (const r of ratings.value) m[r.rating] = r
  return RATING_ORDER.map((k) => m[k] || { rating: k, cnt: 0 })
})


function baseParams() {
  return batchId.value ? { batchId: batchId.value } : { indexCode: indexCode.value }
}

function fmtNum(v, d = 2) {
  if (v == null || v === '' || Number.isNaN(Number(v))) return '--'
  return Number(v).toFixed(d)
}

function fmtPctFrac(v) {
  if (v == null || Number.isNaN(Number(v))) return '--'
  return (Number(v) * 100).toFixed(1) + '%'
}

function toneClass(v) {
  if (v == null || Number.isNaN(Number(v)) || Number(v) === 0) return 'm-flat'
  return Number(v) > 0 ? 'm-up' : 'm-down'
}

function ratingClass(r) {
  return {
    建议买入: 'is-buy',
    逢低关注: 'is-watch',
    持有观望: 'is-hold',
    不建议买入: 'is-avoid'
  }[r] || ''
}

function toggleRating(r) {
  query.rating = query.rating === r ? '' : r
  search()
}

async function switchIndex(next) {
  if (indexCode.value === next) return
  indexCode.value = next
  router.replace({ path: '/app/research', query: { ...route.query, indexCode: next } })
  batchId.value = null
  batch.value = null
  ratings.value = []
  rows.value = []
  total.value = 0
  error.value = ''
  query.rating = ''
  query.keyword = ''
  await reloadAll()
}

function search() {
  query.pageNum = 1
  loadList()
}

async function loadSectors() {
  const { isLatest } = sectorsReq.next()
  try {
    const res = await getResearchSectors({ ...baseParams(), withOverview: 1 })
    if (!isLatest()) return
    const d = res.data || {}
    ratings.value = d.ratings || []
    batch.value = d.batch || null
    total.value = d.total || total.value
  } catch {
    /* keep last */
  }
}

async function loadList(append = false) {
  const { isLatest } = listReq.next()
  if (append) loadingMore.value = true
  else loading.value = true
  if (!append) error.value = ''
  try {
    const res = await listResearch({ ...baseParams(), ...query })
    if (!isLatest()) return
    const list = res.rows || []
    total.value = res.total || 0
    rows.value = append ? rows.value.concat(list) : list
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    if (!append) {
      error.value = (e && e.message) || '加载失败，请重试'
      rows.value = []
    }
  } finally {
    if (isLatest()) {
      loading.value = false
      loadingMore.value = false
      refreshing.value = false
    }
  }
}

async function loadMore() {
  if (loadingMore.value || rows.value.length >= total.value) return
  query.pageNum += 1
  await loadList(true)
}

async function reloadAll() {
  query.pageNum = 1
  loading.value = true
  await Promise.allSettled([loadSectors(), loadList(false)])
}

async function refresh() {
  refreshing.value = true
  await reloadAll()
}

let savedScroll = 0
function openDetail(row) {
  savedScroll = window.scrollY || document.documentElement.scrollTop || 0
  try { sessionStorage.setItem('app-research-scroll', String(savedScroll)) } catch { /* ignore */ }
  const market = indexCode.value === 'HK_CORE' ? 'HK' : indexCode.value === 'CN_CORE' ? 'CN' : 'US'
  const q = { market, indexCode: indexCode.value, ...(row.batchId ? { batchId: row.batchId } : {}) }
  router.push({ path: '/app/research/' + encodeURIComponent(row.symbol), query: q })
}

watch(() => route.path, async (p) => {
  if (p !== '/app/research') return
  const y = savedScroll || Number(sessionStorage.getItem('app-research-scroll') || 0)
  if (!y) return
  await nextTick()
  requestAnimationFrame(() => window.scrollTo(0, y))
  setTimeout(() => window.scrollTo(0, y), 60)
})

onMounted(async () => {
  await reloadAll()
})
onBeforeUnmount(() => {
  sectorsReq.cancel()
  listReq.cancel()
})
watch(() => route.query.indexCode || route.query.index, (value) => {
  const next = String(value || '').toUpperCase()
  if (INDEX_CODES.includes(next) && next !== indexCode.value) {
    indexCode.value = next
    batchId.value = null
    batch.value = null
    ratings.value = []
    rows.value = []
    total.value = 0
    reloadAll()
  }
})
watch(() => route.meta?.tab, (tab) => {
  if (tab === 'research' && !rows.value.length) reloadAll()
})
</script>

<style scoped lang="scss">
.a-research__meta {
  padding: 8px 16px 0;
  color: #8b8d98;
  font-size: 12px;
}
.a-research__search {
  display: flex;
  gap: 8px;
  padding: 8px 16px 4px;
}
.a-research__search input {
  flex: 1;
  height: 40px;
  border: 1px solid #ececef;
  border-radius: 10px;
  padding: 0 12px;
  font-size: 15px;
  background: #fff;
}
.a-research__search button {
  height: 40px;
  padding: 0 14px;
  border: 0;
  border-radius: 10px;
  background: #111827;
  color: #fff;
  font-weight: 700;
}
.a-rcard {
  margin: 10px 16px;
  padding: 14px;
  background: #fff;
  border: 1px solid #ececef;
  border-radius: 14px;
}
.a-rcard__top {
  display: flex;
  justify-content: space-between;
  gap: 12px;
}
.a-rcard__sym {
  display: flex;
  align-items: center;
  gap: 4px;
}
.a-rcard__sym .code {
  font-size: 16px;
  font-weight: 800;
}
.a-rcard__sym .star { color: #f59e0b; font-size: 12px; }
.a-rcard__name {
  margin-top: 2px;
  color: #6b7280;
  font-size: 13px;
}
.a-rcard__score { text-align: right; }
.a-rcard__score .n { font-size: 22px; font-weight: 800; }
.a-rcard__score .l { color: #8b8d98; font-size: 11px; }
.a-rcard__mid {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 10px;
}
.a-rcard__mid .muted,
.tag {
  display: inline-flex;
  align-items: center;
  height: 22px;
  padding: 0 8px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 700;
  background: #eceef2;
  color: #374151;
}
.tag.is-buy { background: #fee2e2; color: #e5484d; }
.tag.is-watch { background: #dbeafe; color: #2563eb; }
.tag.is-hold { background: #ffedd5; color: #d97706; }
.tag.is-avoid { background: #dcfce7; color: #15803d; }
.a-rcard__metrics {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 6px;
  margin-top: 12px;
}
.a-rcard__metrics .k {
  color: #8b8d98;
  font-size: 11px;
}
.a-rcard__metrics .v {
  margin-top: 2px;
  font-size: 13px;
  font-weight: 700;
}
.a-research__more {
  display: block;
  width: calc(100% - 32px);
  margin: 8px 16px 20px;
  height: 44px;
  border: 1px solid #ececef;
  border-radius: 10px;
  background: #fff;
  font-weight: 700;
}
.a-back {
  width: 40px;
  height: 40px;
  border: 0;
  background: transparent;
  font-size: 26px;
}
@media (max-width: 360px) {
  .a-rcard__metrics { grid-template-columns: repeat(2, 1fr); }
}
</style>
