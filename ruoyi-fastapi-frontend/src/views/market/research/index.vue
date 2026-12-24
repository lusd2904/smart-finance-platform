<template>
  <div class="app-container research-page">
    <div class="page-hero">
      <div>
        <h2>{{ marketTitle }}研究</h2>
        <p>
          {{ marketTitle }}公司六维评分（估值 / 成长 / 财务 / 回报 / 护城河 / 催化剂，满分 30；金额 {{ currencyUnit }}）。
          <span v-if="batch">当前批次 {{ batch.batchCode }} · 数据日期 {{ batch.asOfDate }} · {{ batch.companyCount }} 家</span>
        </p>
      </div>
      <div class="acts">
        <el-radio-group v-model="indexCode" @change="onIndexChange">
          <el-radio-button label="SP500">标普500</el-radio-button>
          <el-radio-button label="NDX100_EX_SP">纳指100（非标普）</el-radio-button>
          <el-radio-button label="HK_CORE">港股核心</el-radio-button>
          <el-radio-button label="CN_CORE">A股核心</el-radio-button>
        </el-radio-group>
        <el-select v-model="batchId" placeholder="最新批次" clearable class="batch-sel" style="width: 210px" @change="reloadAll">
          <el-option v-for="b in batches" :key="b.batchId" :label="b.batchCode + ' (' + b.asOfDate + ')'" :value="b.batchId" />
        </el-select>
        <el-button icon="Document" @click="overviewVisible = true" :disabled="!overviewMd">研究总览</el-button>
        <el-button icon="Calendar" @click="calendarOpen = true; loadEarningsCalendar()">财报日历</el-button>
        <el-button icon="Refresh" :loading="loading" @click="reloadAll">刷新</el-button>
      </div>
    </div>

    <el-row :gutter="16" class="mb16">
      <el-col :xs="12" :sm="6" v-for="r in ratingCards" :key="r.rating">
        <el-card shadow="never" class="stat-card" :class="{ active: query.rating === r.rating }" @click="toggleRating(r.rating)">
          <div class="stat-label"><el-tag size="small" :type="ratingType(r.rating)" effect="dark">{{ r.rating }}</el-tag></div>
          <div class="stat-num">{{ r.cnt }}<small> 家</small></div>
          <div class="stat-sub">平均分 {{ r.avgScore != null ? r.avgScore : '--' }} · 占比 {{ pct(r.cnt, sectorStat.total) }}</div>
        </el-card>
      </el-col>
    </el-row>

    <el-row :gutter="16" class="mb16">
      <el-col :xs="24" :lg="8">
        <el-card shadow="never">
          <template #header><span class="panel-title">评级分布</span></template>
          <div ref="pieRef" v-loading="chartLoading" class="chart"></div>
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="16">
        <el-card shadow="never">
          <template #header>
            <div class="panel-header">
              <span class="panel-title">行业 × 评级</span>
              <span class="panel-sub">点击柱子按行业筛选</span>
            </div>
          </template>
          <div ref="barRef" v-loading="chartLoading" class="chart"></div>
        </el-card>
      </el-col>
    </el-row>

    <el-card shadow="never">
      <el-form :inline="true" :model="query" class="filter-form" @submit.prevent>
        <el-form-item label="关键字">
          <el-input v-model="query.keyword" placeholder="代码 / 公司名 / 子行业" clearable style="width: 200px" @keyup.enter="search" @clear="search" />
        </el-form-item>
        <el-form-item label="行业">
          <el-select v-model="query.sector" placeholder="全部行业" clearable style="width: 150px" @change="search">
            <el-option v-for="s in sectorStat.sectors || []" :key="s.sector" :label="s.sector + ' (' + s.cnt + ')'" :value="s.sector" />
          </el-select>
        </el-form-item>
        <el-form-item label="评级">
          <el-select v-model="query.rating" placeholder="全部评级" clearable style="width: 140px" @change="search">
            <el-option v-for="r in ratingOrder" :key="r" :label="r" :value="r" />
          </el-select>
        </el-form-item>
        <el-form-item v-if="isPhone" label="排序">
          <div class="m-sortrow">
            <el-select v-model="mSort" @change="onMobileSort">
              <el-option v-for="o in mSortOptions" :key="o.value" :label="o.label" :value="o.value" />
            </el-select>
            <el-button @click="toggleMobileOrder">{{ query.order === 'asc' ? '升序 ↑' : '降序 ↓' }}</el-button>
          </div>
        </el-form-item>
        <el-form-item class="form-btns">
          <el-button type="primary" icon="Search" @click="search">查询</el-button>
          <el-button icon="RefreshLeft" @click="resetFilters">重置</el-button>
        </el-form-item>
      </el-form>

      <div v-if="isPhone" class="m-card-list rs-mlist" v-loading="loading">
        <div v-for="row in rows" :key="row.symbol" class="m-card rs-card" @click="openDetail(row)">
          <div class="rs-top">
            <span class="rs-rank mono">#{{ row.rankNo }}</span>
            <div class="rs-name">
              <b><span class="mono">{{ row.symbol }}</span> {{ row.nameCn || row.nameEn }}<el-icon v-if="row.hasFeatured" class="star"><StarFilled /></el-icon></b>
              <span class="sub">{{ row.sector }}<template v-if="row.subIndustry"> · {{ row.subIndustry }}</template></span>
            </div>
            <div class="rs-score">
              <el-tag size="small" :type="ratingType(row.rating)">{{ row.rating }}</el-tag>
              <span><b class="mono">{{ num(row.totalScore, 0) }}</b>/30</span>
            </div>
          </div>
          <div class="rs-kv">
            <div><span>现价</span><b class="mono">{{ num(row.price) }}</b></div>
          <div><span>市值(十亿{{ currencyUnit }})</span><b class="mono">{{ num(row.marketCapB, 1) }}</b></div>
            <div><span>远期PE</span><b class="mono">{{ num(row.fwdPe, 1) }}</b></div>
            <div><span>营收增速</span><b class="mono" :class="sign(row.revGrowth)">{{ pctv(row.revGrowth) }}</b></div>
            <div><span>1年涨跌</span><b class="mono" :class="sign(row.chg1y)">{{ pctv(row.chg1y) }}</b></div>
            <div><span>目标空间</span><b class="mono" :class="sign(row.targetUpside)">{{ pctv(row.targetUpside) }}</b></div>
          </div>
          <div class="rs-foot">
            <span class="sub">下次财报 {{ row.nextEarnings || '--' }}</span>
            <el-button size="small" type="success" plain :disabled="!row.hasKline" @click.stop="goKline(row)">K线</el-button>
          </div>
        </div>
        <el-empty v-if="!loading && !rows.length" :image-size="64" description="没有匹配的公司" />
      </div>
      <el-table v-else :data="rows" v-loading="loading" stripe highlight-current-row @row-click="openDetail"
                @sort-change="onSort" :default-sort="{ prop: 'rankNo', order: 'ascending' }" class="research-table">
        <el-table-column prop="rankNo" label="排名" width="76" sortable="custom" align="center" fixed />
        <el-table-column label="代码" width="96" fixed prop="symbol" sortable="custom">
          <template #default="{ row }">
            <span class="sym">{{ row.symbol }}</span>
            <el-tooltip v-if="row.hasFeatured" content="精选深度报告（Top30）" placement="top"><el-icon class="star"><StarFilled /></el-icon></el-tooltip>
          </template>
        </el-table-column>
        <el-table-column label="公司" min-width="170" show-overflow-tooltip>
          <template #default="{ row }">{{ row.nameCn || row.nameEn }}<span class="sub" v-if="row.nameCn"> {{ row.nameEn }}</span></template>
        </el-table-column>
        <el-table-column prop="sector" label="行业" width="90" />
        <el-table-column prop="subIndustry" label="子行业" min-width="130" show-overflow-tooltip />
        <el-table-column label="评级" width="100" align="center">
          <template #default="{ row }"><el-tag size="small" :type="ratingType(row.rating)">{{ row.rating }}</el-tag></template>
        </el-table-column>
        <el-table-column prop="totalScore" label="总分" width="80" sortable="custom" align="center">
          <template #default="{ row }"><strong>{{ num(row.totalScore, 0) }}</strong></template>
        </el-table-column>
        <el-table-column label="现价" width="90" align="right"><template #default="{ row }">{{ num(row.price) }}</template></el-table-column>
        <el-table-column prop="marketCapB" :label="'市值(十亿' + currencyUnit + ')'" width="135" sortable="custom" align="right">
          <template #default="{ row }">{{ num(row.marketCapB, 1) }}</template>
        </el-table-column>
        <el-table-column prop="fwdPe" label="远期PE" width="92" sortable="custom" align="right">
          <template #default="{ row }">{{ num(row.fwdPe, 1) }}</template>
        </el-table-column>
        <el-table-column prop="revGrowth" label="营收增速" width="100" sortable="custom" align="right">
          <template #default="{ row }"><span :class="sign(row.revGrowth)">{{ pctv(row.revGrowth) }}</span></template>
        </el-table-column>
        <el-table-column prop="offHigh" label="距52周高" width="100" sortable="custom" align="right">
          <template #default="{ row }"><span :class="sign(row.off52wHigh)">{{ pctv(row.off52wHigh) }}</span></template>
        </el-table-column>
        <el-table-column prop="chg1y" label="1年涨跌" width="96" sortable="custom" align="right">
          <template #default="{ row }"><span :class="sign(row.chg1y)">{{ pctv(row.chg1y) }}</span></template>
        </el-table-column>
        <el-table-column prop="targetUpside" label="目标空间" width="100" sortable="custom" align="right">
          <template #default="{ row }"><span :class="sign(row.targetUpside)">{{ pctv(row.targetUpside) }}</span></template>
        </el-table-column>
        <el-table-column prop="nextEarnings" label="下次财报" width="110" sortable="custom" />
        <el-table-column label="文本变化度" width="140" align="right"><template #default="{ row }"><el-button link type="primary" @click.stop="loadFilingDiff(row)">{{ field(filingDiffBySymbol[row.symbol], 'textChangeScore') ?? '查看' }}</el-button></template></el-table-column>
        <el-table-column label="操作" width="120" fixed="right" align="center">
          <template #default="{ row }">
            <el-button link type="primary" @click.stop="openDetail(row)">报告</el-button>
            <el-button link type="success" :disabled="!row.hasKline" @click.stop="goKline(row)">K线</el-button>
          </template>
        </el-table-column>
      </el-table>
      <pagination v-show="total > 0" :total="total" v-model:page="query.pageNum" v-model:limit="query.pageSize"
                  :page-sizes="[20, 50, 100, 600]" @pagination="loadList" />
    </el-card>

    <el-drawer v-model="detailVisible" :size="isPhone ? '92%' : '62%'" :direction="isPhone ? 'btt' : 'rtl'" :title="detailTitle" destroy-on-close @opened="renderRadar">
      <div v-loading="detailLoading" class="detail">
        <template v-if="detail">
          <div class="detail-head">
            <el-tag :type="ratingType(detail.company.rating)" effect="dark">{{ detail.company.rating }}</el-tag>
            <span class="score">总分 <b>{{ num(detail.company.totalScore, 0) }}</b> / 30</span>
            <span class="muted">排名 #{{ detail.company.rankNo }} · {{ detail.company.sector }} · {{ detail.company.subIndustry }}</span>
            <span class="grow"></span>
            <el-button size="small" type="success" icon="TrendCharts" :disabled="!detail.company.hasKline" @click="goKline(detail.company)">K线</el-button>
            <el-button size="small" icon="Tickets" :disabled="!detail.company.hasKline" @click="goSymbol(detail.company)">标的详情</el-button>
          </div>
          <el-alert v-if="!detail.company.hasKline" type="info" :closable="false" show-icon class="mb12"
                    title="该代码暂未接入行情库，K 线不可用" />
          <el-card shadow="never" class="mb12">
            <template #header>
              <div class="panel-header">
                <span>财报文本变化度（Lazy Prices）</span>
                <el-button size="small" :loading="filingDiffLoading" @click="loadFilingDiff(detail.company)">加载 / 刷新</el-button>
              </div>
            </template>
            <el-descriptions v-if="filingDiffBySymbol[detail.company.symbol]" :column="isPhone ? 1 : 3" size="small" border>
              <el-descriptions-item label="Text Change Score">{{ filingDiffBySymbol[detail.company.symbol].textChangeScore ?? '--' }}</el-descriptions-item>
              <el-descriptions-item label="Cosine Similarity">{{ filingDiffBySymbol[detail.company.symbol].cosineSimilarity ?? '--' }}</el-descriptions-item>
              <el-descriptions-item label="Risk Tone Δ">{{ filingDiffBySymbol[detail.company.symbol].riskToneDelta ?? '--' }}</el-descriptions-item>
            </el-descriptions>
            <el-alert
              v-else-if="filingDiffErrorMap[detail.company.symbol]"
              type="warning"
              show-icon
              :closable="false"
              :title="`财报文本变化度加载失败：${filingDiffErrorMap[detail.company.symbol]}`"
            >
              <template #default>
                <el-button link type="primary" size="small" @click="loadFilingDiff(detail.company)">重试</el-button>
              </template>
            </el-alert>
            <el-empty v-else-if="filingDiffLoadedMap[detail.company.symbol]" :image-size="42" description="暂无财报文本变化数据" />
          </el-card>
          <el-row :gutter="16">
            <el-col :xs="24" :md="10"><div ref="radarRef" class="radar"></div></el-col>
            <el-col :xs="24" :md="14">
              <el-descriptions :column="isPhone ? 1 : 2" size="small" border>
                <el-descriptions-item label="现价">{{ num(detail.company.price) }}</el-descriptions-item>
                <el-descriptions-item :label="'市值(十亿' + currencyUnit + ')'">{{ num(detail.company.marketCapB, 1) }}</el-descriptions-item>
                <el-descriptions-item label="远期PE">{{ num(detail.company.fwdPe, 1) }}</el-descriptions-item>
                <el-descriptions-item label="TTM PE">{{ num(detail.company.ttmPe, 1) }}</el-descriptions-item>
                <el-descriptions-item label="历史PE">{{ detail.company.histPe || '--' }}</el-descriptions-item>
                <el-descriptions-item label="EV/EBITDA">{{ num(detail.company.evEbitda, 1) }}</el-descriptions-item>
                <el-descriptions-item label="营收增速">{{ pctv(detail.company.revGrowth) }}</el-descriptions-item>
                <el-descriptions-item label="EPS增速">{{ pctv(detail.company.epsGrowth) }}</el-descriptions-item>
                <el-descriptions-item label="营业利润率">{{ pctv(detail.company.opMargin) }}</el-descriptions-item>
                <el-descriptions-item label="FCF收益率">{{ pctv(detail.company.fcfYield) }}</el-descriptions-item>
                <el-descriptions-item label="净负债/EBITDA">{{ num(detail.company.netDebtEbitda, 2) }}</el-descriptions-item>
                <el-descriptions-item label="股息率">{{ detail.company.divYieldPct != null ? num(detail.company.divYieldPct) + '%' : '--' }}</el-descriptions-item>
                <el-descriptions-item label="目标价">{{ num(detail.company.targetPrice) }}（{{ pctv(detail.company.targetUpside) }}）</el-descriptions-item>
                <el-descriptions-item label="分析师评级">{{ detail.company.analystRating || '--' }}</el-descriptions-item>
                <el-descriptions-item label="1年 / 5年">{{ pctv(detail.company.chg1y) }} / {{ pctv(detail.company.chg5y) }}</el-descriptions-item>
                <el-descriptions-item label="下次财报">{{ detail.company.nextEarnings || '--' }}</el-descriptions-item>
              </el-descriptions>
            </el-col>
          </el-row>
          <div class="conclusion" v-if="detail.company.conclusion"><b>结论：</b>{{ detail.company.conclusion }}</div>
          <div class="conclusion" v-if="detail.company.actionPlan"><b>操作建议：</b>{{ detail.company.actionPlan }}</div>
          <div class="conclusion" v-if="detail.company.accountRule"><b>账户规则：</b>{{ detail.company.accountRule }}</div>

          <el-card v-if="detail.financials && detail.financials.length" shadow="never" class="mt12">
            <template #header><div class="panel-header"><span>结构化财报三表与 EPS 预期差</span><el-button size="small" @click="versionsOpen = true; loadVersions(detail.company.symbol)">版本历史</el-button></div></template>
            <el-table :data="detail.financials" size="small" border>
              <el-table-column prop="periodEnd" label="报告期" width="102" />
              <el-table-column prop="filed_date" label="披露日期" width="108"><template #default="{ row }">{{ row.filed_date || row.filedDate || '--' }}</template></el-table-column>
              <el-table-column label="期别" width="70">
                <template #default="{ row }">{{ row.fiscalPeriod || row.periodType }}</template>
              </el-table-column>
              <el-table-column label="营收(亿)" width="96" align="right">
                <template #default="{ row }">{{ fmtYi(row.revenue) }}</template>
              </el-table-column>
              <el-table-column label="营收YoY" width="84" align="right">
                <template #default="{ row }"><span :class="sign(row.revenueYoy)">{{ num(row.revenueYoy, 1) }}%</span></template>
              </el-table-column>
              <el-table-column label="净利(亿)" width="96" align="right">
                <template #default="{ row }">{{ fmtYi(row.netIncome) }}</template>
              </el-table-column>
              <el-table-column label="毛利率" width="76" align="right">
                <template #default="{ row }">{{ num(row.grossMargin, 1) }}%</template>
              </el-table-column>
              <el-table-column label="FCF(亿)" width="88" align="right">
                <template #default="{ row }">{{ fmtYi(row.freeCashFlow) }}</template>
              </el-table-column>
              <el-table-column label="EPS / 预期差" min-width="115" align="right">
                <template #default="{ row }">
                  {{ num(row.epsActual, 2) }}
                  <span v-if="row.epsSurprisePct != null" :class="sign(row.epsSurprisePct)">({{ num(row.epsSurprisePct, 1) }}%)</span>
                </template>
              </el-table-column>
              <el-table-column label="F-score" width="78" align="right"><template #default="{ row }">{{ row.fScore ?? row.piotroskiFScore ?? '--' }}</template></el-table-column>
              <el-table-column label="应计比率" width="92" align="right"><template #default="{ row }">{{ pctv(row.accruals) }}</template></el-table-column>
              <el-table-column label="OCF/净利" width="92" align="right"><template #default="{ row }">{{ num(row.ocfToNi, 2) }}</template></el-table-column>
              <el-table-column prop="source" label="来源" width="82" />
            </el-table>
          </el-card>

          <el-card v-if="detail.debate" shadow="never" class="mt12">
            <template #header>
              <div class="panel-header">
                <span>Bull / Bear / Risk 多角色投研辩论</span>
                <span>
                  <el-tag size="small" type="primary">{{ detail.debate.verdict || '--' }} · {{ detail.debate.confidence ?? '--' }}分</el-tag>
                  <el-tag size="small" class="ml4" :type="detail.debate.citationValid && detail.debate.numberCheckPassed ? 'success' : 'warning'">
                    {{ detail.debate.citationValid && detail.debate.numberCheckPassed ? '引用与数字核验通过' : '部分声明已降权' }}
                  </el-tag>
                </span>
              </div>
            </template>
            <el-alert v-if="detailHallucinationWarnings.length"
                      type="warning" :closable="false" class="mb8"
                      :title="detailHallucinationWarnings.join('；')" />
            <div class="debate-grid">
              <div class="debate-box bull" v-if="detail.debate.bull"><b>看多 (Bull)：</b>{{ cleanCitationText(detail.debate.bull.thesis) }}</div>
              <div class="debate-box bear" v-if="detail.debate.bear"><b>看空质疑 (Bear)：</b>{{ cleanCitationText(detail.debate.bear.thesis) }}</div>
              <div class="debate-box risk" v-if="detail.debate.risk"><b>风控裁决 (Risk)：</b>{{ cleanCitationText(detail.debate.risk.thesis) }}</div>
            </div>
          </el-card>

          <el-tabs v-model="reportTab" class="mt12" v-if="detail.reports && detail.reports.length">
            <el-tab-pane v-for="(rp, i) in detail.reports" :key="rp.reportType" :name="String(i)" :label="reportLabel(rp.reportType)">
              <div class="report-src muted">来源：{{ rp.sourceDoc }}</div>
              <div class="markdown-body"><MarkdownRender :content="rp.contentMd || ''" :is-dark="isDark" :custom-markdown-it="disableMathMarkdownIt" /></div>
            </el-tab-pane>
          </el-tabs>
          <el-empty v-else description="暂无文字报告" />

          <div v-if="detail.history && detail.history.length > 1" class="mt12">
            <div class="panel-title mb8">历史批次</div>
            <el-table :data="detail.history" size="small" class="hist-table">
              <el-table-column prop="asOfDate" label="日期" width="120" />
              <el-table-column prop="batchCode" label="批次" min-width="180" />
              <el-table-column prop="rankNo" label="排名" width="80" />
              <el-table-column prop="rating" label="评级" width="110" />
              <el-table-column prop="totalScore" label="总分" width="80" />
            </el-table>
          </div>
        </template>
      </div>
    </el-drawer>
    <el-drawer v-model="calendarOpen" title="财报日历" :size="isPhone ? '92%' : '560px'" :direction="isPhone ? 'btt' : 'rtl'">
      <el-table :data="earningsRows" size="small" border><el-table-column prop="symbol" label="代码" width="100"/><el-table-column prop="nameCn" label="公司" min-width="120"/><el-table-column prop="expectedDate" label="财报日期" width="120"/><el-table-column prop="fiscalPeriod" label="财报期" width="100"/></el-table>
    </el-drawer>
    <el-drawer v-model="versionsOpen" title="研究版本历史" :size="isPhone ? '92%' : '560px'" :direction="isPhone ? 'btt' : 'rtl'">
      <el-table :data="versionRows" size="small" border><el-table-column prop="versionNo" label="版本" width="90"/><el-table-column prop="createTime" label="生成时间" width="160"/><el-table-column prop="batchId" label="批次" width="130"/><el-table-column prop="conclusion" label="结论" min-width="180" show-overflow-tooltip/></el-table>
    </el-drawer>

    <el-dialog v-model="overviewVisible" title="研究总览" width="70%" top="5vh">
      <div class="markdown-body overview"><MarkdownRender :content="overviewMd || ''" :is-dark="isDark" :custom-markdown-it="disableMathMarkdownIt" /></div>
    </el-dialog>
  </div>
</template>

<script setup name="MarketResearchIndex">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useDark } from '@vueuse/core'
import { MarkdownRender } from 'markstream-vue'
import 'markstream-vue/index.css'
import echarts from '@/utils/echarts'
import { useIsPhone } from '@/composables/useIsPhone'
import { listResearch, listResearchBatches, getResearchSectors, getResearchDetail, getResearchEarningsCalendar, getResearchVersions } from '@/api/market/research'
import { getFilingDiff, field } from '@/api/market/phase5Signals'
import { RESEARCH_RATING_COLOR, getResearchRatingTagType } from '@/utils/symbolKey'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'

const router = useRouter()
const route = useRoute()
const isDark = useDark()

const RATING_ORDER = ['建议买入', '逢低关注', '持有观望', '不建议买入']
const RATING_COLOR = RESEARCH_RATING_COLOR
const ratingOrder = RATING_ORDER

const marketCode = computed(() => String(route.query.market || '').toUpperCase())
const initialIndex = route.query.index || ({ HK: 'HK_CORE', CN: 'CN_CORE', US: 'SP500' }[marketCode.value] || 'SP500')
const indexCode = ref(['SP500', 'NDX100_EX_SP', 'HK_CORE', 'CN_CORE'].includes(initialIndex) ? initialIndex : 'SP500')
const loadedIndexCode = ref(indexCode.value)
const marketTitle = computed(() => ({ HK_CORE: '港股', CN_CORE: 'A股' }[loadedIndexCode.value] || '美股'))
const currencyUnit = computed(() => ({ HK_CORE: 'HKD', CN_CORE: 'CNY' }[loadedIndexCode.value] || 'USD'))
const batchId = ref(null)
const batches = ref([])
const batch = ref(null)
const overviewMd = ref('')
const overviewVisible = ref(false)
const loading = ref(false)
const chartLoading = ref(false)
const rows = ref([])
const total = ref(0)
const sectorStat = ref({ sectors: [], ratings: [], total: 0 })
const isPhone = useIsPhone()
const query = reactive({ keyword: '', sector: '', rating: '', sortBy: 'rankNo', order: 'asc', pageNum: 1, pageSize: 20 })

const detailVisible = ref(false)
const detailLoading = ref(false)
const detail = ref(null)
const reportTab = ref('0')
const calendarOpen = ref(false)
const versionsOpen = ref(false)
const earningsRows = ref([])
const versionRows = ref([])
const filingDiffBySymbol = ref({})
const filingDiffLoading = ref(false)
const filingDiffLoadedMap = ref({})
const filingDiffErrorMap = ref({})
const listReq = useLatestRequest()
const sectorReq = useLatestRequest()
const batchesReq = useLatestRequest()
const detailReq = useLatestRequest()
let indexSwitchSeq = 0

// 禁用 markstream-vue 的 $ 行内/块级公式，避免美股研报货币符号（如 $580 / $14.2B）被误解析为 KaTeX 乱码或破坏表格
function disableMathMarkdownIt(md) {
  if (md?.inline?.ruler?.disable) {
    try { md.inline.ruler.disable(['math']) } catch { /* ignore */ }
  }
  if (md?.block?.ruler?.disable) {
    try { md.block.ruler.disable(['explicit_math_block', 'math_block']) } catch { /* ignore */ }
  }
  return md
}

function cleanCitationText(text) {
  if (!text) return ''
  return String(text).replace(/\s*\[src\d+\]/gi, '').replace(/\s{2,}/g, ' ').trim()
}

const detailHallucinationWarnings = computed(() => {
  const raw = detail.value?.debate?.hallucinationWarnings
  if (!Array.isArray(raw) || !raw.length) return []
  return [...new Set(raw.map(cleanCitationText).filter(Boolean))].slice(0, 2)
})

const pieRef = ref(null)
const barRef = ref(null)
const radarRef = ref(null)
let pieChart = null
let barChart = null
let radarChart = null

const ratingCards = computed(() => {
  const m = {}
  for (const r of sectorStat.value.ratings || []) m[r.rating] = r
  return RATING_ORDER.map(k => m[k] || { rating: k, cnt: 0, avgScore: null })
})
const detailTitle = computed(() => {
  const c = detail.value && detail.value.company
  return c ? `${c.symbol} · ${c.nameCn || ''} ${c.nameEn || ''}` : '公司详情'
})

function baseParams() {
  return batchId.value ? { batchId: batchId.value } : { indexCode: indexCode.value }
}
function ratingType(r) {
  return getResearchRatingTagType(r)
}
function reportLabel(t) {
  return { featured: '精选深度报告', sector: '行业报告', ndx: '纳指研究报告', full: 'V4 深度报告', earnings: '财报后更新' }[t] || t
}
function num(v, d = 2) {
  return v == null || v === '' || isNaN(v) ? '--' : Number(v).toFixed(d)
}
function fmtYi(v) {
  return v == null || v === '' || isNaN(v) ? '--' : (Number(v) / 1e8).toFixed(2)
}
function rowMarket(row) {
  if (row && row.market) return row.market
  if (loadedIndexCode.value === 'HK_CORE') return 'HK'
  if (loadedIndexCode.value === 'CN_CORE') return 'CN'
  return 'US'
}
function pctv(v) {
  return v == null || isNaN(v) ? '--' : (Number(v) * 100).toFixed(1) + '%'
}
function pct(a, b) {
  return b ? ((a / b) * 100).toFixed(1) + '%' : '--'
}
function sign(v) {
  return v == null ? '' : Number(v) > 0 ? 'up' : Number(v) < 0 ? 'down' : ''
}

// 研究数据按批次静态，不做任何定时刷新；每个区域各自 loading，出错也一定会复位
async function loadBatches() {
  const { isLatest } = batchesReq.next()
  try {
    const res = await listResearchBatches({ indexCode: indexCode.value })
    if (!isLatest()) return
    batches.value = (res.data && res.data.items) || []
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return
    batches.value = []
  }
}
async function loadSectors() {
  const { isLatest } = sectorReq.next()
  chartLoading.value = true
  try {
    const res = await getResearchSectors({ ...baseParams(), withOverview: 1 })
    if (!isLatest()) return
    const d = res.data || {}
    sectorStat.value = { sectors: d.sectors || [], ratings: d.ratings || [], total: d.total || 0 }
    batch.value = d.batch || null
    overviewMd.value = (d.batch && d.batch.overviewMd) || ''
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return
    /* 保留上次数据 */
  } finally {
    if (isLatest()) chartLoading.value = false
  }
  if (!isLatest()) return
  await nextTick()
  renderPie()
  renderBar()
}
async function loadList() {
  const reqIndex = indexCode.value
  const { isLatest } = listReq.next()
  loading.value = true
  try {
    const res = await listResearch({ ...baseParams(), ...query })
    if (!isLatest()) return
    loadedIndexCode.value = reqIndex
    rows.value = res.rows || []
    total.value = res.total || 0
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return
    /* 请求失败时保留旧数据，提示由 request.js 统一弹出 */
  } finally {
    if (isLatest()) loading.value = false
  }
}
async function reloadAll() {
  query.pageNum = 1
  await Promise.allSettled([loadSectors(), loadList()])
}
function clearIndexState() {
  ++indexSwitchSeq
  listReq.cancel()
  sectorReq.cancel()
  batchesReq.cancel()
  detailReq.cancel()
  // 切换市场时同步清空上一市场数据与详情状态，避免新币种单位套在旧标的行上（杜绝 1 帧瞬闪）
  loadedIndexCode.value = indexCode.value
  batchId.value = null
  batches.value = []
  batch.value = null
  overviewMd.value = ''
  overviewVisible.value = false
  rows.value = []
  total.value = 0
  sectorStat.value = { sectors: [], ratings: [], total: 0 }
  detailVisible.value = false
  detail.value = null
  detailLoading.value = false
  query.sector = ''
  query.rating = ''
  query.pageNum = 1
}
watch(indexCode, () => {
  clearIndexState()
}, { flush: 'sync' })
async function onIndexChange() {
  clearIndexState()
  const mySwitch = indexSwitchSeq
  await loadBatches()
  if (mySwitch !== indexSwitchSeq) return
  await reloadAll()
}
async function loadEarningsCalendar() {
  try {
    const res = await getResearchEarningsCalendar({ ...baseParams(), market: rowMarket({}) })
    const data = res?.data
    earningsRows.value = Array.isArray(data?.items) ? data.items : Array.isArray(data) ? data : []
  } catch { earningsRows.value = [] }
}
async function loadVersions(symbol) {
  try {
    const res = await getResearchVersions(symbol, { ...baseParams(), market: rowMarket({}) })
    const data = res?.data
    versionRows.value = Array.isArray(data?.items) ? data.items : Array.isArray(data) ? data : []
  } catch { versionRows.value = [] }
}
async function loadFilingDiff(rowOrSymbol) {
  const targetRow = typeof rowOrSymbol === 'object' ? rowOrSymbol : { symbol: rowOrSymbol }
  const symbol = targetRow?.symbol
  if (!symbol) return
  filingDiffLoading.value = true
  filingDiffErrorMap.value = { ...filingDiffErrorMap.value, [symbol]: '' }
  try {
    const res = await getFilingDiff({ symbol, market: rowMarket(targetRow) || undefined }, { silent: true })
    const data = res?.data ?? res
    const list = Array.isArray(data) ? data : data?.items || data?.rows || (data && typeof data === 'object' ? [data] : [])
    const hit = list.find((item) => !item.symbol || String(item.symbol).toUpperCase() === String(symbol).toUpperCase())
    if (hit) filingDiffBySymbol.value = { ...filingDiffBySymbol.value, [symbol]: hit }
    filingDiffLoadedMap.value = { ...filingDiffLoadedMap.value, [symbol]: true }
  } catch (e) {
    filingDiffErrorMap.value = { ...filingDiffErrorMap.value, [symbol]: e?.message || '接口请求失败' }
  } finally {
    filingDiffLoading.value = false
  }
}
function search() {
  query.pageNum = 1
  loadList()
}
function resetFilters() {
  Object.assign(query, { keyword: '', sector: '', rating: '', sortBy: 'rankNo', order: 'asc', pageNum: 1 })
  loadList()
}
function toggleRating(r) {
  query.rating = query.rating === r ? '' : r
  search()
}
// 手机：卡片列表用下拉排序
const mSortOptions = [
  { value: 'rankNo', label: '按排名' },
  { value: 'totalScore', label: '按总分' },
  { value: 'marketCapB', label: '按市值' },
  { value: 'fwdPe', label: '按远期PE' },
  { value: 'revGrowth', label: '按营收增速' },
  { value: 'chg1y', label: '按1年涨跌' },
  { value: 'targetUpside', label: '按目标空间' },
  { value: 'nextEarnings', label: '按下次财报' }
]
const mSort = ref('rankNo')
function onMobileSort(v) {
  query.sortBy = v
  query.order = v === 'rankNo' || v === 'fwdPe' || v === 'nextEarnings' ? 'asc' : 'desc'
  search()
}
function toggleMobileOrder() {
  query.order = query.order === 'asc' ? 'desc' : 'asc'
  search()
}
function onSort({ prop, order }) {
  query.sortBy = order ? prop : 'rankNo'
  query.order = order === 'descending' ? 'desc' : 'asc'
  search()
}

async function openDetail(row) {
  const { isLatest } = detailReq.next()
  detailVisible.value = true
  detailLoading.value = true
  detail.value = null
  reportTab.value = '0'
  try {
    const res = await getResearchDetail(row.symbol, { batchId: row.batchId, market: rowMarket(row) })
    if (!isLatest()) return
    detail.value = res.data
    await nextTick()
    if (!isLatest()) return
    renderRadar()
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return
    /* 详情加载失败：抽屉内停止转圈 */
  } finally {
    if (isLatest()) detailLoading.value = false
  }
}
function goKline(row) {
  if (!row.hasKline) return
  router.push({ path: '/market/kline', query: { symbol: row.symbol, market: rowMarket(row), name: row.nameCn || row.nameEn || undefined } })
}
function goSymbol(row) {
  if (!row.hasKline) return
  router.push({ path: '/market/symbol', query: { symbol: row.symbol, market: rowMarket(row) } })
}

function textColor() {
  return isDark.value ? '#cbd5e1' : '#475569'
}
function renderPie() {
  if (!pieRef.value) return
  if (!pieChart || pieChart.isDisposed?.() || pieChart.getDom?.() !== pieRef.value) {
    if (pieChart && !pieChart.isDisposed?.()) pieChart.dispose()
    pieChart = echarts.init(pieRef.value)
  }
  pieChart.setOption({
    tooltip: { trigger: 'item', formatter: '{b}: {c} 家 ({d}%)' },
    legend: { bottom: 0, textStyle: { color: textColor() } },
    series: [{
      type: 'pie', radius: isPhone.value ? ['36%', '62%'] : ['42%', '70%'], center: ['50%', '45%'],
      label: { formatter: '{b}\n{c}', color: textColor() },
      data: ratingCards.value.map(r => ({ name: r.rating, value: r.cnt, itemStyle: { color: RATING_COLOR[r.rating] } }))
    }]
  }, true)
  pieChart.off('click')
  pieChart.on('click', p => toggleRating(p.name))
}
function renderBar() {
  if (!barRef.value) return
  if (!barChart || barChart.isDisposed?.() || barChart.getDom?.() !== barRef.value) {
    if (barChart && !barChart.isDisposed?.()) barChart.dispose()
    barChart = echarts.init(barRef.value)
  }
  const sectors = sectorStat.value.sectors || []
  barChart.setOption({
    tooltip: { trigger: 'axis', axisPointer: { type: 'shadow' } },
    legend: isPhone.value ? { bottom: 0, itemWidth: 12, itemHeight: 8, textStyle: { color: textColor(), fontSize: 10 } } : { top: 0, textStyle: { color: textColor() } },
    grid: isPhone.value ? { left: 32, right: 8, top: 12, bottom: 78 } : { left: 40, right: 16, top: 36, bottom: 40 },
    xAxis: { type: 'category', data: sectors.map(s => s.sector), axisLabel: { color: textColor(), interval: 0, rotate: isPhone.value ? 50 : (sectors.length > 8 ? 30 : 0), fontSize: isPhone.value ? 10 : 12 } },
    yAxis: { type: 'value', axisLabel: { color: textColor() } },
    series: RATING_ORDER.map(r => ({
      name: r, type: 'bar', stack: 'total', itemStyle: { color: RATING_COLOR[r] },
      data: sectors.map(s => (s.ratings && s.ratings[r]) || 0)
    }))
  }, true)
  barChart.off('click')
  barChart.on('click', p => {
    query.sector = query.sector === p.name ? '' : p.name
    search()
  })
}
function renderRadar() {
  const c = detail.value && detail.value.company
  if (!c || !radarRef.value) return
  if (radarChart) radarChart.dispose()
  radarChart = echarts.init(radarRef.value)
  const dims = [['估值', 'scoreValuation'], ['成长', 'scoreGrowth'], ['财务', 'scoreFinancial'], ['回报', 'scoreReturn'], ['护城河', 'scoreMoat'], ['催化剂', 'scoreCatalyst']]
  radarChart.setOption({
    tooltip: {},
    radar: { indicator: dims.map(d => ({ name: d[0], max: 5 })), radius: '65%', axisName: { color: textColor() } },
    series: [{
      type: 'radar', areaStyle: { opacity: 0.25 },
      itemStyle: { color: RATING_COLOR[c.rating] || '#2563eb' },
      data: [{ name: c.symbol, value: dims.map(d => c[d[1]] || 0), label: { show: true } }]
    }]
  })
}
function onResize() {
  pieChart && pieChart.resize()
  barChart && barChart.resize()
  radarChart && radarChart.resize()
}
watch(isDark, () => { renderPie(); renderBar(); renderRadar() })

onMounted(async () => {
  window.addEventListener('resize', onResize)
  await loadBatches()
  await reloadAll()
  if (route.query.symbol) openDetail({ symbol: String(route.query.symbol).toUpperCase(), batchId: batch.value && batch.value.batchId })
})
onBeforeUnmount(() => {
  indexSwitchSeq += 1
  listReq.cancel()
  sectorReq.cancel()
  batchesReq.cancel()
  detailReq.cancel()
  window.removeEventListener('resize', onResize)
  ;[pieChart, barChart, radarChart].forEach(c => c && !c.isDisposed?.() && c.dispose())
  pieChart = null
  barChart = null
  radarChart = null
})
</script>

<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.research-page {
  .page-hero { display: flex; justify-content: space-between; align-items: flex-start; flex-wrap: wrap; gap: 12px; margin-bottom: 16px;
    h2 { margin: 0 0 4px; font-size: 20px; }
    p { margin: 0; color: #909399; font-size: 13px; }
    .acts { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  }
  .mb16 { margin-bottom: 16px; }
  .mb12 { margin-bottom: 12px; }
  .mb8 { margin-bottom: 8px; }
  .mt12 { margin-top: 12px; }
  .ml4 { margin-left: 4px; }
  .debate-grid { display: grid; gap: 8px; }
  .debate-box { padding: 8px 10px; border-radius: 6px; background: var(--el-fill-color-light); font-size: 13px; line-height: 1.5; }
  .stat-card { cursor: pointer; margin-bottom: 8px; transition: box-shadow .2s;
    &.active { box-shadow: 0 0 0 2px var(--el-color-primary) inset; }
    .stat-num { font-size: 26px; font-weight: 700; margin: 6px 0 2px; small { font-size: 12px; font-weight: 400; color: #909399; } }
    .stat-sub { font-size: 12px; color: #909399; }
  }
  .chart { height: 300px; }
  .panel-header { display: flex; justify-content: space-between; align-items: center; }
  .panel-title { font-weight: 600; }
  .panel-sub { font-size: 12px; color: #909399; }
  .sym { font-weight: 600; }
  .star { color: #f59e0b; margin-left: 4px; vertical-align: -2px; }
  .sub { color: #909399; font-size: 12px; }
  .up { color: var(--stat-up, #dc2626); }
  .down { color: var(--stat-down, #16a34a); }
  .research-table { cursor: pointer; }
  .detail-head { display: flex; align-items: center; gap: 12px; margin-bottom: 12px; flex-wrap: wrap;
    .score b { font-size: 20px; }
    .grow { flex: 1; }
  }
  .muted { color: #909399; font-size: 12px; }
  .radar { height: 280px; }
  .conclusion { margin-top: 10px; font-size: 13px; line-height: 1.7; }
  .report-src { margin-bottom: 8px; }
  .markdown-body { font-size: 14px; line-height: 1.75; }
  .overview { max-height: 75vh; overflow: auto; }
}

@include m.phone {
  .research-page {
    .page-hero { margin-bottom: 10px; gap: 8px;
      h2 { font-size: var(--m-fs-xl); }
      p { font-size: var(--m-fs-sm); line-height: 1.6; }
      .acts { width: 100%; display: grid; grid-template-columns: 1fr 1fr; gap: 8px;
        .el-radio-group { grid-column: 1 / -1; display: flex; :deep(.el-radio-button) { flex: 1; } :deep(.el-radio-button__inner) { width: 100%; padding: 10px 0; } }
        .batch-sel { grid-column: 1 / -1; width: 100% !important; }
        .el-button { margin-left: 0; height: var(--m-tap); }
      }
    }
    .mb16 { margin-bottom: 10px; }
    .stat-card { :deep(.el-card__body) { padding: 10px 12px !important; }
      .stat-num { font-size: 20px; margin: 4px 0 0; }
      .stat-sub { font-size: var(--m-fs-xs); }
    }
    .el-row.mb16 > .el-col + .el-col .el-card { margin-top: 10px; }
    .chart { height: 260px; }
    .filter-form .form-btns :deep(.el-form-item__content) { display: flex; gap: 8px; .el-button { flex: 1; margin-left: 0; height: var(--m-tap); } }
    .m-sortrow { display: flex; gap: 8px; width: 100%; .el-select { flex: 1; } .el-button { margin-left: 0; } }
    .rs-mlist { min-height: 100px; margin-bottom: 8px; }
    .rs-card { padding: 10px 12px; cursor: pointer; &:active { background: var(--el-fill-color-light); } }
    .rs-top { display: flex; align-items: flex-start; gap: 8px; }
    .rs-rank { flex: none; font-size: 12px; color: var(--el-text-color-secondary); padding-top: 2px; min-width: 32px; }
    .rs-name { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px;
      b { font-size: var(--m-fs-md); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
      .sub { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    }
    .rs-score { flex: none; display: flex; flex-direction: column; align-items: flex-end; gap: 4px; font-size: 12px; color: var(--el-text-color-secondary);
      b { font-size: 16px; color: var(--el-text-color-primary); }
    }
    .rs-kv { display: grid; grid-template-columns: repeat(3, 1fr); gap: 6px 8px; margin-top: 8px; padding: 8px; border-radius: 8px; background: var(--el-fill-color-lighter);
      div { display: flex; flex-direction: column; min-width: 0; }
      span { font-size: 11px; color: var(--el-text-color-secondary); }
      b { font-size: 13px; font-weight: 600; }
    }
    .rs-foot { display: flex; align-items: center; justify-content: space-between; margin-top: 8px; .el-button { min-width: 72px; min-height: 30px; } }
    .mono { font-family: 'SF Mono', Menlo, Consolas, monospace; }
    .detail-head { gap: 8px; .grow { display: none; } .el-button { flex: 1; margin-left: 0; min-height: 36px; } .muted { width: 100%; order: 2; } }
    .radar { height: 240px; }
    .conclusion { font-size: 14px; }
    .markdown-body { font-size: 14px; overflow-x: auto; }
    .overview { max-height: 70vh; }
  }
}
</style>
