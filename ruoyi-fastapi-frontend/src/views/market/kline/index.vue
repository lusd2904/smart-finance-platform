<template>
  <div class="app-container market-kline">
    <el-row :gutter="16">
      <!-- 左侧标的选择 -->
      <el-col v-if="!isPhone" :xs="24" :sm="6" :md="5">
        <el-card shadow="never" class="side-card" v-loading="instLoading">
          <template #header>
            <div class="side-header">
              <span class="side-title">标的列表</span>
              <el-input v-model="instFilter" placeholder="搜索代码/名称" clearable size="small" style="width: 130px" />
            </div>
          </template>
          <el-scrollbar height="640px">
            <div v-for="group in groupedInstruments" :key="group.category" class="inst-group">
              <div class="group-name">{{ group.label }}</div>
              <div
                v-for="item in group.list"
                :key="item.symbol + item.market"
                class="inst-item"
                :class="{ active: current && current.symbol === item.symbol && current.market === item.market }"
                @click="selectInstrument(item)"
              >
                <span class="inst-symbol">{{ item.symbol }}</span>
                <span class="inst-name">{{ item.name }}</span>
              </div>
            </div>
            <el-empty v-if="groupedInstruments.length === 0" description="暂无标的" :image-size="60" />
          </el-scrollbar>
        </el-card>
      </el-col>

      <!-- 右侧行情图 -->
      <el-col :xs="24" :sm="18" :md="19">
        <el-card shadow="never" class="chart-card" v-loading="klineLoading">
          <template #header>
            <el-select
              v-if="isPhone"
              :model-value="current ? current.symbol + '|' + current.market : ''"
              filterable
              placeholder="选择 / 搜索标的"
              class="m-inst-select"
              @change="onPhonePick"
            >
              <el-option-group v-for="group in groupedInstruments" :key="group.category" :label="group.label">
                <el-option v-for="item in group.list" :key="item.symbol + item.market" :label="`${item.symbol}  ${item.name || ''}`" :value="item.symbol + '|' + item.market" />
              </el-option-group>
            </el-select>
            <div class="chart-header">
              <div class="chart-title">
                <span class="cur-name">{{ current ? current.name : '请选择标的' }}</span>
                <span class="cur-symbol" v-if="current">{{ current.symbol }} · {{ marketLabel(current.market) }}</span>
                <el-tag v-if="liveQuote" size="small" class="live-tag" effect="plain" :type="liveTone">
                  LIVE {{ fmtLiveLast(liveQuote.last) }} {{ fmtLivePct(liveQuote.changePct) }}
                </el-tag>
              </div>
              <div class="chart-actions">
                <el-radio-group v-model="period" size="small" @change="loadKline">
                  <el-radio-button label="daily">日K</el-radio-button>
                  <el-radio-button label="weekly">周K</el-radio-button>
                  <el-radio-button label="monthly">月K</el-radio-button>
                </el-radio-group>
                <el-button size="small" type="primary" plain icon="Refresh" :loading="syncLoading" @click="handleSync" v-hasPermi="['market:sync']">手动同步</el-button>
                <el-button size="small" :disabled="!current" @click="goDetail">详情</el-button>
                <el-button size="small" :disabled="!current" @click="goTradingview">高级图</el-button>
                <el-button size="small" type="success" icon="MagicStick" :loading="aiLoading" :disabled="!current" @click="handleAiAnalyze" v-hasPermi="['market:ai:analyze']">AI分析</el-button>
              </div>
            </div>
          </template>

          <!-- 指标选择 -->
          <div class="indicator-bar">
            <div class="ind-block">
              <span class="ind-label">主图叠加：</span>
              <el-checkbox-group v-model="mainOverlays" @change="renderChart">
                <el-checkbox value="MA">MA均线</el-checkbox>
                <el-checkbox value="EMA">EMA</el-checkbox>
                <el-checkbox value="BOLL">BOLL</el-checkbox>
              </el-checkbox-group>
            </div>
            <div class="ind-block">
              <span class="ind-label">副图指标：</span>
              <el-radio-group v-model="subIndicator" @change="renderChart">
                <el-radio-button label="VOL">成交量</el-radio-button>
                <el-radio-button label="MACD">MACD</el-radio-button>
                <el-radio-button label="RSI">RSI</el-radio-button>
                <el-radio-button label="KDJ">KDJ</el-radio-button>
              </el-radio-group>
            </div>
          </div>

          <div class="kline-wrap">
            <div ref="chartRef" class="kline-chart"></div>
            <div v-if="current && klineEmptyMsg && !klineLoading" class="kline-empty">
              <el-empty :description="klineEmptyMsg" :image-size="80" />
            </div>
          </div>
          <el-empty v-if="!current" description="从左侧选择一个标的查看行情" />
        </el-card>
      </el-col>
    </el-row>

    <!-- AI研判弹窗 -->
    <el-dialog title="AI 行情研判" v-model="aiOpen" width="640px" append-to-body>
      <div v-loading="aiLoading">
        <el-descriptions :column="isPhone ? 1 : 2" border v-if="aiResult">
          <el-descriptions-item label="建议">
            <el-tag :color="trendColor(aiResult.recommendation || aiResult.stance)" effect="dark" style="border:none;color:#fff">{{ aiResult.recommendation || '--' }}</el-tag>
          </el-descriptions-item>
          <el-descriptions-item label="立场">{{ aiResult.stance || '--' }}</el-descriptions-item>
          <el-descriptions-item label="置信度">{{ aiResult.confidence ?? '--' }}%</el-descriptions-item>
          <el-descriptions-item label="选股分">{{ aiResult.pickScore ?? '--' }}</el-descriptions-item>
        </el-descriptions>
        <div class="ai-section" v-if="aiResult && aiResult.summary">
          <div class="ai-title">综合研判</div>
          <div class="ai-body">{{ aiResult.summary }}</div>
        </div>
        <div class="ai-section" v-if="aiResult && aiResult.indicatorReview">
          <div class="ai-title">指标解读</div>
          <div class="ai-body">{{ aiResult.indicatorReview }}</div>
        </div>
        <div class="ai-section" v-if="aiResult && aiResult.sentimentReview">
          <div class="ai-title">舆情解读</div>
          <div class="ai-body">{{ aiResult.sentimentReview }}</div>
        </div>
        <div class="ai-section" v-if="aiResult && aiResult.operationAdvice">
          <div class="ai-title">操作建议</div>
          <div class="ai-body">{{ aiResult.operationAdvice }}</div>
        </div>
        <div class="ai-section" v-if="aiResult && aiResult.riskWarning">
          <div class="ai-title">风险提示</div>
          <div class="ai-body">{{ aiResult.riskWarning }}</div>
        </div>
        <el-empty v-if="!aiResult && !aiLoading" description="暂无研判结果" :image-size="70" />
      </div>
      <template #footer>
        <el-button @click="aiOpen = false">关 闭</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup name="MarketKline">
import echarts from '@/utils/echarts'
import { applyChartTheme } from '@/utils/echartsTheme';
import { listInstrument, getKline, getIndicators, syncMarket, aiAnalyze, getLatestAi, pollMarketJob } from '@/api/market';
import { getQuotesHub } from '@/composables/useMarketQuotesWs'
import { useIsPhone } from '@/composables/useIsPhone'

const { proxy } = getCurrentInstance();
const router = useRouter();
const route = useRoute();
const isPhone = useIsPhone();

function goDetail() {
  if (!current.value) return;
  router.push({ path: '/market/symbol', query: { symbol: current.value.symbol, market: current.value.market || 'US' } });
}
function goTradingview() {
  if (!current.value) return;
  router.push({ path: '/market/tradingview', query: { symbol: current.value.symbol, market: current.value.market || 'US' } });
}

const CATEGORY_MAP = {
  linked: '当前查看',
  index: '三大指数',
  giant: '七巨头',
  star: '明星股',
  semiconductor: '半导体',
  software: '软件'
};

const instruments = ref([]);
const instLoading = ref(false);
const instFilter = ref('');
const current = ref(null);

const period = ref('daily');
const klineData = ref([]);
const indicators = ref({});
const klineLoading = ref(false);
const klineEmptyMsg = ref('');
let klineSeq = 0;
const syncLoading = ref(false);

const chartRef = ref(null);
let chart = null;

const mainOverlays = ref(['MA']);
const subIndicator = ref('VOL');

const aiOpen = ref(false);
const aiLoading = ref(false);
const aiResult = ref(null);

/** 按分类分组的标的（含搜索过滤） */
const groupedInstruments = computed(() => {
  const kw = instFilter.value.trim().toLowerCase();
  const filtered = instruments.value.filter(it => {
    if (!kw) return true;
    return String(it.symbol).toLowerCase().includes(kw) || String(it.name).toLowerCase().includes(kw);
  });
  const groups = {};
  filtered.forEach(it => {
    const cat = it.category || 'other';
    if (!groups[cat]) groups[cat] = [];
    groups[cat].push(it);
  });
  const order = ['linked', 'index', 'giant', 'star', 'semiconductor', 'software'];
  const result = [];
  order.forEach(cat => {
    if (groups[cat]) {
      result.push({ category: cat, label: CATEGORY_MAP[cat] || cat, list: groups[cat] });
      delete groups[cat];
    }
  });
  Object.keys(groups).forEach(cat => {
    result.push({ category: cat, label: CATEGORY_MAP[cat] || cat, list: groups[cat] });
  });
  return result;
});

function marketLabel(market) {
  const m = { us: '美股', hk: '港股', a: 'A股', cn: 'A股' };
  return m[String(market).toLowerCase()] || market || '';
}

function trendColor(trend) {
  if (!trend) return '#909399';
  const t = String(trend);
  if (t.includes('多') || t.includes('涨') || t.includes('bull') || t.includes('看涨') || t.includes('上')) return '#f56c6c';
  if (t.includes('空') || t.includes('跌') || t.includes('bear') || t.includes('看跌') || t.includes('下')) return '#67c23a';
  return '#909399';
}

/** 市场代码规范化：未传时按代码格式推断（6 位数字=A股，xxxx.HK=港股，其余=美股） */
function normMarket(m, sym) {
  const k = String(m || '').trim().toUpperCase();
  if (k === 'CN' || k === 'A' || k === 'SH' || k === 'SZ') return 'CN';
  if (k === 'HK' || k === 'US') return k;
  const s = String(sym || '').toUpperCase();
  if (/^\d{6}$/.test(s) || /\.(SH|SZ)$/.test(s)) return 'CN';
  if (/\.HK$/.test(s) || /^\d{4,5}$/.test(s)) return 'HK';
  return 'US';
}
function normSymbol(sym, mkt) {
  let s = String(sym || '').trim().toUpperCase();
  if (mkt === 'US') s = s.replace(/^US\./, '');
  if (mkt === 'HK') { s = s.replace(/^HK\./, ''); if (/^\d{1,5}$/.test(s)) s = String(Number(s)).padStart(4, '0') + '.HK'; }
  if (mkt === 'CN') s = s.replace(/^(SH|SZ)\.?/, '').replace(/\.(SH|SZ)$/, '');
  return s;
}
/** 从路由参数取目标标的（研究页 / 热力图 / 看板等跳转过来时带 symbol、market） */
function targetFromRoute() {
  const q = route.query || {};
  if (!q.symbol) return null;
  const market = normMarket(q.market, q.symbol);
  const symbol = normSymbol(q.symbol, market);
  if (!symbol) return null;
  return { symbol, market, name: q.name ? String(q.name) : symbol, category: 'linked' };
}
function sameInst(a, b) {
  return a && b && String(a.symbol).toUpperCase() === String(b.symbol).toUpperCase() && normMarket(a.market, a.symbol) === normMarket(b.market, b.symbol);
}
/** 按路由参数打开对应标的；不在左侧列表里的（如研究页的标普500/纳指100 个股）临时加入「当前查看」分组 */
function applyRouteTarget() {
  const t = targetFromRoute();
  if (!t) return false;
  const hit = instruments.value.find(it => sameInst(it, t));
  if (!hit) {
    instruments.value = [t, ...instruments.value.filter(it => it.category !== 'linked')];
  }
  const target = hit || t;
  if (!sameInst(current.value, target)) selectInstrument(target);
  else if (hit && current.value !== hit) current.value = hit; // 列表加载后补全名称，不重复请求
  return true;
}

/** 加载标的列表 */
function loadInstruments() {
  instLoading.value = true;
  listInstrument().then(response => {
    const linked = instruments.value.filter(it => it.category === 'linked');
    instruments.value = response.data || response.rows || [];
    instLoading.value = false;
    if (linked.length) instruments.value = [...linked.filter(l => !instruments.value.some(it => sameInst(it, l))), ...instruments.value];
    if (applyRouteTarget()) return;
    if (instruments.value.length > 0 && !current.value) {
      selectInstrument(instruments.value[0]);
    }
  }).catch(() => {
    instLoading.value = false;
  });
}

const liveQuote = ref(null)
const liveTone = computed(() => {
  const n = Number(liveQuote.value && liveQuote.value.changePct)
  if (!Number.isFinite(n)) return 'info'
  return n >= 0 ? 'danger' : 'success'
})
let unsubQuotes = null
function fmtLiveLast(v) { const n = Number(v); return Number.isFinite(n) ? n.toFixed(2) : '--' }
function fmtLivePct(v) {
  const n = Number(v)
  if (!Number.isFinite(n)) return ''
  return `${n > 0 ? '+' : ''}${n.toFixed(2)}%`
}
function quoteMatches(q, sym, mkt) {
  return String(q.symbol || '').toUpperCase() === String(sym || '').toUpperCase()
    && String(q.market || 'US').toUpperCase() === String(mkt || 'US').toUpperCase()
}
function lastBarIsRecent(dateStr) {
  const day = String(dateStr || '').slice(0, 10)
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day)) return true
  const t = Date.parse(`${day}T00:00:00`)
  return Number.isFinite(t) && Date.now() - t < 48 * 3600 * 1000
}
function patchLastBar(quote) {
  const last = Number(quote && quote.last)
  const list = klineData.value || []
  if (!Number.isFinite(last) || !list.length) return
  const idx = list.length - 1
  const row = list[idx]
  if (!row) return
  if (/^\d{4}-\d{2}-\d{2}/.test(String(row.date || '')) && !lastBarIsRecent(row.date)) return
  if (Number(row.close) === last) return
  list.splice(idx, 1, { ...row, close: last, low: Math.min(Number(row.low), last), high: Math.max(Number(row.high), last) })
  renderChart()
}
function dropQuoteSub() {
  if (unsubQuotes) { unsubQuotes(); unsubQuotes = null }
  liveQuote.value = null
}
function syncQuoteSub() {
  dropQuoteSub()
  const cur = current.value
  if (!cur || !cur.symbol) return
  unsubQuotes = getQuotesHub().subscribeQuotes([{ symbol: cur.symbol, market: cur.market || 'US' }], (payload) => {
    const hit = ((payload && payload.items) || []).find(q => quoteMatches(q, current.value && current.value.symbol, current.value && current.value.market))
    if (!hit) return
    liveQuote.value = { last: hit.last, changePct: hit.changePct ?? hit.changeRate, quoteTime: hit.quoteTime }
    patchLastBar(hit)
  })
}

function onPhonePick(val) {
  const [sym, mkt] = String(val || '').split('|');
  const hit = instruments.value.find(it => it.symbol === sym && String(it.market) === mkt);
  if (hit) selectInstrument(hit);
}

/** 选择标的 */
function selectInstrument(item) {
  current.value = item;
  klineData.value = [];
  indicators.value = {};
  chartIndCache = { list: null, len: 0, lastKey: '', ind: null };
  klineEmptyMsg.value = '';
  if (chart) chart.clear();
  loadKline();
  if (period.value === 'daily') loadIndicators();
  syncQuoteSub();
}

/** 加载K线 */
function loadKline() {
  if (!current.value) return;
  klineLoading.value = true;
  const cur = current.value;
  const per = period.value;
  const seq = ++klineSeq;
  klineEmptyMsg.value = '';
  getKline({ symbol: cur.symbol, market: cur.market, period: per }).then(response => {
    if (seq !== klineSeq) return; // 已切换到别的标的/周期，由新请求负责
    const d = response.data || {};
    klineData.value = d.klines || d.list || response.rows || (Array.isArray(d) ? d : []);
    klineLoading.value = false;
    if (!klineData.value.length) {
      const pl = { daily: '日K', weekly: '周K', monthly: '月K' }[per] || 'K线';
      klineEmptyMsg.value = `暂无 ${cur.name && cur.name !== cur.symbol ? cur.name + ' ' : ''}${cur.symbol}（${marketLabel(cur.market)}）的${pl}数据`;
      if (chart) chart.clear();
      return;
    }
    renderChart();
  }).catch(() => {
    if (seq !== klineSeq) return;
    klineLoading.value = false;
    klineData.value = [];
    klineEmptyMsg.value = `${cur.symbol}（${marketLabel(cur.market)}）K线加载失败，请稍后重试`;
    if (chart) chart.clear();
  });
}

/** 加载技术指标 */
function loadIndicators() {
  if (!current.value) return;
  const seq = klineSeq;
  getIndicators({ symbol: current.value.symbol, market: current.value.market }).then(response => {
    if (seq !== klineSeq) return;
    indicators.value = response.data || {};
    if (period.value === 'daily' && klineData.value.length) {
      renderChart();
    }
  }).catch(() => {
    if (seq !== klineSeq) return;
    indicators.value = {};
  });
}

/** 本地按当前K线计算指标（周K/月K，或服务端日线指标与K线不对齐时使用） */
function calcIndicators(list) {
  const n = list.length;
  const close = list.map(d => Number(d.close));
  const high = list.map(d => Number(d.high));
  const low = list.map(d => Number(d.low));
  const vol = list.map(d => Number(d.volume) || 0);
  const r = v => (v == null || !isFinite(v) ? null : Math.round(v * 10000) / 10000);
  const sma = (arr, p) => {
    const out = new Array(n).fill(null); let sum = 0;
    for (let i = 0; i < n; i++) { sum += arr[i]; if (i >= p) sum -= arr[i - p]; if (i >= p - 1) out[i] = r(sum / p); }
    return out;
  };
  const emaRaw = (arr, p) => {
    const out = new Array(n).fill(null); const k = 2 / (p + 1); let prev = null;
    for (let i = 0; i < n; i++) { prev = prev == null ? arr[i] : arr[i] * k + prev * (1 - k); out[i] = prev; }
    return out;
  };
  const ma = {}; [5, 10, 20, 30, 60].forEach(p => { ma['ma' + p] = sma(close, p); });
  const e12 = emaRaw(close, 12), e26 = emaRaw(close, 26);
  const dif = e12.map((v, i) => v - e26[i]);
  const dea = emaRaw(dif, 9);
  const macd = { macd: dif.map(r), signal: dea.map(r), hist: dif.map((v, i) => r(v - dea[i])) };
  const mid = sma(close, 20);
  const boll = { mid, upper: new Array(n).fill(null), lower: new Array(n).fill(null) };
  for (let i = 19; i < n; i++) {
    let s2 = 0; for (let j = i - 19; j <= i; j++) s2 += (close[j] - mid[i]) ** 2;
    const sd = Math.sqrt(s2 / 20); boll.upper[i] = r(mid[i] + 2 * sd); boll.lower[i] = r(mid[i] - 2 * sd);
  }
  const rsiOf = p => {
    const out = new Array(n).fill(null); let ag = 0, al = 0;
    for (let i = 1; i < n; i++) {
      const ch = close[i] - close[i - 1], g = Math.max(ch, 0), l = Math.max(-ch, 0);
      if (i <= p) { ag += g / p; al += l / p; } else { ag = (ag * (p - 1) + g) / p; al = (al * (p - 1) + l) / p; }
      if (i >= p) out[i] = r(al === 0 ? 100 : 100 - 100 / (1 + ag / al));
    }
    return out;
  };
  const kdj = { k: new Array(n).fill(null), d: new Array(n).fill(null), j: new Array(n).fill(null) };
  let K = 50, D = 50;
  for (let i = 0; i < n; i++) {
    const s0 = Math.max(0, i - 8); const hh = Math.max(...high.slice(s0, i + 1)); const ll = Math.min(...low.slice(s0, i + 1));
    const rsv = hh === ll ? 50 : (close[i] - ll) / (hh - ll) * 100;
    K = (2 * K + rsv) / 3; D = (2 * D + K) / 3;
    if (i >= 8) { kdj.k[i] = r(K); kdj.d[i] = r(D); kdj.j[i] = r(3 * K - 2 * D); }
  }
  return {
    ma, ema: { ema12: e12.map(r), ema26: e26.map(r) }, boll, macd,
    rsi: { rsi6: rsiOf(6), rsi12: rsiOf(12), rsi24: rsiOf(24) }, kdj,
    volMa: { volMa5: sma(vol, 5), volMa10: sma(vol, 10) }
  };
}

/** 当前图表实际使用的指标：日K且服务端指标与K线逐根对齐时用服务端，否则本地计算 */
function effectiveIndicators() {
  const list = klineData.value || [];
  const srv = indicators.value || {};
  const dates = srv.dates;
  const aligned = period.value === 'daily' && Array.isArray(dates) && dates.length === list.length &&
    list.length > 0 && String(dates[dates.length - 1]).slice(0, 10) === String(list[list.length - 1].date).slice(0, 10);
  if (aligned) return srv;
  const lastRow = list.length ? list[list.length - 1] : null;
  const lastKey = lastRow ? `${lastRow.date || ''}:${lastRow.close ?? ''}:${lastRow.high ?? ''}:${lastRow.low ?? ''}` : '';
  if (chartIndCache.list !== list || chartIndCache.len !== list.length || chartIndCache.lastKey !== lastKey) {
    chartIndCache = { list, len: list.length, lastKey, ind: calcIndicators(list) };
  }
  return chartIndCache.ind;
}
let chartIndCache = { list: null, len: 0, lastKey: '', ind: null };

/** 取指标序列（兼容不同命名） */
function indSeries(...keys) {
  const src = effectiveIndicators();
  for (const k of keys) {
    if (src[k] != null) return src[k];
  }
  return null;
}

/** 渲染K线图 */
function renderChart() {
  if (!chartRef.value || !current.value) return;
  if (!(klineData.value || []).length) { if (chart && !chart.isDisposed?.()) chart.clear(); return; }
  if (!chart || chart.isDisposed?.() || chart.getDom?.() !== chartRef.value) {
    if (chart && !chart.isDisposed?.()) chart.dispose();
    chart = echarts.init(chartRef.value);
  }
  const list = klineData.value || [];
  const dates = list.map(d => d.date);
  // candlestick 需要 [open, close, low, high]
  const candle = list.map(d => [d.open, d.close, d.low, d.high]);

  const legendData = ['K线'];
  const series = [
    {
      name: 'K线',
      type: 'candlestick',
      data: candle,
      itemStyle: {
        color: '#f56c6c', color0: '#67c23a',
        borderColor: '#f56c6c', borderColor0: '#67c23a'
      }
    }
  ];

  // 主图叠加指标
  const lineColors = { MA5: '#e6a23c', MA10: '#409eff', MA20: '#9254de', MA30: '#f56c6c', MA60: '#13c2c2' };
  if (mainOverlays.value.includes('MA')) {
    const maObj = indSeries('MA', 'ma') || {};
    Object.keys(maObj).forEach(key => {
      const name = key.toUpperCase().startsWith('MA') ? key.toUpperCase() : 'MA' + key;
      legendData.push(name);
      series.push({ name, type: 'line', data: maObj[key], smooth: true, showSymbol: false, lineWidth: 1, itemStyle: { color: lineColors[name] || '#888' } });
    });
  }
  if (mainOverlays.value.includes('EMA')) {
    const emaObj = indSeries('EMA', 'ema') || {};
    Object.keys(emaObj).forEach(key => {
      const name = key.toUpperCase().startsWith('EMA') ? key.toUpperCase() : 'EMA' + key;
      legendData.push(name);
      series.push({ name, type: 'line', data: emaObj[key], smooth: true, showSymbol: false, lineStyle: { type: 'dashed' }, itemStyle: { color: '#606266' } });
    });
  }
  if (mainOverlays.value.includes('BOLL')) {
    const boll = indSeries('BOLL', 'boll') || {};
    const map = { upper: 'BOLL上轨', mid: 'BOLL中轨', middle: 'BOLL中轨', lower: 'BOLL下轨' };
    ['upper', 'mid', 'middle', 'lower'].forEach(k => {
      if (boll[k]) {
        const name = map[k];
        legendData.push(name);
        series.push({ name, type: 'line', data: boll[k], smooth: true, showSymbol: false, lineWidth: 1, itemStyle: { color: k === 'upper' ? '#f56c6c' : k === 'lower' ? '#67c23a' : '#909399' } });
      }
    });
  }

  // 副图
  const subLegend = [];
  buildSubSeries(series, subLegend);

  const phone = isPhone.value;
  const option = {
    animation: false,
    tooltip: phone
      ? { trigger: 'axis', axisPointer: { type: 'cross' }, confine: true, textStyle: { fontSize: 11 } }
      : { trigger: 'axis', axisPointer: { type: 'cross' } },
    legend: phone
      ? { data: legendData.concat(subLegend), top: 0, type: 'scroll', itemWidth: 14, itemHeight: 8, textStyle: { fontSize: 10 } }
      : { data: legendData.concat(subLegend), top: 0, type: 'scroll' },
    axisPointer: { link: [{ xAxisIndex: 'all' }] },
    grid: phone
      ? [
          { left: 44, right: 8, top: 28, height: '58%' },
          { left: 44, right: 8, top: '74%', height: '20%' }
        ]
      : [
          { left: 50, right: 20, top: 40, height: '52%' },
          { left: 50, right: 20, top: '66%', height: '22%' }
        ],
    xAxis: [
      { type: 'category', data: dates, boundaryGap: true, axisLine: { onZero: false }, splitLine: { show: false }, min: 'dataMin', max: 'dataMax' },
      { type: 'category', gridIndex: 1, data: dates, boundaryGap: true, axisLine: { onZero: false }, axisTick: { show: false }, axisLabel: { show: false }, min: 'dataMin', max: 'dataMax' }
    ],
    yAxis: [
      { scale: true, splitArea: { show: false } },
      { scale: true, gridIndex: 1, splitNumber: 2,
        // 手机：副图 y 轴用紧凑单位（万/亿），避免被左侧裁掉
        axisLabel: phone ? { show: true, fontSize: 10, formatter: (v) => { const a = Math.abs(v); return a >= 1e8 ? (v / 1e8).toFixed(1) + '亿' : a >= 1e4 ? (v / 1e4).toFixed(0) + '万' : String(+Number(v).toFixed(2)) } } : { show: true }, axisLine: { show: false }, axisTick: { show: false }, splitLine: { show: false } }
    ],
    // 手机：只保留触摸缩放/拖动（双指缩放、单指平移），去掉底部滑条省高度
    dataZoom: phone
      ? [{ type: 'inside', xAxisIndex: [0, 1], start: 75, end: 100 }]
      : [
          { type: 'inside', xAxisIndex: [0, 1], start: 60, end: 100 },
          { show: true, type: 'slider', xAxisIndex: [0, 1], bottom: 8, start: 60, end: 100 }
        ],
    series
  };
  chart.setOption(applyChartTheme(option), true);
}

/** 构建副图 series */
function buildSubSeries(series, subLegend) {
  const list = klineData.value || [];
  if (subIndicator.value === 'VOL') {
    const volObj = indSeries('volMa', 'VOL', 'vol') || {};
    subLegend.push('成交量');
    series.push({
      name: '成交量', type: 'bar', xAxisIndex: 1, yAxisIndex: 1,
      data: list.map(d => ({ value: d.volume, itemStyle: { color: d.close >= d.open ? '#f56c6c' : '#67c23a' } }))
    });
    // 成交量均线
    ['volMa5', 'volMa10', 'MAVOL5', 'MAVOL10', 'ma5', 'ma10'].forEach((k, idx) => {
      if (volObj[k] && !subLegend.includes(idx % 2 === 0 ? 'VOLMA5' : 'VOLMA10')) {
        const name = idx % 2 === 0 ? 'VOLMA5' : 'VOLMA10';
        subLegend.push(name);
        series.push({ name, type: 'line', xAxisIndex: 1, yAxisIndex: 1, data: volObj[k], showSymbol: false, lineWidth: 1, itemStyle: { color: idx % 2 === 0 ? '#e6a23c' : '#409eff' } });
      }
    });
  } else if (subIndicator.value === 'MACD') {
    const macd = indSeries('MACD', 'macd') || {};
    subLegend.push('DIF', 'DEA', 'MACD');
    series.push({ name: 'DIF', type: 'line', xAxisIndex: 1, yAxisIndex: 1, data: macd.dif || macd.DIF || macd.macd, showSymbol: false, lineWidth: 1, itemStyle: { color: '#e6a23c' } });
    series.push({ name: 'DEA', type: 'line', xAxisIndex: 1, yAxisIndex: 1, data: macd.dea || macd.DEA || macd.signal, showSymbol: false, lineWidth: 1, itemStyle: { color: '#409eff' } });
    const bar = macd.hist || macd.bar || (macd.dif ? macd.macd : null) || [];
    series.push({
      name: 'MACD', type: 'bar', xAxisIndex: 1, yAxisIndex: 1,
      data: (bar || []).map(v => ({ value: v, itemStyle: { color: v >= 0 ? '#f56c6c' : '#67c23a' } }))
    });
  } else if (subIndicator.value === 'RSI') {
    const rsi = indSeries('RSI', 'rsi') || {};
    Object.keys(rsi).forEach((k, idx) => {
      const name = k.toUpperCase().startsWith('RSI') ? k.toUpperCase() : 'RSI' + k;
      subLegend.push(name);
      series.push({ name, type: 'line', xAxisIndex: 1, yAxisIndex: 1, data: rsi[k], showSymbol: false, lineWidth: 1, itemStyle: { color: ['#e6a23c', '#409eff', '#9254de'][idx % 3] } });
    });
  } else if (subIndicator.value === 'KDJ') {
    const kdj = indSeries('KDJ', 'kdj') || {};
    const map = { k: 'K', d: 'D', j: 'J' };
    ['k', 'd', 'j'].forEach((key, idx) => {
      const arr = kdj[key] || kdj[key.toUpperCase()];
      if (arr) {
        subLegend.push(map[key]);
        series.push({ name: map[key], type: 'line', xAxisIndex: 1, yAxisIndex: 1, data: arr, showSymbol: false, lineWidth: 1, itemStyle: { color: ['#e6a23c', '#409eff', '#f56c6c'][idx] } });
      }
    });
  }
}

/** 手动同步 */
function handleSync() {
  syncLoading.value = true;
  syncMarket(current.value ? { symbol: current.value.symbol } : {}).then(res => {
    const d = res.data || {};
    proxy.$modal.msgSuccess(res.msg || (d.accepted ? '已加入后台队列' : `同步完成，标的 ${d.syncedSymbols ?? '-'} 个`));
    if (!d.accepted) {
      loadKline();
      loadIndicators();
    }
  }).finally(() => {
    syncLoading.value = false;
  });
}

function mapAiResult(data) {
  return {
    recommendation: data.recommendation || data.finalDecision,
    stance: data.stance || data.trend,
    confidence: data.confidence ?? data.finalConfidence,
    pickScore: data.pickScore,
    factorScore: data.factorScore,
    summary: data.summary || data.summaryText,
    indicatorReview: data.indicatorReview || data.result?.indicator_review,
    sentimentReview: data.sentimentReview || data.result?.sentiment_review,
    operationAdvice: data.operationAdvice || data.advice || data.result?.operation_advice,
    riskWarning: data.riskWarning || data.result?.risk_warning
  };
}

/** AI分析 */
async function handleAiAnalyze() {
  if (!current.value) return;
  aiOpen.value = true;
  aiLoading.value = true;
  aiResult.value = null;
  try {
    const res = await aiAnalyze({ symbol: current.value.symbol, market: current.value.market });
    const data = res.data || {};
    if (data.accepted || data.jobId) {
      proxy.$modal.msgSuccess(res.msg || '已入队');
      if (data.jobId) {
        const ticket = await pollMarketJob(data.jobId);
        if (ticket.status === 'failed') {
          proxy.$modal.msgError(ticket.error || '研判失败');
          return;
        }
      }
      const latest = await getLatestAi(current.value.symbol, { market: current.value.market });
      aiResult.value = mapAiResult(latest.data || {});
      return;
    }
    aiResult.value = mapAiResult(data);
  } finally {
    aiLoading.value = false;
  }
}

let resizeTimer = null;
function handleResize() {
  if (resizeTimer) clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => {
    chart && chart.resize();
  }, 100);
}

// 页面被 keep-alive 缓存时，从别处再次跳转过来只会变 query，需要监听
watch(() => [route.path, route.query.symbol, route.query.market], ([p]) => {
  if (p === '/market/kline') applyRouteTarget();
});

onMounted(() => {
  applyRouteTarget(); // 有 symbol 参数时立即加载对应标的，不等列表、也不落到默认的第一个
  loadInstruments();
  window.addEventListener('resize', handleResize);
});

onBeforeUnmount(() => {
  dropQuoteSub();
  if (resizeTimer) clearTimeout(resizeTimer);
  window.removeEventListener('resize', handleResize);
  if (chart) {
    chart.dispose();
    chart = null;
  }
});
</script>

<style lang="scss" scoped>
@use "@/assets/styles/mobile-mixins.scss" as m;
.market-kline {
  .side-card {
    border-radius: 12px;
    :deep(.el-card__body) { padding: 0 8px 8px; }
    .side-header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      .side-title { font-size: 15px; font-weight: 600; color: var(--text-emphasis, #303133); }
    }
    .inst-group {
      margin-top: 8px;
      .group-name {
        font-size: 12px;
        color: #909399;
        padding: 6px 8px 4px;
        font-weight: 600;
        border-bottom: 1px dashed #ebeef5;
      }
    }
    .inst-item {
      display: flex;
      align-items: center;
      justify-content: space-between;
      padding: 8px 10px;
      border-radius: 8px;
      cursor: pointer;
      transition: background 0.2s;
      &:hover { background: var(--surface-muted, #f5f7fa); }
      &.active { background: #ecf0ff; }
      .inst-symbol { font-size: 13px; font-weight: 600; color: var(--text-emphasis, #303133); }
      .inst-name {
        font-size: 12px; color: #909399;
        max-width: 90px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
      }
    }
  }
  .chart-card {
    border-radius: 12px;
    .chart-header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      flex-wrap: wrap;
      gap: 8px;
      .cur-name { font-size: 17px; font-weight: 700; color: var(--text-emphasis, #303133); }
      .cur-symbol { margin-left: 10px; font-size: 13px; color: #909399; }
      .live-tag { margin-left: 10px; vertical-align: middle; }
      .chart-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
    }
    .indicator-bar {
      display: flex;
      flex-wrap: wrap;
      gap: 24px;
      padding: 6px 0 14px;
      border-bottom: 1px solid #f0f2f5;
      margin-bottom: 8px;
      .ind-block { display: flex; align-items: center; gap: 8px; }
      .ind-label { font-size: 13px; color: #606266; font-weight: 600; }
    }
    .kline-chart {
      width: 100%;
      height: 560px;
    }
    .kline-wrap { position: relative; }
    .kline-empty {
      position: absolute; inset: 0; display: flex; align-items: center; justify-content: center;
      background: var(--el-bg-color);
    }
  }
  .ai-section {
    margin-top: 16px;
    .ai-title {
      font-size: 14px; font-weight: 600; color: var(--text-emphasis, #303133);
      margin-bottom: 8px; padding-left: 8px; border-left: 3px solid #409eff;
    }
    .ai-body { font-size: 13px; color: #606266; line-height: 1.8; white-space: pre-wrap; }
  }
}

@include m.phone {
  .market-kline {
    .chart-card {
      :deep(.el-card__header) { padding: 10px !important; }
      :deep(.el-card__body) { padding: 8px !important; }
      .m-inst-select { width: 100%; margin-bottom: 10px; :deep(.el-select__wrapper) { min-height: var(--m-tap); } }
      .chart-header { gap: 8px;
        .chart-title { width: 100%; display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 8px; }
        .cur-symbol, .live-tag { margin-left: 0; }
        .chart-actions { width: 100%; display: grid; grid-template-columns: repeat(4, 1fr); gap: 6px;
          .el-radio-group { grid-column: 1 / -1; display: flex;
            :deep(.el-radio-button) { flex: 1; }
            :deep(.el-radio-button__inner) { width: 100%; padding: 8px 0; }
          }
          .el-button { margin-left: 0; height: 34px; padding: 0 4px; }
        }
      }
      .indicator-bar { gap: 8px; padding: 2px 0 8px;
        .ind-block { width: 100%; flex-wrap: wrap; gap: 4px 8px; }
        .ind-label { font-size: 12px; }
        .el-checkbox { margin-right: 10px; }
        .el-radio-group { display: flex; flex: 1;
          :deep(.el-radio-button) { flex: 1; }
          :deep(.el-radio-button__inner) { width: 100%; padding: 7px 0; font-size: 12px; }
        }
      }
      .kline-chart { height: 420px; touch-action: pan-y; }
    }
    .ai-section { margin-top: 12px; .ai-body { font-size: 14px; } }
  }
}
</style>
