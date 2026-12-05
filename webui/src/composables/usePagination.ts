import { computed, ref, watch, type Ref } from 'vue'

export function usePagination<T>(items: Readonly<Ref<readonly T[]>>, defaultSize = 12) {
  const page = ref(1)
  const pageSize = ref(defaultSize)
  const total = computed(() => items.value.length)
  const pageCount = computed(() => Math.max(1, Math.ceil(total.value / pageSize.value)))
  const visibleItems = computed(() => items.value.slice((page.value - 1) * pageSize.value, page.value * pageSize.value))
  watch(pageSize, () => { page.value = 1 }, { flush: 'sync' })
  watch(pageCount, (count) => { page.value = Math.max(1, Math.min(page.value, count)) }, { flush: 'sync' })
  return { page, pageSize, total, visibleItems }
}
