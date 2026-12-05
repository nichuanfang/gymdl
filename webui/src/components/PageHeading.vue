<template>
  <header class="page-heading">
    <div class="page-heading-copy">
      <p class="page-eyebrow">{{ eyebrow }}</p>
      <h1>{{ title }}</h1>
      <p v-if="description || descriptions[title]" class="page-description">{{ description || descriptions[title] }}</p>
    </div>
    <div v-if="$slots.actions" class="page-heading-actions"><slot name="actions" /></div>
  </header>
</template>

<script setup lang="ts">
withDefaults(defineProps<{ eyebrow: string; title: string; description?: string }>(), { description: '' })
const descriptions: Record<string, string> = {
  '仪表盘': '你的音乐收藏与服务动态，一目了然。',
  '搜索': '跨越平台，找到下一首想收藏的歌。',
  '下载': '从一个链接开始，让喜欢的音乐留在曲库。',
  '下载历史': '回顾每一次收藏，轻松查找和重试任务。',
  '文件库': '浏览、试听、整理，让收藏各得其所。',
  '收藏同步': '连接你的音乐平台，照顾每一首新收藏。',
  '找回遗珠': '那些听过又错过的好歌，值得再次相遇。',
  '歌单描述': '为每张歌单写下主题，让整理更有方向。',
  '生成歌单': '给一个主题，让曲库里的音乐重新相遇。',
  '重复歌曲': '比较不同版本，留下最值得收藏的一份。',
  '设置': '让音乐工作台按你的习惯运行。',
  '日志': '实时查看运行动态，快速定位问题。',
  '定时任务': '查看计划、运行状态与下一次执行时间。',
  'QQ 音乐登录': '连接 QQ 音乐，继续发现与收藏。',
}
</script>

<style scoped>
.page-heading { display: flex; align-items: flex-end; justify-content: space-between; gap: 20px; min-width: 0; margin: 0 0 28px; }
.page-heading-copy { min-width: 0; }
.page-eyebrow { margin: 0 0 10px; color: var(--accent); font-size: 9px; font-weight: 600; letter-spacing: .16em; line-height: 1.4; }
.page-heading h1 { margin: 0; color: var(--text-primary); font-size: clamp(24px, 2.4vw, 30px); line-height: 1.35; font-weight: 650; letter-spacing: -.04em; }
.page-description { margin: 10px 0 0; color: var(--text-muted); font-size: 12px; line-height: 1.8; }
.page-heading-actions { display: flex; flex: 0 1 auto; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 8px; min-width: 0; padding-bottom: 3px; }
@media (max-width: 600px) { .page-heading { align-items: flex-start; flex-wrap: wrap; gap: 16px; margin-bottom: 22px; } .page-heading-actions { justify-content: flex-start; } }
</style>
