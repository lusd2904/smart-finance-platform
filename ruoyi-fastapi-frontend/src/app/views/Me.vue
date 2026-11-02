<template>
  <div class="a-page a-me">
    <PullRefresh :refreshing="refreshing" @refresh="refresh">
      <header class="a-me__hero">
        <div class="a-me__avatar">{{ initial }}</div>
        <div>
          <div class="a-me__nick">{{ nickName || '未登录' }}</div>
          <div class="a-me__user">{{ userName }}</div>
        </div>
      </header>
      <section class="m-card">
        <a class="a-me__link" href="/portal">打开电脑版</a>
      </section>
      <EmptyState v-if="error" :message="error" retry @retry="refresh" />
      <button type="button" class="a-me__out" @click="askLogout = true">退出登录</button>
      <div v-if="askLogout" class="m-card">
        <p>确定退出登录吗？</p>
        <div class="a-me__confirm">
          <button type="button" @click="askLogout = false">取消</button>
          <button type="button" class="danger" @click="handleLogout">退出</button>
        </div>
      </div>
    </PullRefresh>
  </div>
</template>

<script setup name="AppMe">
import useUserStore from '@/store/modules/user'
import { removeToken } from '@/utils/auth'
import PullRefresh from '@/mobile/components/PullRefresh.vue'
import EmptyState from '@/mobile/components/EmptyState.vue'

const userStore = useUserStore()
const router = useRouter()
const refreshing = ref(false)
const error = ref('')
const askLogout = ref(false)

const nickName = computed(() => userStore.nickName || '')
const userName = computed(() => userStore.name || '')
const initial = computed(() => (nickName.value || userName.value || 'U').slice(0, 1))

async function refresh() {
  refreshing.value = true
  error.value = ''
  try {
    if (!userStore.name && !userStore.nickName) {
      await userStore.getInfo()
    }
  } catch (e) {
    error.value = (e && e.message) || '刷新失败'
  } finally {
    refreshing.value = false
  }
}

async function handleLogout() {
  askLogout.value = false
  try {
    await userStore.logOut()
  } catch {
    /* API may fail; local token must still go */
  }
  userStore.token = ''
  userStore.roles = []
  userStore.permissions = []
  removeToken()
  router.replace('/app/login')
}

onMounted(refresh)
</script>

<style scoped lang="scss">
.a-me__hero {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 24px 16px 8px;
}
.a-me__avatar {
  width: 56px;
  height: 56px;
  border-radius: 50%;
  background: #111827;
  color: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 22px;
  font-weight: 800;
}
.a-me__nick { font-size: 20px; font-weight: 800; }
.a-me__user { color: #8b8d98; font-size: 13px; margin-top: 2px; }
.a-me__row {
  display: flex;
  justify-content: space-between;
  font-size: 14px;
  font-weight: 600;
  margin-bottom: 10px;
}
.a-me__row .muted { color: #8b8d98; font-weight: 500; }
.a-me__link {
  display: block;
  height: 40px;
  line-height: 40px;
  text-align: center;
  border-radius: 8px;
  background: #111827;
  color: #fff;
  text-decoration: none;
  font-weight: 700;
  font-size: 14px;
}
.a-me__confirm {
  display: flex;
  gap: 8px;
  margin-top: 10px;
}
.a-me__confirm button {
  flex: 1;
  height: 40px;
  border: 1px solid #ececef;
  border-radius: 8px;
  background: #fff;
  font-weight: 700;
}
.a-me__confirm .danger {
  background: #e5484d;
  border-color: #e5484d;
  color: #fff;
}
.a-me__out {
  display: block;
  width: calc(100% - 32px);
  margin: 24px 16px;
  height: 44px;
  border-radius: 10px;
  background: #fff;
  color: #e5484d;
  font-weight: 700;
  border: 1px solid #ececef;
}
</style>
