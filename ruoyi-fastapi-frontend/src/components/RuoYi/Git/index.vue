<template>
  <div>
    <svg-icon icon-class="github" @click="goto" />
  </div>
</template>

<script setup>
import { sanitizeHttpUrl } from '@/utils/validate'

const url = ref('https://gitee.com/insistence2022/RuoYi-Vue3-FastAPI');

function goto() {
  const safe = sanitizeHttpUrl(url.value)
  if (safe) window.open(safe, '_blank', 'noopener,noreferrer')
}
</script>
