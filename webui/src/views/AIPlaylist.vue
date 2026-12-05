<template>
  <section class="studio-page">
    <PageHeading eyebrow="AI / PLAYLIST" title="生成歌单">
      <template #actions>
        <n-button size="small" quaternary :loading="loading" @click="load">刷新歌单</n-button>
      </template>
    </PageHeading>

    <n-alert v-if="warning" type="warning" :show-icon="false">{{ warning }}</n-alert>
    <n-alert v-if="error" type="error" :show-icon="false">{{ error }}</n-alert>

    <div class="ai-workspace">
    <n-card size="small" :bordered="false" class="studio-card">
      <p class="field-label">目标歌单</p>
      <div class="mode-row" role="group" aria-label="歌单目标">
        <button type="button" class="mode-chip" :class="{ active: mode === 'existing' }" @click="mode = 'existing'">已有歌单</button>
        <button type="button" class="mode-chip" :class="{ active: mode === 'new' }" @click="mode = 'new'">新建歌单</button>
      </div>
      <n-select
        v-if="mode === 'existing'"
        v-model:value="playlistId"
        filterable
        clearable
        :loading="loading"
        :options="playlistOptions"
        placeholder="搜索并选择一张歌单"
        class="field"
      />
      <n-input v-else v-model:value="newName" placeholder="新歌单名称" class="field" />
      <p class="field-label">氛围</p>
      <div class="preset-row">
        <button
          v-for="preset in presets"
          :key="preset.id"
          type="button"
          class="mode-chip"
          :class="{ active: selectedPreset === preset.id }"
          @click="togglePreset(preset.id)"
        >{{ preset.label }}</button>
      </div>
      <label class="field-label" for="ai-seed">种子歌曲</label>
      <n-input id="ai-seed" v-model:value="seedText" placeholder="歌名 - 歌手（可选）" class="field" />
      <label class="field-label" for="ai-theme">主题</label>
      <n-input
        id="ai-theme"
        v-model:value="requestText"
        type="textarea"
        :autosize="{ minRows: 2, maxRows: 5 }"
        placeholder="例如：雨夜、慢节奏、纯音乐"
      />
      <div class="form-actions">
        <n-button type="primary" :loading="previewing" :disabled="confirming" @click="preview">生成预览</n-button>
      </div>
    </n-card>

    <n-card v-if="previewPage" size="small" :bordered="false" class="studio-card preview-card">
      <header class="preview-head">
        <div>
          <h3>{{ previewPage.name }}</h3>
          <p v-if="previewPage.description">{{ previewPage.description }}</p>
        </div>
        <n-tag :bordered="false" :type="previewPage.creating ? 'info' : previewPage.existing > 0 ? 'warning' : 'success'">{{ previewBadge }}</n-tag>
      </header>
      <p v-if="previewPage.intro" class="intro">{{ previewPage.intro }}</p>
      <ol class="preview-list">
        <li v-for="(song, index) in visiblePreviewSongs" :key="`${song.title}-${index}`">
          <span class="song-index">{{ (previewIndex - 1) * 10 + index + 1 }}</span>
          <div>
            <strong>{{ song.title || '未命名' }}</strong>
            <span>{{ song.artist || '未知歌手' }}</span>
            <em v-if="song.reason">{{ song.reason }}</em>
          </div>
        </li>
      </ol>
      <div class="form-actions" v-if="previewPages > 1">
        <n-button size="small" :disabled="previewIndex <= 1" @click="previewIndex--">上一页</n-button>
        <span class="studio-help">第 {{ previewIndex }} / {{ previewPages }} 页 · 共 {{ previewPage.total }} 首</span>
        <n-button size="small" :disabled="previewIndex >= previewPages" @click="previewIndex++">下一页</n-button>
      </div>
      <div class="form-actions">
        <n-button type="primary" :loading="confirming" :disabled="previewing" @click="confirm">{{ confirmLabel }}</n-button>
      </div>
    </n-card>
    <div v-else class="ai-preview-placeholder">
      <span class="preview-symbol">✳</span><p class="preview-eyebrow">A LITTLE INSPIRATION</p><h2>为此刻的心情，<br />选一张专属歌单。</h2><p>选好氛围，或写下你的想法。<br />先浏览预览，满意后再写入歌单。</p><div class="preview-steps"><span>01 写下主题</span><span>02 查看预览</span><span>03 确认收藏</span></div>
    </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, h, onActivated, onMounted, ref } from 'vue'
import { NAlert, NButton, NCard, NInput, NSelect, NTag, useDialog, useMessage } from 'naive-ui'
import PageHeading from '../components/PageHeading.vue'
import { confirmAIPlaylist, listAIPlaylists, previewAIPlaylist, type AIPlaylistItem, type AIPreset, type AIPreviewPage } from '../api'

defineOptions({ name: 'AIPlaylist' })

const message = useMessage()
const dialog = useDialog()
const loading = ref(false)
const previewing = ref(false)
const confirming = ref(false)
const error = ref('')
const warning = ref('')
const presets = ref<AIPreset[]>([])
const playlists = ref<AIPlaylistItem[]>([])
const previewIndex = ref(1)
const previewPages = computed(() => Math.max(1, Math.ceil((previewPage.value?.preview.length ?? 0) / 10)))
const visiblePreviewSongs = computed(() => previewPage.value?.preview.slice((previewIndex.value - 1) * 10, previewIndex.value * 10) ?? [])
const mode = ref<'existing' | 'new'>('existing')
const playlistId = ref<string | null>(null)
const newName = ref('')
const selectedPreset = ref('')
const requestText = ref('')
const seedText = ref('')
const previewPage = ref<AIPreviewPage | null>(null)
let skipActivate = true

const playlistOptions = computed(() => playlists.value.map((item) => ({
  label: `${item.name} · ${item.song_count} 首`,
  value: item.id,
})))
const confirmLabel = computed(() => {
  const page = previewPage.value
  if (!page) return '确认写入'
  if (page.creating) return '确认创建'
  if (page.existing > 0) return '确认替换'
  return '确认写入'
})
const previewBadge = computed(() => {
  const page = previewPage.value
  if (!page) return ''
  if (page.creating) return `新建 · 共 ${page.total} 首`
  if (page.existing > 0) return `${page.existing} 首 → ${page.total} 首`
  return `空歌单 · 写入 ${page.total} 首`
})

function togglePreset(id: string) {
  selectedPreset.value = selectedPreset.value === id ? '' : id
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const response = await listAIPlaylists()
    if (response.code !== 200 || !response.data) throw new Error(response.message || '读取歌单失败')
    presets.value = response.data.presets || []
    playlists.value = response.data.playlists || []
    warning.value = response.data.warning || ''
    if (playlistId.value && !playlists.value.some((item) => item.id === playlistId.value)) playlistId.value = null
    if (!playlists.value.length) mode.value = 'new'
  } catch (err) {
    error.value = err instanceof Error ? err.message : '读取歌单失败'
  } finally {
    loading.value = false
  }
}

async function preview() {
  const body = mode.value === 'existing'
    ? { playlist_id: playlistId.value || '', name: '', request: requestText.value, preset: selectedPreset.value, seed: seedText.value }
    : { playlist_id: '', name: newName.value, request: requestText.value, preset: selectedPreset.value, seed: seedText.value }
  if (mode.value === 'existing' && !body.playlist_id) {
    message.warning('请选择已有歌单，或改成新建')
    return
  }
  if (mode.value === 'new' && !newName.value.trim()) {
    message.warning('请填写新歌单名称')
    return
  }
  if (!selectedPreset.value && !requestText.value.trim() && !seedText.value.trim()) {
    message.warning('请选择氛围，写明主题，或填一首种子歌')
    return
  }
  previewing.value = true
  error.value = ''
  try {
    const response = await previewAIPlaylist(body)
    if (response.code !== 200 || !response.data?.token) throw new Error(response.message || '预览失败')
    previewIndex.value = 1
    previewPage.value = { ...response.data, preview: response.data.preview || [], existing: response.data.existing || 0 }
  } catch (err) {
    message.error(err instanceof Error ? err.message : '预览失败')
  } finally {
    previewing.value = false
  }
}

function confirm() {
  const page = previewPage.value
  if (!page?.token || confirming.value) return
  if (!page.creating && page.existing > 0) {
    dialog.warning({
      title: '替换当前歌单',
      content: () => h('div', { style: 'white-space: pre-line; line-height: 1.7' }, `将当前 ${page.existing} 首替换为预览中的 ${page.total} 首。`),
      positiveText: '确认替换',
      negativeText: '返回',
      maskClosable: false,
      onPositiveClick: () => commit(page.token),
    })
    return
  }
  void commit(page.token)
}

async function commit(token: string) {
  confirming.value = true
  try {
    const response = await confirmAIPlaylist(token)
    if (response.code !== 200 || !response.data) throw new Error(response.message || '写入失败')
    const page = response.data
    const done = page.created
      ? `已创建「${page.name}」，共 ${page.count} 首`
      : page.replaced
        ? `已替换「${page.name}」，现为 ${page.count} 首`
        : `已写入「${page.name}」，共 ${page.count} 首`
    message.success(done)
    previewPage.value = null
    await load()
  } catch (err) {
    const text = err instanceof Error ? err.message : '写入失败'
    if (text.includes('预览已过期')) previewPage.value = null
    message.error(text)
  } finally {
    confirming.value = false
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
</script>

<style scoped>
.studio-page { max-width: 1160px; margin: 0 auto; display: flex; flex-direction: column; gap: 12px; }
.studio-card { background: var(--surface); }
.mode-row, .preset-row, .form-actions, .preview-head { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
.field-label { display: block; margin: 14px 0 0; color: var(--text-muted); font-size: 12px; }
.preset-row, .field, .form-actions { margin-top: 8px; }
.mode-chip {
  min-height: 30px; padding: 4px 12px; border: 1px solid var(--line); border-radius: 999px;
  color: var(--text-muted); background: var(--surface); cursor: pointer;
}
.mode-chip.active { color: var(--on-accent); border-color: var(--accent); background: var(--accent); }
.studio-help, .intro, .preview-head p { color: var(--text-muted); font-size: 12px; line-height: 1.6; }
.studio-help { margin: 12px 0 0; }
.preview-head { justify-content: space-between; }
.preview-head h3 { margin: 0; font-size: 18px; }
.preview-head p, .intro { margin: 4px 0 0; }
.preview-list { margin: 14px 0 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 8px; }
.preview-list li { display: flex; gap: 10px; align-items: flex-start; padding: 8px 0; border-top: 1px solid var(--line); }
.song-index { width: 1.4em; color: var(--text-muted); font-variant-numeric: tabular-nums; font-size: 12px; line-height: 1.6; }
.preview-list strong { display: block; color: var(--text-primary); }
.preview-list span, .preview-list em { display: block; color: var(--text-muted); font-size: 12px; font-style: normal; }
.ai-workspace { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); align-items: start; gap: 24px; }
.ai-preview-placeholder { display: flex; flex-direction: column; justify-content: center; align-items: flex-start; min-height: 480px; border: 1px dashed var(--line-strong); border-radius: 18px; padding: 36px; background: radial-gradient(ellipse at 30% 20%, var(--accent-soft), transparent 70%); }
.preview-symbol { color: var(--accent); font-size: 50px; line-height: 1; margin-bottom: 30px; }
.preview-eyebrow { color: var(--accent) !important; font-size: 8px !important; letter-spacing: .15em; }
.ai-preview-placeholder h2 { color: var(--text-primary); margin: 12px 0; font-size: 26px; font-weight: 500; line-height: 1.65; letter-spacing: -.04em; }
.ai-preview-placeholder p { color: var(--text-muted); font-size: 12px; line-height: 1.9; margin: 0; }
.preview-steps { display: grid; gap: 12px; margin-top: 36px; color: var(--text-muted); font-size: 10px; letter-spacing: .03em; }
@media (max-width: 1050px) { .ai-workspace { grid-template-columns: 1fr; } .ai-preview-placeholder { display: none; } }
</style>
