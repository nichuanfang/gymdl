<template>
  <div class="navigation-shell">
    <router-link to="/" class="brand-lockup" @click="$emit('navigate')" aria-label="GYMDL 首页">
      <span class="brand-symbol"><n-icon :size="23"><MusicalNotesOutline /></n-icon></span>
      <span class="brand-copy">GYMDL<small>私人音乐工作台</small></span>
    </router-link>
    <nav class="navigation-scroll" aria-label="主导航">
      <section v-for="group in navigationGroups" :key="group.label" class="navigation-group">
        <p>{{ group.label }}</p>
        <router-link v-for="item in group.items" :key="item.path" :to="item.path" class="navigation-item"
          :class="{ 'is-active': route.path === item.path }" :aria-current="route.path === item.path ? 'page' : undefined" @click="$emit('navigate')">
          <n-icon :size="18"><component :is="item.icon" /></n-icon>
          <span>{{ item.label }}</span>
          <span v-if="route.path === item.path" class="active-dot" />
        </router-link>
      </section>
    </nav>
    <footer class="navigation-footer">
      <span class="profile-mark"><n-icon :size="19"><PersonOutline /></n-icon></span>
      <span class="profile-copy">我的音乐空间<small>{{ authRequired ? '管理员已登录' : '本地控制台' }}</small></span>
      <n-button v-if="authRequired" quaternary circle size="small" :loading="loggingOut" aria-label="退出登录" title="退出登录" @click="$emit('logout')">
        <template #icon><n-icon><LogOutOutline /></n-icon></template>
      </n-button>
    </footer>
  </div>
</template>

<script setup lang="ts">
import { useRoute } from 'vue-router'
import { NButton, NIcon } from 'naive-ui'
import { LogOutOutline, MusicalNotesOutline, PersonOutline } from '@vicons/ionicons5'
import { navigationGroups } from '../navigation'
defineProps<{ authRequired: boolean; loggingOut: boolean }>()
defineEmits<{ navigate: []; logout: [] }>()
const route = useRoute()
</script>

<style scoped>
.navigation-shell { height: 100%; display: flex; flex-direction: column; background: var(--sidebar); }
.brand-lockup { display: flex; gap: 12px; align-items: center; padding: 28px 24px; color: var(--text-primary); text-decoration: none; flex-shrink: 0; }
.brand-symbol { display: grid; place-items: center; width: 40px; height: 40px; border-radius: 13px; color: var(--on-accent); background: var(--accent); box-shadow: 0 4px 12px rgba(var(--accent-rgb), .14); }
.brand-copy { font-size: 19px; font-weight: 720; letter-spacing: .06em; line-height: 1.15; }
.brand-copy small { display: block; margin-top: 6px; color: var(--text-muted); font-weight: 400; letter-spacing: .05em; font-size: 10px; }
.navigation-scroll { flex: 1; min-height: 0; overflow-y: auto; padding: 0 14px 20px; }
.navigation-group + .navigation-group { margin-top: 22px; }
.navigation-group > p { padding: 0 13px; margin: 0 0 8px; font-size: 10px; font-weight: 500; letter-spacing: .09em; color: var(--text-muted); }
.navigation-item { position: relative; display: flex; align-items: center; gap: 12px; min-height: 39px; padding: 0 13px; margin: 3px 0; border-radius: 9px; color: var(--text-secondary); text-decoration: none; font-size: 12px; transition: background .18s, color .18s, transform .2s var(--ease); }
.navigation-item:hover { color: var(--text-primary); background: var(--surface-soft); transform: translateX(2px); }
.navigation-item.is-active { color: var(--accent); background: var(--accent-soft); font-weight: 600; }
.active-dot { width: 5px; height: 5px; border-radius: 50%; background: var(--accent); margin-left: auto; }
.navigation-footer { flex-shrink: 0; display: flex; align-items: center; gap: 10px; margin: 0 20px; padding: 19px 0; border-top: 1px solid var(--line); }
.profile-mark { display: grid; place-items: center; width: 34px; height: 34px; border: 1px solid var(--line); border-radius: 50%; background: var(--surface); color: var(--text-secondary); }
.profile-copy { flex: 1; font-size: 11px; color: var(--text-primary); }
.profile-copy small { display: block; font-size: 10px; color: var(--text-muted); margin-top: 4px; }
</style>
