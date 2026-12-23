<template>
  <div ref="el" class="m-kline"></div>
</template>

<script setup>
import echarts from '@/utils/echarts'
import { calcIndicators } from '@/utils/techIndicators'

const props = defineProps({
  bars: { type: Array, default: () => [] },
  period: { type: String, default: 'daily' }
})

const el = ref(null)
let chart

function handleResize() {
  chart && chart.resize()
}

function fmtVolAxis(v) {
  const n = Number(v)
  if (!Number.isFinite(n)) return ''
  const a = Math.abs(n)
  if (a >= 1e8) return `${(n / 1e8).toFixed(1)}亿`
  if (a >= 1e4) return `${(n / 1e4).toFixed(0)}万`
  return String(Math.round(n))
}

function paint() {
  if (!el.value) return
  if (!chart || chart.isDisposed?.() || chart.getDom?.() !== el.value) {
    if (chart && !chart.isDisposed?.()) chart.dispose()
    chart = echarts.init(el.value)
  }
  const bars = props.bars || []
  const dates = bars.map((b) => b.date || b.time || '')
  const volumes = bars.map((b) => Number(b.volume ?? b.vol ?? 0))
  const up = '#E5484D'
  const down = '#30A46C'

  if (props.period === 'intraday') {
    const closes = bars.map((b) => Number(b.close ?? b.last ?? 0))
    chart.setOption({
      animation: false,
      tooltip: { trigger: 'axis', axisPointer: { type: 'cross' }, confine: true, textStyle: { fontSize: 11 } },
      axisPointer: { link: [{ xAxisIndex: 'all' }] },
      grid: [
        { left: 42, right: 8, top: 14, height: '58%' },
        { left: 42, right: 8, top: '76%', height: '18%' }
      ],
      xAxis: [
        { type: 'category', data: dates, axisLabel: { fontSize: 10, color: '#8b8d98' }, axisLine: { show: false }, axisTick: { show: false } },
        { type: 'category', gridIndex: 1, data: dates, axisLabel: { show: false }, axisLine: { show: false }, axisTick: { show: false } }
      ],
      yAxis: [
        { scale: true, splitLine: { lineStyle: { color: '#f0f1f3' } }, axisLabel: { fontSize: 10, color: '#8b8d98' } },
        { gridIndex: 1, scale: true, splitNumber: 2, splitLine: { show: false }, axisLabel: { fontSize: 9, color: '#8b8d98', formatter: fmtVolAxis } }
      ],
      dataZoom: [{ type: 'inside', xAxisIndex: [0, 1], start: 0, end: 100 }],
      series: [
        {
          name: '分时',
          type: 'line',
          data: closes,
          showSymbol: false,
          lineStyle: { width: 1.4, color: up },
          areaStyle: {
            color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
              { offset: 0, color: 'rgba(229,72,77,0.22)' },
              { offset: 1, color: 'rgba(229,72,77,0.01)' }
            ])
          }
        },
        {
          name: '成交量',
          type: 'bar',
          xAxisIndex: 1,
          yAxisIndex: 1,
          data: volumes.map((v, i) => ({
            value: v,
            itemStyle: { color: i > 0 && closes[i] >= closes[i - 1] ? up : down, opacity: 0.78 }
          }))
        }
      ]
    }, true)
    return
  }

  const candle = bars.map((b) => [Number(b.open), Number(b.close), Number(b.low), Number(b.high)])
  const ind = calcIndicators(bars)
  const zoomStart = bars.length > 60 ? Math.max(0, Math.round(((bars.length - 60) / bars.length) * 100)) : 0

  chart.setOption({
    animation: false,
    tooltip: { trigger: 'axis', axisPointer: { type: 'cross' }, confine: true, textStyle: { fontSize: 11 } },
    legend: {
      data: ['MA5', 'MA10', 'MA20'],
      top: 0,
      right: 8,
      itemWidth: 10,
      itemHeight: 6,
      textStyle: { fontSize: 10, color: '#6b7280' }
    },
    axisPointer: { link: [{ xAxisIndex: 'all' }] },
    grid: [
      { left: 42, right: 8, top: 24, height: '54%' },
      { left: 42, right: 8, top: '76%', height: '18%' }
    ],
    xAxis: [
      { type: 'category', data: dates, axisLabel: { fontSize: 10, color: '#8b8d98' }, axisLine: { show: false }, axisTick: { show: false } },
      { type: 'category', gridIndex: 1, data: dates, axisLabel: { show: false }, axisLine: { show: false }, axisTick: { show: false } }
    ],
    yAxis: [
      { scale: true, splitLine: { lineStyle: { color: '#f0f1f3' } }, axisLabel: { fontSize: 10, color: '#8b8d98' } },
      { gridIndex: 1, scale: true, splitNumber: 2, splitLine: { show: false }, axisLabel: { fontSize: 9, color: '#8b8d98', formatter: fmtVolAxis } }
    ],
    dataZoom: [{ type: 'inside', xAxisIndex: [0, 1], start: zoomStart, end: 100 }],
    series: [
      {
        name: 'K线',
        type: 'candlestick',
        data: candle,
        itemStyle: {
          color: up,
          color0: down,
          borderColor: up,
          borderColor0: down
        }
      },
      { name: 'MA5', type: 'line', data: ind.ma.ma5, smooth: true, showSymbol: false, lineStyle: { width: 1, color: '#e6a23c' } },
      { name: 'MA10', type: 'line', data: ind.ma.ma10, smooth: true, showSymbol: false, lineStyle: { width: 1, color: '#409eff' } },
      { name: 'MA20', type: 'line', data: ind.ma.ma20, smooth: true, showSymbol: false, lineStyle: { width: 1, color: '#9254de' } },
      {
        name: '成交量',
        type: 'bar',
        xAxisIndex: 1,
        yAxisIndex: 1,
        data: volumes.map((v, i) => ({
          value: v,
          itemStyle: { color: Number(bars[i].close) >= Number(bars[i].open) ? up : down, opacity: 0.78 }
        }))
      }
    ]
  }, true)
}

onMounted(() => {
  paint()
  window.addEventListener('resize', handleResize)
})
watch(
  [() => props.bars, () => props.bars?.length, () => props.period],
  paint
)
onBeforeUnmount(() => {
  window.removeEventListener('resize', handleResize)
  chart?.dispose()
  chart = null
})
</script>

<style scoped>
.m-kline {
  width: 100%;
  height: 280px;
}
</style>
