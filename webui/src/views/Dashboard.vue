<template>
  <section class="dashboard-page">
    <div class="overview-heading"><span>OVERVIEW</span><span>{{ checkedAtLabel }}</span></div>
    <header class="welcome-card">
      <div class="welcome-copy">
        <p class="welcome-kicker"><span /> 你的私人音乐空间</p>
        <h1>曲库井然，<br />发现新声<span>。</span></h1>
        <p class="welcome-description">从一首喜欢的歌开始，<br class="mobile-break" />把发现、收藏和整理留在这里。</p>
        <div class="welcome-actions">
          <n-button type="primary" @click="$router.push('/search')"><template #icon><n-icon><SearchOutline /></n-icon></template>搜索音乐</n-button>
          <n-button secondary @click="$router.push('/download')">添加下载<n-icon :size="15" style="margin-left: 12px"><ArrowForwardOutline /></n-icon></n-button>
        </div>
      </div>
      <div class="record-art" aria-hidden="true"><div class="record-orbit orbit-outer" /><div class="record-orbit orbit-inner" /><div class="vinyl-record"><div class="vinyl-label"><span>GYMDL</span><i /><small>SOUND · COLLECTION</small></div></div><div class="record-caption"><span class="wave-mark"><i /><i /><i /><i /><i /></span><span>让好音乐，有处安放</span></div></div>
    </header>
    <n-alert v-if="loadError" type="error" :show-icon="false" class="load-error"><div class="error-content"><span>{{ loadError }}<template v-if="status">，以下保留上次成功读取的数据。</template></span><n-button size="small" :loading="loading" @click="load">重试</n-button></div></n-alert>
    <n-spin :show="loading && !status">
      <div v-if="!status && loading" class="loading-state">正在读取系统状态…</div>
      <div v-if="status" class="metric-grid">
        <article v-for="(card, index) in metricCards" :key="card.label" class="metric-card" :class="card.kind" :style="{ '--delay': `${index * 45}ms` }">
          <div class="metric-top"><span>{{ card.label }}</span><n-icon :size="18"><component :is="card.icon" /></n-icon></div>
          <strong>{{ card.value }}</strong><span class="metric-foot">{{ card.foot }}</span>
        </article>
      </div>
      <section class="shortcut-section"><div class="section-heading"><h2>继续探索</h2><span>让曲库常听常新</span></div><div class="shortcut-grid"><router-link v-for="item in shortcuts" :key="item.to" :to="item.to" class="shortcut-card"><span class="shortcut-icon"><n-icon :size="21"><component :is="item.icon" /></n-icon></span><div><h3>{{ item.title }}</h3><p>{{ item.text }}</p></div><n-icon class="shortcut-arrow" :size="16"><ArrowForwardOutline /></n-icon></router-link></div></section>
      <section v-if="status" class="service-section">
        <div class="section-heading"><div><p class="eyebrow">CONNECTED SERVICES</p><h2>一切，尽在掌握</h2></div><span>服务状态自动更新</span></div>
        <div class="service-grid"><article v-for="svc in services" :key="svc.name" class="service-card" :class="cardClass(svc)"><div class="service-topline"><span class="status-light" /><span class="service-name">{{ svc.name }}</span><span class="service-state">{{ stateLabel(svc) }}</span></div><p :title="serviceDetail(svc)">{{ serviceDetail(svc) }}</p></article></div>
      </section>
      <footer v-if="status" class="runtime-strip"><span>运行 {{ formatUptime(status.uptime) }}</span><span>{{ status.go_version }}</span><span>{{ status.version }}</span></footer>
    </n-spin>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { NAlert, NButton, NIcon, NSpin } from 'naive-ui'
import { ArrowForwardOutline, CheckmarkCircleOutline, CloudDownloadOutline, HeartOutline, SearchOutline, SparklesOutline, TimeOutline, WarningOutline } from '@vicons/ionicons5'
import { getDashboardSummary } from '../api'
import type { SystemStatus, ServiceStatus } from '../types'

const loading = ref(true)
const loadError = ref('')
const status = ref<SystemStatus | null>(null)
const services = ref<ServiceStatus[]>([])

const metrics = computed(() => status.value?.metrics || {
  pending: 0, running: 0, completed_24h: 0, failed_24h: 0, total_history: 0,
})
const metricCards = computed(() => [
  { label: '正在下载', value: metrics.value.running, foot: `${metrics.value.pending} 个任务等待中`, icon: CloudDownloadOutline, kind: 'accent' },
  { label: '今日完成', value: metrics.value.completed_24h, foot: '最近 24 小时', icon: CheckmarkCircleOutline, kind: '' },
  { label: '需要关注', value: metrics.value.failed_24h, foot: '最近 24 小时失败', icon: WarningOutline, kind: metrics.value.failed_24h ? 'warning' : '' },
  { label: '历史收藏', value: metrics.value.total_history, foot: '累计下载任务', icon: TimeOutline, kind: '' },
])
const shortcuts = [
  { to: '/rediscover', title: '找回遗珠', text: '和错过的好歌再遇见', icon: SparklesOutline },
  { to: '/favorites', title: '收藏同步', text: '把新收藏带回曲库', icon: HeartOutline },
  { to: '/listening', title: '听歌报告', text: '看看最近的音乐足迹', icon: TimeOutline },
]
const initialCheckPending = computed(() => !status.value?.checked_at)
const checkedAtLabel = computed(() => {
  const checkedAt = status.value?.checked_at
  if (!checkedAt) return '正在初始化健康检查'
  return `上次检查 ${new Date(checkedAt).toLocaleTimeString('zh-CN', { hour12: false })}`
})

function cardClass(svc: ServiceStatus): string {
  if (!svc.enabled) return 'is-disabled'
  if (initialCheckPending.value) return 'is-checking'
  return svc.online ? 'is-online' : 'is-warning'
}
function stateLabel(svc: ServiceStatus): string {
  if (!svc.enabled) return '未启用'
  if (initialCheckPending.value) return '检查中'
  return svc.online ? '在线' : '离线'
}
function serviceDetail(svc: ServiceStatus): string {
  if (svc.detail) return svc.detail
  if (!svc.enabled) return '未启用'
  if (svc.online) return '运行中'
  return '等待状态检查'
}
function formatUptime(seconds: number): string {
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  return days > 0 ? `${days}d ${hours}h` : `${hours}h ${minutes}m`
}

let refreshTimer: ReturnType<typeof setTimeout> | null = null
let requestInFlight = false
let nextInitialRefreshMs = 500
let disposed = false

async function load() {
  if (requestInFlight || disposed) return
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = null
  requestInFlight = true
  loading.value = true
  try {
    const res = await getDashboardSummary()
    if (res.code === 200 && res.data) {
      status.value = res.data
      services.value = res.data.services || []
      loadError.value = ''
    } else loadError.value = res.message || '无法读取系统状态'
  } catch {
    loadError.value = '无法读取系统状态，请检查服务连接后重试'
  } finally {
    loading.value = false
    requestInFlight = false
    if (disposed) return

    const checked = !!status.value?.checked_at && !Number.isNaN(Date.parse(status.value.checked_at))
    const delay = checked ? 30000 : nextInitialRefreshMs
    if (!checked) nextInitialRefreshMs = Math.min(nextInitialRefreshMs * 2, 3000)
    refreshTimer = setTimeout(() => {
      refreshTimer = null
      void load()
    }, delay)
  }
}

onMounted(() => {
  disposed = false
  nextInitialRefreshMs = 500
  void load()
})
onUnmounted(() => {
  disposed = true
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = null
})
</script>

<style scoped>
.dashboard-page { max-width: 1320px; margin: 0 auto; }
.overview-heading { display: flex; justify-content: space-between; align-items: center; margin-bottom: 18px; font-size: 10px; color: var(--text-muted); }
.overview-heading > span:first-child { font-weight: 600; letter-spacing: .16em; }
.welcome-card { position: relative; display: flex; align-items: center; justify-content: space-between; min-height: 320px; margin-bottom: 24px; padding: 38px 44px; border: 1px solid var(--line); border-radius: 22px; overflow: hidden; background: linear-gradient(110deg, var(--surface), var(--accent-soft)); }
.welcome-copy { position: relative; z-index: 1; }
.welcome-kicker { display: flex; align-items: center; gap: 8px; color: var(--accent); font-size: 10px; letter-spacing: .12em; margin: 0 0 18px; }
.welcome-kicker > span { width: 5px; height: 5px; border-radius: 50%; background: var(--accent); }
.welcome-card h1 { margin: 0; font-size: clamp(30px, 3.2vw, 44px); font-weight: 600; letter-spacing: -.055em; line-height: 1.45; color: var(--text-primary); }
.welcome-card h1 > span { color: var(--accent); }
.welcome-description { margin: 14px 0 24px; color: var(--text-secondary); font-size: 12px; line-height: 1.9; }
.mobile-break { display: none; }
.welcome-actions { display: flex; flex-wrap: wrap; gap: 10px; }
.record-art { position: relative; flex: 0 0 280px; width: 280px; height: 260px; display: grid; place-items: center; }
.record-orbit { position: absolute; border: 1px solid rgba(var(--accent-rgb), .12); border-radius: 50%; width: 380px; height: 380px; }
.orbit-inner { width: 300px; height: 300px; }
.vinyl-record { position: relative; display: grid; place-items: center; width: 224px; height: 224px; border-radius: 50%; background: repeating-radial-gradient(circle at center, #1d302d 0px, #1d302d 2px, #263d38 3px, #1d302d 4px); box-shadow: -8px 18px 30px rgba(18, 45, 37, .18), inset 0 0 0 8px #1c2b27; transform: rotate(-18deg); }
.vinyl-record::after { content: ''; position: absolute; inset: 0; border-radius: 50%; background: conic-gradient(from 25deg, transparent, rgba(255,255,255,.08), transparent 25%, transparent 50%, rgba(255,255,255,.05), transparent 80%); }
.vinyl-label { width: 90px; height: 90px; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 10px; border-radius: 50%; background: #bad8bf; color: #1c4333; font-size: 10px; letter-spacing: .1em; }
.vinyl-label > i { width: 7px; height: 7px; border-radius: 50%; background: #20362e; border: 2px solid #e4ede1; }
.vinyl-label > small { font-size: 5px; }
.record-caption { position: absolute; bottom: -5px; right: 0; display: flex; align-items: center; gap: 12px; border: 1px solid var(--line); border-radius: 11px; background: var(--surface); padding: 12px 16px; color: var(--text-secondary); font-size: 10px; box-shadow: var(--shadow); }
.wave-mark { display: flex; gap: 3px; align-items: center; height: 18px; color: var(--accent); }
.wave-mark > i { width: 2px; height: 9px; background: currentColor; border-radius: 3px; animation: sound-wave 2.2s ease-in-out infinite; }
.wave-mark > i:nth-child(2n) { height: 17px; animation-delay: .2s; }
.wave-mark > i:nth-child(3) { height: 13px; animation-delay: .45s; }
.metric-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 16px; }
.metric-card { display: grid; gap: 14px; padding: 22px; border: 1px solid var(--line); border-radius: 15px; background: var(--surface); box-shadow: var(--shadow); animation: content-in .4s var(--ease) both; animation-delay: var(--delay); }
.metric-top { display: flex; align-items: center; justify-content: space-between; color: var(--text-muted); font-size: 11px; gap: 8px; }
.metric-card strong { color: var(--text-primary); font-size: 32px; font-weight: 600; line-height: 1; letter-spacing: -.04em; font-variant-numeric: tabular-nums; }
.metric-card.accent strong, .metric-card.accent .metric-top > .n-icon { color: var(--accent); }
.metric-card.warning .metric-top > .n-icon { color: var(--warning); }
.metric-foot { color: var(--text-muted); font-size: 10px; }
.shortcut-section, .service-section { margin-top: 32px; }
.section-heading { display: flex; justify-content: space-between; align-items: flex-end; gap: 16px; margin-bottom: 16px; }
.section-heading h2 { margin: 0; color: var(--text-primary); font-size: 16px; font-weight: 600; }
.section-heading > span { color: var(--text-muted); font-size: 10px; }
.eyebrow { margin: 0 0 8px; color: var(--accent); font-size: 8px; letter-spacing: .15em; }
.shortcut-grid { display: grid; grid-template-columns: repeat(3,minmax(0,1fr)); gap: 14px; }
.shortcut-card { display: flex; align-items: center; gap: 13px; padding: 20px; border: 1px solid var(--line); border-radius: 14px; background: var(--surface); text-decoration: none; transition: transform .24s var(--ease), border-color .2s, box-shadow .2s; }
.shortcut-card:hover { transform: translateY(-3px); border-color: rgba(var(--accent-rgb), .35); box-shadow: var(--shadow-raised); }
.shortcut-icon { width: 40px; height: 40px; display: grid; place-items: center; flex-shrink: 0; background: var(--accent-soft); color: var(--accent); border-radius: 12px; }
.shortcut-card h3 { margin: 0; color: var(--text-primary); font-size: 12px; font-weight: 600; }
.shortcut-card p { margin: 7px 0 0; color: var(--text-muted); font-size: 10px; }
.shortcut-arrow { margin-left: auto; color: var(--text-muted); }
.service-grid { display: grid; grid-template-columns: repeat(3,minmax(0,1fr)); gap: 12px; }
.service-card { padding: 18px; border: 1px solid var(--line); border-radius: 13px; background: var(--surface); }
.service-topline { display: flex; align-items: center; gap: 8px; }
.status-light { width: 6px; height: 6px; background: var(--text-muted); border-radius: 50%; flex-shrink: 0; }
.service-name { flex: 1; color: var(--text-primary); font-size: 11px; font-weight: 500; }
.service-state { color: var(--text-muted); font-size: 9px; }
.service-card p { margin: 10px 0 0 14px; color: var(--text-muted); font-size: 10px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.is-online .status-light { background: var(--accent); }
.is-online .service-state { color: var(--accent); }
.is-warning .status-light { background: var(--warning); }
.is-warning .service-state { color: var(--warning); }
.is-disabled { opacity: .65; }
.runtime-strip { display: flex; flex-wrap: wrap; gap: 20px; margin-top: 22px; color: var(--text-muted); font-size: 10px; }
.load-error { margin-bottom: 18px; }
.error-content { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.loading-state { padding: 48px; color: var(--text-muted); text-align: center; }
@keyframes sound-wave { 50% { transform: scaleY(.5); } }
@media (max-width: 1200px) { .welcome-card { padding: 32px; } .record-art { transform: scale(.85); flex-basis: 240px; } .shortcut-card { padding: 17px 14px; gap: 10px; } }
@media (max-width: 700px) { .welcome-card { min-height: 0; padding: 28px 24px; } .welcome-card h1 { font-size: 32px; } .record-art { display: none; } .metric-grid { grid-template-columns: repeat(2,minmax(0,1fr)); gap: 12px; } .metric-card { padding: 18px; } .shortcut-grid { grid-template-columns: 1fr; gap: 10px; } .service-grid { grid-template-columns: repeat(2,minmax(0,1fr)); } .overview-heading > span:last-child { font-size: 9px; } }
@media (max-width: 420px) { .service-grid { grid-template-columns: 1fr; } .mobile-break { display: initial; } }
</style>
