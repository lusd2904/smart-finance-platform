<template>
  <div class="a-app" :class="{ 'a-app--tabs': showTabBar, 'a-app--embedded': isCloudDock }">
    <div v-show="isTab" class="a-app__body">
      <header v-if="showEmbeddedMeHeader" class="a-top a-embedded-me-top">
        <button type="button" class="a-embedded-me-top__back" aria-label="返回" @click="leaveEmbeddedMe">‹</button>
        <span class="a-embedded-me-top__title">我的</span>
      </header>
      <Heat v-if="visited.heat" v-show="tab === 'heat'" />
      <Picks v-if="visited.picks" v-show="tab === 'picks'" />
      <Research v-if="visited.research" v-show="tab === 'research'" />
      <Sentiment v-if="visited.sentiment" v-show="tab === 'sentiment'" />
      <Me v-if="visited.me" v-show="tab === 'me'" />
    </div>
    <div v-if="!isTab" class="a-app__body">
      <router-view />
    </div>
    <button
      v-if="showEmbeddedMeEntry"
      type="button"
      class="a-me-fab"
      aria-label="我的"
      title="我的"
      @click="openEmbeddedMe"
    >
      <svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
        <circle cx="12" cy="8" r="3.2" />
        <path d="M5 19c1.4-3.2 4-5 7-5s5.6 1.8 7 5" />
      </svg>
    </button>
    <AppTabBar v-if="showTabBar" />
  </div>
</template>

<script setup>
import AppTabBar from './AppTabBar.vue'
import { isCloudDockHost } from '@/app/guard'
import '../styles/app.scss'
import '@/app/styles/mobile.scss'

const Heat = defineAsyncComponent(() => import('../views/Heat.vue'))
const Picks = defineAsyncComponent(() => import('../views/Picks.vue'))
const Research = defineAsyncComponent(() => import('../views/Research.vue'))
const Sentiment = defineAsyncComponent(() => import('../views/Sentiment.vue'))
const Me = defineAsyncComponent(() => import('../views/Me.vue'))

const route = useRoute()
const router = useRouter()
const tab = computed(() => route.meta.tab || '')
const isTab = computed(() => !!route.meta.tab && !route.meta.hideTab)
const isCloudDock = computed(() => isCloudDockHost(route.query))
const showTabBar = computed(() => isTab.value && !isCloudDock.value)
const showEmbeddedMeEntry = computed(() => isCloudDock.value && isTab.value && tab.value !== 'me')
const showEmbeddedMeHeader = computed(() => isCloudDock.value && isTab.value && tab.value === 'me')
const visited = reactive({
  heat: false,
  picks: false,
  research: false,
  sentiment: false,
  me: false
})

// Detail pages and embedded /app/me transitions remember each tab's scroll so 返回 lands where you left.
const tabScroll = {}
let lastTabKey = ''
let lastNonMePath = '/app'
let enteredMeFromShell = false

watch(tab, (key, prev) => {
  if (key && Object.prototype.hasOwnProperty.call(visited, key)) {
    visited[key] = true
  }
  if (key === 'me') {
    nextTick(() => requestAnimationFrame(() => window.scrollTo(0, 0)))
  } else if (prev === 'me' && key) {
    const y = tabScroll[route.path] || 0
    nextTick(() => requestAnimationFrame(() => window.scrollTo(0, y)))
  }
}, { immediate: true })

watch(isTab, (now, was) => {
  if (was && !now && lastTabKey) tabScroll[lastTabKey] = window.scrollY
  if (now && !was) {
    const y = tabScroll[route.path] || 0
    nextTick(() => requestAnimationFrame(() => window.scrollTo(0, y)))
  }
})
watch(() => route.fullPath, () => {
  if (isTab.value) {
    lastTabKey = route.path
    if (tab.value !== 'me') {
      lastNonMePath = route.fullPath || '/app'
      enteredMeFromShell = false
    }
  }
}, { immediate: true })

function openEmbeddedMe() {
  if (isTab.value && tab.value !== 'me') {
    tabScroll[route.path] = window.scrollY
    lastNonMePath = route.fullPath || '/app'
  }
  enteredMeFromShell = true
  router.push('/app/me')
}

function leaveEmbeddedMe() {
  if (enteredMeFromShell && typeof window !== 'undefined' && window.history.length > 1) {
    enteredMeFromShell = false
    router.back()
    return
  }
  enteredMeFromShell = false
  router.replace(lastNonMePath || '/app')
}
</script>

<style scoped lang="scss">
.a-embedded-me-top {
  display: flex;
  align-items: center;
  gap: 6px;
  height: 44px;
  padding: 0 12px;
}

.a-embedded-me-top__back {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 36px;
  height: 36px;
  padding: 0;
  border: 0;
  background: transparent;
  color: #111827;
  font-size: 28px;
  line-height: 1;
  -webkit-tap-highlight-color: transparent;
}

.a-embedded-me-top__title {
  font-size: 16px;
  font-weight: 700;
  color: #111827;
}

.a-me-fab {
  position: fixed;
  right: 14px;
  bottom: calc(18px + env(safe-area-inset-bottom, 0px));
  z-index: 35;
  width: 40px;
  height: 40px;
  padding: 0;
  border-radius: 50%;
  border: 1px solid rgba(17, 24, 39, 0.1);
  background: rgba(255, 255, 255, 0.92);
  backdrop-filter: blur(8px);
  -webkit-backdrop-filter: blur(8px);
  color: #111827;
  box-shadow: 0 4px 12px rgba(17, 24, 39, 0.12);
  display: flex;
  align-items: center;
  justify-content: center;
  -webkit-tap-highlight-color: transparent;
  transition: transform 0.15s ease;
}

.a-me-fab:active {
  transform: scale(0.94);
}
</style>
