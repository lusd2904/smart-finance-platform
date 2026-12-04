<template>
  <div v-loading="loading" :style="'height:' + height">
    <iframe
      :src="url"
      sandbox="allow-scripts allow-same-origin allow-forms allow-popups"
      referrerpolicy="no-referrer"
      frameborder="no"
      style="width: 100%; height: 100%"
      scrolling="auto"
    />
  </div>
</template>

<script setup>
import { sanitizeFrameUrl } from '@/utils/validate'

const props = defineProps({
  src: {
    type: String,
    required: true
  }
})

const height = ref(document.documentElement.clientHeight - 94.5 + "px;")
const loading = ref(true)
const url = computed(() => sanitizeFrameUrl(props.src))
let loadingTimer = null

function handleResize() {
  height.value = document.documentElement.clientHeight - 94.5 + "px;"
}

onMounted(() => {
  loadingTimer = setTimeout(() => {
    loading.value = false
  }, 300)
  window.addEventListener('resize', handleResize)
})

onBeforeUnmount(() => {
  if (loadingTimer) {
    clearTimeout(loadingTimer)
    loadingTimer = null
  }
  window.removeEventListener('resize', handleResize)
})
</script>
