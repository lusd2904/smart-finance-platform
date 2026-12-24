<template>
  <div class="app-container pro-terminal-page" :class="{ 'is-fullscreen': isFullscreen }">
    <!-- 顶部状态栏：左侧开盘大盘指数，右侧搜索、资金与操作 -->
    <div class="terminal-topbar">
      <!-- 动态大盘指数区：美股全时段显示（夜盘/盘前/盘中/盘后），港股A股开盘时显示 -->
      <div class="topbar-indices-wrap">
        <div
          v-for="idx in activeMarketIndices"
          :key="idx.symbol"
          class="index-card-chip"
          :class="idx.changeRate >= 0 ? 'up' : 'down'"
          :title="`${idx.name} (${idx.symbol}) · ${idx.sessionStatus.label}`"
        >
          <span class="mkt-session-badge" :class="idx.sessionStatus.sessionTag">
            {{ idx.sessionStatus.sessionName }}
          </span>
          <span class="idx-name">{{ idx.name }}</span>
          <span class="idx-price">{{ Number(idx.price || 0).toFixed(2) }}</span>
          <span class="idx-change">
            {{ idx.changeRate >= 0 ? '+' : '' }}{{ Number(idx.changeRate || 0).toFixed(2) }}%
          </span>
        </div>
      </div>

      <!-- 右侧自适应工具栏：搜索框、可用资金胶囊与功能按钮 -->
      <div class="topbar-right-controls">
        <el-autocomplete
          v-model="searchKeyword"
          :fetch-suggestions="querySearchStocks"
          value-key="symbol"
          placeholder="搜索全市场代码 / 名称"
          size="small"
          class="top-search-box"
          :prefix-icon="Search"
          clearable
          @select="handleSearchSelect"
        >
          <template #default="{ item }">
            <div class="search-item-line">
              <span class="s-sym">{{ item.symbol }}</span>
              <span class="s-nm">{{ item.name }}</span>
              <el-tag size="small" effect="plain" class="s-mkt">{{ item.market }}</el-tag>
            </div>
          </template>
        </el-autocomplete>

        <!-- 资金胶囊 (严格单行不换行) -->
        <div class="cash-stat-capsule">
          <span class="cash-label">可用资金</span>
          <span class="cash-amount">{{ cashCurrency }} {{ Number(accountCash || 0).toLocaleString('en-US', { minimumFractionDigits: 2 }) }}</span>
        </div>

        <el-tooltip
          :content="autoTradeConfigured ? (autoTradeEnabled ? '自动交易已开启' : '打开自动交易') : '未配置长桥 Key，无法打开自动交易'"
          placement="bottom"
        >
          <div class="auto-trade-switch" :class="{ disabled: !autoTradeConfigured }">
            <span class="auto-trade-label">量化</span>
            <el-switch
              :model-value="autoTradeEnabled"
              :disabled="!autoTradeConfigured || autoTradeSaving"
              :loading="autoTradeSaving"
              size="small"
              @change="onToggleAutoTrade"
            />
          </div>
        </el-tooltip>
        <span class="live-flag" :class="liveMode ? 'on' : 'off'">{{ liveMode ? 'LIVE' : '无数据' }}</span>
        <el-tooltip content="刷新真实行情" placement="bottom">
          <el-button circle size="small" :icon="Refresh" @click="refreshLive" />
        </el-tooltip>
        <el-tooltip :content="isFullscreen ? '退出全屏' : '全屏盯盘模式'" placement="bottom">
          <el-button circle size="small" :icon="FullScreen" @click="toggleFullscreen" />
        </el-tooltip>
      </div>
    </div>

    <el-alert
      v-if="brokerAuthExpired"
      type="error"
      show-icon
      :closable="false"
      class="broker-expired-banner"
      :title="brokerAuthMessage || '长桥 Access Token 已过期（401003），券商轮询已暂停，请更新凭据后重试'"
    >
      <template #default>
        <el-button link type="primary" size="small" @click="router.push('/trade/account/longbridge')">前往更新长桥凭据</el-button>
        <el-button link type="primary" size="small" @click="retryAfterBrokerAuth">重试连接</el-button>
      </template>
    </el-alert>

    <!-- 移动端 / 窄屏分栏切换（<992px 显示） -->
    <div class="mobile-pane-tabs">
      <button
        type="button"
        class="mobile-pane-btn"
        :class="{ active: mobilePane === 'watchlist' }"
        @click="switchMobilePane('watchlist')"
      >
        自选 ({{ filteredStocks.length }})
      </button>
      <button
        type="button"
        class="mobile-pane-btn"
        :class="{ active: mobilePane === 'chart' }"
        @click="switchMobilePane('chart')"
      >
        行情图表
      </button>
      <button
        type="button"
        class="mobile-pane-btn"
        :class="{ active: mobilePane === 'trade' }"
        @click="switchMobilePane('trade')"
      >
        下单与盘口
      </button>
    </div>

    <!-- 终端主三栏布局 -->
    <div class="terminal-main-grid" :data-mobile-pane="mobilePane">
      <!-- ====================== 左侧：自选清单面板 ====================== -->
      <aside class="panel-card left-pane">
        <div class="panel-head">
          <div class="head-left">
            <el-icon class="star-icon"><StarFilled /></el-icon>
            <span class="head-title">自选清单</span>
            <span class="count-badge">{{ filteredStocks.length }}</span>
          </div>
          <el-dropdown trigger="click" @command="handleGroupChange">
            <span class="group-select-btn">
              {{ currentGroup }} <el-icon><ArrowDown /></el-icon>
            </span>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item v-for="g in watchGroupNames" :key="g" :command="g">{{ g === '全部' ? '全部自选' : g }}</el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </div>

        <!-- 过滤与多维排序 -->
        <div class="watchlist-toolbar">
          <el-input
            v-model="watchFilterKw"
            placeholder="过滤代码/名称..."
            size="small"
            clearable
            :prefix-icon="Search"
            class="watch-filter-input"
          />
          <div class="sort-actions-bar">
            <span
              class="sort-tab"
              :class="{ active: sortField === 'changeRate' }"
              @click="toggleSort('changeRate')"
            >
              涨跌幅 <i :class="sortOrder === 'desc' && sortField === 'changeRate' ? 'el-icon-caret-bottom' : 'el-icon-caret-top'" />
            </span>
            <span
              class="sort-tab"
              :class="{ active: sortField === 'price' }"
              @click="toggleSort('price')"
            >
              现价
            </span>
            <span
              class="sort-tab"
              :class="{ active: sortField === 'turnover' }"
              @click="toggleSort('turnover')"
            >
              成交额
            </span>
          </div>
        </div>

        <!-- 自选标的列表 -->
        <div class="watchlist-body">
          <el-empty
            v-if="!sortedWatchStocks.length"
            description="暂无自选，请先在自选清单添加标的"
            :image-size="64"
          />
          <div
            v-for="item in sortedWatchStocks"
            :key="item.symbol + '.' + item.market"
            class="stock-row-card"
            :class="{ active: activeSymbol === item.symbol }"
            @click="selectStock(item)"
          >
            <div class="stock-info">
              <div class="sym-line">
                <span class="stock-code">{{ item.symbol }}</span>
                <span class="market-badge" :class="item.market.toLowerCase()">{{ item.market }}</span>
              </div>
              <div class="stock-name">{{ item.name }}</div>
            </div>

            <!-- 微型 Sparkline 走势图 -->
            <div class="sparkline-box">
              <svg viewBox="0 0 60 22" class="spark-svg">
                <path
                  :d="renderSparklinePath(item.sparkline)"
                  fill="none"
                  :stroke="item.changeRate >= 0 ? 'var(--stat-up, #dc2626)' : 'var(--stat-down, #059669)'"
                  stroke-width="1.6"
                  stroke-linecap="round"
                />
              </svg>
            </div>

            <div class="price-info">
              <div class="price-val" :class="getPriceFlashClass(item.symbol)">
                {{ fmtPx(item.price) }}
              </div>
              <div class="change-pill" :class="item.price ? (item.changeRate >= 0 ? 'up' : 'down') : ''">
                {{ item.price ? fmtSigned(item.changeRate) + '%' : '--' }}
              </div>
            </div>
          </div>
        </div>

        <!-- 底部组合涨跌统计 -->
        <div class="watchlist-footer">
          <div class="footer-stat-line">
            <span class="lbl">自选组合今日走势</span>
            <span class="val" :class="watchStats.avg >= 0 ? 'up' : 'down'">{{ fmtSigned(watchStats.avg) }}%</span>
          </div>
          <div class="stat-progress-bar">
            <div class="bar-segment up-seg" :style="{ width: watchStats.upPct + '%' }"></div>
            <div class="bar-segment down-seg" :style="{ width: watchStats.downPct + '%' }"></div>
          </div>
          <div class="stat-sub-info">
            <span class="up">● 上涨 {{ watchStats.up }}</span>
            <span class="flat">● 平盘 {{ watchStats.flat }}</span>
            <span class="down">● 下跌 {{ watchStats.down }}</span>
          </div>
        </div>
      </aside>

      <!-- ====================== 中间：深度行情图表与多维分析 ====================== -->
      <section class="panel-card center-pane">
        <!-- 标的大字行情看板 -->
        <div class="ticker-board-card">
          <div class="ticker-top-row">
            <div class="ticker-meta-block">
              <div class="name-line">
                <span class="big-symbol">{{ activeStock.symbol }}</span>
                <span class="full-name">{{ activeStock.name }}</span>
                <el-tag v-if="activeStock.category" size="small" effect="plain" class="category-tag">{{ activeStock.category }}</el-tag>
                <el-tag size="small" type="warning" effect="dark" class="ai-score-pill">
                  AI 研判 {{ activeStock.aiScore != null ? activeStock.aiScore + '分' : '--' }}
                </el-tag>
              </div>
              <div class="sub-meta-line">
                <span>市场: {{ activeStock.market }} ({{ activeStock.currency }})</span>
                <span class="split-dot">·</span>
                <span class="status-live">● {{ activeSession.label }}</span>
              </div>
            </div>

            <!-- 超大实时价格看板 (带跳动闪烁) -->
            <div class="ticker-price-block" :class="heroPriceClass">
              <div class="main-price-num">
                {{ fmtNum(activeStock.price, 3) }}
                <span class="currency-unit">{{ activeStock.currency }}</span>
              </div>
              <div class="chg-rate-line">
                <span class="chg-num">{{ fmtSigned(activeStock.change, 3) }}</span>
                <span class="chg-pct">({{ fmtSigned(activeStock.changeRate) }}%)</span>
              </div>
            </div>
          </div>

          <!-- 紧凑指标矩阵 (12 项) -->
          <div class="quote-metrics-grid">
            <div class="q-cell"><span class="q-lbl">今开</span><span class="q-val" :class="activeStock.open >= activeStock.prevClose ? 'up' : 'down'">{{ fmtNum(activeStock.open, 3) }}</span></div>
            <div class="q-cell"><span class="q-lbl">最高</span><span class="q-val up">{{ fmtNum(activeStock.high, 3) }}</span></div>
            <div class="q-cell"><span class="q-lbl">最低</span><span class="q-val down">{{ fmtNum(activeStock.low, 3) }}</span></div>
            <div class="q-cell"><span class="q-lbl">昨收</span><span class="q-val">{{ fmtNum(activeStock.prevClose, 3) }}</span></div>
            <div class="q-cell"><span class="q-lbl">成交量</span><span class="q-val">{{ formatVolume(activeStock.volume) }}</span></div>
            <div class="q-cell"><span class="q-lbl">成交额</span><span class="q-val">{{ formatTurnover(activeStock.turnover) }}</span></div>
            <div class="q-cell"><span class="q-lbl">换手率</span><span class="q-val">{{ dash(activeStock.turnoverRate) }}</span></div>
            <div class="q-cell"><span class="q-lbl">振幅</span><span class="q-val">{{ dash(activeStock.amplitude) }}</span></div>
            <div class="q-cell"><span class="q-lbl">量比</span><span class="q-val">{{ dash(activeStock.volumeRatio) }}</span></div>
            <div class="q-cell"><span class="q-lbl">市盈率(TTM)</span><span class="q-val">{{ dash(activeStock.peTTM || activeStock.pe) }}</span></div>
            <div class="q-cell"><span class="q-lbl">市净率 PB</span><span class="q-val">{{ dash(activeStock.pb) }}</span></div>
            <div class="q-cell"><span class="q-lbl">总市值</span><span class="q-val">{{ dash(activeStock.marketCap) }}</span></div>
          </div>
        </div>

        <!-- 图表控制栏 -->
        <div class="chart-action-bar">
          <div class="period-button-group">
            <button
              v-for="p in periodOptions"
              :key="p.value"
              class="period-toggle-btn"
              :class="{ active: currentPeriod === p.value }"
              @click="setPeriod(p.value)"
            >
              {{ p.label }}
            </button>
          </div>

          <div class="indicator-group-wrap">
            <span class="ind-lbl">主图:</span>
            <el-checkbox-group v-model="mainIndicators" size="small" @change="renderECharts">
              <el-checkbox-button value="MA">MA均线</el-checkbox-button>
              <el-checkbox-button value="EMA">EMA</el-checkbox-button>
              <el-checkbox-button value="BOLL">BOLL</el-checkbox-button>
            </el-checkbox-group>

            <span class="ind-lbl" style="margin-left: 12px">副图:</span>
            <el-radio-group v-model="subIndicator" size="small" @change="renderECharts">
              <el-radio-button value="VOL">VOL量</el-radio-button>
              <el-radio-button value="MACD">MACD</el-radio-button>
              <el-radio-button value="KDJ">KDJ</el-radio-button>
              <el-radio-button value="RSI">RSI</el-radio-button>
            </el-radio-group>
          </div>
        </div>

        <!-- 专业级 ECharts 图表主画板 -->
        <div class="chart-canvas-container">
          <div ref="chartContainerRef" class="echarts-inner-dom"></div>
          <div v-if="chartEmptyReason" class="chart-empty-overlay">
            <div class="chart-empty-title">{{ chartEmptyReason }}</div>
            <div class="chart-empty-actions">
              <el-button v-if="currentPeriod !== 'daily'" size="small" type="primary" plain @click="setPeriod('daily')">切换至日K</el-button>
              <el-button size="small" @click="reloadActiveChart">重新加载</el-button>
            </div>
          </div>
        </div>

        <!-- 底部多维投研分析抽屉 -->
        <div class="center-bottom-drawer">
          <el-tabs v-model="activeBottomTab" class="sub-analysis-tabs">
            <!-- Tab 1: AI 智能研判 -->
            <el-tab-pane name="ai">
              <template #label>
                <span class="tab-pill-label"><el-icon><MagicStick /></el-icon> AI 智能研判</span>
              </template>
              <div class="tab-pane-ai">
                <div class="ai-summary-header">
                  <span class="verdict-badge" :class="activeStock.aiScore >= 85 ? 'bull' : 'neutral'">
                    {{ activeStock.aiVerdict }}
                  </span>
                  <span class="conf-text">模型综合置信度: <strong>{{ activeStock.aiScore != null ? fmtNum(activeStock.aiScore, 1) + '%' : '--' }}</strong></span>
                </div>
                <div class="ai-opinion-box">
                  <p>{{ activeStock.aiSummary || '暂无该标的 AI 研判，请到 AI 研判工作台生成。' }}</p>
                </div>
                <div class="factor-chips-row">
                  <div v-for="f in activeStock.factors" :key="f.name" class="factor-score-chip">
                    <span class="f-lbl">{{ f.name }}</span>
                    <span class="f-val" :class="f.score >= 80 ? 'up' : ''">{{ f.score }}分</span>
                  </div>
                </div>
              </div>
            </el-tab-pane>

            <!-- Tab 2: 实时快讯舆情 -->
            <el-tab-pane name="news">
              <template #label>
                <span class="tab-pill-label"><el-icon><Document /></el-icon> 标的快讯与舆情</span>
              </template>
              <div class="tab-pane-news">
                <div v-if="!(activeStock.news && activeStock.news.length)" class="empty-hint-text">暂无该标的快讯</div>
                <div v-for="item in activeStock.news" :key="item.id" class="news-item-line">
                  <span class="sentiment-pill" :class="item.sentiment">
                    {{ item.sentiment === 'bull' ? '利多' : item.sentiment === 'bear' ? '利空' : '中性' }}
                  </span>
                  <span class="news-txt">{{ item.title }}</span>
                  <span class="news-src">{{ item.source }}</span>
                  <span class="news-time">{{ item.time }}</span>
                </div>
              </div>
            </el-tab-pane>

            <!-- Tab 3: 主力资金博弈 -->
            <el-tab-pane name="flow">
              <template #label>
                <span class="tab-pill-label"><el-icon><PieChart /></el-icon> 资金大单博弈</span>
              </template>
              <div class="tab-pane-flow">
                <div v-if="!hasCapitalFlow" class="empty-hint-text">暂无资金流向数据</div>
                <div v-else class="flow-cards-grid">
                  <div class="flow-stat-cell">
                    <span class="flow-lbl">超大单净流入</span>
                    <span class="flow-val up">+{{ activeStock.capitalFlow.superIn - activeStock.capitalFlow.superOut }} 万</span>
                  </div>
                  <div class="flow-stat-cell">
                    <span class="flow-lbl">大单净流入</span>
                    <span class="flow-val up">+{{ activeStock.capitalFlow.largeIn - activeStock.capitalFlow.largeOut }} 万</span>
                  </div>
                  <div class="flow-stat-cell">
                    <span class="flow-lbl">中单净流入</span>
                    <span class="flow-val down">{{ activeStock.capitalFlow.midIn - activeStock.capitalFlow.midOut }} 万</span>
                  </div>
                  <div class="flow-stat-cell highlight">
                    <span class="flow-lbl">当日主力净额</span>
                    <span class="flow-val up font-bold">+{{ activeStock.capitalFlow.netInflow }} 万</span>
                  </div>
                </div>
              </div>
            </el-tab-pane>
          </el-tabs>
        </div>
      </section>

      <!-- ====================== 右侧：流式垂直容器 (高度滑动仅限制在右侧一栏) ====================== -->
      <aside class="right-pane">
        <!-- 1. 顶部 Tab 模块：基本信息 / 盘口 / 逐笔 -->
        <div class="depth-stream-card">
          <el-tabs v-model="rightTopTab" class="tight-tabs">
            <!-- 1.1 基本信息 Tab (默认打开，指标自然展示，无内部滚动条) -->
            <el-tab-pane label="基本信息" name="info">
              <div class="stock-full-info-view">
                <!-- 标的抬头与收藏/提醒 -->
                <div class="info-top-header">
                  <div class="info-symbol-title">
                    <span class="code">{{ activeStock.symbol }}</span>
                    <span class="name">{{ activeStock.name }}</span>
                  </div>
                  <div class="info-header-acts">
                    <el-tooltip :content="isFavorited ? '取消自选' : '加入自选'" placement="top">
                      <el-icon
                        class="act-heart"
                        :class="{ favorited: isFavorited, disabled: favoriteLoading }"
                        @click="toggleFavorite"
                      ><StarFilled /></el-icon>
                    </el-tooltip>
                  </div>
                </div>

                <!-- 报价大字看板 (像素级还原) -->
                <div class="info-hero-price-box" :class="activeStock.changeRate >= 0 ? 'up' : 'down'">
                  <span class="price-main-num">{{ fmtPx(activeStock.price, 3) }}</span>
                  <span class="price-arrow">{{ activeStock.changeRate >= 0 ? '↑' : '↓' }}</span>
                  <span class="price-chg-val">{{ fmtSigned(activeStock.change, 3) }}</span>
                  <span class="price-chg-pct">{{ fmtSigned(activeStock.changeRate) }}%</span>
                </div>

                <!-- 时段状态与市场标识 -->
                <div class="info-status-badges-row">
                  <span class="quote-time-text">{{ toBeijingDisplay(activeStock.quoteTime) || activeSession.label }}</span>
                  <div class="biz-badges-group">
                    <span class="biz-badge flag">{{ activeStock.market === 'US' ? '🇺🇸' : activeStock.market === 'HK' ? '🇭🇰' : '🇨🇳' }}</span>
                    <span v-if="activeStock.bids?.length || activeStock.asks?.length" class="biz-badge l2">⚡L2</span>
                    <span class="biz-badge">{{ activeCurrency }}</span>
                  </div>
                </div>

                <!-- 核心双列指标网格 (前3行常驻展示) -->
                <div class="info-detailed-metrics-grid">
                  <div class="m-row">
                    <div class="m-cell"><span class="m-lbl">最高</span><span class="m-val up">{{ fmtPx(activeStock.high, 3) }}</span></div>
                    <div class="m-cell"><span class="m-lbl">最低</span><span class="m-val down">{{ fmtPx(activeStock.low, 3) }}</span></div>
                  </div>
                  <div class="m-row">
                    <div class="m-cell"><span class="m-lbl">今开</span><span class="m-val" :class="activeStock.open >= activeStock.prevClose ? 'up' : 'down'">{{ fmtPx(activeStock.open, 3) }}</span></div>
                    <div class="m-cell"><span class="m-lbl">昨收</span><span class="m-val">{{ fmtPx(activeStock.prevClose, 3) }}</span></div>
                  </div>
                  <div class="m-row">
                    <div class="m-cell"><span class="m-lbl">成交量</span><span class="m-val">{{ activeStock.volumeText || formatVolume(activeStock.volume) }}</span></div>
                    <div class="m-cell"><span class="m-lbl">成交额</span><span class="m-val">{{ activeStock.turnoverText || formatTurnover(activeStock.turnover) }}</span></div>
                  </div>

                  <!-- 点击展开时在当前页面自然展开 (共11行) -->
                  <template v-if="isInfoExpanded">
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">市值 ⓘ</span><span class="m-val">{{ activeStock.marketCap }}</span></div>
                      <div class="m-cell"><span class="m-lbl">总股本</span><span class="m-val">{{ activeStock.totalShares }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">流通值</span><span class="m-val">{{ activeStock.floatMarketCap }}</span></div>
                      <div class="m-cell"><span class="m-lbl">流通股</span><span class="m-val">{{ activeStock.floatShares }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">市盈率TTM</span><span class="m-val">{{ activeStock.peTTM }}</span></div>
                      <div class="m-cell"><span class="m-lbl">市盈率(静)</span><span class="m-val">{{ activeStock.peStatic }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">市净率</span><span class="m-val">{{ activeStock.pb }}</span></div>
                      <div class="m-cell"><span class="m-lbl">市盈率(动)</span><span class="m-val">{{ activeStock.peDynamic }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">委 比</span><span class="m-val" :class="String(activeStock.weibi).startsWith('-') ? 'down' : 'up'">{{ activeStock.weibi }}</span></div>
                      <div class="m-cell"><span class="m-lbl">量 比</span><span class="m-val">{{ activeStock.volumeRatio }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">股息TTM</span><span class="m-val">{{ activeStock.dividendTTM }}</span></div>
                      <div class="m-cell"><span class="m-lbl">股息率TTM</span><span class="m-val">{{ activeStock.dividendYieldTTM }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">52周最高</span><span class="m-val up">{{ fmtPx(activeStock.high52, 3) }}</span></div>
                      <div class="m-cell"><span class="m-lbl">52周最低</span><span class="m-val down">{{ fmtPx(activeStock.low52, 3) }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">历史最高</span><span class="m-val up">{{ fmtPx(activeStock.historyHigh, 3) }}</span></div>
                      <div class="m-cell"><span class="m-lbl">历史最低</span><span class="m-val down">{{ fmtPx(activeStock.historyLow, 3) }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">平均价</span><span class="m-val up">{{ fmtPx(activeStock.avgPrice, 3) }}</span></div>
                      <div class="m-cell"><span class="m-lbl">振 幅</span><span class="m-val">{{ activeStock.amplitude }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">换手率</span><span class="m-val">{{ activeStock.turnoverRate }}</span></div>
                      <div class="m-cell"><span class="m-lbl">每 手</span><span class="m-val">{{ activeStock.lotSize }}</span></div>
                    </div>
                    <div class="m-row">
                      <div class="m-cell"><span class="m-lbl">Beta ⓘ</span><span class="m-val">{{ activeStock.beta }}</span></div>
                      <div class="m-cell"><span class="m-lbl"></span><span class="m-val"></span></div>
                    </div>
                  </template>
                </div>

                <!-- 底部展开 / 收起触发横条 (点击在右栏原位平滑展开) -->
                <div class="info-expand-toggle-bar" @click="isInfoExpanded = !isInfoExpanded">
                  <div class="toggle-line"></div>
                  <div class="toggle-btn-circle" :class="{ expanded: isInfoExpanded }">
                    <el-icon v-if="!isInfoExpanded"><ArrowDown /></el-icon>
                    <el-icon v-else><ArrowUp /></el-icon>
                  </div>
                  <div class="toggle-line"></div>
                </div>
              </div>
            </el-tab-pane>

            <!-- 1.2 盘口 Tab -->
            <el-tab-pane label="盘口" name="depth">
              <div class="orderbook-wrap">
                <!-- 卖盘 (Asks 10 -> 1) -->
                <div class="order-section asks">
                  <div
                    v-for="ask in activeStock.asks"
                    :key="ask.level"
                    class="book-row ask-line"
                    @click="fillOrderPrice(ask.price)"
                  >
                    <div class="depth-bar-fill ask-fill" :style="{ width: `${ask.percent}%` }"></div>
                    <span class="level-tag">{{ ask.level }}</span>
                    <span class="price-cell down">{{ fmtPx(ask.price) }}</span>
                    <span class="vol-cell">{{ ask.volume.toLocaleString() }}</span>
                  </div>
                </div>

                <!-- 中间现价与价差条 -->
                <div class="book-mid-divider">
                  <span class="mid-price-tag" :class="heroPriceClass">{{ fmtPx(activeStock.price, 3) }}</span>
                  <span class="spread-hint">买卖价差 {{ orderbookSpreadText }}</span>
                </div>

                <!-- 买盘 (Bids 1 -> 10) -->
                <div class="order-section bids">
                  <div
                    v-for="bid in activeStock.bids"
                    :key="bid.level"
                    class="book-row bid-line"
                    @click="fillOrderPrice(bid.price)"
                  >
                    <div class="depth-bar-fill bid-fill" :style="{ width: `${bid.percent}%` }"></div>
                    <span class="level-tag">{{ bid.level }}</span>
                    <span class="price-cell up">{{ fmtPx(bid.price) }}</span>
                    <span class="vol-cell">{{ bid.volume.toLocaleString() }}</span>
                  </div>
                </div>
              </div>
            </el-tab-pane>

            <!-- 1.3 逐笔 Tab -->
            <el-tab-pane label="逐笔" name="trades">
              <div class="trades-list-stream">
                <div class="stream-header-row">
                  <span>时间</span>
                  <span>价格</span>
                  <span>量(股)</span>
                  <span>性质</span>
                </div>
                <div
                  v-for="(t, idx) in activeStock.trades"
                  :key="idx"
                  class="stream-item-row"
                >
                  <span class="col-time">{{ t.time }}</span>
                  <span class="col-price" :class="t.side === 'buy' ? 'up' : 'down'">{{ fmtPx(t.price) }}</span>
                  <span class="col-vol">{{ t.volume }}</span>
                  <span class="col-side" :class="t.side === 'buy' ? 'side-b' : 'side-s'">
                    {{ t.side === 'buy' ? '买盘' : '卖盘' }}
                  </span>
                </div>
              </div>
            </el-tab-pane>
          </el-tabs>
        </div>

        <!-- 2. 标的量化区间微卡 (大幅压缩高度，紧凑精致) -->
        <div class="range-metric-card">
          <div class="range-top-info">
            <span class="r-lbl">52周价格区间</span>
            <span class="r-sub">当前处于 {{ get52WeekPosition() }}% 分位</span>
          </div>
          <div class="range-track-bar">
            <span class="r-low">{{ fmtPx(activeStock.low52) }}</span>
            <div class="track-bg">
              <div class="track-dot" :style="{ left: `${get52WeekPosition()}%` }"></div>
            </div>
            <span class="r-high">{{ fmtPx(activeStock.high52) }}</span>
          </div>
          <div class="range-extra-info">
            <span>Beta系数: <strong>{{ activeStock.beta }}</strong></span>
            <span>股息率: <strong>{{ activeStock.dividendYield }}</strong></span>
          </div>
        </div>

        <!-- 3. 专业级快捷交易下单面板 (全面压缩高度与间距，精致紧凑) -->
        <div class="quick-trade-card">
          <!-- 方向选择按钮 (买入 / 卖出) -->
          <div class="trade-side-switcher">
            <button
              class="side-btn buy-btn"
              :class="{ active: tradeForm.side === 'BUY' }"
              @click="tradeForm.side = 'BUY'"
            >
              买入 {{ activeStock.symbol }}
            </button>
            <button
              class="side-btn sell-btn"
              :class="{ active: tradeForm.side === 'SELL' }"
              @click="tradeForm.side = 'SELL'"
            >
              卖出 {{ activeStock.symbol }}
            </button>
          </div>

          <!-- 订单类型 -->
          <div class="form-item-line">
            <span class="f-lbl">类型</span>
            <el-radio-group v-model="tradeForm.type" size="small" class="order-type-radios">
              <el-radio-button value="LIMIT">限价单 LO</el-radio-button>
              <el-radio-button value="MARKET">市价单 MO</el-radio-button>
            </el-radio-group>
          </div>

          <!-- 委托价格 -->
          <div class="form-item-line" v-if="tradeForm.type === 'LIMIT'">
            <span class="f-lbl">价格</span>
            <div class="stepper-wrap">
              <el-input-number
                v-model="tradeForm.price"
                :min="0.001"
                :precision="3"
                :step="0.01"
                size="small"
                controls-position="right"
                style="width: 100%"
              />
              <button type="button" class="fill-latest-btn" @click="fillOrderPrice(activeStock.price)">最新</button>
            </div>
          </div>

          <!-- 委托数量 -->
          <div class="form-item-line">
            <span class="f-lbl">数量</span>
            <el-input-number
              v-model="tradeForm.quantity"
              :min="activeLotSize"
              :step="activeLotSize"
              :precision="0"
              size="small"
              controls-position="right"
              style="width: 100%"
            />
          </div>
          <div v-if="lotValidationHint" class="order-disabled-hint" style="margin-top:-2px;margin-bottom:4px;color:#f56c6c;font-size:11.5px;line-height:1.4">
            {{ lotValidationHint }}
          </div>

          <!-- 快捷仓位比例胶囊 -->
          <div class="ratio-pill-row">
            <button type="button" class="r-pill" @click="applyRatio(0.25)">25%</button>
            <button type="button" class="r-pill" @click="applyRatio(0.50)">50%</button>
            <button type="button" class="r-pill" @click="applyRatio(0.75)">75%</button>
            <button type="button" class="r-pill" @click="applyRatio(1.00)">全仓</button>
          </div>

          <!-- 名义金额与预估信息 -->
          <div class="trade-cost-summary">
            <div class="cost-line">
              <span>名义金额 ({{ activeCurrency }}):</span>
              <strong class="cost-val">{{ activeCurrency }} {{ calcNotional().toLocaleString('en-US', { minimumFractionDigits: 2 }) }}</strong>
            </div>
            <div class="cost-sub-line">
              <span>购买力({{ cashCurrency }}): {{ accountCash.toLocaleString('en-US', { minimumFractionDigits: 2 }) }}</span>
              <span>每手 {{ activeLotSize }} 股</span>
            </div>
            <div v-if="isCrossCurrency" class="cross-currency-hint">
              跨币种下单（账户 {{ cashCurrency }} / 标的 {{ activeCurrency }}），将由后端结合实时汇率校验购买力
            </div>
            <div v-if="orderDisabledReason" class="order-disabled-hint">
              {{ orderDisabledReason }}
            </div>
          </div>

          <!-- 极速下单按钮 -->
          <el-button
            class="do-order-btn"
            :class="tradeForm.side === 'BUY' ? 'btn-order-buy' : 'btn-order-sell'"
            :loading="orderSubmitting"
            :disabled="Boolean(orderDisabledReason)"
            @click="submitBrokerOrder"
          >
            极速{{ tradeForm.side === 'BUY' ? '买入' : '卖出' }} {{ activeStock.symbol }} ({{ tradeForm.quantity || 0 }} 股)
          </el-button>
        </div>

        <!-- 4. 当日委托与持仓小型监控面板 -->
        <div class="bottom-orders-card">
          <el-tabs v-model="bottomRightTab" class="tight-tabs">
            <el-tab-pane :label="`当日委托 (${mockOrders.length})`" name="orders">
              <div class="orders-scroll-list">
                <div v-for="o in mockOrders" :key="o.id" class="order-item-card">
                  <div class="o-main">
                    <span class="o-side-badge" :class="o.side === 'BUY' ? 'up' : 'down'">
                      {{ o.side === 'BUY' ? '买' : '卖' }}
                    </span>
                    <span class="o-code">{{ o.symbol }}</span>
                    <span class="o-detail">{{ o.quantity }}股 @ {{ o.price }}</span>
                  </div>
                  <div class="o-act">
                    <el-tag size="small" :type="o.status === '已成交' ? 'success' : 'info'">{{ o.status }}</el-tag>
                    <el-button v-if="o.open || o.status === '待成交' || o.status === '已提交'" link type="danger" size="small" @click="cancelBrokerOrder(o)">撤单</el-button>
                  </div>
                </div>
                <div v-if="!mockOrders.length" class="empty-hint-text">暂无当日委托</div>
              </div>
            </el-tab-pane>

            <el-tab-pane :label="`持仓 (${mockPositions.length})`" name="pos">
              <div class="positions-scroll-list">
                <div
                  v-for="p in mockPositions"
                  :key="p.symbol"
                  class="pos-item-card"
                  @click="selectStockBySymbol(p.symbol)"
                >
                  <div class="p-main">
                    <span class="p-code">{{ p.symbol }}</span>
                    <span class="p-qty">{{ p.quantity }} 股</span>
                  </div>
                  <div class="p-stat">
                    <div class="p-val">市值 {{ fmtNum(p.quantity * p.currentPrice) }}</div>
                    <div class="p-pnl" :class="p.pnl >= 0 ? 'up' : 'down'">
                      {{ p.pnl >= 0 ? '+' : '' }}{{ p.pnlRate }}%
                    </div>
                  </div>
                </div>
                <div v-if="!mockPositions.length" class="empty-hint-text">暂无持仓数据</div>
              </div>
            </el-tab-pane>
          </el-tabs>
        </div>
      </aside>
    </div>
  </div>
</template>

<script setup name="MarketTerminal">
import { ref, computed, onMounted, onActivated, onDeactivated, onBeforeUnmount, nextTick, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, ElNotification, ElMessageBox } from 'element-plus'
import {
  Search, Refresh, FullScreen, StarFilled, ArrowDown, ArrowUp,
  MagicStick, Document, PieChart
} from '@element-plus/icons-vue'
import echarts from '@/utils/echarts'
import { isDarkTheme } from '@/utils/echartsTheme'
import { isBrokerAuthExpiredError } from '@/utils/request'
import useSettingsStore from '@/store/modules/settings'
import { shouldShowMarketChip, getMarketSessionStatus } from './sessionHours'
import {
  PERIOD_OPTIONS,
  applyBarsToQuote,
  applyBrokerSnapshot,
  applyQuoteMath,
  blankStock,
  calc52WeekPosition,
  calcOrderbookSpread,
  collectWatchGroupNames,
  computeWatchStats,
  currencyOf,
  dash,
  extractAccountBalance,
  fillIfEmpty,
  filterWatchStocks,
  fmtNum,
  fmtPx,
  fmtSigned,
  formatTurnover,
  formatVolume,
  guessNewsSentiment,
  isMinutePeriod,
  klineRangeFor,
  lastBarIsRecent,
  mapBrokerOrders,
  mapBrokerPositions,
  mapWatchRow,
  matchStockQuery,
  mergeMarketIndices,
  normalizeBook,
  normalizeTrades,
  parseLotSize,
  pickNum,
  quoteMatches,
  renderSparklinePath,
  sortWatchStocks,
  splitBrokerSymbol,
  stockIdentity,
  toBeijingDisplay
} from './quoteUtils'
import { buildTerminalChartOption } from './chartOptions'
import { bindMarketQuotesSocket, getQuotesHub } from '@/composables/useMarketQuotesWs'
import { confirmOrders } from '@/utils/orderConfirm'
import { getMarketIndexQuotes, getMarketWatchlistOverview, listMarketWatchlist, addMarketWatchlist, delMarketWatchlist, getKline, getSymbolOverview, getSymbolContent, listInstrumentUniverse } from '@/api/market'
import {
  getTradeAccount,
  getTradePositions,
  getTradeOrders,
  submitTradeOrder,
  cancelTradeOrder,
  getTradeQuoteDepth,
  getTradeQuoteTrades,
  getTradeQuoteKline,
  getTradeQuoteSnapshot,
  getAutoTradeStatus,
  saveAutoTradeSettings
} from '@/api/trade'

const settingsStore = useSettingsStore()
const route = useRoute()
const router = useRouter()

// ====================== 状态定义 ======================
const isFullscreen = ref(false)
const mobilePane = ref('chart')
const brokerAuthExpired = ref(false)
const brokerAuthMessage = ref('')
const chartEmptyReason = ref('')
const favoriteLoading = ref(false)
const isInfoExpanded = ref(false) // 默认精简3行指标，点击在右栏原位展开全部26项
const searchKeyword = ref('')
const currentGroup = ref('全部')
const watchFilterKw = ref('')
const sortField = ref('changeRate')
const sortOrder = ref('desc')
const activeSymbol = ref('')
const currentPeriod = ref('daily')
const mainIndicators = ref(['MA'])
const subIndicator = ref('VOL')
const activeBottomTab = ref('ai')
const rightTopTab = ref('info') // 默认打开右侧「基本信息」Tab
const bottomRightTab = ref('orders')
const orderSubmitting = ref(false)
const accountCash = ref(0)
const cashCurrency = ref('USD')
const liveMode = ref(false)
const configured = ref(false)
const autoTradeEnabled = ref(false)
const autoTradeConfigured = ref(false)
const autoTradeSaving = ref(false)
const sessionClock = ref(0)

// 标的数据与大盘指数
const marketIndices = ref([])
const stockUniverse = ref([])

// 价格跳动闪烁状态
const priceFlashMap = ref({})
const heroFlashState = ref('')

// 周期配置
const periodOptions = PERIOD_OPTIONS

// 快捷交易表单
const tradeForm = ref({
  side: 'BUY',
  type: 'LIMIT',
  price: null,
  quantity: 1
})

const mockOrders = ref([])
const mockPositions = ref([])

// ECharts 实例引用
const chartContainerRef = ref(null)
let chartInstance = null
let chartResizeObserver = null
let sessionTimer = null
let bookTimer = null
let unsubWatchQuotes = null
let snapshotTimer = null
let newsTimer = null
let selectDepthTimer = null
let selectNewsTimer = null
let selectSeq = 0
let pageActive = true
let searchTimer = null
let searchSeq = 0
let watchlistInitDone = false
let lastNewsFetchKey = ''
let lastNewsFetchAt = 0

function clearSelectTimers() {
  if (selectDepthTimer) {
    clearTimeout(selectDepthTimer)
    selectDepthTimer = null
  }
  if (selectNewsTimer) {
    clearTimeout(selectNewsTimer)
    selectNewsTimer = null
  }
}

// ====================== 计算属性 ======================
const activeStock = computed(() => {
  return stockUniverse.value.find(s => s.symbol === activeSymbol.value) || stockUniverse.value[0] || blankStock({})
})

const activeCurrency = computed(() => {
  return String(activeStock.value?.currency || currencyOf(activeStock.value?.market)).toUpperCase()
})

const isCrossCurrency = computed(() => {
  const acct = String(cashCurrency.value || '').toUpperCase()
  return Boolean(acct) && acct !== activeCurrency.value
})

const activeLotSize = computed(() => {
  const s = activeStock.value
  return parseLotSize(s?.lotSizeRaw ?? s?.lotSize, s?.market)
})

const lotValidationHint = computed(() => {
  const lot = activeLotSize.value
  const qty = Number(tradeForm.value.quantity)
  if (!Number.isFinite(qty) || qty <= 0) return '委托数量必须大于 0'
  if (!Number.isInteger(qty)) return '委托数量必须为整数'
  if (String(activeStock.value?.market || '').toUpperCase() === 'CN' && lot >= 100 && qty % lot !== 0 && tradeForm.value.side === 'BUY') {
    return `A股买入需为 ${lot} 股整数倍`
  }
  return ''
})

const orderDisabledReason = computed(() => {
  if (brokerAuthExpired.value) return '长桥凭据已过期（401003），请更新凭据后再下单'
  if (!configured.value) return '未配置长桥凭据，无法下单'
  const sym = activeStock.value?.symbol
  if (!sym || sym === '--') return '请先选择标的'
  if (lotValidationHint.value) return lotValidationHint.value
  if (tradeForm.value.side === 'BUY' && !isCrossCurrency.value && !(Number(accountCash.value) > 0)) {
    return `可用资金(${cashCurrency.value})为 0 或未就绪，暂不允许买入下单`
  }
  return ''
})

watch(activeLotSize, (lot) => {
  if (!lot || lot < 1) return
  const cur = Number(tradeForm.value.quantity)
  if (!Number.isFinite(cur) || cur < lot || cur % lot !== 0) {
    tradeForm.value.quantity = Math.max(lot, Math.floor((cur || lot) / lot) * lot)
  }
})

function switchMobilePane(pane) {
  mobilePane.value = pane
  if (pane === 'chart') {
    nextTick(() => {
      renderECharts()
      handleResize()
    })
  }
}

function markBrokerAuthExpired(err) {
  if (!isBrokerAuthExpiredError(err)) return false
  brokerAuthExpired.value = true
  brokerAuthMessage.value = err?.message || '长桥 Access Token 已过期（401003），券商轮询已暂停'
  configured.value = false
  stopLiveTimers()
  return true
}

function retryAfterBrokerAuth() {
  brokerAuthExpired.value = false
  brokerAuthMessage.value = ''
  refreshLive()
}

function reloadActiveChart() {
  const seq = ++selectSeq
  loadLiveKline(seq).then(() => {
    if (seq === selectSeq) renderECharts()
  })
}

const isFavorited = computed(() => Boolean(activeStock.value?.inWatchlist))

const orderbookSpreadText = computed(() => {
  const spread = calcOrderbookSpread(activeStock.value?.asks, activeStock.value?.bids)
  return spread == null ? '--' : spread.toFixed(3)
})

const activeSession = computed(() => getMarketSessionStatus(activeStock.value?.market || 'US'))

const watchGroupNames = computed(() => collectWatchGroupNames(stockUniverse.value))

const watchStats = computed(() => computeWatchStats(stockUniverse.value))

const hasCapitalFlow = computed(() => {
  const f = activeStock.value?.capitalFlow
  if (!f || f._live !== true) return false
  return true
})

// 动态开盘指数列表：美股全时段始终展示，港股和A股只在开盘时显示
const activeMarketIndices = computed(() => {
  sessionClock.value
  return marketIndices.value
    .map(idx => ({
      ...idx,
      sessionStatus: getMarketSessionStatus(idx.market)
    }))
    .filter(idx => shouldShowMarketChip(idx.market))
})

const heroPriceClass = computed(() => {
  const isUp = activeStock.value.changeRate >= 0
  return `${isUp ? 'up' : 'down'} ${heroFlashState.value}`
})

const filteredStocks = computed(() => filterWatchStocks(stockUniverse.value, currentGroup.value, watchFilterKw.value))

const sortedWatchStocks = computed(() => sortWatchStocks(filteredStocks.value, sortField.value, sortOrder.value))

// ====================== 自选与标的交互 ======================
function handleGroupChange(grp) {
  currentGroup.value = grp
  const first = filteredStocks.value[0]
  if (first) selectStock(first)
}

async function toggleFavorite() {
  const s = activeStock.value
  if (!s?.symbol || favoriteLoading.value) return
  const market = String(s.market || 'US').toUpperCase()
  favoriteLoading.value = true
  try {
    if (s.inWatchlist) {
      let id = s.watchId
      if (!id) {
        const res = await listMarketWatchlist({ pageNum: 1, pageSize: 200, symbol: s.symbol })
        const rows = res.rows || res.data?.rows || []
        const hit = rows.find(
          (r) => String(r.symbol || '').toUpperCase() === String(s.symbol).toUpperCase()
            && String(r.market || 'US').toUpperCase() === market
        )
        id = hit?.id
      }
      if (!id) {
        ElMessage.warning('未找到自选记录 ID，无法取消自选')
        return
      }
      await delMarketWatchlist(id)
      s.inWatchlist = false
      s.watchId = null
      ElMessage.success(`已将 ${s.symbol} 移出自选`)
      loadLiveWatchlist()
    } else {
      const res = await addMarketWatchlist({ symbol: s.symbol, market, note: '交易终端' })
      s.inWatchlist = true
      s.watchId = res?.data?.id ?? s.watchId ?? null
      ElMessage.success(`已将 ${s.symbol} 添加到自选`)
      loadLiveWatchlist()
    }
  } catch (e) {
    ElMessage.error(e?.message || e?.msg || '自选操作失败')
  } finally {
    favoriteLoading.value = false
  }
}

function toggleSort(field) {
  if (sortField.value === field) {
    sortOrder.value = sortOrder.value === 'desc' ? 'asc' : 'desc'
  } else {
    sortField.value = field
    sortOrder.value = 'desc'
  }
}

function selectStock(item) {
  if (!item?.symbol) return
  const seq = ++selectSeq
  clearSelectTimers()
  activeSymbol.value = item.symbol
  chartEmptyReason.value = ''
  const nextLot = parseLotSize(item.lotSizeRaw ?? item.lotSize, item.market)
  const nextPrice = Number(item.price)
  tradeForm.value.price = Number.isFinite(nextPrice) && nextPrice > 0 ? Number(nextPrice.toFixed(3)) : null
  tradeForm.value.quantity = nextLot
  if (typeof window !== 'undefined' && window.innerWidth < 992 && mobilePane.value === 'watchlist') {
    mobilePane.value = 'chart'
  }
  const willLoadDaily = currentPeriod.value === 'daily'
  loadLiveKline(seq).then(() => {
    if (seq === selectSeq) {
      renderECharts()
      nextTick(() => handleResize())
    }
  })
  if (!brokerAuthExpired.value) loadBrokerSnapshot(seq)
  loadSymbolOverview(seq)
  if (!willLoadDaily && !item._rangeStatsLoaded && !(Number(item.high52) > 0 && Number(item.low52) > 0)) {
    loadRangeStats(seq)
  }
  if (!brokerAuthExpired.value) {
    if (rightTopTab.value === 'depth' || rightTopTab.value === 'trades') {
      loadLiveDepth(seq)
    } else {
      selectDepthTimer = window.setTimeout(() => {
        selectDepthTimer = null
        if (seq === selectSeq && pageActive && !brokerAuthExpired.value) loadLiveDepth(seq)
      }, 400)
    }
  }
  selectNewsTimer = window.setTimeout(() => {
    selectNewsTimer = null
    if (seq === selectSeq && pageActive) loadSymbolNews(seq)
  }, 600)
}

function selectStockBySymbol(sym, mktHint) {
  if (!sym) return false
  const parsed = splitBrokerSymbol(String(sym))
  const mkt = String(mktHint || parsed.market || '').toUpperCase()
  const target = stockUniverse.value.find(
    (s) => (s.symbol === parsed.symbol || s.symbol === sym)
      && (!mkt || String(s.market || 'US').toUpperCase() === mkt)
  ) || stockUniverse.value.find((s) => s.symbol === parsed.symbol || s.symbol === sym)
  if (target) {
    selectStock(target)
    return true
  }
  return false
}

function applyRouteSymbol(rawSym, rawMkt) {
  const symText = String(rawSym || '').trim()
  if (!symText) return false
  if (selectStockBySymbol(symText, rawMkt)) return true
  const parsed = splitBrokerSymbol(symText)
  const sym = parsed.symbol || symText
  const mkt = String(rawMkt || parsed.market || 'US').toUpperCase()
  const target = mapWatchRow({ symbol: sym, market: mkt, name: sym })
  stockUniverse.value = [...stockUniverse.value, target]
  selectStock(target)
  syncWatchQuotes()
  return true
}

function querySearchStocks(queryString, cb) {
  const q = (queryString || '').trim()
  const watchHits = stockUniverse.value.filter((s) => matchStockQuery(s, q))
  if (searchTimer) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
  const seq = ++searchSeq
  if (!q) {
    cb(watchHits.slice(0, 15))
    return
  }
  searchTimer = setTimeout(async () => {
    searchTimer = null
    try {
      const res = await listInstrumentUniverse({ keyword: q, pageNum: 1, pageSize: 15 })
      if (seq !== searchSeq) return
      const rows = res.rows || res.data?.rows || []
      const seen = new Set()
      const out = []
      watchHits.forEach((s) => {
        const k = stockIdentity(s)
        if (seen.has(k)) return
        seen.add(k)
        out.push(s)
      })
      rows.forEach((r) => {
        const row = {
          symbol: r.symbol,
          name: r.name || r.symbol,
          market: String(r.market || 'US').toUpperCase(),
          category: r.category || '',
          price: r.price,
          changeRate: r.changeRate,
          tradeDate: r.tradeDate
        }
        const k = stockIdentity(row)
        if (seen.has(k)) return
        seen.add(k)
        out.push(row)
      })
      cb(out)
    } catch {
      if (seq !== searchSeq) return
      cb(watchHits)
    }
  }, 200)
}

function handleSearchSelect(item) {
  if (!item?.symbol) return
  const mkt = String(item.market || 'US').toUpperCase()
  let target = stockUniverse.value.find(
    (s) => s.symbol === item.symbol && String(s.market || 'US').toUpperCase() === mkt
  )
  if (!target) {
    target = mapWatchRow(item)
    stockUniverse.value = [...stockUniverse.value, target]
  }
  selectStock(target)
  searchKeyword.value = ''
  syncWatchQuotes()
}

function fillOrderPrice(p) {
  const n = Number(p)
  if (!Number.isFinite(n) || n <= 0) return
  tradeForm.value.price = Number(n.toFixed(3))
  ElMessage.info(`已填入委托价: ${n.toFixed(3)}`)
}

function applyRatio(ratio) {
  const price = Number(tradeForm.value.price || activeStock.value.price)
  if (!Number.isFinite(price) || price <= 0) {
    tradeForm.value.quantity = 0
    ElMessage.warning('当前暂无有效价格，请先填写委托价')
    return
  }
  const lot = activeLotSize.value
  if (tradeForm.value.side === 'BUY') {
    if (isCrossCurrency.value) {
      ElMessage.warning(`账户资金币种(${cashCurrency.value})与标的币种(${activeCurrency.value})不一致，请手动输入委托股数（每手 ${lot} 股）`)
      return
    }
    const raw = Math.floor((Number(accountCash.value || 0) * ratio) / price)
    const qty = Math.floor(raw / lot) * lot
    tradeForm.value.quantity = qty
    if (qty <= 0) {
      ElMessage.warning(`可用资金不足以购入最小交易单位（每手 ${lot} 股）`)
    }
  } else {
    const pos = mockPositions.value.find(p => splitBrokerSymbol(p.symbol).symbol === activeStock.value.symbol)
    const hold = Number(pos?.availableQuantity ?? pos?.quantity ?? 0)
    if (!Number.isFinite(hold) || hold <= 0) {
      tradeForm.value.quantity = 0
      ElMessage.warning('当前暂无可卖持仓')
      return
    }
    const raw = Math.floor(hold * ratio)
    const qty = Math.floor(raw / lot) * lot
    tradeForm.value.quantity = qty
  }
}

function calcNotional() {
  const p = Number(tradeForm.value.type === 'LIMIT' ? tradeForm.value.price : activeStock.value.price)
  const q = Number(tradeForm.value.quantity)
  if (!Number.isFinite(p) || p <= 0 || !Number.isFinite(q) || q <= 0) return 0
  return p * q
}

function get52WeekPosition() {
  return calc52WeekPosition(activeStock.value)
}

function getPriceFlashClass(sym) {
  return priceFlashMap.value[sym] || ''
}

function setPeriod(p) {
  currentPeriod.value = p
  const seq = ++selectSeq
  loadLiveKline(seq).then(() => {
    if (seq === selectSeq) renderECharts()
  })
}

// ====================== 快捷交易操作 ======================
// 通过 trade-api 向长桥券商提交真实委托（非模拟）
async function submitBrokerOrder() {
  if (brokerAuthExpired.value) {
    ElMessage.error('长桥凭据已过期（401003），请先更新凭据后再下单')
    return
  }
  if (!configured.value) {
    ElMessage.warning('未配置长桥凭据，无法提交委托')
    return
  }
  const sym = activeStock.value.symbol
  if (!sym || sym === '--') {
    ElMessage.warning('请先选择标的')
    return
  }
  const qty = Number(tradeForm.value.quantity)
  const lot = activeLotSize.value
  if (!Number.isFinite(qty) || qty <= 0 || !Number.isInteger(qty)) {
    ElMessage.warning('委托数量必须为正整数股')
    return
  }
  if (qty < lot || qty % lot !== 0) {
    ElMessage.warning(`委托数量必须为每手（${lot} 股）的整数倍`)
    return
  }
  const limitPrice = Number(tradeForm.value.price)
  if (tradeForm.value.type === 'LIMIT' && (!Number.isFinite(limitPrice) || limitPrice <= 0)) {
    ElMessage.warning('请输入大于 0 的有效限价价格')
    return
  }
  const notional = calcNotional()
  if (tradeForm.value.side === 'BUY' && !isCrossCurrency.value) {
    const cash = Number(accountCash.value)
    if (!Number.isFinite(cash) || cash <= 0) {
      ElMessage.error(`当前可用资金(${cashCurrency.value})为 0 或未就绪，禁止提交买入委托！`)
      return
    }
    if (notional > cash) {
      ElMessage.error(`可用资金(${cashCurrency.value})不足以支付当前委托名义金额(${activeCurrency.value})！`)
      return
    }
  }
  const isLimit = tradeForm.value.type === 'LIMIT'
  const crossNote = isCrossCurrency.value
    ? `（跨币种委托：账户 ${cashCurrency.value} / 标的 ${activeCurrency.value}，将由后端结合汇率风控校验）`
    : ''
  try {
    await confirmOrders({
      title: '确认' + (tradeForm.value.side === 'BUY' ? '买入' : '卖出'),
      intro: '将使用当前登录账号的长桥凭据向券商提交真实委托：',
      orders: [{
        symbol: activeStock.value.symbol,
        market: activeStock.value.market || 'US',
        side: tradeForm.value.side,
        quantity: tradeForm.value.quantity + ' 股',
        price: isLimit ? `${tradeForm.value.price} ${activeCurrency.value}` : '市价',
        orderType: isLimit ? 'LO' : 'MO'
      }],
      note: `名义金额约 ${activeCurrency.value} ${notional.toLocaleString('en-US', { minimumFractionDigits: 2 })}${crossNote}`,
      confirmText: '确认下单'
    })
  } catch {
    return
  }
  orderSubmitting.value = true
  const idempotencyKey = (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function')
    ? crypto.randomUUID()
    : `term-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`
  try {
    const res = await submitTradeOrder({
      symbol: activeStock.value.symbol,
      market: activeStock.value.market || 'US',
      side: tradeForm.value.side === 'SELL' ? 'sell' : 'buy',
      orderType: tradeForm.value.type === 'MARKET' ? 'MO' : 'LO',
      quantity: tradeForm.value.quantity,
      price: tradeForm.value.type === 'LIMIT' ? tradeForm.value.price : undefined
    }, idempotencyKey)
    const payload = res.data || {}
    ElNotification({
      title: payload.ok === false ? '下单未成功' : (res.msg || '委托已提交'),
      message: payload.message || `${tradeForm.value.side === 'BUY' ? '买入' : '卖出'} ${activeStock.value.symbol} ${tradeForm.value.quantity} 股`,
      type: payload.ok === false ? 'warning' : 'success',
      duration: 3500
    })
    await loadLiveBook()
  } catch (e) {
    ElMessage.error(e.message || e.msg || '下单失败')
  } finally {
    orderSubmitting.value = false
  }
}

// 通过 trade-api 向长桥券商撤销真实委托
async function cancelBrokerOrder(o) {
  const orderId = o && o.id
  if (!orderId) return
  try {
    await confirmOrders({
      title: '确认撤单',
      intro: '将向券商撤销以下委托：',
      orders: [{ symbol: o.symbol, side: o.side, quantity: o.quantity + ' 股', price: o.price || '市价', orderType: o.orderType, orderId }],
      confirmText: '确认撤单'
    })
  } catch {
    return
  }
  try {
    await cancelTradeOrder(orderId)
    ElMessage.info(`已提交撤单 ${orderId}`)
    await loadLiveBook()
  } catch (e) {
    ElMessage.error(e.message || e.msg || '撤单失败')
  }
}

async function loadLiveIndices() {
  try {
    const res = await getMarketIndexQuotes()
    applyIndexSnapshot(res.data || { items: res.rows || [] })
  } catch { /* 保留上次指数 */ }
}

function applyWatchlistItems(items) {
  liveMode.value = true
  if (!items.length) {
    stockUniverse.value = []
    return
  }
  const prev = activeStock.value
  const mapped = items.map((r) => mapWatchRow({ ...r, inWatchlist: true }))
  stockUniverse.value = mapped
  const routeSym = String(route.query.symbol || '').trim()
  if (routeSym) {
    const parsed = splitBrokerSymbol(routeSym)
    const sym = (parsed.symbol || routeSym).toUpperCase()
    const mkt = String(route.query.market || parsed.market || 'US').toUpperCase()
    const inMapped = mapped.some((r) => String(r.symbol || '').toUpperCase() === sym && String(r.market || '').toUpperCase() === mkt)
    if (!inMapped) {
      const keep = prev && String(prev.symbol || '').toUpperCase() === sym && String(prev.market || '').toUpperCase() === mkt
        ? { ...prev, inWatchlist: false }
        : mapWatchRow({ symbol: sym, market: mkt, name: sym, inWatchlist: false })
      stockUniverse.value = [...mapped, keep]
      if (!watchlistInitDone) {
        watchlistInitDone = true
        selectStock(keep)
      }
    } else if (!watchlistInitDone || activeSymbol.value !== sym) {
      if (selectStockBySymbol(routeSym, route.query.market)) {
        watchlistInitDone = true
      }
    }
  } else {
    // 保留用户通过搜索选中的非自选标的，避免自选列表异步覆写后回退首股造成标题与 K 线错配
    if (prev && prev.symbol && prev.symbol !== '--' && !prev.inWatchlist && !mapped.some((r) => r.symbol === prev.symbol && r.market === prev.market)) {
      stockUniverse.value = [...mapped, prev]
    }
    const list = filteredStocks.value
    const inFiltered = list.some((s) => s.symbol === activeSymbol.value)
    if (!watchlistInitDone) {
      watchlistInitDone = true
      const first = list[0]
      if (first && first.symbol !== activeSymbol.value) {
        selectStock(first)
      } else if (first) {
        activeSymbol.value = first.symbol
        const nextLot = parseLotSize(first.lotSizeRaw ?? first.lotSize, first.market)
        const nextPx = Number(first.price)
        tradeForm.value.price = Number.isFinite(nextPx) && nextPx > 0 ? Number(nextPx.toFixed(3)) : null
        tradeForm.value.quantity = nextLot
      }
    } else if (!inFiltered && list[0]) {
      selectStock(list[0])
    }
  }
  const cur = currentStock(prev?.symbol, prev?.market)
  if (cur && prev && cur.symbol === prev.symbol && Array.isArray(prev.liveBars) && prev.liveBars.length) {
    cur.liveBars = prev.liveBars
    cur.liveBarsKind = prev.liveBarsKind
    cur._rangeStatsLoaded = prev._rangeStatsLoaded
    applyBarsToQuote(cur, prev.liveBars)
  }
  syncWatchQuotes()
}

function patchActiveLastBar(quote) {
  const last = Number(quote && quote.last)
  const s = activeStock.value
  const bars = s && s.liveBars
  if (!Number.isFinite(last) || !Array.isArray(bars) || !bars.length) return false
  const idx = bars.length - 1
  const row = bars[idx]
  if (!row) return false
  const dateStr = String(row.date || row.time || row.tradeDate || '')
  if (/^\d{4}-\d{2}-\d{2}/.test(dateStr) && !lastBarIsRecent(dateStr)) return false
  const prev = Number(row.close ?? row.c ?? row.price ?? row.last)
  if (prev === last) return false
  const low = Math.min(Number(row.low ?? row.l), last)
  const high = Math.max(Number(row.high ?? row.h), last)
  bars.splice(idx, 1, { ...row, close: last, high, low })
  applyBarsToQuote(s, bars)
  return true
}

function syncWatchQuotes() {
  if (unsubWatchQuotes) {
    unsubWatchQuotes()
    unsubWatchQuotes = null
  }
  const list = stockUniverse.value || []
  const active = activeStock.value
  const pairs = []
  if (active?.symbol) pairs.push({ symbol: active.symbol, market: active.market || 'US' })
  for (const s of list) {
    if (s?.symbol) pairs.push({ symbol: s.symbol, market: s.market || 'US' })
  }
  if (!pairs.length) return
  unsubWatchQuotes = getQuotesHub().subscribeQuotes(pairs, (payload) => {
    let chartDirty = false
    for (const q of payload.items || []) {
      const s = (stockUniverse.value || []).find(
        (x) => x.symbol === q.symbol && String(x.market || '').toUpperCase() === String(q.market || '').toUpperCase()
      )
      if (s) applyQuoteMath(s, q)
      const cur = activeStock.value
      if (cur && quoteMatches(q, cur.symbol, cur.market) && patchActiveLastBar(q)) chartDirty = true
    }
    if (chartDirty) renderECharts()
  })
}

async function loadLiveWatchlist() {
  try {
    const lite = await listMarketWatchlist({ pageNum: 1, pageSize: 200, enabled: '1' })
    const rows = lite.rows || lite.data?.rows || []
    if (Array.isArray(rows)) applyWatchlistItems(rows)
  } catch { /* 无轻量清单时走总览 */ }
  try {
    const res = await getMarketWatchlistOverview({ timeout: 20000 })
    const items = res.data?.items || []
    if (Array.isArray(items) && items.length) applyWatchlistItems(items)
  } catch { /* 保留已有自选 */ }
}

function applyAccountPayload(accData) {
  const bal = extractAccountBalance(accData)
  configured.value = bal.configured
  accountCash.value = bal.cash
  cashCurrency.value = bal.currency
}

async function loadLiveAccount() {
  try {
    const acc = await getTradeAccount()
    brokerAuthExpired.value = false
    brokerAuthMessage.value = ''
    applyAccountPayload(acc.data || {})
  } catch (err) {
    markBrokerAuthExpired(err)
  }
}

async function loadAutoTradeStatus() {
  try {
    const res = await getAutoTradeStatus()
    const data = res.data || {}
    autoTradeConfigured.value = data.configured === true
    autoTradeEnabled.value = !!data.autoTradeEnabled
  } catch {
    autoTradeConfigured.value = false
    autoTradeEnabled.value = false
  }
}

async function onToggleAutoTrade(val) {
  if (val && !autoTradeConfigured.value) {
    ElMessage.warning('未配置长桥 Key，无法打开自动交易')
    return
  }
  if (val) {
    try {
      await ElMessageBox.confirm(
        '打开后，本登录账户的定时扫描和止损将向长桥真实下单。确认打开？',
        '开启本账户自动交易',
        { type: 'warning', confirmButtonText: '确认打开', cancelButtonText: '取消' }
      )
    } catch {
      return
    }
  }
  autoTradeSaving.value = true
  try {
    const res = await saveAutoTradeSettings({ autoTradeEnabled: Boolean(val) })
    const data = res.data || {}
    if (data.configured != null) autoTradeConfigured.value = data.configured === true
    autoTradeEnabled.value = !!data.autoTradeEnabled
    ElMessage.success(res.msg || (val ? '已开启自动交易' : '已关闭自动交易'))
  } catch (e) {
    ElMessage.warning(e.message || e.msg || '未配置长桥 Key，无法打开自动交易')
  } finally {
    autoTradeSaving.value = false
    loadAutoTradeStatus()
  }
}

async function loadLiveBook() {
  if (brokerAuthExpired.value) return
  try {
    const acc = await getTradeAccount()
    brokerAuthExpired.value = false
    brokerAuthMessage.value = ''
    applyAccountPayload(acc.data || {})
    const [pos, ord] = await Promise.all([
      getTradePositions(),
      getTradeOrders('today')
    ])
    const positions = pos.data?.positions || pos.data || []
    const mappedPositions = mapBrokerPositions(positions, stockUniverse.value)
    if (mappedPositions) mockPositions.value = mappedPositions
    const orders = ord.data?.orders || ord.data || []
    const mappedOrders = mapBrokerOrders(orders)
    if (mappedOrders) mockOrders.value = mappedOrders
  } catch (err) {
    markBrokerAuthExpired(err)
  }
}

function currentStock(symbol, market) {
  const m = String(market || 'US').toUpperCase()
  return (
    stockUniverse.value.find((x) => x.symbol === symbol && String(x.market || 'US').toUpperCase() === m)
    || activeStock.value
  )
}

function isMinuteMarketLive(market) {
  const session = getMarketSessionStatus(market)
  const mkt = String(market || '').toUpperCase()
  if (mkt === 'US') return session.sessionTag !== 'closed'
  return session.isOpen === true
}

function applyRangeStatsFromBars(s, bars) {
  if (!s || !Array.isArray(bars) || !bars.length) return
  const highs = bars.map((b) => Number(b.high)).filter((n) => Number.isFinite(n) && n > 0)
  const lows = bars.map((b) => Number(b.low)).filter((n) => Number.isFinite(n) && n > 0)
  if (highs.length) fillIfEmpty(s, 'high52', Math.max(...highs))
  if (lows.length) fillIfEmpty(s, 'low52', Math.min(...lows))
  if (highs.length) fillIfEmpty(s, 'historyHigh', Math.max(...highs))
  if (lows.length) fillIfEmpty(s, 'historyLow', Math.min(...lows))
  s._rangeStatsLoaded = true
}

async function loadLiveKline(expectedSeq = selectSeq) {
  const s0 = activeStock.value
  if (!s0?.symbol) return
  const symbol = s0.symbol
  const market = s0.market || 'US'
  const period = currentPeriod.value === 'm5' ? '5min' : currentPeriod.value
  const apiPeriod = period === '5d' ? 'daily' : period
  const minute = isMinutePeriod(apiPeriod)
  const marketLive = isMinuteMarketLive(market)
  try {
    const usLive = String(market || '').toUpperCase() === 'US' && marketLive
    let bars = []
    let barsKind = 'ohlc'
    if (minute && marketLive) {
      if (brokerAuthExpired.value) {
        if (expectedSeq === selectSeq) {
          s0.liveBars = []
          s0.liveBarsKind = 'minute'
          chartEmptyReason.value = '长桥行情凭据已过期（401003），无法获取盘中分时/5分数据，请先更新凭据或切换至日K'
        }
        return
      }
      const k = await getTradeQuoteKline({
        symbol,
        market,
        period: usLive && apiPeriod === 'intraday' ? '1min' : apiPeriod,
        limit: usLive ? 500 : 240
      })
      bars = k.data?.klines || k.data?.items || k.data?.bars || (Array.isArray(k.data) ? k.data : [])
      barsKind = 'minute'
    } else if (minute && !marketLive) {
      // 港股/A股收盘（及美股周末休市）不展示空分时，改走日K 时序
      const k = await getKline({
        symbol,
        market,
        period: 'daily',
        start: '-1y',
        stop: 'now()',
        limit: 270
      })
      bars = k.data?.klines || k.data?.items || k.data?.bars || (Array.isArray(k.data) ? k.data : [])
    } else {
      const startRange = apiPeriod === 'daily' && period === 'daily' ? '-1y' : klineRangeFor(period)
      const params = {
        symbol,
        market,
        period: apiPeriod,
        start: startRange,
        stop: 'now()'
      }
      if (startRange === '-1y') params.limit = 270
      const k = await getKline(params)
      bars = k.data?.klines || k.data?.items || k.data?.bars || (Array.isArray(k.data) ? k.data : [])
    }
    if (expectedSeq !== selectSeq) return
    const s = currentStock(symbol, market)
    if (s && Array.isArray(bars)) {
      s.liveBars = bars
      s.liveBarsKind = barsKind
      if (bars.length) {
        chartEmptyReason.value = ''
        applyBarsToQuote(s, bars)
        if (apiPeriod === 'daily' && period === 'daily') {
          applyRangeStatsFromBars(s, bars)
        }
        if (s.price && !(Number(tradeForm.value.price) > 0)) {
          tradeForm.value.price = Number(Number(s.price).toFixed(3))
        }
      } else if (minute && marketLive) {
        chartEmptyReason.value = configured.value
          ? '当前时段暂无盘中分时/5分 K 线数据（可能处于盘前/休市切换或暂无成交），可切换至日K查看'
          : '未配置长桥行情凭据，暂无法加载盘中分时/5分数据，可切换至日K查看'
      } else {
        chartEmptyReason.value = '暂无该周期 K 线数据，请点击重新加载或切换周期'
      }
      liveMode.value = true
    }
  } catch (err) {
    if (expectedSeq !== selectSeq) return
    if (markBrokerAuthExpired(err) && minute) {
      chartEmptyReason.value = '长桥行情凭据已过期（401003），无法获取盘中分时/5分数据，请先更新凭据或切换至日K'
    } else if (minute) {
      chartEmptyReason.value = err?.message || '盘中分时/5分 K 线暂不可用，可切换至日K查看'
    }
  }
}

async function loadLiveDepth(expectedSeq = selectSeq) {
  if (brokerAuthExpired.value) return
  const s0 = activeStock.value
  if (!s0?.symbol) return
  const symbol = s0.symbol
  const market = s0.market || 'US'
  try {
    const [depth, trades] = await Promise.all([
      getTradeQuoteDepth({ symbol, market }),
      getTradeQuoteTrades({ symbol, market, count: 20 })
    ])
    if (expectedSeq !== selectSeq) return
    const s = currentStock(symbol, market)
    if (!s) return
    const d = depth?.data || {}
    if (Array.isArray(d.bids) && d.bids.length) s.bids = normalizeBook(d.bids, 'bid')
    if (Array.isArray(d.asks) && d.asks.length) s.asks = normalizeBook(d.asks, 'ask')
    const t = trades?.data?.trades || trades?.data || []
    if (Array.isArray(t) && t.length) s.trades = normalizeTrades(t)
    const bidVol = (s.bids || []).reduce((sum, x) => sum + (Number(x.volume) || 0), 0)
    const askVol = (s.asks || []).reduce((sum, x) => sum + (Number(x.volume) || 0), 0)
    const den = bidVol + askVol
    if (den > 0) {
      const weibi = ((bidVol - askVol) / den) * 100
      s.weibi = `${weibi >= 0 ? '+' : ''}${weibi.toFixed(2)}%`
    }
  } catch (err) {
    markBrokerAuthExpired(err)
  }
}

async function loadSymbolOverview(expectedSeq = selectSeq) {
  const s0 = activeStock.value
  if (!s0?.symbol) return
  const symbol = s0.symbol
  const market = s0.market || 'US'
  try {
    const res = await getSymbolOverview(symbol, { market, include: 'core', history_limit: 80 })
    if (expectedSeq !== selectSeq) return
    const s = currentStock(symbol, market)
    const data = res.data || {}
    fillIfEmpty(s, 'name', data.name)
    fillIfEmpty(s, 'category', data.fundamentals?.category)
    if (data.quote && !s.price) applyQuoteMath(s, data.quote)
    const ai = data.latestAiAnalysis
    if (ai) {
      if (s.aiScore == null && ai.confidence != null) s.aiScore = pickNum(ai.confidence, ai.finalConfidence)
      fillIfEmpty(s, 'aiVerdict', ai.finalDecision || ai.recommendation)
      fillIfEmpty(s, 'aiSummary', ai.summaryText || ai.summary)
    }
    if (s.price && !(Number(tradeForm.value.price) > 0)) {
      tradeForm.value.price = Number(Number(s.price).toFixed(3))
    }
  } catch { /* 概览可空 */ }
}

async function loadBrokerSnapshot(expectedSeq = selectSeq) {
  if (brokerAuthExpired.value) return
  const s0 = activeStock.value
  if (!s0?.symbol) return
  const symbol = s0.symbol
  const market = s0.market || 'US'
  try {
    const res = await getTradeQuoteSnapshot({ symbol, market })
    if (expectedSeq !== selectSeq) return
    const s = currentStock(symbol, market)
    applyBrokerSnapshot(s, res.data || res)
    stockUniverse.value = stockUniverse.value.slice()
  } catch (err) {
    markBrokerAuthExpired(err)
  }
}

async function loadRangeStats(expectedSeq = selectSeq) {
  const s0 = activeStock.value
  if (!s0?.symbol || s0._rangeStatsLoaded) return
  const symbol = s0.symbol
  const market = s0.market || 'US'
  try {
    const k = await getKline({
      symbol,
      market,
      period: 'daily',
      start: '-1y',
      stop: 'now()',
      limit: 270
    })
    if (expectedSeq !== selectSeq) return
    const s = currentStock(symbol, market)
    const bars = k.data?.klines || k.data?.items || k.data?.bars || (Array.isArray(k.data) ? k.data : [])
    applyRangeStatsFromBars(s, bars)
  } catch { /* 52周可由长桥快照补 */ }
}

async function loadSymbolNews(expectedSeq = selectSeq, force = false) {
  const s0 = activeStock.value
  if (!s0?.symbol) return
  const symbol = s0.symbol
  const market = s0.market || 'US'
  const fetchKey = `${symbol}|${String(market).toUpperCase()}`
  const now = Date.now()
  if (!force && fetchKey === lastNewsFetchKey && now - lastNewsFetchAt < 5000) return
  lastNewsFetchKey = fetchKey
  lastNewsFetchAt = now
  try {
    const res = await getSymbolContent(symbol, {
      market,
      type: 'news',
      limit: 12,
      related: true
    })
    if (expectedSeq !== selectSeq) return
    const s = currentStock(symbol, market)
    const items = res.data?.items || []
    if (!s || !items.length) return
    s.news = items.map((n) => ({
      id: n.id || n.sourceItemId || n.title,
      title: n.title,
      source: n.sourceName || (n.bind === 'briefing' ? '简报' : n.bind === 'sentiment' ? '舆情' : '长桥'),
      time: toBeijingDisplay(n.publishedAt || n.fetchedAt, '{m}-{d} {h}:{i}') || toBeijingDisplay(n.publishedAt || n.fetchedAt),
      sentiment: guessNewsSentiment(n.title)
    }))
  } catch { /* 资讯可空 */ }
}

async function _loadLiveTape() {
  await loadLiveKline()
  loadLiveDepth()
  loadSymbolOverview()
  loadRangeStats()
  loadBrokerSnapshot()
  loadSymbolNews()
}

function toggleFullscreen() {
  isFullscreen.value = !isFullscreen.value
  nextTick(() => {
    handleResize()
  })
}

function refreshLive() {
  Promise.all([loadLiveIndices(), loadLiveWatchlist(), loadLiveKline()]).then(() => {
    if (!brokerAuthExpired.value) {
      loadLiveBook()
      loadLiveDepth()
      loadBrokerSnapshot()
    }
    loadSymbolOverview()
    if (currentPeriod.value !== 'daily') loadRangeStats()
    loadSymbolNews(selectSeq, true)
    renderECharts()
    ElMessage.success(liveMode.value ? '已刷新真实行情' : '暂无行情数据')
  })
}

// ====================== ECharts 图表渲染引擎 (双套主题自适应) ======================
function renderECharts() {
  if (!chartContainerRef.value) return
  if (chartEmptyReason.value) {
    chartInstance && chartInstance.clear()
    return
  }
  if (chartContainerRef.value.clientWidth === 0 || chartContainerRef.value.clientHeight === 0) return
  if (!chartInstance || chartInstance.isDisposed?.() || chartInstance.getDom?.() !== chartContainerRef.value) {
    if (chartInstance && !chartInstance.isDisposed?.()) chartInstance.dispose()
    chartInstance = echarts.init(chartContainerRef.value)
  }

  const option = buildTerminalChartOption({
    stock: activeStock.value,
    period: currentPeriod.value,
    mainIndicators: mainIndicators.value,
    subIndicator: subIndicator.value,
    isDark: isDarkTheme(),
    createAreaGradient: (dark) => new echarts.graphic.LinearGradient(0, 0, 0, 1, [
      { offset: 0, color: dark ? 'rgba(64, 158, 255, 0.3)' : 'rgba(64, 158, 255, 0.18)' },
      { offset: 1, color: 'rgba(64, 158, 255, 0.01)' }
    ])
  })
  if (!option) {
    chartInstance && chartInstance.clear()
    return
  }
  chartEmptyReason.value = ''
  chartInstance.setOption(option, true)
  chartInstance.resize()
}

function handleResize() {
  if (!chartContainerRef.value) return
  if (chartContainerRef.value.clientWidth > 0 && chartContainerRef.value.clientHeight > 0) {
    if (!chartInstance && activeStock.value?.liveBars?.length) {
      renderECharts()
    } else if (chartInstance && !chartInstance.isDisposed?.()) {
      chartInstance.resize()
    }
  }
}

function applyIndexSnapshot(data) {
  const next = mergeMarketIndices(marketIndices.value, data)
  if (next) marketIndices.value = next
}

function bookPollMs() {
  return liveMode.value ? 30000 : 120000
}

function snapshotPollMs() {
  return liveMode.value ? 90000 : 180000
}

function startLiveTimers() {
  stopLiveTimers()
  if (brokerAuthExpired.value) return
  bookTimer = setInterval(() => {
    if (document.hidden || brokerAuthExpired.value) return
    loadLiveBook()
    loadLiveKline().then(() => renderECharts())
  }, bookPollMs())
  snapshotTimer = setInterval(() => {
    if (!document.hidden && !brokerAuthExpired.value) loadBrokerSnapshot()
  }, snapshotPollMs())
  newsTimer = setInterval(() => {
    if (!document.hidden && liveMode.value) loadSymbolNews(selectSeq, true)
  }, 300000)
}

function stopLiveTimers() {
  if (bookTimer) {
    clearInterval(bookTimer)
    bookTimer = null
  }
  if (snapshotTimer) {
    clearInterval(snapshotTimer)
    snapshotTimer = null
  }
  if (newsTimer) {
    clearInterval(newsTimer)
    newsTimer = null
  }
}

watch(liveMode, () => {
  if (bookTimer || snapshotTimer || newsTimer) startLiveTimers()
})

// 监听深浅色皮肤切换，自动无缝重绘 ECharts
watch(
  () => settingsStore.isDark,
  () => {
    nextTick(() => {
      renderECharts()
    })
  }
)

function afterPaint(fn, delay = 0) {
  const run = () => window.setTimeout(fn, delay)
  if (typeof requestAnimationFrame === 'function') {
    requestAnimationFrame(run)
  } else {
    run()
  }
}

// ====================== 生命周期 ======================
const indexSocket = bindMarketQuotesSocket({
  onData: applyIndexSnapshot,
  intervalSec: 15
})

function startSessionTimer() {
  stopSessionTimer()
  sessionTimer = setInterval(() => {
    if (!pageActive || document.hidden) return
    sessionClock.value = Date.now()
  }, 30000)
}

function stopSessionTimer() {
  if (sessionTimer) {
    clearInterval(sessionTimer)
    sessionTimer = null
  }
}

onMounted(() => {
  pageActive = true
  window.addEventListener('resize', handleResize)
  document.addEventListener('visibilitychange', handleTerminalVisibility)
  if (typeof ResizeObserver !== 'undefined' && chartContainerRef.value) {
    chartResizeObserver = new ResizeObserver(() => handleResize())
    chartResizeObserver.observe(chartContainerRef.value)
  }
  startSessionTimer()

  indexSocket.start()
  loadLiveAccount()
  loadAutoTradeStatus()
  applyRouteSymbol(route.query.symbol, route.query.market)
  const firstWatch = loadLiveWatchlist()

  Promise.allSettled([firstWatch]).then(() => {
    if (!pageActive) return
    if (!brokerAuthExpired.value) {
      startLiveTimers()
      afterPaint(() => loadLiveBook(), 200)
    }
  })
})

watch(() => [route.query.symbol, route.query.market], ([sym, mkt]) => {
  if (sym) applyRouteSymbol(sym, mkt)
})

onActivated(() => {
  pageActive = true
  startSessionTimer()
  indexSocket.start()
  if (!brokerAuthExpired.value) startLiveTimers()
  syncWatchQuotes()
  nextTick(() => handleResize())
})

onDeactivated(() => {
  pageActive = false
  stopSessionTimer()
  clearSelectTimers()
  indexSocket.stop()
  stopLiveTimers()
  if (unsubWatchQuotes) {
    unsubWatchQuotes()
    unsubWatchQuotes = null
  }
})

function handleTerminalVisibility() {
  if (!pageActive) return
  if (document.visibilityState === 'visible') {
    startSessionTimer()
    indexSocket.start()
    if (!brokerAuthExpired.value) startLiveTimers()
    syncWatchQuotes()
  } else {
    stopSessionTimer()
    clearSelectTimers()
    indexSocket.stop()
    stopLiveTimers()
    if (unsubWatchQuotes) {
      unsubWatchQuotes()
      unsubWatchQuotes = null
    }
  }
}

watch(rightTopTab, (tab) => {
  if ((tab === 'depth' || tab === 'trades') && !brokerAuthExpired.value) loadLiveDepth()
})

onBeforeUnmount(() => {
  pageActive = false
  window.removeEventListener('resize', handleResize)
  document.removeEventListener('visibilitychange', handleTerminalVisibility)
  if (chartResizeObserver) {
    chartResizeObserver.disconnect()
    chartResizeObserver = null
  }
  indexSocket.stop()
  stopLiveTimers()
  stopSessionTimer()
  clearSelectTimers()
  if (unsubWatchQuotes) {
    unsubWatchQuotes()
    unsubWatchQuotes = null
  }
  if (searchTimer) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
  if (chartInstance) {
    chartInstance.dispose()
    chartInstance = null
  }
})
</script>

<style scoped lang="scss">
// 页面主容器：基于系统语义化 CSS 变量自适应浅色与深色皮肤
.pro-terminal-page {
  display: flex;
  flex-direction: column;
  height: calc(100vh - 90px);
  min-height: 640px;
  background: var(--surface-soft, #f0f2f5);
  color: var(--text-emphasis, #303133);
  box-sizing: border-box;
  overflow: hidden;
  user-select: none;
  font-variant-numeric: tabular-nums;
  padding: 8px;
  gap: 6px;

  &.is-fullscreen {
    position: fixed;
    top: 0;
    left: 0;
    right: 0;
    bottom: 0;
    height: 100vh;
    z-index: 9999;
    padding: 8px;
  }
}

// 顶部通栏
.terminal-topbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  background: var(--surface-card, #ffffff);
  border: 1px solid var(--border-soft, #eef2ff);
  border-radius: var(--radius-md, 8px);
  padding: 5px 10px;
  flex-shrink: 0;
  gap: 10px;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.03);

  .topbar-indices-wrap {
    display: flex;
    align-items: center;
    gap: 6px;
    flex: 1;
    min-width: 0;
    overflow-x: auto;
    scrollbar-width: none;
    &::-webkit-scrollbar { display: none; }

    .index-card-chip {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      font-size: 11px;
      background: var(--surface-muted, #f8fafc);
      padding: 3px 8px;
      border-radius: 4px;
      border: 1px solid var(--border-soft, #eef2ff);
      white-space: nowrap;
      flex-shrink: 0;
      transition: all 0.15s ease;

      &:hover {
        background: var(--surface-hover, #eef2ff);
        transform: translateY(-1px);
      }

      .mkt-session-badge {
        font-size: 9.5px;
        font-weight: 700;
        padding: 1px 3px;
        border-radius: 2px;
        background: rgba(64, 158, 255, 0.12);
        color: #409EFF;

        &.pre { background: rgba(245, 165, 36, 0.15); color: #F5A524; }
        &.post { background: rgba(139, 92, 246, 0.15); color: #8b5cf6; }
        &.overnight { background: rgba(59, 130, 246, 0.15); color: #3b82f6; }
        &.regular { background: rgba(5, 150, 105, 0.15); color: var(--stat-down, #059669); }
        &.closed { background: rgba(144, 147, 153, 0.15); color: #909399; }
      }

      .idx-name { color: var(--text-secondary, #606266); font-weight: 500; }
      .idx-price { font-weight: 700; color: var(--text-emphasis, #303133); }

      &.up .idx-change { color: var(--stat-up, #dc2626); font-weight: 700; }
      &.down .idx-change { color: var(--stat-down, #059669); font-weight: 700; }
    }
  }

  .topbar-right-controls {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;

    .top-search-box {
      width: 220px;
    }

    .auto-trade-switch {
      display: inline-flex;
      align-items: center;
      gap: 4px;
      padding: 2px 6px;
      border-radius: 4px;
      background: var(--surface-muted, #f8fafc);
      border: 1px solid var(--border-soft, #eef2ff);
      flex-shrink: 0;

      &.disabled {
        opacity: 0.55;
      }

      .auto-trade-label {
        font-size: 11px;
        font-weight: 600;
        color: var(--text-secondary, #606266);
        white-space: nowrap;
      }
    }

    .cash-stat-capsule {
      display: inline-flex;
      align-items: center;
      white-space: nowrap;
      gap: 5px;
      font-size: 11px;
      background: rgba(64, 158, 255, 0.08);
      border: 1px solid rgba(64, 158, 255, 0.22);
      padding: 3px 8px;
      border-radius: 4px;
      flex-shrink: 0;

      .cash-label {
        color: var(--text-muted, #909399);
        white-space: nowrap;
      }
      .cash-amount {
        color: #409EFF;
        font-weight: 700;
        white-space: nowrap;
      }
    }

    .live-flag {
      font-size: 10px;
      font-weight: 700;
      letter-spacing: 0.06em;
      padding: 2px 6px;
      border-radius: 4px;
      &.on {
        color: #059669;
        background: rgba(5, 150, 105, 0.12);
      }
      &.off {
        color: #909399;
        background: rgba(144, 147, 153, 0.12);
      }
    }
  }
}

// 搜索下拉行
.search-item-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  .s-sym { font-weight: 700; }
  .s-nm { color: var(--text-muted, #909399); font-size: 11px; }
}

// 主三栏网格
.terminal-main-grid {
  display: grid;
  grid-template-columns: 270px minmax(0, 1fr) 330px;
  flex: 1;
  min-height: 0;
  gap: 6px;
}

// 通用面板卡片
.panel-card {
  display: flex;
  flex-direction: column;
  min-height: 0;
  overflow: hidden;
  background: var(--surface-card, #ffffff);
  border: 1px solid var(--border-soft, #eef2ff);
  border-radius: var(--radius-md, 8px);
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.02);
}

// ====================== 左侧：自选清单 ======================
.left-pane {
  .panel-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 6px 10px;
    border-bottom: 1px solid var(--border-soft, #eef2ff);

    .head-left {
      display: flex;
      align-items: center;
      gap: 5px;
      font-weight: 600;
      font-size: 12.5px;

      .star-icon { color: #E5A00D; font-size: 13px; }
      .count-badge {
        font-size: 9.5px;
        background: var(--surface-muted, #f8fafc);
        color: var(--text-muted, #909399);
        padding: 1px 5px;
        border-radius: 8px;
        border: 1px solid var(--border-soft, #eef2ff);
      }
    }

    .group-select-btn {
      font-size: 11.5px;
      color: #409EFF;
      cursor: pointer;
      display: flex;
      align-items: center;
      gap: 2px;
    }
  }

  .watchlist-toolbar {
    padding: 5px 6px;
    border-bottom: 1px solid var(--border-soft, #eef2ff);

    .sort-actions-bar {
      display: flex;
      justify-content: space-between;
      margin-top: 5px;
      font-size: 10.5px;
      color: var(--text-muted, #909399);

      .sort-tab {
        cursor: pointer;
        padding: 1px 3px;
        border-radius: 2px;

        &:hover, &.active {
          color: #409EFF;
          font-weight: 600;
        }
      }
    }
  }

  .watchlist-body {
    flex: 1;
    overflow-y: auto;
    padding: 3px;

    .stock-row-card {
      display: flex;
      align-items: center;
      justify-content: space-between;
      padding: 5px 6px;
      border-radius: 4px;
      margin-bottom: 2px;
      cursor: pointer;
      transition: all 0.15s ease;
      border: 1px solid transparent;

      &:hover {
        background: var(--surface-hover, #eef2ff);
      }

      &.active {
        background: var(--surface-hover, #eef2ff);
        border-color: rgba(64, 158, 255, 0.4);
        border-left: 3px solid #409EFF;
      }

      .stock-info {
        width: 80px;
        .sym-line {
          display: flex;
          align-items: center;
          gap: 3px;
          .stock-code { font-weight: 700; font-size: 12.5px; color: var(--text-emphasis, #303133); }
          .market-badge {
            font-size: 8.5px;
            padding: 0 2px;
            border-radius: 2px;
            background: var(--surface-muted, #f8fafc);
            color: var(--text-muted, #909399);
            border: 1px solid var(--border-soft, #eef2ff);
            &.us { color: #3b82f6; }
            &.hk { color: #ec4899; }
            &.cn { color: #ef4444; }
          }
        }
        .stock-name {
          font-size: 10.5px;
          color: var(--text-secondary, #606266);
          white-space: nowrap;
          overflow: hidden;
          text-overflow: ellipsis;
        }
      }

      .sparkline-box {
        width: 54px;
        height: 20px;
        .spark-svg { width: 100%; height: 100%; }
      }

      .price-info {
        text-align: right;
        min-width: 64px;

        .price-val {
          font-size: 12.5px;
          font-weight: 600;
          color: var(--text-emphasis, #303133);
        }

        .change-pill {
          display: inline-block;
          font-size: 10px;
          font-weight: 600;
          padding: 1px 4px;
          border-radius: 2px;
          margin-top: 1px;

          &.up {
            background: rgba(220, 38, 38, 0.12);
            color: var(--stat-up, #dc2626);
          }
          &.down {
            background: rgba(5, 150, 105, 0.12);
            color: var(--stat-down, #059669);
          }
        }
      }
    }
  }

  .watchlist-footer {
    padding: 6px 8px;
    background: var(--surface-muted, #f8fafc);
    border-top: 1px solid var(--border-soft, #eef2ff);

    .footer-stat-line {
      display: flex;
      justify-content: space-between;
      font-size: 11px;
      .lbl { color: var(--text-muted, #909399); }
      .val { font-weight: 700; }
    }

    .stat-progress-bar {
      display: flex;
      height: 3px;
      border-radius: 2px;
      overflow: hidden;
      margin: 4px 0;
      .up-seg { background: var(--stat-up, #dc2626); }
      .down-seg { background: var(--stat-down, #059669); }
    }

    .stat-sub-info {
      display: flex;
      justify-content: space-between;
      font-size: 9.5px;
      color: var(--text-muted, #909399);
    }
  }
}

// ====================== 中间：深度行情图表与多维分析 ======================
.center-pane {
  display: flex;
  flex-direction: column;
  gap: 5px;
  background: transparent;
  border: none;
  box-shadow: none;

  .ticker-board-card {
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: var(--radius-md, 8px);
    padding: 8px 12px;
    box-shadow: 0 1px 3px rgba(0, 0, 0, 0.02);

    .ticker-top-row {
      display: flex;
      justify-content: space-between;
      align-items: flex-start;

      .ticker-meta-block {
        .name-line {
          display: flex;
          align-items: center;
          gap: 6px;
          .big-symbol { font-size: 20px; font-weight: 800; color: var(--text-emphasis, #303133); }
          .full-name { font-size: 14px; color: var(--text-secondary, #606266); font-weight: 600; }
          .category-tag { background: var(--surface-muted, #f8fafc); border-color: var(--border-soft, #eef2ff); font-size: 10.5px; }
          .ai-score-pill { border-radius: 10px; font-weight: 600; font-size: 10.5px; }
        }
        .sub-meta-line {
          font-size: 10.5px;
          color: var(--text-muted, #909399);
          margin-top: 2px;
          .split-dot { margin: 0 3px; }
          .status-live { color: var(--stat-down, #059669); font-weight: 600; }
        }
      }

      .ticker-price-block {
        text-align: right;
        .main-price-num {
          font-size: 24px;
          font-weight: 800;
          line-height: 1;
          .currency-unit { font-size: 11px; font-weight: 400; color: var(--text-muted, #909399); }
        }
        .chg-rate-line {
          font-size: 12px;
          font-weight: 600;
          margin-top: 2px;
          .chg-num { margin-right: 3px; }
        }
      }
    }

    .quote-metrics-grid {
      display: grid;
      grid-template-columns: repeat(6, 1fr);
      gap: 4px 8px;
      margin-top: 8px;
      padding-top: 6px;
      border-top: 1px solid var(--border-soft, #eef2ff);

      .q-cell {
        display: flex;
        justify-content: space-between;
        font-size: 10.5px;
        background: var(--el-fill-color-light, #f5f7fa);
        padding: 3px 5px;
        border-radius: 3px;
        .q-lbl { color: var(--text-muted, #909399); }
        .q-val { font-weight: 600; color: var(--text-emphasis, #303133); }
      }
    }
  }

  .chart-action-bar {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 3px 6px;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: 6px;

    .period-button-group {
      display: flex;
      gap: 3px;
      flex-wrap: nowrap;
      overflow-x: auto;
      .period-toggle-btn {
        background: transparent;
        border: none;
        color: var(--text-secondary, #606266);
        font-size: 11px;
        padding: 2px 6px;
        border-radius: 3px;
        cursor: pointer;
        white-space: nowrap;
        flex-shrink: 0;

        &:hover, &.active {
          background: var(--surface-hover, #eef2ff);
          color: #409EFF;
          font-weight: 600;
        }
      }
    }

    .indicator-group-wrap {
      display: flex;
      align-items: center;
      .ind-lbl { font-size: 10.5px; color: var(--text-muted, #909399); margin-right: 3px; }
    }
  }

  .chart-canvas-container {
    position: relative;
    flex: 1;
    min-height: 200px;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: var(--radius-md, 8px);
    padding: 4px;
    overflow: hidden;

    .echarts-inner-dom {
      width: 100%;
      height: 100%;
      min-height: 190px;
    }

    .chart-empty-overlay {
      position: absolute;
      inset: 0;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 10px;
      padding: 16px;
      text-align: center;
      background: var(--surface-card, #ffffff);
      opacity: 0.96;
      z-index: 3;

      .chart-empty-title {
        font-size: 13px;
        color: var(--text-secondary, #606266);
        max-width: 440px;
        line-height: 1.5;
      }

      .chart-empty-actions {
        display: flex;
        gap: 8px;
        flex-wrap: wrap;
        justify-content: center;
      }
    }
  }

  .center-bottom-drawer {
    height: 130px;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: var(--radius-md, 8px);
    overflow: hidden;

    .sub-analysis-tabs {
      height: 100%;
      display: flex;
      flex-direction: column;

      :deep(.el-tabs__header) {
        margin: 0;
        background: var(--surface-muted, #f8fafc);
        border-bottom: 1px solid var(--border-soft, #eef2ff);
        padding: 0 8px;
      }

      :deep(.el-tabs__content) {
        flex: 1;
        overflow-y: auto;
        padding: 6px 10px;
      }
    }

    .tab-pill-label {
      display: flex;
      align-items: center;
      gap: 3px;
      font-size: 11.5px;
    }

    .tab-pane-ai {
      .ai-summary-header {
        display: flex;
        align-items: center;
        gap: 8px;
        margin-bottom: 3px;

        .verdict-badge {
          font-size: 10.5px;
          font-weight: 700;
          padding: 1px 6px;
          border-radius: 3px;
          &.bull { background: rgba(220, 38, 38, 0.12); color: var(--stat-up, #dc2626); border: 1px solid var(--stat-up, #dc2626); }
          &.neutral { background: rgba(245, 165, 36, 0.15); color: #F5A524; border: 1px solid #F5A524; }
        }
        .conf-text { font-size: 10.5px; color: var(--text-muted, #909399); }
      }

      .ai-opinion-box p {
        margin: 0 0 4px;
        font-size: 11.5px;
        color: var(--text-emphasis, #303133);
        line-height: 1.4;
      }

      .factor-chips-row {
        display: flex;
        flex-wrap: wrap;
        gap: 5px;
        .factor-score-chip {
          background: var(--surface-muted, #f8fafc);
          border: 1px solid var(--border-soft, #eef2ff);
          padding: 1.5px 5px;
          border-radius: 3px;
          font-size: 10px;
          .f-lbl { color: var(--text-muted, #909399); margin-right: 3px; }
          .f-val { font-weight: 600; }
        }
      }
    }

    .tab-pane-news {
      .news-item-line {
        display: flex;
        align-items: center;
        gap: 6px;
        font-size: 11px;
        padding: 3px 0;
        border-bottom: 1px solid var(--border-soft, #eef2ff);

        .sentiment-pill {
          font-size: 9.5px;
          padding: 1px 3px;
          border-radius: 2px;
          &.bull { background: rgba(220, 38, 38, 0.12); color: var(--stat-up, #dc2626); }
          &.bear { background: rgba(5, 150, 105, 0.12); color: var(--stat-down, #059669); }
          &.neutral { background: var(--surface-muted, #f8fafc); color: var(--text-muted, #909399); }
        }

        .news-txt {
          flex: 1;
          color: var(--text-emphasis, #303133);
          white-space: nowrap;
          overflow: hidden;
          text-overflow: ellipsis;
        }

        .news-src { color: var(--text-muted, #909399); font-size: 10px; }
        .news-time { color: var(--text-muted, #909399); font-size: 9.5px; }
      }
    }

    .tab-pane-flow {
      .flow-cards-grid {
        display: grid;
        grid-template-columns: repeat(4, 1fr);
        gap: 8px;
        .flow-stat-cell {
          background: var(--surface-muted, #f8fafc);
          border: 1px solid var(--border-soft, #eef2ff);
          padding: 6px;
          border-radius: 4px;
          display: flex;
          flex-direction: column;
          gap: 1px;
          .flow-lbl { font-size: 10px; color: var(--text-muted, #909399); }
          .flow-val { font-size: 12px; font-weight: 700; }
        }
      }
    }
  }
}

// ====================== 右侧：流式垂直容器 (高度滑动仅限制在右侧一栏) ======================
.right-pane {
  display: flex;
  flex-direction: column;
  gap: 6px;
  height: 100%;
  min-height: 0;
  overflow-y: auto; // 滑动完全限制在右侧一栏
  overflow-x: hidden;
  padding-right: 2px;
  scrollbar-width: thin;

  &::-webkit-scrollbar {
    width: 4px;
  }
  &::-webkit-scrollbar-thumb {
    background: rgba(148, 163, 184, 0.3);
    border-radius: 4px;
  }

  // 1. 基本信息 / 盘口 / 逐笔 卡片 (内容自然撑开，内部绝不出现垂直滚动条)
  .depth-stream-card {
    flex-shrink: 0;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: var(--radius-md, 8px);
    overflow: hidden;

    .tight-tabs {
      :deep(.el-tabs__header) {
        margin: 0;
        background: var(--surface-muted, #f8fafc);
        border-bottom: 1px solid var(--border-soft, #eef2ff);
        padding: 0 8px;
      }

      :deep(.el-tabs__content) {
        padding: 4px 6px;
        overflow: visible; // 消除内部滚动条，在原位自然撑开
      }
    }

    // 1.1 基本信息详情看板
    .stock-full-info-view {
      padding: 2px 4px;

      .info-top-header {
        display: flex;
        justify-content: space-between;
        align-items: center;
        margin-bottom: 2px;

        .info-symbol-title {
          display: flex;
          align-items: baseline;
          gap: 5px;
          .code { font-size: 14.5px; font-weight: 800; color: var(--text-emphasis, #303133); }
          .name { font-size: 12.5px; font-weight: 600; color: var(--text-secondary, #606266); }
        }

        .info-header-acts {
          display: flex;
          gap: 6px;
          font-size: 13px;
          color: var(--text-muted, #909399);
          cursor: pointer;
          .act-heart:hover, .act-heart.favorited { color: #f43f5e; }
          .act-bell:hover { color: #409EFF; }
        }
      }

      .info-hero-price-box {
        display: flex;
        align-items: baseline;
        gap: 5px;
        margin: 1px 0 2px;

        .price-main-num {
          font-size: 22px;
          font-weight: 800;
          letter-spacing: -0.5px;
        }
        .price-arrow { font-size: 15px; font-weight: 800; }
        .price-chg-val { font-size: 12.5px; font-weight: 700; }
        .price-chg-pct { font-size: 12.5px; font-weight: 700; }

        &.up { color: var(--stat-up, #dc2626); }
        &.down { color: var(--stat-down, #059669); }
      }

      .info-status-badges-row {
        display: flex;
        justify-content: space-between;
        align-items: center;
        margin-bottom: 4px;
        padding-bottom: 3px;
        border-bottom: 1px solid var(--border-soft, #eef2ff);

        .quote-time-text {
          font-size: 9.5px;
          color: var(--text-muted, #909399);
        }

        .biz-badges-group {
          display: flex;
          align-items: center;
          gap: 2px;

          .biz-badge {
            font-size: 8.5px;
            font-weight: 700;
            padding: 1px 3px;
            border-radius: 2px;
            line-height: 1;

            &.flag { font-size: 10.5px; padding: 0; }
            &.l2 { background: #3b82f6; color: #fff; }
            &.all24 { background: #2563eb; color: #fff; }
            &.margin { background: #06b6d4; color: #fff; }
            &.opt { background: #3b82f6; color: #fff; }
            &.short { background: #f97316; color: #fff; }
          }
        }
      }

      // 双列紧凑指标网格
      .info-detailed-metrics-grid {
        display: flex;
        flex-direction: column;
        gap: 2px;
        font-size: 10.5px;

        .m-row {
          display: flex;
          gap: 6px;
          justify-content: space-between;

          .m-cell {
            flex: 1;
            display: flex;
            justify-content: space-between;
            align-items: center;
            padding: 1px 3px;
            background: var(--surface-muted, #f8fafc);
            border-radius: 2px;

            .m-lbl { color: var(--text-muted, #909399); font-size: 10px; }
            .m-val { font-weight: 600; color: var(--text-emphasis, #303133); }
          }
        }
      }

      // 展开 / 收起触发横条 (点击在原位平滑展开)
      .info-expand-toggle-bar {
        display: flex;
        align-items: center;
        justify-content: center;
        margin-top: 4px;
        padding: 2px 0;
        cursor: pointer;
        user-select: none;

        .toggle-line {
          flex: 1;
          height: 1px;
          background: var(--border-soft, #eef2ff);
        }

        .toggle-btn-circle {
          display: flex;
          align-items: center;
          justify-content: center;
          width: 20px;
          height: 20px;
          border-radius: 50%;
          background: var(--surface-card, #ffffff);
          border: 1px solid var(--border-soft, #eef2ff);
          color: var(--text-muted, #909399);
          font-size: 11px;
          transition: all 0.2s ease;
          margin: 0 6px;

          &:hover {
            color: #409EFF;
            border-color: #409EFF;
            background: var(--surface-hover, #eef2ff);
          }

          &.expanded {
            box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
          }
        }
      }
    }

    // 1.2 盘口样式
    .orderbook-wrap {
      font-size: 10.5px;
      padding: 2px 0;

      .order-section {
        display: flex;
        flex-direction: column;
        gap: 1px;
      }

      .book-row {
        position: relative;
        display: flex;
        justify-content: space-between;
        padding: 1px 3px;
        cursor: pointer;
        border-radius: 2px;

        &:hover { background: var(--surface-hover, #eef2ff); }

        .depth-bar-fill {
          position: absolute;
          top: 0;
          bottom: 0;
          right: 0;
          opacity: 0.15;
          pointer-events: none;
          &.ask-fill { background: var(--stat-down, #059669); }
          &.bid-fill { background: var(--stat-up, #dc2626); }
        }

        .level-tag { color: var(--text-muted, #909399); width: 28px; }
        .price-cell { font-weight: 700; width: 55px; }
        .vol-cell { text-align: right; color: var(--text-emphasis, #303133); }
      }

      .book-mid-divider {
        display: flex;
        justify-content: space-between;
        align-items: center;
        padding: 2px 4px;
        margin: 1px 0;
        background: var(--surface-muted, #f8fafc);
        border-radius: 3px;
        .mid-price-tag { font-size: 13px; font-weight: 800; }
        .spread-hint { font-size: 9.5px; color: var(--text-muted, #909399); }
      }
    }

    // 1.3 逐笔流水样式
    .trades-list-stream {
      font-size: 10.5px;
      height: 200px;
      overflow-y: auto;

      .stream-header-row {
        display: flex;
        justify-content: space-between;
        color: var(--text-muted, #909399);
        padding: 1px 3px;
        border-bottom: 1px solid var(--border-soft, #eef2ff);
      }
      .stream-item-row {
        display: flex;
        justify-content: space-between;
        padding: 1.5px 3px;
        .col-time { color: var(--text-muted, #909399); }
        .col-price { font-weight: 600; }
        .col-vol { color: var(--text-emphasis, #303133); }
        .col-side {
          font-size: 9px;
          padding: 0 2px;
          border-radius: 2px;
          &.side-b { background: rgba(220, 38, 38, 0.12); color: var(--stat-up, #dc2626); }
          &.side-s { background: rgba(5, 150, 105, 0.12); color: var(--stat-down, #059669); }
        }
      }
    }
  }

  // 2. 标的量化区间微卡 (压缩高度)
  .range-metric-card {
    flex-shrink: 0;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: 6px;
    padding: 3px 8px;

    .range-top-info {
      display: flex;
      justify-content: space-between;
      font-size: 10px;
      color: var(--text-muted, #909399);
      .r-sub { color: #409EFF; font-weight: 600; }
    }

    .range-track-bar {
      display: flex;
      align-items: center;
      gap: 4px;
      margin: 2px 0;
      font-size: 9.5px;
      color: var(--text-muted, #909399);

      .track-bg {
        flex: 1;
        height: 3px;
        background: var(--surface-muted, #f8fafc);
        border: 1px solid var(--border-soft, #eef2ff);
        border-radius: 2px;
        position: relative;

        .track-dot {
          position: absolute;
          top: -2.5px;
          width: 8px;
          height: 8px;
          border-radius: 50%;
          background: #409EFF;
          border: 1.5px solid #fff;
          transform: translateX(-50%);
        }
      }
    }

    .range-extra-info {
      display: flex;
      justify-content: space-between;
      font-size: 10px;
      color: var(--text-muted, #909399);
      strong { color: var(--text-emphasis, #303133); }
    }
  }

  // 3. 快捷交易下单面板 (大幅压缩高度与间距)
  .quick-trade-card {
    flex-shrink: 0;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: var(--radius-md, 8px);
    padding: 5px 8px;
    display: flex;
    flex-direction: column;
    gap: 4px;

    .trade-side-switcher {
      display: flex;
      gap: 3px;

      .side-btn {
        flex: 1;
        padding: 4px 0;
        border-radius: 4px;
        border: 1px solid transparent;
        font-weight: 700;
        font-size: 11.5px;
        cursor: pointer;
        background: var(--surface-muted, #f8fafc);
        color: var(--text-secondary, #606266);

        &.buy-btn.active {
          background: var(--stat-up, #dc2626);
          color: #fff;
        }

        &.sell-btn.active {
          background: var(--stat-down, #059669);
          color: #fff;
        }
      }
    }

    .form-item-line {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 6px;

      .f-lbl {
        font-size: 10.5px;
        color: var(--text-muted, #909399);
        width: 28px;
      }

      .stepper-wrap {
        flex: 1;
        min-width: 0;
        display: flex;
        gap: 3px;
        .fill-latest-btn {
          background: var(--surface-muted, #f8fafc);
          border: 1px solid var(--border-soft, #eef2ff);
          color: #409EFF;
          font-size: 10px;
          border-radius: 3px;
          padding: 0 7px;
          white-space: nowrap;
          flex-shrink: 0;
          cursor: pointer;
        }
      }
    }

    .ratio-pill-row {
      display: flex;
      gap: 3px;

      .r-pill {
        flex: 1;
        padding: 1.5px 0;
        background: var(--surface-muted, #f8fafc);
        border: 1px solid var(--border-soft, #eef2ff);
        color: var(--text-secondary, #606266);
        font-size: 10px;
        border-radius: 3px;
        cursor: pointer;

        &:hover {
          background: var(--surface-hover, #eef2ff);
          color: #409EFF;
        }
      }
    }

    .trade-cost-summary {
      background: var(--surface-muted, #f8fafc);
      border: 1px solid var(--border-soft, #eef2ff);
      padding: 4px 6px;
      border-radius: 3px;
      font-size: 10.5px;

      .cost-line {
        display: flex;
        justify-content: space-between;
        color: var(--text-muted, #909399);
        .cost-val { color: var(--text-emphasis, #303133); font-size: 11.5px; }
      }
      .cost-sub-line {
        display: flex;
        justify-content: space-between;
        font-size: 9.5px;
        color: var(--text-muted, #909399);
        margin-top: 1px;
      }
      .cross-currency-hint {
        margin-top: 4px;
        padding: 3px 5px;
        border-radius: 3px;
        background: rgba(245, 158, 11, 0.12);
        color: #d97706;
        font-size: 9.5px;
        line-height: 1.35;
      }
      .order-disabled-hint {
        margin-top: 4px;
        padding: 3px 5px;
        border-radius: 3px;
        background: rgba(220, 38, 38, 0.1);
        color: var(--el-color-danger, #dc2626);
        font-size: 9.5px;
        line-height: 1.35;
      }
    }

    .do-order-btn {
      width: 100%;
      height: 26px;
      font-weight: 700;
      border: none;
      font-size: 11.5px;
      padding: 0;

      &.btn-order-buy {
        background: var(--stat-up, #dc2626);
        color: #fff;
      }

      &.btn-order-sell {
        background: var(--stat-down, #059669);
        color: #fff;
      }
    }
  }

  // 4. 当日委托/持仓小型监控
  .bottom-orders-card {
    flex-shrink: 0;
    min-height: 90px;
    background: var(--surface-card, #ffffff);
    border: 1px solid var(--border-soft, #eef2ff);
    border-radius: var(--radius-md, 8px);
    overflow: hidden;

    .tight-tabs {
      :deep(.el-tabs__header) {
        margin: 0;
        background: var(--surface-muted, #f8fafc);
        border-bottom: 1px solid var(--border-soft, #eef2ff);
        padding: 0 8px;
      }

      :deep(.el-tabs__content) {
        padding: 2px 4px;
      }
    }

    .orders-scroll-list, .positions-scroll-list {
      font-size: 10.5px;
      .order-item-card, .pos-item-card {
        display: flex;
        justify-content: space-between;
        align-items: center;
        padding: 2px 3px;
        border-bottom: 1px solid var(--border-soft, #eef2ff);
        cursor: pointer;

        &:hover { background: var(--surface-hover, #eef2ff); }

        .o-main, .p-main {
          display: flex;
          align-items: center;
          gap: 3px;
          .o-side-badge { font-weight: 700; font-size: 10px; }
          .o-code, .p-code { font-weight: 600; color: var(--text-emphasis, #303133); }
          .o-detail, .p-qty { color: var(--text-muted, #909399); font-size: 10px; }
        }

        .p-stat {
          text-align: right;
          .p-val { color: var(--text-secondary, #606266); font-size: 10px; }
          .p-pnl { font-weight: 600; font-size: 10px; }
        }
      }

      .empty-hint-text {
        text-align: center;
        color: var(--text-muted, #909399);
        padding: 10px 0;
        font-size: 10.5px;
      }
    }
  }
}

// ====================== 语义化色彩与跳动动效 ======================
.up { color: var(--stat-up, #dc2626) !important; }
.down { color: var(--stat-down, #059669) !important; }
.flat { color: var(--text-muted, #909399) !important; }
.font-bold { font-weight: 700; }

@keyframes flashGreen {
  0% { background-color: rgba(5, 150, 105, 0.25); }
  100% { background-color: transparent; }
}

@keyframes flashRed {
  0% { background-color: rgba(220, 38, 38, 0.25); }
  100% { background-color: transparent; }
}

.flash-up {
  animation: flashRed 0.6s ease-out;
}

.flash-down {
  animation: flashGreen 0.6s ease-out;
}

.broker-expired-banner {
  flex-shrink: 0;
}

.mobile-pane-tabs {
  display: none;
  gap: 6px;
  padding: 4px;
  background: var(--surface-card, #ffffff);
  border: 1px solid var(--border-soft, #eef2ff);
  border-radius: var(--radius-md, 8px);
  flex-shrink: 0;

  .mobile-pane-btn {
    flex: 1;
    border: none;
    background: transparent;
    color: var(--text-secondary, #606266);
    font-size: 12.5px;
    font-weight: 600;
    padding: 6px 8px;
    border-radius: 6px;
    cursor: pointer;
    white-space: nowrap;

    &.active {
      background: var(--el-color-primary, #409eff);
      color: #ffffff;
    }
  }
}

// 窄屏自适应
@media (max-width: 1200px) {
  .terminal-main-grid {
    grid-template-columns: 230px minmax(0, 1fr) 290px;
  }
}

@media (max-width: 991.98px) {
  .pro-terminal-page {
    height: auto;
    min-height: calc(100vh - 84px);
    overflow-y: auto;
    overflow-x: hidden;
  }

  .terminal-topbar {
    flex-wrap: wrap;
    .topbar-right-controls {
      width: 100%;
      flex-wrap: wrap;
      .top-search-box {
        flex: 1;
        min-width: 160px;
        width: auto;
      }
    }
  }

  .mobile-pane-tabs {
    display: flex;
  }

  .terminal-main-grid {
    display: flex;
    flex-direction: column;
    grid-template-columns: 1fr;
    min-height: auto;
  }

  .terminal-main-grid[data-mobile-pane='chart'] .left-pane,
  .terminal-main-grid[data-mobile-pane='chart'] .right-pane {
    display: none;
  }

  .terminal-main-grid[data-mobile-pane='watchlist'] .center-pane,
  .terminal-main-grid[data-mobile-pane='watchlist'] .right-pane {
    display: none;
  }

  .terminal-main-grid[data-mobile-pane='trade'] .left-pane,
  .terminal-main-grid[data-mobile-pane='trade'] .center-pane {
    display: none;
  }

  .left-pane {
    min-height: 460px;
  }

  .center-pane {
    .chart-canvas-container {
      height: 320px;
      min-height: 300px;
    }
    .center-bottom-drawer {
      height: auto;
      min-height: 150px;
    }
  }

  .right-pane {
    height: auto;
    overflow: visible;
    padding-right: 0;
  }
}

@media (max-width: 767.98px) {
  .center-pane {
    .ticker-board-card {
      .ticker-top-row {
        flex-wrap: wrap;
        gap: 6px;
      }
      .quote-metrics-grid {
        grid-template-columns: repeat(3, 1fr);
      }
    }
    .chart-action-bar {
      flex-wrap: wrap;
      gap: 6px;
      .period-button-group {
        flex-wrap: wrap;
      }
      .indicator-group-wrap {
        flex-wrap: wrap;
        gap: 4px;
      }
    }
    .center-bottom-drawer .tab-pane-flow .flow-cards-grid {
      grid-template-columns: repeat(2, 1fr);
    }
  }
}
</style>
