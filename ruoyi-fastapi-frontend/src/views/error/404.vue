<template>
  <div class="wscn-http404-container">
    <div class="wscn-http404">
      <div class="pic-404">
        <img class="pic-404__parent" src="@/assets/404_images/404.png" alt="404">
        <img class="pic-404__child left" src="@/assets/404_images/404_cloud.png" alt="404">
        <img class="pic-404__child mid" src="@/assets/404_images/404_cloud.png" alt="404">
        <img class="pic-404__child right" src="@/assets/404_images/404_cloud.png" alt="404">
      </div>
      <div class="bullshit">
        <div class="bullshit__oops">
          404错误!
        </div>
        <div class="bullshit__headline">
          {{ message }}
        </div>
        <div class="bullshit__info">
          对不起，您正在寻找的页面不存在。请检查访问地址是否正确，或返回首页继续浏览。
        </div>
        <router-link :to="homePath" class="bullshit__return-home">
          {{ isMobileEnv ? '返回移动首页' : '返回首页' }}
        </router-link>
      </div>
    </div>
  </div>
</template>

<script setup>
import { isMobilePath, readShellForce } from '@/app/guard'

const route = useRoute()

const message = computed(() => '找不到网页！')

const isMobileEnv = computed(() => {
  if (isMobilePath(route.path)) return true
  if (readShellForce(route.query) === 1) return true
  if (typeof window !== 'undefined' && window.innerWidth < 768) return true
  return false
})

const homePath = computed(() => (isMobileEnv.value ? '/app' : '/index'))
</script>

<style lang="scss" scoped>
.wscn-http404-container {
  min-height: 100vh;
  width: 100%;
  box-sizing: border-box;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px 16px;
  background: var(--page-bg, var(--el-bg-color-page, #ffffff));
  color: var(--text-emphasis, var(--el-text-color-primary, #222222));
  overflow-x: hidden;
}

.wscn-http404 {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-wrap: wrap;
  gap: 32px;
  width: 100%;
  max-width: 960px;
  margin: 0 auto;
  box-sizing: border-box;

  .pic-404 {
    position: relative;
    flex: 1 1 300px;
    max-width: 520px;
    width: 100%;
    overflow: hidden;

    &__parent {
      display: block;
      width: 100%;
      height: auto;
    }

    &__child {
      position: absolute;
      &.left {
        width: 13%;
        top: 6%;
        left: 36%;
        opacity: 0;
        animation-name: cloudLeft;
        animation-duration: 2s;
        animation-timing-function: linear;
        animation-fill-mode: forwards;
        animation-delay: 1s;
      }
      &.mid {
        width: 8%;
        top: 4%;
        left: 68%;
        opacity: 0;
        animation-name: cloudMid;
        animation-duration: 2s;
        animation-timing-function: linear;
        animation-fill-mode: forwards;
        animation-delay: 1.2s;
      }
      &.right {
        width: 10%;
        top: 32%;
        left: 80%;
        opacity: 0;
        animation-name: cloudRight;
        animation-duration: 2s;
        animation-timing-function: linear;
        animation-fill-mode: forwards;
        animation-delay: 1s;
      }
      @keyframes cloudLeft {
        0% { top: 6%; left: 36%; opacity: 0; }
        20% { top: 12%; left: 31%; opacity: 1; }
        80% { top: 28%; left: 16%; opacity: 1; }
        100% { top: 34%; left: 10%; opacity: 0; }
      }
      @keyframes cloudMid {
        0% { top: 4%; left: 68%; opacity: 0; }
        20% { top: 14%; left: 58%; opacity: 1; }
        70% { top: 44%; left: 30%; opacity: 1; }
        100% { top: 54%; left: 20%; opacity: 0; }
      }
      @keyframes cloudRight {
        0% { top: 32%; left: 80%; opacity: 0; }
        20% { top: 38%; left: 74%; opacity: 1; }
        80% { top: 56%; left: 56%; opacity: 1; }
        100% { top: 64%; left: 48%; opacity: 0; }
      }
    }
  }

  .bullshit {
    position: relative;
    flex: 1 1 260px;
    max-width: 360px;
    width: 100%;
    padding: 12px 0;

    &__oops {
      font-size: 32px;
      font-weight: bold;
      line-height: 40px;
      color: var(--el-color-primary, #1482f0);
      opacity: 0;
      margin-bottom: 16px;
      animation-name: slideUp;
      animation-duration: 0.5s;
      animation-fill-mode: forwards;
    }

    &__headline {
      font-size: 20px;
      line-height: 26px;
      color: var(--text-emphasis, var(--el-text-color-primary, #222222));
      font-weight: bold;
      opacity: 0;
      margin-bottom: 10px;
      animation-name: slideUp;
      animation-duration: 0.5s;
      animation-delay: 0.1s;
      animation-fill-mode: forwards;
    }

    &__info {
      font-size: 13px;
      line-height: 21px;
      color: var(--text-secondary, var(--el-text-color-secondary, #64748b));
      opacity: 0;
      margin-bottom: 24px;
      animation-name: slideUp;
      animation-duration: 0.5s;
      animation-delay: 0.2s;
      animation-fill-mode: forwards;
    }

    &__return-home {
      display: inline-block;
      min-width: 120px;
      padding: 0 20px;
      height: 38px;
      background: var(--el-color-primary, #1482f0);
      border-radius: 100px;
      text-align: center;
      color: #ffffff;
      opacity: 0;
      font-size: 14px;
      line-height: 38px;
      text-decoration: none;
      cursor: pointer;
      animation-name: slideUp;
      animation-duration: 0.5s;
      animation-delay: 0.3s;
      animation-fill-mode: forwards;
    }

    @keyframes slideUp {
      0% { transform: translateY(36px); opacity: 0; }
      100% { transform: translateY(0); opacity: 1; }
    }
  }
}

@media (max-width: 767.98px) {
  .wscn-http404 {
    flex-direction: column;
    gap: 20px;
    text-align: center;

    .pic-404 {
      max-width: 280px;
      flex: 0 0 auto;
    }

    .bullshit {
      flex: 0 0 auto;
      padding: 0;
    }
  }
}
</style>
