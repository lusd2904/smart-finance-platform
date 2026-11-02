<template>
  <div class="ana">
    <div class="toolbar">
      <select v-model="status" class="sel" @change="search">
        <option value="">全部状态</option>
        <option value="0">成功</option>
        <option value="1">失败</option>
      </select>
      <button type="button" class="tb-btn primary" :disabled="analyzeLoading" @click="doAnalyze">
        {{ analyzeLoading ? '分析中…' : '手动分析' }}
      </button>
    </div>
    <p v-if="actionMsg" class="tip">{{ actionMsg }}</p>

    <PullRefresh :refreshing="refreshing" @refresh="onPull">
      <Skeleton v-if="loading && !list.length" :rows="6" />
      <EmptyState
        v-else-if="error && !list.length"
        :message="error"
        retry
        @retry="load(true)"
      />
      <EmptyState v-else-if="!loading && !list.length" message="暂无分析记录" />
      <template v-else>
        <article
          v-for="row in list"
          :key="row.analysisId"
          class="card"
          @click="open(row)"
        >
          <div class="head">
            <span class="time">{{ fmtTime(row.createTime) }}</span>
            <span class="st" :class="String(row.status) === '0' ? 'ok' : 'fail'">
              {{ String(row.status) === '0' ? '成功' : '失败' }}
            </span>
          </div>
          <div class="scores">
            <div
              v-for="mk in rowMarkets(row)"
              :key="mk.name"
              class="score"
              :class="'tone-' + (mk.tone || 'flat')"
            >
              <span class="n">{{ mk.name }}</span>
              <span class="v">{{ mk.direction ? (mk.score ?? '--') : '--' }}</span>
              <span class="d">{{ mk.direction ? mk.dirLabel : '暂无' }}</span>
            </div>
          </div>
          <p v-if="row.summary" class="sum">{{ row.summary }}</p>
          <div class="foot">
            <span>{{ row.newsCount ?? '--' }} 条资讯</span>
            <span class="model">{{ row.modelName || '--' }}</span>
          </div>
        </article>
        <div class="pager" v-if="total > list.length || pageNum > 1">
          <button type="button" class="tb-btn" :disabled="pageNum <= 1 || loading" @click="prev">上一页</button>
          <span class="page-info">{{ pageNum }} / {{ totalPages }}</span>
          <button type="button" class="tb-btn" :disabled="pageNum >= totalPages || loading" @click="next">下一页</button>
        </div>
      </template>
    </PullRefresh>

  </div>
</template>

<script setup>
import { putDetail } from '../../utils/detailCache'
import { listAnalysis, runAnalysis } from '@/api/sentiment'
import { formatBeijingTime } from '@/utils/beijingTime'
import PullRefresh from '@/mobile/components/PullRefresh.vue'
import EmptyState from '@/mobile/components/EmptyState.vue'
import Skeleton from '@/mobile/components/Skeleton.vue'
import { unwrapRows } from '@/mobile/utils/payload'
import { directionLabel, directionTone } from './direction'

const loading = ref(false)
const refreshing = ref(false)
const error = ref('')
const list = ref([])
const total = ref(0)
const pageNum = ref(1)
const pageSize = 15
const status = ref('')
const analyzeLoading = ref(false)
const actionMsg = ref('')

const totalPages = computed(() => Math.max(1, Math.ceil((total.value || 0) / pageSize)))

function rowMarkets(row) {
  return [
    { name: '美股', direction: row.usDirection, score: row.usScore },
    { name: '港股', direction: row.hkDirection, score: row.hkScore },
    { name: 'A股', direction: row.aDirection, score: row.aScore }
  ].map((m) => ({
    ...m,
    tone: directionTone(m.direction) || 'flat',
    dirLabel: directionLabel(m.direction)
  }))
}

function fmtTime(v) {
  return formatBeijingTime(v)
}

async function load(resetPage = false) {
  if (resetPage) pageNum.value = 1
  loading.value = true
  error.value = ''
  try {
    const res = await listAnalysis({
      pageNum: pageNum.value,
      pageSize,
      status: status.value || undefined
    })
    list.value = unwrapRows(res)
    total.value = Number(res?.total ?? res?.data?.total ?? 0) || 0
  } catch (e) {
    error.value = (e && e.message) || '加载失败'
    list.value = []
  } finally {
    loading.value = false
    refreshing.value = false
  }
}

function search() {
  load(true)
}

async function onPull() {
  refreshing.value = true
  await load(true)
}

function prev() {
  if (pageNum.value <= 1) return
  pageNum.value -= 1
  load()
}

function next() {
  if (pageNum.value >= totalPages.value) return
  pageNum.value += 1
  load()
}

const router = useRouter()
function open(row) {
  const id = row && row.analysisId
  if (id == null) return
  putDetail('analysis', id, row)
  router.push({ path: '/app/sentiment/analysis/' + encodeURIComponent(id) })
}

async function doAnalyze() {
  analyzeLoading.value = true
  actionMsg.value = ''
  try {
    const res = await runAnalysis()
    const data = res.data || {}
    actionMsg.value = res.msg || data.message || (data.accepted ? '已加入后台队列' : 'AI分析任务已触发')
    if (!data.accepted) await load(true)
  } catch (e) {
    actionMsg.value = (e && e.message) || '分析失败'
  } finally {
    analyzeLoading.value = false
  }
}

onMounted(() => load(true))
defineExpose({ reload: () => load(true) })
</script>

<style scoped lang="scss">
.ana { min-height: 100%; padding-bottom: 12px; }
.toolbar {
  display: flex;
  gap: 8px;
  padding: 10px 16px 0;
}
.sel {
  flex: 1;
  min-height: 40px;
  border: 1px solid #e5e7eb;
  border-radius: 10px;
  padding: 0 10px;
  font-size: 14px;
  background: #fff;
}
.tb-btn {
  min-height: 40px;
  padding: 0 12px;
  border-radius: 10px;
  border: 1px solid #d1d5db;
  background: #fff;
  font-size: 13px;
  font-weight: 600;
  &.primary { background: #409eff; border-color: #409eff; color: #fff; }
  &:disabled { opacity: 0.55; }
}
.tip { margin: 6px 16px 0; font-size: 12px; color: #6b7280; }
.card {
  margin: 8px 16px 0;
  padding: 12px;
  background: #fff;
  border: 1px solid #ececef;
  border-radius: 12px;
}
.head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 12px;
}
.time { color: #6b7280; }
.st.ok, .ok { color: #30a46c; }
.st.fail, .fail { color: #e5484d; }
.scores {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 6px;
  margin-top: 10px;
}
.score {
  text-align: center;
  background: #f8f9fb;
  border-radius: 8px;
  padding: 8px 4px;
  .n { display: block; font-size: 11px; color: #8b8d98; }
  .v { display: block; font-size: 16px; font-weight: 800; margin: 2px 0; }
  .d { display: block; font-size: 11px; font-weight: 700; }
  &.tone-up .v, &.tone-up .d { color: #e5484d; }
  &.tone-down .v, &.tone-down .d { color: #30a46c; }
  &.tone-flat .v, &.tone-flat .d { color: #8b8d98; }
}
.sum {
  margin: 8px 0 0;
  font-size: 13px;
  color: #4b5563;
  line-height: 1.45;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.foot {
  display: flex;
  justify-content: space-between;
  margin-top: 8px;
  font-size: 11px;
  color: #8b8d98;
  .model { max-width: 55%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
}
.pager {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 12px;
  padding: 14px 16px;
}
.page-info { font-size: 12px; color: #6b7280; }
.kv {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
  font-size: 13px;
  span { display: block; color: #8b8d98; font-size: 11px; }
  b { font-weight: 700; color: #111827; }
}
.sec {
  margin-top: 14px;
  &__h { font-size: 13px; font-weight: 700; margin-bottom: 6px; }
  p, li { font-size: 13px; line-height: 1.55; color: #374151; }
  ul { margin: 0; padding-left: 18px; }
}
.mkt {
  padding: 8px 0;
  border-bottom: 1px solid #f0f1f3;
  &:last-child { border-bottom: 0; }
  &__line {
    display: flex;
    justify-content: space-between;
    gap: 8px;
    font-size: 13px;
  }
  &__reason { margin: 4px 0 0; font-size: 12px; color: #6b7280; }
  &.tone-up strong { color: #e5484d; }
  &.tone-down strong { color: #30a46c; }
  &.tone-flat strong { color: #8b8d98; }
}
.err { color: #e5484d; }
</style>
