<template>
  <div class="shap-wf-wrap">
    <div v-if="wfData" ref="chartEl" class="shap-wf-chart" :style="{ height: chartHeight }"></div>
    <el-empty v-else :image-size="48" description="暂无 SHAP 因子归因数据" />
  </div>
</template>

<script setup name="ShapWaterfallChart">
import { computed, nextTick, ref, watch } from 'vue'
import { useEChart } from '@/composables/useEChart'
import { buildShapWaterfallData } from '@/utils/shapWaterfall'

const props = defineProps({
  shap: {
    type: Object,
    default: null
  },
  maxFeatures: {
    type: Number,
    default: 8
  },
  height: {
    type: [Number, String],
    default: 260
  },
  compact: {
    type: Boolean,
    default: false
  }
})

const chartEl = ref(null)
const { setOption, resize, dispose } = useEChart(chartEl)

const chartHeight = computed(() => (typeof props.height === 'number' ? `${props.height}px` : String(props.height)))
const wfData = computed(() => buildShapWaterfallData(props.shap, props.maxFeatures))

function render() {
  const wf = wfData.value
  if (!wf || !chartEl.value) {
    dispose()
    return
  }
  const shift = wf.shift || 0
  const meta = wf.meta || []

  setOption({
    grid: props.compact
      ? { left: 42, right: 10, top: 24, bottom: 56 }
      : { left: 48, right: 16, top: 28, bottom: 58 },
    tooltip: {
      trigger: 'axis',
      axisPointer: { type: 'shadow' },
      confine: true,
      formatter: (params) => {
        const idx = params?.[0]?.dataIndex
        const m = meta[idx]
        if (!m) return ''
        if (m.type === 'base' || m.type === 'total') {
          return `${m.label}<br/>数值: <b>${m.delta >= 0 ? '+' : ''}${Number(m.delta).toFixed(3)}</b>`
        }
        const fVal = m.value !== null && m.value !== undefined ? `<br/>截面Z值: ${Number(m.value).toFixed(2)}` : ''
        const sign = m.delta >= 0 ? '+' : ''
        return `${m.label}${fVal}<br/>SHAP贡献: <b>${sign}${Number(m.delta).toFixed(3)}</b><br/>累计预测: ${Number(m.cumulative).toFixed(3)}`
      }
    },
    xAxis: {
      type: 'category',
      data: wf.categories,
      axisLabel: {
        interval: 0,
        rotate: 28,
        fontSize: 11
      },
      axisTick: { alignWithLabel: true }
    },
    yAxis: {
      type: 'value',
      scale: true,
      axisLabel: {
        fontSize: 11,
        formatter: (v) => (Number(v) - shift).toFixed(2)
      },
      splitLine: { lineStyle: { type: 'dashed' } }
    },
    series: [
      {
        name: 'Assist',
        type: 'bar',
        stack: 'wf',
        silent: true,
        tooltip: { show: false },
        itemStyle: { borderColor: 'transparent', color: 'transparent' },
        emphasis: { itemStyle: { borderColor: 'transparent', color: 'transparent' } },
        data: wf.shiftedAssist
      },
      {
        name: '基准/预测',
        type: 'bar',
        stack: 'wf',
        barMaxWidth: 28,
        itemStyle: { color: '#4f46e5', borderRadius: [4, 4, 0, 0] },
        label: {
          show: true,
          position: 'top',
          fontSize: 10,
          formatter: (p) => {
            const m = meta[p.dataIndex]
            return m ? `${m.delta >= 0 ? '+' : ''}${Number(m.delta).toFixed(2)}` : ''
          }
        },
        markLine: {
          silent: true,
          symbol: 'none',
          lineStyle: { color: '#94a3b8', type: 'dashed' },
          label: { show: true, formatter: '0', fontSize: 10 },
          data: [{ yAxis: shift }]
        },
        data: wf.shiftedTotal
      },
      {
        name: '正向贡献',
        type: 'bar',
        stack: 'wf',
        barMaxWidth: 28,
        itemStyle: { color: '#dc2626', borderRadius: [3, 3, 0, 0] },
        label: {
          show: !props.compact,
          position: 'top',
          fontSize: 10,
          color: '#dc2626',
          formatter: (p) => (p.value === '-' ? '' : `+${Number(p.value).toFixed(2)}`)
        },
        data: wf.posBars
      },
      {
        name: '负向拖累',
        type: 'bar',
        stack: 'wf',
        barMaxWidth: 28,
        itemStyle: { color: '#059669', borderRadius: [0, 0, 3, 3] },
        label: {
          show: !props.compact,
          position: 'bottom',
          fontSize: 10,
          color: '#059669',
          formatter: (p) => (p.value === '-' ? '' : `-${Number(p.value).toFixed(2)}`)
        },
        data: wf.negBars
      }
    ]
  })
}

watch(
  [wfData, chartEl],
  () => {
    nextTick(() => render())
  },
  { immediate: true }
)

defineExpose({ resize })
</script>

<style scoped lang="scss">
.shap-wf-wrap {
  width: 100%;
}
.shap-wf-chart {
  width: 100%;
}
</style>
