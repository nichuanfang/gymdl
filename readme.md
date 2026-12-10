<h1 align="center">🎵 GYMDL</h1>
<p align="center">从音乐链接到私人曲库：下载、整理、发现与管理。</p>

<p align="center">
  <a href="https://go.dev/"><img alt="Go 1.24.3 or newer" src="https://img.shields.io/badge/Go-1.24.3+-00ADD8?logo=go" /></a>
  <a href="LICENSE"><img alt="MIT License" src="https://img.shields.io/badge/License-MIT-green" /></a>
  <a href="https://github.com/nichuanfang/gymdl/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/nichuanfang/gymdl?logo=github" /></a>
  <a href="https://github.com/nichuanfang/gymdl/pkgs/container/gymdl"><img alt="Docker image" src="https://img.shields.io/badge/GHCR-gymdl-blue?logo=docker" /></a>
</p>

<p align="center">
  <a href="#界面预览">界面预览</a> ·
  <a href="#架构设计">架构设计</a> ·
  <a href="#工作流程">工作流程</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="docs/usage.md">进阶使用</a> ·
  <a href="#开发与验证">开发与验证</a>
</p>

## 项目简介

GYMDL 是基于 Go 的自托管音乐下载与管理工具。通过 Telegram Bot 或内置 WebUI 提交链接、搜索歌曲，将音乐整理到本地目录或通过 WebDAV 上传至 NAS；还可以连接 Navidrome，完成收藏同步、音乐推荐、歌单整理和曲库维护。

可运行于 VPS、NAS 或个人电脑，支持 Docker 与本地二进制部署。基础下载不依赖 AI、Pinecone 或 n8n，按需要接入扩展服务即可。

| 能力 | 可以做什么 |
| --- | --- |
| 多平台下载 | 识别音乐与视频分享链接，按平台调用处理器和媒体工具 |
| 曲库整理 | 处理标签、歌词与封面，整理到本地目录或 WebDAV；远端离线时暂存补传 |
| 下载查重 | 下载前进行元数据预检，结合曲库与下载记录检查重复，疑似重复时提示确认 |
| Web 控制台 | 搜索、下载、历史、文件试听、收听报告、收藏、歌单、查重、日志与设置 |
| Telegram Bot | 链接下载、进度通知、歌曲卡片、QQ 扫码登录与曲库维护命令 |
| 音乐发现 | 推荐新歌、找回听过但未入库的歌曲，绑定收藏后同步新增喜欢 |
| AI 与歌单 | 对话助手、本地音乐技能与 MCP 工具；基于曲库检索生成歌单，预览确认后写入 |
| 后台任务 | CookieCloud 同步、目录监控、定时任务和持久化的收藏入库队列 |

## 支持的平台

### 音乐

| 平台 | 链接示例 | 接入说明 |
| --- | --- | --- |
| 网易云音乐 | `music.163.com/#/song?id=...`、`163cn.tv/...` | 歌曲、歌单、专辑、电台；按资源需要登录 |
| QQ 音乐 | `y.qq.com/...`、`i.y.qq.com/n2/m/share/details/...` | 配合 [QQMusicApi](https://github.com/nichuanfang/QQMusicApi)，支持扫码登录 |
| Apple Music | `music.apple.com/.../song/...`、`.../album/...` | 歌曲、专辑、播放列表；使用 gamdl |
| YouTube Music | `music.youtube.com/watch?v=...` | 使用 yt-dlp |
| SoundCloud | `soundcloud.com/...`、`snd.sc/...` | 曲目、Set；使用 yt-dlp |
| Spotify | `open.spotify.com/track/...` | track、album、playlist；使用 spotdl，音源可用性受其匹配结果影响 |

### 视频与音频提取

支持 YouTube、Bilibili、抖音、小红书分享链接。设置 `additional_config.music_mode: true` 后，视频平台链接优先走音频下载。

平台登录要求、会员权限、地区限制与可下载音质随平台和资源而异；CookieCloud 用于同步登录状态，QQ 音乐也可通过扫码登录。高音质获取仍取决于账号权益与音源可用性。

## 界面预览

WebUI 支持亮色、暗色和跟随系统三种主题，右上角可随时切换，偏好保存在当前浏览器。桌面端使用分组导航，手机端使用抽屉导航；开启系统“减少动态效果”后会减少界面动画。

歌单描述支持搜索、分页、仅看未保存和批量保存，翻页不会丢失草稿。收藏待确认与入库异常支持服务端分页、平台过滤和搜索；重复歌曲支持筛选分页，文件库支持目录快捷跳转、排序和每页条数选择。

以下截图为功能示例，样式以当前版本为准。API 使用演示数据；歌曲、账号、统计和服务状态均为示例。

**仪表盘**：集中查看活跃任务、近期下载结果与服务连接状态。

![GYMDL 仪表盘：下载统计、服务健康状态与运行信息](img/screenshots/dashboard.png)

<details>
<summary>文件库：目录浏览、格式筛选与试听</summary>

支持按歌名、歌手或专辑搜索当前目录子树，并筛选近期文件、无损格式和大文件。

![GYMDL 文件库：搜索、筛选与音乐文件列表](img/screenshots/library.png)

</details>

<details>
<summary>收藏同步：来源绑定、同步状态与待确认歌曲</summary>

首次绑定先核对账号并建立基线，已有收藏不会批量下载。新增收藏进入入库队列，版本不明确的歌曲留待确认。

![GYMDL 收藏同步：平台账号、队列统计与待确认歌曲](img/screenshots/favorites.png)

</details>

## 架构设计

WebUI 由 Vue 3、TypeScript、Naive UI 与 Vite 构建，打包后通过 Go `embed` 随后端分发。后端使用 Gin 提供 API，Telegram 与 Web 入口复用音乐处理链；SQLite 保存运行状态，音频文件存入本地目录或 WebDAV。

```mermaid
flowchart TB
    subgraph entry[交互与触发]
        direction LR
        Web["WebUI · Vue 3 / Naive UI"]
        Bot[Telegram Bot]
        Background[定时任务 / 目录监控]
        Web ~~~ Bot ~~~ Background
    end
    subgraph app[GYMDL · Go 单进程]
        direction LR
        API["Gin API / 会话认证 / SSE"]
        Features[音乐发现 / AI 助手 / 歌单编排]
        Pipeline["链接识别 / 平台处理器<br/>共享音乐下载与整理链路"]
        API ~~~ Features ~~~ Pipeline
    end
    subgraph providers[平台与外部能力 · 按需配置]
        direction LR
        Media["音乐平台 / QQMusicApi / CookieCloud<br/>yt-dlp / gamdl / spotdl / FFmpeg"]
        Library["Navidrome / OliveTin<br/>模型 API / Pinecone / MCP"]
        Media ~~~ Library
    end
    subgraph storage[持久化]
        direction LR
        DB["SQLite · data/gymdl.sqlite3<br/>任务 / 收藏 / 歌单 / MusicRAG"]
        Files["本地音乐目录 / WebDAV<br/>离线文件暂存后自动补传"]
        DB ~~~ Files
    end
    entry --> app
    app --> providers
    app --> storage
```

这些方框代表代码职责与依赖关系，GYMDL 核心运行在一个 Go 进程中。平台处理器调用外部媒体工具；Navidrome、OliveTin、模型服务等独立部署。

| 模块 | 源码位置 | 职责 |
| --- | --- | --- |
| 启动与配置 | `main.go`、`config/` | 装配服务、加载配置、管理运行时配置快照 |
| 用户入口 | `internal/bot/`、`internal/gin/`、`webui/` | Bot 交互、HTTP API、Web 控制台 |
| 链接与处理器 | `core/linkparser/`、`processor/music/`、`processor/video/` | 识别平台，执行音乐或视频处理 |
| 文件与外部服务 | `core/` | 解密、WebDAV、离线补传、CookieCloud、歌词等服务 |
| 音乐发现 | `internal/discovery/` | 推荐、遗珠、收藏基线与入库队列 |
| 曲库与状态 | `internal/musicrag/`、`internal/musicdedupe/`、`internal/storage/` | 曲库索引、重复检查、SQLite 状态 |
| 后台运行 | `internal/cron/`、`internal/monitor/` | 调度、目录监听与自动处理 |

MusicRAG 状态已存入本地 SQLite，索引与歌单编排由 gymdl 执行。`n8n_config` 仅用于一次性读取旧的 n8n `music_rag` 表，导入不会修改远端数据；新部署无需搭建旧版 n8n 工作流。

## 工作流程

### 从链接到入库

音乐入口复用 `processor/music/workflow.go` 的执行锁，串行完成下载、文件处理和整理，避免不同任务共用临时目录产生冲突。视频下载由对应的视频处理器处理。

```mermaid
flowchart TD
    Input[提交音乐链接 / 搜索选歌] --> Parse[识别平台、读取元数据与查重]
    Parse --> Check{发现重复或需要确认?}
    Check -- 是 --> Confirm[展示预检结果，等待用户选择]
    Confirm -- 继续 --> Gate["进入共享音乐执行锁<br/>平台下载 → 文件处理 → 整理"]
    Check -- 否 --> Gate
    Gate --> Store{整理目标}
    Store -- 本地 --> Local[移动到本地音乐目录]
    Store -- WebDAV --> Remote{上传成功?}
    Remote -- 是 --> Uploaded[远端文件已上传]
    Remote -- 否 --> Pending["本地待上传队列<br/>恢复后自动补传"]
    Local --> Result[记录结果并更新进度]
    Uploaded --> Result
    Pending --> Result
```

“下载完成”“待上传”和“曲库已确认”是不同状态。NAS 暂时不可用时，文件保存在 `data/webdav_pending`；服务每分钟探测一次，恢复后自动补传，无需重新下载。

### 收藏自动入库

```mermaid
flowchart TD
    Preview[读取收藏，核对账号与完整数量] --> Bind["用户确认，建立首次基线<br/>已有收藏不会批量下载"]
    Bind --> Poll[启用 favorites 后定期读取收藏]
    Poll --> Valid{账号一致且读取完整?}
    Valid -- 否 --> Keep[保留原基线，记录原因，下一轮重试]
    Valid -- 是 --> Diff[与基线对比，筛选新增收藏]
    Diff --> Match{版本与曲库检查}
    Match -- 已入库 --> Skip[跳过重复]
    Match -- 不确定 --> Confirm[在 Bot / WebUI 等待确认]
    Match -- 可入库 --> Queue[写入 SQLite 队列]
    Confirm -- 确认 --> Queue
    Queue --> Shared["复用共享音乐链路<br/>更新入库结果与异常状态"]
```

自动任务串行执行，状态与基线随 SQLite 持久化，重启可恢复。取消平台收藏不会删除已有曲库文件。账号变化时需重新预览绑定，读取失败时不会用空收藏覆盖基线。

### 自然语言管理歌单

在 AI 私聊里直接要求找歌、生成、补歌、检查或排序，支持任意可写歌单，新建不添加 `[AI]`。`playlist_size` 默认 80，是生成或补歌的上限；匹配多少选多少，不凑数。预览每页 10 首，支持翻页、调整要求和换一批。`/ai_playlist` 与 WebUI 保留可视入口；只有确认后才写入，详情见[使用指南](docs/usage.md#歌单与回收站流程)。

```mermaid
sequenceDiagram
    actor User as 用户
    participant G as GYMDL
    participant AI as 模型 API
    participant P as Pinecone
    participant N as Navidrome / OliveTin
    User->>G: 选择目标歌单，描述主题
    G->>AI: 改写检索意图并生成 Embedding
    G->>P: 召回曲库候选
    G->>N: 核验歌曲仍在曲库
    G->>AI: 编排候选歌曲
    G-->>User: 展示预览，可调整或换一版
    User->>G: 确认
    G->>N: 复核歌单快照并写入曲目
    G-->>User: 返回执行结果
```

## 快速开始

### 1. 选择部署方式

| 场景 | 建议方式 | 整理目标 |
| --- | --- | --- |
| VPS + NAS | Docker，Bot 或 WebUI 提交任务 | `tidy.mode: 2`，WebDAV 上传 NAS |
| NAS 本机 | Docker，本地挂载音乐目录 | `tidy.mode: 1`，整理到挂载目录 |
| Windows / macOS / Linux | 下载二进制或本机编译 | 本地整理，可配合目录监控 |

### 2. 准备配置

从仓库或 [Releases](https://github.com/nichuanfang/gymdl/releases) 获取 `config.yaml.example`，复制后按需修改：

```bash
cp config.yaml.example config.yaml
mkdir -p data
```

初次体验 WebUI，可先在配置中修改以下字段。它们是完整配置的局部片段，完整模板见 [`config.yaml.example`](config.yaml.example)。

```yaml
web_config:
  enable: true
  app_port: 8080

telegram:
  enable: false # 使用 Bot 时再填写凭据并启用

tidy:
  mode: 1
  dist_dir: "data/dist"
```

示例配置默认不启用 WebUI，也不启用收藏自动入库。接入 Bot 时填写 `telegram.bot_token`、`chat_id` 与 `allowed_users`；平台登录和外部服务按下一节配置。

### 3. 启动服务

**Docker Compose（推荐）**

```bash
cp docker-compose.yml.example docker-compose.yml
# 示例依赖外部网络 mynet；已存在时跳过
docker network create mynet
docker compose up -d
```

仓库 Compose 示例使用 `expose`，供同一 Docker 网络中的反向代理访问，**不会向宿主机发布端口**。需要从本机浏览器访问时，在 `gymdl` 服务下添加：

```yaml
    ports:
      - "127.0.0.1:8080:8080"
```

设置 `web_config.enable: true` 后访问 `http://localhost:8080`。远程服务器可通过 SSH 隧道访问本机绑定端口，或使用反向代理和 HTTPS，并启用 `web_config.auth` 管理登录。

镜像为 `ghcr.io/nichuanfang/gymdl:latest`，生产环境可改为 Releases 中对应的版本标签。当前发布镜像面向 `linux/amd64`，Compose 示例也指定了该平台；ARM 主机运行需要模拟支持，或使用适配本机架构的二进制。

**本地二进制**

从 [Releases](https://github.com/nichuanfang/gymdl/releases) 下载对应系统与架构的压缩包，解压后准备配置。将二进制按实际文件名运行，例如：

```bash
./gymdl-linux-amd64 -c config.yaml
```

Docker 镜像已包含媒体依赖。本地二进制还需安装 FFmpeg 等所需工具，以及 [`requirements.txt`](requirements.txt) 中的 Python 下载器；仅有 Go 二进制不等于已安装全部平台运行环境。

### 4. 完成首次下载

1. 按平台准备账号登录；使用 CookieCloud 时启用 `additional_config.enable_cron` 并填写 `cookie_cloud`。
2. QQ 音乐配置 `qq_music_api.endpoint` 并启用，通过 WebUI 或 Bot 的 `/qq_login` 登录。
3. 在 WebUI「下载」粘贴链接，或在「搜索」中选歌下载；Bot 可直接接收分享链接。
4. 在下载页或历史查看结果，在文件库确认整理后的文件。需要确认重复或版本时，先处理提示。

## 配置与可选服务

| 需求 | 主要配置 | 说明 |
| --- | --- | --- |
| Web 控制台 | `web_config`、`web_config.auth` | 默认兼容模式无需登录；启用认证后会话有效期 12 小时 |
| Bot 控制 | `telegram` | 长轮询或 Webhook，限制允许访问的用户 |
| 平台登录 | `cookie_cloud`、`qq_music_api` | CookieCloud 同步依赖调度开关；QQ 支持扫码 |
| 本地 / 远端整理 | `tidy`、`webdav` | 模式 1 为本地，模式 2 为 WebDAV |
| 歌词补全 | `lrc_api` | 按需接入歌词服务 |
| 收藏自动入库 | `favorites` | 先预览绑定，再启用新增收藏同步；默认关闭 |
| 歌单整理 | `playlist_organizer` | 连接 Navidrome / OliveTin；Bot 选择页另需 HTTPS WebApp 地址 |
| AI 对话与工具 | `ai` | 模型 API、本地音乐技能、MCP 工具白名单 |
| AI 歌单与向量索引 | `ai_playlist` | Pinecone、Embedding 与文本模型，需与入库索引匹配 |
| Last.fm 收听同步 | `lastfm`、`ai.history_write_dsn` | 默认关闭；填写用户名、API Key 与 Postgres 写入 DSN 后启用，增量同步收听记录 |
| 旧数据导入 | `n8n_config` | 可选，一次性读取旧 MusicRAG 数据 |

AI 对话按聊天排队，`/clear` 可取消当前用户正在执行和等待的 AI 请求并清空上下文。`ai.max_tool_rounds` 按配置限制工具轮数，单轮处理最多 3 分钟；`ai.enabled_skills: []` 可关闭全部技能，省略时使用默认音乐技能。

设置页保存配置时不回显密钥，留空保留原值，清除使用对应按钮。目前仅 `tidy.dist_dir` 和 `additional_config.music_mode` 支持热加载，并仅作用于保存后的新任务；其余配置保存后需重启。

Compose 示例设置了 `GYMDL_WEBUI_RESTART_ENABLED=true`，可使用设置页的容器重启按钮；有下载任务进行时拒绝重启。

完整交互、16 个音乐技能、CarPlay 收藏入库与歌单维护说明见[进阶使用指南](docs/usage.md)。

## 数据与恢复

| 路径 | 用途 |
| --- | --- |
| `config.yaml` | 运行配置与凭据 |
| `data/gymdl.sqlite3` | 历史、查重记录、收藏基线、队列、歌单计划与 MusicRAG 状态 |
| `data/dist` | 默认本地整理目录，可用 `tidy.dist_dir` 修改 |
| `data/webdav_pending` | NAS 离线时的待上传文件，恢复后自动补传 |
| `data/logs` | 文件日志，是否写入由 `log.mode` 控制 |
| `data/temp` | 下载与处理临时文件；含 QQ 音乐运行时凭据缓存 `musickey.json` |

Docker 部署需持久化 `./config.yaml` 和整个 `./data`；自定义音乐目录也要单独挂载。SQLite 中的歌单名称和描述无需另建配置文件。备份时应保留配置、数据库和待上传文件；在线复制 SQLite 主文件可能遗漏 WAL 中的写入，应使用一致性备份或停服备份。

## 常用入口与排查

| 入口 / 现象 | 说明或检查方式 |
| --- | --- |
| `/recommend`、`/rediscover` | 推荐新歌或找回曲库缺少的已听歌曲，点入库才下载 |
| `/favorites` | 预览与绑定平台收藏，查看待办和入库异常 |
| `/assign_playlist`、`/playlist_desc` | 整理歌单、维护歌单描述 |
| `/ai_playlist`、`/ai`、`/mode` | AI 歌单、单次对话、切换聊天模式 |
| `/audio_check`、`/music_tags`、`/accompaniment` | 曲库体检、标签修订、确认后提取伴奏 |
| WebUI 无法访问 | 检查 `web_config.enable`、监听端口、Compose 映射或反向代理；`expose` 不发布端口 |
| 高音质下载失败 | 检查平台账号权益、Cookie / QQ 登录、地区限制及该平台下载工具 |
| 文件尚未出现在 NAS | 区分下载、待上传与曲库扫描；检查 WebDAV 连接和待上传队列 |
| 收藏无法完整读取 | 保留基线，核对账号和平台连接；不要以空结果重新绑定 |

收藏功能启用前，可执行只读连接检查（容器名称按实际情况替换）：

```bash
docker exec gymdl ./discovery-check -c config.yaml -platform all
```

也可将 `all` 换为 `history`、`library`、`netease`、`qq` 或 `youtube`。该检查不建立收藏基线、不下载、不修改 SQLite。

## 开发与验证

本机准备 Go **1.24.3+** 与兼容 Vite 的 Node.js（Docker 前端构建使用 Node 24；当前 Vite 要求 `^20.19.0 || >=22.12.0`）。完整编译前必须构建 WebUI，后端通过 `web/dist` 嵌入静态资源。

```bash
git clone https://github.com/nichuanfang/gymdl.git
cd gymdl
cp config.yaml.example config.yaml

# 构建前端并同步到 web/dist；需要 npm 和 rsync
make webui

# 仅构建当前平台
go build -o gymdl .
./gymdl -c config.yaml
```

前端开发可在另一终端执行 `npm run dev --prefix webui`，Vite 会将 `/api` 代理到 `localhost:8080`。需先在配置中启用 Web 服务。

修改 Go 文件后使用 `gofmt`，验证时执行：

```bash
go build -p 1 ./...
go test -p 1 ./...
git diff --check
```

`make release` 用于构建多平台发布产物，日常开发按需构建当前平台即可。欢迎通过 [Issue](https://github.com/nichuanfang/gymdl/issues) 或 Pull Request 反馈问题与贡献改进。

## 许可证与联系

[MIT License](LICENSE) · [@nichuanfang](https://github.com/nichuanfang) · [Email](mailto:f18326186224@gmail.com)
