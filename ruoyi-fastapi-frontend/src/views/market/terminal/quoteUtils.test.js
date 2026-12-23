import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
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
  filterWatchStocks,
  fmtCap,
  fmtNum,
  fmtPe,
  fmtPx,
  fmtRate,
  fmtSigned,
  formatTurnover,
  formatVolume,
  guessNewsSentiment,
  isMinutePeriod,
  klineRangeFor,
  lastBarIsRecent,
  liveIntradayFromBars,
  liveKlinesFromBars,
  mapBrokerOrders,
  mapBrokerPositions,
  mapWatchRow,
  mergeMarketIndices,
  normalizeBook,
  normalizeTrades,
  parseLotSize,
  renderSparklinePath,
  sortWatchStocks,
  splitBrokerSymbol,
} from './quoteUtils.js'

describe('terminal quoteUtils formatters', () => {
  it('formats numbers, prices, signed values, caps, rates and volumes', () => {
    assert.equal(fmtNum(12.345, 2), '12.35')
    assert.equal(fmtNum('bad'), '--')
    assert.equal(fmtPx(0), '--')
    assert.equal(fmtPx(123.456, 3), '123.456')
    assert.equal(fmtSigned(1.2), '+1.20')
    assert.equal(fmtSigned(-0.5), '-0.50')
    assert.equal(dash(0), '0')
    assert.equal(dash(''), '--')
    assert.equal(formatVolume(150000000), '1.50 亿')
    assert.equal(formatTurnover(25000), '2.50 万')
    assert.equal(fmtCap(2.5e12), '2.50万亿')
    assert.equal(fmtCap(3.2e8), '3.20亿')
    assert.equal(fmtRate(0.025), '2.50%')
    assert.equal(fmtRate(1.85), '1.85%')
    assert.equal(fmtPe(28.456), '28.46')
    assert.equal(fmtPe(0), null)
  })

  it('parses broker symbols, currencies and news sentiment', () => {
    assert.deepEqual(splitBrokerSymbol('600519.SH'), { symbol: '600519', market: 'CN' })
    assert.deepEqual(splitBrokerSymbol('0700.HK'), { symbol: '0700', market: 'HK' })
    assert.deepEqual(splitBrokerSymbol('AAPL.US'), { symbol: 'AAPL', market: 'US' })
    assert.equal(currencyOf('HK'), 'HKD')
    assert.equal(currencyOf('SZ'), 'CNY')
    assert.equal(currencyOf('US'), 'USD')
    assert.equal(parseLotSize('400股', 'HK'), 400)
    assert.equal(parseLotSize('--', 'HK'), 100)
    assert.equal(parseLotSize(null, 'CN'), 100)
    assert.equal(parseLotSize(undefined, 'US'), 1)
    assert.equal(calcOrderbookSpread([{ price: 102 }, { price: 101.25 }], [{ price: 101.1 }, { price: 100.5 }]), 0.15)
    assert.equal(calcOrderbookSpread([], [{ price: 100 }]), null)
    assert.equal(guessNewsSentiment('业绩超预期获机构upgrade'), 'bull')
    assert.equal(guessNewsSentiment('指引下调引发大跌'), 'bear')
    assert.equal(guessNewsSentiment('例行股东大会公告'), 'neutral')
  })

  it('computes 52-week position and sparkline path safely', () => {
    assert.equal(calc52WeekPosition({ price: 150, low52: 100, high52: 200 }), 50)
    assert.equal(calc52WeekPosition({ price: 250, low52: 100, high52: 200 }), 100)
    assert.equal(calc52WeekPosition({ price: 100, low52: 0, high52: 0 }), 50)
    assert.equal(renderSparklinePath([10]), '')
    const path = renderSparklinePath([10, 15, 20])
    assert.ok(path.includes('M 0.0') && path.includes('L 60.0'))
  })
})

describe('terminal quoteUtils watchlist & quote math', () => {
  it('computes quote math and maps watch rows + broker snapshot', () => {
    const s = mapWatchRow({
      symbol: 'NVDA',
      name: '英伟达',
      market: 'US',
      last: 120,
      changeRate: 20,
      groups: ['AI', '核心'],
      analysis: { confidence: 88, recommendation: '买入', summary: '强劲' }
    })
    assert.equal(s.price, 120)
    assert.equal(Math.round(s.prevClose), 100)
    assert.equal(Math.round(s.change), 20)
    assert.equal(s.aiScore, 88)
    assert.equal(s.aiVerdict, '买入')

    applyBrokerSnapshot(s, {
      last: 125,
      prevClose: 100,
      peTtm: 45.123,
      marketCap: 3e12,
      capital: { in: { large: 500000 }, out: { large: 200000 }, net: 300000 }
    })
    assert.equal(s.price, 125)
    assert.equal(s.changeRate, 25)
    assert.equal(s.peTTM, '45.12')
    assert.equal(s.marketCap, '3.00万亿')
    assert.equal(s.capitalFlow._live, true)
    assert.equal(s.capitalFlow.netInflow, 30)

    applyQuoteMath(s, { last: 130, prevClose: 100 })
    assert.equal(s.price, 130)
    assert.equal(s.change, 30)
    assert.equal(Number(s.changeRate.toFixed(2)), 30)
  })

  it('collects groups, computes stats, filters and sorts watchlist', () => {
    const stocks = [
      { symbol: 'AAPL', name: '苹果', groups: ['科技'], changeRate: 2.5, price: 220, turnover: 1000 },
      { symbol: 'TSLA', name: '特斯拉', groups: ['汽车'], changeRate: -1.5, price: 250, turnover: 2000 },
      { symbol: 'MSFT', name: '微软', groups: ['科技'], changeRate: 0, price: 420, turnover: 1500 }
    ]
    assert.deepEqual(collectWatchGroupNames(stocks), ['全部', '科技', '汽车'])
    const stats = computeWatchStats(stocks)
    assert.equal(stats.up, 1)
    assert.equal(stats.down, 1)
    assert.equal(stats.flat, 1)

    const tech = filterWatchStocks(stocks, '科技', 'ms')
    assert.equal(tech.length, 1)
    assert.equal(tech[0].symbol, 'MSFT')

    const sorted = sortWatchStocks(stocks, 'price', 'desc')
    assert.equal(sorted[0].symbol, 'MSFT')
  })
})

describe('terminal quoteUtils klines, book, account and indices', () => {
  it('normalizes klines, intraday bars and applies them to quote', () => {
    assert.equal(klineRangeFor('m5'), '-5d')
    assert.equal(isMinutePeriod('intraday'), true)
    assert.equal(isMinutePeriod('daily'), false)

    const bars = [
      { time: '2026-08-01 09:30', open: 100, high: 102, low: 99, close: 101, volume: 1000 },
      { time: '2026-08-01 09:31', open: 101, high: 104, low: 100, close: 103, volume: 2000 }
    ]
    const klines = liveKlinesFromBars(bars)
    assert.equal(klines.length, 2)
    const intra = liveIntradayFromBars(bars, 'minute')
    assert.equal(intra.length, 2)
    assert.equal(intra[1].avgPrice, 102)

    const s = blankStock({ symbol: 'AAPL', market: 'US' })
    s.liveBarsKind = 'minute'
    s.prevClose = 100
    applyBarsToQuote(s, bars)
    assert.equal(s.price, 103)
    assert.equal(s.high, 104)
    assert.equal(s.volume, 3000)
    assert.deepEqual(s.sparkline, [101, 103])
  })

  it('normalizes orderbook, trades, account balance, broker orders/positions and indices', () => {
    const asks = normalizeBook([{ price: 101, volume: 50 }, { price: 102, volume: 100 }], 'ask')
    assert.equal(asks[0].level, '卖2')
    assert.equal(asks[0].price, 102)
    assert.equal(asks[0].percent, 100)

    const bids = normalizeBook([{ price: 99, volume: 40 }, { price: 100, volume: 80 }], 'bid')
    assert.equal(bids[0].level, '买1')
    assert.equal(bids[0].price, 100)

    const trades = normalizeTrades([{ time: '2026-08-01 10:00:01', price: 100.5, qty: 20, side: 'SELL' }])
    assert.equal(trades[0].side, 'sell')
    assert.equal(trades[0].volume, 20)

    const bal = extractAccountBalance({
      configured: true,
      balances: [{ currency: 'HKD', availableCash: 100 }, { currency: 'USD', availableCash: 5000 }]
    })
    assert.deepEqual(bal, { configured: true, cash: 5000, currency: 'USD' })

    const positions = mapBrokerPositions(
      [{ symbol: 'AAPL.US', costPrice: 200, quantity: 10 }],
      [{ symbol: 'AAPL', price: 220 }]
    )
    assert.equal(positions[0].pnl, 200)
    assert.equal(positions[0].pnlRate, '10.00')

    const orders = mapBrokerOrders([{ orderId: 'o1', symbol: 'AAPL.US', side: 'sell', qty: 5, price: 225, open: true }])
    assert.equal(orders[0].side, 'SELL')
    assert.equal(orders[0].open, true)

    const merged = mergeMarketIndices(
      [{ symbol: 'SPX', name: '标普', price: 5800, change: 10, changeRate: 0.2, market: 'US' }],
      { items: [{ symbol: 'HSI', name: '恒生', last: 20000, change: 100, changePct: 0.5, market: 'HK' }] }
    )
    assert.equal(merged.length, 2)
    assert.equal(merged[0].symbol, 'SPX')
    assert.equal(merged[1].symbol, 'HSI')

    assert.equal(lastBarIsRecent('2026-08-01', Date.parse('2026-08-02T12:00:00')), true)
    assert.equal(lastBarIsRecent('2026-08-01', Date.parse('2026-08-10T12:00:00')), false)
  })
})
