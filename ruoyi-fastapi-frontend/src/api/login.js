import request from '@/utils/request'

// 登录方法
export function login(username, password, code, uuid) {
  const params = new URLSearchParams()
  params.append('username', username)
  params.append('password', password)
  if (code) params.append('code', code)
  if (uuid) params.append('uuid', uuid)

  return request({
    url: '/login',
    headers: {
      isToken: false,
      repeatSubmit: false,
      'X-Auth-Mode': 'cookie',
      'Content-Type': 'application/x-www-form-urlencoded',
      encrypt: false,
      encryptResponse: false
    },
    method: 'post',
    data: params
  })
}

// 云壳等可信入口免密直达令牌换票（绕过图形验证码）
export function cdTokenLogin(token) {
  return request({
    url: '/auth/cd-token-login',
    headers: {
      isToken: false,
      repeatSubmit: false,
      'X-Auth-Mode': 'cookie',
      encrypt: false,
      encryptResponse: false
    },
    skipUnauthorizedHandler: true,
    silent: true,
    method: 'post',
    data: { token }
  })
}

// 注册方法
export function register(data) {
  return request({
    url: '/register',
    headers: {
      isToken: false
    },
    method: 'post',
    data: data
  })
}

// 获取用户详细信息
export function getInfo(config = {}) {
  return request({
    url: '/getInfo',
    method: 'get',
    ...config
  })
}

// 退出方法
export function logout() {
  return request({
    url: '/logout',
    method: 'post'
  })
}

// 获取验证码
export function getCodeImg() {
  return request({
    url: '/captchaImage',
    headers: {
      isToken: false,
      encrypt: false,
      encryptResponse: false
    },
    method: 'get',
    timeout: 20000,
    silent: true
  })
}