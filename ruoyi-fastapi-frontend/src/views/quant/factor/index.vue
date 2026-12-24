<template>
  <div class="app-container quant-factor">
    <el-row :gutter="16">
      <!-- 因子族体系 -->
      <el-col :xs="24" :md="10">
        <el-card shadow="never" class="panel-card" v-loading="schemaLoading">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">多因子族体系</span>
              <span class="panel-sub">{{ factorFamilies.length }} 个因子族</span>
            </div>
          </template>
          <el-collapse v-model="activeFamilies">
            <el-collapse-item v-for="(fam, idx) in factorFamilies" :key="fam.key || idx" :name="String(fam.key || idx)">
              <template #title>
                <span class="fam-title">
                  <el-tag :color="famColor(idx)" effect="dark" style="border:none;color:#fff;margin-right:8px">{{ idx + 1 }}</el-tag>
                  {{ fam.name || fam.label }}
                </span>
              </template>
              <div class="fam-desc" v-if="fam.desc || fam.description">{{ fam.desc || fam.description }}</div>
              <div class="fam-factors">
                <el-tag v-for="(f, i) in normalizeFactors(fam)" :key="i" class="factor-chip" effect="plain">{{ f }}</el-tag>
              </div>
            </el-collapse-item>
          </el-collapse>
          <el-empty v-if="factorFamilies.length === 0 && !schemaLoading" description="暂无因子定义" :image-size="70" />
        </el-card>
      </el-col>

      <!-- 因子计算 -->
      <el-col :xs="24" :md="14">
        <el-card shadow="never" class="panel-card">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">因子计算与打分</span>
            </div>
          </template>
          <div class="compute-bar">
            <el-select v-model="selectedSymbol" placeholder="选择标的" filterable style="width: 240px" @change="onSymbolChange">
              <el-option v-for="it in instruments" :key="it.symbol + it.market" :label="`${it.name} (${it.symbol})`" :value="it.symbol + '|' + it.market" />
            </el-select>
            <el-button type="primary" icon="MagicStick" :loading="computeLoading" :disabled="!selectedSymbol" @click="handleCompute" v-hasPermi="['quant:factor:compute']">计算因子</el-button>
            <el-button :loading="scanLoading" @click="handleScan" v-hasPermi="['quant:strategy:run']">全市场日扫</el-button>
            <el-button icon="Download" @click="handleExport" v-hasPermi="['quant:factor:list']">导出快照</el-button>
          </div>
          <div v-if="snapshotHint" class="snap-hint">{{ snapshotHint }}</div>

          <div v-if="computeResult">
            <el-alert v-if="computeResult.prunedFactors?.length" type="warning" show-icon :closable="false" class="pruned-alert" :title="`本次计算淘汰因子：${computeResult.prunedFactors.join('、')}`" />
            <div class="score-banner">
              <div class="score-label">综合打分</div>
              <div class="score-num" :style="{ color: scoreColor(totalScore) }">{{ totalScore }}</div>
              <div class="score-tag">
                <el-tag :color="scoreColor(totalScore)" effect="dark" style="border:none;color:#fff">{{ scoreLevel(totalScore) }}</el-tag>
              </div>
            </div>
            <div ref="radarRef" class="radar-chart"></div>
            <el-table :data="factorRows" style="width: 100%" size="small" max-height="300">
              <el-table-column label="因子族" prop="name" />
              <el-table-column label="族得分 (-50~+50)" prop="score" width="150" align="center">
                <template #default="scope">
                  <span :style="{ color: familyScoreColor(scope.row.score), fontWeight: 600 }">{{ formatValue(scope.row.score) }}</span>
                </template>
              </el-table-column>
              <el-table-column label="强弱" width="90" align="center">
                <template #default="scope">
                  <el-tag size="small" :color="familyScoreColor(scope.row.score)" effect="dark" style="border:none;color:#fff">{{ familyScoreLevel(scope.row.score) }}</el-tag>
                </template>
              </el-table-column>
            </el-table>
            <div v-if="alphaRows.length" class="alpha-block">
              <div class="alpha-title">
                高阶因子
                <el-tag size="small" effect="plain">Alpha101 {{ alpha101Count }}</el-tag>
                <el-tag size="small" effect="plain">Alpha158 {{ alpha158Count }}</el-tag>
              </div>
              <el-table :data="alphaRows" size="small" max-height="240">
                <el-table-column prop="key" label="因子" min-width="120" />
                <el-table-column label="值" width="140" align="right">
                  <template #default="scope">{{ formatValue(scope.row.value) }}</template>
                </el-table-column>
              </el-table>
              <div v-if="alphaCsRows.length" class="alpha-title" style="margin-top:12px">
                截面 rank
                <el-tag size="small" effect="plain">Alpha101 CS {{ alphaCsRows.length }}</el-tag>
              </div>
              <el-table v-if="alphaCsRows.length" :data="alphaCsRows" size="small" max-height="200">
                <el-table-column prop="key" label="因子" min-width="120" />
                <el-table-column label="百分位" width="140" align="right">
                  <template #default="scope">{{ formatValue(scope.row.value) }}</template>
                </el-table-column>
              </el-table>
            </div>
          </div>
          <el-empty v-else description="选择标的后计算因子" :image-size="80" />
        </el-card>
      </el-col>
    </el-row>

    <el-card shadow="never" class="panel-card qc-card">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">因子质检（Alphalens 风格）</span>
          <div class="qc-actions">
            <span class="panel-sub">{{ qcHint || '截面 Spearman IC / IR / 五分位收益' }}</span>
            <el-select v-model="qcFamilyFilter" size="small" clearable placeholder="全部分组" style="width: 112px">
              <el-option v-for="opt in qcFamilyFilterOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
            </el-select>
            <el-select v-model="qcStatusFilter" size="small" clearable placeholder="全部状态" style="width: 105px">
              <el-option label="活跃保留" value="active" />
              <el-option label="信号衰减" value="decayed" />
              <el-option label="已淘汰" value="pruned" />
              <el-option label="样本不足" value="insufficient" />
            </el-select>
            <el-select v-model="qcHorizon" size="small" style="width: 92px" @change="loadQc">
              <el-option v-for="h in [1, 5, 10]" :key="h" :label="`${h}D`" :value="h" />
            </el-select>
            <el-select v-model="qcMarket" size="small" style="width: 90px" @change="loadQc">
              <el-option label="美股" value="US" />
              <el-option label="港股" value="HK" />
              <el-option label="A股" value="CN" />
            </el-select>
            <el-button type="primary" plain :loading="qcLoading" @click="handleQc" v-hasPermi="['quant:factor:compute']">运行质检</el-button>
          </div>
        </div>
      </template>
      <div v-if="horizonQcRows.length" class="qc-summary-bar">
        <el-tag size="small" type="success" effect="plain">活跃 {{ horizonQcSummary.activeCount }}</el-tag>
        <el-tag size="small" type="warning" effect="plain">衰减 {{ horizonQcSummary.decayedCount }}</el-tag>
        <el-tag size="small" type="danger" effect="plain">已淘汰 {{ horizonQcSummary.prunedCount }}</el-tag>
        <el-tag size="small" type="info" effect="plain">样本不足 {{ horizonQcSummary.insufficientCount }}</el-tag>
        <span v-if="horizonQcSummary.prunedKeys.length" class="panel-sub">
          已自动剔除：{{ horizonQcSummary.prunedKeys.join('、') }}
        </span>
      </div>
      <div v-if="hasValidQcTrend" ref="qcTrendRef" class="qc-trend-chart"></div>
      <el-table :data="filteredQcRows" size="small" v-loading="qcLoading" @row-click="openQcDetail" row-class-name="qc-click-row">
        <el-table-column prop="factorLabel" label="因子" min-width="140" />
        <el-table-column label="分组" width="118" align="center">
          <template #default="scope">
            <el-tag size="small" :type="qcFamilyTagType(scope.row.family)" effect="plain">{{ qcFamilyLabel(scope.row.family) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="horizon" label="周期" width="70" align="center">
          <template #default="scope">{{ scope.row.horizon }}D</template>
        </el-table-column>
        <el-table-column label="IC" width="90" align="right">
          <template #default="scope">
            <span :class="{ 'qc-sig': isSignificantFactor(scope.row) }">{{ formatValue(scope.row.icMean) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="滚动IC" width="90" align="right">
          <template #default="scope">{{ formatValue(scope.row.rollingIcMean) }}</template>
        </el-table-column>
        <el-table-column label="IR" width="90" align="right">
          <template #default="scope">{{ formatValue(scope.row.ir) }}</template>
        </el-table-column>
        <el-table-column label="t-stat" width="85" align="right">
          <template #default="scope">
            <span :class="{ 'qc-sig': isSignificantFactor(scope.row) }">{{ formatValue(scope.row.tStat) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="p值" width="85" align="right">
          <template #default="scope">{{ formatValue(scope.row.pValue) }}</template>
        </el-table-column>
        <el-table-column label="IC>0占比" width="100" align="right">
          <template #default="scope">{{ formatPct(scope.row.icPositiveRatio) }}</template>
        </el-table-column>
        <el-table-column label="换手率" width="90" align="right">
          <template #default="scope">{{ formatPct(scope.row.turnover) }}</template>
        </el-table-column>
        <el-table-column label="权重乘子" width="90" align="right">
          <template #default="scope">{{ formatWeightMult(scope.row.weightMult) }}</template>
        </el-table-column>
        <el-table-column label="状态" width="96" align="center">
          <template #default="scope">
            <el-tooltip :content="qcStatusTooltip(scope.row)" placement="top">
              <el-tag size="small" :type="qcStatusTagType(scope.row.qcStatus)" effect="dark">{{ qcStatusLabel(scope.row.qcStatus) }}</el-tag>
            </el-tooltip>
          </template>
        </el-table-column>
        <el-table-column label="Q1" width="80" align="right">
          <template #default="scope">{{ formatValue(scope.row.quantiles && scope.row.quantiles.q1) }}</template>
        </el-table-column>
        <el-table-column label="Q5" width="80" align="right">
          <template #default="scope">{{ formatValue(scope.row.quantiles && scope.row.quantiles.q5) }}</template>
        </el-table-column>
        <el-table-column label="多空价差" width="90" align="right">
          <template #default="scope">{{ formatValue(scope.row.spread) }}</template>
        </el-table-column>
        <el-table-column prop="sampleDates" label="样本日" width="80" align="center" />
      </el-table>
      <el-empty v-if="!filteredQcRows.length && !qcLoading" description="暂无符合条件的因子质检记录，请点击右上角生成 IC/IR 报告" :image-size="70" />
    </el-card>
    <el-dialog v-model="qcDetailVisible" :title="qcDetail?.factorLabel || qcDetail?.factorKey || '因子质检详情'" width="min(760px, 94vw)">
      <div ref="qcDetailChartRef" class="qc-detail-chart"></div>
      <el-table :data="qcDetailHistory" size="small" max-height="260">
        <el-table-column prop="date" label="日期" width="120" />
        <el-table-column :label="`RankIC(${qcHorizon}D)`" width="120" align="right">
          <template #default="{ row }">{{ formatValue(row.rankIc) }}</template>
        </el-table-column>
        <el-table-column label="剪枝状态" min-width="140" align="center">
          <template #default="{ row }">
            <el-tag v-if="row.status && row.status !== '--'" size="small" :type="qcStatusTagType(row.status)" effect="dark">{{ qcStatusLabel(row.status) }}</el-tag>
            <span v-else>--</span>
          </template>
        </el-table-column>
        <el-table-column label="权重乘子" width="110" align="right">
          <template #default="{ row }">{{ formatDetailWeightMult(row.weightMult) }}</template>
        </el-table-column>
      </el-table>
    </el-dialog>
  </div>
</template>

<script setup name="QuantFactor">
import { useEChart } from '@/composables/useEChart';
import { useLatestRequest } from '@/composables/useLatestRequest';
import { getFactorSchema, computeFactor, listFactorSnapshots, exportFactorSnapshots, runDailyFactorScan, getReadmodelOverview, getFactorQc, getFactorQcHistory, runFactorQc } from '@/api/quant';
import { listInstrument } from '@/api/market';
import { getFactorQcHistoryByKey } from '@/api/market/phase4Insights';

const { proxy } = getCurrentInstance();

const FAM_COLORS = ['#6366f1', '#409eff', '#13c2c2', '#f0a020', '#9254de', '#f56c6c', '#67c23a'];

const factorFamilies = ref([]);
const schemaLoading = ref(false);
const activeFamilies = ref([]);
const instruments = ref([]);
const selectedSymbol = ref('');
const computeResult = ref(null);
const computeLoading = ref(false);
const scanLoading = ref(false);
const snapshotHint = ref('');
const qcRows = ref([]);
const qcMarket = ref('US');
const qcHorizon = ref(5);
const qcHint = ref('');
const qcLoading = ref(false);
const qcFamilyFilter = ref('');
const qcStatusFilter = ref('');
const qcSummary = ref({ activeCount: 0, decayedCount: 0, prunedCount: 0, insufficientCount: 0, prunedKeys: [] });
const qcTrends = ref({ dates: [], series: [] });

const radarRef = ref(null);
const { setOption: setRadarOption, dispose: disposeRadar } = useEChart(radarRef);
const qcTrendRef = ref(null);
const { setOption: setQcTrendOption, dispose: disposeQcTrend } = useEChart(qcTrendRef);
const qcDetailVisible = ref(false);
const qcDetail = ref(null);
const qcDetailHistory = ref([]);
const qcDetailChartRef = ref(null);
const { setOption: setQcDetailOption, dispose: disposeQcDetail } = useEChart(qcDetailChartRef);
const qcReq = useLatestRequest();

function famColor(idx) { return FAM_COLORS[idx % FAM_COLORS.length]; }

/** 归一化因子列表 */
function normalizeFactors(fam) {
  const raw = fam.inputs || fam.factors || fam.items || fam.metrics || [];
  if (Array.isArray(raw)) {
    return raw.map(f => (typeof f === 'string' ? f : (f.name || f.label || JSON.stringify(f))));
  }
  return [];
}

/** 因子行（表格 + 雷达）——对齐后端 data.score(各族分) + data.metrics(因子值) */
const FAMILY_LABELS = {
  trend: '趋势因子', priceAction: '价型因子', momentum: '动量因子', breakout: '突破因子',
  volumeFlow: '量能资金', reversion: '回归因子', volatility: '波动因子', liquidity: '流动性',
  fundamental: '基本面/评级', sentiment: '舆情/预期差', sectorFlow: '板块资金异动',
};
const QC_FAMILY_LABELS = {
  composite: '综合评分',
  family: '核心因子族',
  multiSource: '多源因子族',
  momentum: '动量',
  reversion: '反转',
  trend: '趋势',
  volumeFlow: '量能',
  volatility: '波动',
  liquidity: '流动性',
  breakout: '突破',
  priceAction: '价型',
  alpha101Cs: 'Alpha101截面',
  alpha101: 'Alpha101',
  alpha158: 'Alpha158',
};
const qcFamilyFilterOptions = [
  { value: 'composite', label: '综合评分' },
  { value: 'family', label: '核心因子族' },
  { value: 'multiSource', label: '多源因子族' },
  { value: 'alpha101Cs', label: 'Alpha101截面' },
  { value: 'alpha101', label: 'Alpha101' },
  { value: 'alpha158', label: 'Alpha158' },
];
const horizonQcRows = computed(() => {
  return (qcRows.value || []).filter(row => {
    if (qcHorizon.value && row.horizon != null && Number(row.horizon) !== Number(qcHorizon.value)) return false;
    return true;
  });
});
const horizonQcSummary = computed(() => {
  const rows = horizonQcRows.value;
  if (!rows.length) {
    return {
      activeCount: qcSummary.value.activeCount || 0,
      decayedCount: qcSummary.value.decayedCount || 0,
      prunedCount: qcSummary.value.prunedCount || 0,
      insufficientCount: qcSummary.value.insufficientCount || 0,
      prunedKeys: qcSummary.value.prunedKeys || []
    };
  }
  const counts = { active: 0, decayed: 0, pruned: 0, insufficient: 0 };
  const prunedKeys = [];
  for (const row of rows) {
    const st = String(row.qcStatus || 'active').toLowerCase();
    if (st in counts) counts[st] += 1;
    else counts.active += 1;
    if (st === 'pruned') prunedKeys.push(row.factorLabel || row.factorKey);
  }
  return {
    activeCount: counts.active,
    decayedCount: counts.decayed,
    prunedCount: counts.pruned,
    insufficientCount: counts.insufficient,
    prunedKeys: prunedKeys.filter(Boolean)
  };
});
const filteredQcRows = computed(() => {
  return horizonQcRows.value.filter(row => {
    if (qcFamilyFilter.value && row.family !== qcFamilyFilter.value) return false;
    if (qcStatusFilter.value && (row.qcStatus || 'active') !== qcStatusFilter.value) return false;
    return true;
  });
});
const hasValidQcTrend = computed(() => {
  const dates = qcTrends.value?.dates || [];
  const series = qcTrends.value?.series || [];
  if (!dates.length || !series.length) return false;
  return series.some(s => Array.isArray(s?.values) && s.values.some(v => v != null && v !== '' && Number.isFinite(Number(v))));
});
function qcFamilyLabel(f) {
  return QC_FAMILY_LABELS[f] || f || '--';
}
function qcFamilyTagType(f) {
  if (f === 'composite') return 'danger';
  if (f === 'family') return 'primary';
  if (f === 'multiSource') return 'success';
  if (f === 'alpha101Cs' || f === 'alpha101' || f === 'alpha158') return 'warning';
  return 'info';
}
function qcStatusLabel(s) {
  if (s == null || s === '' || s === '--') return '--';
  const m = { active: '活跃', decayed: '衰减', pruned: '已淘汰', insufficient: '样本不足' };
  return m[String(s).trim().toLowerCase()] || s;
}
function qcStatusTagType(s) {
  const v = String(s || '').trim().toLowerCase();
  if (v === 'pruned') return 'danger';
  if (v === 'decayed') return 'warning';
  if (v === 'insufficient') return 'info';
  return 'success';
}
function qcStatusTooltip(row) {
  const parts = [];
  if (row?.statusReason) parts.push(row.statusReason);
  if (row?.failStreak > 0) parts.push(`连续偏弱 ${row.failStreak} 期`);
  return parts.join(' · ') || '当前周期表现正常';
}
function formatWeightMult(v) {
  if (v == null || v === '' || Number.isNaN(Number(v))) return '1.00x';
  return Number(v).toFixed(2) + 'x';
}
function formatDetailWeightMult(v) {
  if (v == null || v === '' || v === '--' || Number.isNaN(Number(v))) return '--';
  return Number(v).toFixed(2) + 'x';
}
function isSignificantFactor(row) {
  if (!row) return false;
  return Math.abs(Number(row.tStat)) >= 2 && Number(row.icMean) > 0;
}
const factorRows = computed(() => {
  const res = computeResult.value;
  if (!res) return [];
  // 优先：后端 score 对象（含 total + 8 大族分）
  const score = res.score;
  if (score && typeof score === 'object') {
    const famKeys = (factorFamilies.value.length ? factorFamilies.value.map(f => f.key) : Object.keys(FAMILY_LABELS));
    return famKeys
      .filter(k => score[k] != null)
      .map(k => ({ name: FAMILY_LABELS[k] || k, value: score[k], score: score[k] }));
  }
  // 兼容旧结构
  const factors = res.factors || res.families || [];
  if (Array.isArray(factors)) {
    return factors.map(f => ({ name: f.name || f.label || f.key, value: f.value, score: f.score }));
  }
  return Object.keys(factors).map(k => {
    const v = factors[k];
    if (v && typeof v === 'object') return { name: k, value: v.value, score: v.score };
    return { name: k, value: v, score: v };
  });
});

const alpha101Count = computed(() => Number(computeResult.value?.metrics?.alpha101Count || 0));
const alpha158Count = computed(() => Number(computeResult.value?.metrics?.alpha158Count || 0));
const alphaRows = computed(() => {
  const metrics = computeResult.value?.metrics || {};
  const a101 = metrics.alpha101 || {};
  const a158 = metrics.alpha158 || {};
  const rows = [
    ...Object.keys(a101).map(k => ({ key: k, value: a101[k] })),
    ...Object.keys(a158).slice(0, 24).map(k => ({ key: k, value: a158[k] })),
  ];
  return rows.filter(r => r.value != null).slice(0, 30);
});
const alphaCsRows = computed(() => {
  const cs = computeResult.value?.alphaCs || computeResult.value?.metrics?.alphaCs || {};
  return Object.keys(cs).map(k => ({ key: k, value: cs[k] }));
});

const totalScore = computed(() => {
  const res = computeResult.value;
  if (!res) return '--';
  const s = (res.score && typeof res.score === 'object' ? res.score.total : undefined)
    ?? res.totalScore ?? res.total ?? (typeof res.score === 'number' ? res.score : undefined);
  return s != null ? s : '--';
});

function formatValue(v) {
  if (v == null || v === '' || v === '--') return '--';
  const n = Number(v);
  if (Number.isFinite(n)) return Number(n.toFixed(4));
  return v;
}

function formatPct(v) {
  if (v == null || v === '') return '--';
  const n = Number(v);
  if (Number.isNaN(n)) return '--';
  return (n * 100).toFixed(1) + '%';
}

function applyQcPayload(payload, applyTrends = false) {
  const data = payload || {};
  qcRows.value = data.items || [];
  qcSummary.value = data.summary || { activeCount: 0, decayedCount: 0, prunedCount: 0, insufficientCount: 0, prunedKeys: [] };
  if (applyTrends && data.trends && Array.isArray(data.trends.dates)) {
    qcTrends.value = data.trends;
    nextTick(renderQcTrend);
  }
  const asOf = data.asOf ? `截至 ${data.asOf}` : '';
  const count = data.symbolCount ? `${data.symbolCount} 只标的` : '';
  qcHint.value = [data.message, asOf, count].filter(Boolean).join(' · ');
}

function renderQcTrend() {
  if (!hasValidQcTrend.value) {
    disposeQcTrend();
    return;
  }
  if (!qcTrendRef.value) return;
  const dates = qcTrends.value?.dates || [];
  const rawSeries = (qcTrends.value?.series || []).filter(
    s => Array.isArray(s?.values) && s.values.some(v => v != null && v !== '' && Number.isFinite(Number(v)))
  );
  if (!dates.length || !rawSeries.length) {
    disposeQcTrend();
    return;
  }
  const shown = rawSeries.slice(0, 8);
  setQcTrendOption({
    tooltip: { trigger: 'axis' },
    legend: { type: 'scroll', bottom: 4, textStyle: { fontSize: 11 } },
    grid: { left: 48, right: 20, top: 28, bottom: 56 },
    xAxis: { type: 'category', data: dates },
    yAxis: { type: 'value', name: `RankIC(${qcHorizon.value}D)`, axisLabel: { fontSize: 11 } },
    series: shown.map(s => ({
      name: s.factorLabel || s.factorKey,
      type: 'line',
      smooth: true,
      showSymbol: dates.length <= 6,
      data: s.values || [],
    })),
  }, true);
}

function loadQc() {
  const { isLatest } = qcReq.next();
  Promise.allSettled([getFactorQc(qcMarket.value), getFactorQcHistory(qcMarket.value, qcHorizon.value)]).then(([qcRes, histRes]) => {
    if (!isLatest()) return;
    if (qcRes.status === 'fulfilled') {
      applyQcPayload(qcRes.value.data, false);
    }
    if (histRes.status === 'fulfilled') {
      const h = histRes.value?.data;
      qcTrends.value = (h && Array.isArray(h.dates)) ? h : { dates: [], series: [] };
    } else if (qcRes.status === 'fulfilled' && Number(qcRes.value?.data?.trends?.horizon || qcHorizon.value) === Number(qcHorizon.value)) {
      qcTrends.value = qcRes.value?.data?.trends || { dates: [], series: [] };
    } else {
      qcTrends.value = { dates: [], series: [] };
    }
    nextTick(renderQcTrend);
  });
}

async function openQcDetail(row) {
  qcDetail.value = row;
  qcDetailVisible.value = true;
  qcDetailHistory.value = [];
  const q = { market: qcMarket.value, horizon: qcHorizon.value, factorKey: row.factorKey || row.key };
  try {
    const res = await getFactorQcHistoryByKey(q);
    const data = res?.data || {};
    const dates = data.dates || [];
    const series = data.series || [];
    const target = series.find(s => s.factorKey === q.factorKey) || series[0];
    qcDetailHistory.value = (data.items || dates.map((date, i) => ({ date, rankIc: target?.values?.[i], status: target?.statuses?.[i], weightMult: target?.mults?.[i] }))).map(item => ({
      date: item.date || item.tradeDate || item.asOf || '--', rankIc: item.rankIc ?? item.value ?? null,
      status: item.status ?? item.qcStatus ?? '--', weightMult: item.weightMult ?? item.mult ?? null
    }));
    const qs = row.quantiles || {};
    await nextTick();
    setQcDetailOption({ tooltip: { trigger: 'axis' }, grid: { left: 42, right: 16, top: 20, bottom: 28 },
      xAxis: { type: 'category', data: ['Q1', 'Q2', 'Q3', 'Q4', 'Q5'] }, yAxis: { type: 'value' },
      series: [{ type: 'bar', data: ['q1','q2','q3','q4','q5'].map(k => Number(qs[k] ?? 0)),
        itemStyle: { color: params => params.dataIndex > 0 && params.value < Number(qs[['q1','q2','q3','q4','q5'][params.dataIndex - 1]] ?? -Infinity) ? '#e6a23c' : '#409eff' } }] });
  } catch { qcDetailHistory.value = []; }
}

async function handleQc() {
  qcLoading.value = true;
  try {
    const res = await runFactorQc(qcMarket.value);
    const jobId = res.data && res.data.jobId;
    if (jobId) {
      proxy.$modal.msgSuccess(res.msg || '已入队');
      const { pollMarketJob } = await import('@/api/market');
      const ticket = await pollMarketJob(jobId);
      if (ticket.status === 'failed') {
        proxy.$modal.msgError(ticket.error || '质检失败');
        return;
      }
    } else if (res.data && res.data.items) {
      applyQcPayload(res.data);
    }
    loadQc();
    proxy.$modal.msgSuccess(res.msg || '质检完成');
  } finally {
    qcLoading.value = false;
  }
}

function familyScoreColor(score) {
  const s = Number(score);
  if (isNaN(s)) return '#909399';
  if (s >= 15) return '#f56c6c';
  if (s <= -15) return '#67c23a';
  return '#e6a23c';
}
function familyScoreLevel(score) {
  const s = Number(score);
  if (isNaN(s)) return '未知';
  if (s >= 15) return '强';
  if (s <= -15) return '弱';
  return '中性';
}

function scoreColor(score) {
  const s = Number(score);
  if (isNaN(s)) return '#909399';
  if (s >= 70) return '#f56c6c';
  if (s >= 40) return '#e6a23c';
  return '#67c23a';
}
function scoreLevel(score) {
  const s = Number(score);
  if (isNaN(s)) return '未知';
  if (s >= 70) return '强';
  if (s >= 40) return '中性';
  return '弱';
}

/** 加载因子族定义 */
function loadSchema() {
  schemaLoading.value = true;
  getFactorSchema().then(response => {
    const data = response.data || {};
    // 后端结构：data.families = [{key,label,inputs,desc}, ...]
    let fams = data.families || data.factorFamilies || [];
    if (!Array.isArray(fams)) {
      fams = Object.keys(fams).map(k => ({ key: k, ...(typeof fams[k] === 'object' ? fams[k] : { inputs: fams[k] }) }));
    }
    factorFamilies.value = fams;
    activeFamilies.value = fams.map((f, i) => String(f.key || i));
    schemaLoading.value = false;
  }).catch(() => {
    schemaLoading.value = false;
  });
}

function loadInstruments() {
  listInstrument().then(response => {
    instruments.value = response.data || response.rows || [];
  });
}

function loadSnapshots() {
  Promise.allSettled([listFactorSnapshots(12), getReadmodelOverview()]).then(([snapRes, overviewRes]) => {
    const snaps = snapRes.status === 'fulfilled' ? (snapRes.value.data || []) : [];
    const overview = overviewRes.status === 'fulfilled' ? (overviewRes.value.data || {}) : {};
    const asOf = overview.factorScan?.asOf || overview.refreshTime;
    const source = overview.source === 'scheduled' ? '定时快照' : '实时';
    if (snaps.length) {
      snapshotHint.value = `${source} · 已落库 ${snaps.length} 个标的` + (asOf ? ` · ${asOf}` : '');
    } else if (asOf) {
      snapshotHint.value = `${source} · ${asOf}`;
    }
  });
}

function handleExport() {
  exportFactorSnapshots().then(blob => {
    const url = URL.createObjectURL(blob); const a = document.createElement('a'); a.href = url; a.download = 'factor_snapshots.csv'; a.click(); URL.revokeObjectURL(url)
  })
}

async function handleScan() {
  scanLoading.value = true;
  try {
    const res = await runDailyFactorScan('balanced');
    const jobId = res.data && res.data.jobId;
    if (jobId) {
      proxy.$modal.msgSuccess(res.msg || '已入队');
      const { pollMarketJob } = await import('@/api/market');
      const ticket = await pollMarketJob(jobId);
      if (ticket.status === 'failed') {
        proxy.$modal.msgError(ticket.error || '日扫失败');
        return;
      }
    }
    proxy.$modal.msgSuccess(res.msg || '日扫完成');
    loadSnapshots();
  } finally {
    scanLoading.value = false;
  }
}

function onSymbolChange() {
  computeResult.value = null;
}

/** 计算因子 */
function handleCompute() {
  if (!selectedSymbol.value) return;
  const [symbol, market] = selectedSymbol.value.split('|');
  computeLoading.value = true;
  computeFactor({ symbol, market }).then(response => {
    computeResult.value = response.data || {};
    nextTick(renderRadar);
  }).finally(() => {
    computeLoading.value = false;
  });
}

/** 渲染雷达图 */
function renderRadar() {
  if (!radarRef.value) return;
  const rows = factorRows.value;
  const indicator = rows.map(r => ({ name: r.name, min: -50, max: 50 }));
  const values = rows.map(r => (r.score != null ? Number(r.score) : 0));
  setRadarOption({
    tooltip: {},
    radar: {
      indicator,
      radius: '65%',
      splitNumber: 4,
      axisName: { color: '#606266', fontSize: 12 },
      splitArea: { areaStyle: { color: ['#fafbff', '#f0f2f8'] } }
    },
    series: [{
      type: 'radar',
      data: [{
        value: values,
        name: '因子得分',
        areaStyle: { color: 'rgba(99,102,241,0.25)' },
        lineStyle: { color: '#6366f1' },
        itemStyle: { color: '#6366f1' }
      }]
    }]
  }, true);
}

onMounted(() => {
  loadSchema();
  loadInstruments();
  loadSnapshots();
  loadQc();
});

onBeforeUnmount(() => {
  qcReq.cancel();
  disposeRadar();
  disposeQcTrend();
  disposeQcDetail();
});
</script>

<style lang="scss" scoped>
.quant-factor {
  .panel-card {
    border-radius: 14px;
    margin-bottom: 8px;
    .panel-header {
      display: flex; align-items: baseline; justify-content: space-between;
      .panel-title { font-size: 15px; font-weight: 600; color: var(--text-emphasis, #303133); }
      .panel-sub { font-size: 12px; color: #909399; }
    }
  }
  .fam-title { display: flex; align-items: center; font-size: 14px; font-weight: 600; color: var(--text-emphasis, #303133); }
  .fam-desc { font-size: 13px; color: #606266; line-height: 1.7; margin-bottom: 8px; }
  .fam-factors { display: flex; flex-wrap: wrap; gap: 6px; }
  .factor-chip { margin: 0; }
  .compute-bar { display: flex; gap: 12px; margin-bottom: 16px; align-items: center; }
  .score-banner {
    display: flex;
    align-items: center;
    gap: 16px;
    padding: 14px 20px;
    border-radius: 12px;
    background: linear-gradient(135deg, #eef0ff 0%, #f7f8ff 100%);
    margin-bottom: 12px;
    .score-label { font-size: 14px; color: #606266; font-weight: 600; }
    .score-num { font-size: 40px; font-weight: 700; line-height: 1; }
  }
  .radar-chart { width: 100%; height: 340px; margin-bottom: 12px; }
  .snap-hint { font-size: 12px; color: var(--text-muted, #909399); margin: -8px 0 12px; }
  .alpha-block { margin-top: 12px; }
  .alpha-title { display: flex; align-items: center; gap: 8px; font-weight: 600; margin-bottom: 8px; color: var(--text-emphasis, #303133); }
  .qc-card { margin-top: 16px; }
  .qc-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .qc-summary-bar { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 12px; }
  .qc-trend-chart { width: 100%; height: 240px; margin-bottom: 14px; }
  .qc-sig { color: var(--stat-up, #dc2626); font-weight: 600; }
}
.qc-detail-chart { width: 100%; height: 260px; }
.pruned-alert { margin-bottom: 12px; }
:deep(.qc-click-row) { cursor: pointer; }
</style>
