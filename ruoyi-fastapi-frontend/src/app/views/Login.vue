<template>
  <div class="a-login">
    <div class="a-login__hero">
      <div class="a-login__logo-wrap">
        <img class="a-login__logo" :src="logoUrl" alt="美股精选" />
      </div>
      <h1 class="a-login__title">美股精选</h1>
    </div>

    <form class="a-login__card" @submit.prevent="handleLogin">
      <label class="a-login__field">
        <input
          v-model.trim="form.username"
          class="a-login__input"
          autocomplete="username"
          placeholder="账号"
          maxlength="64"
        />
      </label>

      <label class="a-login__field">
        <div class="a-login__pwd">
          <input
            v-model="form.password"
            class="a-login__input"
            :type="showPwd ? 'text' : 'password'"
            autocomplete="current-password"
            placeholder="密码"
            maxlength="64"
          />
          <button type="button" class="a-login__eye" @click="showPwd = !showPwd" :aria-label="showPwd ? '隐藏密码' : '显示密码'">
            {{ showPwd ? '隐藏' : '显示' }}
          </button>
        </div>
      </label>

      <label v-if="captchaEnabled" class="a-login__field">
        <div class="a-login__captcha-row">
          <input
            v-model.trim="form.code"
            class="a-login__input"
            autocomplete="off"
            inputmode="text"
            placeholder="验证码"
            maxlength="8"
          />
          <button
            type="button"
            class="a-login__captcha-btn"
            :disabled="captchaLoading"
            @click="loadCaptcha(true)"
            aria-label="刷新验证码"
          >
            <img v-if="codeUrl" :src="codeUrl" alt="验证码" />
            <span v-else-if="captchaLoading">加载中…</span>
            <span v-else>点击重试</span>
          </button>
        </div>
      </label>

      <p v-if="error" class="a-login__err" role="alert">{{ error }}</p>

      <button type="submit" class="a-login__submit" :disabled="loading || captchaLoading">
        <span v-if="loading" class="a-spin a-spin--sm"></span>{{ loading ? '登录中…' : '登录' }}
      </button>
      <div v-if="loading" class="a-login__mask" @click.stop>
        <div class="a-login__mask-box">
          <span class="a-spin"></span>
          <span>{{ overlayText }}</span>
          <small v-if="slow">网络较慢，请稍候</small>
        </div>
      </div>
    </form>

  </div>
</template>

<script setup>
import Cookies from 'js-cookie'
import { getCodeImg } from '@/api/login'
import { captchaDataUrl } from '@/utils/captcha'
import useUserStore from '@/store/modules/user'
import logoUrl from '@/assets/logo/logo.png'
import '../styles/app.scss'

const userStore = useUserStore()
const route = useRoute()
const router = useRouter()

const form = reactive({
  username: Cookies.get('username') || '',
  password: '',
  code: '',
  uuid: ''
})
const captchaEnabled = ref(true)
const codeUrl = ref('')
const loading = ref(false)
const captchaLoading = ref(false)
const error = ref('')
const showPwd = ref(false)
const overlayText = ref('登录中…')
const slow = ref(false)
let slowTimer = null
let captchaRetry = 0
const MAX_CAPTCHA_RETRY = 2

function parseEnabled(enabled) {
  if (enabled === undefined || enabled === null) return true
  if (typeof enabled === 'string') {
    return !['false', '0', 'no', 'off'].includes(enabled.toLowerCase())
  }
  return !!enabled
}

async function loadCaptcha(manual = false) {
  if (captchaLoading.value) return
  captchaLoading.value = true
  if (manual) {
    captchaRetry = 0
    error.value = error.value === '验证码加载失败，点击重试' ? '' : error.value
  }
  try {
    const res = await getCodeImg()
    captchaEnabled.value = parseEnabled(res.captchaEnabled)
    if (captchaEnabled.value) {
      codeUrl.value = captchaDataUrl(res.img)
      form.uuid = res.uuid || ''
      if (!codeUrl.value) throw new Error('empty captcha')
    } else {
      codeUrl.value = ''
      form.uuid = ''
    }
    captchaRetry = 0
  } catch (_e) {
    codeUrl.value = ''
    form.uuid = ''
    captchaEnabled.value = true
    if (captchaRetry < MAX_CAPTCHA_RETRY) {
      captchaRetry += 1
      captchaLoading.value = false
      await new Promise((r) => setTimeout(r, 400 * captchaRetry))
      return loadCaptcha(false)
    }
    error.value = '验证码加载失败，点击重试'
  } finally {
    captchaLoading.value = false
  }
}

async function handleLogin() {
  error.value = ''
  if (!form.username || !form.password) {
    error.value = '请输入账号和密码'
    return
  }
  if (captchaEnabled.value && !form.code) {
    error.value = '请输入验证码'
    return
  }
  if (loading.value) return
  overlayText.value = '登录中…'
  slow.value = false
  loading.value = true
  clearTimeout(slowTimer)
  slowTimer = setTimeout(() => { slow.value = true }, 15000)
  let ok = false
  try {
    Cookies.set('username', form.username, { expires: 30 })
    await userStore.login(form)
    const rawRedirect = route.query.redirect
    const redirect = typeof rawRedirect === 'string' && rawRedirect.startsWith('/app') && !rawRedirect.startsWith('//') && !rawRedirect.includes('\\')
      ? rawRedirect
      : '/app'
    overlayText.value = '正在进入…'
    await router.replace(redirect)
    await nextTick()
    await new Promise((res) => requestAnimationFrame(() => res()))
    ok = true
  } catch (e) {
    error.value = (e && e.message) || '登录失败'
    form.code = ''
    if (captchaEnabled.value) loadCaptcha(true)
  } finally {
    clearTimeout(slowTimer)
    slow.value = false
    if (!ok) loading.value = false
  }
}

onBeforeUnmount(() => clearTimeout(slowTimer))

loadCaptcha()
</script>

<style scoped lang="scss">
.a-login {
  min-height: 100dvh;
  min-height: 100vh;
  padding: var(--sat) 20px 28px;
  box-sizing: border-box;
  background:
    radial-gradient(120% 80% at 50% -10%, #1d4ed8 0%, transparent 55%),
    linear-gradient(180deg, #0b1220 0%, #111827 42%, #f3f4f6 42%);
  color: #111827;
}

.a-login__hero {
  padding: 56px 8px 28px;
  text-align: center;
  color: #fff;
}

.a-login__logo-wrap {
  width: 64px;
  height: 64px;
  margin: 0 auto 14px;
  border-radius: 18px;
  background: rgba(255, 255, 255, 0.12);
  border: 1px solid rgba(255, 255, 255, 0.18);
  display: flex;
  align-items: center;
  justify-content: center;
  backdrop-filter: blur(8px);
  overflow: hidden;
}

.a-login__logo {
  width: 40px;
  height: 40px;
  object-fit: contain;
}

.a-login__title {
  margin: 0;
  font-size: 24px;
  font-weight: 750;
  letter-spacing: 0.02em;
}

.a-login__sub {
  margin: 8px 0 0;
  font-size: 13px;
  opacity: 0.72;
}

.a-login__card {
  position: relative;
  background: #fff;
  border-radius: 18px;
  padding: 22px 16px 20px;
  box-shadow: 0 12px 40px rgba(15, 23, 42, 0.12);
}

.a-login__field {
  display: block;
  margin-bottom: 14px;
}

.a-login__label {
  display: block;
  margin-bottom: 6px;
  color: #6b7280;
  font-size: 12px;
  font-weight: 600;
}

.a-login__input {
  width: 100%;
  height: 48px;
  padding: 0 14px;
  border: 1px solid #e5e7eb;
  border-radius: 12px;
  background: #f9fafb;
  font-size: 16px; /* iOS zoom guard */
  color: #111827;
  outline: none;
  box-sizing: border-box;
  transition: border-color 0.15s ease, background 0.15s ease;
}

.a-login__input:focus {
  border-color: #2563eb;
  background: #fff;
}

.a-login__pwd {
  position: relative;
}

.a-login__pwd .a-login__input {
  padding-right: 56px;
}

.a-login__eye {
  position: absolute;
  right: 8px;
  top: 50%;
  transform: translateY(-50%);
  height: 32px;
  padding: 0 10px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: #6b7280;
  font-size: 13px;
}

.a-login__captcha-row {
  display: flex;
  gap: 10px;
  align-items: stretch;
}

.a-login__captcha-row .a-login__input {
  flex: 1;
  min-width: 0;
}

.a-login__captcha-btn {
  flex: 0 0 128px;
  width: 128px;
  min-height: 48px;
  height: 48px;
  border: 1px solid #e5e7eb;
  border-radius: 12px;
  padding: 4px;
  background: #f3f4f6;
  color: #6b7280;
  font-size: 12px;
  overflow: hidden;
  display: flex;
  align-items: center;
  justify-content: center;
}

.a-login__captcha-btn img {
  width: 100%;
  height: 100%;
  object-fit: contain;
  display: block;
  border-radius: 8px;
  background: #fff;
}

.a-login__captcha-btn:disabled {
  opacity: 0.7;
}

.a-login__err {
  margin: 0 0 12px;
  padding: 10px 12px;
  border-radius: 10px;
  background: #fef2f2;
  color: #b91c1c;
  font-size: 13px;
  line-height: 1.4;
}

.a-login__submit {
  width: 100%;
  height: 48px;
  margin-top: 4px;
  border: 0;
  border-radius: 12px;
  background: linear-gradient(180deg, #1f2937 0%, #111827 100%);
  color: #fff;
  font-size: 16px;
  font-weight: 700;
  box-shadow: 0 8px 20px rgba(17, 24, 39, 0.25);
}

.a-login__submit:disabled {
  opacity: 0.55;
  box-shadow: none;
}

.a-login__submit:active:not(:disabled) {
  transform: translateY(1px);
}

.a-login__foot {
  margin: 18px 0 0;
  text-align: center;
  color: #9ca3af;
  font-size: 12px;
}
.a-login__submit { display: flex; align-items: center; justify-content: center; gap: 8px; }
.a-login__mask {
  position: absolute; inset: 0; z-index: 5;
  border-radius: 18px;
  background: rgba(255, 255, 255, 0.82);
  display: flex; align-items: center; justify-content: center;
}
.a-login__mask-box {
  display: flex; flex-direction: column; align-items: center; gap: 10px;
  color: #111827; font-size: 14px; font-weight: 600;
}
.a-login__mask-box small { color: #6b7280; font-weight: 400; font-size: 12px; }
.a-spin {
  width: 28px; height: 28px; border-radius: 50%;
  border: 3px solid #e5e7eb; border-top-color: #111827;
  animation: a-spin 0.8s linear infinite;
}
.a-spin--sm { width: 16px; height: 16px; border-width: 2px; border-color: rgba(255,255,255,.35); border-top-color: #fff; }
@keyframes a-spin { to { transform: rotate(360deg); } }
</style>
