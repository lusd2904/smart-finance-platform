import axios from 'axios'
import { ElNotification , ElMessageBox, ElMessage, ElLoading } from 'element-plus'
import { getCsrfToken } from '@/utils/auth'
import errorCode from '@/utils/errorCode'
import { tansParams, blobValidate } from '@/utils/ruoyi'
import cache from '@/plugins/cache'
import { saveAs } from 'file-saver'
import useUserStore from '@/store/modules/user'
import modal from '@/plugins/modal'
import { isMobileLocation, mobileLoginPath, mobileHomePath } from '@/app/guard'
import {
  decryptTransportErrorResponse,
  decryptTransportResponse,
  encryptTransportRequest,
  invalidateTransportKeyMeta,
  resetTransportRequestConfig,
  shouldRetryTransportWithFreshKey
} from '@/utils/transportCrypto'

let downloadLoadingInstance;
// 是否显示重新登录
export let isRelogin = { show: false };

function buildSafeRedirectTarget(path, home = '') {
  const s = String(path || '')
  if (!s.startsWith('/') || s.startsWith('//') || s.includes('\\')) {
    return home
  }
  if (home && !s.startsWith(home)) {
    return home
  }
  if (s === '/login' || s.startsWith('/login?')) {
    return ''
  }
  return s
}

/**
 * 统一处理 401 未授权/会话失效跳转，避免 PC 端与移动端重复弹窗或跳转死循环。
 *
 * @returns {Promise<never>} 固定返回被拒绝的 Promise
 */
function handleUnauthorized() {
  if (isMobileLocation()) {
    if (!isRelogin.show) {
      isRelogin.show = true
      useUserStore().logOut().finally(() => {
        isRelogin.show = false
        const back = `${location.pathname}${location.search}${location.hash}`
        const loginPath = mobileLoginPath(location.pathname)
        const home = mobileHomePath(location.pathname)
        const okBack = buildSafeRedirectTarget(back, home) || home
        location.href = `${loginPath}?redirect=${encodeURIComponent(okBack)}`
      })
    }
    return Promise.reject('无效的会话，或者会话已过期，请重新登录。')
  }
  if (!isRelogin.show) {
    isRelogin.show = true
    ElMessageBox.confirm('登录状态已过期，您可以继续留在该页面，或者重新登录', '系统提示', {
      confirmButtonText: '重新登录',
      cancelButtonText: '取消',
      type: 'warning'
    }).then(() => {
      useUserStore().logOut().finally(() => {
        isRelogin.show = false
        const back = `${location.pathname}${location.search}${location.hash}`
        const safeBack = buildSafeRedirectTarget(back)
        location.href = safeBack ? `/login?redirect=${encodeURIComponent(safeBack)}` : '/login'
      })
    }).catch(() => {
      isRelogin.show = false
    })
  }
  return Promise.reject('无效的会话，或者会话已过期，请重新登录。')
}

axios.defaults.headers['Content-Type'] = 'application/json;charset=utf-8'
// 创建axios实例
const service = axios.create({
  // axios中请求配置有baseURL选项，表示请求URL公共部分
  baseURL: import.meta.env.VITE_APP_BASE_API || '/docker-api',
  // 携带同源 HttpOnly 会话 Cookie 与 CSRF Cookie
  withCredentials: true,
  // 超时：行情/分析等慢接口常超过 10s，默认至少 60s
  timeout: 60000
})

/**
 * 统一处理请求发送前的公共逻辑。
 *
 * @param {Object} config Axios 请求配置
 * @returns {Promise<Object>} 最终发送的请求配置
 */
// request拦截器
service.interceptors.request.use(async config => {
  // 是否需要防止数据重复提交
  const isRepeatSubmit = (config.headers || {}).repeatSubmit === false
  // 间隔时间(ms)，小于此时间视为重复提交
  const interval = (config.headers || {}).interval || 1000
  const method = String(config.method || 'get').toLowerCase()
  if (['post', 'put', 'patch', 'delete'].includes(method)) {
    const csrfToken = getCsrfToken()
    if (csrfToken) {
      config.headers = config.headers || {}
      config.headers['X-CSRF-Token'] = csrfToken
    }
  }
  if (!isRepeatSubmit && (method === 'post' || method === 'put')) {
    const requestObj = {
      url: config.url,
      data: typeof config.data === 'object' ? JSON.stringify(config.data) : config.data,
      time: new Date().getTime()
    }
    const requestRaw = JSON.stringify(requestObj); // 请求数据大小
    const requestSize = requestRaw.length;
    const limitSize = 5 * 1024 * 1024; // 限制存放数据5M
    if (requestSize >= limitSize) {
      console.warn(`[${config.url}]: ` + '请求数据大小超出允许的5M限制，无法进行防重复提交验证。')
      return config;
    }
    // 按 "url::data" 维度记录在途请求，避免不同接口互相覆盖导致防抖失效
    const pendingMap = cache.session.getJSON('pendingRequests') || {}
    const reqKey = `${requestObj.url}::${requestObj.data}`
    const last = pendingMap[reqKey]
    if (last && requestObj.time - last < interval) {
      const message = '数据正在处理，请勿重复提交';
      console.warn(`[${config.url}]: ` + message)
      return Promise.reject(new Error(message))
    }
    pendingMap[reqKey] = requestObj.time
    // 清理过期的记录，防止 map 无限膨胀
    for (const key of Object.keys(pendingMap)) {
      if (requestObj.time - pendingMap[key] >= interval) delete pendingMap[key]
    }
    cache.session.setJSON('pendingRequests', pendingMap)
  }
  // 在参数拼接前完成传输层加密，避免明文查询串提前写入 URL。
  config = await encryptTransportRequest(config)
  // get请求映射params参数
  if (method === 'get' && config.params) {
    let url = config.url + '?' + tansParams(config.params);
    url = url.slice(0, -1);
    config.params = {};
    config.url = url;
  }
  // 慢请求可选全屏遮罩：config.loadingText = '加载中…'（重试时不重复打开）
  if (config.loadingText && !config.__pageLoading && !config.skipPageLoading) {
    modal.loading(config.loadingText === true ? '加载中…' : config.loadingText)
    config.__pageLoading = true
  }
  return config
}, error => {
    console.log(error)
    return Promise.reject(error)
})

/**
 * 统一处理响应成功场景下的解密与业务状态码判断。
 *
 * @param {Object} res Axios 响应对象
 * @returns {Promise<Object>} 业务响应数据
 */
// 响应拦截器
service.interceptors.response.use(async res => {
    // 先关全屏遮罩，再解密：解密出错也不会把遮罩留在页面上
    if (res.config && res.config.__pageLoading) {
      res.config.__pageLoading = false
      modal.closeLoading()
    }
    // 响应若命中了传输层加密，这里先还原为原始业务 JSON。
    res = await decryptTransportResponse(res)
    // 二进制数据则直接返回；若响应实为 JSON 错误体（如 blob 接口返回 401/500 JSON），先解包交由统一错误处理
    if (res.request.responseType === 'blob' || res.request.responseType === 'arraybuffer') {
      const contentType = String(res.headers?.['content-type'] || '').toLowerCase()
      if (res.request.responseType === 'blob' && contentType.includes('application/json') && res.data instanceof Blob) {
        try {
          const text = await res.data.text()
          const parsed = JSON.parse(text)
          if (parsed && typeof parsed === 'object' && typeof parsed.code === 'number') {
            res.data = parsed
          } else {
            return res.data
          }
        } catch {
          return res.data
        }
      } else {
        return res.data
      }
    }
    // 未设置状态码则默认成功状态
    const code = res.data.code || 200;
    // 获取错误信息
    const msg = errorCode[code] || res.data.msg || errorCode['default']
    if (code === 401) {
      return handleUnauthorized()
    } else if (code === 500) {
      if (!res.config?.silent) {
        ElMessage({ message: msg, type: 'error' })
      }
      return Promise.reject(new Error(msg))
    } else if (code === 601) {
      if (!res.config?.silent) {
        ElMessage({ message: msg, type: 'warning' })
      }
      return Promise.reject(new Error(msg))
    } else if (code !== 200) {
      if (!res.config?.silent) {
        ElNotification.error({ title: msg })
      }
      return Promise.reject('error')
    } else {
      return  Promise.resolve(res.data)
    }
  },
  async error => {
    if (axios.isCancel(error) || error?.code === 'ERR_CANCELED') {
      if (error.config && error.config.__pageLoading) {
        error.config.__pageLoading = false
        modal.closeLoading()
      }
      return Promise.reject(error)
    }
    // 错误响应也可能是加密信封，先尝试解密再进入统一错误提示流程。
    error = await decryptTransportErrorResponse(error)
    // 若后端提示密钥失效，则清空本地公钥缓存并基于原始请求重试一次。
    if (shouldRetryTransportWithFreshKey(error) && error.config && !error.config.__transportRetried) {
      invalidateTransportKeyMeta()
      error.config.__transportRetried = true
      error.config.headers = error.config.headers || {}
      error.config.headers.repeatSubmit = false
      resetTransportRequestConfig(error.config)
      return service.request(error.config)
    }
    if (error.config && error.config.__pageLoading) {
      error.config.__pageLoading = false
      modal.closeLoading()
    }
    console.log('err' + error)
    const response = error.response
    const responseStatus = response?.status
    const responseCode = response?.data?.code
    if (responseStatus === 401 || responseCode === 401) {
      return handleUnauthorized()
    }
    const responseMsg = response?.data?.msg
    if (responseMsg) {
      if (!error.config?.silent) {
        const messageType = responseStatus === 429 || responseCode === 429 ? 'warning' : 'error'
        ElMessage({ message: responseMsg, type: messageType, duration: 5 * 1000 })
      }
      return Promise.reject(new Error(responseMsg))
    }
    let { message } = error;
    if (message == "Network Error") {
      message = "后端接口连接异常";
    } else if (message.includes("timeout")) {
      message = "系统接口请求超时";
    } else if (message.includes("Request failed with status code")) {
      message = "系统接口" + message.slice(-3) + "异常";
    }
    if (!error.config?.silent) {
      ElMessage({ message: message, type: 'error', duration: 5 * 1000 })
    }
    return Promise.reject(error)
  }
)

/**
 * 通用文件下载方法。
 *
 * @param {string} url 下载接口地址
 * @param {*} params 请求参数
 * @param {string} filename 下载文件名
 * @param {Object} config 额外请求配置
 * @returns {Promise<void>}
 */
// 通用下载方法
export function download(url, params, filename, config) {
  downloadLoadingInstance = ElLoading.service({ text: "正在下载数据，请稍候", background: "rgba(0, 0, 0, 0.7)", })
  return service.post(url, params, {
    transformRequest: [(params) => { return tansParams(params) }],
    headers: { 'Content-Type': 'application/x-www-form-urlencoded', encrypt: false, encryptResponse: false },
    responseType: 'blob',
    ...config
  }).then(async (data) => {
    const isBlob = blobValidate(data);
    if (isBlob) {
      const blob = new Blob([data])
      saveAs(blob, filename)
    } else {
      const resText = await data.text();
      const rspObj = JSON.parse(resText);
      const errMsg = errorCode[rspObj.code] || rspObj.msg || errorCode['default']
      ElMessage.error(errMsg);
    }
    downloadLoadingInstance.close();
  }).catch((r) => {
    console.error(r)
    ElMessage.error('下载文件出现错误，请联系管理员！')
    downloadLoadingInstance.close();
  })
}

/**
 * 创建可取消请求：轮询类页面在路由离开时调用 cancel()，避免旧请求返回后触发已卸载组件的状态更新。
 *
 * @returns {{ request: Function, cancel: Function }} request(config) 与 service(config) 签名一致；cancel() 中止所有在途请求
 */
export function createCancellableRequest() {
  const controller = new AbortController();
  const request = (config) => service({ ...config, signal: controller.signal });
  const cancel = (reason = 'component unmounted') => controller.abort(reason);
  return { request, cancel };
}

export default service
