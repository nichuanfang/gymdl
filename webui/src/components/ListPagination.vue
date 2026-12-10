<template>
  <footer v-if="total" class="list-pagination">
    <span class="list-pagination-summary">共 {{ total }} {{ unit }} · {{ start }}–{{ Math.min(page * pageSize, total) }}</span>
    <n-pagination :page="page" :page-size="pageSize" :item-count="total" :page-sizes="[6, 12, 24, 48]" :page-slot="5" show-size-picker
      @update:page="$emit('update:page', $event)" @update:page-size="$emit('update:pageSize', $event)" />
  </footer>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { NPagination } from 'naive-ui'
const props = withDefaults(defineProps<{ page: number; pageSize: number; total: number; unit?: string }>(), { unit: '项' })
defineEmits<{ 'update:page': [value: number]; 'update:pageSize': [value: number] }>()
const start = computed(() => (props.page - 1) * props.pageSize + 1)
</script>
