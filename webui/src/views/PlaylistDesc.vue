<template>
  <section class="studio-page">
    <PageHeading eyebrow="LIBRARY / PLAYLIST NOTES" title="歌单描述">
      <template #actions>
        <n-button size="small" :loading="syncing" :disabled="loading || !!saving || batchSaving" @click="sync">同步歌单</n-button>
        <n-button size="small" quaternary :loading="loading" :disabled="!!saving || syncing || batchSaving" @click="load">刷新</n-button>
        <n-button v-if="dirtyCount" size="small" type="primary" :loading="batchSaving" :disabled="!!saving || loading || syncing" @click="saveAll">保存 {{ dirtyCount }} 项修改</n-button>
      </template>
    </PageHeading>

    <n-alert v-if="!loading && !synced" type="info" :show-icon="false">请先同步歌单。</n-alert>
    <n-alert v-if="error" type="error" :show-icon="false">{{ error }}</n-alert>

    <div class="list-toolbar">
      <n-input v-model:value="query" clearable placeholder="查找歌单名称或描述" aria-label="查找歌单" />
      <n-checkbox v-model:checked="onlyDirty">仅看未保存</n-checkbox>
      <span class="list-summary">{{ items.length }} 张歌单<template v-if="dirtyCount"> · {{ dirtyCount }} 项未保存</template></span>
    </div>
    <n-spin :show="loading">
      <div class="description-grid">
      <article v-for="item in visibleItems" :key="item.id" class="desc-card">
        <header>
          <h3>{{ item.name }}</h3>
          <span :class="{ 'over-limit': runeCount(drafts[item.id] ?? '') > 200 }">{{ runeCount(drafts[item.id] ?? '') }} / 200</span>
        </header>
        <n-input
          :value="drafts[item.id] ?? ''"
          type="textarea"
          :rows="3"
          :resizable="false"
          placeholder="歌单描述，最多 200 字"
          @update:value="updateDraft(item.id, $event)"
        />
        <div class="desc-actions">
          <span class="draft-state">{{ dirty(item) ? '有未保存的修改' : '已保存' }}</span>
          <n-button v-if="dirty(item)" size="small" quaternary :disabled="!!saving || batchSaving" @click="updateDraft(item.id, item.desc)">还原</n-button>
          <n-button size="small" type="primary" secondary :loading="saving === item.id" :disabled="!dirty(item) || !!saving || batchSaving" @click="save(item)">保存描述</n-button>
        </div>
      </article>
      </div>
      <n-empty v-if="!loading && !filteredItems.length && !error" :description="items.length ? '没有匹配的歌单，试试调整筛选条件' : '当前没有可编辑的歌单'" />
      <ListPagination v-model:page="page" v-model:page-size="pageSize" :total="total" unit="张歌单" />
    </n-spin>
  </section>
</template>

<script setup lang="ts">
import { computed, onActivated, onMounted, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NEmpty, NInput, NSpin, useMessage } from 'naive-ui'
import ListPagination from '../components/ListPagination.vue'
import { usePagination } from '../composables/usePagination'
import PageHeading from '../components/PageHeading.vue'
import { listPlaylistDescriptions, syncPlaylistCatalog, updatePlaylistDescription, type PlaylistDescription } from '../api'

defineOptions({ name: 'PlaylistDesc' })

const message = useMessage()
const items = ref<PlaylistDescription[]>([])
const drafts = ref<Record<string, string>>({})
const synced = ref(true)
const loading = ref(false)
const syncing = ref(false)
const saving = ref('')
const error = ref('')
const query = ref('')
const onlyDirty = ref(false)
const batchSaving = ref(false)
const dirtyCount = computed(() => items.value.filter(dirty).length)
const filteredItems = computed(() => {
  const q = query.value.trim().toLocaleLowerCase()
  return items.value.filter((item) => (!onlyDirty.value || dirty(item)) && (!q || `${item.name} ${drafts.value[item.id] ?? item.desc}`.toLocaleLowerCase().includes(q)))
})
const { page, pageSize, total, visibleItems } = usePagination(filteredItems, 6)
watch([query, onlyDirty], () => { page.value = 1 })
let skipActivate = true

function runeCount(value: string) {
  return Array.from(value.trim()).length
}
function dirty(item: PlaylistDescription) {
  return (drafts.value[item.id] ?? '') !== item.desc
}
function updateDraft(id: string, value: string) {
  drafts.value = { ...drafts.value, [id]: value }
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const response = await listPlaylistDescriptions()
    if (response.code !== 200 || !response.data) throw new Error(response.message || '读取歌单失败')
    const next = response.data.items || []
    const kept: Record<string, string> = {}
    for (const item of next) {
      const current = drafts.value[item.id]
      kept[item.id] = current !== undefined && current !== item.desc && items.value.some((row) => row.id === item.id && row.desc === item.desc)
        ? current
        : item.desc
    }
    items.value = next
    drafts.value = kept
    synced.value = !!response.data.synced
  } catch (err) {
    error.value = err instanceof Error ? err.message : '读取歌单失败'
  } finally {
    loading.value = false
  }
}

async function save(item: PlaylistDescription, quiet = false): Promise<boolean> {
  const desc = drafts.value[item.id] ?? ''
  if (runeCount(desc) > 200) {
    message.error('描述最多 200 字')
    return false
  }
  saving.value = item.id
  try {
    const response = await updatePlaylistDescription(item.id, desc)
    if (response.code !== 200 || !response.data) throw new Error(response.message || '保存失败')
    const saved = response.data.desc
    items.value = items.value.map((row) => row.id === item.id ? { ...row, desc: saved } : row)
    if (drafts.value[item.id] === desc) drafts.value = { ...drafts.value, [item.id]: saved }
    if (!quiet) message.success('描述已保存')
    return true
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
    return false
  } finally {
    saving.value = ''
  }
}

async function saveAll() {
  if (batchSaving.value || saving.value) return
  const changed = items.value.filter(dirty)
  if (changed.some((item) => runeCount(drafts.value[item.id] ?? '') > 200)) {
    message.error('存在超过 200 字的描述，请修改后再保存')
    return
  }
  batchSaving.value = true
  let saved = 0
  try {
    for (const item of changed) {
      if (!await save(item, true)) break
      saved++
    }
    if (saved) message.success(`已保存 ${saved} 张歌单的描述`)
  } finally { batchSaving.value = false }
}

async function sync() {
  syncing.value = true
  try {
    const response = await syncPlaylistCatalog()
    if (response.code !== 200 || !response.data) throw new Error(response.message || '同步失败')
    const result = response.data
    message.success(`同步完成：新增 ${result.added}，更新 ${result.updated}，停用 ${result.inactive}`)
    await load()
  } catch (err) {
    message.error(err instanceof Error ? err.message : '同步失败')
  } finally {
    syncing.value = false
  }
}

onMounted(() => {
  skipActivate = true
  void load()
})
onActivated(() => {
  if (skipActivate) {
    skipActivate = false
    return
  }
  const unsaved = items.value.some(dirty)
  if (!unsaved) void load()
})
</script>

<style scoped>
.studio-page { max-width: 1160px; margin: 0 auto; display: flex; flex-direction: column; gap: 12px; }
.desc-card {
  margin-bottom: 12px; padding: 22px; border: 1px solid var(--line); border-radius: 16px;
  background: var(--surface); }
.desc-card header, .desc-actions { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.desc-card h3 { margin: 0 0 10px; font-size: 16px; }
.desc-card header span { color: var(--text-muted); font-size: 12px; }
.description-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: start; gap: 16px; }
.desc-card { margin-bottom: 0; min-width: 0; box-shadow: var(--shadow); }
.desc-card h3 { overflow-wrap: anywhere; }
.desc-card header span { flex-shrink: 0; }
.desc-actions { margin-top: 16px; justify-content: flex-end; }
.draft-state { margin-right: auto; font-size: 10px; color: var(--text-muted); }
.over-limit { color: var(--danger) !important; }
@media (max-width: 800px) { .description-grid { grid-template-columns: 1fr; } }
</style>
