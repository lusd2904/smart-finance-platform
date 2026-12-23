/**
 * 竞态保护 composable：为频繁切换市场 / 标的 / 周期的异步请求提供
 * 自动中止前一次在途请求（AbortController）+ 序号令牌（token）双重护栏。
 */

export function isCanceledError(err) {
  if (!err) return false
  return (
    err.code === 'ERR_CANCELED' ||
    err.name === 'CanceledError' ||
    err.name === 'AbortError' ||
    err.__CANCEL__ === true
  )
}

export function useLatestRequest() {
  let seq = 0
  let controller = null

  function next() {
    if (controller) {
      try {
        controller.abort('superseded')
      } catch {
        /* ignore abort errors */
      }
    }
    seq += 1
    controller = typeof AbortController !== 'undefined' ? new AbortController() : null
    const token = seq
    return {
      token,
      signal: controller?.signal,
      isLatest: () => token === seq
    }
  }

  function cancel() {
    seq += 1
    if (controller) {
      try {
        controller.abort('cancelled')
      } catch {
        /* ignore abort errors */
      }
      controller = null
    }
  }

  function isCurrent(token) {
    return token === seq
  }

  return {
    next,
    cancel,
    isCurrent
  }
}
