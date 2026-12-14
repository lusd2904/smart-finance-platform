import test from 'node:test'
import assert from 'node:assert/strict'
import { buildRankingCsv, filterRankingRows, normalizePickHistory } from './rankingHelper.js'

test('filters ranking rows by code/name and recommendation remark', () => {
  const rows = [{ symbol: 'AAPL', name: 'Apple', flag: '买入' }, { symbol: '0700.HK', name: 'Tencent', recommendation: '关注' }]
  assert.deepEqual(filterRankingRows(rows, 'apple').map((row) => row.symbol), ['AAPL'])
  assert.deepEqual(filterRankingRows(rows, '', 'watch').map((row) => row.symbol), ['0700.HK'])
})

test('normalizes backend history and falls back to the row dates', () => {
  assert.equal(normalizePickHistory({ pickHistory: [{ date: '2026-12-01', rating: '买入' }] })[0].tradeDate, '2026-12-01')
  const fallback = normalizePickHistory({ firstTradeDate: '2026-11-01', lastTradeDate: '2026-11-12' })[0]
  assert.equal(fallback.firstTradeDate, '2026-11-01')
  assert.equal(fallback.lastTradeDate, '2026-11-12')
})

test('writes BOM CSV with quoting and formula injection protection', () => {
  const csv = buildRankingCsv([{ symbol: '=1+1', name: 'A, "B"' }])
  assert.ok(csv.startsWith('﻿'))
  assert.ok(csv.includes("'=1+1"))
  assert.match(csv, /"A, ""B"""/)
})

test('escapes every formula trigger while retaining RFC 4180 newlines and empty values', () => {
  for (const prefix of ['=', '+', '-', '@', String.fromCharCode(9), String.fromCharCode(13)]) {
    assert.ok(buildRankingCsv([{ symbol: prefix + 'value' }]).includes("'" + prefix + 'value'))
  }
  const multiline = ['first', 'second'].join(String.fromCharCode(13, 10))
  assert.ok(buildRankingCsv([{ name: multiline }]).includes('"' + multiline + '"'))
  const paddedFormula = buildRankingCsv([{ symbol: '  =cmd()', tradeDate: '2026-11-12', recommendation: '买入' }])
  assert.ok(paddedFormula.includes("'  =cmd()"))
  assert.ok(paddedFormula.includes('2026-11-12'))
  assert.ok(paddedFormula.includes(',"1",'))
  assert.deepEqual(filterRankingRows(null), [])
  assert.equal(normalizePickHistory(null)[0].tradeDate, '--')
})
