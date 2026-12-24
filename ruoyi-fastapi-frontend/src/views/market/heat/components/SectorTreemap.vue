<template>
  <div class="tm-wrap">
    <!-- 工具栏（紧凑一行）：下钻路径 · 层级勾选 · 面积口径 · 视图 -->
    <div class="tm-bar">
      <div class="tm-crumb">
        <span class="crumb" :class="{ link: path.length }" @click="goPath(0)">全部</span>
        <template v-for="(p, i) in path" :key="p">
          <span class="sep">/</span>
          <span class="crumb" :class="{ link: i < path.length - 1 }" @click="goPath(i + 1)">{{ p }}</span>
        </template>
        <span v-if="curNode" class="mono" :class="clsOf(curNode.chg)">&nbsp;{{ fmtPct(curNode.chg) }}</span>
      </div>
      <div class="tm-right">
        <el-checkbox v-model="showSector" size="small" :disabled="unit === 'industry' && !showSub" @change="render">行业</el-checkbox>
        <el-checkbox v-model="showSub" size="small" :disabled="unit === 'industry' && !showSector" @change="render">子行业</el-checkbox>
        <el-select v-model="sizeBy" size="small" class="tm-sel" @change="render">
          <el-option label="按市值" value="cap" />
          <el-option label="按成交额" value="turn" />
        </el-select>
        <span class="tm-views">
          <el-tooltip content="热力图" placement="top"><el-icon :class="{ on: view === 'map' }" @click="setView('map')"><Grid /></el-icon></el-tooltip>
          <el-tooltip content="列表（全部）" placement="top"><el-icon :class="{ on: view === 'list' }" @click="setView('list')"><List /></el-icon></el-tooltip>
        </span>
      </div>
    </div>

    <div class="tm-body" v-loading="loading">
      <div v-show="view === 'map' && hasData" ref="chartRef" class="tm-chart"></div>
      <div v-if="view === 'list' && hasData" class="tm-list">
        <div class="tl-head"><span>名称</span><span>涨跌幅</span><span>{{ sizeBy === 'cap' ? '市值' : '成交额' }}</span><span>涨/跌</span></div>
        <div v-for="r in listRows" :key="r.key" class="tl-row" @click="onPick(r)">
          <span class="tl-name">{{ r.name }}<small v-if="r.sub" class="muted"> {{ r.sub }}</small></span>
          <span class="mono" :class="clsOf(r.chg)">{{ fmtPct(r.chg) }}</span>
          <span class="mono">{{ fmtAmt(r.size) }}</span>
          <span class="mono muted">{{ r.up != null ? r.up + '/' + r.down : '—' }}</span>
        </div>
      </div>
      <el-empty v-if="!loading && !hasData" :image-size="56" description="暂无行业热力数据，下一次快照后生成" />
    </div>

    <!-- 图例 + 覆盖说明 -->
    <div class="tm-foot">
      <span class="tm-note" v-if="data && data.covered" :title="data.source + ' · ' + data.covered + ' 只 · 市值覆盖 ' + (data.capCoveragePct || 0).toFixed(0) + '%'">
        {{ data.covered }} 只 · 覆盖 {{ (data.capCoveragePct || 0).toFixed(0) }}%
      </span>
      <div class="legend">
        <span v-for="s in legendSteps" :key="s" class="lg" :style="{ background: colorOf(s) }">{{ s > 0 ? '+' : '' }}{{ s }}%</span>
      </div>
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import echarts from '@/utils/echarts'
import { escapeHtml } from '@/utils/validate'
import { getHeatSnapshotTreemap } from '@/api/market/heatSnapshot'

const props = defineProps({
  market: { type: String, default: 'CN' },
  tradeDate: { type: String, default: '' },
  unit: { type: String, default: 'industry' },
  refreshKey: { type: [String, Number], default: '' }
})
const emit = defineEmits(['update:unit', 'stock'])

const PREF_KEY = 'sfp.heat.treemap.v2'
const pref = (() => { try { return JSON.parse(localStorage.getItem(PREF_KEY) || '{}') || {} } catch (_e) { return {} } })()
const unit = computed(() => props.unit || 'industry')
const sizeBy = ref(pref.sizeBy || 'cap')
const showSector = ref(pref.showSector !== false)
const showSub = ref(pref.showSub === true) // 面板较小，默认只看一级行业
const view = ref(pref.view || 'map')
const path = ref([])
const data = ref(null)
const loading = ref(false)
const chartRef = ref(null)
let chart = null
let ro = null
let reqSeq = 0
let loadedKey = ''
let loadedBaseKey = ''
let loadedSnapTime = ''
let inflightKey = ''
let inflightPromise = null

function savePref() {
  try { localStorage.setItem(PREF_KEY, JSON.stringify({ unit: unit.value, sizeBy: sizeBy.value, showSector: showSector.value, showSub: showSub.value, view: view.value })) } catch (_e) { /* ignore */ }
}

// ---------- 格式化 / 配色（红涨绿跌，-3%..+3% 连续色阶） ----------
function fmtPct(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n)) return '—'
  return `${n > 0 ? '+' : ''}${n.toFixed(2)}%`
}
function fmtAmt(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n) || n === 0) return '—'
  const a = Math.abs(n)
  if (a >= 1e12) return (n / 1e12).toFixed(2) + '万亿'
  if (a >= 1e8) return (n / 1e8).toFixed(a >= 1e10 ? 0 : 2) + '亿'
  if (a >= 1e4) return (n / 1e4).toFixed(0) + '万'
  return n.toFixed(0)
}
function clsOf(v) {
  const n = Number(v)
  if (v == null || !Number.isFinite(n) || n === 0) return 'flat'
  return n > 0 ? 'up' : 'down'
}
// 富途风格：浅色底，小涨粉红→大涨深红，小跌薄荷绿→大跌深绿，平盘灰
const FLAT = 'rgb(163,169,180)'
const UP = [[246, 132, 150], [214, 26, 54]]
const DOWN = [[86, 214, 168], [6, 150, 92]]
function colorOf(c) {
  const n = Number(c) || 0
  if (Math.abs(n) < 0.005) return FLAT
  const t = Math.min(1, Math.abs(n) / 3)
  const [a, b] = n > 0 ? UP : DOWN
  return `rgb(${a.map((v, i) => Math.round(v + (b[i] - v) * t)).join(',')})`
}
function cssVar(name, fb) {
  try { return getComputedStyle(document.documentElement).getPropertyValue(name).trim() || fb } catch (_e) { return fb }
}
const legendSteps = [-3, -2, -1, 0, 1, 2, 3]

// ---------- 数据 ----------
const sectors = computed(() => (data.value && data.value.sectors) || [])
const hasData = computed(() => sectors.value.length > 0)
const sizeOf = o => (sizeBy.value === 'cap' ? (o.cap || o.m || 0) : (o.turn || o.t || 0))

const curNode = computed(() => {
  if (!path.value.length) return null
  const sec = sectors.value.find(s => s.name === path.value[0])
  if (!sec || path.value.length === 1) return sec || null
  return (sec.subs || []).find(b => b.name === path.value[1]) || null
})

function currentBaseKey() {
  return `${props.market}|${props.tradeDate || ''}`
}

async function load(force = false) {
  const baseKey = currentBaseKey()
  const snapKey = String(props.refreshKey || '')
  const fullKey = `${baseKey}|${snapKey}`

  if (!force) {
    if (inflightPromise && inflightKey === baseKey) {
      return inflightPromise
    }
    if (loadedKey && loadedKey === fullKey) {
      return
    }
    if (loadedBaseKey === baseKey && snapKey && loadedSnapTime && loadedSnapTime === snapKey) {
      loadedKey = fullKey
      return
    }
    if (loadedBaseKey === baseKey && !snapKey && data.value) {
      return
    }
  }

  const seq = ++reqSeq
  loading.value = true
  inflightKey = baseKey
  const task = (async () => {
    try {
      const res = await getHeatSnapshotTreemap({ market: props.market, tradeDate: props.tradeDate || undefined })
      if (seq !== reqSeq) return
      data.value = res.data || null
      loadedBaseKey = baseKey
      loadedSnapTime = String(data.value?.snapTime || snapKey)
      loadedKey = `${baseKey}|${loadedSnapTime || snapKey}`
    } catch (_e) {
      if (seq !== reqSeq) return
      data.value = null
      loadedKey = ''
      loadedBaseKey = ''
      loadedSnapTime = ''
    } finally {
      if (inflightPromise === task) {
        inflightPromise = null
        inflightKey = ''
      }
      if (seq === reqSeq) loading.value = false
    }
    if (seq !== reqSeq) return
    // 下钻路径在新数据中不存在时回到顶层
    if (path.value.length && !curNode.value) path.value = []
    await nextTick()
    render()
  })()
  inflightPromise = task
  return task
}

function stockLeaf(st, sec, sub) {
  return { kind: 'stock', name: st.n || st.s, symbol: st.s, chg: st.c, cap: st.m, turn: st.t, sec, sub, limit: st.l }
}
function nodeOf(n, kind, sec) {
  return { kind, name: n.name, chg: n.chg, cap: n.cap, turn: n.turn, n: n.n, up: n.up, down: n.down, more: n.more, sec: sec || n.name, sub: kind === 'sub' ? n.name : undefined, raw: n }
}

// 当前层级的完整树（group 节点带 children；叶子 kind=sector|sub|stock）——列表视图用
const fullTree = computed(() => {
  const secs = sectors.value
  const [ps, pb] = path.value
  const stocksOfSub = (sec, b) => (b.stocks || []).map(st => stockLeaf(st, sec, b.name))
  if (pb) {
    const sec = secs.find(s => s.name === ps)
    const b = sec && (sec.subs || []).find(x => x.name === pb)
    return b ? stocksOfSub(ps, b) : []
  }
  if (ps) {
    const sec = secs.find(s => s.name === ps)
    if (!sec) return []
    const subs = sec.subs || []
    if (unit.value === 'industry') {
      if (subs.length === 1) return stocksOfSub(sec.name, subs[0])
      return subs.map(b => nodeOf(b, 'sub', sec.name))
    }
    if (showSub.value && subs.length > 1) return subs.map(b => ({ ...nodeOf(b, 'sub', sec.name), children: stocksOfSub(sec.name, b) }))
    return subs.flatMap(b => stocksOfSub(sec.name, b))
  }
  if (unit.value === 'industry') {
    if (showSector.value && showSub.value) return secs.map(s => ({ ...nodeOf(s, 'sector'), children: (s.subs || []).map(b => nodeOf(b, 'sub', s.name)) }))
    if (showSector.value) return secs.map(s => nodeOf(s, 'sector'))
    return secs.flatMap(s => (s.subs || []).map(b => nodeOf(b, 'sub', s.name)))
  }
  // 个股视图
  const subGroup = (s, b) => ({ ...nodeOf(b, 'sub', s.name), children: stocksOfSub(s.name, b) })
  if (showSector.value && showSub.value) return secs.map(s => ({ ...nodeOf(s, 'sector'), children: (s.subs || []).map(b => subGroup(s, b)) }))
  if (showSector.value) return secs.map(s => ({ ...nodeOf(s, 'sector'), children: (s.subs || []).flatMap(b => stocksOfSub(s.name, b)) }))
  if (showSub.value) return secs.flatMap(s => (s.subs || []).map(b => subGroup(s, b)))
  return secs.flatMap(s => (s.subs || []).flatMap(b => stocksOfSub(s.name, b)))
})

// ---------- 精简：只画主要色块，其余合并为「其他」 ----------
const chartArea = ref(80000)
const isNarrow = computed(() => chartArea.value < 200000) // 面板约 370×210，属于「小图」
function aggOther(dropped, parent, picked, label) {
  // 优先用父节点总量减去已画部分（保证父块面积不变，涨跌幅为剩余部分市值加权）
  const sum = (arr, f) => arr.reduce((a, x) => a + (Number(f(x)) || 0), 0)
  const capOf = o => o.cap || 0
  const turnOf = o => o.turn || 0
  let cap, turn, chg
  if (parent && parent.cap) {
    cap = parent.cap - sum(picked, capOf)
    turn = Math.max(0, (parent.turn || 0) - sum(picked, turnOf))
    const w = parent.cap * (Number(parent.chg) || 0) - sum(picked, x => capOf(x) * (Number(x.chg) || 0))
    chg = cap > 0 ? w / cap : 0
    if (cap < parent.cap * 0.005) return null
    if (dropped.length && cap < parent.cap * 0.05) { // 剩余太小时差分不稳定，改用被合并节点直接加权
      const dc = sum(dropped, capOf)
      if (dc > 0) chg = sum(dropped, x => capOf(x) * (Number(x.chg) || 0)) / dc
    }
    chg = Math.max(-30, Math.min(30, chg))
  } else {
    if (!dropped.length) return null
    cap = sum(dropped, capOf); turn = sum(dropped, turnOf)
    chg = cap > 0 ? sum(dropped, x => capOf(x) * (Number(x.chg) || 0)) / cap : 0
  }
  const cnt = dropped.length
  const memberN = sum(dropped, x => (x.kind === 'stock' ? 1 : x.n))
  return {
    kind: 'other', name: '其他', chg, cap, turn,
    n: parent && parent.n != null ? Math.max(0, parent.n - sum(picked, x => (x.kind === 'stock' ? 1 : x.n))) : memberN,
    members: dropped.slice(0, 12).map(x => x.name), more: Math.max(0, cnt - 12), label
  }
}
const MIN_SHARE = 0.03
const OTHER_CAP = 0.12 // 「其他」显示面积上限（占整张图），真实占比写在提示框里
// nodes 按当前面积口径取前 max 个（且累计占比 ≤ cum），其余并入「其他」
function prune(nodes, parent, max, cum, label) {
  const arr = nodes.filter(n => sizeOf(n) > 0).sort((a, b) => sizeOf(b) - sizeOf(a))
  const tot = parent ? Math.max(sizeOf(parent), arr.reduce((a, n) => a + sizeOf(n), 0)) : arr.reduce((a, n) => a + sizeOf(n), 0)
  const picked = []
  let acc = 0
  for (const n of arr) {
    if (picked.length >= max) break
    if (cum && picked.length >= 3 && acc / (tot || 1) >= cum) break
    if (picked.length >= 3 && sizeOf(n) / (tot || 1) < MIN_SHARE) break // 太小的块并入「其他」，避免一堆细条
    picked.push(n); acc += sizeOf(n)
  }
  const dropped = arr.slice(picked.length)
  const o = aggOther(dropped, parent, picked, label)
  if (o) {
    o.cnt = dropped.length
    const real = sizeOf(o)
    const shown = picked.reduce((a, n) => a + sizeOf(n), 0)
    o.realShare = real / ((shown + real) || 1)
    o.dispSize = Math.min(real, (shown * OTHER_CAP) / (1 - OTHER_CAP))
  }
  return o && sizeOf(o) > 0 ? [...picked, o] : picked // 「其他」固定放最后（右下角）
}
function pruneTree(nodes, parent, lim) {
  const [max, cum, label] = lim[0]
  const out = prune(nodes, parent, max, cum, label).map(n => (n.children && lim.length > 1 ? { ...n, children: pruneTree(n.children, n, lim.slice(1)) } : n.children ? { ...n, children: undefined } : n))
  // 子层压缩后按实际显示面积重算「其他」上限
  const o = out[out.length - 1]
  if (o && o.kind === 'other') {
    const shown = out.slice(0, -1).reduce((a, n) => a + sizeTree(n), 0)
    o.dispSize = Math.min(sizeOf(o), (shown * OTHER_CAP) / (1 - OTHER_CAP))
  }
  return out
}
const tree = computed(() => {
  const nodes = fullTree.value
  const nw = isNarrow.value
  const [ps, pb] = path.value
  const parent = curNode.value ? nodeOf(curNode.value, pb ? 'sub' : 'sector', ps) : null
  const grouped = nodes.some(n => n.children)
  let lim
  // [最多个数, 累计占比上限, 「其他」说明]；顶层约 10–12 个主要行业，下钻约 15 个
  if (pb) lim = [[15, 0, '只']]
  else if (ps) lim = grouped ? [[6, 0, '个子行业'], [nw ? 3 : 4, 0, '只']] : [[15, 0, unit.value === 'stock' ? '只' : '个子行业']]
  else if (unit.value === 'industry') lim = grouped ? [[12, 0, '个行业'], [nw ? 3 : 4, 0, '个子行业']] : [[12, 0, showSector.value ? '个行业' : '个子行业']]
  else {
    const deep = depthOf(nodes)
    if (deep >= 3) lim = [[nw ? 8 : 10, 0, '个行业'], [2, 0, '个子行业'], [nw ? 2 : 3, 0, '只']]
    else if (grouped) lim = [[nw ? 10 : 12, 0, showSector.value ? '个行业' : '个子行业'], [nw ? 3 : 5, 0, '只']]
    else lim = [[nw ? 15 : 30, 0, '只']]
  }
  return pruneTree(nodes, parent, lim)
})

const listRows = computed(() => {
  const out = []
  const walk = arr => arr.forEach(n => (n.children ? walk(n.children) : out.push(n)))
  walk(fullTree.value)
  return out
    .map((n, i) => ({ ...n, key: n.kind + (n.symbol || n.sec + '/' + n.name) + i, size: sizeOf(n), sub: n.kind === 'stock' ? n.symbol : n.kind === 'sub' && !path.value.length ? n.sec : '' }))
    .sort((a, b) => (b.chg || 0) - (a.chg || 0))
})

// ---------- ECharts treemap ----------
// 叶子文字：按块的实际宽高决定字号，放不下名字就不显示文字（lay 为首轮布局得到的 id→{w,h}）
function textLen(str) { return [...str].reduce((w, ch) => w + ((ch.codePointAt(0) || 0) <= 0xff ? 0.58 : 1), 0) }
function leafLabel(n, w, h) {
  const isOther = n.kind === 'other'
  const name = isOther ? (n.label === '只' ? (n.n ? `其他 ${n.n}只` : '其他') : n.cnt ? `其他 ${n.cnt}个` : '其他') : n.name
  const pct = fmtPct(n.chg)
  const fc = isOther ? '#606266' : '#fff'
  // 预留 padding(3,4) + 间隙/描边余量
  const iw = w - 12
  const ih = h - 11
  const B = 1.12 // 粗体略宽
  const nl = Math.max(1.5, textLen(name)) * B
  const pl = textLen(pct) * 1.08
  const cap = Math.min(24, Math.sqrt(w * h) / 4.6)
  // 长名称拆两行（窄高块）
  const chars = [...name]
  const sp = name.indexOf(' ')
  const half = sp > 0 ? [name.slice(0, sp), name.slice(sp + 1)] : [chars.slice(0, Math.ceil(chars.length / 2)).join(''), chars.slice(Math.ceil(chars.length / 2)).join('')]
  const hl = Math.max(textLen(half[0]), textLen(half[1]), 1) * B
  const F = x => Math.floor(Math.min(cap, x))
  const pfOf = fs => Math.floor(Math.min(fs - 2, iw / pl))
  const cands = [
    () => { const fs = F(Math.min(iw / nl, (ih - 7) / 1.9)); const pf = pfOf(fs); return fs >= 11 && pf >= 10 && fs + pf + 7 <= ih ? [fs, pf, `{n|${name}}\n{p|${pct}}`] : null },
    () => { const fs = F(Math.min(iw / (nl + pl * 0.85 + 0.4), ih - 4)); return fs >= 11 ? [fs, Math.max(10, fs - 2), `{n|${name}} {p|${pct}}`] : null },
    () => { if (chars.length < 3) return null; const fs = F(Math.min(iw / hl, (ih - 10) / 2.9)); const pf = pfOf(fs); return fs >= 11 && pf >= 10 && 2 * fs + pf + 11 <= ih ? [fs, pf, `{n|${half[0]}}\n{n|${half[1]}}\n{p|${pct}}`] : null },
    () => { const fs = F(Math.min(iw / nl, ih - 4)); return fs >= 11 ? [fs, 10, `{n|${name}}`] : null },
    () => { if (chars.length < 3) return null; const fs = F(Math.min(iw / hl, (ih - 4) / 2.1)); return fs >= 11 ? [fs, 10, `{n|${half[0]}}\n{n|${half[1]}}`] : null },
    // 小块：只显示名称前两个字（完整信息看提示框）
    () => { if (isOther || chars.length < 2) return null; const fs = F(Math.min(iw / (2 * B), ih - 3)); return fs >= 10 ? [fs, 10, `{n|${chars.slice(0, 2).join('')}}`] : null }
  ]
  let r = null
  for (const c of cands) { r = c(); if (r) break }
  const [fs, pf, fmt] = r || [11, 10, '']
  return {
    fontSize: fs,
    formatter: fmt,
    rich: { n: { fontSize: fs, color: fc, fontWeight: 600, lineHeight: fs + 4 }, p: { fontSize: pf, color: isOther ? '#606266' : 'rgba(255,255,255,.92)', lineHeight: pf + 3 } }
  }
}
function toSeriesData(nodes, lay, prefix = '') {
  const out = []
  nodes.forEach(n => {
    const v = sizeTree(n)
    if (!(v > 0)) return
    const id = prefix + '/' + n.kind + ':' + (n.symbol || n.name)
    const L = lay && lay.get(id)
    const item = { id, name: n.name, value: v, info: n }
    if (n.children) {
      item.children = toSeriesData(n.children, lay, id)
      const showHead = !L || (L.w >= 64 && L.h >= 56)
      item.upperLabel = showHead
        ? { show: true, formatter: `{n|${n.name}} {${n.chg > 0 ? 'u' : n.chg < 0 ? 'd' : 'f'}|${fmtPct(n.chg)}}` }
        : { show: false }
    } else {
      item.itemStyle = { color: n.kind === 'other' ? 'rgb(214,218,225)' : colorOf(n.chg) }
      item.label = L ? leafLabel(n, L.w, L.h) : { formatter: '' }
    }
    out.push(item)
  })
  return out
}
function layoutOf() {
  const lay = new Map()
  try {
    const data = chart.getModel().getSeriesByIndex(0).getData()
    data.tree.root.eachNode(node => {
      const l = node.getLayout && node.getLayout()
      const m = node.getModel && node.getModel()
      const id = m && m.option && m.option.id
      if (l && id) lay.set(id, { w: l.width, h: l.height })
    })
  } catch (_e) { /* ignore */ }
  return lay
}
function sizeTree(n) { return n.children ? n.children.reduce((a, k) => a + sizeTree(k), 0) : n.dispSize != null ? n.dispSize : sizeOf(n) }
function depthOf(nodes) {
  let d = 1
  for (const n of nodes) if (n.children) d = Math.max(d, 1 + depthOf(n.children))
  return d
}
function tipOf(p) {
  const n = p.data && p.data.info
  if (!n) return ''
  const lines = [`<b>${escapeHtml(n.name)}</b>${n.kind === 'stock' ? ' <span style="opacity:.7">' + escapeHtml(n.symbol) + '</span>' : ''}`]
  lines.push(`涨跌幅 <b style="color:${colorOf(n.chg)}">${escapeHtml(fmtPct(n.chg))}</b>${n.kind !== 'stock' ? '（市值加权）' : ''}`)
  lines.push(`市值 ${escapeHtml(fmtAmt(n.cap))} · 成交额 ${escapeHtml(fmtAmt(n.turn))}`)
  if (n.kind !== 'stock' && n.n != null && n.up != null) lines.push(`${n.n} 只 · 上涨 ${n.up} / 下跌 ${n.down}`)
  if (n.kind === 'sub' && !path.value.length) lines.push(`所属：${escapeHtml(n.sec)}`)
  if (n.kind === 'other') {
    if (n.n) lines.push(`${n.n} 只`)
    if (n.realShare != null) lines.push(`真实占比 <b>${(n.realShare * 100).toFixed(1)}%</b>（按${sizeBy.value === 'cap' ? '市值' : '成交额'}；图中面积已压缩显示）`)
    lines[1] = `涨跌幅 <b>${escapeHtml(fmtPct(n.chg))}</b>（合并部分市值加权）`
    if (n.members && n.members.length) lines.push(`<span style="opacity:.8">含 ${n.members.map(escapeHtml).join('、')}${n.more ? ' 等' : ''}</span>`)
    else lines.push(`<span style="opacity:.8">其余较小的${escapeHtml(n.label || '成分')}合并显示</span>`)
    lines.push('<span style="opacity:.7">切到列表视图可查看全部</span>')
    return lines.join('<br/>')
  }
  lines.push(`<span style="opacity:.7">${n.kind === 'stock' ? '点击查看详情' : '点击下钻'}</span>`)
  return lines.join('<br/>')
}
function render() {
  savePref()
  if (view.value !== 'map' || !chartRef.value || !hasData.value) return
  if (!chart) {
    chart = echarts.init(chartRef.value)
    chart.on('click', p => p.data && p.data.info && onPick(p.data.info))
  }
  chartArea.value = (chartRef.value.clientWidth || 370) * (chartRef.value.clientHeight || 210)
  const nodes = tree.value
  const depth = depthOf(nodes)
  const bg = cssVar('--el-bg-color', '#fff')
  const fg = cssVar('--el-text-color-primary', '#303133')
  const rich = { n: { color: fg, fontWeight: 700 }, u: { color: '#e0243c', fontWeight: 600 }, d: { color: '#079a5e', fontWeight: 600 }, f: { color: '#909399' } }
  const groupLevel = { itemStyle: { borderWidth: 0, gapWidth: 2, borderColor: bg, color: bg }, upperLabel: { show: true, height: 22, fontSize: 13, overflow: 'truncate', rich } }
  const levels = [{ itemStyle: { borderWidth: 0, gapWidth: 6, color: bg }, upperLabel: { show: false } }]
  for (let i = 1; i < depth; i++) {
    levels.push(i === 1 ? groupLevel : { itemStyle: { borderWidth: 0, gapWidth: 1, borderColor: bg, color: bg }, upperLabel: { show: true, height: 17, fontSize: 11, overflow: 'truncate', rich: { ...rich, n: { color: fg, fontWeight: 400 } } } })
  }
  levels.push({ itemStyle: { borderWidth: 1, borderColor: bg, gapWidth: 0 } })
  const opt = data => ({
    tooltip: { confine: true, formatter: tipOf },
    series: [{
      type: 'treemap', left: 0, top: 0, right: 0, bottom: 0, roam: false, nodeClick: false, breadcrumb: { show: false },
      animationDurationUpdate: 300, sort: false, visibleMin: 64, childrenVisibleMin: 24, squareRatio: 0.5 * (1 + Math.sqrt(5)),
      label: { show: true, position: 'insideTopLeft', padding: [3, 4], overflow: 'truncate', lineOverflow: 'truncate', color: '#fff' },
      upperLabel: { show: true, height: 22 },
      levels,
      data
    }]
  })
  // 两轮：先布局拿到每块实际宽高，再按宽高决定文字（同步完成，无闪烁）
  chart.setOption(opt(toSeriesData(nodes, null)), true)
  const lay = layoutOf()
  if (lay.size) chart.setOption(opt(toSeriesData(nodes, lay)), true)
}

function onPick(n) {
  if (!n || n.kind === 'other') return
  if (n.kind === 'stock') { emit('stock', { symbol: n.symbol, name: n.name, changePct: n.chg, marketCap: n.cap, turnover: n.turn, industry: n.sec, market: props.market }); return }
  if (n.kind === 'sector') path.value = [n.name]
  else if (n.kind === 'sub') path.value = [n.sec, n.name]
  nextTick(render)
}
function goPath(i) {
  if (i >= path.value.length) return
  path.value = path.value.slice(0, i)
  nextTick(render)
}
function onUnitChange() {
  if (unit.value === 'industry' && !showSector.value && !showSub.value) showSector.value = true
  render()
}
function setView(v) {
  view.value = v
  savePref()
  nextTick(() => {
    if (v === 'map') { chart && chart.resize(); render() }
  })
}

watch(() => props.unit, () => { onUnitChange() })
watch(() => [props.market, props.tradeDate, props.refreshKey], (n, o) => {
  if (n[0] !== o[0]) path.value = []
  load(false)
})
onMounted(() => {
  load(false)
  if (window.ResizeObserver && chartRef.value) {
    ro = new ResizeObserver(() => chart && chart.resize())
    ro.observe(chartRef.value)
  }
})
onBeforeUnmount(() => {
  reqSeq += 1
  inflightPromise = null
  inflightKey = ''
  ro && ro.disconnect()
  chart && chart.dispose()
  chart = null
})
defineExpose({ reload: () => load(true) })
</script>

<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.tm-wrap { display: flex; flex-direction: column; height: 100%; min-height: 0; gap: 5px; }
.tm-bar { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 4px 8px;
  .tm-right { display: flex; align-items: center; gap: 6px; flex-wrap: nowrap; margin-left: auto; }
  :deep(.el-checkbox) { margin-right: 0; }
  :deep(.el-checkbox__label) { padding-left: 4px; font-size: 12px; }
  .tm-sel { width: 92px; }
  .tm-views { display: inline-flex; gap: 2px; .el-icon { font-size: 16px; padding: 3px; border-radius: 4px; cursor: pointer; color: var(--el-text-color-secondary);
    &.on { color: var(--el-color-primary); background: var(--el-color-primary-light-9); } } }
}
.tm-crumb { font-size: 12px; display: flex; align-items: center; gap: 4px; min-width: 0; white-space: nowrap; overflow: hidden; color: var(--el-text-color-regular);
  .crumb.link { color: var(--el-color-primary); cursor: pointer; }
  .sep { color: var(--el-text-color-placeholder); }
}
.tm-body { flex: 1; min-height: 0; position: relative; overflow: hidden; background: var(--el-bg-color); }
.tm-chart { position: absolute; inset: 0; }
.tm-list { position: absolute; inset: 0; overflow: auto; background: var(--el-bg-color); font-size: 13px;
  .tl-head, .tl-row { display: grid; grid-template-columns: minmax(0, 1.6fr) 1fr 1fr 0.8fr; gap: 6px; padding: 6px 8px; align-items: center; > span:not(:first-child) { text-align: right; } }
  .tl-head { position: sticky; top: 0; background: var(--el-fill-color-light); color: var(--el-text-color-secondary); font-size: 12px; }
  .tl-row { border-bottom: 1px dashed var(--el-border-color-lighter); cursor: pointer; &:hover { background: var(--el-fill-color-light); } }
  .tl-name { font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
}
.tm-foot { display: flex; align-items: center; justify-content: space-between; gap: 6px;
  .tm-note { font-size: 11px; color: var(--el-text-color-secondary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
  .legend { display: flex; gap: 1px; flex: none; .lg { color: #fff; font-size: 10px; line-height: 14px; padding: 0 3px; border-radius: 2px; min-width: 26px; text-align: center; } }
}
.mono { font-family: 'SF Mono', Menlo, Consolas, monospace; font-variant-numeric: tabular-nums; }
.muted { color: var(--el-text-color-secondary); font-size: 12px; }
.up { color: var(--up, #dc2626); }
.down { color: var(--down, #059669); }
.flat { color: var(--el-text-color-secondary); }
.tm-body :deep(.el-empty) { background: var(--el-bg-color); height: 100%; }

// 手机：工具栏两行、图标点击区放大、列表字号收紧
@include m.phone {
  .tm-bar { .tm-crumb { flex: 1 1 100%; } .tm-right { margin-left: 0; width: 100%; justify-content: space-between; flex-wrap: wrap; }
    .tm-views .el-icon { font-size: 18px; padding: 7px; } }
  .tm-list { font-size: 12px; .tl-head, .tl-row { padding: 8px 6px; } }
  .tm-foot .legend .lg { min-width: 22px; }
}
</style>
