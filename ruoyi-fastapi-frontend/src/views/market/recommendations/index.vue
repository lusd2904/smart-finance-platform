<template>
  <div class="app-container pick-page">
    <div class="hero-card mb16">
      <div class="hero-left">
        <div class="hero-title">智能选股</div>
        <div class="hero-sub">
          入选标的由 AI 研判（指标 + 舆情 + 指数），每个市场盘中、收盘各出一版。
          <el-tag v-if="latest.modelName" size="small" effect="plain" class="asof-tag">模型 {{ latest.modelName }}</el-tag>
          <el-tag v-if="latest.updatedAt" size="small" effect="plain" class="asof-tag">更新 {{ latest.updatedAt }}（北京时间）</el-tag>
        </div>
      </div>
      <div class="hero-actions toolbar-uniform">
        <el-select
          v-model="tradeDate"
          clearable
          placeholder="交易日"
          class="pick-date"
          style="width: 190px"
          :loading="datesLoading"
          @change="onDateChange"
        >
          <el-option v-for="d in dateOptions" :key="d.tradeDate" :label="formatDateLabel(d)" :value="d.tradeDate" />
        </el-select>
        <el-select
          v-if="market && versionOptions.length"
          v-model="pickId"
          placeholder="版本"
          class="pick-ver"
          style="width: 150px"
          @change="loadLatest"
        >
          <el-option v-for="v in versionOptions" :key="v.pickId" :label="v.label" :value="v.pickId" />
        </el-select>
        <el-radio-group v-model="market" class="pick-mkt" @change="onMarketChange">
          <el-radio-button label="">全部</el-radio-button>
          <el-radio-button label="CN">A股</el-radio-button>
          <el-radio-button label="HK">港股</el-radio-button>
          <el-radio-button label="US">美股</el-radio-button>
        </el-radio-group>
        <el-button @click="refreshMood" :loading="moodLoading">刷新情绪</el-button>
        <el-button type="primary" :loading="runLoading" @click="handleRun" v-hasPermi="['market:picks:run', 'market:ai:analyze']">生成选股单</el-button>
        <el-button icon="Refresh" :loading="loading" @click="loadAll(true)">刷新</el-button>
      </div>
    </div>

    <el-alert
      class="mb16"
      :type="moodFailed ? 'warning' : 'info'"
      show-icon
      :closable="false"
      :title="mood.hint || (moodFailed ? '舆情加载超时，可点击「刷新情绪」重试。' : '定时任务可在「任务中心 / 自动分析任务」改 cron 与启停。')"
    />
    <el-alert v-if="highImpactMacro.length" class="mb16" type="warning" show-icon :closable="false" :title="`宏观事件防御提示：${highImpactMacro.slice(0, 2).map(event => `${event.eventDate || '--'} ${event.title || '高影响事件'} (${event.impactLevel || '防御激活'})`).join('；')}，请关注波动与仓位风险。`" />
    <el-card shadow="never" class="panel-card mb16">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">近 5 日逻辑证伪追踪</span>
          <el-button v-if="falsificationUnavailable" link type="primary" size="small" @click="loadPhase5Signals">重试</el-button>
        </div>
      </template>
      <el-table v-if="triggeredFalsifications.length" :data="triggeredFalsifications" size="small">
        <el-table-column prop="symbol" label="标的" width="110" />
        <el-table-column label="触发预警" min-width="220">
          <template #default="{ row }">{{ row.reason || row.triggerMetric || '选股逻辑已触发' }}</template>
        </el-table-column>
        <el-table-column label="核验日期" width="160">
          <template #default="{ row }">{{ row.checkDate || row.updateTime || '--' }}</template>
        </el-table-column>
      </el-table>
      <el-empty v-else :image-size="42" :description="falsificationUnavailable ? '证伪追踪加载失败，请点击重试' : '近 5 日暂无已触发预警'">
        <el-button v-if="falsificationUnavailable" size="small" type="primary" plain @click="loadPhase5Signals">重新加载</el-button>
      </el-empty>
    </el-card>

    <el-row :gutter="12" class="mb16">
      <el-col :xs="24" :sm="8" v-for="card in marketCards" :key="card.market">
        <div class="session-card" :class="{ open: card.open }">
          <div class="session-top">
            <span class="session-name">{{ card.label }}</span>
            <el-tag size="small" :type="card.open ? 'success' : 'info'" effect="plain">{{ card.statusText }}</el-tag>
          </div>
          <div class="session-score">舆情 <span :class="card.sentCls">{{ card.sentText }}</span></div>
          <div class="session-sub">{{ card.indexText }}</div>
          <div class="session-time">当地 {{ card.localTime || '--' }}</div>
        </div>
      </el-col>
    </el-row>

    <el-card shadow="never" class="panel-card mb16">
      <el-tabs v-model="insightTab" @tab-change="onInsightTabChange">
        <el-tab-pane label="ML 模型与 A/B 监控" name="ml">
          <div v-loading="mlLoading">
            <el-alert
              v-if="mlError"
              type="warning"
              show-icon
              :closable="false"
              class="mb16"
              :title="`ML 模型监控加载失败：${mlError}`"
            >
              <template #default>
                <el-button link type="primary" size="small" @click="loadMlAndAb(true)">重新加载</el-button>
              </template>
            </el-alert>
            <div v-if="aiAbFiltered.length" class="ab-strip mb16">
              <div v-for="ab in aiAbFiltered" :key="ab.market + '|' + ab.horizon" class="ab-chip" :class="{ degraded: ab.aiDegraded, negative: aiAbStatus(ab).negative && !ab.aiDegraded }">
                <span class="ab-mkt">{{ marketLabel(ab.market) }} {{ ab.horizon }}D A/B</span>
                <span class="mono">
                  AI覆写 {{ ab.overrideCount || 0 }}/{{ ab.samplePicks || 0 }}期 ·
                  ΔAlpha <b :class="chgClass(ab.deltaAlpha)">{{ fmtPct(ab.deltaAlpha) }}</b>
                  <template v-if="ab.tStat != null"> (t={{ Number(ab.tStat).toFixed(2) }})</template>
                </span>
                <el-tag size="small" :type="aiAbStatus(ab).type" :effect="aiAbStatus(ab).effect">{{ aiAbStatus(ab).text }}</el-tag>
              </div>
            </div>
            <el-table v-if="mlEvalFiltered.length" :data="mlEvalFiltered" size="small" border>
              <el-table-column type="expand"><template #default="{ row }"><div class="ml-eval-expand mono"><span>净Top5/10超额：{{ fmtPct(row.netTop5Excess ?? row.netTop5ExcessPct) }} / {{ fmtPct(row.netTop10Excess ?? row.netTop10ExcessPct) }}</span><span>最大回撤：{{ fmtMaxDrawdown(row.maxDrawdown) }}</span><span>成交率：{{ fmtFillRate(row.fillRate) }}</span><span>PIT 校验：{{ row.pitVerified === true ? '通过' : row.pitVerified === false ? '失败' : '--' }}</span><span>成本敏感性：{{ fmtSensitivity(row.sensitivity) }}</span><span>单调性 Spearman：{{ fmtNum3(row.monoSpearman) }}</span><span>Top-Bottom Spread：{{ fmtPct(row.topBottomSpread) }}</span><span>概念漂移：{{ row.conceptDrift === true ? '是' : row.conceptDrift === false ? '否' : fmtNum2(row.weightedPsi) }}</span><span>Shadow Mode：{{ (row.shadowMode ?? (row.gatePassed === false)) ? '启用（影子评估）' : '关闭' }}</span></div></template></el-table-column>
              <el-table-column label="市场/周期" width="110">
                <template #default="{ row }"><span class="mono">{{ marketLabel(row.market) }} · {{ row.horizon }}D</span></template>
              </el-table-column>
              <el-table-column label="模型" width="110">
                <template #default="{ row }">{{ mlModelText(row.modelName) }}</template>
              </el-table-column>
              <el-table-column label="OOS RankIC/IR" width="145" align="right">
                <template #default="{ row }">
                  <span class="mono">{{ fmtNum3(row.rankIcMean) }} / {{ fmtNum2(row.rankIcIr) }}</span>
                </template>
              </el-table-column>
              <el-table-column label="DSR / BH-FDR" width="145" align="right">
                <template #default="{ row }">
                  <span class="mono">{{ fmtNum2(row.dsr) }} / {{ fmtNum3(row.bhFdrP) }}</span>
                </template>
              </el-table-column>
              <el-table-column label="校准 Brier (原→校)" width="175" align="right">
                <template #default="{ row }">
                  <span class="mono">{{ fmtNum3(row.rawBrier) }} → {{ fmtNum3(row.calibratedBrier) }} ({{ row.calibrationMethod || 'none' }})</span>
                </template>
              </el-table-column>
              <el-table-column label="特征 PSI" width="120" align="center">
                <template #default="{ row }">
                  <el-tag size="small" :type="psiTagType(row.psiStatus)" effect="plain">
                    {{ psiText(row.psiStatus) }} {{ fmtNum2(row.psiMax) }}
                  </el-tag>
                </template>
              </el-table-column>
              <el-table-column label="净Top5/10超额" width="150" align="right"><template #default="{ row }">{{ fmtPct(row.netTop5Excess ?? row.netTop5ExcessPct) }} / {{ fmtPct(row.netTop10Excess ?? row.netTop10ExcessPct) }}</template></el-table-column>
              <el-table-column label="回撤/成交率" width="140" align="right"><template #default="{ row }"><span class="mono">{{ fmtMaxDrawdown(row.maxDrawdown) }} / {{ fmtFillRate(row.fillRate) }}</span></template></el-table-column>
              <el-table-column label="PIT / 成本敏感性" min-width="220" show-overflow-tooltip><template #default="{ row }"><el-tag size="small" :type="row.pitVerified === false ? 'danger' : row.pitVerified === true ? 'success' : 'info'">PIT {{ row.pitVerified === false ? '失败' : row.pitVerified === true ? '通过' : '--' }}</el-tag><span class="mono"> {{ fmtSensitivity(row.sensitivity) }}</span></template></el-table-column>
              <el-table-column label="单调性 / 漂移" width="160" align="right"><template #default="{ row }">{{ fmtNum3(row.monoSpearman) }} / {{ fmtPct(row.topBottomSpread) }} · {{ row.conceptDrift ? '有漂移' : fmtNum2(row.weightedPsi) }}</template></el-table-column>
              <el-table-column label="影子模式" width="90" align="center"><template #default="{ row }"><el-tag v-if="row.shadowMode ?? (row.gatePassed === false)" size="small" type="warning">Shadow</el-tag><span v-else>--</span></template></el-table-column>
              <el-table-column label="门控状态" min-width="200" show-overflow-tooltip>
                <template #default="{ row }">
                  <el-tag size="small" :type="row.gatePassed === false ? 'warning' : 'success'" effect="plain" style="margin-right: 6px">
                    {{ row.gatePassed === false ? '未通过' : '通过' }}
                  </el-tag>
                  <span>{{ row.gateReason || '--' }}</span>
                </template>
              </el-table-column>
            </el-table>
            <el-empty v-else-if="!mlLoading && !mlError" :image-size="48" description="暂无 ML 排序模型监控数据" />
            <div v-if="mlTrendRows.length" ref="mlTrendRef" class="ml-trend-chart" />
          </div>
        </el-tab-pane>

        <el-tab-pane label="选股回测" name="backtest">
          <div v-loading="btLoading">
            <div class="panel-sub mb16">新版 = 10-28 起按市场分开；收益为入选后收盘价复利，超额 = 减同市场指数</div>
            <el-table v-if="btRows.length" :data="btRows" size="small" border>
              <el-table-column prop="ver" label="版本" width="70" />
              <el-table-column prop="market" label="市场" width="70" />
              <el-table-column prop="recommendation" label="建议" width="100" />
              <el-table-column v-for="h in [1, 5, 10, 20]" :key="h" :label="h + '日 命中/超额'" align="right">
                <template #default="{ row }">
                  <template v-if="row['h' + h]">
                    <span class="mono">{{ row['h' + h].n }}只 · {{ Math.round(row['h' + h].hitRate) }}% · </span>
                    <span class="mono" :class="chgClass(row['h' + h].avgExcess ?? row['h' + h].avgRet)">{{ fmtPct(row['h' + h].avgExcess ?? row['h' + h].avgRet) }}</span>
                    <span class="mono"> · 盈亏比 {{ fmtNum2(row['h' + h].profitLossRatio ?? row['h' + h].profitFactor) }} · 中位 {{ fmtPct(row['h' + h].medianRet ?? row['h' + h].medianReturnPct ?? row['h' + h].medianReturn) }} · IR {{ fmtNum2(row['h' + h].excessIr ?? row['h' + h].excessIR) }}</span>
                  </template>
                  <span v-else class="mono">--</span>
                </template>
              </el-table-column>
            </el-table>
            <el-empty v-else-if="!btLoading" :image-size="48" :description="btError ? `选股回测加载失败：${btError}` : '暂无选股回测统计'">
              <el-button v-if="btError" size="small" type="primary" plain @click="loadBacktest(true)">重新加载</el-button>
            </el-empty>
          </div>
        </el-tab-pane>

        <el-tab-pane label="推荐后表现与归因" name="perf">
          <div v-loading="perfLoading">
            <el-alert v-if="perfError" type="warning" show-icon :closable="false" class="mb16" :title="`表现与归因加载失败：${perfError}`">
              <template #default>
                <el-button link type="primary" size="small" @click="loadPerformanceAndAttribution(true)">重新加载</el-button>
              </template>
            </el-alert>
            <el-table v-if="performanceRows.length" :data="performanceRows" size="small" border class="mb16">
              <el-table-column prop="symbol" label="标的" width="130" />
              <el-table-column prop="tradeDate" label="推荐日" width="115" />
              <el-table-column label="毛收益" align="right"><template #default="{ row }">{{ fmtPct(row.returnPct ?? row.grossReturnPct) }}</template></el-table-column>
              <el-table-column label="净收益" align="right"><template #default="{ row }"><span :class="chgClass(row.netReturnPct)">{{ fmtPct(row.netReturnPct) }}</span></template></el-table-column>
              <el-table-column label="毛/净超额" align="right"><template #default="{ row }">{{ fmtPct(row.excessPct) }} / {{ fmtPct(row.netExcessPct) }}</template></el-table-column>
            </el-table>
            <el-table v-if="attributionRows.length" :data="attributionRows" size="small" border>
              <el-table-column prop="factor" label="归因维度" min-width="130"><template #default="{ row }">{{ row.factor || row.name || row.dimension || '--' }}</template></el-table-column>
              <el-table-column prop="contribution" label="贡献" align="right"><template #default="{ row }">{{ fmtPct(row.contribution ?? row.contributionPct ?? row.value) }}</template></el-table-column>
              <el-table-column prop="sampleCount" label="样本数" width="100" />
            </el-table>
            <el-empty v-if="!perfLoading && !perfError && !performanceRows.length && !attributionRows.length" :image-size="48" description="当前无可用表现与多维归因数据" />
          </div>
        </el-tab-pane>

        <el-tab-pane label="自学习权重" name="learner">
          <div v-loading="lrnLoading">
            <div class="panel-header mb16">
              <span class="panel-sub">Purged+Embargo Walk-Forward CV + DSR + BH-FDR 多重检验门控（每周六 09:00 调优，扣成本）</span>
              <el-button v-if="lrnHistory.length" size="small" plain @click="lrnLogOpen = true">运行日志 ({{ lrnHistory.length }})</el-button>
            </div>
            <el-table v-if="lrnRows.length" :data="lrnRows" size="small" border>
              <el-table-column prop="market" label="市场" width="70" />
              <el-table-column label="当前版本" width="90"><template #default="{ row }"><span class="mono">v{{ row.version }}</span></template></el-table-column>
              <el-table-column prop="preset" label="权重" width="130" />
              <el-table-column prop="rule" label="打分规则" width="88" />
              <el-table-column prop="activatedAt" label="生效" width="140" />
              <el-table-column label="回测表现" min-width="190">
                <template #default="{ row }"><span class="mono">{{ row.perfText || '--' }}</span></template>
              </el-table-column>
              <el-table-column label="最近一次" min-width="240">
                <template #default="{ row }"><span class="mono">{{ row.runAt || '--' }} {{ row.decision || '' }}</span> {{ row.reason || '' }}</template>
              </el-table-column>
            </el-table>
            <el-empty v-else-if="!lrnLoading" :image-size="48" :description="lrnError ? `自学习权重加载失败：${lrnError}` : '暂无自学习权重记录'">
              <el-button v-if="lrnError" size="small" type="primary" plain @click="loadLearner(true)">重新加载</el-button>
            </el-empty>
          </div>
        </el-tab-pane>
      </el-tabs>
    </el-card>

    <el-card v-if="headlines.length" shadow="never" class="panel-card mb16">
      <template #header><span class="panel-title">最新舆情标题</span></template>
      <div class="headline" v-for="h in headlines" :key="h.title">
        <span class="h-src">{{ h.source }}</span>
        <span>{{ h.title }}</span>
      </div>
    </el-card>

    <el-card shadow="never" class="panel-card">
      <template #header>
        <div class="panel-header">
          <span class="panel-title">{{ tableTitle }}</span>
          <span class="panel-sub">{{ latest.message || '入选后由模型写建议；失败则保留规则分' }}</span>
        </div>
        <div v-if="regimeRuns.length" class="ab-strip" style="margin-top: 8px">
          <div v-for="rg in regimeRuns" :key="rg.market" class="ab-chip">
            <span class="ab-mkt">{{ rg.marketLabel || marketLabel(rg.market) }} 状态</span>
            <el-tag size="small" :type="rg.regime === 'bear' ? 'danger' : (rg.regime === 'high_vol_chop' ? 'warning' : 'success')" effect="plain">
              {{ rg.regimeLabel || rg.regime }}
            </el-tag>
            <span class="mono">仓位上限 {{ Math.round(Number(rg.regimeExposureMultiplier || 1) * 100) }}%<template v-if="rg.portfolio && rg.portfolio.avgPairwiseCorr != null"> · 平均相关性 {{ Number(rg.portfolio.avgPairwiseCorr).toFixed(2) }}</template></span>
          </div>
        </div>
      </template>
      <div v-if="portfolioSummary || debateABSummary" class="portfolio-strip mb16">
        <div v-if="portfolioSummary" class="portfolio-metrics">
          <span class="portfolio-title">组合健康度</span>
          <span>单边换手率 <b class="mono">{{ fmtRiskPct(portfolioSummary.turnoverRate) }}</b></span>
          <span>续持标的 <b class="mono">{{ portfolioSummary.retainedCount != null ? `${portfolioSummary.retainedCount} 只` : '--' }}</b></span>
          <span>95% CVaR <b class="mono">{{ fmtRiskPct(portfolioSummary.avgCvar95) }}</b></span>
        </div>
        <div v-if="debateABSummary" class="portfolio-debate">
          <span>辩论 A/B 近窗口 ΔAlpha <b class="mono" :class="chgClass(debateABSummary.deltaAlpha)">{{ fmtPct(debateABSummary.deltaAlpha) }}</b></span>
          <el-tag size="small" :type="debateABStatus.type" effect="plain">{{ debateABStatus.text }}</el-tag>
          <span v-if="debateABSummary.degradeReason" class="portfolio-reason">{{ debateABSummary.degradeReason }}</span>
        </div>
      </div>
      <div v-if="droppedRows.length" class="dropped-strip mb16">
        <button class="dropped-toggle" type="button" @click="droppedOpen = !droppedOpen">
          较上期调出（{{ droppedRows.length }}只） <span>{{ droppedOpen ? '收起' : '展开' }}</span>
        </button>
        <div v-if="droppedOpen" class="dropped-items">
          <span v-for="row in droppedRows" :key="row.market + row.symbol" class="dropped-item">
            {{ marketLabel(row.market) }} {{ row.displayName }}（{{ row.symbol }}） · {{ row.displayPrevious || '--' }}
          </span>
        </div>
      </div>
      <div v-if="isPhone" class="m-card-list pick-mlist" v-loading="loading">
        <div v-for="row in items" :key="(row.market || '') + row.symbol + (row.versionLabel || '')" class="m-card pk-card">
          <div class="pk-top" @click="openDetail(row)">
            <span class="pk-rank mono">{{ row.rankNo }}</span>
            <div class="pk-name">
              <b>{{ row.name || row.symbol }}</b>
              <el-tag v-if="entryBadge(row)" size="small" :type="entryBadge(row).type" effect="plain">{{ entryBadge(row).text }}</el-tag>
              <el-tooltip v-if="resonanceBadge(row)" :content="resonanceBadge(row).tip"><el-tag size="small" type="success" effect="plain">{{ resonanceBadge(row).text }}</el-tag></el-tooltip>
              <el-tooltip v-if="debateGuardBadge(row)" :content="debateGuardBadge(row).tip"><el-tag size="small" type="danger" effect="plain">{{ debateGuardBadge(row).text }}</el-tag></el-tooltip>
              <el-tag v-if="isRetained(row)" size="small" type="success" effect="plain">续持</el-tag>
              <el-tooltip v-if="debateDowngradeText(row)" :content="debateDowngradeText(row)"><el-tag size="small" type="warning" effect="plain">辩论降级</el-tag></el-tooltip>
              <el-tooltip v-if="earningsRiskText(row)" :content="earningsRiskText(row)"><el-tag size="small" type="warning" effect="plain">财报控仓</el-tag></el-tooltip>
              <span class="sub"><span class="mono">{{ row.symbol }}</span> · {{ marketLabel(row.market) }}<template v-if="!market && row.versionLabel"> · {{ row.versionLabel }}</template></span>
            </div>
            <div class="pk-quote">
              <b class="mono">{{ fmtNum(row.price) }}</b>
              <span class="mono" :class="chgClass(row.changePct)">{{ fmtPct(row.changePct) }}</span>
            </div>
          </div>
          <div class="pk-tags" @click="openDetail(row)">
            <el-tag size="small" :type="recoType(row.recommendation)">{{ row.recommendation || '--' }}</el-tag>
            <el-tag v-if="hasNegativeSentimentAlert(row)" size="small" type="danger" effect="plain">负面舆情</el-tag>
            <el-tag size="small" :type="row.source === 'ai' ? 'warning' : 'info'" effect="plain">{{ row.aiDegraded ? 'AI 仅解释' : (row.source === 'ai' ? 'AI' : '规则') }}</el-tag>
            <el-tag v-if="rowMlProbText(row)" size="small" type="success" effect="plain">胜率 {{ rowMlProbText(row) }}</el-tag>
            <span class="pk-score">选股分 <b class="mono">{{ row.pickScore ?? '--' }}</b></span>
          </div>
          <p v-if="row.summary" class="pk-sum" @click="openDetail(row)">{{ cleanCitationText(row.summary) }}</p>
          <div class="pk-acts">
            <el-button size="small" @click="goKline(row)">K线</el-button>
            <el-button size="small" @click="goDetail(row)">详情</el-button>
            <el-button v-if="!row.inWatchlist" size="small" type="success" plain :loading="adding === row.symbol" @click="addWatch(row)">加自选</el-button>
            <el-button v-else size="small" disabled>已自选</el-button>
          </div>
        </div>
        <el-empty v-if="!loading && !items.length" :image-size="64" :description="emptyText" />
      </div>
      <el-table v-else v-loading="loading" :data="items" stripe :empty-text="emptyText">
        <el-table-column prop="rankNo" label="#" width="52" />
        <el-table-column prop="market" label="市场" width="76" align="center">
          <template #default="{ row }"><el-tag size="small" effect="plain">{{ marketLabel(row.market) }}</el-tag></template>
        </el-table-column>
        <el-table-column prop="symbol" label="代码" width="120">
          <template #default="{ row }"><span class="mono">{{ row.symbol }}</span></template>
        </el-table-column>
        <el-table-column label="名称 / 连选" min-width="220">
          <template #default="{ row }">
            <span>{{ row.name || row.symbol }}</span>
            <el-tag v-if="entryBadge(row)" size="small" :type="entryBadge(row).type" effect="plain" class="pick-badge">{{ entryBadge(row).text }}</el-tag>
            <el-tooltip v-if="resonanceBadge(row)" :content="resonanceBadge(row).tip" placement="top"><el-tag size="small" :type="resonanceBadge(row).type" effect="plain" class="pick-badge">{{ resonanceBadge(row).text }}</el-tag></el-tooltip>
            <el-tooltip v-if="debateGuardBadge(row)" :content="debateGuardBadge(row).tip" placement="top"><el-tag size="small" :type="debateGuardBadge(row).type" effect="plain" class="pick-badge">{{ debateGuardBadge(row).text }}</el-tag></el-tooltip>
            <el-tag v-if="isRetained(row)" size="small" type="success" effect="plain" class="pick-badge">续持</el-tag>
            <el-tooltip v-if="debateDowngradeText(row)" :content="debateDowngradeText(row)" placement="top"><el-tag size="small" type="warning" effect="plain" class="pick-badge">辩论降级</el-tag></el-tooltip>
            <el-tooltip v-if="earningsRiskText(row)" :content="earningsRiskText(row)" placement="top"><el-tag size="small" type="warning" effect="plain" class="pick-badge">财报控仓</el-tag></el-tooltip>
          </template>
        </el-table-column>
        <el-table-column label="最新价" width="100" align="right">
          <template #default="{ row }"><span class="mono">{{ fmtNum(row.price) }}</span></template>
        </el-table-column>
        <el-table-column label="涨跌" width="90" align="right">
          <template #default="{ row }"><span :class="chgClass(row.changePct)">{{ fmtPct(row.changePct) }}</span></template>
        </el-table-column>
        <el-table-column v-if="!market" label="版本" width="130" align="center">
          <template #default="{ row }"><span class="ver">{{ row.versionLabel }}</span></template>
        </el-table-column>
        <el-table-column prop="pickScore" label="选股分" width="88" align="right" />
        <el-table-column label="目标权重" width="90" align="right">
          <template #default="{ row }">
            <span class="mono">{{ row.portfolio && row.portfolio.targetWeight != null ? (Number(row.portfolio.targetWeight) * 100).toFixed(1) + '%' : '--' }}</span>
          </template>
        </el-table-column>
        <el-table-column prop="recommendation" label="建议" width="148" align="center">
          <template #default="{ row }">
            <el-tag size="small" :type="recoType(row.recommendation)">{{ row.recommendation || '--' }}</el-tag>
            <el-tooltip v-if="hasNegativeSentimentAlert(row)" :content="row.riskWarning || '负面舆情风控降级'" placement="top">
              <el-tag size="small" type="danger" effect="plain" style="margin-left: 4px">负面舆情</el-tag>
            </el-tooltip>
          </template>
        </el-table-column>
        <el-table-column label="研判 / 校准胜率" width="136" align="center">
          <template #default="{ row }">
            <el-tag size="small" :type="row.aiDegraded ? 'warning' : (row.source === 'ai' ? 'warning' : 'info')" effect="plain">
              {{ row.aiDegraded ? 'AI仅解释' : (row.source === 'ai' ? 'AI' : '规则') }}
            </el-tag>
            <el-tag v-if="rowMlProbText(row)" size="small" type="success" effect="plain" style="margin-left: 4px">
              {{ rowMlProbText(row) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="ML 区间 / 不确定度" width="210" align="center"><template #default="{ row }"><span class="mono">{{ fmtCiRange(mlForRow(row)) }}</span><el-tag v-if="mlForRow(row)?.predUncertainty != null" size="small" type="warning" effect="plain" style="margin-left: 4px">不确定度 {{ fmtNum2(mlForRow(row).predUncertainty) }}</el-tag></template></el-table-column>
        <el-table-column label="新信号" min-width="200"><template #default="{ row }"><div class="signal-tags"><el-tag v-if="smartMoneyFor(row)?.smartMoneyScore != null" size="small" type="success">聪明钱 {{ fmtNum1(smartMoneyFor(row).smartMoneyScore) }}</el-tag><el-tag v-if="microFor(row)?.microScore != null" size="small" type="warning">微观 {{ fmtNum1(microFor(row).microScore) }}</el-tag><el-tag v-if="rowFScore(row) != null" size="small" type="info">F-Score {{ rowFScore(row) }}</el-tag><span v-if="!hasPhase5RowSignal(row)">--</span></div></template></el-table-column>
        <el-table-column prop="summary" label="摘要" min-width="220" show-overflow-tooltip>
          <template #default="{ row }">
            <el-button link type="primary" @click="openDetail(row)">{{ cleanCitationText(row.summary) || '查看' }}</el-button>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="200" align="center" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" @click="goKline(row)">K线</el-button>
            <el-button link type="primary" @click="goDetail(row)">详情</el-button>
            <el-button v-if="!row.inWatchlist" link type="success" @click="addWatch(row)">加自选</el-button>
            <el-tag v-else size="small" type="success" effect="plain">已自选</el-tag>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-drawer v-model="detailOpen" :title="detailTitle" :size="isPhone ? '90%' : '520px'" :direction="isPhone ? 'btt' : 'rtl'">
      <div class="drawer-block" v-if="detail">
        <el-alert
          v-if="hasNegativeSentimentAlert(detail)"
          type="warning"
          show-icon
          :closable="false"
          class="mb16"
          :title="dedupeWarningText(detail.riskWarning) || '触发负面舆情风控降级'"
        />
        <el-alert
          v-if="detail.aiDegraded"
          type="info"
          show-icon
          :closable="false"
          class="mb16"
          :title="`AI A/B 增量Alpha为负已降级：推荐保持纯规则「${detail.ruleRecommendation || detail.recommendation}」`"
        />
        <p><b>建议</b> {{ detail.recommendation }} · {{ detail.stance }} · 置信度 {{ detail.confidence ?? '--' }}</p>
        <p><b>综合</b> {{ cleanCitationText(detail.summary) || '--' }}</p>
        <p><b>指标</b> {{ cleanCitationText(detail.indicatorReview) || '--' }}</p>
        <p><b>舆情</b> {{ cleanCitationText(detail.sentimentReview) || '--' }}</p>
        <p><b>操作</b> {{ cleanCitationText(detail.operationAdvice) || '--' }}</p>
        <p><b>风险</b> {{ dedupeWarningText(detail.riskWarning) || '--' }}</p>
        <div class="drawer-ml-box mb16">
          <div class="drawer-ml-title">ML 置信区间与新信号</div>
          <div class="drawer-ml-grid mono">
            <span>预测区间：{{ fmtCiRange(mlForRow(detail)) }}</span>
            <span>不确定度：{{ fmtNum2(mlForRow(detail)?.predUncertainty) }}</span>
            <span>聪明钱：{{ fmtNum1(smartMoneyFor(detail)?.smartMoneyScore ?? detail.smartMoneyScore) }}</span>
            <span>微观结构：{{ fmtNum1(microFor(detail)?.microScore ?? detail.microScore ?? detail.microstructureScore) }}</span>
            <span>F-Score：{{ rowFScore(detail) ?? '--' }}</span>
          </div>
        </div>
        <div v-if="detail.upcomingEarningsDate || detail.atrStopLoss != null || detail.atrTakeProfit1 != null || detail.rr20 != null" class="drawer-ml-box mb16">
          <div class="drawer-ml-title">财报与 ATR 风控位</div>
          <div class="drawer-ml-grid mono"><span>下次财报：{{ detail.upcomingEarningsDate || '--' }}</span><span>ATR 止损：{{ fmtNum(detail.atrStopLoss) }}</span><span>ATR 止盈1：{{ fmtNum(detail.atrTakeProfit1) }}</span><span>20日盈亏比：{{ fmtNum2(detail.rr20) }}</span></div>
        </div>
        <div v-if="detailAttribution" class="drawer-ml-box mb16">
          <div class="drawer-ml-title">因子归因</div>
          <ShapWaterfallChart :shap="detailAttribution" :height="220" :compact="isPhone" />
        </div>
        <div v-if="detailTailRisk" class="drawer-ml-box mb16">
          <div class="drawer-ml-title">个股尾部风险</div>
          <div class="drawer-ml-grid mono">
            <span>年化下行波动率（20日）: <b>{{ fmtRiskPct(detailTailRisk.downsideVol20) }}</b></span>
            <span>单日 95% CVaR: <b>{{ fmtRiskPct(detailTailRisk.cvar95) }}</b></span>
          </div>
        </div>
        <div v-if="detailMlMeta" class="drawer-ml-box mb16">
          <div class="drawer-ml-title">
            <span>ML 排序预测（5D）</span>
            <el-tag v-if="detailMlMeta.psiStatus" size="small" :type="psiTagType(detailMlMeta.psiStatus)" effect="plain">
              PSI {{ psiText(detailMlMeta.psiStatus) }}
            </el-tag>
          </div>
          <div class="drawer-ml-grid mono">
            <span>融合分: <b>{{ fmtNum(detailMlMeta.ensembleScore) }}</b></span>
            <span>Ridge: {{ fmtNum(detailMlMeta.ridgeScore) }}</span>
            <span>LGBM: {{ fmtNum(detailMlMeta.lgbmScore) }}</span>
            <span>校准胜率: <b>{{ fmtRatioAsPct(detailMlMeta.calibratedProb, 1) }}</b></span>
            <span>预期5D超额: <b :class="chgClass(detailMlMeta.predExcessPct)">{{ fmtPct(detailMlMeta.predExcessPct) }}</b></span>
          </div>
        </div>
        <div v-if="detailShap" class="mb16">
          <div class="drawer-ml-title" style="margin-bottom: 6px">SHAP 因子边际贡献瀑布图</div>
          <ShapWaterfallChart ref="shapChartRef" :shap="detailShap" :height="240" :compact="isPhone" />
        </div>
        <div v-if="detail.portfolio" class="drawer-ml-box mb16">
          <div class="drawer-ml-title">
            <span>组合风控与市场状态 (P7)</span>
            <el-tag v-if="detail.portfolio.regimeLabel" size="small" effect="plain">{{ detail.portfolio.regimeLabel }}</el-tag>
          </div>
          <div class="drawer-ml-grid mono">
            <span>目标权重: <b>{{ detail.portfolio.targetWeight != null ? (Number(detail.portfolio.targetWeight) * 100).toFixed(1) + '%' : '--' }}</b></span>
            <span>年化波动: {{ detail.portfolio.vol20 != null ? (Number(detail.portfolio.vol20) * 100).toFixed(1) + '%' : '--' }}</span>
            <span>最大相关性: {{ detail.portfolio.maxCorr != null ? Number(detail.portfolio.maxCorr).toFixed(2) : '--' }}</span>
          </div>
        </div>
        <div v-if="detail.debate" class="drawer-ml-box mb16">
          <div class="drawer-ml-title">
            <span>Bull / Bear / Risk 多角色辩论 (P8)</span>
            <el-tag size="small" :type="detail.debate.citationValid && detail.debate.numberCheckPassed ? 'success' : 'warning'">
              {{ detail.debate.verdict || '裁决' }} · {{ detail.debate.confidence ?? '--' }}分
            </el-tag>
          </div>
          <el-alert
            v-if="detailHallucinationWarnings.length"
            type="warning"
            show-icon
            :closable="false"
            class="mb8"
            :title="detailHallucinationWarnings.join('；')"
          />
          <div style="font-size: 12px; line-height: 1.55">
            <div v-if="detail.debate.bull"><b>看多：</b>{{ cleanCitationText(detail.debate.bull.thesis) }}</div>
            <div v-if="detail.debate.bear"><b>看空：</b>{{ cleanCitationText(detail.debate.bear.thesis) }}</div>
            <div v-if="detail.debate.risk"><b>风控：</b>{{ cleanCitationText(detail.debate.risk.thesis) }}</div>
          </div>
        </div>
        <p class="drawer-src">来源 {{ detail.aiDegraded ? '规则建议 + AI解释' : (detail.source === 'ai' ? 'AI 研判' : '规则打分') }}{{ latest.modelName ? ' · ' + latest.modelName : '' }}</p>
      </div>
    </el-drawer>

    <el-drawer v-model="lrnLogOpen" title="自学习运行日志（近 20 条）" :size="isPhone ? '92%' : '680px'" :direction="isPhone ? 'btt' : 'rtl'">
      <el-table :data="lrnHistory" size="small" stripe>
        <el-table-column prop="runAt" label="时间" width="138" />
        <el-table-column prop="market" label="市场" width="64" align="center" />
        <el-table-column label="模式" width="76" align="center">
          <template #default="{ row }">{{ row.mode === 'monitor' ? '监控' : '调优' }}{{ row.dryRun ? '(试)' : '' }}</template>
        </el-table-column>
        <el-table-column label="决定" width="90" align="center">
          <template #default="{ row }">{{ decisionText[row.decision] || row.decision || '--' }}</template>
        </el-table-column>
        <el-table-column prop="windowDays" label="样本日" width="68" align="right" />
        <el-table-column prop="reason" label="说明" min-width="220" show-overflow-tooltip />
      </el-table>
    </el-drawer>
  </div>
</template>

<script setup name="MarketRecommendations">
import {
  addMarketWatchlist,
  getStockPickDates,
  getStockPickLatest,
  getStockPickPerformance,
  getStockPickAttribution,
  getStockPickMood,
  refreshStockPickMood,
  runStockPick
} from '@/api/market'
import { getMacroCalendar, getPickFalsification, getSmartMoneySignals, getMicrostructureSignals, field, isTriggered } from '@/api/market/phase5Signals'
import {
  getAlgoBacktest,
  getAlgoLearnerModels,
  getAlgoLearnerRuns,
  getAlgoMlPredictions,
  getAlgoMlEval,
  getAlgoMlEvalTrend,
  getAlgoAiAb,
  getAlgoDebateAb
} from '@/api/market'
import echarts from '@/utils/echarts'
import ShapWaterfallChart from '@/components/ShapWaterfallChart/index.vue'
import { useIsPhone } from '@/composables/useIsPhone'
import { useLatestRequest, isCanceledError } from '@/composables/useLatestRequest'
import { symbolKey, fmtRatioAsPct, getPickRecommendationTagType } from '@/utils/symbolKey'
import { formatEntryBadge, formatMlResonanceBadge, formatDebateGuardBadge, groupDroppedItems } from '@/utils/pickStreakHelper'

const router = useRouter()
const isPhone = useIsPhone()
const { proxy } = getCurrentInstance()
const market = ref('')
const tradeDate = ref('')
const pickId = ref(null)
const versionOptions = ref([])
const dateOptions = ref([])
const datesLoading = ref(false)
const loading = ref(false)
const moodLoading = ref(false)
const moodFailed = ref(false)
const runLoading = ref(false)
const EMPTY_MOOD = { sessions: {}, sentiment: {}, indices: [], headlines: [], openMarkets: [], hint: '' }
const mood = ref({ sessions: {}, sentiment: {}, indices: [], headlines: [], openMarkets: [], hint: '' })
const latest = ref({ items: [], message: '', empty: true })
const droppedOpen = ref(false)
const adding = ref('')
const detailOpen = ref(false)
const detail = ref(null)
const highImpactMacro = ref([])
const triggeredFalsifications = ref([])
const falsificationUnavailable = ref(false)
const smartMoneyMap = ref({})
const microstructureMap = ref({})
const detailTitle = computed(() => (detail.value ? `${detail.value.name || ''} ${detail.value.symbol || ''}` : '研判'))
const insightTab = ref('ml')
const loadedTabs = reactive({ ml: false, backtest: false, perf: false, learner: false })
const btLoading = ref(false)
const btError = ref('')
const perfLoading = ref(false)
const perfError = ref('')
const lrnLoading = ref(false)
const lrnError = ref('')
const mlLoading = ref(false)
const mlError = ref('')

const latestListReq = useLatestRequest()
const debateReq = useLatestRequest()
const phase5Req = useLatestRequest()
const perfReq = useLatestRequest()
const mlReq = useLatestRequest()
let refreshMoodTimer = null
let runReloadTimer = null

function signalKey(row) {
  return symbolKey(row?.market, row?.symbol)
}
function smartMoneyFor(row) {
  return smartMoneyMap.value[signalKey(row)] || {}
}
function microFor(row) {
  return microstructureMap.value[signalKey(row)] || {}
}
function resolveRowMl(row) {
  if (!row) return null
  const key = symbolKey(row.market, row.symbol)
  const cached = mlPredMap.value[key] || null
  const ml = row.ml && typeof row.ml === 'object' ? row.ml : null
  if (!ml && !cached) return null
  return {
    ...(cached || {}),
    ...(ml || {}),
    ensembleScore: ml?.mlEnsembleScore ?? ml?.ensembleScore ?? cached?.ensembleScore ?? null,
    ridgeScore: ml?.mlRidgeScore ?? ml?.ridgeScore ?? cached?.ridgeScore ?? null,
    lgbmScore: ml?.mlLgbmScore ?? ml?.lgbmScore ?? cached?.lgbmScore ?? null,
    calibratedProb: ml?.mlCalibratedProb ?? ml?.calibratedProb ?? cached?.calibratedProb ?? null,
    predExcessPct: ml?.mlPredExcess5d ?? ml?.predExcessPct ?? cached?.predExcessPct ?? null,
    psiStatus: ml?.mlPsiStatus ?? ml?.psiStatus ?? cached?.psiStatus ?? '',
    predCiLow: ml?.mlCiLow ?? ml?.predCiLow ?? cached?.predCiLow ?? null,
    predCiHigh: ml?.mlCiHigh ?? ml?.predCiHigh ?? cached?.predCiHigh ?? null,
    predUncertainty: ml?.mlUncertainty ?? ml?.predUncertainty ?? cached?.predUncertainty ?? null,
    shap: ml?.shap ?? cached?.shap ?? null
  }
}
function mlForRow(row) {
  return resolveRowMl(row) || {}
}
function rowFScore(row) {
  if (!row) return null
  if (row.metrics?.hasQualityMetrics === false) return null
  const raw = row.piotroskiFScore ?? row.fScore ?? row.metrics?.piotroskiFScore ?? row.metrics?.fScore
  if (raw == null || raw === '') return null
  const n = Number(raw)
  if (!Number.isFinite(n)) return null
  if (n === 0 && row.metrics?.hasQualityMetrics !== true) return null
  return n
}
function hasPhase5RowSignal(row) {
  return Boolean(
    smartMoneyFor(row)?.smartMoneyScore != null ||
    microFor(row)?.microScore != null ||
    row.smartMoneyScore != null ||
    row.microScore != null ||
    rowFScore(row) != null
  )
}
const portfolioSummary = computed(() => latest.value?.portfolio || latest.value?.runs?.find((run) => run?.portfolio)?.portfolio || null)
const debateABSummary = computed(() => {
  const rows = debateABRows.value
  if (!rows.length) return null
  return rows.find((row) => !market.value || !row?.market || row.market === market.value) || null
})
const debateABStatus = computed(() => {
  const row = debateABSummary.value
  if (!row) return { text: '状态未知', type: 'info' }
  if (row.debateDegraded === true) {
    return { text: '自动降级 · 只读保护', type: 'warning' }
  }
  if (row.debateDegraded === false) return { text: '正常启用', type: 'success' }
  return { text: '状态未知', type: 'info' }
})
const detailTailRisk = computed(() => {
  const row = detail.value
  if (!row) return null
  const downsideVol20 = row.portfolio?.downsideVol20 ?? row.metrics?.downsideVol20 ?? row.downsideVol20
  const cvar95 = row.portfolio?.cvar95 ?? row.metrics?.cvar95 ?? row.cvar95
  return downsideVol20 != null || cvar95 != null ? { downsideVol20, cvar95 } : null
})

const items = computed(() => latest.value.items || [])
const droppedRows = computed(() => groupDroppedItems(latest.value.droppedItems, market.value))
const entryBadge = formatEntryBadge
const resonanceBadge = formatMlResonanceBadge
const debateGuardBadge = formatDebateGuardBadge
const regimeRuns = computed(() => (latest.value.runs || []).filter(r => r && r.regime))
const headlines = computed(() => (mood.value.headlines || []).slice(0, 6))
const emptyText = computed(() => {
  if (tradeDate.value && latest.value.empty) return '该交易日暂无选股单'
  return '暂无选股单，点击「生成选股单」或等待收盘任务'
})
const tableTitle = computed(() => {
  const n = items.value.length
  const runs = latest.value.runs || []
  if (!runs.length) return `${tradeDate.value || '选股单'} · ${market.value ? marketLabel(market.value) : '全市场'} · ${n} 只`
  const parts = runs.map(r => `${r.marketLabel || marketLabel(r.market)} ${r.tradeDate} ${r.label}`)
  return `${parts.join('｜')} · 共 ${n} 只`
})

function normalizeMoodSessionStatus(m, sess) {
  const raw = sess?.status || (sess?.open ? '交易中' : '休市')
  if (raw !== '盘前') return raw
  const local = String(sess?.localTime || '')
  const matched = local.match(/(\d{1,2}):(\d{2})/)
  if (!matched) return raw
  const mins = Number(matched[1]) * 60 + Number(matched[2])
  // A股/港股 09:00 前、美股 04:00 ET 前均为凌晨非交易时段，展示「休市」而非「盘前」
  if ((m === 'CN' || m === 'HK') && mins < 540) return '休市'
  if (m === 'US' && mins < 240) return '休市'
  return raw
}

const marketCards = computed(() => {
  const sessions = mood.value.sessions || {}
  const sent = mood.value.sentiment || {}
  const indices = mood.value.indices || []
  const scoreMap = { US: sent.usScore, HK: sent.hkScore, CN: sent.aScore }
  const dirMap = { US: sent.usDirection, HK: sent.hkDirection, CN: sent.aDirection }
  return ['CN', 'HK', 'US'].map((m) => {
    const sess = sessions[m] || {}
    const live = indices.filter(i => i.market === m)
    const suffix = live.length && !sess.open ? `（${live[0].tradeDate || ''}${live[0].final ? ' 收盘' : ''}）` : ''
    const indexText = live.length
      ? live.map(i => `${i.name} ${fmtPct(i.changePct)}`).join(' · ') + suffix
      : '指数暂无'
    const score = scoreMap[m]
    return {
      market: m,
      label: marketLabel(m),
      open: !!sess.open,
      sentCls: dirClass(dirMap[m]),
      statusText: normalizeMoodSessionStatus(m, sess),
      localTime: sess.localTime,
      sentText: score === undefined || score === null ? '--' : `${dirMap[m] || ''} ${Number(score).toFixed(0)}`.trim(),
      indexText
    }
  })
})

function cleanCitationText(text) {
  if (!text) return ''
  return String(text)
    .replace(/\s*\[src\d+\]/gi, '')
    .replace(/\s{2,}/g, ' ')
    .trim()
}

function dedupeWarningText(text) {
  if (!text) return ''
  const parts = String(text)
    .split(/[；;\n]+/)
    .map(part => cleanCitationText(part))
    .filter(Boolean)
  const seen = new Set()
  const unique = []
  for (const part of parts) {
    if (seen.has(part)) continue
    seen.add(part)
    unique.push(part)
  }
  return unique.join('；')
}

const detailHallucinationWarnings = computed(() => {
  const raw = detail.value?.debate?.hallucinationWarnings
  if (!Array.isArray(raw) || !raw.length) return []
  const riskText = dedupeWarningText(detail.value?.riskWarning)
  const seen = new Set()
  const out = []
  for (const item of raw) {
    const clean = cleanCitationText(item)
    if (!clean || seen.has(clean)) continue
    if (riskText && riskText.includes(clean)) continue
    seen.add(clean)
    out.push(clean)
  }
  return out.slice(0, 3)
})

// A 股习惯：利多/偏多 红（up），利空/偏空 绿（down）
function dirClass(dir) {
  const d = String(dir || '')
  if (!d || /多空|分歧|中性|震荡/.test(d)) return ''
  if (d.includes('多')) return 'up'
  if (d.includes('空')) return 'down'
  return ''
}
function marketLabel(code) {
  return { US: '美股', HK: '港股', CN: 'A股' }[code] || code || '--'
}
function fmtNum(v) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(2) : '--'
}
function fmtNum1(v) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(1) : '--'
}
function fmtPct(v) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  if (!Number.isFinite(n)) return '--'
  return `${n > 0 ? '+' : ''}${n.toFixed(2)}%`
}
function fmtMaxDrawdown(v) {
  if (v == null || v === '' || typeof v === 'boolean') return '--'
  const n = Number(v)
  if (!Number.isFinite(n)) return '--'
  return fmtRatioAsPct(Math.abs(n), 2)
}
function fmtFillRate(v) {
  return fmtRatioAsPct(v, 1)
}
function fmtSensitivity(v) {
  if (v == null || v === '') return '--'
  let obj = v
  if (typeof obj === 'string') {
    const trimmed = obj.trim()
    if (!trimmed) return '--'
    const asNum = Number(trimmed)
    if (Number.isFinite(asNum)) return fmtPct(asNum)
    try { obj = JSON.parse(trimmed) } catch { return trimmed }
  }
  if (typeof obj === 'number') return fmtPct(obj)
  if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
    const preferred = ['0.75x', '1.00x', '1.0x', '1.25x']
    const keys = [
      ...preferred.filter(k => Object.prototype.hasOwnProperty.call(obj, k)),
      ...Object.keys(obj).filter(k => !preferred.includes(k))
    ]
    const parts = []
    for (const k of keys) {
      const val = Number(obj[k])
      if (Number.isFinite(val)) parts.push(`${k} ${fmtPct(val)}`)
    }
    return parts.length ? parts.join(' / ') : '--'
  }
  return '--'
}
function fmtCiRange(ml) {
  const low = ml?.predCiLow
  const high = ml?.predCiHigh
  if (low == null && high == null) return '--'
  return `${fmtPct(low)} ~ ${fmtPct(high)}`
}
function aiAbStatus(ab) {
  if (ab?.aiDegraded) {
    return { type: 'danger', effect: 'dark', text: '已降级为仅解释', negative: true }
  }
  const d = Number(ab?.deltaAlpha)
  if (ab?.deltaAlpha != null && Number.isFinite(d) && d < 0) {
    return { type: 'danger', effect: 'plain', text: '增量负向', negative: true }
  }
  if (ab?.deltaAlpha == null || !Number.isFinite(d) || d === 0) {
    return { type: 'info', effect: 'plain', text: '增量中性', negative: false }
  }
  return { type: 'success', effect: 'plain', text: '增量有效', negative: false }
}
function fmtRiskPct(v) {
  return fmtRatioAsPct(v, 1)
}
function isRetained(row) {
  return row?.portfolio?.retained === true || row?.metrics?.retained === true
}
function debateDowngradeText(row) {
  if (!(row?.debateDowngraded === true || row?.debateGuard?.downgraded === true)) return ''
  const from = row?.preDebateRecommendation || '--'
  const to = row?.recommendation || '--'
  return `${from} → ${to}`
}
function earningsRiskText(row) {
  const hasTag = Array.isArray(row?.tags) && row.tags.includes('财报临近控仓')
  const date = row?.upcomingEarningsDate ?? row?.metrics?.upcomingEarningsDate
  if (!hasTag && !date) return ''
  return date ? `财报临近控仓 · 披露日期 ${date}` : '财报临近控仓'
}
function chgClass(v) {
  const n = Number(v)
  if (!Number.isFinite(n) || n === 0) return ''
  return n > 0 ? 'up' : 'down'
}
function recoType(v) {
  return getPickRecommendationTagType(v)
}
function hasNegativeSentimentAlert(row) {
  if (!row) return false
  if (Array.isArray(row.tags) && row.tags.includes('负面舆情警示')) return true
  return String(row.riskWarning || '').includes('负面舆情风控')
}
function goKline(row) {
  router.push({ path: '/market/kline', query: { symbol: row.symbol, market: row.market || 'US' } })
}
function goDetail(row) {
  router.push({ path: '/market/symbol', query: { symbol: row.symbol, market: row.market || 'US' } })
}
function openDetail(row) {
  detail.value = row
  detailOpen.value = true
  const key = symbolKey(row?.market, row?.symbol)
  if (!mlPredMap.value[key] && row.symbol) {
    getAlgoMlPredictions({ symbol: row.symbol, market: row.market || undefined, horizon: 5 })
      .then((res) => {
        const hit = (Array.isArray(res?.data) ? res.data : []).find((x) => Number(x.horizon) === 5) || (res?.data || [])[0]
        if (hit) {
          mlPredMap.value = { ...mlPredMap.value, [key]: hit }
        }
      })
      .catch(() => { /* ignore */ })
  }
  nextTick(() => shapChartRef.value?.resize?.())
}

async function addWatch(row) {
  adding.value = row.symbol
  try {
    await addMarketWatchlist({ symbol: row.symbol, market: row.market || 'US', note: '智能选股' })
    row.inWatchlist = true
    proxy?.$modal?.msgSuccess?.('已加入自选')
  } finally {
    adding.value = ''
  }
}

function formatDateLabel(d) {
  if (!d?.tradeDate) return ''
  if (d.hasPickSheet === false) return `${d.tradeDate}（无单）`
  return d.markets?.length ? `${d.tradeDate} ${d.markets.map(marketLabel).join('/')}` : d.tradeDate
}

async function loadMood() {
  moodLoading.value = true
  try {
    const res = await getStockPickMood()
    mood.value = res.data || mood.value
    moodFailed.value = false
  } catch {
    moodFailed.value = true
    if (!Object.keys(mood.value.sessions || {}).length) {
      mood.value = { ...EMPTY_MOOD, hint: '舆情加载失败，可点击「刷新情绪」重试。' }
    }
  } finally {
    moodLoading.value = false
  }
}

async function loadDates() {
  datesLoading.value = true
  try {
    const res = await getStockPickDates({ limit: 60 })
    const rows = res.data?.dates || []
    dateOptions.value = [...rows].sort((a, b) => String(b.tradeDate || '').localeCompare(String(a.tradeDate || '')))
    const defaultDate = res.data?.defaultTradeDate || dateOptions.value[0]?.tradeDate
    if (!tradeDate.value && defaultDate) {
      tradeDate.value = defaultDate
    }
  } catch {
    if (!tradeDate.value && dateOptions.value[0]?.tradeDate) {
      tradeDate.value = dateOptions.value[0].tradeDate
    }
  } finally {
    datesLoading.value = false
  }
}

async function loadLatest() {
  const { isLatest } = latestListReq.next()
  loading.value = true
  try {
    const requestedDate = tradeDate.value
    const res = await getStockPickLatest({
      market: market.value || undefined,
      tradeDate: tradeDate.value || undefined,
      pickId: (market.value && pickId.value) || undefined
    })
    if (!isLatest()) return
    latest.value = res.data || { items: [], empty: true }
    versionOptions.value = latest.value.versions || []
    pickId.value = market.value ? (latest.value.pickId || null) : null
    if (!requestedDate && latest.value.tradeDate) {
      tradeDate.value = latest.value.tradeDate
    }
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return
    latest.value = { items: [], empty: true, message: '选股单加载失败，请重试。' }
  } finally {
    if (isLatest()) loading.value = false
  }
}

function onInsightTabChange(tabName) {
  if (tabName === 'ml' && !loadedTabs.ml) loadMlAndAb()
  else if (tabName === 'backtest' && !loadedTabs.backtest) loadBacktest()
  else if (tabName === 'perf' && !loadedTabs.perf) loadPerformanceAndAttribution()
  else if (tabName === 'learner' && !loadedTabs.learner) loadLearner()
  if (tabName === 'ml') nextTick(renderMlTrend)
}

function onDateChange() {
  pickId.value = null
  loadLatest()
  loadDebateAB()
  loadPhase5Signals()
  if (loadedTabs.perf || insightTab.value === 'perf') loadPerformanceAndAttribution(true)
}
function onMarketChange() {
  pickId.value = null
  loadLatest()
  loadDebateAB()
  loadPhase5Signals()
  if (loadedTabs.perf || insightTab.value === 'perf') loadPerformanceAndAttribution(true)
  // ML 监控接口为全市场聚合数据，切市场在前端过滤，避免重复触发 3-4s 慢接口
  if (insightTab.value === 'ml') {
    if (!loadedTabs.ml) loadMlAndAb(false)
    else nextTick(renderMlTrend)
  }
}

async function loadAll(force = false) {
  await loadDates()
  await Promise.allSettled([loadMood(), loadLatest(), loadDebateAB(), loadPhase5Signals()])
  if (force && insightTab.value === 'ml') {
    loadMlAndAb(true)
  } else {
    onInsightTabChange(insightTab.value)
  }
}

async function refreshMood() {
  moodLoading.value = true
  try {
    const res = await refreshStockPickMood()
    proxy?.$modal?.msgSuccess?.(res.msg || '已排队刷新舆情')
    moodFailed.value = false
    if (refreshMoodTimer) clearTimeout(refreshMoodTimer)
    refreshMoodTimer = setTimeout(() => {
      refreshMoodTimer = null
      loadMood()
    }, 2500)
  } finally {
    moodLoading.value = false
  }
}

async function handleRun() {
  runLoading.value = true
  try {
    const res = await runStockPick()
    proxy?.$modal?.msgSuccess?.(res.msg || '已提交')
    if (res.data && res.data.items) {
      latest.value = res.data
      if (res.data.tradeDate) tradeDate.value = res.data.tradeDate
    } else {
      if (runReloadTimer) clearTimeout(runReloadTimer)
      runReloadTimer = setTimeout(() => {
        runReloadTimer = null
        loadAll()
      }, 3000)
    }
  } finally {
    runLoading.value = false
  }
}

// 2026-11-01 选股回测（读 algo_pick_backtest_summary）
const btRaw = ref([])
const btRows = computed(() => {
  const want = market.value || '全部'
  const map = {}
  for (const r of btRaw.value) {
    if (r.market !== want) continue
    const k = r.version + '|' + r.recommendation
    if (!map[k]) map[k] = { ver: /^v2(?:-m.*)?$/i.test(String(r.version || '')) ? '新版' : '旧版', v: r.version, market: r.market, recommendation: r.recommendation }
    map[k]['h' + r.horizon] = r
  }
  return Object.values(map).sort((a, b) => (a.v < b.v ? 1 : a.v > b.v ? -1 : a.recommendation === '全部' ? -1 : 1))
})
async function loadBacktest(force = false) {
  if (loadedTabs.backtest && !force) return
  btLoading.value = true
  btError.value = ''
  try {
    const res = await getAlgoBacktest()
    btRaw.value = Array.isArray(res?.data) ? res.data : []
    loadedTabs.backtest = true
  } catch (err) {
    if (!isCanceledError(err)) btError.value = err?.message || '接口请求失败'
  } finally {
    btLoading.value = false
  }
}
// 2026-11-02 自学习权重（读 algo_model_versions / algo_learner_runs）
const lrnRows = ref([])
const lrnHistory = ref([])
const lrnLogOpen = ref(false)
const decisionText = { keep: '保持', switch: '已切换', would_switch: '将切换(试跑)', ok: '正常', demote: '已回退', would_demote: '将回退(试跑)' }
const presetText = (p) => ({ balanced: '均衡', base: '均衡', pullbackA: '回调趋势', pullbackB: '回调趋势B', lowvolC: '低波C', lowvolD: '低波', code: '代码默认' }[p] || p || '--')
function formatBtMetrics(raw) {
  if (!raw) return '--'
  let bm = raw
  if (typeof raw === 'string') {
    try { bm = JSON.parse(raw) } catch { return '--' }
  }
  const all = (bm && typeof bm === 'object' && bm.all) ? bm.all : {}
  const ex = all.exNetPct ?? bm?.excess5d ?? bm?.excess
  const hit = all.hitPct ?? bm?.hitRate
  const ir = all.ir ?? bm?.ir
  const parts = []
  if (Number.isFinite(Number(ex))) parts.push(`日均超额 ${Number(ex) > 0 ? '+' : ''}${Number(ex).toFixed(3)}%`)
  if (Number.isFinite(Number(hit))) parts.push(`胜率 ${Number(hit).toFixed(1)}%`)
  if (Number.isFinite(Number(ir))) parts.push(`IR ${Number(ir).toFixed(2)}`)
  return parts.length ? parts.join(' · ') : '--'
}
async function loadLearner(force = false) {
  if (loadedTabs.learner && !force) return
  lrnLoading.value = true
  lrnError.value = ''
  try {
    const [m, r] = await Promise.all([getAlgoLearnerModels(), getAlgoLearnerRuns({ limit: 30 })])
    const runs = Array.isArray(r?.data) ? r.data : []
    lrnHistory.value = runs.slice(0, 20)
    const rows = []
    for (const v of (Array.isArray(m?.data) ? m.data : [])) {
      if (!Number(v.active)) continue
      let p = {}
      try { p = JSON.parse(v.params || '{}') } catch { /* ignore */ }
      const last = runs.find((x) => x.market === v.market && x.mode === 'tune')
      rows.push({
        market: v.market,
        version: v.version,
        preset: presetText(p.preset),
        rule: p.scoringRule === 'legacy' ? '旧规则' : '新规则',
        activatedAt: v.activatedAt,
        perfText: formatBtMetrics(v.btMetrics),
        runAt: last?.runAt,
        decision: last ? (decisionText[last.decision] || last.decision) : '',
        reason: last?.reason
      })
    }
    const order = { CN: 0, HK: 1, US: 2 }
    lrnRows.value = rows.sort((a, b) => order[a.market] - order[b.market])
    loadedTabs.learner = true
  } catch (err) {
    if (!isCanceledError(err)) lrnError.value = err?.message || '接口请求失败'
  } finally {
    lrnLoading.value = false
  }
}
// 2026-12-06 ML 排序模型、SHAP 归因与 AI A/B 增量 Alpha 监控
const shapChartRef = ref(null)
const mlTrendRef = ref(null)
let mlTrendChart = null
const mlEvalRows = ref([])
const mlTrendRaw = ref([])
const performanceRows = ref([])
const attributionRows = ref([])
const aiAbRows = ref([])
const debateABRows = ref([])
const mlPredMap = ref({})
let mlInflightPromise = null

const mlEvalFiltered = computed(() => {
  const m = market.value
  return mlEvalRows.value.filter((r) => !m || r.market === m)
})
const mlTrendRows = computed(() => {
  const m = market.value
  return mlTrendRaw.value
    .filter((row) => {
      const model = row.modelName || row.model
      return (!m || row.market === m) &&
        (Number(row.horizon || row.days || 5) === 5) &&
        (!model || model === 'ensemble')
    })
    .sort((a, b) => String(a.asOf || a.tradeDate || '').localeCompare(String(b.asOf || b.tradeDate || '')))
})
const aiAbFiltered = computed(() => {
  const m = market.value
  return aiAbRows.value.filter((r) => !m || r.market === m)
})
const detailMlMeta = computed(() => resolveRowMl(detail.value))
const detailShap = computed(() => detailMlMeta.value?.shap || null)
const detailAttribution = computed(() => {
  const raw = detail.value?.attribution
  if (!raw) return null
  if (!Array.isArray(raw)) {
    const mapAttrItem = (item, sign) => {
      const label = item?.label || item?.factor || item?.name || item?.feature || item?.dimension || '因子'
      const rawVal = Number(item?.shap ?? item?.contribution ?? item?.value ?? 0)
      return {
        ...item,
        feature: item?.feature || item?.factor || item?.name || label,
        label,
        shap: sign < 0 ? -Math.abs(rawVal) : rawVal
      }
    }
    const items = [
      ...(raw.positive || []).map((item) => mapAttrItem(item, 1)),
      ...(raw.negative || []).map((item) => mapAttrItem(item, -1))
    ]
    return { baseValue: Number(raw.baseValue) || 0, items }
  }
  const items = raw.map((item) => ({
    feature: item.factor || item.name || item.dimension || '因子',
    label: item.factor || item.name || item.dimension || '因子',
    value: item.value ?? item.contribution ?? null,
    shap: Number(item.shap ?? item.contribution ?? item.contributionPct ?? 0)
  })).filter((item) => Number.isFinite(item.shap))
  return items.length ? { baseValue: 0, items } : null
})

function rowMlProbText(row) {
  const meta = resolveRowMl(row)
  const p = meta?.calibratedProb
  const n = Number(p)
  return Number.isFinite(n) && n > 0 ? fmtRatioAsPct(n, 1) : ''
}
function mlModelText(name) {
  return {
    ensemble: '融合(Ridge+LGBM)',
    lgbm_ranker: 'LightGBM Ranker',
    lgbm_regressor: 'LightGBM 回归',
    ridge: '时间衰减 Ridge'
  }[name] || name || '--'
}
function psiTagType(st) {
  if (st === 'drift') return 'danger'
  if (st === 'warn') return 'warning'
  return 'success'
}
function psiText(st) {
  return { ok: '稳定', warn: '轻度偏移', drift: '显著漂移' }[st] || st || '稳定'
}
function fmtNum2(v) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(2) : '--'
}
function fmtNum3(v) {
  if (v == null || v === '') return '--'
  const n = Number(v)
  return Number.isFinite(n) ? n.toFixed(3) : '--'
}

async function loadMlAndAb(force = false) {
  if (loadedTabs.ml && !force) return
  if (mlInflightPromise && !force) return mlInflightPromise
  const { isLatest } = mlReq.next()
  mlLoading.value = true
  mlError.value = ''
  const task = (async () => {
    try {
      const [evalRes, abRes, predRes, trendRes] = await Promise.all([
        getAlgoMlEval(),
        getAlgoAiAb(),
        getAlgoMlPredictions({ horizon: 5, limit: 100 }),
        getAlgoMlEvalTrend().catch(() => ({ data: [] }))
      ])
      if (!isLatest()) return
      mlEvalRows.value = Array.isArray(evalRes?.data) ? evalRes.data : evalRes?.data?.items || []
      aiAbRows.value = Array.isArray(abRes?.data) ? abRes.data : []
      const trendItems = Array.isArray(trendRes?.data?.items) ? trendRes.data.items : Array.isArray(trendRes?.data) ? trendRes.data : []
      mlTrendRaw.value = trendItems
      nextTick(renderMlTrend)
      const map = {}
      for (const p of (Array.isArray(predRes?.data) ? predRes.data : [])) {
        if (p?.symbol) {
          map[symbolKey(p.market, p.symbol)] = p
        }
      }
      mlPredMap.value = map
      loadedTabs.ml = true
    } catch (err) {
      if (!isLatest() || isCanceledError(err)) return
      mlError.value = err?.message || '接口请求失败'
    } finally {
      if (mlInflightPromise === task) mlInflightPromise = null
      if (isLatest()) mlLoading.value = false
    }
  })()
  mlInflightPromise = task
  return task
}
async function loadDebateAB() {
  const { isLatest } = debateReq.next()
  try {
    const res = await getAlgoDebateAb({ market: market.value || undefined, horizon: 5 })
    if (!isLatest()) return
    const data = res?.data
    debateABRows.value = Array.isArray(data) ? data : Array.isArray(data?.items) ? data.items : (data && typeof data === 'object' ? [data] : [])
  } catch (err) {
    if (!isLatest() || isCanceledError(err)) return
    debateABRows.value = []
  }
}
function phase5Rows(res) { const data = res?.data ?? res; return Array.isArray(data) ? data : data?.items || data?.rows || data?.events || data?.signals || (data && typeof data === 'object' ? [data] : []) }
async function loadPhase5Signals() {
  const { signal, isLatest } = phase5Req.next()
  const opts = { signal, silent: true }
  const results = await Promise.allSettled([
    getMacroCalendar({ highImpactOnly: 1, limit: 20 }, opts),
    getPickFalsification({ onlyTriggered: 1, days: 5, market: market.value || undefined }, opts),
    getSmartMoneySignals({ market: market.value || undefined, limit: 100 }, opts),
    getMicrostructureSignals({ market: market.value || undefined, limit: 100 }, opts)
  ])
  if (!isLatest()) return
  const macroRows = results[0].status === 'fulfilled' ? phase5Rows(results[0].value) : []
  const macroData = results[0].status === 'fulfilled' ? (results[0].value?.data || {}) : {}
  highImpactMacro.value = macroRows.filter(row => ['high', 'critical'].includes(String(field(row, 'impactLevel') || '').toLowerCase()) || Number(field(row, 'impactLevel')) >= 3)
  if (macroData.defenseActive && !highImpactMacro.value.length) highImpactMacro.value = [{ title: '宏观防御已激活', defenseActive: true }]
  falsificationUnavailable.value = results[1].status !== 'fulfilled' && !isCanceledError(results[1].reason)
  triggeredFalsifications.value = results[1].status === 'fulfilled' ? phase5Rows(results[1].value).filter(row => isTriggered(field(row, 'triggered'))) : []
  const keyed = (result) => Object.fromEntries(
    (result.status === 'fulfilled' ? phase5Rows(result.value) : [])
      .filter(row => row.symbol)
      .map(row => [symbolKey(row.market, row.symbol), row])
  )
  smartMoneyMap.value = keyed(results[2])
  microstructureMap.value = keyed(results[3])
}
async function loadPerformanceAndAttribution(force = false) {
  if (loadedTabs.perf && !force) return
  const { isLatest } = perfReq.next()
  perfLoading.value = true
  perfError.value = ''
  const query = { market: market.value || undefined, tradeDate: tradeDate.value || undefined }
  const results = await Promise.allSettled([getStockPickPerformance(query), getStockPickAttribution(query)])
  if (!isLatest()) return
  const perfOk = results[0].status === 'fulfilled'
  const attribOk = results[1].status === 'fulfilled'
  const perf = perfOk ? results[0].value?.data : null
  const attrib = attribOk ? results[1].value?.data : null
  performanceRows.value = Array.isArray(perf?.items) ? perf.items : Array.isArray(perf) ? perf : []
  attributionRows.value = Array.isArray(attrib?.items) ? attrib.items : Array.isArray(attrib) ? attrib : []
  if (!perfOk && !attribOk) {
    perfError.value = results[0].reason?.message || results[1].reason?.message || '接口请求失败'
  } else {
    loadedTabs.perf = true
  }
  perfLoading.value = false
}
function renderMlTrend() {
  if (!mlTrendRows.value.length) {
    if (mlTrendChart && !mlTrendChart.isDisposed?.()) {
      mlTrendChart.dispose()
      mlTrendChart = null
    }
    return
  }
  if (!mlTrendRef.value || mlTrendRef.value.clientWidth <= 0 || mlTrendRef.value.clientHeight <= 0) return
  if (!mlTrendChart || mlTrendChart.isDisposed?.() || mlTrendChart.getDom?.() !== mlTrendRef.value) {
    if (mlTrendChart && !mlTrendChart.isDisposed?.()) mlTrendChart.dispose()
    mlTrendChart = echarts.init(mlTrendRef.value)
  } else {
    mlTrendChart.resize()
  }
  const rows = mlTrendRows.value
  const dates = rows.map(row => row.asOf || row.tradeDate || row.evalDate || row.date || '')
  mlTrendChart.setOption({ tooltip: { trigger: 'axis' }, legend: { data: ['净Top5超额', '净Top10超额'] }, grid: { left: 55, right: 20, top: 30, bottom: 30 }, xAxis: { type: 'category', data: dates }, yAxis: { type: 'value', axisLabel: { formatter: '{value}%' } }, series: [{ name: '净Top5超额', type: 'line', smooth: true, data: rows.map(row => row.netTop5ExcessPct ?? row.netTop5Excess ?? null) }, { name: '净Top10超额', type: 'line', smooth: true, data: rows.map(row => row.netTop10ExcessPct ?? row.netTop10Excess ?? null) }] }, true)
}

watch(mlTrendRows, () => {
  if (insightTab.value === 'ml') nextTick(renderMlTrend)
})

onMounted(() => { loadAll() })
onBeforeUnmount(() => {
  latestListReq.cancel()
  debateReq.cancel()
  phase5Req.cancel()
  perfReq.cancel()
  mlReq.cancel()
  if (refreshMoodTimer) { clearTimeout(refreshMoodTimer); refreshMoodTimer = null }
  if (runReloadTimer) { clearTimeout(runReloadTimer); runReloadTimer = null }
  if (mlTrendChart && !mlTrendChart.isDisposed?.()) mlTrendChart.dispose()
  mlTrendChart = null
})
</script>

<style scoped>
.dropped-strip { padding: 8px 12px; border: 1px solid var(--el-color-warning-light-5); border-radius: 6px; background: var(--el-color-warning-light-9); }
.dropped-toggle { width: 100%; border: 0; padding: 0; background: transparent; color: var(--el-color-warning-dark-2); text-align: left; cursor: pointer; }
.dropped-toggle span { float: right; }
.dropped-items { display: flex; flex-wrap: wrap; gap: 6px 16px; padding-top: 8px; font-size: 12px; }
.pick-badge { margin-left: 4px; vertical-align: middle; }
.ml-trend-chart { height: 260px; margin-top: 12px; }
.ml-eval-expand { display: grid; grid-template-columns: repeat(3, minmax(150px, 1fr)); gap: 8px 16px; padding: 8px 24px; }
</style>

<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.pick-page { --mc-up: var(--stat-up, #dc2626); --mc-down: var(--stat-down, #059669); }
.mb16 { margin-bottom: 14px; }
.mono { font-family: 'SF Mono', Menlo, Consolas, monospace; font-size: 13px; }
.hero-card {
  display: flex; justify-content: space-between; align-items: center; gap: 16px; flex-wrap: wrap;
  padding: 20px 24px; border-radius: 16px; color: #fff;
  background: linear-gradient(135deg, #4f46e5 0%, #6366f1 45%, #7c3aed 100%);
  box-shadow: 0 12px 30px rgba(79, 70, 229, 0.22);
  .hero-title { font-size: 22px; font-weight: 700; }
  .hero-sub { margin-top: 4px; font-size: 13px; opacity: 0.9; display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .asof-tag { border: none; background: rgba(255,255,255,.18); color: #fff; }
}
.hero-actions { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.toolbar-uniform {
  :deep(.el-select .el-select__wrapper),
  :deep(.el-radio-button__inner),
  :deep(.el-button) {
    height: 32px;
    min-height: 32px;
    line-height: 30px;
    box-sizing: border-box;
  }
  :deep(.el-radio-button__inner) {
    padding-top: 0;
    padding-bottom: 0;
  }
}
.session-card {
  background: var(--surface-card, #fff); border: 1px solid var(--border-soft, #eef2ff);
  border-radius: 14px; padding: 14px 16px;
  &.open { border-color: #a7f3d0; }
}
.session-top { display: flex; justify-content: space-between; align-items: center; }
.session-name { font-weight: 700; }
.session-score { margin-top: 8px; font-size: 16px; font-weight: 600; }
.session-sub, .session-time { margin-top: 4px; font-size: 12px; color: var(--text-muted, #909399); }
.panel-card { border-radius: 14px; }
.ver { font-size: 12px; color: var(--text-muted, #909399); }
.panel-header { display: flex; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.panel-title { font-weight: 600; }
.panel-sub { font-size: 12px; color: var(--text-muted, #909399); }
.headline { display: flex; gap: 10px; padding: 6px 0; font-size: 13px; }
.h-src { color: #94a3b8; min-width: 72px; }
.up { color: var(--mc-up); font-weight: 600; }
.down { color: var(--mc-down); font-weight: 600; }
.drawer-block p { line-height: 1.7; margin: 0 0 12px; color: var(--text-emphasis, #303133); }
.drawer-src { font-size: 12px; color: var(--text-muted, #909399); }
.ab-strip { display: flex; flex-wrap: wrap; gap: 10px; }
.portfolio-strip { display: flex; flex-direction: column; gap: 8px; padding: 10px 12px; border: 1px solid var(--el-border-color-lighter); border-radius: 10px; background: var(--el-fill-color-light); font-size: 12px; }
.portfolio-metrics, .portfolio-debate { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 16px; }
.portfolio-title { color: var(--el-text-color-primary); font-weight: 600; }
.portfolio-reason { color: var(--el-color-warning-dark-2); }
.ab-chip {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  padding: 8px 12px; border-radius: 10px; background: var(--el-fill-color-light);
  border: 1px solid var(--el-border-color-lighter); font-size: 12px;
  &.degraded { border-color: var(--el-color-danger-light-5); background: var(--el-color-danger-light-9); }
  &.negative { border-color: var(--el-color-danger-light-7); background: var(--el-color-danger-light-9); }
  .ab-mkt { font-weight: 600; color: var(--el-text-color-primary); }
}
.signal-tags { display: flex; flex-wrap: wrap; gap: 4px; align-items: center; }
.mb8 { margin-bottom: 8px; }
.drawer-ml-box {
  padding: 10px 12px; border-radius: 10px; background: var(--el-fill-color-light);
  border: 1px solid var(--el-border-color-lighter);
}
.drawer-ml-title { display: flex; justify-content: space-between; align-items: center; font-weight: 600; font-size: 13px; margin-bottom: 6px; }
.drawer-ml-grid { display: flex; flex-wrap: wrap; gap: 10px 14px; font-size: 12px; }

@include m.phone {
  .mb16 { margin-bottom: 10px; }
  .hero-card { padding: 14px; border-radius: 14px; gap: 10px; box-shadow: none;
    .hero-title { font-size: var(--m-fs-xl); }
    .hero-sub { font-size: var(--m-fs-sm); }
  }
  .hero-actions { width: 100%; display: grid; grid-template-columns: 1fr 1fr 1fr; gap: 8px;
    .pick-date { grid-column: 1 / span 2; width: 100% !important; }
    .pick-ver { grid-column: 3; width: 100% !important; }
    .pick-mkt { grid-column: 1 / -1; display: flex;
      :deep(.el-radio-button) { flex: 1; }
      :deep(.el-radio-button__inner) { width: 100%; }
    }
    .el-button { margin-left: 0; width: 100%; padding: 0 6px; }
  }
  .toolbar-uniform { :deep(.el-select .el-select__wrapper), :deep(.el-radio-button__inner), :deep(.el-button) { height: var(--m-tap); min-height: var(--m-tap); line-height: calc(var(--m-tap) - 2px); } }
  .session-card { padding: 10px 12px; margin-bottom: 8px; border-radius: 12px; }
  .session-score { margin-top: 4px; font-size: var(--m-fs-md); }
  .headline { flex-direction: column; gap: 2px; padding: 6px 0; border-bottom: 1px dashed var(--el-border-color-lighter); &:last-child { border-bottom: 0; } }
  .h-src { min-width: 0; font-size: var(--m-fs-xs); }
  .panel-card :deep(.el-card__body) { padding: 8px !important; }
  .pick-mlist { min-height: 100px; }
  .pk-card { padding: 10px 12px; }
  .pk-top { display: flex; align-items: center; gap: 10px; }
  .pk-rank { flex: none; width: 24px; height: 24px; line-height: 24px; text-align: center; border-radius: 6px; background: var(--el-fill-color); font-size: 12px; color: var(--el-text-color-secondary); }
  .pk-name { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px;
    b { font-size: var(--m-fs-md); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .sub { font-size: var(--m-fs-xs); color: var(--el-text-color-secondary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  }
  .pk-quote { flex: none; display: flex; flex-direction: column; align-items: flex-end; gap: 2px; b { font-size: var(--m-fs-md); } span { font-size: 13px; } }
  .pk-tags { display: flex; align-items: center; gap: 6px; margin-top: 8px; }
  .pk-score { margin-left: auto; font-size: var(--m-fs-xs); color: var(--el-text-color-secondary); b { color: var(--el-color-primary); font-size: 13px; } }
  .pk-sum { margin: 8px 0 0; font-size: 13px; line-height: 1.55; color: var(--el-text-color-regular); display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
  .pk-acts { display: flex; gap: 8px; margin-top: 10px;
    .el-button { flex: 1; margin-left: 0; min-height: 34px; }
  }
  .drawer-block p { font-size: 14px; }
}
</style>
