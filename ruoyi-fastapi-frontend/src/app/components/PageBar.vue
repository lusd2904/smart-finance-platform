<template>
  <header class="pb">
    <button type="button" class="pb__back" aria-label="返回" @click="back">‹</button>
    <div class="pb__t"><slot>{{ title }}</slot></div>
    <slot name="right" />
  </header>
</template>
<script setup>
const props = defineProps({ title: { type: String, default: '' }, fallback: { type: String, default: '/app' } })
const router = useRouter()
function back() {
  if (window.history.state && window.history.state.back) router.back()
  else router.replace(props.fallback)
}
</script>
<style scoped>
.pb { position: sticky; top: var(--sat); z-index: 10; display: flex; align-items: center; gap: 8px; height: 48px; padding: 0 12px 0 4px; background: rgba(255,255,255,.96); backdrop-filter: blur(8px); border-bottom: 1px solid #ececef; }
.pb__back { width: 40px; height: 40px; border: 0; background: none; font-size: 28px; line-height: 1; color: #111827; }
.pb__t { flex: 1; min-width: 0; font-weight: 700; font-size: 16px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
</style>
