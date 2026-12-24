<template>
  <div class="app-container sentiment-dashboard">
    <!-- 顶部操作栏 -->
    <div class="dash-header">
      <div class="dash-title">
        <span class="title-text">舆情AI分析大盘</span>
        <span class="title-sub" v-if="latestAnalysisTime">最新分析时间：{{ latestAnalysisTime }}</span>
      </div>
      <div class="dash-actions">
        <el-button type="primary" icon="Download" :loading="collectLoading" @click="handleCollect" v-hasPermi="['sentiment:news:collect']">立即采集</el-button>
        <el-button type="success" icon="MagicStick" :loading="analyzeLoading" :disabled="!!rateLimitedUntil" @click="handleAnalyze" v-hasPermi="['sentiment:analysis:run']">
          {{ rateLimitedUntil ? `请稍后重试 (${retryLeft}s)` : '立即分析' }}
        </el-button>
        <el-button icon="Refresh" :circle="!isPhone" @click="refreshAll" title="刷新"><template v-if="isPhone">刷新</template></el-button>
      </div>
    </div>
    <el-alert
      v-if="rateLimitMessage"
      class="mb16"
      type="warning"
      show-icon
      :closable="false"
      :title="rateLimitMessage"
    />

    <!-- 大盘指数条：仅在盘中显示在盘市场，不开盘整体隐藏 -->
    <market-index-strip ref="indexStripRef" />

    <!-- 统计卡片 -->
    <el-row :gutter="16" class="mb16">
      <el-col :xs="8" :sm="8">
        <div class="stat-card stat-blue">
          <div class="stat-icon"><el-icon><Document /></el-icon></div>
          <div class="stat-info">
            <div class="stat-label">总资讯数</div>
            <div class="stat-value">{{ stats.total ?? 0 }}</div>
          </div>
        </div>
      </el-col>
      <el-col :xs="8" :sm="8">
        <div class="stat-card stat-purple">
          <div class="stat-icon"><el-icon><TrendCharts /></el-icon></div>
          <div class="stat-info">
            <div class="stat-label">今日新增</div>
            <div class="stat-value">{{ stats.today ?? 0 }}</div>
          </div>
        </div>
      </el-col>
      <el-col :xs="8" :sm="8">
        <div class="stat-card stat-orange">
          <div class="stat-icon"><el-icon><Clock /></el-icon></div>
          <div class="stat-info">
            <div class="stat-label">待分析数</div>
            <div class="stat-value">{{ stats.unanalyzed ?? 0 }}</div>
          </div>
        </div>
      </el-col>
    </el-row>

    <!-- 市场影响卡片 -->
    <el-row :gutter="16" class="mb16">
      <el-col :xs="24" :md="8" v-for="market in markets" :key="market.key">
        <div class="market-card" :class="directionClass(market.direction)">
          <div class="market-head">
            <span class="market-name">{{ market.name }}</span>
            <el-tag :color="directionColor(market.direction)" effect="dark" class="direction-tag" v-if="market.direction">
              {{ directionLabel(market.direction) }}
            </el-tag>
            <el-tag type="info" v-else>暂无</el-tag>
          </div>
          <div class="market-score" :style="{ color: directionColor(market.direction) }">
            {{ market.score !== null && market.score !== undefined ? market.score : '--' }}
            <span class="score-unit">分</span>
          </div>
          <div class="market-reason" :title="market.reason">{{ market.reason || '暂无分析理由' }}</div>
        </div>
      </el-col>
    </el-row>

    <!-- 趋势图 -->
    <el-card shadow="never" class="panel-card mb16">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">市场情绪分数趋势</span>
          <span class="panel-sub">最近 24 次分析</span>
        </div>
      </template>
      <div ref="trendRef" class="trend-chart"></div>
    </el-card>

    <!-- 最新分析摘要与风险事件 -->
    <el-row :gutter="16">
      <el-col :xs="24" :md="14">
        <el-card shadow="never" class="panel-card">
          <template #header>
            <div class="panel-header"><span class="panel-title">最新分析摘要</span></div>
          </template>
          <div class="summary-text" v-if="latest.summary">{{ latest.summary }}</div>
          <el-empty v-else description="暂无分析数据" :image-size="80" />
        </el-card>
      </el-col>
      <el-col :xs="24" :md="10">
        <el-card shadow="never" class="panel-card">
          <template #header>
            <div class="panel-header"><span class="panel-title">风险事件</span></div>
          </template>
          <template v-if="riskEventList.length > 0">
            <div class="risk-item" v-for="(item, index) in riskEventList" :key="index">
              <el-icon class="risk-icon"><Warning /></el-icon>
              <span>{{ item }}</span>
            </div>
          </template>
          <el-empty v-else description="暂无风险事件" :image-size="80" />
        </el-card>
      </el-col>
    </el-row>

    <!-- 深度舆情与产业链分析（按 Tab 懒加载，避免首屏并发请求过多） -->
    <el-card shadow="never" class="panel-card" style="margin-top: 16px">
      <el-tabs v-model="analyticsTab" @tab-change="onAnalyticsTabChange">
        <el-tab-pane label="48h 语义事件簇 & 预期差" name="clusters">
          <div class="panel-header cluster-header mb16">
            <div>
              <span class="panel-title">48h 语义事件簇 &amp; 预期差监控</span>
              <span class="panel-sub" style="margin-left: 10px">同事件跨源聚类 · ABSA 多实体定向影响</span>
            </div>
            <div class="cluster-toolbar">
              <el-select
                v-model="clusterEventType"
                size="small"
                clearable
                placeholder="全部事件类型"
                style="width: 136px"
                @change="getEventClustersData"
              >
                <el-option v-for="opt in clusterEventOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
              </el-select>
              <el-select
                v-model="clusterMarket"
                size="small"
                aria-label="市场筛选"
                placeholder="全部市场"
                style="width: 112px"
                @change="getEventClustersData"
              >
                <el-option label="全部市场" value="" />
                <el-option label="美股" value="US" />
                <el-option label="港股" value="HK" />
                <el-option label="A股" value="CN" />
              </el-select>
              <el-switch v-model="clusterHighRiskOnly" size="small" active-text="仅高危风控" @change="getEventClustersData" />
              <el-button size="small" plain @click="openEntityGraphReview">图谱候选审核（{{ pendingNum }}）</el-button>
            </div>
          </div>
          <el-table v-if="eventClusters.length" :data="eventClusters" size="small" v-loading="clusterLoading">
            <el-table-column label="事件主标题" min-width="260">
              <template #default="{ row }">
                <div class="cluster-title-row">
                  <el-tag v-if="row.hasHighRisk" size="small" type="danger" effect="dark" style="margin-right: 6px">高危</el-tag>
                  <a
                    v-if="sanitizeHttpUrl(row.repUrl)"
                    :href="sanitizeHttpUrl(row.repUrl)"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="cluster-link"
                  >{{ row.repTitle }}</a>
                  <span v-else>{{ row.repTitle }}</span>
                  <el-tooltip v-if="row.multiSourceSummary" :content="row.multiSourceSummary" placement="top" effect="light">
                    <el-tag size="small" type="info" effect="plain" class="summary-tag">多源聚合摘要</el-tag>
                  </el-tooltip>
                </div>
                <div class="cluster-meta">
                  {{ row.repSource || '综合信源' }} · {{ row.newsCount || 1 }}篇/{{ row.sourceCount || 1 }}源
                </div>
                <div v-if="Array.isArray(row.entityAnchors) && row.entityAnchors.length" class="cluster-anchors">
                  <el-tag v-for="(anchor, idx) in row.entityAnchors.slice(0, 4)" :key="idx" size="small" effect="plain">
                    {{ entityAnchorLabel(anchor) }}
                  </el-tag>
                </div>
              </template>
            </el-table-column>
            <el-table-column label="类型" width="88" align="center">
              <template #default="{ row }">
                <el-tag size="small" effect="plain">{{ clusterEventLabel(row.eventType) }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column label="预期差" width="88" align="right">
              <template #default="{ row }">{{ fmtSignedNum(row.surprise) }}</template>
            </el-table-column>
            <el-table-column label="情感分" width="88" align="right">
              <template #default="{ row }">
                <span :style="{ color: Number(row.sentiment) > 0 ? '#f56c6c' : Number(row.sentiment) < 0 ? '#67c23a' : '' }">
                  {{ fmtSignedNum(row.sentiment) }}
                </span>
              </template>
            </el-table-column>
            <el-table-column label="影响标的" min-width="220">
              <template #default="{ row }">
                <div v-if="row.entityImpacts && row.entityImpacts.length" class="impact-list">
                  <span v-for="(imp, idx) in row.entityImpacts.slice(0, 5)" :key="idx" class="impact-chip">
                    <el-button link size="small" :type="imp.highRisk ? 'danger' : 'primary'" @click="goSymbol(imp.symbol, imp.market || 'US')">
                      {{ imp.symbol }}
                    </el-button>
                    <span class="impact-score">{{ fmtSignedNum(imp.sentiment) }}</span>
                    <el-tag v-if="imp.role" size="small" effect="plain">{{ imp.role }}</el-tag>
                    <span v-if="imp.salience != null" class="impact-score">{{ salienceLabel(imp.salience) }}</span>
                    <el-tag v-if="imp.highRisk" size="small" type="danger" effect="plain">高危</el-tag>
                  </span>
                </div>
                <span v-else style="color: #909399">待ABSA解析</span>
              </template>
            </el-table-column>
            <el-table-column label="新颖度/级联速度" width="150" align="right">
              <template #default="{ row }">{{ fmtMetric(row.novelty) }} / {{ fmtMetric(row.cascadeVelocity) }}</template>
            </el-table-column>
            <el-table-column label="ABSA / 核验" width="150">
              <template #default="{ row }">{{ row.absaStatus || '--' }} · {{ row.verificationState || '--' }}</template>
            </el-table-column>
            <el-table-column label="生命周期 / Burst Z" width="160">
              <template #default="{ row }">{{ row.lifecycleStage || '--' }} · {{ fmtMetric(row.burstZscore) }}</template>
            </el-table-column>
            <el-table-column prop="lastSeenAt" label="更新时间" width="145" />
          </el-table>
          <el-empty v-else-if="!clusterLoading" :description="clusterError ? `事件簇加载失败：${clusterError}` : '暂无48小时语义事件簇（请等待舆情聚类任务完成）'" :image-size="60">
            <el-button v-if="clusterError" size="small" type="primary" plain @click="getEventClustersData">重新加载</el-button>
          </el-empty>
        </el-tab-pane>

        <el-tab-pane label="突发个股热度 / 校准 / 图谱" name="insights">
          <el-row :gutter="16" class="insight-panels">
            <el-col :xs="24" :xl="8">
              <el-card shadow="never" class="panel-card">
                <template #header>
                  <div class="panel-header">
                    <span class="panel-title">突发个股热度榜</span>
                    <el-button v-if="impactError" link type="primary" size="small" @click="loadInsightPanels(true)">重试</el-button>
                  </div>
                </template>
                <el-table v-if="impactRows.length" :data="impactRows" size="small" v-loading="impactLoading">
                  <el-table-column label="标的" width="100">
                    <template #default="{ row }">
                      <el-button v-if="row.symbol && row.symbol !== '--'" link type="primary" @click="goSymbol(row.symbol, row.market)">{{ row.symbol }}</el-button>
                      <span v-else>--</span>
                    </template>
                  </el-table-column>
                  <el-table-column label="市场" width="68" align="center">
                    <template #default="{ row }">{{ corrMarketLabel(row.market) }}</template>
                  </el-table-column>
                  <el-table-column label="事件" min-width="150" show-overflow-tooltip>
                    <template #default="{ row }">{{ row.repTitle || row.multiSourceSummary || clusterEventLabel(row.eventType) }}</template>
                  </el-table-column>
                  <el-table-column label="Burst Z" width="84" align="right">
                    <template #default="{ row }">{{ fmtMetric(row.burstZscore) }}</template>
                  </el-table-column>
                  <el-table-column label="情感/置信" width="90" align="right">
                    <template #default="{ row }">{{ row.confidence != null ? fmtMetric(row.confidence) : fmtSignedNum(row.impactSentiment) }}</template>
                  </el-table-column>
                </el-table>
                <el-empty v-else-if="!impactLoading" :description="impactError ? `突发热度加载失败：${impactError}` : '暂无突发热度数据'" :image-size="48">
                  <el-button v-if="impactError" size="small" type="primary" plain @click="loadInsightPanels(true)">重新加载</el-button>
                </el-empty>
              </el-card>
            </el-col>
            <el-col :xs="24" :xl="8">
              <el-card shadow="never" class="panel-card">
                <template #header>
                  <div class="panel-header">
                    <span class="panel-title">事件收益校准（参数与事后 CAR）</span>
                    <el-button v-if="calibrationError" link type="primary" size="small" @click="loadInsightPanels(true)">重试</el-button>
                  </div>
                </template>
                <el-table v-if="calibrationRows.length" :data="calibrationRows" size="small" v-loading="calibrationLoading">
                  <el-table-column label="市场" width="62" align="center"><template #default="{ row }">{{ corrMarketLabel(row.market) }}</template></el-table-column>
                  <el-table-column label="事件" min-width="96"><template #default="{ row }">{{ clusterEventLabel(row.eventType) }}</template></el-table-column>
                  <el-table-column label="权重" width="68" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.recommendedWeight, 2) }}</span></template></el-table-column>
                  <el-table-column label="半衰期(h)" width="82" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.recommendedHalfLifeHours, 1) }}</span></template></el-table-column>
                  <el-table-column label="样本" width="60" align="right"><template #default="{ row }"><span class="mono">{{ row.sampleCount ?? '--' }}</span></template></el-table-column>
                  <el-table-column label="CAR 1D" width="84" align="right"><template #default="{ row }"><span class="mono">{{ fmtSignedFixed(row.avgExcess1d, 3) }}</span></template></el-table-column>
                  <el-table-column label="CAR 5D" width="84" align="right"><template #default="{ row }"><span class="mono">{{ fmtSignedFixed(row.avgExcess5d, 3) }}</span></template></el-table-column>
                  <el-table-column label="CAR 10D" width="88" align="right"><template #default="{ row }"><span class="mono">{{ fmtSignedFixed(row.avgExcess10d, 3) }}</span></template></el-table-column>
                </el-table>
                <el-empty v-else-if="!calibrationLoading" :description="calibrationError ? `事件校准加载失败：${calibrationError}` : '暂无校准记录'" :image-size="48">
                  <el-button v-if="calibrationError" size="small" type="primary" plain @click="loadInsightPanels(true)">重新加载</el-button>
                </el-empty>
              </el-card>
            </el-col>
            <el-col :xs="24" :xl="8">
              <el-card shadow="never" class="panel-card">
                <template #header>
                  <div class="panel-header">
                    <span class="panel-title">已生效产业链图谱</span>
                    <el-button v-if="graphError" link type="primary" size="small" @click="loadInsightPanels(true)">重试</el-button>
                  </div>
                </template>
                <el-table v-if="activeGraphRows.length" :data="activeGraphRows" size="small" v-loading="graphLoading">
                  <el-table-column label="关系" min-width="150"><template #default="{ row }"><span class="mono">{{ candidateSymbol(row, 'src') }} → {{ candidateSymbol(row, 'dst') }}</span></template></el-table-column>
                  <el-table-column label="类型" width="92" align="center"><template #default="{ row }"><el-tag size="small" effect="plain" class="rel-tag">{{ relationTypeLabel(row.relationType || row.relation_type) }}</el-tag></template></el-table-column>
                  <el-table-column label="权重" width="72" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.weight, 2) }}</span></template></el-table-column>
                  <el-table-column prop="note" label="备注" min-width="100" show-overflow-tooltip />
                </el-table>
                <el-empty v-else-if="!graphLoading" :description="graphError ? `产业链图谱加载失败：${graphError}` : '暂无已生效关系'" :image-size="48">
                  <el-button v-if="graphError" size="small" type="primary" plain @click="loadInsightPanels(true)">重新加载</el-button>
                </el-empty>
              </el-card>
            </el-col>
          </el-row>
        </el-tab-pane>

        <el-tab-pane label="舆情-大盘相关性验证" name="corr">
          <div class="panel-header mb16">
            <span class="panel-sub">Pearson &amp; Spearman · t-stat 显著性检验（&alpha;=0.05，30D / 90D）</span>
            <el-button v-if="corrError" link type="primary" size="small" @click="getSentimentCorrData(true)">重试</el-button>
          </div>
          <el-table v-if="sentimentCorrRows.length" :data="sentimentCorrRows" size="small" v-loading="corrLoading">
            <el-table-column label="市场" width="80">
              <template #default="{ row }">{{ corrMarketLabel(row.market) }}</template>
            </el-table-column>
            <el-table-column label="窗口" width="75" align="center">
              <template #default="{ row }">{{ row.windowDays ?? row.window_days ?? '--' }}D</template>
            </el-table-column>
            <el-table-column label="样本日" width="80" align="center">
              <template #default="{ row }">{{ row.n ?? row.sampleCount ?? row.sample_count ?? '--' }}</template>
            </el-table-column>
            <el-table-column label="当日 Pearson" width="115" align="right">
              <template #default="{ row }">{{ fmtCorrVal(row.corrSame ?? row.corr_same, row.n ?? row.sampleCount) }}</template>
            </el-table-column>
            <el-table-column label="当日 Spearman" width="120" align="right">
              <template #default="{ row }">{{ fmtCorrVal(row.spearmanSame ?? row.spearman_same, row.n ?? row.sampleCount) }}</template>
            </el-table-column>
            <el-table-column label="当日 t-stat" width="100" align="right">
              <template #default="{ row }">{{ fmtStatVal(row.tStatSame ?? row.t_stat_same) }}</template>
            </el-table-column>
            <el-table-column label="次日 Pearson" width="115" align="right">
              <template #default="{ row }">{{ fmtCorrVal(row.corrNext ?? row.corr_next, row.n ?? row.sampleCount) }}</template>
            </el-table-column>
            <el-table-column label="次日 Spearman" width="120" align="right">
              <template #default="{ row }">{{ fmtCorrVal(row.spearmanNext ?? row.spearman_next, row.n ?? row.sampleCount) }}</template>
            </el-table-column>
            <el-table-column label="次日 t-stat" width="100" align="right">
              <template #default="{ row }">{{ fmtStatVal(row.tStatNext ?? row.t_stat_next) }}</template>
            </el-table-column>
            <el-table-column label="次日方向命中率" min-width="120" align="right">
              <template #default="{ row }">{{ fmtHitNext(row.hitNext ?? row.hit_next) }}</template>
            </el-table-column>
          </el-table>
          <el-empty v-else-if="!corrLoading" :description="corrError ? `相关性验证加载失败：${corrError}` : '暂无相关性验证数据（需积累 >= 10 个对应交易日分析样本）'" :image-size="60">
            <el-button v-if="corrError" size="small" type="primary" plain @click="getSentimentCorrData(true)">重新加载</el-button>
          </el-empty>
        </el-tab-pane>

        <el-tab-pane label="近期评级变动" name="ratings">
          <div class="panel-header mb16">
            <el-select v-model="ratingMarket" size="small" clearable placeholder="全部市场" style="width: 110px" @change="() => getRatingChangesData(true)">
              <el-option label="美股" value="US" /><el-option label="港股" value="HK" /><el-option label="A股" value="CN" />
            </el-select>
            <span class="panel-sub">最新 {{ ratingChanges.length }} 条 · 财报/重分析版本对比</span>
          </div>
          <el-table v-if="ratingChanges.length" :data="ratingChanges" size="small" v-loading="ratingsLoading">
            <el-table-column label="标的" width="100">
              <template #default="{ row }">
                <el-button link type="primary" @click="goSymbol(row.symbol, row.market)">{{ row.symbol }}</el-button>
              </template>
            </el-table-column>
            <el-table-column label="版本" width="70" align="center">
              <template #default="{ row }">v{{ row.versionNo }}</template>
            </el-table-column>
            <el-table-column label="评级变化" min-width="180">
              <template #default="{ row }">{{ row.oldRating || '--' }} &rarr; {{ row.newRating || '--' }}</template>
            </el-table-column>
            <el-table-column label="评分变化" width="140" align="right">
              <template #default="{ row }">{{ row.oldScore ?? '--' }} &rarr; {{ row.newScore ?? '--' }}</template>
            </el-table-column>
            <el-table-column label="方向" width="84" align="center">
              <template #default="{ row }">
                <el-tag size="small" :type="row.direction === 'up' ? 'danger' : row.direction === 'down' ? 'success' : 'info'" effect="plain">
                  {{ row.direction === 'up' ? '上调' : row.direction === 'down' ? '下调' : '调整' }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column prop="changeTime" label="变动时间" width="150" />
          </el-table>
          <el-empty v-else-if="!ratingsLoading" :description="ratingsError ? `评级变动加载失败：${ratingsError}` : '暂无评级变动'" :image-size="48">
            <el-button v-if="ratingsError" size="small" type="primary" plain @click="getRatingChangesData(true)">重新加载</el-button>
          </el-empty>
        </el-tab-pane>
      </el-tabs>
    </el-card>

    <el-drawer v-model="entityGraphReviewVisible" title="产业链图谱候选审核" :size="isPhone ? '92%' : '980px'" destroy-on-close>
      <el-table :data="entityGraphCandidates" size="small" v-loading="entityGraphCandidatesLoading" row-key="id">
        <el-table-column label="候选关系" min-width="210">
          <template #default="{ row }">
            <div class="candidate-edge">
              <span>{{ candidateSymbol(row, 'src') }}</span>
              <span aria-hidden="true">&rarr;</span>
              <el-tag size="small" effect="plain">{{ relationTypeLabel(row.relationType ?? row.relation_type) }}</el-tag>
              <span>{{ candidateSymbol(row, 'dst') }}</span>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="共现次数" width="90" align="right">
          <template #default="{ row }">{{ candidateMetric(row, 'cooccurrenceCount', 'cooccurrence_count') }}</template>
        </el-table-column>
        <el-table-column label="收益残差相关性" width="128" align="right">
          <template #default="{ row }">{{ candidateMetric(row, 'returnCorr', 'return_corr', 3) }}</template>
        </el-table-column>
        <el-table-column label="建议权重" width="100" align="right">
          <template #default="{ row }"><el-input-number v-model="row.reviewWeight" :min="-1" :max="1" :step="0.05" :precision="3" size="small" controls-position="right" /></template>
        </el-table-column>
        <el-table-column label="证据 / 审核备注" min-width="240">
          <template #default="{ row }">
            <div class="candidate-evidence">
              <template v-if="parseEvidenceEntries(row.evidence).length">
                <el-tag
                  v-for="(item, idx) in parseEvidenceEntries(row.evidence)"
                  :key="idx"
                  size="small"
                  :type="item.tone || 'info'"
                  effect="plain"
                  class="evidence-chip"
                >{{ item.text }}</el-tag>
              </template>
              <span v-else>暂无证据摘要</span>
            </div>
            <el-input v-model="row.reviewNote" size="small" placeholder="填写审核备注" maxlength="200" />
          </template>
        </el-table-column>
        <el-table-column label="操作" width="150" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" :loading="candidateReviewingId === row.id" :disabled="candidateReviewingId != null || !row.id" @click="reviewEntityGraphCandidate(row, 'approve')">批准入图</el-button>
            <el-button link type="danger" :loading="candidateReviewingId === row.id" :disabled="candidateReviewingId != null || !row.id" @click="reviewEntityGraphCandidate(row, 'reject')">驳回</el-button>
          </template>
        </el-table-column>
      </el-table>
      <el-empty v-if="!entityGraphCandidates.length && !entityGraphCandidatesLoading" description="暂无待审核图谱候选" :image-size="80" />
    </el-drawer>
  </div>
</template>

<script setup name="SentimentDashboard">
import { applyChartTheme } from '@/utils/echartsTheme';
import { useEChart } from '@/composables/useEChart';
import { getStats, getTrend, listAnalysis, collectNews, runAnalysis } from '@/api/sentiment';
import { getAlgoSentimentCorr, getAlgoRatingChanges, getAlgoEventClusters, getAlgoEntityGraphCandidates, reviewAlgoEntityGraphCandidate } from '@/api/market';
import { formatBeijingTime, formatBeijingTimeShort } from '@/utils/beijingTime';
import { sanitizeHttpUrl } from '@/utils/validate';
import { expandEventClusterImpacts, normalizeMarket, parseMarketSymbol, symbolKey } from '@/utils/symbolKey';
import { useIsPhone } from '@/composables/useIsPhone';
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest';
import { getAlgoEventCalibration, getAlgoEntityGraph } from '@/api/market/phase4Insights';

const { proxy } = getCurrentInstance();
const router = useRouter();

const indexStripRef = ref(null);
const isPhone = useIsPhone();

const stats = ref({});
const latest = ref({});
const trendRef = ref(null);
const { setOption: setTrendOption, dispose: disposeTrend } = useEChart(trendRef);
const collectLoading = ref(false);
const analyzeLoading = ref(false);
const rateLimitedUntil = ref(0);
const retryLeft = ref(0);
const rateLimitMessage = ref('');
const sentimentCorrRows = ref([]);
const corrLoading = ref(false);
const corrError = ref('');
const ratingChanges = ref([]);
const ratingMarket = ref('');
const ratingsLoading = ref(false);
const ratingsError = ref('');
const impactRows = ref([]);
const impactLoading = ref(false);
const impactError = ref('');
const calibrationRows = ref([]);
const calibrationLoading = ref(false);
const calibrationError = ref('');
const activeGraphRows = ref([]);
const graphLoading = ref(false);
const graphError = ref('');
const eventClusters = ref([]);
const clusterLoading = ref(false);
const clusterError = ref('');
const clusterHighRiskOnly = ref(false);
const clusterEventType = ref('');
const clusterMarket = ref('');
const analyticsTab = ref('clusters');
const tabLoaded = reactive({ clusters: false, insights: false, corr: false, ratings: false });
const clusterReq = useLatestRequest();
const insightReq = useLatestRequest();
const ratingReq = useLatestRequest();
let rawAllClustersCache = null;
const entityGraphReviewVisible = ref(false);
const entityGraphCandidates = ref([]);
const entityGraphCandidatesLoading = ref(false);
const candidateReviewingId = ref(null);
const pendingNum = ref(0);
const clusterEventOptions = [
  { value: 'earnings_beat', label: '财报超预期' }, { value: 'earnings_miss', label: '财报不及预期' },
  { value: 'guidance_up', label: '指引上调' }, { value: 'guidance_down', label: '指引下调' },
  { value: 'regulatory_probe', label: '监管调查' }, { value: 'litigation', label: '诉讼风险' },
  { value: 'delisting_risk', label: '退市风险' }, { value: 'shareholder_reduce', label: '股东减持' },
  { value: 'buyback', label: '股份回购' }, { value: 'ma', label: '并购重组' },
  { value: 'policy', label: '政策影响' }, { value: 'supply_chain', label: '供应链' },
  { value: 'rumor', label: '市场传闻' }, { value: 'general', label: '综合' }
];
let retryTimer = null;

/** 只展示可读时间，避免把整条 analysis 对象渲染成 JSON */
const latestAnalysisTime = computed(() => {
  const fromLatest = latest.value?.createTime;
  const la = stats.value?.latestAnalysis;
  const fromStats = la && typeof la === 'object' ? la.createTime : (typeof la === 'string' ? la : '');
  const raw = fromLatest || fromStats;
  if (!raw) return '';
  return formatBeijingTime(raw);
});

const markets = computed(() => [
  { key: 'us', name: '美股三大指数', direction: latest.value.usDirection, score: latest.value.usScore, reason: latest.value.usReason },
  { key: 'hk', name: '港股指数', direction: latest.value.hkDirection, score: latest.value.hkScore, reason: latest.value.hkReason },
  { key: 'a', name: 'A股指数', direction: latest.value.aDirection, score: latest.value.aScore, reason: latest.value.aReason }
]);

const riskEventList = computed(() => {
  const raw = latest.value.riskEvents;
  if (!raw) return [];
  if (Array.isArray(raw)) return raw;
  try {
    const parsed = JSON.parse(raw);
    if (Array.isArray(parsed)) return parsed.map(item => (typeof item === 'string' ? item : JSON.stringify(item)));
  } catch {
    /* 非JSON字符串，按分隔符切分 */
  }
  return String(raw).split(/[\n;；]/).map(s => s.trim()).filter(s => s);
});

/** 方向归一化：利多/bullish/up -> up; 利空/bearish/down -> down; 其他 -> flat */
function normalizeDirection(direction) {
  if (!direction) return '';
  const d = String(direction).toLowerCase();
  if (d.includes('多') || d.includes('bull') || d.includes('up') || d.includes('涨') || d.includes('positive')) return 'up';
  if (d.includes('空') || d.includes('bear') || d.includes('down') || d.includes('跌') || d.includes('negative')) return 'down';
  return 'flat';
}

/** 利多红涨、利空绿跌（中国习惯）、中性灰 */
function directionColor(direction) {
  const d = normalizeDirection(direction);
  if (d === 'up') return '#f56c6c';
  if (d === 'down') return '#67c23a';
  return '#909399';
}

function directionLabel(direction) {
  const d = normalizeDirection(direction);
  if (d === 'up') return '利多';
  if (d === 'down') return '利空';
  return direction ? '中性' : '';
}

function directionClass(direction) {
  const d = normalizeDirection(direction);
  if (d === 'up') return 'market-up';
  if (d === 'down') return 'market-down';
  return 'market-flat';
}

/** 查询统计数据 */
function getStatsData() {
  getStats().then(response => {
    const data = response.data || {};
    stats.value = data;
    // stats 自带最新分析对象时同步到 latest，避免标题时间与下方卡片不一致
    if (data.latestAnalysis && typeof data.latestAnalysis === 'object') {
      latest.value = { ...latest.value, ...data.latestAnalysis };
    }
  });
}

/** 查询最新一次分析结果 */
function getLatestAnalysis() {
  listAnalysis({ pageNum: 1, pageSize: 1, status: '0' }).then(response => {
    if (response.rows && response.rows[0]) {
      latest.value = response.rows[0];
    }
  });
}

/** 查询趋势并渲染图表 */
function getTrendData() {
  getTrend(24).then(response => {
    const list = response.data || [];
    renderTrend(list);
  });
}

function renderTrend(list) {
  if (!trendRef.value) return;
  const times = list.map(item => formatBeijingTimeShort(item.createTime));
  const option = {
    tooltip: { trigger: 'axis' },
    legend: { data: ['美股', '港股', 'A股'], top: 0 },
    grid: isPhone.value ? { left: 34, right: 10, top: 34, bottom: 24 } : { left: 40, right: 20, top: 40, bottom: 30 },
    xAxis: {
      type: 'category',
      boundaryGap: false,
      data: times,
      axisLabel: {
        hideOverlap: true,
        formatter: value => (value ? String(value).slice(5, 16) : value)
      }
    },
    yAxis: { type: 'value', name: isPhone.value ? '' : '分数' },
    series: [
      { name: '美股', type: 'line', smooth: true, showSymbol: !isPhone.value, data: list.map(item => item.usScore), itemStyle: { color: '#409eff' }, areaStyle: { opacity: 0.08 } },
      { name: '港股', type: 'line', smooth: true, showSymbol: !isPhone.value, data: list.map(item => item.hkScore), itemStyle: { color: '#e6a23c' }, areaStyle: { opacity: 0.08 } },
      { name: 'A股', type: 'line', smooth: true, showSymbol: !isPhone.value, data: list.map(item => item.aScore), itemStyle: { color: '#f56c6c' }, areaStyle: { opacity: 0.08 } }
    ]
  };
  setTrendOption(applyChartTheme(option));
}

/** 立即采集 */
function handleCollect() {
  collectLoading.value = true;
  collectNews().then((res) => {
    const d = (res && res.data) || {};
    proxy.$modal.msgSuccess((res && res.msg) || (d.accepted ? '已加入后台队列' : '采集任务已触发'));
    if (!d.accepted) refreshAll();
  }).finally(() => {
    collectLoading.value = false;
  });
}

function startRateLimitCooldown(seconds, message) {
  const wait = Math.max(15, Math.min(Number(seconds) || 60, 300));
  rateLimitedUntil.value = Date.now() + wait * 1000;
  rateLimitMessage.value = message || 'AI 分析触发限流，请稍后再试，不要连续点击';
  retryLeft.value = wait;
  if (retryTimer) clearInterval(retryTimer);
  retryTimer = setInterval(() => {
    const left = Math.ceil((rateLimitedUntil.value - Date.now()) / 1000);
    retryLeft.value = Math.max(0, left);
    if (left <= 0) {
      clearInterval(retryTimer);
      retryTimer = null;
      rateLimitedUntil.value = 0;
      rateLimitMessage.value = '';
    }
  }, 1000);
}

/** 立即分析 */
function handleAnalyze() {
  if (rateLimitedUntil.value && Date.now() < rateLimitedUntil.value) {
    return;
  }
  analyzeLoading.value = true;
  runAnalysis().then((res) => {
    const data = res.data || {};
    if (data.rateLimited || data.code === 429) {
      startRateLimitCooldown(data.retryAfter, data.message);
      return;
    }
    const msg = data.message || res.msg || '';
    if (msg.includes('限流') || msg.includes('过于频繁')) {
      startRateLimitCooldown(60, msg);
      return;
    }
    proxy.$modal.msgSuccess(res.msg || data.message || (data.accepted ? '已加入后台队列' : 'AI分析任务已触发'));
    if (!data.accepted) refreshAll();
  }).catch((err) => {
    const text = String(err && err.message ? err.message : err || '');
    if (text.includes('429') || text.includes('限流') || text.includes('过于频繁')) {
      startRateLimitCooldown(60, 'AI 分析触发限流，请稍后再试，不要连续点击');
      return;
    }
  }).finally(() => {
    analyzeLoading.value = false;
  });
}

function corrMarketLabel(mkt) {
  const norm = normalizeMarket(mkt);
  return { US: '美股', HK: '港股', CN: 'A股' }[norm] || (mkt && mkt !== '--' ? mkt : '--');
}
function fmtCorrVal(v, n) {
  if (v == null || v === '') return Number(n) >= 10 ? '不显著' : '--';
  const num = Number(v);
  return Number.isFinite(num) ? num.toFixed(3) : '--';
}
function fmtStatVal(v) {
  if (v == null || v === '') return '--';
  const num = Number(v);
  return Number.isFinite(num) ? num.toFixed(2) : '--';
}
function fmtHitNext(v) {
  if (v == null || v === '') return '--';
  const num = Number(v);
  if (!Number.isFinite(num)) return '--';
  return `${num.toFixed(1)}%`;
}
async function getSentimentCorrData(force = false) {
  if (tabLoaded.corr && !force) return;
  corrLoading.value = true;
  corrError.value = '';
  try {
    const res = await getAlgoSentimentCorr();
    const raw = res?.data;
    sentimentCorrRows.value = Array.isArray(raw) ? raw : (raw?.items || raw?.rows || []);
    tabLoaded.corr = true;
  } catch (err) {
    sentimentCorrRows.value = [];
    if (!isCanceledError(err)) corrError.value = err?.message || '接口请求失败';
  } finally {
    corrLoading.value = false;
  }
}

async function getRatingChangesData(force = false) {
  if (tabLoaded.ratings && !force) return;
  const { isLatest } = ratingReq.next();
  ratingsLoading.value = true;
  ratingsError.value = '';
  try {
    const res = await getAlgoRatingChanges(ratingMarket.value ? { market: ratingMarket.value } : {});
    if (!isLatest()) return;
    const rows = Array.isArray(res?.data) ? res.data : (res?.data?.items || res?.data?.rows || []);
    ratingChanges.value = rows.slice(0, 20);
    tabLoaded.ratings = true;
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return;
    ratingChanges.value = [];
    ratingsError.value = err?.message || '接口请求失败';
  } finally {
    if (isLatest()) ratingsLoading.value = false;
  }
}

function clusterEventLabel(t) {
  const m = {
    earnings_beat: '财报超预期', earnings_miss: '财报不及预期', guidance_up: '指引上调',
    guidance_down: '指引下调', regulatory_probe: '监管调查', litigation: '诉讼风险',
    delisting_risk: '退市风险', shareholder_reduce: '股东减持', buyback: '股份回购',
    ma: '并购重组', policy: '政策影响', supply_chain: '供应链', rumor: '市场传闻', general: '综合'
  };
  return m[t] || (t || '综合');
}

function fmtSignedNum(v) {
  if (v == null || v === '' || Number.isNaN(Number(v))) return '--';
  const n = Number(v);
  return (n > 0 ? '+' : '') + n.toFixed(2);
}

function fmtFixed(value, digits = 2) {
  if (value == null || value === '' || !Number.isFinite(Number(value))) return '--';
  return Number(value).toFixed(digits);
}

function fmtSignedFixed(value, digits = 3) {
  if (value == null || value === '' || !Number.isFinite(Number(value))) return '--';
  const n = Number(value);
  return `${n > 0 ? '+' : ''}${n.toFixed(digits)}`;
}

function fmtMetric(value) {
  return value == null || value === '' || !Number.isFinite(Number(value)) ? '--' : Number(value).toFixed(2);
}

function salienceLabel(value) {
  const labels = { primary: '显著 核心', secondary: '显著 关联', incidental: '显著 提及' };
  if (typeof value === 'string' && labels[value]) return labels[value];
  return value == null || value === '' ? '' : `显著 ${fmtMetric(value)}`;
}

function parseEvidenceEntries(value) {
  if (!value) return [];
  let parsed = value;
  if (typeof parsed === 'string') {
    const trimmed = parsed.trim();
    if (!trimmed) return [];
    if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
      try {
        parsed = JSON.parse(trimmed);
      } catch {
        return [{ text: trimmed, tone: 'info' }];
      }
    } else {
      return [{ text: trimmed, tone: 'info' }];
    }
  }
  if (Array.isArray(parsed)) {
    return parsed
      .map(item => {
        if (typeof item === 'string') return { text: item.trim(), tone: 'info' };
        if (item && typeof item === 'object') {
          const title = item.title || item.headline || item.summary || item.reason || item.url;
          if (title) return { text: String(title), tone: 'info' };
        }
        return null;
      })
      .filter(entry => entry && entry.text)
      .slice(0, 5);
  }
  if (parsed && typeof parsed === 'object') {
    const entries = [];
    const keyMap = {
      lookback_days: v => ({ text: `回看 ${v} 天`, tone: 'info' }),
      lookbackDays: v => ({ text: `回看 ${v} 天`, tone: 'info' }),
      return_corr: v => (Number.isFinite(Number(v)) ? { text: `收益相关 ${Number(v).toFixed(3)}`, tone: Math.abs(Number(v)) >= 0.3 ? 'primary' : 'info' } : null),
      returnCorr: v => (Number.isFinite(Number(v)) ? { text: `收益相关 ${Number(v).toFixed(3)}`, tone: Math.abs(Number(v)) >= 0.3 ? 'primary' : 'info' } : null),
      paired_n: v => ({ text: `配对样本 ${v}`, tone: 'info' }),
      pairedN: v => ({ text: `配对样本 ${v}`, tone: 'info' }),
      two_tailed_significant: v => ({ text: v ? '双尾显著' : '未达显著', tone: v ? 'success' : 'warning' }),
      twoTailedSignificant: v => ({ text: v ? '双尾显著' : '未达显著', tone: v ? 'success' : 'warning' }),
      cooccurrence_count: v => ({ text: `共现 ${v} 次`, tone: 'info' }),
      cooccurrenceCount: v => ({ text: `共现 ${v} 次`, tone: 'info' }),
      p_value: v => (Number.isFinite(Number(v)) ? { text: `p=${Number(v).toFixed(4)}`, tone: 'info' } : null),
      pValue: v => (Number.isFinite(Number(v)) ? { text: `p=${Number(v).toFixed(4)}`, tone: 'info' } : null),
      t_stat: v => (Number.isFinite(Number(v)) ? { text: `t=${Number(v).toFixed(2)}`, tone: 'info' } : null),
      tStat: v => (Number.isFinite(Number(v)) ? { text: `t=${Number(v).toFixed(2)}`, tone: 'info' } : null),
      source: v => ({ text: `来源 ${v}`, tone: 'info' })
    };
    for (const [k, v] of Object.entries(parsed)) {
      if (v == null || v === '') continue;
      if (keyMap[k]) {
        const mapped = keyMap[k](v);
        if (mapped) entries.push(mapped);
      } else if (typeof v === 'boolean') {
        entries.push({ text: `${k}：${v ? '是' : '否'}`, tone: 'info' });
      } else if (typeof v === 'number') {
        entries.push({ text: `${k}：${Number.isInteger(v) ? v : v.toFixed(3)}`, tone: 'info' });
      } else if (typeof v === 'string') {
        entries.push({ text: `${k}：${v}`, tone: 'info' });
      }
    }
    return entries;
  }
  return [];
}

function entityAnchorLabel(anchor) {
  if (typeof anchor === 'string') return anchor;
  if (!anchor || typeof anchor !== 'object') return '';
  return anchor.label || anchor.name || [anchor.market, anchor.symbol].filter(Boolean).join(':') || anchor.entity || '';
}

function candidateSymbol(row, side) {
  const market = row?.[`${side}Market`] ?? row?.[`${side}_market`] ?? '';
  const symbol = row?.[`${side}Symbol`] ?? row?.[`${side}_symbol`] ?? '';
  return `${market || '--'}:${symbol || '--'}`;
}

function relationTypeLabel(value) {
  const key = String(value || '').trim().toLowerCase();
  const map = {
    upstream: '上游',
    downstream: '下游',
    competitor: '竞争对手',
    supply_chain: '供应链',
    supplier: '供应商',
    customer: '客户',
    peer: '同行',
    partner: '合作',
    parent: '母公司',
    subsidiary: '子公司',
    index: '指数联动',
    sector: '同板块',
    macro: '宏观关联',
    related: '关联',
    dual_listing: '两地上市',
    cross_listing: '跨地上市'
  };
  return map[key] || value || '--';
}

function candidateMetric(row, camelKey, snakeKey, digits) {
  const value = row?.[camelKey] ?? row?.[snakeKey];
  if (value == null || value === '') return '--';
  return digits == null || Number.isNaN(Number(value)) ? value : Number(value).toFixed(digits);
}

async function loadEntityGraphCandidates() {
  if (entityGraphCandidatesLoading.value) return;
  entityGraphCandidatesLoading.value = true;
  try {
    const res = await getAlgoEntityGraphCandidates({ status: 'pending', limit: 50 });
    const payload = res?.data;
    const rows = Array.isArray(payload)
      ? payload
      : (payload?.rows || payload?.items || payload?.candidates || payload?.records || res?.rows || []);
    entityGraphCandidates.value = Array.isArray(rows) ? rows : [];
    entityGraphCandidates.value.forEach(row => {
      if (row.reviewWeight == null) row.reviewWeight = Number(row.weight ?? row.suggestedWeight ?? row.suggested_weight ?? 0);
      if (row.reviewNote == null) row.reviewNote = '';
    });
    const count = payload?.pendingNum ?? payload?.pending_num ?? payload?.total ?? res?.pendingNum ?? res?.total;
    pendingNum.value = count == null ? entityGraphCandidates.value.length : Number(count) || 0;
  } catch {
    entityGraphCandidates.value = [];
    pendingNum.value = 0;
  } finally {
    entityGraphCandidatesLoading.value = false;
  }
}

function openEntityGraphReview() {
  entityGraphReviewVisible.value = true;
  loadEntityGraphCandidates();
}

async function reviewEntityGraphCandidate(row, action) {
  if (!row?.id || candidateReviewingId.value != null) return;
  candidateReviewingId.value = row.id;
  try {
    const weight = Number(row.reviewWeight ?? row.suggestedWeight ?? row.suggested_weight ?? 0)
    if (action === 'approve' && (!Number.isFinite(weight) || weight === 0 || weight < -1 || weight > 1)) { proxy.$modal.msgWarning('审批权重必须在 -1 到 1 之间且不能为 0'); return }
    await reviewAlgoEntityGraphCandidate({ id: row.id, action, weight, note: String(row.reviewNote || '').trim() });
    proxy.$modal.msgSuccess(action === 'approve' ? '已批准入图' : '已驳回候选');
    await loadEntityGraphCandidates();
  } catch (err) {
    const status = err?.response?.status ?? err?.status;
    if (status === 404 || String(err?.message || '').includes('404')) {
      entityGraphCandidates.value = [];
      pendingNum.value = 0;
    } else {
      proxy.$modal.msgError(err?.message || '审核失败，请稍后重试');
    }
  } finally {
    candidateReviewingId.value = null;
  }
}

function buildImpactLeaderboard(clusters) {
  const expanded = expandEventClusterImpacts(clusters);
  expanded.sort((a, b) => Number(b.burstZscore || 0) - Number(a.burstZscore || 0));
  const seen = new Set();
  const deduped = [];
  for (const row of expanded) {
    if (!row.symbol || row.symbol === '--' || !row.market || row.market === '--') continue;
    const k = symbolKey(row.market, row.symbol);
    if (seen.has(k)) continue;
    seen.add(k);
    deduped.push(row);
    if (deduped.length >= 20) break;
  }
  return deduped;
}

async function getEventClustersData() {
  const { isLatest } = clusterReq.next();
  clusterLoading.value = true;
  clusterError.value = '';
  try {
    const unfiltered = !clusterEventType.value && !clusterMarket.value && !clusterHighRiskOnly.value;
    const params = { limit: unfiltered ? 50 : 20 };
    if (clusterEventType.value) params.eventType = clusterEventType.value;
    if (clusterMarket.value) params.market = clusterMarket.value;
    if (clusterHighRiskOnly.value) params.highRiskOnly = 1;
    const res = await getAlgoEventClusters(params);
    if (!isLatest()) return;
    const list = Array.isArray(res?.data?.items) ? res.data.items : Array.isArray(res?.data) ? res.data : [];
    eventClusters.value = list;
    tabLoaded.clusters = true;
    if (unfiltered) {
      rawAllClustersCache = list;
      impactRows.value = buildImpactLeaderboard(list);
    }
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return;
    eventClusters.value = [];
    clusterError.value = err?.message || '接口请求失败';
  } finally {
    if (isLatest()) clusterLoading.value = false;
  }
}

async function loadInsightPanels(force = false) {
  if (tabLoaded.insights && !force) return;
  const { signal, isLatest } = insightReq.next();
  const opts = { signal, silent: true };
  impactLoading.value = true;
  calibrationLoading.value = true;
  graphLoading.value = true;
  impactError.value = '';
  calibrationError.value = '';
  graphError.value = '';

  const rowsOf = value => {
    const d = value?.data;
    return Array.isArray(d) ? d : (d?.items || d?.rows || d?.records || d?.rankings || d?.edges || []);
  };
  const impactPromise = (!force && Array.isArray(rawAllClustersCache) && rawAllClustersCache.length)
    ? Promise.resolve({ data: rawAllClustersCache })
    : getAlgoEventClusters({ limit: 50 });

  const [impact, calibration, graph] = await Promise.allSettled([
    impactPromise,
    getAlgoEventCalibration({ limit: 50 }, opts),
    getAlgoEntityGraph({ enabledOnly: 1, limit: 100 }, opts)
  ]);
  if (!isLatest()) return;

  if (impact.status === 'fulfilled') {
    const raw = rowsOf(impact.value);
    rawAllClustersCache = raw;
    impactRows.value = buildImpactLeaderboard(raw);
  } else if (!isCanceledError(impact.reason)) {
    impactRows.value = [];
    impactError.value = impact.reason?.message || '接口请求失败';
  }

  if (calibration.status === 'fulfilled') {
    calibrationRows.value = rowsOf(calibration.value);
  } else if (!isCanceledError(calibration.reason)) {
    calibrationRows.value = [];
    calibrationError.value = calibration.reason?.message || '接口请求失败';
  }

  if (graph.status === 'fulfilled') {
    activeGraphRows.value = rowsOf(graph.value);
  } else if (!isCanceledError(graph.reason)) {
    activeGraphRows.value = [];
    graphError.value = graph.reason?.message || '接口请求失败';
  }

  tabLoaded.insights = !impactError.value && !calibrationError.value && !graphError.value;
  impactLoading.value = false;
  calibrationLoading.value = false;
  graphLoading.value = false;
}

function onAnalyticsTabChange(tabName) {
  if (tabName === 'clusters' && !tabLoaded.clusters) getEventClustersData();
  else if (tabName === 'insights' && !tabLoaded.insights) loadInsightPanels();
  else if (tabName === 'corr' && !tabLoaded.corr) getSentimentCorrData();
  else if (tabName === 'ratings' && !tabLoaded.ratings) getRatingChangesData();
}

function goSymbol(sym, mkt = 'US') {
  const parsed = parseMarketSymbol(sym, mkt);
  if (!parsed.symbol) return;
  const resolvedMarket = parsed.market || normalizeMarket(mkt) || 'US';
  router.push({ path: '/market/symbol', query: { symbol: parsed.symbol, market: resolvedMarket } });
}

/** 刷新全部核心数据 + 当前激活的分析 Tab */
function refreshAll() {
  rawAllClustersCache = null;
  getStatsData();
  getLatestAnalysis();
  getTrendData();
  loadEntityGraphCandidates();
  if (analyticsTab.value === 'clusters') getEventClustersData();
  else if (analyticsTab.value === 'insights') loadInsightPanels(true);
  else if (analyticsTab.value === 'corr') getSentimentCorrData(true);
  else if (analyticsTab.value === 'ratings') getRatingChangesData(true);
  indexStripRef.value && indexStripRef.value.loadQuotes();
}

onMounted(() => {
  refreshAll();
});

// 跨越手机断点时按新布局重绘趋势图
watch(isPhone, () => getTrendData());

onBeforeUnmount(() => {
  clusterReq.cancel();
  insightReq.cancel();
  ratingReq.cancel();
  if (retryTimer) {
    clearInterval(retryTimer);
    retryTimer = null;
  }
  disposeTrend();
});
</script>

<style lang="scss" scoped>
@use "@/assets/styles/mobile-mixins.scss" as m;
.sentiment-dashboard {
  .candidate-evidence { display: flex; flex-wrap: wrap; gap: 4px; margin-bottom: 6px; color: var(--el-text-color-secondary); font-size: 12px; }
  .evidence-chip { max-width: 100%; }
  .rel-tag { white-space: nowrap; }
  .mono { font-family: 'SF Mono', Menlo, Consolas, monospace; font-variant-numeric: tabular-nums; }
  .mb16 {
    margin-bottom: 16px;
  }
  .dash-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 16px;
    flex-wrap: wrap;
    gap: 8px;
    .title-text {
      font-size: 20px;
      font-weight: 700;
      color: var(--text-emphasis, #303133);
    }
    .title-sub {
      margin-left: 12px;
      font-size: 13px;
      color: #909399;
    }
  }
  .stat-card {
    display: flex;
    align-items: center;
    border-radius: 14px;
    padding: 20px 24px;
    color: #fff;
    margin-bottom: 8px;
    box-shadow: 0 4px 14px rgba(0, 0, 0, 0.08);
    .stat-icon {
      width: 52px;
      height: 52px;
      border-radius: 12px;
      background: rgba(255, 255, 255, 0.22);
      display: flex;
      align-items: center;
      justify-content: center;
      font-size: 26px;
      margin-right: 16px;
    }
    .stat-label {
      font-size: 13px;
      opacity: 0.9;
    }
    .stat-value {
      font-size: 32px;
      font-weight: 700;
      line-height: 1.2;
    }
  }
  .stat-blue {
    background: linear-gradient(135deg, #409eff 0%, #2d6cdf 100%);
  }
  .stat-purple {
    background: linear-gradient(135deg, #9254de 0%, #6a3fd0 100%);
  }
  .stat-orange {
    background: linear-gradient(135deg, #f0a020 0%, #e0701a 100%);
  }
  .market-card {
    background: var(--surface-card, #fff);
    border-radius: 14px;
    padding: 18px 20px;
    margin-bottom: 8px;
    border: 1px solid var(--border-soft, #ebeef5);
    border-top: 4px solid #909399;
    box-shadow: 0 2px 10px rgba(0, 0, 0, 0.04);
    min-height: 150px;
    &.market-up {
      border-top-color: #f56c6c;
      background: linear-gradient(180deg, rgba(245, 108, 108, 0.12) 0%, var(--surface-card, #fff) 55%);
    }
    &.market-down {
      border-top-color: #67c23a;
      background: linear-gradient(180deg, rgba(103, 194, 58, 0.12) 0%, var(--surface-card, #fff) 55%);
    }
    .market-head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      .market-name {
        font-size: 15px;
        font-weight: 600;
        color: var(--text-emphasis, #303133);
      }
      .direction-tag {
        border: none;
        color: #fff;
      }
    }
    .market-score {
      font-size: 36px;
      font-weight: 700;
      margin: 8px 0 4px;
      .score-unit {
        font-size: 14px;
        font-weight: 400;
        color: #909399;
      }
    }
    .market-reason {
      font-size: 13px;
      color: var(--text-secondary, #606266);
      line-height: 1.6;
      display: -webkit-box;
      -webkit-line-clamp: 2;
      -webkit-box-orient: vertical;
      overflow: hidden;
    }
  }
  .panel-card {
    border-radius: 14px;
    .panel-header {
      display: flex;
      align-items: baseline;
      justify-content: space-between;
    }
    .panel-title {
      font-size: 15px;
      font-weight: 600;
      color: var(--text-emphasis, #303133);
    }
    .panel-sub {
      font-size: 12px;
      color: #909399;
    }
  }
  .trend-chart {
    width: 100%;
    height: 340px;
  }
  .summary-text {
    font-size: 14px;
    color: var(--text-emphasis, #303133);
    line-height: 1.9;
    white-space: pre-wrap;
    min-height: 120px;
  }
  .risk-item {
    display: flex;
    align-items: flex-start;
    gap: 8px;
    padding: 8px 10px;
    border-radius: 8px;
    background: #fdf6ec;
    color: #b88230;
    font-size: 13px;
    line-height: 1.6;
    margin-bottom: 8px;
    .risk-icon {
      margin-top: 3px;
      color: #e6a23c;
      flex-shrink: 0;
    }
  }
  .cluster-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 8px;
  }
  .cluster-toolbar {
    display: flex;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
  }
  .cluster-title-row {
    line-height: 1.45;
    font-weight: 500;
  }
  .cluster-link {
    color: var(--el-color-primary);
    text-decoration: none;
    &:hover {
      text-decoration: underline;
    }
  }
  .cluster-meta {
    margin-top: 2px;
    font-size: 12px;
    color: #909399;
  }
  .cluster-anchors {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    margin-top: 5px;
  }
  .summary-tag { margin-left: 6px; vertical-align: middle; }
  .candidate-edge {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 6px;
  }
  .impact-list {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 10px;
    align-items: center;
  }
  .impact-chip {
    display: inline-flex;
    align-items: center;
    gap: 3px;
  }
  .impact-score {
    font-size: 12px;
    color: #606266;
  }
}

@include m.phone {
  .sentiment-dashboard {
    .mb16 { margin-bottom: 10px; }
    .dash-header {
      flex-direction: column;
      align-items: stretch;
      margin-bottom: 10px;
      .dash-title { display: flex; flex-direction: column; gap: 2px; }
      .title-text { font-size: 18px; }
      .title-sub { margin-left: 0; font-size: 12px; }
    }
    .dash-actions {
      display: grid;
      grid-template-columns: 1fr 1fr auto;
      gap: 8px;
      .el-button { margin-left: 0; min-height: 36px; }
    }
    :deep(.el-row) { margin-left: -4px !important; margin-right: -4px !important; }
    :deep(.el-row > .el-col) { padding-left: 4px !important; padding-right: 4px !important; }
    .stat-card {
      flex-direction: column;
      align-items: flex-start;
      padding: 10px 12px;
      border-radius: 12px;
      margin-bottom: 0;
      box-shadow: none;
      .stat-icon { display: none; }
      .stat-label { font-size: 12px; }
      .stat-value { font-size: 20px; font-variant-numeric: tabular-nums; }
    }
    .market-card {
      min-height: 0;
      padding: 12px 14px;
      border-radius: 12px;
      box-shadow: none;
      .market-head .market-name { font-size: 14px; }
      .market-score { font-size: 28px; margin: 4px 0 2px; }
      .market-reason { -webkit-line-clamp: 3; }
    }
    .panel-card { border-radius: 12px; }
    .trend-chart { height: 240px; }
    .summary-text { min-height: 0; line-height: 1.75; }
    > .el-row:last-child .panel-card { margin-bottom: 10px; }
  }
}
</style>
