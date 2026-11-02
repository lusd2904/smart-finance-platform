<template>
  <nav class="a-tabbar" aria-label="底部导航">
    <router-link
      v-for="tab in tabs"
      :key="tab.path"
      :to="tab.path"
      class="a-tabbar__item"
      :class="{ 'is-on': active === tab.key }"
      replace
    >
      <span class="a-tabbar__icon">
        <svg v-if="tab.key === 'heat'" viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M12 3s5 5.2 5 9a5 5 0 11-10 0c0-2.2 1.6-4.6 3-6.2.6 2.2 2 3.4 2 3.4S13.6 7.8 12 3z"/></svg>
        <svg v-else-if="tab.key === 'picks'" viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M12 3l2.2 6.6H21l-5.4 4 2.1 6.4L12 16.8 6.3 20l2.1-6.4L3 9.6h6.8z"/></svg>
        <svg v-else-if="tab.key === 'research'" viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M6 4h9l3 3v13a1 1 0 01-1 1H6a1 1 0 01-1-1V5a1 1 0 011-1z"/><path d="M14 4v4h4M8 12h8M8 16h5"/></svg>
        <svg v-else-if="tab.key === 'sentiment'" viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M4 14c3-6 6-6 8 0s5 6 8 0"/><circle cx="12" cy="12" r="9"/></svg>
        <svg v-else viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.8"><circle cx="12" cy="8" r="3.2"/><path d="M5 19c1.4-3.2 4-5 7-5s5.6 1.8 7 5"/></svg>
      </span>
      <span class="a-tabbar__label">{{ tab.label }}</span>
    </router-link>
  </nav>
</template>

<script setup>
const tabs = [
  { key: 'heat', path: '/app', label: '热度' },
  { key: 'picks', path: '/app/picks', label: '选股' },
  { key: 'research', path: '/app/research', label: '研究' },
  { key: 'sentiment', path: '/app/sentiment', label: '舆情' },
  { key: 'me', path: '/app/me', label: '我的' }
]

const route = useRoute()
const active = computed(() => {
  const p = route.path
  if (p.startsWith('/app/picks')) return 'picks'
  if (p.startsWith('/app/research')) return 'research'
  if (p.startsWith('/app/sentiment')) return 'sentiment'
  if (p.startsWith('/app/me')) return 'me'
  return 'heat'
})
</script>

<style scoped lang="scss">
.a-tabbar {
  position: fixed;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 40;
  display: flex;
  height: calc(56px + env(safe-area-inset-bottom, 0px));
  padding-bottom: env(safe-area-inset-bottom, 0px);
  background: #fff;
  border-top: 1px solid #ececef;
  box-shadow: 0 -4px 16px rgba(17, 24, 39, 0.04);
}

.a-tabbar__item {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 2px;
  min-height: 44px;
  color: #8b8d98;
  text-decoration: none;
  -webkit-tap-highlight-color: transparent;
}

.a-tabbar__item.is-on {
  color: #111827;
}

.a-tabbar__icon {
  display: flex;
  line-height: 0;
}

.a-tabbar__label {
  font-size: 10px;
  font-weight: 700;
  letter-spacing: 0.02em;
}
</style>
