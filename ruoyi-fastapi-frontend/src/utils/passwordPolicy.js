/**
 * 统一密码强度校验，与后端 S9a (`user_guard.go:validatePassword`) 规则保持一致：
 * - 长度 8-72 字符（按 UTF-8 字节不超过 72，匹配 bcrypt 上限）
 * - 至少包含大写字母、小写字母、数字、特殊符号中的三类
 * - 不能包含非法控制/转义字符：< > " ' \ |
 * - 不能包含用户名（忽略大小写）
 */
export function passwordByteLength(password) {
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(password).length
  }
  return unescape(encodeURIComponent(password)).length
}

export function checkPasswordPolicy(password, username = '') {
  const pwd = typeof password === 'string' ? password : ''
  if (!pwd) {
    return '密码不能为空'
  }
  if (/[<>"'|\\]/.test(pwd)) {
    return '不能包含非法字符：< > " \' \\ |'
  }
  if (pwd.length < 8 || passwordByteLength(pwd) > 72) {
    return '密码长度需为 8 到 72 个字符（且不超过 72 字节）'
  }
  let classes = 0
  if (/[a-z]/.test(pwd)) classes++
  if (/[A-Z]/.test(pwd)) classes++
  if (/[0-9]/.test(pwd)) classes++
  if (/[^A-Za-z0-9]/.test(pwd)) classes++
  if (classes < 3) {
    return '密码需包含大写字母、小写字母、数字、符号中的至少三类'
  }
  const u = typeof username === 'string' ? username.trim().toLowerCase() : ''
  if (u && pwd.toLowerCase().includes(u)) {
    return '密码不能包含用户名'
  }
  return ''
}

export function createPasswordValidator(getUsername) {
  return (_rule, value, callback) => {
    const username = typeof getUsername === 'function' ? getUsername() : ''
    const err = checkPasswordPolicy(value, username)
    if (err) {
      callback(new Error(err))
    } else {
      callback()
    }
  }
}
