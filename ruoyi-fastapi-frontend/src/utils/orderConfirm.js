// 真实委托/撤单前的二次确认：用 VNode 渲染明细，不拼 HTML
import { h } from 'vue'
import { ElMessageBox } from 'element-plus'

export function sideLabel(side) {
  const s = String(side || '').toUpperCase()
  if (s.includes('SELL')) return '卖出'
  if (s.includes('BUY')) return '买入'
  return side || '--'
}

export function orderTypeLabel(t) {
  const s = String(t || '').toUpperCase()
  if (s === 'LO' || s === 'LIMIT') return '限价单 LO'
  if (s === 'MO' || s === 'MARKET') return '市价单 MO'
  return t || '--'
}

function fmt(v) {
  return v == null || v === '' ? '--' : String(v)
}

// orders: [{ symbol, market, side, quantity, price, orderType, orderId }]
export function confirmOrders({ title, intro, orders, confirmText = '确认', note }) {
  const rows = (orders || []).map((o, i) => h('div', { style: 'padding:6px 0;border-bottom:1px dashed var(--el-border-color);line-height:1.8', 'data-order-confirm-row': String(i) }, [
    h('div', null, ['标的：', h('b', null, fmt(o.symbol) + (o.market ? ' (' + o.market + ')' : ''))]),
    h('div', null, ['方向：', h('b', { style: sideLabel(o.side) === '卖出' ? 'color:var(--el-color-success)' : 'color:var(--el-color-danger)' }, sideLabel(o.side))]),
    h('div', null, '数量：' + fmt(o.quantity)),
    h('div', null, '价格：' + fmt(o.price)),
    h('div', null, '订单类型：' + orderTypeLabel(o.orderType)),
    o.orderId ? h('div', null, '订单号：' + o.orderId) : null
  ]))
  const children = []
  if (intro) children.push(h('div', { style: 'margin-bottom:6px' }, intro))
  children.push(h('div', { style: 'max-height:320px;overflow:auto' }, rows))
  if (note) children.push(h('div', { style: 'margin-top:8px;color:var(--el-color-warning)' }, note))
  return ElMessageBox.confirm(h('div', { class: 'order-confirm-body' }, children), title, {
    type: 'warning',
    confirmButtonText: confirmText,
    cancelButtonText: '取消',
    distinguishCancelAndClose: false,
    closeOnClickModal: false
  })
}
