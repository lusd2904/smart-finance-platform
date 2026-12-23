/**
 * K 线技术指标纯函数计算引擎（MA / EMA / BOLL / MACD / RSI / KDJ / VOLMA）。
 * 抽离自 kline/index.vue，供专业 K 线页、交易终端图表与移动端 H5 图表统一复用。
 */

export function calcIndicators(list) {
  const rows = Array.isArray(list) ? list : []
  const n = rows.length
  const close = rows.map((d) => Number(d.close))
  const high = rows.map((d) => Number(d.high))
  const low = rows.map((d) => Number(d.low))
  const vol = rows.map((d) => Number(d.volume) || 0)

  const round4 = (v) => (v == null || !Number.isFinite(v) ? null : Math.round(v * 10000) / 10000)

  const sma = (arr, p) => {
    const out = new Array(n).fill(null)
    let sum = 0
    for (let i = 0; i < n; i++) {
      sum += arr[i]
      if (i >= p) sum -= arr[i - p]
      if (i >= p - 1) out[i] = round4(sum / p)
    }
    return out
  }

  const emaRaw = (arr, p) => {
    const out = new Array(n).fill(null)
    const k = 2 / (p + 1)
    let prev = null
    for (let i = 0; i < n; i++) {
      prev = prev == null ? arr[i] : arr[i] * k + prev * (1 - k)
      out[i] = prev
    }
    return out
  }

  const ma = {}
  ;[5, 10, 20, 30, 60].forEach((p) => {
    ma['ma' + p] = sma(close, p)
  })

  const e12 = emaRaw(close, 12)
  const e26 = emaRaw(close, 26)
  const dif = e12.map((v, i) => v - e26[i])
  const dea = emaRaw(dif, 9)
  const macd = {
    macd: dif.map(round4),
    signal: dea.map(round4),
    hist: dif.map((v, i) => round4(v - dea[i]))
  }

  const mid = sma(close, 20)
  const boll = {
    mid,
    upper: new Array(n).fill(null),
    lower: new Array(n).fill(null)
  }
  for (let i = 19; i < n; i++) {
    let s2 = 0
    for (let j = i - 19; j <= i; j++) {
      s2 += (close[j] - mid[i]) ** 2
    }
    const sd = Math.sqrt(s2 / 20)
    boll.upper[i] = round4(mid[i] + 2 * sd)
    boll.lower[i] = round4(mid[i] - 2 * sd)
  }

  const rsiOf = (p) => {
    const out = new Array(n).fill(null)
    let ag = 0
    let al = 0
    for (let i = 1; i < n; i++) {
      const ch = close[i] - close[i - 1]
      const g = Math.max(ch, 0)
      const l = Math.max(-ch, 0)
      if (i <= p) {
        ag += g / p
        al += l / p
      } else {
        ag = (ag * (p - 1) + g) / p
        al = (al * (p - 1) + l) / p
      }
      if (i >= p) {
        out[i] = round4(al === 0 ? 100 : 100 - 100 / (1 + ag / al))
      }
    }
    return out
  }

  const kdj = {
    k: new Array(n).fill(null),
    d: new Array(n).fill(null),
    j: new Array(n).fill(null)
  }
  let K = 50
  let D = 50
  for (let i = 0; i < n; i++) {
    const s0 = Math.max(0, i - 8)
    const hh = Math.max(...high.slice(s0, i + 1))
    const ll = Math.min(...low.slice(s0, i + 1))
    const rsv = hh === ll ? 50 : ((close[i] - ll) / (hh - ll)) * 100
    K = (2 * K + rsv) / 3
    D = (2 * D + K) / 3
    if (i >= 8) {
      kdj.k[i] = round4(K)
      kdj.d[i] = round4(D)
      kdj.j[i] = round4(3 * K - 2 * D)
    }
  }

  return {
    ma,
    ema: { ema12: e12.map(round4), ema26: e26.map(round4) },
    boll,
    macd,
    rsi: { rsi6: rsiOf(6), rsi12: rsiOf(12), rsi24: rsiOf(24) },
    kdj,
    volMa: { volMa5: sma(vol, 5), volMa10: sma(vol, 10) }
  }
}
