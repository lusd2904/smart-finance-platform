<template>
  <div class="dp">
    <PageBar fallback="/app/sentiment?tab=news">资讯</PageBar>
    <div v-if="!row" class="dp__state">
      <button type="button" @click="reload">加载失败 · 重试</button>
    </div>
    <article v-else class="dp__card">
      <div class="dp__meta">
        <span class="tag">{{ sourceLabel(row.source) }}</span>
        <span :class="String(row.analyzed) === '1' ? 'done' : 'todo'">{{ String(row.analyzed) === '1' ? '已分析' : '未分析' }}</span>
        <span class="tm">{{ formatBeijingTime(row.pubTime || row.createTime) || '--' }}</span>
      </div>
      <h1>{{ row.title }}</h1>
      <p v-for="(p, i) in paragraphs" :key="i">{{ p }}</p>
      <div v-if="!paragraphs.length" class="dp__state">暂无正文</div>
      <a v-if="safeSourceUrl" class="dp__src" :href="safeSourceUrl" target="_blank" rel="noopener noreferrer">原文</a>
    </article>
  </div>
</template>
<script setup name="AppSentimentNewsDetail">
import PageBar from '../components/PageBar.vue'
import { getDetail } from '../utils/detailCache'
import { listNews } from '@/api/sentiment'
import { unwrapRows } from '@/app/utils/payload'
import { formatBeijingTime } from '@/utils/beijingTime'
import { sanitizeHttpUrl } from '@/utils/validate'
import { sourceLabel } from '../components/sentiment/direction'
const route = useRoute()
const row = ref(getDetail('news', route.params.id) || null)
const safeSourceUrl = computed(() => sanitizeHttpUrl(row.value?.url || row.value?.link))
const paragraphs = computed(() => {
  const r = row.value || {}
  const text = String(r.content || '').trim()
  if (!text || text === String(r.title || '').trim()) return []
  return text.split(/\n+/).map((s) => s.trim()).filter(Boolean)
})
async function reload() {
  try {
    const res = await listNews({ newsId: route.params.id, pageNum: 1, pageSize: 1 })
    const hit = unwrapRows(res).find((r) => String(r.newsId) === String(route.params.id))
    if (hit) row.value = hit
  } catch { /* ignore */ }
}
if (!row.value) reload()
onMounted(() => window.scrollTo(0, 0))
</script>
<style scoped>
.dp { min-height: 100dvh; background: #f4f5f7; padding-bottom: 24px; }
.dp__card { background: #fff; margin: 10px 12px; border-radius: 14px; padding: 16px; }
.dp__meta { display: flex; gap: 8px; align-items: center; font-size: 12px; color: #8b8d98; flex-wrap: wrap; }
.dp__meta .tag { background: #f3f4f6; color: #374151; border-radius: 999px; padding: 2px 8px; }
.dp__meta .done { color: #16a34a; } .dp__meta .todo { color: #d97706; }
.dp__card h1 { font-size: 18px; line-height: 1.5; margin: 12px 0; }
.dp__card p { font-size: 16px; line-height: 1.7; margin: 0 0 12px; color: #1f2937; overflow-wrap: anywhere; }
.dp__state { text-align: center; color: #8b8d98; padding: 40px 0; font-size: 14px; }
.dp__state button { border: 0; background: none; color: #2563eb; font-size: 14px; }
.dp__src { display: inline-block; margin-top: 4px; color: #2563eb; font-size: 14px; }
</style>
