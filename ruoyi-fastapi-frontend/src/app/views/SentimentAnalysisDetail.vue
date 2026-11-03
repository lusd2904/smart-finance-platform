<template>
  <div class="dp">
    <PageBar fallback="/app/sentiment?tab=analysis">研判详情</PageBar>
    <div v-if="loading && !d.analysisId" class="dp__state">加载中…</div>
    <div v-else-if="error && !d.analysisId" class="dp__state"><button type="button" @click="load">加载失败 · 重试</button></div>
    <template v-else>
      <section class="dp__card kv">
        <div><span>时间</span><b>{{ formatBeijingTime(d.createTime) || '--' }}</b></div>
        <div><span>资讯</span><b>{{ d.newsCount ?? '--' }}</b></div>
        <div><span>模型</span><b>{{ d.modelName || '--' }}</b></div>
        <div><span>状态</span><b :class="String(d.status) === '0' ? 'ok' : 'fail'">{{ String(d.status) === '0' ? '成功' : '失败' }}</b></div>
      </section>
      <section v-if="d.summary" class="dp__card">
        <div class="h">分析摘要</div>
        <p>{{ d.summary }}</p>
      </section>
      <section class="dp__card">
        <div class="h">市场影响</div>
        <div v-for="mk in markets" :key="mk.name" class="mkt">
          <div class="mkt__line">
            <span>{{ mk.name }}</span>
            <strong :class="'tone-' + mk.tone">{{ mk.direction ? `${directionLabel(mk.direction)} ${mk.score ?? '--'}分` : '暂无' }}</strong>
          </div>
          <p v-if="mk.reason">{{ mk.reason }}</p>
        </div>
      </section>
      <section v-if="risks.length" class="dp__card">
        <div class="h">风险事件</div>
        <ul><li v-for="(ev, i) in risks" :key="i">{{ ev }}</li></ul>
      </section>
      <section v-if="d.errorMsg" class="dp__card">
        <div class="h fail">错误信息</div>
        <p class="fail">{{ d.errorMsg }}</p>
      </section>
    </template>
  </div>
</template>
<script setup name="AppSentimentAnalysisDetail">
import PageBar from '../components/PageBar.vue'
import { getDetail } from '../utils/detailCache'
import { getAnalysis } from '@/api/sentiment'
import { unwrapData } from '@/mobile/utils/payload'
import { formatBeijingTime } from '@/utils/beijingTime'
import { directionLabel, directionTone, parseRiskEvents } from '../components/sentiment/direction'
const route = useRoute()
const d = ref(getDetail('analysis', route.params.id) || {})
const loading = ref(false)
const error = ref(false)
const risks = computed(() => parseRiskEvents(d.value.riskEvents))
const markets = computed(() => [
  ['美股三大指数', 'us'], ['港股指数', 'hk'], ['A股指数', 'a']
].map(([name, k]) => {
  const direction = d.value[k + 'Direction']
  return { name, direction, score: d.value[k + 'Score'], reason: d.value[k + 'Reason'], tone: directionTone(direction) }
}))
async function load() {
  loading.value = true
  error.value = false
  try {
    const data = unwrapData(await getAnalysis(route.params.id))
    if (data && typeof data === 'object') d.value = data
  } catch (_e) {
    error.value = true
  } finally {
    loading.value = false
  }
}
load()
onMounted(() => window.scrollTo(0, 0))
</script>
<style scoped>
.dp { min-height: 100dvh; background: #f4f5f7; padding-bottom: 24px; }
.dp__card { background: #fff; margin: 10px 12px; border-radius: 14px; padding: 14px; }
.dp__card p, .dp__card li { font-size: 15px; line-height: 1.7; margin: 0 0 8px; color: #1f2937; }
.dp__card ul { margin: 0; padding-left: 18px; }
.h { font-weight: 700; margin-bottom: 8px; }
.kv { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
.kv div { display: flex; flex-direction: column; gap: 2px; }
.kv span { color: #8b8d98; font-size: 12px; }
.kv b { font-size: 14px; overflow-wrap: anywhere; }
.ok { color: #16a34a; } .fail { color: #e5484d; }
.mkt { padding: 8px 0; border-top: 1px solid #f3f4f6; }
.mkt:first-of-type { border-top: 0; }
.mkt__line { display: flex; justify-content: space-between; font-size: 14px; margin-bottom: 4px; }
.tone-up { color: #e5484d; } .tone-down { color: #16a34a; } .tone-flat { color: #6b7280; }
.dp__state { text-align: center; color: #8b8d98; padding: 40px 0; font-size: 14px; }
.dp__state button { border: 0; background: none; color: #2563eb; font-size: 14px; }
</style>
