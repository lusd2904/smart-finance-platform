import request from '@/utils/request'

function signalGet(url, params, options = {}) {
  return request({ url, method: 'get', params, timeout: 15000, ...options })
}

export const getSmartMoneySignals = (params, options = {}) => signalGet('/market/signals/smart-money', params, options)
export const getMicrostructureSignals = (params, options = {}) => signalGet('/market/signals/microstructure', params, options)
export const getMacroCalendar = (params, options = {}) => signalGet('/market/signals/macro-calendar', params, options)
export const getPickFalsification = (params, options = {}) => signalGet('/market/picks/falsification', params, options)
export const getFilingDiff = (params, options = {}) => signalGet('/market/research/filing-diff', params, options)

export function field(row, camelName, snakeName = camelName.replace(/[A-Z]/g, (letter) => `_${letter.toLowerCase()}`)) {
  return row?.[camelName] ?? row?.[snakeName]
}

export function isTriggered(value) {
  return value === true || value === 1 || value === '1'
}
