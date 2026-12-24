<template>
  <el-card shadow="never" class="panel-card">
    <template #header>
      <div class="panel-header">
        <span class="panel-title">最新舆情研判</span>
        <el-button link type="primary" @click="go('/sentiment/analysis')">查看全部</el-button>
      </div>
    </template>

    <template v-if="latest.summary">
      <div class="analysis-meta">
        <el-tag size="small" effect="plain">{{ latest.modelName || 'AI' }}</el-tag>
        <span class="meta-time">{{ latest.createTime || '--' }}</span>
      </div>
      <div class="analysis-summary" :class="{ expanded: summaryOpen }" @click="summaryOpen = !summaryOpen">{{ latest.summary }}</div>
      <el-row :gutter="12" class="score-row">
        <el-col :span="8" v-for="m in marketScores" :key="m.key">
          <div class="score-box" :class="m.cls">
            <div class="score-name">{{ m.name }}</div>
            <div class="score-val">{{ m.score }}</div>
            <div class="score-dir">{{ m.direction || '暂无' }}</div>
          </div>
        </el-col>
      </el-row>
      <div class="risk-block" v-if="riskEvents.length">
        <div class="risk-title">风险提示</div>
        <ul class="risk-list"><li v-for="(event, index) in riskEvents" :key="index">{{ event }}</li></ul>
      </div>
    </template>
    <el-empty v-else description="暂无舆情分析，可先采集资讯再执行分析" :image-size="90">
      <el-button type="primary" @click="go('/sentiment/dashboard')">去舆情大盘</el-button>
    </el-empty>
  </el-card>
</template>

<script setup name="DashAiVerdict">
const props = defineProps({
  section: { type: Object, default: null }
})

const router = useRouter()
// 手机端研判摘要默认折叠为 6 行，点击展开/收起（桌面端不受影响）
const summaryOpen = ref(false)
const latest = computed(() => ((props.section && props.section.data) || {}).latestAnalysis || {})
const riskEvents = computed(() => {
  const value = latest.value.riskEvents
  if (Array.isArray(value)) return value.map(item => typeof item === 'string' ? item : (item?.message || item?.text || JSON.stringify(item))).filter(Boolean)
  if (typeof value !== 'string' || !value.trim()) return []
  try {
    const parsed = JSON.parse(value)
    if (Array.isArray(parsed)) return parsed.map(item => typeof item === 'string' ? item : (item?.message || item?.text || JSON.stringify(item))).filter(Boolean)
  } catch { /* plain text */ }
  return [value]
})

const marketScores = computed(() => {
  const a = latest.value || {}
  const pack = (key, name, direction, score) => {
    const dir = direction || ''
    // A 股习惯：利多/偏多 红，利空/偏空 绿（与平台涨跌色一致）
    let cls = 'neutral'
    if (/多空|分歧|中性|震荡/.test(dir)) cls = 'neutral'
    else if (dir.includes('多')) cls = 'bull'
    else if (dir.includes('空')) cls = 'bear'
    return { key, name, direction: dir || '--', score: score === 0 || score ? score : '--', cls }
  }
  return [pack('us', '美股', a.usDirection, a.usScore), pack('hk', '港股', a.hkDirection, a.hkScore), pack('a', 'A股', a.aDirection, a.aScore)]
})

function go(path) {
  router.push(path).catch(() => {})
}
</script>

<style scoped lang="scss">
.panel-card {
  border-radius: 14px;
  border: 1px solid var(--border-soft, #eef2ff);
}

.panel-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.panel-title {
  font-size: 15px;
  font-weight: 600;
  color: var(--text-emphasis, #0f172a);
}

.analysis-meta {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 10px;
}

.meta-time {
  color: var(--text-muted, #94a3b8);
  font-size: 12px;
}

.analysis-summary {
  line-height: 1.7;
  color: var(--text-secondary, #606266);
  margin-bottom: 14px;
  white-space: pre-wrap;
}

.score-row {
  margin-bottom: 8px;
}

.score-box {
  border-radius: 12px;
  padding: 12px;
  text-align: center;
  background: var(--surface-muted, #f8fafc);
  border: 1px solid var(--border-soft, #e2e8f0);
  margin-bottom: 8px;

  &.bull {
    background: rgba(239, 68, 68, 0.12);
    border-color: rgba(239, 68, 68, 0.35);

    .score-val {
      color: var(--stat-up, #dc2626);
    }
  }

  &.bear {
    background: rgba(16, 185, 129, 0.12);
    border-color: rgba(16, 185, 129, 0.35);

    .score-val {
      color: var(--stat-down, #059669);
    }
  }

  &.neutral .score-val {
    color: var(--text-secondary, #475569);
  }
}

.score-name {
  font-size: 12px;
  color: var(--text-muted, #94a3b8);
}

.score-val {
  font-size: 22px;
  font-weight: 700;
  margin: 4px 0;
}

.score-dir {
  font-size: 12px;
  color: var(--text-secondary, #606266);
}

.risk-block {
  margin-top: 8px;
  padding: 12px;
  border-radius: 10px;
  background: var(--risk-bg, #fff7ed);
  border: 1px solid var(--risk-border, #fed7aa);
}
.risk-list { margin: 0; padding-left: 20px; font-size: 13px; color: var(--risk-text, #9a3412); line-height: 1.6; }

.risk-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--risk-title, #c2410c);
  margin-bottom: 4px;
}

.risk-text {
  font-size: 13px;
  color: var(--risk-text, #9a3412);
  line-height: 1.6;
}

@media (max-width: 767.98px) {
  .panel-card { border-radius: 12px; }
  .analysis-summary {
    font-size: 14px;
    margin-bottom: 10px;
    &:not(.expanded) {
      display: -webkit-box;
      -webkit-box-orient: vertical;
      -webkit-line-clamp: 6;
      overflow: hidden;
    }
  }
  .score-row {
    margin-left: -4px !important;
    margin-right: -4px !important;
    :deep(> .el-col) { padding-left: 4px !important; padding-right: 4px !important; }
  }
  .score-box { padding: 8px 4px; border-radius: 10px; }
  .score-val { font-size: 20px; margin: 2px 0; }
  .score-dir { font-size: 11px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
}
</style>
