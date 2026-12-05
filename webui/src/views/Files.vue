<template>
  <section class="files-page">
    <PageHeading eyebrow="LIBRARY / TIDY DESTINATION" title="文件库">
      <template #actions>
        <n-tag v-if="target" :bordered="false" type="info">{{ target === 'webdav' ? 'WebDAV 整理目录' : '本地整理目录' }}</n-tag>
      </template>
    </PageHeading>

    <n-space vertical :size="14">
      <div class="path-toolbar">
        <n-button quaternary size="small" @click="goUp" :disabled="!currentPath || !!appliedQuery">← 上级</n-button>
        <nav class="file-breadcrumbs" aria-label="目录路径">
          <button type="button" @click="enterDirectory('/')">文件库</button>
          <template v-for="part in pathParts" :key="part.path"><span>/</span><button type="button" @click="enterDirectory(part.path)">{{ part.name }}</button></template>
        </nav>
      </div>

      <n-card size="small" :bordered="false" class="search-card">
        <n-space align="center" :size="9" wrap>
          <n-input-group class="library-search">
            <n-input v-model:value="queryDraft" clearable placeholder="搜索歌曲名、歌手或专辑" @keyup.enter="searchLibrary" />
            <n-button type="primary" :loading="searching" :disabled="loading" @click="searchLibrary">搜索文件库</n-button>
          </n-input-group>
          <n-select v-model:value="fieldDraft" :options="fieldOptions" class="field-select" />
          <n-button quaternary :disabled="!appliedQuery && !queryDraft" @click="clearSearch">清除搜索</n-button>
        </n-space>
        <div v-if="appliedQuery" class="search-hint">
          在 <strong>{{ currentPath ? `/${currentPath}` : '整理目录根目录' }}</strong> 及其子目录中搜索“{{ appliedQuery }}”，按更新时间从新到旧排列。
        </div>
      </n-card>

      <div class="quick-filters" role="toolbar" aria-label="文件库快速筛选">
        <button v-for="item in quickFilters" :key="item.value" type="button" class="quick-filter"
                :class="{ active: quickFilter === item.value }" @click="setQuickFilter(item.value)">
          {{ item.label }}<span v-if="item.count !== undefined" class="quick-count">{{ item.count }}</span>
        </button>
        <n-select v-model:value="sortOrder" :options="sortOptions" size="small" class="sort-select" aria-label="文件排序" />
        <span class="quick-summary">{{ summaryText }}</span>
      </div>

      <n-alert v-if="truncated" type="warning" :show-icon="false">
        当前搜索结果过多，仅展示更新时间较新的前 {{ maxResults }} 个文件；可进入更具体的目录缩小范围。
      </n-alert>
      <n-alert v-if="pendingUploads.length > 0" type="warning" :show-icon="false">
        <div class="pending-heading">
          <span>{{ pendingUploads.length }} 个文件还在本地待上传队列，会自动补传。</span>
          <n-button size="tiny" @click="refreshPending">刷新</n-button>
        </div>
        <ul class="pending-list">
          <li v-for="item in pendingUploads.slice(0, 5)" :key="item.id">
            {{ item.file_name }} · {{ item.attempts }} 次尝试
            <span v-if="item.last_error" class="pending-error">{{ item.last_error }}</span>
          </li>
        </ul>
      </n-alert>
      <n-alert v-if="loadError" type="error" :show-icon="false">
        <n-space justify="space-between" align="center">
          <span>{{ loadError }}</span>
          <n-button size="tiny" @click="load(currentPath || '/')">重试</n-button>
        </n-space>
      </n-alert>
      <n-data-table
        v-if="filteredEntries.length > 0 || ((loading || searching) && !loadError)"
        :columns="columns"
        :data="visibleEntries"
        :loading="loading || searching"
        :bordered="false"
        :row-key="(row: FileEntry) => row.path"
        :scroll-x="1120"
      />
      <div v-if="filteredEntries.length" class="file-pagination">
        <span class="list-pagination-summary">共 {{ filteredEntries.length }} 项</span>
        <n-pagination v-model:page="filePage" v-model:page-size="filePageSize" :page-sizes="[25, 50, 100]" show-size-picker :page-slot="5" :item-count="filteredEntries.length" />
      </div>
      <n-empty
        v-if="!loading && !searching && !loadError && filteredEntries.length === 0"
        style="margin-top: 44px"
        :description="emptyDescription"
      >
        <template #extra>
          <n-button v-if="quickFilter !== 'all' && entries.length > 0" size="small" @click="setQuickFilter('all')">查看全部</n-button>
          <n-button v-else-if="appliedQuery" size="small" @click="clearSearch">清除搜索条件</n-button>
          <n-button v-else-if="!currentPath" size="small" type="primary" @click="$router.push('/search')">去搜索下载</n-button>
        </template>
      </n-empty>
    </n-space>

    <n-modal v-model:show="previewOpen" preset="card" :title="selectedFile?.name || '音频预览'" class="preview-modal" :bordered="false">
      <div class="preview-body">
        <div class="preview-art">♫</div>
        <p class="preview-name">{{ selectedFile?.name }}</p>
        <p class="preview-subtitle">{{ selectedFile?.ext?.replace('.', '').toUpperCase() }} · {{ selectedFile ? formatSize(selectedFile.size) : '' }}</p>
        <audio
          v-if="selectedFile"
          :key="previewUrl"
          ref="audioElement"
          class="audio-player"
          :src="previewUrl"
          controls
          preload="metadata"
          @canplay="playbackError = false"
          @error="playbackError = true"
        />
        <n-alert v-if="playbackError" type="warning" :show-icon="false" style="margin-top: 14px">
          浏览器无法预览此格式或音频服务暂不可用，可下载原文件后使用本地播放器打开。
        </n-alert>
        <n-space justify="center" style="margin-top: 16px">
          <n-button tag="a" :href="previewUrl" :download="selectedFile?.name" secondary>下载原文件</n-button>
        </n-space>
      </div>
    </n-modal>
  </section>
</template>

<script setup lang="ts">
import { ref, computed, h, nextTick, watch, onActivated, onDeactivated } from 'vue'
import {
  NDataTable, NPagination, NButton, NSpace, NInput, NInputGroup, NSelect, NEmpty, NTag, NModal, NAlert, NPopconfirm, NCard, NTooltip, useMessage,
} from 'naive-ui'
import type { DataTableColumns } from 'naive-ui'
import { listFiles, getFileStreamUrl, deleteFile, getPendingWebDAVUploads } from '../api'
import PageHeading from '../components/PageHeading.vue'
import type { FileEntry, PendingWebDAVUpload } from '../types'

defineOptions({ name: 'Files' })

const message = useMessage()
const loading = ref(true)
const searching = ref(false)
const loadError = ref('')
const entries = ref<FileEntry[]>([])
const filePage = ref(1)
const filePageSize = ref(50)
const visibleEntries = computed(() => {
  const start = (filePage.value - 1) * filePageSize.value
  return sortedEntries.value.slice(start, start + filePageSize.value)
})
const currentPath = ref('')
const queryDraft = ref('')
const fieldDraft = ref('all')
const appliedQuery = ref('')
const appliedField = ref('all')
const target = ref<'local' | 'webdav' | ''>('')
const truncated = ref(false)
const pendingUploads = ref<PendingWebDAVUpload[]>([])
const maxResults = 5000
const quickFilter = ref<'all' | 'recent' | 'lossless' | 'large'>('all')
const lastPathKey = 'gymdl_files_path'
let loadVersion = 0
const loadedAt = ref(0)
const loadedKey = ref('')
const fileFreshMs = 30_000
const previewOpen = ref(false)
const audioElement = ref<HTMLAudioElement | null>(null)
const selectedFile = ref<FileEntry | null>(null)
const playbackError = ref(false)
const previewUrl = computed(() => selectedFile.value ? getFileStreamUrl(selectedFile.value.path) : '')
const fieldOptions = [
  { label: '全部信息', value: 'all' },
  { label: '歌曲名称', value: 'song' },
  { label: '歌手', value: 'artist' },
  { label: '专辑', value: 'album' },
]
const libraryStats = computed(() => {
  let audio = 0
  let recent = 0
  let lossless = 0
  let large = 0
  let size = 0
  for (const entry of entries.value) {
    if (entry.is_dir) continue
    audio++
    size += entry.size
    if (isRecent(entry)) recent++
    if (isLossless(entry)) lossless++
    if (entry.size > 30 * 1024 * 1024) large++
  }
  return { audio, recent, lossless, large, size }
})
const quickFilters = computed(() => [
  { label: '全部', value: 'all' as const, count: libraryStats.value.audio },
  { label: '最近 7 天', value: 'recent' as const, count: libraryStats.value.recent },
  { label: '无损', value: 'lossless' as const, count: libraryStats.value.lossless },
  { label: '大于 30 MB', value: 'large' as const, count: libraryStats.value.large },
])
const filteredEntries = computed(() => {
  if (quickFilter.value === 'all') return entries.value
  return entries.value.filter((entry) => {
    if (entry.is_dir) return quickFilter.value === 'all'
    if (quickFilter.value === 'recent') return isRecent(entry)
    if (quickFilter.value === 'lossless') return isLossless(entry)
    return entry.size > 30 * 1024 * 1024
  })
})
const sortOrder = ref('newest')
const sortOptions = [{ label: '最近更新', value: 'newest' }, { label: '名称 A–Z', value: 'name' }, { label: '文件从大到小', value: 'size' }]
const sortedEntries = computed(() => [...filteredEntries.value].sort((a, b) => {
  if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1
  if (sortOrder.value === 'name') return a.name.localeCompare(b.name, 'zh-CN', { numeric: true })
  if (sortOrder.value === 'size') return b.size - a.size
  return (Date.parse(b.mod_time) || 0) - (Date.parse(a.mod_time) || 0)
}))
const pathParts = computed(() => {
  const parts = currentPath.value.split('/').filter(Boolean)
  return parts.map((name, index) => ({ name, path: parts.slice(0, index + 1).join('/') }))
})
watch([sortOrder, filePageSize], () => { filePage.value = 1 })
const summaryText = computed(() => {
  const directories = entries.value.filter((entry) => entry.is_dir).length
  if (loading.value && entries.value.length === 0) return '正在读取目录…'
  const { audio, size } = libraryStats.value
  if (!audio && directories > 0) return `${directories} 个文件夹，这一层没有音频`
  if (!audio) return '当前目录暂无音频'
  return directories > 0 ? `${audio} 首 · ${formatSize(size)} · ${directories} 个文件夹` : `${audio} 首 · ${formatSize(size)}`
})
const emptyDescription = computed(() => {
  if (quickFilter.value !== 'all' && entries.value.length > 0) return '这个筛选下没有文件'
  if (appliedQuery.value) return '当前目录及其子目录没有匹配的音频文件'
  return currentPath.value ? '此目录为空' : '整理目录为空'
})

const parentPath = computed(() => {
  const parts = currentPath.value.split('/').filter(Boolean)
  parts.pop()
  return parts.join('/')
})

function formatSize(value: number): string {
  if (value < 1024) return `${value} B`
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`
  if (value < 1024 ** 3) return `${(value / 1024 ** 2).toFixed(1)} MB`
  return `${(value / 1024 ** 3).toFixed(2)} GB`
}
function formatTime(value?: string): string {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString('zh-CN', { hour12: false })
}
function isRecent(entry: FileEntry) {
  const time = new Date(entry.mod_time).getTime()
  return Number.isFinite(time) && Date.now() - time <= 7 * 24 * 60 * 60 * 1000
}
function isLossless(entry: FileEntry) {
  return ['.flac', '.wav', '.alac', '.ape'].includes(entry.ext.toLowerCase())
}
function browseKey(path: string) {
  return `${path.replace(/^\/+|\/+$/g, '')}|${appliedQuery.value}|${appliedField.value}`
}
function setQuickFilter(value: 'all' | 'recent' | 'lossless' | 'large') {
  quickFilter.value = value
  filePage.value = 1
}
function preview(entry: FileEntry) {
  selectedFile.value = entry
  playbackError.value = false
  previewOpen.value = true
  void nextTick(() => audioElement.value?.play().catch((error: DOMException) => {
    if (error.name !== 'NotAllowedError') playbackError.value = true
  }))
}
function enterDirectory(path: string) {
  queryDraft.value = ''
  appliedQuery.value = ''
  fieldDraft.value = 'all'
  appliedField.value = 'all'
  void load(path)
}

const columns: DataTableColumns<FileEntry> = [
  {
    title: '名称', key: 'name', minWidth: 220,
    render: (row) => row.is_dir
      ? h('button', { class: 'directory-link', type: 'button', onClick: () => enterDirectory(row.path) }, `▸  ${row.name}`)
      : h(NTooltip, { trigger: 'hover' }, {
          trigger: () => h('span', { class: 'file-name' }, `♫  ${row.name}`),
          default: () => [row.artist, row.album].filter(Boolean).join(' · ') || row.path,
        }),
  },
  {
    title: '歌手', key: 'artist', width: 145, ellipsis: { tooltip: true },
    render: (row) => row.is_dir ? '—' : (row.artist || '—'),
  },
  {
    title: '专辑', key: 'album', width: 145, ellipsis: { tooltip: true },
    render: (row) => row.is_dir ? '—' : (row.album || '—'),
  },
  { title: '整理路径', key: 'path', width: 250, ellipsis: { tooltip: true }, render: (row) => row.is_dir ? '—' : row.path },
  { title: '大小', key: 'size', width: 100, render: (row) => row.is_dir ? '—' : formatSize(row.size) },
  { title: '格式', key: 'ext', width: 75, render: (row) => row.is_dir ? '' : row.ext.replace('.', '').toUpperCase() },
  { title: '更新时间', key: 'mod_time', width: 160, render: (row) => formatTime(row.mod_time) },
  {
    title: '操作', key: 'actions', width: 145, fixed: 'right',
    render: (row) => row.is_dir ? null : h(NSpace, { size: 4, wrap: false }, {
      default: () => [
        h(NButton, { size: 'small', quaternary: true, type: 'primary', onClick: () => preview(row) }, { default: () => '播放' }),
        h(NPopconfirm, {
          positiveText: '删除', negativeText: '取消', onPositiveClick: () => void handleDelete(row),
        }, {
          trigger: () => h(NButton, { size: 'small', quaternary: true, type: 'error' }, { default: () => '删除' }),
          default: () => `确定从${target.value === 'webdav' ? ' WebDAV ' : '本地 '}整理目录删除“${row.name}”吗？`,
        }),
      ],
    }),
  },
]

async function load(path = '/', options: { showPageLoading?: boolean; preserveEntriesOnError?: boolean } = {}): Promise<boolean> {
  const version = ++loadVersion
  const showPageLoading = options.showPageLoading ?? true
  if (showPageLoading) loading.value = true
  loadError.value = ''
  try {
    const response = await listFiles(path, appliedQuery.value, appliedField.value)
    if (version !== loadVersion) return false
    if (response.code === 200 && response.data) {
      entries.value = response.data.entries || []
      filePage.value = 1
      currentPath.value = (response.data.path || '').replace(/^\/+|\/+$/g, '')
      try { localStorage.setItem(lastPathKey, currentPath.value || '/') } catch { /* Browsing does not depend on storage. */ }
      target.value = response.data.target || 'local'
      truncated.value = !!response.data.truncated
      loadedAt.value = Date.now()
      loadedKey.value = browseKey(currentPath.value)
      return true
    } else {
      if (!options.preserveEntriesOnError) entries.value = []
      loadError.value = response.message || '读取文件库失败'
      return false
    }
  } catch (error) {
    if (version !== loadVersion) return false
    if (!options.preserveEntriesOnError) entries.value = []
    loadError.value = error instanceof Error ? `读取文件库失败：${error.message}` : '读取文件库失败'
    return false
  } finally {
    if (version === loadVersion) loading.value = false
  }
}
async function searchLibrary() {
  if (loading.value || searching.value) return
  const previousQuery = appliedQuery.value
  const previousField = appliedField.value
  appliedQuery.value = queryDraft.value.trim()
  appliedField.value = fieldDraft.value
  searching.value = true
  const searchVersion = loadVersion + 1
  try {
    const loaded = await load(currentPath.value || '/', { showPageLoading: false, preserveEntriesOnError: true })
    if (!loaded && loadVersion === searchVersion) {
      appliedQuery.value = previousQuery
      appliedField.value = previousField
    }
  } finally {
    searching.value = false
  }
}
async function clearSearch() {
  queryDraft.value = ''
  appliedQuery.value = ''
  fieldDraft.value = 'all'
  appliedField.value = 'all'
  await load(currentPath.value || '/')
}
watch(previewOpen, (open) => {
  if (!open && audioElement.value) {
    audioElement.value.pause()
    audioElement.value.currentTime = 0
  }
})
function deactivateFiles() {
  previewOpen.value = false
  audioElement.value?.pause()
}
function goUp() { enterDirectory(parentPath.value || '/') }
async function handleDelete(row: FileEntry) {
  try {
    const response = await deleteFile(row.path)
    if (response.code === 200) {
      message.success('文件已删除')
      if (selectedFile.value?.path === row.path) previewOpen.value = false
      await load(currentPath.value || '/')
    } else message.error(response.message || '删除失败')
  } catch (error) {
    message.error(error instanceof Error ? `删除失败：${error.message}` : '删除失败')
  }
}

async function refreshPending() {
  try {
    const response = await getPendingWebDAVUploads()
    if (response.code === 200 && response.data) pendingUploads.value = response.data.items || []
  } catch {
    // 文件库本身仍可正常浏览，队列状态失败不覆盖当前错误提示。
  }
}

onActivated(() => {
  let remembered = currentPath.value || '/'
  try { remembered = currentPath.value || localStorage.getItem(lastPathKey) || '/' } catch { /* Use the current directory. */ }
  const key = browseKey(currentPath.value || remembered)
  const fresh = entries.value.length > 0 && loadedKey.value === key && Date.now() - loadedAt.value < fileFreshMs
  if (!fresh) void load(remembered)
  void refreshPending()
})
onDeactivated(deactivateFiles)
</script>

<style scoped>
.files-page { max-width: 1480px; margin: 0 auto; }
.file-pagination { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 14px; margin-top: 14px; }
.path-toolbar { display: flex; align-items: center; gap: 10px; min-height: 32px; }
.path-chip { padding: 4px 10px; border: 1px solid var(--line); border-radius: 999px; color: var(--text-secondary); background: var(--surface); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11px; overflow-wrap: anywhere; }
.search-card { background: transparent; }
.library-search { width: min(100%, 520px); }
.field-select { width: 130px; }
.search-hint { margin-top: 10px; color: var(--text-muted); font-size: 11px; }
.search-hint strong { color: var(--text-secondary); font-weight: 500; }
.quick-filters { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; padding: 2px 0; }
.quick-filter { display: inline-flex; align-items: center; gap: 6px; min-height: 30px; padding: 4px 11px; border: 1px solid var(--line); border-radius: 999px; color: var(--text-muted); background: var(--surface); font-size: 11px; cursor: pointer; transition: color .22s var(--ease, ease), border-color .22s var(--ease, ease), background .22s var(--ease, ease), transform .22s var(--ease, ease); }
.quick-filter:hover { color: var(--text-primary); border-color: rgba(var(--accent-rgb), .35); transform: translateY(-1px); }
.quick-filter.active { color: var(--on-accent); border-color: var(--accent); background: var(--accent); }
.quick-count { min-width: 16px; padding: 0 5px; border-radius: 999px; background: rgba(var(--neutral-rgb), .1); font-size: 9px; line-height: 16px; text-align: center; }
.quick-filter.active .quick-count { background: rgba(var(--neutral-rgb), .13); }
.quick-summary { margin-left: auto; color: var(--text-muted); font-size: 10px; }
.pending-heading { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.pending-list { margin: 8px 0 0; padding-left: 18px; color: var(--text-secondary); font-size: 11px; }
.pending-list li { margin-top: 4px; overflow-wrap: anywhere; }
.pending-error { color: var(--warning); }
:global(.files-page .directory-link) { appearance: none; padding: 0; border: 0; background: transparent; color: var(--accent); cursor: pointer; font: inherit; text-align: left; }
:global(.files-page .directory-link:hover) { color: var(--accent); }
:global(.files-page .directory-link:focus-visible) { border-radius: 2px; outline: 2px solid var(--accent); outline-offset: 3px; }
.file-name { color: var(--text-primary); }
:global(.n-card.preview-modal) { width: min(520px, calc(100vw - 32px)); }
.preview-body { padding: 8px 4px 4px; text-align: center; }
.preview-art { display: grid; place-items: center; width: 112px; height: 112px; margin: 0 auto 18px; border: 1px solid rgba(var(--accent-rgb), .26); border-radius: 26px; color: var(--accent); background: radial-gradient(circle at 30% 25%, rgba(var(--accent-rgb), .22), var(--surface) 65%); font-size: 52px; }
.preview-name { margin: 0; color: var(--text-primary); font-size: 15px; font-weight: 600; overflow-wrap: anywhere; }
.preview-subtitle { margin: 7px 0 20px; color: var(--text-muted); font-size: 10px; letter-spacing: .12em; }
.audio-player { width: 100%; height: 42px; }
@media (prefers-reduced-motion: reduce) {
  .quick-filter:hover { transform: none; }
}
@media (max-width: 700px) {
  .library-search { width: 100%; }
  .field-select { width: 100%; }
}
.file-breadcrumbs { display: flex; flex-wrap: wrap; align-items: center; gap: 7px; min-width: 0; color: var(--text-muted); font-size: 11px; }
.file-breadcrumbs button { border: 0; padding: 4px; background: transparent; color: var(--text-secondary); font-size: 11px; overflow-wrap: anywhere; }
.file-breadcrumbs button:hover { color: var(--accent); }
.sort-select { width: 140px; margin-left: auto; }
@media (max-width: 600px) { .sort-select { margin-left: 0; } }
</style>
