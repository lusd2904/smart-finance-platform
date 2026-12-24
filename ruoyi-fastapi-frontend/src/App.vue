<template>
  <div v-if="renderError" class="global-error-fallback">
    <el-result
      icon="error"
      title="页面渲染异常"
      :sub-title="renderErrorMessage"
    >
      <template #extra>
        <el-button type="primary" @click="goHome">返回首页</el-button>
        <el-button @click="reloadPage">刷新页面</el-button>
      </template>
    </el-result>
  </div>
  <router-view v-else />
</template>

<script setup>
import { ref, watch, onErrorCaptured } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import useSettingsStore from '@/store/modules/settings'
import { handleThemeStyle } from '@/utils/theme'

const route = useRoute()
const router = useRouter()
const renderError = ref(false)
const renderErrorMessage = ref('发生未知异常，请返回首页或刷新页面重试。')

watch(() => route.fullPath, () => {
  if (renderError.value) {
    renderError.value = false
  }
})

onErrorCaptured((err, _instance, info) => {
  const msg = String(err?.message || err || '')
  if (msg.includes('ResizeObserver')) return false
  console.error('[AppErrorBoundary]', info, err)
  renderError.value = true
  renderErrorMessage.value = '发生未知异常，请返回首页或刷新页面重试。'
  return false
})

function goHome() {
  renderError.value = false
  router.replace('/').catch(() => {
    window.location.href = '/'
  })
}

function reloadPage() {
  renderError.value = false
  window.location.reload()
}

onMounted(() => {
  nextTick(() => {
    const settingsStore = useSettingsStore()
    // 初始化主题样式
    handleThemeStyle(settingsStore.theme)
    settingsStore.applyTheme()
  })
})
</script>

<style scoped>
.global-error-fallback {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
}
</style>
