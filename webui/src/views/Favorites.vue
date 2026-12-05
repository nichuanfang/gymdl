<template>
  <section class="studio-page">
    <PageHeading eyebrow="DISCOVERY / FAVORITES" title="收藏同步">
      <template #actions>
        <n-button size="small" quaternary :loading="loading" @click="load()">刷新</n-button>
      </template>
    </PageHeading>

    <n-card size="small" :bordered="false" class="studio-card">
      <p class="studio-help intro-copy">{{ helpText }}</p>
      <div class="queue-row">
        <div class="queue-chips">
          <span v-if="!page?.queue.length" class="queue-chip quiet">队列空闲</span>
          <span v-for="item in page?.queue || []" :key="item.state" class="queue-chip">{{ item.count }} {{ item.label }}</span>
        </div>
        <div class="track-actions">
          <n-button v-if="page?.enabled" size="small" type="primary" secondary :loading="syncing" :disabled="acting" @click="syncNow">同步全部平台</n-button>
          <n-button size="small" quaternary :loading="refreshing" :disabled="acting" @click="refreshQueue">刷新状态</n-button>
          <n-button v-if="failedCount" size="small" secondary :loading="retrying" :disabled="acting" @click="retryFailed">入库异常重新排队</n-button>
        </div>
      </div>
    </n-card>

    <n-alert v-if="notice" :type="noticeType" :show-icon="false">{{ notice }}</n-alert>
    <n-alert v-if="error" type="error" :show-icon="false">{{ error }}</n-alert>

    <article v-for="item in platforms" :key="item.platform" class="track-card">
      <div class="track-copy">
        <span class="track-title">{{ item.label }}</span>
        <p>{{ item.state }}<template v-if="item.account"> · {{ item.account }}</template></p>
        <p class="track-meta">{{ item.last_sync ? `上次同步 ${item.last_sync}` : '还没有同步过' }}</p>
        <p v-if="item.error" class="track-note">同步异常：{{ item.error }}</p>
      </div>
      <div class="track-actions">
        <n-button
          size="small"
          :type="item.bound ? 'default' : 'primary'"
          :secondary="item.bound"
          :loading="previewing === item.platform"
          :disabled="acting && previewing !== item.platform"
          @click="readFavorites(item.platform)"
        >{{ item.bound ? '重新读取' : '读取收藏' }}</n-button>
        <n-button
          v-if="item.bound"
          size="small"
          quaternary
          :loading="pausing === item.platform"
          :disabled="acting"
          @click="togglePause(item)"
        >{{ item.paused ? '恢复' : '暂停' }}</n-button>
      </div>
    </article>

    <article v-if="preview" class="preview-panel">
      <div>
        <h3>确认 {{ platformLabel(preview.platform) }} 账号</h3>
        <p>账号 {{ preview.account || '未命名' }} · 读到 {{ preview.count }} 首收藏</p>
        <p class="studio-help">已有收藏不下载。{{ preview.enabled ? '绑定后自动同步新增收藏。' : '自动同步未开启。' }}</p>
      </div>
      <ul v-if="preview.samples?.length" class="sample-list">
        <li v-for="(song, index) in preview.samples" :key="`${song.title}-${index}`">
          <strong>{{ song.title }}</strong>
          <span>{{ song.artist || '未知歌手' }}</span>
        </li>
      </ul>
      <p v-else class="studio-help">这批收藏没有可展示的歌名。</p>
      <div class="track-actions">
        <n-button size="small" type="primary" :loading="binding" :disabled="acting" @click="bind(preview.token)">确认并建立基线</n-button>
        <n-button size="small" quaternary :disabled="binding" @click="preview = null">取消</n-button>
      </div>
    </article>

    <div v-if="page" class="queue-workspace">
      <div class="queue-tabs" role="group" aria-label="收藏队列分类">
        <button type="button" class="queue-tab" :class="{ active: queueMode === 'pending' }" :aria-pressed="queueMode === 'pending'" @click="queueMode = 'pending'">待确认 <span>{{ page.queue.find(item => item.state === 'needs_confirmation')?.count || 0 }}</span></button>
        <button type="button" class="queue-tab" :class="{ active: queueMode === 'failed' }" :aria-pressed="queueMode === 'failed'" @click="queueMode = 'failed'">入库异常 <span>{{ failedCount }}</span></button>
      </div>
      <div class="list-toolbar">
        <n-input v-model:value="queueQuery" clearable placeholder="查找歌曲、歌手或错误信息" aria-label="筛选收藏队列" />
        <n-select v-model:value="queuePlatform" :options="queuePlatformOptions" aria-label="筛选收藏平台" />
        <span class="list-summary">{{ queueLoading ? '正在读取…' : `匹配 ${total} 首` }}</span>
      </div>
      <n-alert v-if="queueError" type="error" :show-icon="false">{{ queueError }}</n-alert>
      <article v-for="job in visibleItems" :key="job.id" class="track-card queue-track">
        <div class="track-copy">
          <span class="track-title">{{ job.title || '未命名' }}</span>
          <p>{{ job.artist || '未知歌手' }} · {{ platformLabel(job.platform) }}</p>
          <p v-if="queueMode === 'failed'" class="track-note">{{ job.error || '没有留下失败原因。' }}</p>
        </div>
        <div v-if="queueMode === 'pending'" class="track-actions">
          <n-button size="small" type="primary" secondary :loading="resolving === job.id + ':1'" :disabled="acting" @click="resolve(job.id, true)">确认入库</n-button>
          <n-button size="small" quaternary :loading="resolving === job.id + ':0'" :disabled="acting" @click="resolve(job.id, false)">不再处理</n-button>
        </div>
      </article>
      <n-empty v-if="!visibleItems.length && !queueLoading && !queueError" :description="queueQuery || queuePlatform !== 'all' ? '没有匹配的歌曲，试试调整筛选条件' : queueMode === 'pending' ? '暂时没有需要确认的歌曲' : '当前列表没有入库异常'" />
      <ListPagination v-model:page="queuePage" v-model:page-size="pageSize" :total="total" unit="首" />
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, ref, watch } from 'vue'
import { NAlert, NButton, NCard, NEmpty, NInput, NSelect, useMessage } from 'naive-ui'
import ListPagination from '../components/ListPagination.vue'
import PageHeading from '../components/PageHeading.vue'
import {
  bindFavorites, getFavorites, getFavoriteReview, pauseFavorites, previewFavorites, refreshFavorites, resolveFavorite, retryFavorites, syncFavorites,
  type FavoriteJob, type FavoritePlatform, type FavoritePreview, type FavoritesPage,
} from '../api'

defineOptions({ name: 'Favorites' })

const message = useMessage()
const loading = ref(false)
const syncing = ref(false)
const refreshing = ref(false)
const retrying = ref(false)
const previewing = ref('')
const pausing = ref('')
const resolving = ref('')
const binding = ref(false)
const preview = ref<FavoritePreview | null>(null)
const error = ref('')
const notice = ref('')
const page = ref<FavoritesPage | null>(null)
let pollTimer = 0
let skipActivate = true
let loadSeq = 0

const queueMode = ref('pending')
const queueQuery = ref('')
const queuePlatform = ref('all')
const queuePlatformOptions = [{ label: '全部平台', value: 'all' }, { label: '网易云', value: 'netease' }, { label: 'QQ 音乐', value: 'qq' }, { label: 'YouTube', value: 'youtube' }]
const queuePage = ref(1)
const pageSize = ref(12)
const total = ref(0)
const visibleItems = ref<FavoriteJob[]>([])
const queueLoading = ref(false)
const queueError = ref('')
let queueSeq = 0
let queueTimer: ReturnType<typeof setTimeout> | undefined
async function loadReview() {
  const seq = ++queueSeq
  queueLoading.value = true
  queueError.value = ''
  try {
    const response = await getFavoriteReview(queueMode.value === 'pending' ? 'needs_confirmation' : 'failed', queuePlatform.value, queueQuery.value.trim(), (queuePage.value - 1) * pageSize.value, pageSize.value)
    if (seq !== queueSeq) return
    if (response.code !== 200 || !response.data) throw new Error(response.message || '读取队列失败')
    total.value = response.data.total
    const lastPage = Math.max(1, Math.ceil(total.value / pageSize.value))
    if (queuePage.value > lastPage) { queuePage.value = lastPage; return }
    visibleItems.value = response.data.items || []
  } catch (err) {
    if (seq === queueSeq) { visibleItems.value = []; queueError.value = err instanceof Error ? err.message : '读取队列失败' }
  } finally { if (seq === queueSeq) queueLoading.value = false }
}
function scheduleReview(delay = 0) {
  queueSeq++
  visibleItems.value = []
  queueLoading.value = true
  if (queueTimer) clearTimeout(queueTimer)
  queueTimer = setTimeout(() => { void loadReview() }, delay)
}
watch([queueMode, queuePlatform, pageSize], () => { queuePage.value = 1; scheduleReview() })
watch(queueQuery, () => { queuePage.value = 1; scheduleReview(250) })
watch(queuePage, () => scheduleReview())
const platforms = computed(() => page.value?.platforms || [])
const failedCount = computed(() => page.value?.queue.find((item) => item.state === 'failed')?.count || page.value?.ingest_exceptions.length || 0)
const acting = computed(() => loading.value || syncing.value || refreshing.value || retrying.value || binding.value || previewing.value !== '' || pausing.value !== '' || resolving.value !== '')
const helpText = computed(() => {
  if (!page.value) return ''
  if (page.value.enabled) return `自动同步已开启 · 每 ${page.value.poll_minutes} 分钟检查新增收藏`
  return '自动同步未开启'
})
const noticeType = computed(() => (notice.value.includes('异常') || notice.value.includes('失败') || notice.value.includes('没有完成') ? 'warning' : 'success') as 'warning' | 'success')
const platformNames: Record<string, string> = { netease: '网易云', qq: 'QQ 音乐', youtube: 'YouTube' }

function platformLabel(platform: string) {
  return platformNames[platform] || platform
}
function applyPage(data: FavoritesPage, keepNotice = false) {
  page.value = {
    ...data,
    platforms: data.platforms || [],
    queue: data.queue || [],
    ingest_exceptions: data.ingest_exceptions || [],
    pending: data.pending || [],
  }
  if (!keepNotice) notice.value = data.notice || ''
  void loadReview()
  const active = (data.queue || []).some((item) => item.state === 'queued' || item.state === 'running' || item.state === 'pending_upload')
  if (active) startPoll()
  else stopPoll()
}
function stopPoll() {
  if (!pollTimer) return
  window.clearInterval(pollTimer)
  pollTimer = 0
}
function startPoll() {
  if (pollTimer) return
  pollTimer = window.setInterval(() => { void load(true) }, 3000)
}
async function load(quiet = false) {
  const seq = ++loadSeq
  if (!quiet) loading.value = true
  try {
    const response = await getFavorites()
    if (seq !== loadSeq) return
    if (response.code !== 200 || !response.data) throw new Error(response.message || '读取收藏状态失败')
    applyPage(response.data, quiet)
    if (!quiet) error.value = ''
  } catch (err) {
    if (seq !== loadSeq) return
    if (!quiet) error.value = err instanceof Error ? err.message : '读取收藏状态失败'
    if (!quiet) stopPoll()
  } finally {
    if (seq === loadSeq && !quiet) loading.value = false
  }
}
async function runAction(kind: 'sync' | 'refresh' | 'retry') {
  const flag = kind === 'sync' ? syncing : kind === 'refresh' ? refreshing : retrying
  flag.value = true
  error.value = ''
  try {
    const response = kind === 'sync' ? await syncFavorites() : kind === 'refresh' ? await refreshFavorites() : await retryFavorites()
    if (response.code !== 200 || !response.data) throw new Error(response.message || '操作失败')
    applyPage(response.data)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '操作失败')
  } finally {
    flag.value = false
  }
}
function syncNow() { void runAction('sync') }
function refreshQueue() { void runAction('refresh') }
function retryFailed() { void runAction('retry') }
async function togglePause(item: FavoritePlatform) {
  pausing.value = item.platform
  error.value = ''
  try {
    const response = await pauseFavorites(item.platform, !item.paused)
    if (response.code !== 200 || !response.data) throw new Error(response.message || '没有更新暂停状态')
    applyPage(response.data)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '没有更新暂停状态')
  } finally {
    pausing.value = ''
  }
}
async function readFavorites(platform: string) {
  previewing.value = platform
  error.value = ''
  try {
    const response = await previewFavorites(platform)
    if (response.code !== 200 || !response.data?.token) throw new Error(response.message || '读取收藏失败')
    preview.value = { ...response.data, samples: response.data.samples || [] }
  } catch (err) {
    message.error(err instanceof Error ? err.message : '读取收藏失败')
  } finally {
    previewing.value = ''
  }
}
async function bind(token: string) {
  binding.value = true
  try {
    const response = await bindFavorites(token)
    if (response.code !== 200 || !response.data) throw new Error(response.message || '没有建立基线')
    preview.value = null
    applyPage(response.data)
    message.success('已建立收藏基线')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '没有建立基线')
  } finally {
    binding.value = false
  }
}
async function resolve(id: string, accept: boolean) {
  resolving.value = `${id}:${accept ? 1 : 0}`
  error.value = ''
  try {
    const response = await resolveFavorite(id, accept)
    if (response.code !== 200 || !response.data) throw new Error(response.message || '没有完成确认')
    applyPage(response.data)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '没有完成确认')
  } finally {
    resolving.value = ''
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
  void load()
})
function stopPage() {
  stopPoll()
  loadSeq++
  queueSeq++
  if (queueTimer) clearTimeout(queueTimer)
}
onDeactivated(stopPage)
onUnmounted(stopPage)
</script>

<style scoped>
.studio-page { max-width: 1160px; margin: 0 auto; display: flex; flex-direction: column; gap: 12px; }
.studio-card, .track-card { background: var(--surface); }
.intro-copy { margin: 0; }
.studio-help, .track-note { color: var(--text-muted); font-size: 12px; line-height: 1.6; }
.track-note { margin: 4px 0 0; color: var(--warning); }
.queue-row, .result-head, .track-card { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.queue-row { margin-top: 14px; color: var(--text-primary); font-size: 13px; }
.queue-chips { display: flex; flex-wrap: wrap; gap: 6px; }
.queue-chip { padding: 3px 8px; border-radius: 999px; background: rgba(var(--accent-rgb), .1); color: var(--accent); font-size: 12px; }
.queue-chip.quiet { background: rgba(var(--neutral-rgb), .04); color: var(--text-muted); }
.preview-panel { display: flex; flex-direction: column; align-items: stretch; gap: 12px; padding: 16px; border: 1px solid rgba(var(--accent-rgb), .28); border-radius: 16px; background: var(--surface); }
.preview-panel h3 { margin: 0; color: var(--text-primary); font-size: 16px; }
.preview-panel p { margin: 6px 0 0; }
.sample-list { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; margin: 0; padding: 0; list-style: none; }
.sample-list li { padding: 8px 10px; border-radius: 12px; background: rgba(var(--neutral-rgb), .03); }
.sample-list strong, .sample-list span { display: block; }
.sample-list strong { color: var(--text-primary); }
.sample-list span { color: var(--text-muted); font-size: 12px; }
.track-meta { color: var(--text-muted); }
.result-head { color: var(--text-muted); font-size: 13px; }
.track-card { padding: 14px 16px; border: 1px solid var(--line); border-radius: 16px; }
.track-title { color: var(--accent); font-weight: 600; }
.track-copy p { margin: 4px 0 0; color: var(--text-muted); font-size: 13px; }
.track-actions { display: flex; align-items: center; gap: 8px; flex-shrink: 0; flex-wrap: wrap; }
@media (max-width: 700px) {
  .track-card, .queue-row, .result-head { align-items: flex-start; flex-direction: column; }
  .sample-list { grid-template-columns: 1fr; }
}
.queue-workspace { margin-top: 16px; }
.queue-tabs { display: flex; gap: 24px; border-bottom: 1px solid var(--line); margin-bottom: 18px; }
.queue-tab { padding: 10px 0 14px; border: 0; border-bottom: 2px solid transparent; background: transparent; color: var(--text-muted); font: inherit; font-size: 13px; }
.queue-tab.active { color: var(--accent); border-bottom-color: var(--accent); }
.queue-tab span { font-size: 10px; padding: 2px 6px; border-radius: 6px; background: var(--surface-soft); margin-left: 5px; }
.queue-track { margin-top: 12px; }
</style>
