<template>
  <div class="wp">
    <PageBar fallback="/app/heat">加入自选</PageBar>
    <section class="wp__card">
      <div class="sym">{{ symbol }}<span v-if="name && name !== symbol">{{ name }}</span><em>{{ market }}</em></div>
    </section>
    <section class="wp__card">
      <div class="h">分组</div>
      <div v-if="groups.length" class="chips">
        <button v-for="g in groups" :key="g.name" type="button" class="chip" :class="{ on: picked === g.name }" @click="pick(g.name)">{{ g.name }}<span v-if="g.count">{{ g.count }}</span></button>
      </div>
      <input v-model="created" class="inp" type="text" maxlength="32" placeholder="新建分组" @input="created.trim() && (picked = '')" />
    </section>
    <p v-if="msg" class="msg">{{ msg }}</p>
    <div class="btns">
      <button type="button" :disabled="busy" @click="submit('')">不分组</button>
      <button type="button" class="primary" :disabled="busy" @click="submit(created || picked)">{{ busy ? '加入中…' : '加入' }}</button>
    </div>
  </div>
</template>
<script setup name="AppWatchAdd">
import PageBar from '../components/PageBar.vue'
import { addMarketWatchlist, getMarketWatchlistOverview } from '@/api/market'
import { unwrapData } from '@/mobile/utils/payload'
import { overviewGroups, watchlistAddBody } from '@/mobile/utils/watchlist'
const route = useRoute()
const router = useRouter()
const symbol = String(route.query.symbol || '')
const market = String(route.query.market || 'US')
const name = String(route.query.name || '')
const groups = ref([])
const picked = ref('')
const created = ref('')
const busy = ref(false)
const msg = ref('')
function pick(n) { created.value = ''; picked.value = picked.value === n ? '' : n }
getMarketWatchlistOverview().then((res) => { groups.value = overviewGroups(unwrapData(res)) }).catch(() => {})
async function submit(note) {
  if (!symbol || busy.value) return
  busy.value = true
  msg.value = ''
  try {
    await addMarketWatchlist(watchlistAddBody({ symbol, market, note }))
    sessionStorage.setItem('app-watch-dirty', '1')
    msg.value = '已加入'
    setTimeout(() => { if (window.history.state && window.history.state.back) router.back(); else router.replace('/app/heat') }, 500)
  } catch (e) {
    msg.value = (e && e.message) || '加入失败'
    busy.value = false
  }
}
</script>
<style scoped>
.wp { min-height: 100dvh; background: #f4f5f7; padding-bottom: 24px; }
.wp__card { background: #fff; margin: 10px 12px; border-radius: 14px; padding: 14px; }
.sym { font-size: 20px; font-weight: 700; display: flex; gap: 8px; align-items: baseline; }
.sym span { font-size: 14px; font-weight: 400; color: #4b5563; }
.sym em { font-style: normal; font-size: 12px; color: #8b8d98; margin-left: auto; }
.h { font-weight: 700; margin-bottom: 10px; }
.chips { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 12px; }
.chip { border: 1px solid #e5e7eb; background: #fff; border-radius: 999px; padding: 6px 12px; font-size: 14px; }
.chip span { margin-left: 4px; color: #8b8d98; font-size: 12px; }
.chip.on { border-color: #2563eb; color: #2563eb; background: #eff6ff; }
.inp { width: 100%; box-sizing: border-box; height: 42px; border: 1px solid #e5e7eb; border-radius: 10px; padding: 0 12px; font-size: 16px; }
.msg { text-align: center; color: #4b5563; font-size: 14px; }
.btns { display: flex; gap: 10px; margin: 16px 12px; }
.btns button { flex: 1; height: 46px; border-radius: 12px; border: 1px solid #e5e7eb; background: #fff; font-size: 16px; }
.btns .primary { background: #2563eb; color: #fff; border-color: #2563eb; }
.btns button:disabled { opacity: .6; }
</style>
