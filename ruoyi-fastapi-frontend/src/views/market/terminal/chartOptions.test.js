import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { buildTerminalChartOption, calcMA, getTerminalChartColors } from './chartOptions.js'

describe('terminal chartOptions', () => {
  it('switches dark and light theme palettes', () => {
    const dark = getTerminalChartColors(true)
    const light = getTerminalChartColors(false)
    assert.notEqual(dark.upColor, light.upColor)
    assert.notEqual(dark.text, light.text)
  })

  it('calculates moving averages with leading dashes', () => {
    const bars = [10, 20, 30, 40, 50].map((close) => ({ close }))
    assert.deepEqual(calcMA(bars, 3), ['-', '-', 20, 30, 40])
  })

  it('returns null when stock has no valid bars', () => {
    assert.equal(buildTerminalChartOption({ stock: { liveBars: [] }, period: 'daily' }), null)
  })

  it('builds intraday option for minute bars', () => {
    const option = buildTerminalChartOption({
      stock: {
        prevClose: 100,
        liveBarsKind: 'minute',
        liveBars: [
          { time: '2026-08-01 09:30', open: 100, close: 101, high: 102, low: 99, volume: 1200 },
          { time: '2026-08-01 09:31', open: 101, close: 102, high: 103, low: 100, volume: 1500 }
        ]
      },
      period: 'intraday',
      isDark: true
    })
    assert.ok(option)
    assert.equal(option.series[0].name, '分时价格')
    assert.equal(option.series[1].name, '均价线')
    assert.equal(option.series[2].name, '分时量')
    assert.ok(option.tooltip.formatter([{ dataIndex: 1 }]).includes('102.00'))
  })

  it('builds candlestick option with MA series when enabled', () => {
    const bars = Array.from({ length: 6 }, (_, i) => ({
      date: `2026-08-0${i + 1}`,
      open: 100 + i,
      close: 101 + i,
      high: 102 + i,
      low: 99 + i,
      volume: 1000 * (i + 1)
    }))
    const option = buildTerminalChartOption({
      stock: { liveBars: bars, liveBarsKind: 'ohlc' },
      period: 'daily',
      mainIndicators: ['MA'],
      isDark: false
    })
    assert.ok(option)
    const names = option.series.map((s) => s.name)
    assert.deepEqual(names, ['K线', 'MA5', 'MA10', 'MA20', '成交量'])
    assert.equal(option.series[1].data[4], 103)
    assert.ok(option.tooltip.formatter([{ dataIndex: 0 }]).includes('2026-08-01'))
  })
})
