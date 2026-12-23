/**
 * 行情交易终端 ECharts 配置构建器（双套深浅主题自适应）。
 * 复用全站纯函数 calcIndicators，真实支持 MA / EMA / BOLL 主图及 VOL / MACD / KDJ / RSI 副图。
 */
import { axisDateLabel, liveIntradayFromBars, liveKlinesFromBars } from './quoteUtils.js'
import { calcIndicators } from '../../../utils/techIndicators.js'

export function getTerminalChartColors(isDark) {
  return {
    bg: 'transparent',
    text: isDark ? '#9AA4B5' : '#606266',
    gridBorder: isDark ? 'rgba(148, 163, 184, 0.14)' : '#ebeef5',
    upColor: isDark ? '#f87171' : '#dc2626',
    downColor: isDark ? '#34d399' : '#059669',
    ma5: '#E5A00D',
    ma10: '#3E9BFF',
    ma20: '#A358DF',
    ema12: '#f97316',
    ema26: '#06b6d4',
    bollUpper: '#f56c6c',
    bollMid: '#909399',
    bollLower: '#67c23a',
    vwap: '#F5A524',
    tipBg: isDark ? 'rgba(15, 23, 42, 0.92)' : 'rgba(255, 255, 255, 0.95)',
    tipBorder: isDark ? 'rgba(148, 163, 184, 0.25)' : '#e4e7ed',
    tipText: isDark ? '#e2e8f0' : '#303133'
  }
}

export function calcMA(klines, dayCount) {
  const result = []
  for (let i = 0; i < klines.length; i++) {
    if (i < dayCount - 1) {
      result.push('-')
      continue
    }
    let sum = 0
    for (let j = 0; j < dayCount; j++) {
      sum += klines[i - j].close
    }
    result.push(Number((sum / dayCount).toFixed(2)))
  }
  return result
}

function defaultAreaGradient(isDark) {
  return {
    type: 'linear',
    x: 0,
    y: 0,
    x2: 0,
    y2: 1,
    colorStops: [
      { offset: 0, color: isDark ? 'rgba(64, 158, 255, 0.3)' : 'rgba(64, 158, 255, 0.18)' },
      { offset: 1, color: 'rgba(64, 158, 255, 0.01)' }
    ]
  }
}

export function buildIntradayOption({ rawData, prevClose, isDark = false, createAreaGradient } = {}) {
  const themeColors = getTerminalChartColors(isDark)
  const times = rawData.map((d) => d.time)
  const prices = rawData.map((d) => d.price)
  const avgPrices = rawData.map((d) => d.avgPrice)
  const volumes = rawData.map((d) => d.volume)
  const areaColor = typeof createAreaGradient === 'function'
    ? createAreaGradient(isDark)
    : defaultAreaGradient(isDark)

  return {
    backgroundColor: themeColors.bg,
    animation: false,
    tooltip: {
      trigger: 'axis',
      axisPointer: { type: 'cross', label: { backgroundColor: isDark ? '#232A3A' : '#e2e8f0' } },
      backgroundColor: themeColors.tipBg,
      borderColor: themeColors.tipBorder,
      textStyle: { color: themeColors.tipText, fontSize: 12 },
      formatter: (params) => {
        if (!params || !params.length) return ''
        const p = params[0]
        const curP = prices[p.dataIndex]
        const base = Number(prevClose) > 0 ? Number(prevClose) : curP
        const chg = curP - base
        const chgRate = base > 0 ? (chg / base) * 100 : 0
        const avgP = avgPrices[p.dataIndex]
        const vol = volumes[p.dataIndex]
        return `
            <div style="font-weight:700;margin-bottom:4px">${times[p.dataIndex]}</div>
            <div>现价: <b style="color:${chg >= 0 ? themeColors.upColor : themeColors.downColor}">${curP.toFixed(2)} (${chg >= 0 ? '+' : ''}${chgRate.toFixed(2)}%)</b></div>
            <div>均价: <b style="color:${themeColors.vwap}">${avgP.toFixed(2)}</b></div>
            <div>分量: <b>${vol.toLocaleString()} 股</b></div>
          `
      }
    },
    axisPointer: { link: [{ xAxisIndex: 'all' }] },
    grid: [
      { left: 48, right: 24, top: 16, height: '62%' },
      { left: 48, right: 24, top: '74%', height: '20%' }
    ],
    xAxis: [
      {
        type: 'category',
        data: times,
        boundaryGap: false,
        axisLine: { lineStyle: { color: themeColors.gridBorder } },
        axisLabel: { color: themeColors.text, fontSize: 11 },
        splitLine: { show: true, lineStyle: { color: themeColors.gridBorder, type: 'dashed' } }
      },
      {
        type: 'category',
        gridIndex: 1,
        data: times,
        boundaryGap: false,
        axisLine: { lineStyle: { color: themeColors.gridBorder } },
        axisLabel: { show: false },
        splitLine: { show: true, lineStyle: { color: themeColors.gridBorder, type: 'dashed' } }
      }
    ],
    yAxis: [
      {
        type: 'value',
        scale: true,
        axisLine: { show: false },
        axisLabel: { color: themeColors.text, fontSize: 11 },
        splitLine: { lineStyle: { color: themeColors.gridBorder, type: 'dashed' } }
      },
      {
        type: 'value',
        gridIndex: 1,
        scale: true,
        axisLine: { show: false },
        axisLabel: { show: false },
        splitLine: { show: false }
      }
    ],
    series: [
      {
        name: '分时价格',
        type: 'line',
        data: prices,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.8, color: '#409EFF' },
        areaStyle: { color: areaColor }
      },
      {
        name: '均价线',
        type: 'line',
        data: avgPrices,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.2, color: themeColors.vwap }
      },
      {
        name: '分时量',
        type: 'bar',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: volumes.map((v, i) => ({
          value: v,
          itemStyle: {
            color: i > 0 && prices[i] >= prices[i - 1] ? themeColors.upColor : themeColors.downColor,
            opacity: 0.85
          }
        }))
      }
    ]
  }
}

function buildSubIndicatorSeries(klines, ind, subIndicator, themeColors) {
  const mode = ['VOL', 'MACD', 'KDJ', 'RSI'].includes(subIndicator) ? subIndicator : 'VOL'
  if (mode === 'MACD') {
    const macd = ind.macd || {}
    return [
      {
        name: 'DIF',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: macd.macd || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#E5A00D' }
      },
      {
        name: 'DEA',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: macd.signal || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#3E9BFF' }
      },
      {
        name: 'MACD',
        type: 'bar',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: (macd.hist || []).map((v) => ({
          value: v,
          itemStyle: {
            color: Number(v) >= 0 ? themeColors.upColor : themeColors.downColor,
            opacity: 0.85
          }
        }))
      }
    ]
  }
  if (mode === 'KDJ') {
    const kdj = ind.kdj || {}
    return [
      {
        name: 'K',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: kdj.k || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#E5A00D' }
      },
      {
        name: 'D',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: kdj.d || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#3E9BFF' }
      },
      {
        name: 'J',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: kdj.j || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#A358DF' }
      }
    ]
  }
  if (mode === 'RSI') {
    const rsi = ind.rsi || {}
    return [
      {
        name: 'RSI6',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: rsi.rsi6 || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#E5A00D' }
      },
      {
        name: 'RSI12',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: rsi.rsi12 || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#3E9BFF' }
      },
      {
        name: 'RSI24',
        type: 'line',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: rsi.rsi24 || [],
        showSymbol: false,
        lineStyle: { width: 1.2, color: '#A358DF' }
      }
    ]
  }
  const volumes = klines.map((k) => k.volume)
  return [
    {
      name: '成交量',
      type: 'bar',
      xAxisIndex: 1,
      yAxisIndex: 1,
      data: volumes.map((v, i) => ({
        value: v,
        itemStyle: {
          color: klines[i].close >= klines[i].open ? themeColors.upColor : themeColors.downColor,
          opacity: 0.85
        }
      }))
    }
  ]
}

export function buildKlineOption({ klines, mainIndicators = [], subIndicator = 'VOL', isDark = false } = {}) {
  const themeColors = getTerminalChartColors(isDark)
  const dates = klines.map((k) => axisDateLabel(k.date))
  const ohlc = klines.map((k) => [k.open, k.close, k.low, k.high])
  const ind = calcIndicators(klines)

  const overlaySeries = []
  if (mainIndicators.includes('MA')) {
    overlaySeries.push(
      {
        name: 'MA5',
        type: 'line',
        data: calcMA(klines, 5),
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.2, color: themeColors.ma5 }
      },
      {
        name: 'MA10',
        type: 'line',
        data: calcMA(klines, 10),
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.2, color: themeColors.ma10 }
      },
      {
        name: 'MA20',
        type: 'line',
        data: calcMA(klines, 20),
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.2, color: themeColors.ma20 }
      }
    )
  }
  if (mainIndicators.includes('EMA')) {
    overlaySeries.push(
      {
        name: 'EMA12',
        type: 'line',
        data: ind.ema.ema12,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.2, type: 'dashed', color: themeColors.ema12 }
      },
      {
        name: 'EMA26',
        type: 'line',
        data: ind.ema.ema26,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.2, type: 'dashed', color: themeColors.ema26 }
      }
    )
  }
  if (mainIndicators.includes('BOLL')) {
    overlaySeries.push(
      {
        name: 'BOLL上轨',
        type: 'line',
        data: ind.boll.upper,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.1, color: themeColors.bollUpper }
      },
      {
        name: 'BOLL中轨',
        type: 'line',
        data: ind.boll.mid,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.1, color: themeColors.bollMid }
      },
      {
        name: 'BOLL下轨',
        type: 'line',
        data: ind.boll.lower,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 1.1, color: themeColors.bollLower }
      }
    )
  }

  const subMode = ['VOL', 'MACD', 'KDJ', 'RSI'].includes(subIndicator) ? subIndicator : 'VOL'
  const subSeries = buildSubIndicatorSeries(klines, ind, subMode, themeColors)

  return {
    backgroundColor: themeColors.bg,
    animation: false,
    tooltip: {
      trigger: 'axis',
      axisPointer: { type: 'cross', label: { backgroundColor: isDark ? '#232A3A' : '#e2e8f0' } },
      backgroundColor: themeColors.tipBg,
      borderColor: themeColors.tipBorder,
      textStyle: { color: themeColors.tipText, fontSize: 12 },
      formatter: (params) => {
        if (!params || !params.length) return ''
        const p = params[0]
        const idx = p.dataIndex
        const d = klines[idx]
        if (!d) return ''
        const isUp = d.close >= d.open
        const extras = []
        if (subMode === 'MACD' && ind.macd.macd[idx] != null) {
          extras.push(`<div>MACD: DIF <b>${ind.macd.macd[idx]}</b> · DEA <b>${ind.macd.signal[idx]}</b> · HIST <b>${ind.macd.hist[idx]}</b></div>`)
        } else if (subMode === 'KDJ' && ind.kdj.k[idx] != null) {
          extras.push(`<div>KDJ: K <b>${ind.kdj.k[idx]}</b> · D <b>${ind.kdj.d[idx]}</b> · J <b>${ind.kdj.j[idx]}</b></div>`)
        } else if (subMode === 'RSI' && ind.rsi.rsi6[idx] != null) {
          extras.push(`<div>RSI: 6=<b>${ind.rsi.rsi6[idx]}</b> · 12=<b>${ind.rsi.rsi12[idx] ?? '--'}</b> · 24=<b>${ind.rsi.rsi24[idx] ?? '--'}</b></div>`)
        }
        return `
          <div style="font-weight:700;margin-bottom:4px">${axisDateLabel(d.date)}</div>
          <div>开: <b>${d.open}</b> 高: <b>${d.high}</b></div>
          <div>低: <b>${d.low}</b> 收: <b style="color:${isUp ? themeColors.upColor : themeColors.downColor}">${d.close}</b></div>
          <div>量: <b>${d.volume.toLocaleString()} 股</b></div>
          ${extras.join('')}
        `
      }
    },
    axisPointer: { link: [{ xAxisIndex: 'all' }] },
    grid: [
      { left: 48, right: 24, top: 16, height: '62%' },
      { left: 48, right: 24, top: '74%', height: '20%' }
    ],
    xAxis: [
      {
        type: 'category',
        data: dates,
        boundaryGap: true,
        axisLine: { lineStyle: { color: themeColors.gridBorder } },
        axisLabel: { color: themeColors.text, fontSize: 11 },
        splitLine: { show: true, lineStyle: { color: themeColors.gridBorder, type: 'dashed' } }
      },
      {
        type: 'category',
        gridIndex: 1,
        data: dates,
        boundaryGap: true,
        axisLine: { lineStyle: { color: themeColors.gridBorder } },
        axisLabel: { show: false },
        splitLine: { show: true, lineStyle: { color: themeColors.gridBorder, type: 'dashed' } }
      }
    ],
    yAxis: [
      {
        type: 'value',
        scale: true,
        axisLine: { show: false },
        axisLabel: { color: themeColors.text, fontSize: 11 },
        splitLine: { lineStyle: { color: themeColors.gridBorder, type: 'dashed' } }
      },
      {
        type: 'value',
        gridIndex: 1,
        scale: true,
        splitNumber: 2,
        axisLine: { show: false },
        axisLabel: { show: subMode !== 'VOL', color: themeColors.text, fontSize: 10 },
        splitLine: { show: false }
      }
    ],
    dataZoom: [
      {
        type: 'inside',
        xAxisIndex: [0, 1],
        start: 50,
        end: 100
      }
    ],
    series: [
      {
        name: 'K线',
        type: 'candlestick',
        data: ohlc,
        itemStyle: {
          color: themeColors.upColor,
          color0: themeColors.downColor,
          borderColor: themeColors.upColor,
          borderColor0: themeColors.downColor
        }
      },
      ...overlaySeries,
      ...subSeries
    ]
  }
}

/**
 * 根据标的与周期生成 ECharts option；无有效真实 bar 时返回 null（由调用方 clear）。
 */
export function buildTerminalChartOption({
  stock,
  period,
  mainIndicators = [],
  subIndicator = 'VOL',
  isDark = false,
  createAreaGradient
} = {}) {
  const liveIntra = period === 'intraday'
    ? liveIntradayFromBars(stock?.liveBars, stock?.liveBarsKind)
    : null
  if (period === 'intraday' && liveIntra && liveIntra.length) {
    return buildIntradayOption({
      rawData: liveIntra,
      prevClose: stock?.prevClose,
      isDark,
      createAreaGradient
    })
  }
  const liveK = liveKlinesFromBars(stock?.liveBars)
  if (!liveK || !liveK.length) return null
  return buildKlineOption({ klines: liveK, mainIndicators, subIndicator, isDark })
}
