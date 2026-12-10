import { computed, readonly, ref, watchEffect } from 'vue'

export type ThemePreference = 'system' | 'light' | 'dark'
const storageKey = 'gymdl_theme'
const systemQuery = window.matchMedia('(prefers-color-scheme: dark)')

function parsePreference(value: string | null): ThemePreference {
  return value === 'light' || value === 'dark' ? value : 'system'
}

function readPreference(): ThemePreference {
  try { return parsePreference(localStorage.getItem(storageKey)) } catch { return 'system' }
}

const preference = ref<ThemePreference>(readPreference())
const systemDark = ref(systemQuery.matches)
const resolvedTheme = computed(() => preference.value === 'system' ? (systemDark.value ? 'dark' : 'light') : preference.value)

function setPreference(value: ThemePreference) {
  preference.value = value
  try { localStorage.setItem(storageKey, value) } catch { /* The preference still applies for this session. */ }
}

export function initializeTheme() {
  const stop = watchEffect(() => {
    document.documentElement.dataset.theme = resolvedTheme.value
    document.documentElement.style.colorScheme = resolvedTheme.value
  }, { flush: 'sync' })
  const handleSystemChange = (event: MediaQueryListEvent) => { systemDark.value = event.matches }
  const handleStorage = (event: StorageEvent) => {
    try {
      if (event.storageArea === localStorage && (event.key === storageKey || event.key === null)) {
        preference.value = parsePreference(event.newValue)
      }
    } catch { /* Storage can be blocked by browser privacy settings. */ }
  }
  systemQuery.addEventListener('change', handleSystemChange)
  window.addEventListener('storage', handleStorage)
  return () => {
    stop()
    systemQuery.removeEventListener('change', handleSystemChange)
    window.removeEventListener('storage', handleStorage)
  }
}

export function useTheme() {
  return { preference: readonly(preference), resolvedTheme, setPreference }
}
