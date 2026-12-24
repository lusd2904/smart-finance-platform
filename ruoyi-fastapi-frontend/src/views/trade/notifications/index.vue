<template>
  <div class="app-container">
    <div class="page-hero">
      <div><h2>消息推送与通知中心</h2><p>交易、自选建议、风控事件与系统消息</p></div>
      <div class="hero-acts">
        <el-button @click="markAll">全部已读</el-button>
        <el-button type="primary" :loading="loading" @click="loadAndPoll">刷新</el-button>
      </div>
    </div>

    <div class="filter-bar">
      <el-radio-group v-model="readFilter" size="small" @change="pageNum = 1">
        <el-radio-button value="all">全部 ({{ list.length }})</el-radio-button>
        <el-radio-button value="unread">未读 ({{ unreadCount }})</el-radio-button>
        <el-radio-button value="read">已读</el-radio-button>
      </el-radio-group>
      <el-select v-model="categoryFilter" size="small" clearable placeholder="全部分类" style="width: 140px" @change="pageNum = 1">
        <el-option v-for="c in categories" :key="c" :label="c" :value="c" />
      </el-select>
      <el-input
        v-model.trim="keyword"
        size="small"
        clearable
        placeholder="搜索标题或正文"
        style="width: 220px"
        @input="pageNum = 1"
      />
    </div>

    <el-timeline v-if="pagedList.length" v-loading="loading">
      <el-timeline-item v-for="n in pagedList" :key="n.id" :type="typeMap[n.level]||'primary'" :timestamp="fmtTime(n.createTime)" placement="top">
        <div class="n-title" :class="{unread:!n.read}">{{ n.title }} <el-tag size="small" effect="plain">{{ n.category || '系统' }}</el-tag></div>
        <div class="n-body">{{ n.content }}</div>
        <el-button v-if="!n.read" link type="primary" @click="mark(n)">标为已读</el-button>
      </el-timeline-item>
    </el-timeline>
    <el-empty v-else description="暂无匹配的通知"/>

    <div v-if="filteredList.length > pageSize" class="pager-bar">
      <el-pagination
        v-model:current-page="pageNum"
        v-model:page-size="pageSize"
        :page-sizes="[10, 20, 50]"
        :total="filteredList.length"
        layout="total, sizes, prev, pager, next"
        small
        background
      />
    </div>
  </div>
</template>
<script setup name="TradeNotifications">
import { listNotifications, readNotifications } from '@/api/trade'
import { startAdaptivePoll } from '@/composables/useAdaptivePoll'
import { formatBeijingTime } from '@/utils/beijingTime'

const loading = ref(false)
const list = ref([])
const readFilter = ref('all')
const categoryFilter = ref('')
const keyword = ref('')
const pageNum = ref(1)
const pageSize = ref(20)
const typeMap = { success: 'success', danger: 'danger', warning: 'warning', info: 'primary' }

const unreadCount = computed(() => list.value.filter(n => !n.read).length)
const categories = computed(() => [...new Set(list.value.map(n => n.category).filter(Boolean))])

const filteredList = computed(() => {
  const kw = String(keyword.value || '').trim().toLowerCase()
  return list.value.filter(n => {
    if (readFilter.value === 'unread' && n.read) return false
    if (readFilter.value === 'read' && !n.read) return false
    if (categoryFilter.value && n.category !== categoryFilter.value) return false
    if (kw) {
      const hay = `${n.title || ''} ${n.content || ''} ${n.category || ''}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
})

const pagedList = computed(() => {
  const start = (pageNum.value - 1) * pageSize.value
  return filteredList.value.slice(start, start + pageSize.value)
})

function fmtTime(raw) {
  if (!raw) return '--'
  return formatBeijingTime(raw) || String(raw)
}

function noticesBusy() { return (list.value || []).some(n => !n.read) }
async function load(silent = false) {
  if (!silent) loading.value = true
  try {
    const res = await listNotifications(200)
    list.value = res.data || []
  } finally {
    if (!silent) loading.value = false
  }
}
const poll = startAdaptivePoll({ tick: () => load(true), isBusy: noticesBusy, busyMs: 8000, idleMs: 45000, hiddenStop: true })
async function loadAndPoll(silent = false) { try { await load(silent) } finally { poll.start() } }
async function mark(n) { try { await readNotifications(n.id) } catch { return } loadAndPoll() }
async function markAll() { try { await readNotifications() } catch { return } loadAndPoll() }
onMounted(() => loadAndPoll())
onActivated(() => loadAndPoll(true))
onDeactivated(() => poll.stop())
onBeforeUnmount(() => poll.stop())
</script>
<style scoped>
.page-hero{display:flex;justify-content:space-between;align-items:center;margin-bottom:14px;flex-wrap:wrap;gap:10px}
.page-hero h2{margin:0 0 4px;color:var(--text-emphasis)} .page-hero p{margin:0;color:var(--text-muted);font-size:13px}
.hero-acts{display:flex;gap:8px;flex-wrap:wrap}
.filter-bar{display:flex;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:16px}
.n-title{font-weight:600;color:var(--text-emphasis);margin-bottom:4px} .n-title.unread{color:var(--accent,#6366f1)}
.n-body{color:var(--text-secondary);font-size:13px;line-height:1.6}
.pager-bar{display:flex;justify-content:flex-end;margin-top:16px}
</style>
