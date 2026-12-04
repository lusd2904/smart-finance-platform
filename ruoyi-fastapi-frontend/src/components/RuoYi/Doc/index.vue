<template>
  <div>
    <svg-icon icon-class="question" @click="goto" />
  </div>
</template>

<script setup>
import { sanitizeHttpUrl } from '@/utils/validate'

const url = ref('http://doc.ruoyi.vip/ruoyi-vue');

function goto() {
  const safe = sanitizeHttpUrl(url.value)
  if (safe) window.open(safe, '_blank', 'noopener,noreferrer')
}
</script>