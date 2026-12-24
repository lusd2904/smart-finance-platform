<template>
  <div class="app-container heat-page">
    <!-- 标题 + 市场切换（与「美股研究」同风格） -->
    <div class="page-hero">
      <div>
        <h2>市场热度</h2>
        <p>
          <template v-if="meta.snapTime">
            {{ meta.isFinal ? '收盘快照' : '盘中快照' }} {{ meta.snapTime }}（北京时间）· 交易日 {{ meta.tradeDate }}
            <el-tag size="small" :type="meta.isFinal ? 'success' : 'warning'" effect="plain">{{ meta.isFinal ? '收盘' : '盘中' }}</el-tag>
            <el-tag v-if="marketSessionBadge" size="small" :type="marketSessionBadge.type" effect="plain">{{ marketSessionBadge.label }}</el-tag>
            <el-tag v-if="staleMin" size="small" type="danger" effect="plain">已 {{ staleMin }} 分钟未更新</el-tag>
            · {{ meta.isFinal ? '已收盘，下个交易时段继续每 5 分钟更新' : '交易时段每 5 分钟更新' }}
          </template>
          <template v-else-if="!metaLoading">该市场暂无热度快照，定时任务将在下一个交易时段生成。</template>
        </p>
      </div>
      <div class="acts">
        <el-radio-group v-model="market" @change="onMarketChange">
          <el-radio-button label="CN">A股</el-radio-button>
          <el-radio-button label="HK">港股</el-radio-button>
          <el-radio-button label="US">美股</el-radio-button>
        </el-radio-group>
        <el-select v-if="dateOptions.length > 1" v-model="tradeDate" placeholder="最新交易日" clearable style="width: 150px" @change="reloadAll">
          <el-option v-for="d in dateOptions" :key="d" :label="d" :value="d" />
        </el-select>
        <el-button icon="Refresh" :loading="metaLoading || loading" @click="reloadAll">刷新</el-button>
      </div>
    </div>

    <!-- 紧凑汇总卡 -->
    <el-row :gutter="12" class="mb12" v-loading="metaLoading">
      <el-col :xs="12" :sm="8" :lg="4" v-for="c in cards" :key="c.key">
        <el-card shadow="never" class="stat-card" :class="{ clickable: !!c.flag, active: c.flag && query.flag === c.flag }" @click="c.flag && toggleFlag(c.flag)">
          <div class="stat-label">{{ c.label }}</div>
          <div class="stat-num" :class="c.cls">{{ c.value }}<small v-if="c.unit"> {{ c.unit }}</small></div>
          <div class="stat-sub" :class="c.subCls">{{ c.sub }}</div>
        </el-card>
      </el-col>
    </el-row>

    <!-- 指数条 -->
    <div v-if="summary.indices && summary.indices.length" class="index-strip mb12">
      <div v-for="i in summary.indices" :key="i.symbol" class="idx">
        <span class="idx-name">{{ i.name }}</span>
        <b class="mono">{{ fmtNum(i.last) }}</b>
        <span :class="clsOf(i.changePct)">{{ fmtPct(i.changePct) }}</span>
        <span v-if="i.pos60Pct != null" class="muted">60日位置 {{ i.pos60Pct.toFixed(0) }}%</span>
        <span v-if="i.vsMa20Pct != null" class="muted">距MA20 {{ fmtPct(i.vsMa20Pct) }}</span>
      </div>
    </div>

    <!-- 盘面分析 + 行业热力图（沿用原「行业表现」面板篇幅：16/8 栏，两栏等高 328px；左侧内部滚动） -->
    <el-card shadow="never" class="mb12">
      <template #header>
        <div class="panel-header">
          <div class="heat-dim-title">
            <span class="panel-title">五维热度结构</span>
            <span class="muted">
              全局温度：<b>{{ globalHeatStats.regime }}</b> · 历史分位 <b class="mono">{{ globalHeatStats.percentileText }}</b> · Z-score <b class="mono">{{ globalHeatStats.zscore }}</b>
            </span>
          </div>
          <el-tag v-if="marketDivergence" type="warning" effect="plain">{{ marketDivergence }}</el-tag>
        </div>
      </template>
      <el-row :gutter="12">
        <el-col v-for="item in heatDimensions" :key="item.key" :xs="12" :sm="8" :lg="4" class="heat-dimension">
          <div class="heat-dimension-head"><b>{{ item.label }}</b><strong class="mono">{{ item.value }}</strong></div>
          <el-progress v-if="item.progress != null" :percentage="item.progress" :stroke-width="5" :show-text="false" />
          <small v-if="item.dimDetail">{{ item.dimDetail }}</small>
          <small v-else class="muted">{{ item.desc }}</small>
        </el-col>
      </el-row>
    </el-card>
    <el-row :gutter="12" class="mb12 duo">
      <el-col :xs="24" :lg="16">
        <el-card shadow="never" class="analysis-card fixed-panel">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">盘面分析</span>
              <span class="panel-sub" v-if="meta.analysisTime">
                {{ meta.analysisSource === 'template' ? '规则模板生成' : 'AI 撰写（数据由系统计算）' }} · {{ meta.analysisTime }}
              </span>
            </div>
          </template>
          <div class="an-scroll">
            <div v-if="analysisSections.length" class="analysis-grid">
              <section v-for="s in analysisSections" :key="s.title" class="an-sec">
                <h4>{{ s.title }}</h4>
                <div class="an-body">
                  <template v-for="(blk, bi) in s.blocks" :key="bi">
                    <ul v-if="blk.type === 'ul'">
                      <li v-for="(item, li) in blk.items" :key="li">
                        <template v-for="(seg, si) in item" :key="si">
                          <b v-if="seg.bold">{{ seg.text }}</b>
                          <template v-else>{{ seg.text }}</template>
                        </template>
                      </li>
                    </ul>
                    <p v-else>
                      <template v-for="(seg, si) in blk.segments" :key="si">
                        <b v-if="seg.bold">{{ seg.text }}</b>
                        <template v-else>{{ seg.text }}</template>
                      </template>
                    </p>
                  </template>
                </div>
              </section>
            </div>
            <el-empty v-else :image-size="64" description="暂无分析，生成快照后自动更新" />
            <div v-if="(meta.history || []).length > 1" class="trend-box">
              <h4>近 {{ meta.history.length }} 个交易日热度</h4>
              <div ref="trendRef" class="trend"></div>
            </div>
          </div>
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="8">
        <el-card shadow="never" class="fixed-panel tm-card">
          <template #header>
            <div class="panel-header">
              <span class="panel-title" title="面积=市值/成交额 · 颜色=涨跌幅（红涨绿跌）">行业热力图</span>
              <el-radio-group v-model="tmUnit" size="small">
                <el-radio-button label="industry">行业</el-radio-button>
                <el-radio-button label="stock">个股</el-radio-button>
              </el-radio-group>
            </div>
          </template>
          <SectorTreemap
            v-model:unit="tmUnit"
            :market="market"
            :trade-date="tradeDate"
            :refresh-key="treemapRefreshKey"
            @stock="openTreemapStock"
          />
        </el-card>
      </el-col>
    </el-row>
    <el-card shadow="never" class="mb12">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">板块轮动与领涨主线</span>
          <span class="muted">RPS5/20/60、动量加速度、扩散度、HHI集中度与主线分</span>
        </div>
      </template>
      <el-table v-if="sectorRotationRows.length" :data="sectorRotationRows" size="small" v-loading="rotationLoading">
        <el-table-column label="板块" min-width="140"><template #default="{ row }">{{ row.sectorName || row.name || row.sector || '--' }}</template></el-table-column>
        <el-table-column label="RPS5" width="84" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.rps5, 1) }}</span></template></el-table-column>
        <el-table-column label="RPS20" width="88" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.rps20, 1) }}</span></template></el-table-column>
        <el-table-column label="RPS60" width="88" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.rps60, 1) }}</span></template></el-table-column>
        <el-table-column label="动量加速度" width="110" align="right"><template #default="{ row }"><span class="mono" :class="clsOf(row.momAccel)">{{ fmtSignedFixed(row.momAccel, 2) }}</span></template></el-table-column>
        <el-table-column label="扩散度" width="90" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.breadthDiffusion, 2) }}</span></template></el-table-column>
        <el-table-column label="HHI集中度" width="105" align="right"><template #default="{ row }"><span class="mono">{{ fmtFixed(row.hhiConc, 2) }}</span></template></el-table-column>
        <el-table-column label="主线分" width="88" align="right"><template #default="{ row }"><b class="mono">{{ fmtFixed(row.mainlineScore, 1) }}</b></template></el-table-column>
      </el-table>
      <el-empty v-else-if="!rotationLoading" :description="rotationError ? `板块轮动加载失败：${rotationError}` : '暂无板块轮动数据'" :image-size="55">
        <el-button v-if="rotationError" size="small" type="primary" plain @click="loadSectorRotation">重新加载</el-button>
      </el-empty>
    </el-card>

    <!-- 筛选 + 表格 -->
    <el-card shadow="never">
      <div class="filters" :class="{ 'm-more-open': moreFilters }">
        <el-input v-model="query.keyword" placeholder="代码 / 名称" clearable prefix-icon="Search" class="f-kw" @keyup.enter="search" @clear="search" />
        <div v-if="isMobile" class="m-sortbar">
          <el-select v-model="mSort" class="m-sort-sel" @change="onMobileSort">
            <el-option v-for="o in mSortOptions" :key="o.value" :label="o.label" :value="o.value" />
          </el-select>
          <el-button class="m-ord" @click="toggleMobileOrder">{{ query.order === 'asc' ? '升序 ↑' : '降序 ↓' }}</el-button>
          <el-button class="m-more" :type="activeFilterCount ? 'primary' : ''" plain @click="moreFilters = !moreFilters">筛选{{ activeFilterCount ? ' ' + activeFilterCount : '' }}</el-button>
        </div>
        <el-select v-model="query.industry" multiple collapse-tags collapse-tags-tooltip filterable clearable placeholder="行业" class="f-ind" @change="search">
          <el-option v-for="i in meta.industries || []" :key="i.name" :label="i.name + ' (' + i.count + ')'" :value="i.name" />
        </el-select>
        <el-select v-model="query.capTier" clearable placeholder="市值档" class="f-cap" @change="search">
          <el-option v-for="t in meta.capTiers || []" :key="t.key" :label="t.label" :value="t.key" />
        </el-select>
        <div class="f-range">
          <el-input-number v-model="query.chgMin" :controls="false" placeholder="涨跌≥%" size="default" @change="search" />
          <span class="muted">~</span>
          <el-input-number v-model="query.chgMax" :controls="false" placeholder="≤%" size="default" @change="search" />
        </div>
        <el-select v-model="query.flag" clearable placeholder="快捷筛选" class="f-flag" @change="search">
          <el-option v-for="f in flagOptions" :key="f.value" :label="f.label" :value="f.value" />
        </el-select>
        <div class="f-right">
          <el-button @click="resetFilters">重置</el-button>
          <el-popover v-if="!isMobile" placement="bottom-end" :width="260" trigger="click">
            <template #reference><el-button icon="Setting">列</el-button></template>
            <el-checkbox-group v-model="visibleCols" class="col-picker" @change="saveCols">
              <el-checkbox v-for="c in columns" :key="c.key" :label="c.key">{{ c.label }}</el-checkbox>
            </el-checkbox-group>
          </el-popover>
        </div>
      </div>

      <!-- 手机：卡片列表（点击看详情抽屉） -->
      <div v-if="isMobile" class="m-card-list heat-mlist" v-loading="loading">
        <div v-for="row in rows" :key="row.symbol" class="m-card hm-card" @click="openDetail(row)">
          <div class="hm-top">
            <div class="hm-name">
              <b>{{ row.name }}</b>
              <span class="mono sub">{{ row.symbol }}<template v-if="row.industry"> · {{ row.industry }}</template></span>
            </div>
            <div class="hm-quote">
              <b class="mono">{{ fmtNum(row.last) }}</b>
              <span class="hm-chg mono" :class="'bg-' + clsOf(row.changePct)">{{ fmtPct(row.changePct) }}</span>
            </div>
          </div>
          <div class="hm-meta">
            <span>额 <b class="mono">{{ fmtAmt(row.turnover) }}</b></span>
            <span>换手 <b class="mono">{{ row.turnoverRate == null ? '—' : fmtFixed(row.turnoverRate) + '%' }}</b></span>
            <span>量比 <b class="mono">{{ fmtFixed(row.volumeRatio) }}</b></span>
            <span class="hm-heat">热度 <b class="mono">{{ row.heatScore != null ? row.heatScore.toFixed(1) : '—' }}</b></span>
          </div>
          <el-tag v-if="row.limitFlag" size="small" :type="row.limitFlag > 0 ? 'danger' : 'success'" effect="plain" class="hm-flag">{{ limitLabel(row.limitFlag) }}</el-tag>
        </div>
        <el-empty v-if="!loading && !rows.length" :image-size="64" description="没有符合条件的股票" />
      </div>
      <el-table
        v-else
        v-loading="loading"
        :data="rows"
        size="small"
        stripe
        class="heat-table"
        :default-sort="{ prop: query.sort, order: query.order === 'asc' ? 'ascending' : 'descending' }"
        empty-text="没有符合条件的股票"
        @sort-change="onSort"
        @row-click="openDetail"
      >
        <el-table-column label="股票" min-width="150" fixed="left">
          <template #default="{ row }">
            <div class="sym">{{ row.name }}</div>
            <div class="sub mono">{{ row.symbol }}</div>
          </template>
        </el-table-column>
        <template v-for="c in shownColumns" :key="c.key">
          <el-table-column :prop="c.key" :label="c.label" :min-width="c.width || 90" :align="c.align || 'right'" :sortable="c.sortable === false ? false : 'custom'">
            <template #default="{ row }">
              <span v-if="c.key === 'heatScore'" class="heat-cell">
                <el-progress :percentage="Math.max(0, Math.min(100, row.heatScore || 0))" :stroke-width="6" :show-text="false" class="heat-bar" />
                <span class="mono">{{ row.heatScore != null ? row.heatScore.toFixed(1) : '—' }}</span>
              </span>
              <span v-else :class="[c.color ? clsOf(row[c.key]) : '', c.align === 'left' ? '' : 'mono']">
                {{ c.fmt(row[c.key], row) }}
                <el-tag v-if="c.key === 'changePct' && row.limitFlag" size="small" :type="row.limitFlag > 0 ? 'danger' : 'success'" effect="plain">{{ limitLabel(row.limitFlag) }}</el-tag>
              </span>
            </template>
          </el-table-column>
        </template>
        <el-table-column label="操作" width="120" fixed="right" align="center">
          <template #default="{ row }">
            <el-button link type="primary" @click.stop="goKline(row)">K线</el-button>
            <el-button link type="success" :loading="adding === row.symbol" :disabled="row.inWatchlist" @click.stop="addWatch(row)">{{ row.inWatchlist ? '已加' : '自选' }}</el-button>
          </template>
        </el-table-column>
      </el-table>
      <div class="pager">
        <span class="muted" v-if="total">共 {{ total }} 只 · 数据截至 {{ listSnap || meta.snapTime }}</span>
        <el-pagination
          v-model:current-page="query.pageNum"
          v-model:page-size="query.pageSize"
          :total="total"
          :page-sizes="[20, 50, 100]"
          :layout="isMobile ? 'prev, pager, next' : 'sizes, prev, pager, next, jumper'"
          :pager-count="isMobile ? 5 : 7"
          small
          @current-change="loadList"
          @size-change="search"
        />
      </div>
    </el-card>

    <!-- 详情抽屉：关键指标 + 日K -->
    <el-drawer v-model="detailVisible" :size="isMobile ? '100%' : '520px'" :title="detail ? detail.name + ' ' + detail.symbol : ''" destroy-on-close>
      <template v-if="detail">
        <div class="detail-head">
          <b class="mono big">{{ fmtNum(detail.last) }}</b>
          <span :class="clsOf(detail.changePct)" class="mono">{{ fmtPct(detail.changePct) }}</span>
          <el-tag size="small" effect="plain">{{ detail.industry || '未分类' }}</el-tag>
        </div>
        <div ref="klineRef" class="kline" v-loading="klineLoading"></div>
        <div v-if="klineEmpty" class="muted mb12">暂无该股日K数据，可在 K 线页查看。</div>
        <div v-else-if="klineLast" class="muted mb12">日K 数据截至 {{ klineLast }}<span v-if="klineLast < (meta.tradeDate || '')">（K线库尚未同步到最新交易日，以上方快照为准）</span></div>
        <el-descriptions :column="2" size="small" border>
          <el-descriptions-item v-for="c in columns" :key="c.key" :label="c.label">
            <span :class="c.color ? clsOf(detail[c.key]) : ''">{{ c.key === 'heatScore' ? fmtFixed(detail.heatScore, 1) : c.fmt(detail[c.key], detail) }}</span>
          </el-descriptions-item>
        </el-descriptions>
        <div class="detail-acts">
          <el-button type="primary" icon="TrendCharts" @click="goKline(detail)">K线</el-button>
          <el-button icon="Tickets" @click="goSymbol(detail)">标的详情</el-button>
          <el-button type="success" icon="Star" :loading="adding === detail.symbol" :disabled="detail.inWatchlist" @click="addWatch(detail)">{{ detail.inWatchlist ? '已加入自选' : '加自选' }}</el-button>
        </div>
      </template>
    </el-drawer>
  </div>
</template>

<script setup name="MarketHeat">
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import echarts from '@/utils/echarts'
import { getHeatSnapshotMeta, listHeatSnapshot } from '@/api/market/heatSnapshot'
import { addMarketWatchlist, getKline } from '@/api/market'
import SectorTreemap from './components/SectorTreemap.vue'
import { getSectorRotation } from '@/api/market/phase4Insights'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const route = useRoute()
const router = useRouter()

const MARKETS = ['CN', 'HK', 'US']
const market = ref(MARKETS.includes(String(route.query.market || '').toUpperCase()) ? String(route.query.market).toUpperCase() : 'CN')
const tradeDate = ref('')
const tmUnit = ref((() => { try { return (JSON.parse(localStorage.getItem('sfp.heat.treemap.v2') || '{}') || {}).unit || 'industry' } catch (_e) { return 'industry' } })())
const meta = ref({})
const metaLoading = ref(false)
const loading = ref(false)
const rows = ref([])
const total = ref(0)
const listSnap = ref('')
const adding = ref('')
const isMobile = ref(window.innerWidth < 768)

const query = reactive({
  keyword: '', industry: [], capTier: '', chgMin: undefined, chgMax: undefined, flag: '',
  sort: 'heatScore', order: 'desc', pageNum: 1, pageSize: isMobile.value ? 20 : 50
})

const summary = computed(() => meta.value.summary || {})
const rotationLoading = ref(false)
const rotationError = ref('')
const sectorRotationRows = ref([])
const metaReq = useLatestRequest()
const listReq = useLatestRequest()
const rotationReq = useLatestRequest()

const globalHeatStats = computed(() => {
  const heat = summary.value.heat || {}
  const pct = Number(heat.heatPctile)
  const z = Number(heat.heatZscore)
  return {
    regime: heat.heatRegime || '暂无',
    percentileText: Number.isFinite(pct) ? `${Math.max(0, Math.min(100, Math.round(pct)))}%` : '--',
    zscore: Number.isFinite(z) ? z.toFixed(2) : '--'
  }
})

const heatDimensions = computed(() => {
  const heat = summary.value.heat || {}
  const raw = heat.components || {}
  const pctMap = heat.componentPctiles || {}
  const metaList = [
    { key: 'breadth', label: '市场宽度', desc: '涨跌家数与参与度' },
    { key: 'activity', label: '成交活跃', desc: '量能与换手活跃度' },
    { key: 'momentum', label: '趋势动量', desc: '短中期涨势延续性' },
    { key: 'strength', label: '市场强度', desc: '强势股与新高比例' },
    { key: 'structure', label: '市场结构', desc: '头部集中度与分化' }
  ]
  return metaList.map(({ key, label, desc }) => {
    const v = raw[key]
    const n = Number(v)
    const dimPct = Number(pctMap[key])
    return {
      key,
      label,
      desc,
      value: v == null ? '--' : Number.isFinite(n) ? n.toFixed(2) : v,
      progress: Number.isFinite(n) ? Math.max(0, Math.min(100, Math.round(n))) : null,
      dimDetail: Number.isFinite(dimPct) ? `本维度历史分位 ${Math.round(dimPct)}%` : ''
    }
  })
})
const marketDivergence = computed(() => { const value = summary.value.heat?.divergences; return Array.isArray(value) ? value.join('；') : (value || '') })
async function loadSectorRotation() {
  const { signal, isLatest } = rotationReq.next()
  rotationLoading.value = true
  rotationError.value = ''
  try {
    const res = await getSectorRotation({ market: market.value, tradeDate: tradeDate.value || undefined }, { signal, silent: true })
    if (!isLatest()) return
    const d = res?.data
    sectorRotationRows.value = Array.isArray(d) ? d : (d?.items || d?.rows || [])
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    sectorRotationRows.value = []
    rotationError.value = e?.message || '接口请求失败'
  } finally {
    if (isLatest()) rotationLoading.value = false
  }
}
// 盘中快照超过 15 分钟没更新 → 提示延迟（任务排队/数据源异常时让用户知道不是实时）
const nowTick = ref(Date.now())
const treemapRefreshKey = computed(() => {
  const m = meta.value
  if (!m || !m.snapTime) return ''
  if (m.market && String(m.market).toUpperCase() !== market.value) return ''
  return String(m.snapTime)
})

function resolveMarketSessionStatus(mkt, nowMs, rawStatus) {
  const tzMap = { CN: 'Asia/Shanghai', HK: 'Asia/Hong_Kong', US: 'America/New_York' }
  const timeZone = tzMap[mkt] || 'Asia/Shanghai'
  const date = new Date(nowMs)
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone,
    weekday: 'short',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23'
  }).formatToParts(date)
  const bag = {}
  for (const p of parts) {
    if (p.type !== 'literal') bag[p.type] = p.value
  }
  const wk = bag.weekday
  if (wk === 'Sat' || wk === 'Sun') return { label: '休市', type: 'info' }
  const hh = Number(bag.hour === '24' ? 0 : bag.hour)
  const mm = Number(bag.minute || 0)
  const cur = hh * 60 + mm

  let label = '休市'
  let type = 'info'
  if (mkt === 'CN') {
    if ((cur >= 570 && cur < 690) || (cur >= 780 && cur < 900)) { label = '交易中'; type = 'success' }
    else if (cur >= 690 && cur < 780) { label = '午间休市'; type = 'info' }
    else if (cur >= 540 && cur < 570) { label = '盘前'; type = 'warning' }
    else { label = '休市'; type = 'info' }
  } else if (mkt === 'HK') {
    if ((cur >= 570 && cur < 720) || (cur >= 780 && cur < 960)) { label = '交易中'; type = 'success' }
    else if (cur >= 720 && cur < 780) { label = '午间休市'; type = 'info' }
    else if (cur >= 540 && cur < 570) { label = '盘前'; type = 'warning' }
    else { label = '休市'; type = 'info' }
  } else {
    if (cur >= 570 && cur < 960) { label = '交易中'; type = 'success' }
    else if (cur >= 240 && cur < 570) { label = '盘前'; type = 'warning' }
    else if (cur >= 960 && cur < 1200) { label = '盘后'; type = 'info' }
    else { label = '休市'; type = 'info' }
  }
  // 若后端显式传了 sessionStatus，凌晨非交易时段（未到真实盘前窗口）也强制展示「休市」而非「盘前」
  if (rawStatus && rawStatus !== '盘前') {
    return { label: rawStatus, type: rawStatus === '交易中' ? 'success' : 'info' }
  }
  return { label, type }
}

const marketSessionBadge = computed(() => {
  if (tradeDate.value) return null
  return resolveMarketSessionStatus(market.value, nowTick.value, meta.value?.sessionStatus)
})

const staleMin = computed(() => {
  const st = meta.value.snapTime
  if (!st || meta.value.isFinal || tradeDate.value) return 0
  const t = Date.parse(String(st).replace(' ', 'T') + '+08:00')
  if (!t) return 0
  const m = Math.floor((nowTick.value - t) / 60000)
  return m > 15 ? m : 0
})
const ccy = computed(() => ({ CN: '元', HK: '港元', US: '美元' }[market.value]))

// ---------- 格式化 ----------
function fmtPct(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n)) return '—'
  return `${n > 0 ? '+' : ''}${n.toFixed(2)}%`
}
function fmtFixed(v, d = 2) {
  const n = Number(v)
  return v == null || !Number.isFinite(n) ? '—' : n.toFixed(d)
}
function fmtSignedFixed(v, d = 2) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n)) return '—'
  return `${n > 0 ? '+' : ''}${n.toFixed(d)}`
}
function fmtNum(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n)) return '—'
  return n >= 1000 ? n.toFixed(2).replace(/\B(?=(\d{3})+(?!\d))/g, ',') : n.toFixed(n < 10 ? 3 : 2)
}
function fmtAmt(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n) || n === 0) return '—'
  const a = Math.abs(n)
  if (a >= 1e12) return (n / 1e12).toFixed(2) + '万亿'
  if (a >= 1e8) return (n / 1e8).toFixed(2) + '亿'
  if (a >= 1e4) return (n / 1e4).toFixed(0) + '万'
  return n.toFixed(0)
}
function clsOf(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n) || n === 0) return 'flat'
  return n > 0 ? 'up' : 'down'
}
function limitLabel(f) {
  const l = (summary.value.breadth && summary.value.breadth.limitLabel) || (market.value === 'CN' ? ['涨停', '跌停'] : ['涨超10%', '跌超10%'])
  return f > 0 ? l[0] : l[1]
}

// ---------- 列（可选显示，记忆在本地） ----------
const columns = [
  { key: 'last', label: '现价', fmt: v => fmtNum(v) },
  { key: 'changePct', label: '涨跌幅', fmt: v => fmtPct(v), color: true, width: 120 },
  { key: 'turnover', label: '成交额', fmt: v => fmtAmt(v), width: 100 },
  { key: 'turnoverRate', label: '换手率', fmt: v => (v == null ? '—' : fmtFixed(v) + '%') },
  { key: 'volumeRatio', label: '量比', fmt: v => fmtFixed(v) },
  { key: 'amplitude', label: '振幅', fmt: v => (v == null ? '—' : fmtFixed(v) + '%') },
  { key: 'marketCap', label: '市值', fmt: v => fmtAmt(v), width: 100 },
  { key: 'pe', label: 'PE', fmt: v => (v == null || v <= 0 ? (v == null ? '—' : '亏损') : fmtFixed(v, 1)) },
  { key: 'pb', label: 'PB', fmt: v => fmtFixed(v) },
  { key: 'chg5d', label: '5日涨跌', fmt: v => fmtPct(v), color: true },
  { key: 'chg20d', label: '20日涨跌', fmt: v => fmtPct(v), color: true },
  { key: 'from52wHigh', label: '距52周高', fmt: v => fmtPct(v), width: 100 },
  { key: 'industry', label: '行业', fmt: v => v || '—', align: 'left', width: 110 },
  { key: 'upDays', label: '连涨/跌', fmt: v => (!v ? '—' : v > 0 ? `连涨${v}天` : `连跌${-v}天`), width: 90 },
  { key: 'heatScore', label: '热度分', fmt: v => fmtFixed(v, 1), width: 120 }
]
const COLS_KEY = 'sfp.heat.cols.v1'
const defaultCols = isMobile.value
  ? ['changePct', 'turnover', 'heatScore']
  : ['last', 'changePct', 'turnover', 'turnoverRate', 'volumeRatio', 'marketCap', 'chg5d', 'chg20d', 'from52wHigh', 'industry', 'heatScore']
const visibleCols = ref(loadCols())
function loadCols() {
  try {
    const v = JSON.parse(localStorage.getItem(COLS_KEY) || 'null')
    if (Array.isArray(v) && v.length) return v.filter(k => columns.some(c => c.key === k))
  } catch (_e) { /* ignore */ }
  return [...defaultCols]
}
function saveCols() {
  try { localStorage.setItem(COLS_KEY, JSON.stringify(visibleCols.value)) } catch (_e) { /* ignore */ }
}
const shownColumns = computed(() => columns.filter(c => visibleCols.value.includes(c.key)))

// ---------- 手机：排序/筛选折叠 ----------
const moreFilters = ref(false)
const mSortOptions = [
  { value: 'heatScore', label: '按热度分' },
  { value: 'changePct', label: '按涨跌幅' },
  { value: 'turnover', label: '按成交额' },
  { value: 'turnoverRate', label: '按换手率' },
  { value: 'volumeRatio', label: '按量比' },
  { value: 'marketCap', label: '按市值' }
]
const mSort = ref('heatScore')
function onMobileSort(v) {
  query.sort = v
  search()
}
function toggleMobileOrder() {
  query.order = query.order === 'asc' ? 'desc' : 'asc'
  search()
}
const activeFilterCount = computed(() => [query.industry.length, query.capTier, query.chgMin != null, query.chgMax != null, query.flag].filter(Boolean).length)

const flagOptions = computed(() => [
  { value: 'limitUp', label: market.value === 'CN' ? '涨停' : '涨超10%' },
  { value: 'limitDown', label: market.value === 'CN' ? '跌停' : '跌超10%' },
  { value: 'volSpike', label: '放量（量比≥2.5）' },
  { value: 'near52w', label: '接近52周新高' },
  { value: 'streak', label: '连涨≥3天' }
])

// ---------- 汇总卡 ----------
const cards = computed(() => {
  const s = summary.value
  const b = s.breadth || {}
  const t = s.turnover || {}
  const h = s.heat || {}
  const m = meta.value
  if (!m.snapTime) return []
  const delta = h.delta
  return [
    { key: 'heat', label: '市场热度分', value: fmtFixed(m.heatScore, 1), sub: delta != null ? `较前一交易日 ${delta > 0 ? '+' : ''}${delta.toFixed(1)}` : '0-100，越高越活跃', subCls: clsOf(delta) },
    { key: 'breadth', label: '上涨 / 下跌', value: `${b.advance ?? m.advance} / ${b.decline ?? m.decline}`, sub: `上涨占比 ${fmtFixed(b.advanceRatioPct, 1)}% · 中位数 ${fmtPct(b.medianChangePct)}`, subCls: '' },
    { key: 'limit', label: market.value === 'CN' ? '涨停 / 跌停' : '涨超10% / 跌超10%', value: `${b.limitUp ?? m.limitUp} / ${b.limitDown ?? m.limitDown}`, sub: '点击筛选涨停/大涨股', flag: 'limitUp' },
    { key: 'turnover', label: '成交额', value: fmtAmt(m.turnoverTotal), unit: ccy.value, sub: t.vsAvg5Pct != null ? `较5日均 ${fmtPct(t.vsAvg5Pct)}${!m.isFinal && t.paceVsAvg5Pct != null ? ' · 按进度 ' + fmtPct(t.paceVsAvg5Pct) : ''}` : '5日均数据不足', subCls: clsOf(t.vsAvg5Pct) },
    { key: 'profit', label: '赚钱效应', value: fmtFixed(b.profitEffectPct, 1) + '%', sub: '成交额加权的上涨占比', cls: (b.profitEffectPct || 0) >= 50 ? 'up' : 'down' },
    { key: 'conc', label: 'Top50 成交集中度', value: fmtFixed(s.top50TurnoverSharePct, 1) + '%', sub: s.prevTop50TurnoverSharePct != null ? `前一交易日 ${s.prevTop50TurnoverSharePct.toFixed(1)}%` : `Top10 ${fmtFixed(s.top10TurnoverSharePct, 1)}%` }
  ]
})

const dateOptions = computed(() => (meta.value.history || []).map(h => h.tradeDate))

// ---------- 分析文本（### 小标题分段，结构化安全渲染，无需 v-html） ----------
function parseInlineBold(s) {
  const str = String(s || '')
  const segs = []
  const re = /\*\*(.+?)\*\*/g
  let lastIdx = 0
  let m
  while ((m = re.exec(str)) !== null) {
    if (m.index > lastIdx) {
      segs.push({ text: str.slice(lastIdx, m.index), bold: false })
    }
    segs.push({ text: m[1], bold: true })
    lastIdx = re.lastIndex
  }
  if (lastIdx < str.length) {
    segs.push({ text: str.slice(lastIdx), bold: false })
  }
  return segs.length ? segs : [{ text: '', bold: false }]
}
const analysisSections = computed(() => {
  const text = meta.value.analysis || ''
  if (!text.trim()) return []
  const out = []
  let cur = null
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim()
    const hm = line.match(/^#{2,4}\s*(.+)$/)
    if (hm) {
      cur = { title: hm[1].replace(/\*\*/g, ''), lines: [] }
      out.push(cur)
      continue
    }
    if (!line) continue
    if (!cur) { cur = { title: '概览', lines: [] }; out.push(cur) }
    cur.lines.push(line)
  }
  return out.map(s => {
    const blocks = []
    let listItems = null
    for (const l of s.lines) {
      const li = l.match(/^[-*•]\s+(.*)$/) || l.match(/^\d+[.、)]\s+(.*)$/)
      if (li) {
        if (!listItems) {
          listItems = []
          blocks.push({ type: 'ul', items: listItems })
        }
        listItems.push(parseInlineBold(li[1]))
      } else {
        listItems = null
        blocks.push({ type: 'p', segments: parseInlineBold(l) })
      }
    }
    return { title: s.title, blocks }
  })
})

// ---------- 数据加载 ----------
async function loadMeta() {
  const { isLatest } = metaReq.next()
  metaLoading.value = true
  try {
    const res = await getHeatSnapshotMeta({ market: market.value, tradeDate: tradeDate.value || undefined })
    if (!isLatest()) return
    meta.value = res.data || {}
  } catch (e) {
    if (!isLatest() || isCanceledError(e)) return
    meta.value = {}
  } finally {
    if (isLatest()) metaLoading.value = false
  }
  if (isLatest()) nextTick(renderTrend)
}

async function loadList() {
  const { isLatest } = listReq.next()
  loading.value = true
  try {
    const p = {
      market: market.value,
      tradeDate: tradeDate.value || undefined,
      keyword: query.keyword || undefined,
      industry: query.industry.length ? query.industry.join(',') : undefined,
      capTier: query.capTier || undefined,
      chgMin: query.chgMin ?? undefined,
      chgMax: query.chgMax ?? undefined,
      flag: query.flag || undefined,
      sort: query.sort,
      order: query.order,
      pageNum: query.pageNum,
      pageSize: query.pageSize
    }
    const res = await listHeatSnapshot(p)
    if (!isLatest()) return
    rows.value = res.rows || []
    total.value = res.total || 0
    listSnap.value = res.snapTime || ''
  } catch (e) {
    if (isLatest() && !isCanceledError(e)) { rows.value = []; total.value = 0 }
  } finally {
    if (isLatest()) loading.value = false
  }
}

function search() {
  query.pageNum = 1
  loadList()
}
function reloadAll() {
  loadMeta()
  search()
  loadSectorRotation()
}
function onMarketChange() {
  tradeDate.value = ''
  meta.value = {}
  query.industry = []
  query.capTier = ''
  query.flag = ''
  router.replace({ query: { ...route.query, market: market.value } })
  reloadAll()
}
function resetFilters() {
  Object.assign(query, { keyword: '', industry: [], capTier: '', chgMin: undefined, chgMax: undefined, flag: '', sort: 'heatScore', order: 'desc' })
  mSort.value = 'heatScore'
  search()
}
function toggleFlag(f) {
  query.flag = query.flag === f ? '' : f
  search()
}
function onSort({ prop, order }) {
  if (!order) { query.sort = 'heatScore'; query.order = 'desc' } else { query.sort = prop; query.order = order === 'ascending' ? 'asc' : 'desc' }
  search()
}

// ---------- 热度趋势 ----------
const trendRef = ref(null)
let trendChart = null
function renderTrend() {
  const hist = [...(meta.value.history || [])].reverse()
  if (!trendRef.value || hist.length < 2) return
  if (!trendChart) trendChart = echarts.init(trendRef.value)
  trendChart.setOption({
    grid: { left: 36, right: 12, top: 12, bottom: 24 },
    tooltip: { trigger: 'axis', confine: true },
    xAxis: { type: 'category', data: hist.map(h => h.tradeDate.slice(5)) },
    yAxis: { type: 'value', min: 0, max: 100, splitNumber: 4 },
    series: [{ type: 'line', name: '热度分', smooth: true, symbolSize: 4, areaStyle: { opacity: 0.12 }, data: hist.map(h => Number(h.heatScore.toFixed(1))) }]
  }, true)
}

// ---------- 详情抽屉 ----------
const detailVisible = ref(false)
const detail = ref(null)
const klineRef = ref(null)
const klineLoading = ref(false)
const klineEmpty = ref(false)
const klineLast = ref('')
let klineChart = null
function symbolMarket(row) {
  return (row && row.market) || market.value
}
async function openDetail(row) {
  detail.value = row
  detailVisible.value = true
  klineEmpty.value = false
  klineLast.value = ''
  await nextTick()
  setTimeout(loadDetailKline, 50)
}
// 热力图点击个股：取快照中的完整行再打开详情抽屉
async function openTreemapStock(st) {
  let row = null
  try {
    const res = await listHeatSnapshot({ market: market.value, tradeDate: tradeDate.value || undefined, keyword: st.symbol, pageNum: 1, pageSize: 10 })
    row = (res.rows || []).find(r => r.symbol === st.symbol) || null
  } catch (_e) { /* fall back to tile data */ }
  openDetail(row || { ...st, market: market.value })
}
async function loadDetailKline() {
  const row = detail.value
  if (!row || !klineRef.value) return
  klineLoading.value = true
  try {
    const res = await getKline({ symbol: row.symbol, market: symbolMarket(row), period: 'daily', limit: 120 })
    const ks = ((res.data && (res.data.klines || res.data.rows)) || []).slice(-120)
    if (detail.value !== row || !klineRef.value) return
    if (!ks.length) { klineEmpty.value = true; return }
    klineLast.value = String(ks[ks.length - 1].date).slice(0, 10)
    if (klineChart) klineChart.dispose()
    klineChart = echarts.init(klineRef.value)
    klineChart.setOption({
      grid: isMobile.value ? { left: 44, right: 8, top: 10, bottom: 22 } : { left: 48, right: 12, top: 12, bottom: 24 },
      tooltip: { trigger: 'axis', confine: true },
      dataZoom: isMobile.value ? [{ type: 'inside', start: 50, end: 100 }] : [],
      xAxis: { type: 'category', data: ks.map(k => String(k.date).slice(0, 10)) },
      yAxis: { scale: true },
      series: [{
        type: 'candlestick', name: '日K',
        itemStyle: { color: '#dc2626', color0: '#059669', borderColor: '#dc2626', borderColor0: '#059669' },
        data: ks.map(k => [k.open, k.close, k.low, k.high])
      }]
    })
  } catch (_e) {
    klineEmpty.value = true
  } finally {
    klineLoading.value = false
  }
}
watch(detailVisible, v => {
  if (!v && klineChart) { klineChart.dispose(); klineChart = null }
})

function goKline(row) {
  router.push({ path: '/market/kline', query: { symbol: row.symbol, market: symbolMarket(row), name: row.name || undefined } })
}
function goSymbol(row) {
  router.push({ path: '/market/symbol', query: { symbol: row.symbol, market: symbolMarket(row) } })
}
async function addWatch(row) {
  adding.value = row.symbol
  try {
    await addMarketWatchlist({ symbol: row.symbol, market: symbolMarket(row), groups: '热度' })
    row.inWatchlist = true
    ElMessage.success(`已将 ${row.name || row.symbol} 加入自选`)
  } catch (_e) {
    /* request 拦截器已提示 */
  } finally {
    adding.value = ''
  }
}

function onResize() {
  isMobile.value = window.innerWidth < 768
  trendChart && trendChart.resize()
  klineChart && klineChart.resize()
}
let timer = null
let tickTimer = null
function stopTimers() {
  if (timer) { clearInterval(timer); timer = null }
  if (tickTimer) { clearInterval(tickTimer); tickTimer = null }
}
function startTimers() {
  stopTimers()
  // 盘中自动刷新（快照每 5 分钟生成）；收盘后不再轮询
  tickTimer = setInterval(() => { nowTick.value = Date.now() }, 60 * 1000)
  timer = setInterval(() => {
    if (document.hidden || tradeDate.value || meta.value.isFinal) return
    loadMeta()
    loadList()
  }, 5 * 60 * 1000)
}
onMounted(() => {
  reloadAll()
  window.addEventListener('resize', onResize)
  startTimers()
})
onActivated(() => {
  nowTick.value = Date.now()
  startTimers()
  nextTick(onResize)
})
onDeactivated(() => {
  stopTimers()
  metaReq.cancel()
  listReq.cancel()
  rotationReq.cancel()
})
onBeforeUnmount(() => {
  window.removeEventListener('resize', onResize)
  stopTimers()
  metaReq.cancel()
  listReq.cancel()
  rotationReq.cancel()
  trendChart && trendChart.dispose()
  klineChart && klineChart.dispose()
})
</script>

<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.heat-page {
  .heat-dimension { margin-bottom: 8px; }
  .heat-dim-title { display: flex; align-items: baseline; flex-wrap: wrap; gap: 10px; }
  .heat-dimension-head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px; }
  .heat-dimension small { display: block; margin-top: 4px; color: var(--el-text-color-secondary); }
  --up: var(--stat-up, #dc2626);
  --down: var(--stat-down, #059669);
  .page-hero { display: flex; justify-content: space-between; align-items: flex-start; flex-wrap: wrap; gap: 12px; margin-bottom: 14px;
    h2 { margin: 0 0 4px; font-size: 20px; }
    p { margin: 0; color: var(--el-text-color-secondary); font-size: 13px; display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
    .acts { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  }
  .mb12 { margin-bottom: 12px; }
  .mono { font-family: 'SF Mono', Menlo, Consolas, monospace; font-variant-numeric: tabular-nums; }
  .up { color: var(--up); }
  .down { color: var(--down); }
  .flat { color: var(--el-text-color-secondary); }
  .muted { color: var(--el-text-color-secondary); font-size: 12px; }
  .stat-card { margin-bottom: 12px; :deep(.el-card__body) { padding: 12px 14px; }
    &.clickable { cursor: pointer; }
    &.active { box-shadow: 0 0 0 2px var(--el-color-primary) inset; }
    .stat-label { font-size: 12px; color: var(--el-text-color-secondary); }
    .stat-num { font-size: 22px; font-weight: 700; margin: 4px 0 2px; white-space: nowrap; small { font-size: 12px; font-weight: 400; color: var(--el-text-color-secondary); } }
    .stat-sub { font-size: 12px; color: var(--el-text-color-secondary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
      &.up { color: var(--up); } &.down { color: var(--down); } }
  }
  .index-strip { display: flex; flex-wrap: wrap; gap: 8px 20px; padding: 10px 14px; border: 1px solid var(--el-border-color-lighter); border-radius: 8px; background: var(--el-bg-color);
    .idx { display: flex; gap: 8px; align-items: baseline; font-size: 13px; }
    .idx-name { font-weight: 600; white-space: nowrap; }
  }
  .panel-header { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
  .panel-title { font-weight: 600; }
  .panel-sub { font-size: 12px; color: var(--el-text-color-secondary); }
  .fixed-panel { height: var(--duo-h, 680px); display: flex; flex-direction: column;
    :deep(.el-card__header) { flex: none; padding: 10px 14px; }
    :deep(.el-card__body) { flex: 1; min-height: 0; padding: 10px 12px; display: flex; flex-direction: column; }
  }
  .duo { --duo-h: 328px; } /* = 原「行业表现」面板高度（before-treemap 版本实测 328px） */
  .an-scroll { flex: 1; min-height: 0; overflow-y: auto; padding-right: 4px; }
  .trend-box { margin-top: 14px; h4 { margin: 0 0 6px; font-size: 14px; padding-left: 8px; border-left: 3px solid var(--el-color-primary); } }
  .analysis-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px 20px; }
  .an-sec { min-width: 0;
    h4 { margin: 0 0 6px; font-size: 14px; padding-left: 8px; border-left: 3px solid var(--el-color-primary); }
    .an-body { font-size: 13px; line-height: 1.75; color: var(--el-text-color-regular);
      :deep(p) { margin: 0 0 4px; } :deep(ul) { margin: 0 0 4px; padding-left: 18px; } }
  }
  .trend { height: 160px; }
  .filters { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 10px; align-items: center;
    .f-kw { width: 180px; } .f-ind { width: 220px; } .f-cap { width: 160px; } .f-flag { width: 150px; }
    .f-range { display: flex; align-items: center; gap: 4px; :deep(.el-input-number) { width: 86px; } }
    .f-right { margin-left: auto; display: flex; gap: 8px; }
  }
  .col-picker { display: grid; grid-template-columns: 1fr 1fr; }
  .heat-table { cursor: pointer;
    .sym { font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .sub { color: var(--el-text-color-secondary); font-size: 12px; }
  }
  .heat-cell { display: inline-flex; align-items: center; gap: 6px; justify-content: flex-end; width: 100%; .heat-bar { width: 50px; } }
  .pager { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 10px; }
  .detail-head { display: flex; align-items: baseline; gap: 12px; margin-bottom: 8px; .big { font-size: 22px; } }
  .kline { height: 240px; margin-bottom: 12px; }
  .detail-acts { display: flex; gap: 8px; flex-wrap: wrap; margin-top: 14px; }
}
@include m.phone {
  .heat-page {
    .page-hero { margin-bottom: 10px; gap: 8px;
      h2 { font-size: var(--m-fs-xl); }
      p { font-size: var(--m-fs-sm); line-height: 1.6; }
      .acts { width: 100%; display: grid; grid-template-columns: 1fr auto; gap: 8px;
        .el-radio-group { display: flex; :deep(.el-radio-button) { flex: 1; } :deep(.el-radio-button__inner) { width: 100%; height: var(--m-tap); line-height: calc(var(--m-tap) - 2px); padding-top: 0; padding-bottom: 0; } }
        .el-select { grid-column: 1 / -1; width: 100% !important; order: 3; }
        > .el-button { height: var(--m-tap); }
      }
    }
    .mb12 { margin-bottom: 10px; }
    /* 汇总卡：两列紧凑 */
    .stat-card { margin-bottom: 8px; :deep(.el-card__body) { padding: 10px 12px !important; }
      .stat-num { font-size: 18px; }
      .stat-sub { font-size: var(--m-fs-xs); }
    }
    /* 指数条：横向滑动 */
    .index-strip { flex-wrap: nowrap; overflow-x: auto; -webkit-overflow-scrolling: touch; gap: 8px; padding: 8px 10px; scrollbar-width: none;
      &::-webkit-scrollbar { display: none; }
      .idx { flex: none; flex-direction: column; gap: 2px; padding-right: 10px; border-right: 1px solid var(--el-border-color-lighter); &:last-child { border-right: 0; } }
      .muted { font-size: var(--m-fs-xs); }
    }
    .analysis-grid { grid-template-columns: 1fr; }
    .duo .el-col + .el-col { margin-top: 10px; }
    .analysis-card.fixed-panel { height: auto; max-height: 420px; }
    .tm-card.fixed-panel { height: 340px; }
    .trend { height: 150px; }
    /* 筛选：关键词 + 排序条常显，其余折叠 */
    .filters { gap: 8px;
      .f-kw { width: 100%; }
      .f-ind, .f-cap, .f-range, .f-flag { display: none; }
      .f-right { display: none; }
      &.m-more-open { .f-ind, .f-cap, .f-flag { display: block; width: calc(50% - 4px); } .f-range { display: flex; width: calc(50% - 4px); :deep(.el-input-number) { flex: 1; width: auto; } } .f-right { display: flex; margin-left: 0; width: 100%; .el-button { flex: 1; } } }
    }
    .m-sortbar { display: flex; gap: 8px; width: 100%;
      .m-sort-sel { flex: 1; }
      .el-button { margin-left: 0; height: 32px; }
    }
    /* 卡片列表 */
    .heat-mlist { min-height: 120px; }
    .hm-card { position: relative; padding: 10px 12px; cursor: pointer; -webkit-tap-highlight-color: transparent;
      &:active { background: var(--el-fill-color-light); }
    }
    .hm-top { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
    .hm-name { min-width: 0; display: flex; flex-direction: column; gap: 2px;
      b { font-size: var(--m-fs-md); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
      .sub { font-size: var(--m-fs-xs); color: var(--el-text-color-secondary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    }
    .hm-quote { flex: none; display: flex; align-items: center; gap: 8px;
      > b { font-size: var(--m-fs-md); }
    }
    .hm-chg { min-width: 74px; text-align: center; padding: 4px 6px; border-radius: 6px; font-size: 13px; font-weight: 600; color: #fff;
      &.bg-up { background: var(--up); } &.bg-down { background: var(--down); } &.bg-flat { background: var(--el-fill-color-dark); color: var(--el-text-color-regular); }
    }
    .hm-meta { display: flex; gap: 4px 12px; flex-wrap: wrap; margin-top: 6px; font-size: var(--m-fs-xs); color: var(--el-text-color-secondary);
      b { color: var(--el-text-color-regular); font-weight: 500; }
      .hm-heat { margin-left: auto; b { color: var(--el-color-primary); font-weight: 600; } }
    }
    .hm-flag { position: absolute; top: -6px; left: 10px; transform: scale(.9); transform-origin: left top; }
    .pager { justify-content: center; .muted { width: 100%; text-align: center; } }
    .detail-head { flex-wrap: wrap; }
    .kline { height: 240px; }
    .detail-acts .el-button { flex: 1; min-height: var(--m-tap); margin-left: 0; }
    :deep(.el-descriptions__label) { width: 72px; }
  }
}
</style>
