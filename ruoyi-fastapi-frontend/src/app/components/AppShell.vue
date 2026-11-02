<template>
  <div class="a-app" :class="{ 'a-app--tabs': isTab }">
    <div v-show="isTab" class="a-app__body">
      <Heat v-if="visited.heat" v-show="tab === 'heat'" />
      <Picks v-if="visited.picks" v-show="tab === 'picks'" />
      <Research v-if="visited.research" v-show="tab === 'research'" />
      <Sentiment v-if="visited.sentiment" v-show="tab === 'sentiment'" />
      <Me v-if="visited.me" v-show="tab === 'me'" />
    </div>
    <div v-if="!isTab" class="a-app__body">
      <router-view />
    </div>
    <AppTabBar v-if="isTab" />
  </div>
</template>

<script setup>
import AppTabBar from './AppTabBar.vue'
import Heat from '../views/Heat.vue'
import Picks from '../views/Picks.vue'
import Research from '../views/Research.vue'
import Sentiment from '../views/Sentiment.vue'
import Me from '../views/Me.vue'
import '../styles/app.scss'
import '@/mobile/styles/mobile.scss'

const route = useRoute()
const tab = computed(() => route.meta.tab || '')
const isTab = computed(() => !!route.meta.tab && !route.meta.hideTab)
const visited = reactive({
  heat: false,
  picks: false,
  research: false,
  sentiment: false,
  me: false
})

watch(tab, (key) => {
  if (key && Object.prototype.hasOwnProperty.call(visited, key)) {
    visited[key] = true
  }
}, { immediate: true })

// Detail pages are full routes; remember each tab's scroll so 返回 lands where you left.
const tabScroll = {}
let lastTabKey = ''
watch(isTab, (now, was) => {
  if (was && !now && lastTabKey) tabScroll[lastTabKey] = window.scrollY
  if (now && !was) {
    const y = tabScroll[route.path] || 0
    nextTick(() => requestAnimationFrame(() => window.scrollTo(0, y)))
  }
})
watch(() => route.path, (p) => { if (isTab.value) lastTabKey = p }, { immediate: true })
</script>
