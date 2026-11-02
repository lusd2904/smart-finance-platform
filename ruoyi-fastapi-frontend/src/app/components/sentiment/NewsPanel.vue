<template>
  <div class="news">
    <div class="toolbar">
      <input
        v-model="title"
        class="search"
        type="search"
        placeholder="搜索标题"
        enterkeyhint="search"
        @keyup.enter="search"
      />
      <button type="button" class="tb-btn" :class="{ on: showFilter }" @click="showFilter = !showFilter">筛选</button>
    </div>
    <div v-if="showFilter" class="filters">
      <select v-model="source" class="sel">
        <option value="">全部来源</option>
        <option v-for="(lab, key) in SOURCE_LABEL" :key="key" :value="key">{{ lab }}</option>
      </select>
      <select v-model="analyzed" class="sel">
        <option value="">分析状态</option>
        <option value="1">已分析</option>
        <option value="0">未分析</option>
      </select>
      <div class="filter-actions">
        <button type="button" class="tb-btn primary" @click="search">搜索</button>
        <button type="button" class="tb-btn" @click="reset">重置</button>
      </div>
    </div>

    <PullRefresh :refreshing="refreshing" @refresh="onPull">
      <Skeleton v-if="loading && !list.length" :rows="6" />
      <EmptyState
        v-else-if="error && !list.length"
        :message="error"
        retry
        @retry="load(true)"
      />
      <EmptyState v-else-if="!loading && !list.length" message="暂无资讯" />
      <template v-else>
        <article
          v-for="row in list"
          :key="row.newsId"
          class="card"
          @click="open(row)"
        >
          <h3 class="title">{{ row.title }}</h3>
          <p v-if="preview(row)" class="preview">{{ preview(row) }}</p>
          <div class="meta">
            <span>{{ sourceLabel(row.source) }}</span>
            <span>{{ fmtTime(row.pubTime || row.createTime) }}</span>
            <span class="ana" :class="String(row.analyzed) === '1' ? 'done' : 'todo'">
              {{ String(row.analyzed) === '1' ? '已分析' : '未分析' }}
            </span>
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
import { listNews } from '@/api/sentiment'
import { formatBeijingTime } from '@/utils/beijingTime'
import PullRefresh from '@/mobile/components/PullRefresh.vue'
import EmptyState from '@/mobile/components/EmptyState.vue'
import Skeleton from '@/mobile/components/Skeleton.vue'
import { unwrapRows } from '@/mobile/utils/payload'
import { SOURCE_LABEL, sourceLabel } from './direction'

const loading = ref(false)
const refreshing = ref(false)
const error = ref('')
const list = ref([])
const total = ref(0)
const pageNum = ref(1)
const pageSize = 20
const title = ref('')
const source = ref('')
const analyzed = ref('')
const showFilter = ref(false)

const totalPages = computed(() => Math.max(1, Math.ceil((total.value || 0) / pageSize)))


function fmtTime(v) {
  return formatBeijingTime(v)
}

function preview(row) {
  const s = (row.content || '').replace(/\s+/g, ' ').trim()
  if (!s || s === row.title) return ''
  return s.length > 80 ? s.slice(0, 80) + '…' : s
}

async function load(resetPage = false) {
  if (resetPage) pageNum.value = 1
  loading.value = true
  error.value = ''
  try {
    const params = {
      pageNum: pageNum.value,
      pageSize,
      title: title.value || undefined,
      source: source.value || undefined,
      analyzed: analyzed.value || undefined
    }
    const res = await listNews(params)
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

function reset() {
  title.value = ''
  source.value = ''
  analyzed.value = ''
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
  const id = row && row.newsId
  if (id == null) return
  putDetail('news', id, row)
  router.push({ path: '/app/sentiment/news/' + encodeURIComponent(id) })
}

onMounted(() => load(true))
defineExpose({ reload: () => load(true) })
</script>

<style scoped lang="scss">
.news { min-height: 100%; padding-bottom: 12px; }
.toolbar {
  display: flex;
  gap: 8px;
  padding: 10px 16px 0;
  position: sticky;
  top: calc(var(--sat) + var(--sent-tabs-h, 0px));
  z-index: 2;
  background: #f5f6f8;
}
.search {
  flex: 1;
  min-height: 40px;
  border: 1px solid #e5e7eb;
  border-radius: 10px;
  padding: 0 12px;
  font-size: 16px;
  background: #fff;
}
.tb-btn {
  min-height: 40px;
  min-width: 56px;
  padding: 0 12px;
  border-radius: 10px;
  border: 1px solid #d1d5db;
  background: #fff;
  font-size: 13px;
  font-weight: 600;
  color: #374151;
  &.on, &.primary { background: #409eff; border-color: #409eff; color: #fff; }
  &:disabled { opacity: 0.5; }
}
.filters {
  display: grid;
  gap: 8px;
  padding: 8px 16px 0;
}
.sel {
  min-height: 40px;
  border: 1px solid #e5e7eb;
  border-radius: 10px;
  padding: 0 10px;
  font-size: 14px;
  background: #fff;
}
.filter-actions { display: flex; gap: 8px; }
.card {
  margin: 8px 16px 0;
  padding: 12px;
  background: #fff;
  border: 1px solid #ececef;
  border-radius: 12px;
}
.title {
  margin: 0;
  font-size: 15px;
  line-height: 1.4;
  color: #111827;
}
.preview {
  margin: 6px 0 0;
  font-size: 13px;
  color: #6b7280;
  line-height: 1.45;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.meta {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 8px;
  font-size: 11px;
  color: #8b8d98;
}
.ana {
  margin-left: auto;
  &.done { color: #30a46c; }
  &.todo { color: #e6a23c; }
}
.pager {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 12px;
  padding: 14px 16px;
}
.page-info { font-size: 12px; color: #6b7280; }
.tag {
  display: inline-block;
  padding: 2px 8px;
  border-radius: 999px;
  background: #f3f4f6;
  color: #4b5563;
}
</style>
