import request from '@/utils/request'

function signalGet(url, params) {
  return request({ url, method: 'get', params, timeout: 15000, silent: true })
}

export const getSmartMoneySignals = (params) => signalGet('/market/signals/smart-money', params)
export const getMicrostructureSignals = (params) => signalGet('/market/signals/microstructure', params)
export const getMacroCalendar = (params) => signalGet('/market/signals/macro-calendar', params)
export const getPickFalsification = (params) => signalGet('/market/picks/falsification', params)
export const getFilingDiff = (params) => signalGet('/market/research/filing-diff', params)

export function field(row, camelName, snakeName = camelName.replace(/[A-Z]/g, (letter) => `_${letter.toLowerCase()}`)) {
  return row?.[camelName] ?? row?.[snakeName]
}

export function isTriggered(value) {
  return value === true || value === 1 || value === '1'
}
