import {
  HomeOutline, SearchOutline, MusicalNotesOutline, CompassOutline, HeartOutline,
  ColorWandOutline, CreateOutline, FolderOpenOutline, DownloadOutline, TimeOutline,
  GitCompareOutline, SettingsOutline, DocumentTextOutline, TimerOutline, ChatboxEllipsesOutline,
} from '@vicons/ionicons5'

export const navigationGroups = [
  { label: '探索音乐', items: [
    { path: '/', label: '概览', icon: HomeOutline },
    { path: '/search', label: '搜索音乐', icon: SearchOutline },
    { path: '/listening', label: '听歌报告', icon: MusicalNotesOutline },
    { path: '/rediscover', label: '找回遗珠', icon: CompassOutline },
  ] },
  { label: '我的曲库', items: [
    { path: '/files', label: '文件库', icon: FolderOpenOutline },
    { path: '/favorites', label: '收藏同步', icon: HeartOutline },
    { path: '/playlist-desc', label: '歌单描述', icon: CreateOutline },
    { path: '/ai-playlist', label: 'AI 歌单', icon: ColorWandOutline },
    { path: '/duplicates', label: '重复歌曲', icon: GitCompareOutline },
  ] },
  { label: '任务与管理', items: [
    { path: '/download', label: '下载任务', icon: DownloadOutline },
    { path: '/history', label: '下载历史', icon: TimeOutline },
    { path: '/cron', label: '定时任务', icon: TimerOutline },
    { path: '/logs', label: '运行日志', icon: DocumentTextOutline },
    { path: '/qqlogin', label: 'QQ 登录', icon: ChatboxEllipsesOutline },
    { path: '/settings', label: '设置', icon: SettingsOutline },
  ] },
]
