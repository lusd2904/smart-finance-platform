/** 利多红 / 利空绿（中国习惯） */

export function normalizeDirection(direction) {
  if (!direction) return ''
  const d = String(direction).toLowerCase()
  if (d.includes('多') || d.includes('bull') || d.includes('up') || d.includes('涨') || d.includes('positive')) return 'up'
  if (d.includes('空') || d.includes('bear') || d.includes('down') || d.includes('跌') || d.includes('negative')) return 'down'
  return 'flat'
}

export function directionLabel(direction) {
  const d = normalizeDirection(direction)
  if (d === 'up') return '利多'
  if (d === 'down') return '利空'
  return direction ? '中性' : ''
}

export function directionTone(direction) {
  return normalizeDirection(direction) || 'flat'
}

export const SOURCE_LABEL = {
  eastmoney: '东方财富',
  sina: '新浪财经',
  ths: '同花顺',
  cls: '财联社',
  sec_edgar: 'SEC公告',
  hkex: '香港交易所披露易',
  cninfo: '巨潮资讯',
  wallstreetcn: '华尔街见闻',
  google_news: '谷歌新闻',
  jin10: '金十数据',
  x_monitor: 'X/Twitter 监控',
  x_morning_report: 'X 早报'
}

export const ABSA_EVENT_LABEL = {
  earnings_beat: '业绩超预期', earnings_miss: '业绩不及预期', guidance_up: '上调指引',
  guidance_down: '下调指引', regulatory_probe: '监管调查', litigation: '诉讼仲裁',
  delisting_risk: '退市风险', shareholder_reduce: '股东减持', buyback: '回购增持',
  ma: '并购重组', policy: '政策变化', supply_chain: '供应链事件', rumor: '传闻', general: '综合事件'
}

export function eventLabel(eventType) {
  return ABSA_EVENT_LABEL[eventType] || eventType || '综合事件'
}

export function sourceLabel(source) {
  return SOURCE_LABEL[source] || source || '--'
}

export function parseRiskEvents(raw) {
  if (!raw) return []
  if (Array.isArray(raw)) return raw.map((e) => String(e)).filter(Boolean)
  const text = String(raw).trim()
  if (!text) return []
  if (text.startsWith('[')) {
    try {
      const parsed = JSON.parse(text)
      if (Array.isArray(parsed)) return parsed.map((e) => String(e)).filter(Boolean)
    } catch {
      /* fall through */
    }
  }
  return text.split(/[\n;；]/).map((s) => s.trim()).filter(Boolean)
}
