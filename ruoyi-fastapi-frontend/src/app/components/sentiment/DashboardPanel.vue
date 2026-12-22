<template>
  <div class="dash">
    <PullRefresh :refreshing="refreshing" @refresh="onPull">
      <Skeleton v-if="loading && !latest.summary && !stats.total" :rows="8" />
      <EmptyState
        v-else-if="error && !latest.summary"
        :message="error"
        retry
        @retry="load"
      />
      <template v-else>
        <div class="dash-meta" v-if="latestTime">
          <span>最新分析</span>
          <span class="t">{{ latestTime }}</span>
        </div>

        <section class="stats">
          <div class="stat">
            <div class="stat__l">总资讯</div>
            <div class="stat__v">{{ stats.total ?? 0 }}</div>
          </div>
          <div class="stat stat--purple">
            <div class="stat__l">今日新增</div>
            <div class="stat__v">{{ stats.today ?? 0 }}</div>
          </div>
          <div class="stat stat--orange">
            <div class="stat__l">待分析</div>
            <div class="stat__v">{{ stats.unanalyzed ?? 0 }}</div>
          </div>
        </section>

        <section class="card">
          <div class="card__h">市场研判</div>
          <div class="mkts">
            <div
              v-for="m in markets"
              :key="m.key"
              class="mkt"
              :class="'tone-' + m.tone"
            >
              <div class="mkt__name">{{ m.name }}</div>
              <div class="mkt__dir">{{ m.dirLabel || '暂无' }}</div>
              <div class="mkt__score">
                {{ m.score == null || m.score === '' ? '--' : m.score }}
                <span class="u">分</span>
              </div>
              <div class="mkt__reason" v-if="m.reason">{{ m.reason }}</div>
            </div>
          </div>
        </section>

        <section class="card" v-if="latest.summary">
          <div class="card__h">分析摘要</div>
          <p class="summary" :class="{ open: sumOpen }">{{ latest.summary }}</p>
          <button
            v-if="latest.summary && latest.summary.length > 80"
            type="button"
            class="link"
            @click="sumOpen = !sumOpen"
          >{{ sumOpen ? '收起' : '展开' }}</button>
        </section>

        <section class="card" v-if="risks.length">
          <div class="card__h">风险事件</div>
          <ul class="risks">
            <li v-for="(ev, i) in shownRisks" :key="i">{{ ev }}</li>
          </ul>
          <button
            v-if="risks.length > 3 && !riskOpen"
            type="button"
            class="link"
            @click="riskOpen = true"
          >更多 ({{ risks.length }})</button>
        </section>

        <section class="card" v-if="trend.length">
          <div class="card__h">
            情绪趋势
          </div>
          <div class="trend-list">
            <div v-for="(row, idx) in trend" :key="idx" class="trend-row">
              <span class="trend-t">{{ shortTime(row.createTime) }}</span>
              <span class="trend-s tone-up">美 {{ fmtScore(row.usScore) }}</span>
              <span class="trend-s">港 {{ fmtScore(row.hkScore) }}</span>
              <span class="trend-s">A {{ fmtScore(row.aScore) }}</span>
            </div>
          </div>
        </section>

        <div class="actions">
          <button type="button" class="btn" :disabled="collectLoading" @click="doCollect">
            {{ collectLoading ? '采集中…' : '立即采集' }}
          </button>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="analyzeLoading || !!rateLimitedUntil"
            @click="doAnalyze"
          >
            {{ rateLimitedUntil ? `稍后 (${retryLeft}s)` : (analyzeLoading ? '分析中…' : '立即分析') }}
          </button>
        </div>
        <p v-if="rateLimitMessage" class="warn">{{ rateLimitMessage }}</p>
        <p v-if="actionMsg" class="tip">{{ actionMsg }}</p>
      </template>
    </PullRefresh>
  </div>
</template>

<script setup>
import { getStats, getTrend, listAnalysis, collectNews, runAnalysis } from '@/api/sentiment'
import { formatBeijingTime, formatBeijingTimeShort } from '@/utils/beijingTime'
import PullRefresh from '@/app/components/PullRefresh.vue'
import EmptyState from '@/app/components/EmptyState.vue'
import Skeleton from '@/app/components/Skeleton.vue'
import { unwrapData, unwrapRows } from '@/app/utils/payload'
import { directionLabel, directionTone, parseRiskEvents } from './direction'

const loading = ref(false)
const refreshing = ref(false)
const error = ref('')
const stats = ref({})
const latest = ref({})
const trend = ref([])
const sumOpen = ref(false)
const riskOpen = ref(false)
const collectLoading = ref(false)
const analyzeLoading = ref(false)
const rateLimitedUntil = ref(0)
const retryLeft = ref(0)
const rateLimitMessage = ref('')
const actionMsg = ref('')
let retryTimer = null

const latestTime = computed(() => {
  const fromLatest = latest.value?.createTime
  const la = stats.value?.latestAnalysis
  const fromStats = la && typeof la === 'object' ? la.createTime : (typeof la === 'string' ? la : '')
  return formatBeijingTime(fromLatest || fromStats)
})

const markets = computed(() => {
  const a = latest.value || {}
  return [
    { key: 'us', name: '美股', direction: a.usDirection, score: a.usScore, reason: a.usReason },
    { key: 'hk', name: '港股', direction: a.hkDirection, score: a.hkScore, reason: a.hkReason },
    { key: 'a', name: 'A股', direction: a.aDirection, score: a.aScore, reason: a.aReason }
  ].map((m) => ({
    ...m,
    tone: directionTone(m.direction) || 'flat',
    dirLabel: directionLabel(m.direction)
  }))
})

const risks = computed(() => parseRiskEvents(latest.value?.riskEvents))
const shownRisks = computed(() => (riskOpen.value ? risks.value : risks.value.slice(0, 3)))

function shortTime(t) {
  return formatBeijingTimeShort(t) || '--'
}

function fmtScore(v) {
  if (v == null || v === '') return '--'
  return v
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const [statsRes, listRes, trendRes] = await Promise.all([
      getStats(),
      listAnalysis({ pageNum: 1, pageSize: 1, status: '0' }),
      getTrend(12)
    ])
    const s = unwrapData(statsRes) || {}
    stats.value = s
    const rows = unwrapRows(listRes)
    if (rows[0]) latest.value = rows[0]
    else if (s.latestAnalysis && typeof s.latestAnalysis === 'object') latest.value = s.latestAnalysis
    const t = trendRes?.data
    trend.value = Array.isArray(t) ? t.slice().reverse() : []
  } catch (e) {
    error.value = (e && e.message) || '加载失败'
  } finally {
    loading.value = false
    refreshing.value = false
  }
}

async function onPull() {
  refreshing.value = true
  await load()
}

async function doCollect() {
  collectLoading.value = true
  actionMsg.value = ''
  try {
    const res = await collectNews()
    const d = (res && res.data) || {}
    actionMsg.value = (res && res.msg) || (d.accepted ? '已加入后台队列' : '采集任务已触发')
    if (!d.accepted) await load()
  } catch (e) {
    actionMsg.value = (e && e.message) || '采集失败'
  } finally {
    collectLoading.value = false
  }
}

function startCooldown(seconds, message) {
  const wait = Math.max(15, Math.min(Number(seconds) || 60, 300))
  rateLimitedUntil.value = Date.now() + wait * 1000
  rateLimitMessage.value = message || 'AI 分析触发限流，请稍后再试'
  retryLeft.value = wait
  if (retryTimer) clearInterval(retryTimer)
  retryTimer = setInterval(() => {
    const left = Math.ceil((rateLimitedUntil.value - Date.now()) / 1000)
    retryLeft.value = Math.max(0, left)
    if (left <= 0) {
      clearInterval(retryTimer)
      retryTimer = null
      rateLimitedUntil.value = 0
      rateLimitMessage.value = ''
    }
  }, 1000)
}

async function doAnalyze() {
  if (rateLimitedUntil.value && Date.now() < rateLimitedUntil.value) return
  analyzeLoading.value = true
  actionMsg.value = ''
  try {
    const res = await runAnalysis()
    const data = res.data || {}
    if (data.rateLimited || data.code === 429) {
      startCooldown(data.retryAfter, data.message)
      return
    }
    const msg = data.message || res.msg || ''
    if (msg.includes('限流') || msg.includes('过于频繁')) {
      startCooldown(60, msg)
      return
    }
    actionMsg.value = res.msg || data.message || (data.accepted ? '已加入后台队列' : 'AI分析任务已触发')
    if (!data.accepted) await load()
  } catch (e) {
    const text = String(e && e.message ? e.message : e || '')
    if (text.includes('429') || text.includes('限流') || text.includes('过于频繁')) {
      startCooldown(60, 'AI 分析触发限流，请稍后再试')
      return
    }
    actionMsg.value = text || '分析失败'
  } finally {
    analyzeLoading.value = false
  }
}

onMounted(load)
onBeforeUnmount(() => {
  if (retryTimer) clearInterval(retryTimer)
})

defineExpose({ reload: load })
</script>

<style scoped lang="scss">
.dash {
  min-height: 100%;
  padding-bottom: 12px;
}
.dash-meta {
  display: flex;
  justify-content: space-between;
  padding: 8px 16px 0;
  font-size: 12px;
  color: #8b8d98;
  .t { color: #4b5563; font-weight: 600; }
}
.stats {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
  padding: 12px 16px 0;
}
.stat {
  background: linear-gradient(135deg, #409eff, #2d6cdf);
  color: #fff;
  border-radius: 12px;
  padding: 10px 8px;
  text-align: center;
  &--purple { background: linear-gradient(135deg, #9254de, #6a3fd0); }
  &--orange { background: linear-gradient(135deg, #e6a23c, #d48806); }
  &__l { font-size: 11px; opacity: 0.9; }
  &__v { font-size: 20px; font-weight: 800; margin-top: 2px; }
}
.card {
  margin: 10px 16px 0;
  padding: 12px;
  background: #fff;
  border: 1px solid #ececef;
  border-radius: 12px;
  &__h {
    font-size: 13px;
    font-weight: 700;
    margin-bottom: 8px;
    display: flex;
    align-items: baseline;
    gap: 8px;
    .sub { font-weight: 400; color: #8b8d98; font-size: 11px; }
  }
}
.mkts {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.mkt {
  padding: 10px;
  border-radius: 10px;
  background: #f8f9fb;
  &__name { font-size: 12px; color: #6b7280; }
  &__dir { font-size: 15px; font-weight: 800; margin: 2px 0; }
  &__score { font-size: 22px; font-weight: 800; .u { font-size: 12px; font-weight: 500; color: #8b8d98; } }
  &__reason {
    margin-top: 4px;
    font-size: 12px;
    color: #6b7280;
    line-height: 1.45;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  &.tone-up .mkt__dir, &.tone-up .mkt__score { color: #e5484d; }
  &.tone-down .mkt__dir, &.tone-down .mkt__score { color: #30a46c; }
  &.tone-flat .mkt__dir, &.tone-flat .mkt__score { color: #8b8d98; }
}
.summary {
  margin: 0;
  font-size: 14px;
  line-height: 1.55;
  color: #374151;
  display: -webkit-box;
  -webkit-line-clamp: 4;
  -webkit-box-orient: vertical;
  overflow: hidden;
  &.open { display: block; -webkit-line-clamp: unset; }
}
.link {
  border: 0;
  background: transparent;
  color: #409eff;
  font-size: 12px;
  padding: 6px 0 0;
  min-height: 40px;
}
.risks {
  margin: 0;
  padding-left: 18px;
  color: #6b7280;
  font-size: 13px;
  line-height: 1.5;
}
.trend-list { display: flex; flex-direction: column; gap: 6px; }
.trend-row {
  display: grid;
  grid-template-columns: 72px 1fr 1fr 1fr;
  gap: 4px;
  font-size: 11px;
  color: #4b5563;
  padding: 6px 0;
  border-bottom: 1px solid #f0f1f3;
  &:last-child { border-bottom: 0; }
}
.trend-t { color: #8b8d98; }
.trend-s { text-align: center; font-variant-numeric: tabular-nums; }
.trend-s.tone-up { color: #e5484d; font-weight: 700; }
.actions {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
  padding: 14px 16px 0;
}
.btn {
  min-height: 44px;
  border-radius: 10px;
  border: 1px solid #d1d5db;
  background: #fff;
  font-size: 14px;
  font-weight: 600;
  color: #374151;
  &:disabled { opacity: 0.55; }
}
.btn-primary {
  background: #409eff;
  border-color: #409eff;
  color: #fff;
}
.warn { margin: 8px 16px 0; color: #e6a23c; font-size: 12px; }
.tip { margin: 8px 16px 0; color: #6b7280; font-size: 12px; }
</style>
