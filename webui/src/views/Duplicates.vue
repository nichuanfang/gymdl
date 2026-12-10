<template>
  <section class="studio-page">
    <PageHeading eyebrow="LIBRARY / DUPLICATE REVIEW" title="重复歌曲">
      <template #actions>
        <n-button type="primary" :loading="starting || running" :disabled="running" @click="scan">
          {{ running ? '查重进行中' : '开始查重' }}
        </n-button>
      </template>
    </PageHeading>

    <n-alert type="info" :show-icon="false">选定保留版本，再勾选要删除的文件。</n-alert>
    <n-alert v-if="error" type="error" :show-icon="false">{{ error }}</n-alert>

    <n-card size="small" :bordered="false" class="studio-card">
      <p class="status-line">{{ statusText }}</p>
      <p v-if="report.skipped" class="studio-help">有 {{ report.skipped }} 个文件没能算出指纹，已跳过。</p>
      <p v-if="report.updated_at && report.status !== 'idle'" class="studio-help">更新于 {{ formatTime(report.updated_at) }}</p>
      <div class="count-row">
        <span>重复 {{ sameGroups.length }} 组</span>
        <span>相似 {{ similarGroups.length }} 组</span>
        <span v-if="conflictGroups.length">歌词冲突 {{ conflictGroups.length }} 组</span>
      </div>
    </n-card>

    <n-card v-if="conflictGroups.length" size="small" :bordered="false" class="studio-card">
      <header class="conflict-head">
        <n-tag :bordered="false" type="error">需要人工核对</n-tag>
        <span>音频指纹相同，歌词信息不一致。请试听核对。</span>
      </header>
      <ul>
        <li v-for="(group, index) in conflictGroups" :key="`conflict-${index}`">
          <div>
            <strong>{{ groupLabel(group, index) }}</strong>
            <p v-for="track in group.tracks" :key="track.path">
              {{ lyricLabel(track.lyric_evidence) }} · {{ track.path }}
            </p>
          </div>
        </li>
      </ul>
    </n-card>

    <div v-if="report.groups.length" class="list-toolbar">
      <n-input v-model:value="query" clearable placeholder="查找歌曲名称或文件路径" aria-label="筛选重复歌曲" />
      <n-select v-model:value="kindFilter" :options="kindOptions" aria-label="重复类型" />
      <span class="list-summary">匹配 {{ total }} 组</span>
    </div>
    <article v-for="{ group, index } in visibleItems" :key="`${group.kind}-${index}`" class="group-card">
      <header>
        <n-tag :bordered="false" :type="group.kind === 'same' ? 'success' : 'warning'">
          {{ group.kind === 'same' ? '重复' : '相似' }}
        </n-tag>
        <span>{{ group.kind === 'same' ? '同一段录音的不同文件' : '听起来接近，但没有并成重复' }}</span>
      </header>
      <ul>
        <li v-for="track in group.tracks" :key="track.path">
          <label class="choice">
            <input type="radio" :name="groupKey(group, index)" :value="track.path" :checked="keepOf[groupKey(group, index)] === track.path" @change="chooseKeep(group, index, track.path)" />
            留下
          </label>
          <div>
            <strong>{{ track.name || track.path }}</strong>
            <p>{{ track.path }}</p>
          </div>
          <label v-if="keepOf[groupKey(group, index)] !== track.path" class="choice">
            <input type="checkbox" :checked="isRemoved(group, index, track.path)" @change="toggleRemove(group, index, track.path)" />
            删除
          </label>
          <a :href="streamUrl(track.path)" target="_blank" rel="noopener noreferrer">试听</a>
        </li>
      </ul>
      <p v-if="group.kind !== 'same'" class="studio-help">请试听后勾选要删除的版本。</p>
      <n-button size="small" type="primary" :disabled="running || applying || !canApply(group, index)" :loading="applying" @click="apply(group, index)">
        留下所选
      </n-button>
    </article>

    <ListPagination v-model:page="groupPage" v-model:page-size="pageSize" :total="total" unit="组" />
    <n-empty v-if="report.groups.length && !total" description="没有匹配的结果，试试调整筛选条件" />
    <n-empty v-if="!running && report.status === 'done' && !report.groups.length" description="这次没有发现重复或相似的歌曲" />
  </section>
</template>

<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, ref, watch } from 'vue'
import { h } from 'vue'
import { NAlert, NButton, NCard, NEmpty, NInput, NSelect, NTag, useDialog, useMessage } from 'naive-ui'
import ListPagination from '../components/ListPagination.vue'
import { usePagination } from '../composables/usePagination'
import PageHeading from '../components/PageHeading.vue'
import { getFileStreamUrl, getLibraryDuplicates, keepLibraryDuplicate, startLibraryDuplicateScan, type LibraryDuplicateGroup, type LibraryDuplicateReport } from '../api'

defineOptions({ name: 'Duplicates' })

const message = useMessage()
const dialog = useDialog()
const starting = ref(false)
const applying = ref(false)
const error = ref('')
const keepOf = ref<Record<string, string>>({})
const removeOf = ref<Record<string, string[]>>({})
const report = ref<LibraryDuplicateReport>({ status: 'idle', scanned: 0, total: 0, skipped: 0, groups: [] })
let pollTimer: ReturnType<typeof setTimeout> | null = null
let disposed = false
let pageActive = true
let skipActivate = true

const query = ref('')
const kindFilter = ref('all')
const kindOptions = [{ label: '全部类型', value: 'all' }, { label: '仅重复录音', value: 'same' }, { label: '仅相似录音', value: 'similar' }]
const filteredGroups = computed(() => {
  const q = query.value.trim().toLocaleLowerCase()
  return report.value.groups.map((group, index) => ({ group, index })).filter(({ group }) =>
    (kindFilter.value === 'all' || group.kind === kindFilter.value) &&
    (!q || group.tracks.some((track) => `${track.name} ${track.path}`.toLocaleLowerCase().includes(q))))
})
const { page: groupPage, pageSize, total, visibleItems } = usePagination(filteredGroups, 6)
watch([query, kindFilter], () => { groupPage.value = 1 })
const running = computed(() => report.value.status === 'running')
const sameGroups = computed(() => (report.value.groups || []).filter((group) => group.kind === 'same'))
const similarGroups = computed(() => (report.value.groups || []).filter((group) => group.kind === 'similar'))
const conflictGroups = computed(() => report.value.lyric_conflicts || [])

function lyricLabel(evidence?: string) {
  if (evidence === 'present') return '有歌词'
  if (evidence === 'explicit_instrumental') return '纯音乐'
  return '歌词未知'
}
function groupLabel(group: LibraryDuplicateGroup, index: number) {
  const first = group.tracks?.[0]?.name || group.tracks?.[0]?.path || ''
  return `冲突 ${index + 1} · ${first}`
}
const statusText = computed(() => {
  const current = report.value
  if (current.status === 'running') return `正在比对 ${current.scanned} / ${current.total || '…'}`
  if (current.status === 'done') return `已完成，读过 ${current.scanned} 个文件`
  if (current.status === 'error') return current.error || '查重没有完成'
  return '还没有查过这套曲库'
})

function groupKey(group: LibraryDuplicateGroup, index: number) {
  return `${group.kind}-${index}-${(group.tracks || []).map((track) => track.path).join('|')}`
}
function chooseKeep(group: LibraryDuplicateGroup, index: number, path: string) {
  const key = groupKey(group, index)
  keepOf.value = { ...keepOf.value, [key]: path }
  removeOf.value = { ...removeOf.value, [key]: (removeOf.value[key] || []).filter((item) => item !== path) }
}
function isRemoved(group: LibraryDuplicateGroup, index: number, path: string) {
  return (removeOf.value[groupKey(group, index)] || []).includes(path)
}
function toggleRemove(group: LibraryDuplicateGroup, index: number, path: string) {
  const key = groupKey(group, index)
  const current = removeOf.value[key] || []
  const next = current.includes(path) ? current.filter((item) => item !== path) : [...current, path]
  removeOf.value = { ...removeOf.value, [key]: next }
}
function canApply(group: LibraryDuplicateGroup, index: number) {
  const key = groupKey(group, index)
  const keep = keepOf.value[key]
  const remove = (removeOf.value[key] || []).filter((path) => path && path !== keep)
  return Boolean(keep && remove.length)
}
function seedChoices(next: LibraryDuplicateReport) {
  const keep: Record<string, string> = {}
  const remove: Record<string, string[]> = {}
  for (const [index, group] of (next.groups || []).entries()) {
    const key = groupKey(group, index)
    const paths = (group.tracks || []).map((track) => track.path).filter(Boolean)
    if (!paths.length) continue
    keep[key] = keepOf.value[key] && paths.includes(keepOf.value[key]) ? keepOf.value[key] : paths[0]
    const previous = (removeOf.value[key] || []).filter((path) => path !== keep[key] && paths.includes(path))
    remove[key] = previous.length || group.kind !== 'same' ? previous : paths.filter((path) => path !== keep[key])
  }
  keepOf.value = keep
  removeOf.value = remove
}
function apply(group: LibraryDuplicateGroup, index: number) {
  const key = groupKey(group, index)
  const keep = keepOf.value[key]
  const remove = (removeOf.value[key] || []).filter((path) => path && path !== keep)
  if (!keep || !remove.length || applying.value) return
  const names = remove.map((path) => path.split('/').pop() || path).join('\n')
  dialog.warning({
    title: '留下这一版',
    content: () => h('div', { style: 'white-space: pre-line; line-height: 1.8' }, `留下\n${keep.split('/').pop() || keep}\n\n删除\n${names}\n\n曲库记录和向量会一起清掉。`),
    positiveText: '删除勾选的版本',
    negativeText: '取消',
    maskClosable: false,
    onPositiveClick: () => { void commitKeep(keep, remove) },
  })
}
async function commitKeep(keep: string, remove: string[]) {
  applying.value = true
  error.value = ''
  try {
    const response = await keepLibraryDuplicate(keep, remove)
    if (response.code !== 200) throw new Error(response.message || '没有删成')
    message.success('已留下所选版本')
    await refresh()
  } catch (err) {
    error.value = err instanceof Error ? err.message : '没有删成'
    message.error(error.value)
    await refresh()
  } finally {
    applying.value = false
  }
}
function streamUrl(path: string) {
  return getFileStreamUrl(path)
}
function formatTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN', { hour12: false })
}
function stopPoll() {
  if (pollTimer) clearTimeout(pollTimer)
  pollTimer = null
}
function schedule() {
  stopPoll()
  if (disposed || !pageActive || report.value.status !== 'running') return
  pollTimer = setTimeout(() => { void refresh() }, 2000)
}

async function refresh() {
  try {
    const response = await getLibraryDuplicates()
    if (response.code !== 200 || !response.data) throw new Error(response.message || '读取查重结果失败')
    report.value = { ...response.data, groups: response.data.groups || [] }
    seedChoices(report.value)
    error.value = report.value.status === 'error' ? (report.value.error || '查重没有完成') : ''
  } catch (err) {
    error.value = err instanceof Error ? err.message : '读取查重结果失败'
  } finally {
    schedule()
  }
}

async function scan() {
  if (running.value || starting.value) return
  starting.value = true
  error.value = ''
  try {
    const response = await startLibraryDuplicateScan()
    if (response.code === 200 && response.data) {
      report.value = { ...response.data, groups: response.data.groups || [] }
      seedChoices(report.value)
      schedule()
      return
    }
    if (response.code === 409) {
      message.info(response.message || '已有一次查重在进行')
      await refresh()
      return
    }
    throw new Error(response.message || '没有开始查重')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '没有开始查重')
  } finally {
    starting.value = false
  }
}

onMounted(() => {
  skipActivate = true
  void refresh()
})
onActivated(() => {
  pageActive = true
  if (skipActivate) {
    skipActivate = false
    return
  }
  void refresh()
})
onDeactivated(() => {
  pageActive = false
  stopPoll()
})
onUnmounted(() => {
  disposed = true
  stopPoll()
})
</script>

<style scoped>
.studio-page { max-width: 1160px; margin: 0 auto; display: flex; flex-direction: column; gap: 12px; }
.studio-card, .group-card {
  background: var(--surface); }
.group-card { padding: 14px 16px; border: 1px solid var(--line); border-radius: 16px; }
.group-card header, .count-row, .group-card li { display: flex; justify-content: space-between; gap: 12px; align-items: center; }
.group-card header span, .studio-help, .group-card p { color: var(--text-muted); font-size: 12px; }
.status-line { margin: 0; font-size: 16px; font-weight: 600; }
.studio-help { margin: 6px 0 0; }
.count-row { margin-top: 10px; color: var(--text-secondary); }
.group-card ul { margin: 10px 0 0; padding: 0; list-style: none; }
.group-card li { padding: 8px 0; border-top: 1px solid var(--line); }
.group-card strong { display: block; }
.group-card p { margin: 3px 0 0; overflow-wrap: anywhere; }
.group-card a { color: var(--accent); text-decoration: none; flex-shrink: 0; }
.group-card .n-button { margin-top: 12px; }
.choice { display: flex; align-items: center; gap: 6px; color: var(--text-primary); font-size: 13px; flex-shrink: 0; }
.conflict-head { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.conflict-head span { color: var(--text-muted); font-size: 12px; }
@media (max-width: 700px) {
  .group-card li { align-items: flex-start; }
}
</style>
