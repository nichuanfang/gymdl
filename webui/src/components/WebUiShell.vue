<template>
  <TaskNotificationBridge />
  <a class="skip-link" href="#main-content" v-if="!authLoading && authenticated && !authSessionUnavailable">跳转到内容</a>
  <div v-if="authLoading || authSessionUnavailable || (authRequired && !authenticated)" class="login-theme"><ThemeSwitcher /></div>
  <main v-if="authLoading" class="auth-loading">
    <div class="ambient" aria-hidden="true"><span class="orb orb-a" /><span class="orb orb-b" /></div>
    <span class="auth-loader-mark">♫ GYMDL</span>
  </main>
  <main v-else-if="authSessionUnavailable" class="login-screen">
    <div class="ambient" aria-hidden="true"><span class="orb orb-a" /><span class="orb orb-b" /></div>
    <section class="login-card" aria-labelledby="session-unavailable-title">
      <div class="login-mark"><span class="login-note">♫</span> GYMDL <small>音乐工作台</small></div>
      <p class="login-kicker">CONNECTION / SESSION CHECK</p>
      <h1 id="session-unavailable-title">暂时无法确认登录状态</h1>
      <p class="login-copy">无法确认登录状态，请检查服务连接后重试。</p>
      <n-button class="login-submit" type="primary" block size="large" :loading="authLoading" @click="refreshSession">
        重试连接
      </n-button>
    </section>
  </main>
  <main v-else-if="authRequired && !authenticated" class="login-screen">
    <div class="ambient" aria-hidden="true"><span class="orb orb-a" /><span class="orb orb-b" /></div>
    <section class="login-card">
      <div class="login-mark"><span class="login-note">♫</span> GYMDL <small>音乐工作台</small></div>
      <p class="login-kicker">YOUR PRIVATE MUSIC SPACE</p>
      <h1>让好音乐，有处安放</h1>
      <p class="login-copy">从发现一首好歌，到收藏整个音乐世界。登录，回到你的私人曲库。</p>
      <n-form @submit.prevent="handleLogin">
        <n-form-item label="用户名">
          <n-input v-model:value="username" autocomplete="username" placeholder="输入管理员用户名" @keyup.enter="handleLogin" />
        </n-form-item>
        <n-form-item label="密码">
          <n-input v-model:value="password" type="password" show-password-on="click" autocomplete="current-password" placeholder="输入密码" @keyup.enter="handleLogin" />
        </n-form-item>
        <n-button class="login-submit" type="primary" block size="large" :loading="loggingIn" @click="handleLogin">
          登录控制台
        </n-button>
      </n-form>
      <p class="login-footnote">仅供已授权的管理员访问</p>
    </section>
  </main>
  <div v-else class="app-shell">
    <aside v-if="!isCompactLayout" class="app-sider">
      <AppNavigation :auth-required="authRequired" :logging-out="loggingOut" @logout="handleLogout" />
    </aside>
    <div class="workspace-shell">
      <header class="workspace-header">
        <n-button v-if="isCompactLayout" quaternary circle aria-label="打开导航" @click="navigationOpen = true">
          <template #icon><n-icon><MenuOutline /></n-icon></template>
        </n-button>
        <div class="breadcrumb"><span>音乐空间</span><n-icon :size="12"><ChevronForwardOutline /></n-icon><strong>{{ pageTitle }}</strong></div>
        <div class="workspace-actions"><ThemeSwitcher /><span class="workspace-badge">个人工作台</span></div>
      </header>
      <main ref="contentElement" id="main-content" class="content-shell" tabindex="-1">
        <div class="content-frame">
          <router-view v-slot="{ Component, route }">
            <transition name="page-fade" mode="out-in">
              <KeepAlive include="Search,History,Files,Settings,Rediscover,Favorites,PlaylistDesc,AIPlaylist,Duplicates">
                <component :is="Component" :key="route.path" />
              </KeepAlive>
            </transition>
          </router-view>
        </div>
        <footer class="workspace-footer"><span>GYMDL</span><span>好音乐，值得好好收藏。</span></footer>
      </main>
    </div>
    <n-drawer v-model:show="navigationOpen" placement="left" :width="280" :trap-focus="true" :auto-focus="true" :close-on-esc="true">
      <n-drawer-content :body-content-style="{ padding: '0', height: '100%' }">
        <div class="mobile-nav-close"><n-button quaternary circle aria-label="关闭导航" @click="navigationOpen = false"><template #icon><n-icon><CloseOutline /></n-icon></template></n-button></div>
        <AppNavigation :auth-required="authRequired" :logging-out="loggingOut" @navigate="navigationOpen = false" @logout="handleLogout" />
      </n-drawer-content>
    </n-drawer>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { NButton, NForm, NFormItem, NInput, NDrawer, NDrawerContent, NIcon, useMessage } from 'naive-ui'
import { MenuOutline, ChevronForwardOutline, CloseOutline } from '@vicons/ionicons5'
import AppNavigation from './AppNavigation.vue'
import ThemeSwitcher from './ThemeSwitcher.vue'
import { navigationGroups } from '../navigation'
import { getAuthSession, login, logout } from '../api'
import TaskNotificationBridge from './TaskNotificationBridge.vue'

const route = useRoute()
const message = useMessage()
const authLoading = ref(true)
const authRequired = ref(false)
const authenticated = ref(true)
const authSessionUnavailable = ref(false)
const loggingIn = ref(false)
const loggingOut = ref(false)
const username = ref('')
const password = ref('')
const isCompactLayout = ref(false)
const compactQuery = typeof window !== 'undefined' ? window.matchMedia('(max-width: 900px)') : null

function updateCompactLayout() {
  isCompactLayout.value = compactQuery?.matches ?? false
}

const navigationOpen = ref(false)
const contentElement = ref<HTMLElement | null>(null)
const pageTitle = computed(() => navigationGroups.flatMap((group) => group.items).find((item) => item.path === route.path)?.label || '音乐空间')
watch(() => route.path, async () => {
  navigationOpen.value = false
  await nextTick()
  contentElement.value?.scrollTo({ top: 0, behavior: 'instant' })
})
watch(isCompactLayout, (compact) => { if (!compact) navigationOpen.value = false })

async function refreshSession() {
  authLoading.value = true
  try {
    const response = await getAuthSession()
    if (response.code !== 200 || !response.data) {
      throw new Error(response.message || '登录状态接口返回异常')
    }
    authRequired.value = !!response.data.auth_enabled
    authenticated.value = !authRequired.value || !!response.data.authenticated
    authSessionUnavailable.value = false
  } catch {
    // Fail closed: do not render the console until the auth mode is known.
    authRequired.value = true
    authenticated.value = false
    authSessionUnavailable.value = true
  } finally {
    authLoading.value = false
  }
}

async function handleLogin() {
  if (loggingIn.value) return
  if (!username.value.trim() || !password.value) {
    message.warning('请输入用户名和密码')
    return
  }
  loggingIn.value = true
  try {
    const response = await login(username.value.trim(), password.value)
    if (response.code === 200 && response.data?.authenticated) {
      authenticated.value = true
      password.value = ''
      message.success('登录成功')
    } else {
      message.error(response.message || '登录失败')
    }
  } catch {
    message.error('登录失败，无法连接服务，请稍后重试')
  } finally {
    loggingIn.value = false
  }
}

async function handleLogout() {
  if (loggingOut.value) return
  loggingOut.value = true
  try {
    const response = await logout()
    if (response.code !== 200) {
      message.error(response.message || '退出登录失败，请重试')
      return
    }
    authenticated.value = false
    username.value = ''
    password.value = ''
    message.success('已退出登录')
  } catch {
    message.error('退出登录失败，无法连接服务，请重试')
  } finally {
    loggingOut.value = false
  }
}

function handleUnauthorized() {
  if (!authRequired.value) return
  authenticated.value = false
  message.warning('登录已失效，请重新登录')
}

onMounted(() => {
  updateCompactLayout()
  compactQuery?.addEventListener('change', updateCompactLayout)
  refreshSession()
  window.addEventListener('gymdl:unauthorized', handleUnauthorized)
})
onUnmounted(() => {
  compactQuery?.removeEventListener('change', updateCompactLayout)
  window.removeEventListener('gymdl:unauthorized', handleUnauthorized)
})
</script>

<style scoped>
.app-shell { height: 100vh; height: 100dvh; display: flex; overflow: hidden; background: var(--page); }
.app-sider { flex: 0 0 236px; width: 236px; border-right: 1px solid var(--line); z-index: 20; }
.workspace-shell { display: flex; flex-direction: column; flex: 1; min-width: 0; }
.workspace-header { flex-shrink: 0; height: 72px; display: flex; align-items: center; gap: 14px; padding: 0 36px; border-bottom: 1px solid var(--line); background: var(--sidebar); }
.breadcrumb { display: flex; align-items: center; gap: 12px; color: var(--text-muted); font-size: 12px; }
.breadcrumb strong { font-weight: 500; color: var(--text-primary); }
.workspace-actions { display: flex; gap: 20px; align-items: center; margin-left: auto; }
.workspace-badge { border-left: 1px solid var(--line); padding-left: 20px; color: var(--text-muted); font-size: 11px; }
.content-shell { flex: 1; min-height: 0; overflow: auto; display: flex; flex-direction: column; outline: none; }
.content-frame { flex: 1; width: 100%; max-width: 1560px; margin: 0 auto; padding: 36px clamp(24px, 3vw, 48px) 48px; }
.workspace-footer { display: flex; justify-content: space-between; gap: 16px; padding: 20px 36px; color: var(--text-muted); font-size: 10px; }
.workspace-footer > span:first-child { font-weight: 650; letter-spacing: .14em; }
.page-fade-enter-active, .page-fade-leave-active { transition: opacity .16s ease, transform .22s var(--ease); }
.page-fade-enter-from { opacity: 0; transform: translateY(6px); }
.page-fade-leave-to { opacity: 0; transform: translateY(-3px); }
.mobile-nav-close { position: absolute; z-index: 1; top: 10px; right: 10px; }
.skip-link { position: fixed; top: -80px; left: 16px; z-index: 9999; padding: 12px 18px; border-radius: 10px; background: var(--accent); color: var(--on-accent); }
.skip-link:focus { top: 12px; }
.login-theme { position: fixed; top: 24px; right: 28px; z-index: 2; }
.login-screen, .auth-loading { position: relative; box-sizing: border-box; min-height: 100vh; min-height: 100dvh; display: grid; place-items: center; padding: 80px 24px; overflow: hidden; background: var(--page); }
.ambient { position: absolute; inset: 0; overflow: hidden; pointer-events: none; background: radial-gradient(ellipse at 16% 12%, rgba(var(--accent-rgb), .06), transparent 55%); }
.orb { position: absolute; border: 1px solid var(--line); border-radius: 50%; width: 700px; height: 700px; right: -300px; bottom: -450px; }
.orb-b { width: 540px; height: 540px; right: -220px; bottom: -370px; }
.login-card { position: relative; z-index: 1; min-width: 0; width: min(100%, 450px); padding: 40px; border: 1px solid var(--line); border-radius: 24px; background: var(--surface); box-shadow: var(--shadow-raised); animation: content-in .5s var(--ease); }
.login-mark { display: flex; align-items: center; gap: 10px; color: var(--text-primary); font-size: 16px; font-weight: 700; letter-spacing: .08em; }
.login-mark small { margin-left: auto; color: var(--text-muted); font-size: 10px; font-weight: 400; letter-spacing: .02em; }
.login-note { display: grid; place-items: center; width: 32px; height: 32px; border-radius: 10px; background: var(--accent); color: var(--on-accent); font-size: 21px; }
.login-kicker { margin: 42px 0 12px; color: var(--accent); font-size: 9px; font-weight: 600; letter-spacing: .18em; }
.login-card h1 { margin: 0; color: var(--text-primary); font-size: 26px; font-weight: 600; letter-spacing: -.04em; }
.login-copy { margin: 14px 0 30px; color: var(--text-secondary); font-size: 12px; line-height: 1.9; }
.login-submit { margin-top: 10px; }
.login-footnote { margin: 26px 0 0; color: var(--text-muted); font-size: 10px; text-align: center; }
.auth-loader-mark { position: relative; z-index: 1; color: var(--accent); font-size: 14px; font-weight: 650; letter-spacing: .16em; }
@media (max-width: 900px) { .workspace-header { padding: 0 20px; height: 64px; } .content-frame { padding: 26px 20px 36px; } }
@media (max-width: 540px) { .workspace-badge, .breadcrumb > span, .breadcrumb > .n-icon { display: none; } .workspace-header { padding: 0 14px; gap: 8px; } .content-frame { padding: 24px 16px 32px; } .workspace-footer { padding: 18px 16px; } .login-card { padding: 28px 24px; } .login-card h1 { font-size: 24px; } }
</style>
