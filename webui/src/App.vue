<template>
  <n-config-provider :theme="resolvedTheme === 'dark' ? darkTheme : null" :theme-overrides="themeOverrides" :locale="zhCN" :date-locale="dateZhCN">
    <n-message-provider placement="bottom" :max="4">
      <n-dialog-provider>
        <WebUiShell />
      </n-dialog-provider>
    </n-message-provider>
  </n-config-provider>
</template>

<script setup lang="ts">
import { computed, onUnmounted } from 'vue'
import { NConfigProvider, NMessageProvider, NDialogProvider, darkTheme, zhCN, dateZhCN } from 'naive-ui'
import type { GlobalThemeOverrides } from 'naive-ui'
import WebUiShell from './components/WebUiShell.vue'
import { initializeTheme, useTheme } from './composables/useTheme'
import './styles/theme.css'

const disposeTheme = initializeTheme()
onUnmounted(disposeTheme)
const { resolvedTheme } = useTheme()
const themeOverrides = computed<GlobalThemeOverrides>(() => {
  const dark = resolvedTheme.value === 'dark'
  return {
    common: {
      primaryColor: dark ? '#91d6b3' : '#127567',
      primaryColorHover: dark ? '#b0e8cb' : '#0e655a',
      primaryColorPressed: dark ? '#76bd97' : '#0a564d',
      primaryColorSuppl: dark ? '#91d6b3' : '#127567',
      bodyColor: dark ? '#101716' : '#f7f9fa',
      cardColor: dark ? '#18201f' : '#ffffff',
      modalColor: dark ? '#18201f' : '#ffffff',
      popoverColor: dark ? '#18201f' : '#ffffff',
      tableColor: dark ? '#18201f' : '#ffffff',
      borderColor: dark ? '#2b3a32' : '#e2e9e7',
      textColorBase: dark ? '#e8f0ed' : '#182b2a',
      textColor1: dark ? '#e8f0ed' : '#182b2a',
      textColor2: dark ? '#b2c2bb' : '#506561',
      textColor3: dark ? '#8a9e94' : '#6b7d79',
      borderRadius: '10px',
      borderRadiusSmall: '7px',
      fontFamily: '-apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Noto Sans SC", "Microsoft YaHei", sans-serif',
    },
    Button: { heightMedium: '38px', heightLarge: '44px', fontWeight: '500' },
    Input: { heightMedium: '38px', heightLarge: '44px' },
    Card: { paddingMedium: '22px', borderRadius: '16px' },
    DataTable: { tdPaddingMedium: '15px 16px', thPaddingMedium: '13px 16px' },
  }
})
</script>
