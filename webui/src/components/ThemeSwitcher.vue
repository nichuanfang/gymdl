<template>
  <label class="theme-switcher">
    <n-icon :size="16"><component :is="icon" /></n-icon>
    <span class="sr-only">主题模式</span>
    <select :value="preference" aria-label="主题模式" @change="changeTheme">
      <option value="system">跟随系统</option>
      <option value="light">亮色模式</option>
      <option value="dark">暗色模式</option>
    </select>
    <n-icon :size="12" class="theme-chevron"><ChevronDownOutline /></n-icon>
  </label>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { NIcon } from 'naive-ui'
import { ChevronDownOutline, DesktopOutline, MoonOutline, SunnyOutline } from '@vicons/ionicons5'
import { useTheme, type ThemePreference } from '../composables/useTheme'

const { preference, setPreference } = useTheme()
const icon = computed(() => preference.value === 'system' ? DesktopOutline : preference.value === 'dark' ? MoonOutline : SunnyOutline)
function changeTheme(event: Event) {
  const value = (event.target as HTMLSelectElement).value
  if (['system', 'light', 'dark'].includes(value)) setPreference(value as ThemePreference)
}
</script>

<style scoped>
.theme-switcher { display: inline-flex; align-items: center; gap: 8px; position: relative; height: 36px; padding: 0 11px; border: 1px solid var(--line); border-radius: 10px; background: var(--surface); color: var(--text-secondary); transition: border-color .2s, box-shadow .2s; }
.theme-switcher:focus-within { outline: 2px solid var(--accent); outline-offset: 3px; }
.theme-switcher:hover { border-color: var(--line-strong); }
select { appearance: none; color: inherit; background: transparent; border: 0; outline: 0; font: inherit; font-size: 12px; padding: 0 18px 0 0; cursor: pointer; }
option { color: var(--text-primary); background: var(--surface); }
.theme-chevron { position: absolute; right: 10px; pointer-events: none; }
</style>
