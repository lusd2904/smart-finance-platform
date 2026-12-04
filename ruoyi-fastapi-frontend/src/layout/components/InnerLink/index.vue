<template>
  <div :style="'height:' + height" v-loading="loading" element-loading-text="正在加载页面，请稍候！">
    <iframe
      :id="iframeId"
      style="width: 100%; height: 100%"
      :src="safeSrc"
      sandbox="allow-scripts allow-same-origin allow-forms allow-popups"
      referrerpolicy="no-referrer"
      ref="iframeRef"
      frameborder="no"
    ></iframe>
  </div>
</template>

<script setup>
import { sanitizeFrameUrl } from '@/utils/validate'

const props = defineProps({
  src: {
    type: String,
    default: "/"
  },
  iframeId: {
    type: String,
    default: ""
  }
});

const safeSrc = computed(() => sanitizeFrameUrl(props.src))
const loading = ref(true)
const height = ref(document.documentElement.clientHeight - 94.5 + 'px')
const iframeRef = ref(null)

onMounted(() => {
  if (iframeRef.value) {
    iframeRef.value.onload = () => {
      loading.value = false
    }
  }
})

onBeforeUnmount(() => {
  if (iframeRef.value) {
    iframeRef.value.onload = null
  }
})
</script>
