import echarts from '@/utils/echarts'
import { onBeforeUnmount, onMounted, shallowRef } from 'vue'

function hasNonZeroSize(el) {
  return Boolean(el && el.clientWidth > 0 && el.clientHeight > 0)
}

export function useEChart(elRef) {
  const chart = shallowRef(null)
  let pending = null
  let resizeObserver = null
  let observedEl = null

  function detachObserver() {
    if (resizeObserver) {
      resizeObserver.disconnect()
      resizeObserver = null
    }
    observedEl = null
  }

  function flushPending() {
    if (!pending) return null
    const el = elRef && elRef.value
    if (!hasNonZeroSize(el)) return null
    const { option, notMerge } = pending
    pending = null
    detachObserver()
    const instance = getChart()
    if (instance && option) {
      instance.setOption(option, notMerge)
    }
    return instance
  }

  function ensureObserver(el) {
    if (!el || typeof ResizeObserver === 'undefined') return
    if (resizeObserver && observedEl === el) return
    detachObserver()
    observedEl = el
    resizeObserver = new ResizeObserver(() => {
      if (pending) {
        flushPending()
      } else if (chart.value && !chart.value.isDisposed?.() && hasNonZeroSize(el)) {
        chart.value.resize()
      }
    })
    resizeObserver.observe(el)
  }

  function getChart() {
    const el = elRef && elRef.value
    if (!hasNonZeroSize(el)) return null
    if (!chart.value || chart.value.isDisposed?.() || chart.value.getDom?.() !== el) {
      if (chart.value && !chart.value.isDisposed?.()) {
        chart.value.dispose()
      }
      chart.value = echarts.init(el)
    } else {
      chart.value.resize()
    }
    return chart.value
  }

  function setOption(option, notMerge = true) {
    if (!option) return null
    const el = elRef && elRef.value
    if (!hasNonZeroSize(el)) {
      pending = { option, notMerge }
      if (el) ensureObserver(el)
      return null
    }
    pending = null
    detachObserver()
    const instance = getChart()
    if (instance) instance.setOption(option, notMerge)
    return instance
  }

  function resize() {
    if (pending) {
      flushPending()
      return
    }
    const el = elRef && elRef.value
    if (chart.value && !chart.value.isDisposed?.() && hasNonZeroSize(el)) {
      chart.value.resize()
    }
  }

  function dispose() {
    pending = null
    detachObserver()
    if (chart.value) {
      if (!chart.value.isDisposed?.()) chart.value.dispose()
      chart.value = null
    }
  }

  onMounted(() => {
    window.addEventListener('resize', resize)
  })
  onBeforeUnmount(() => {
    window.removeEventListener('resize', resize)
    dispose()
  })

  return { chart, getChart, setOption, resize, dispose }
}
