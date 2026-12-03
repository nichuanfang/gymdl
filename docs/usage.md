# 进阶使用指南

[返回 README](../readme.md) · [完整配置模板](../config.yaml.example)

本文说明 Telegram 交互、收藏同步、歌单维护和曲库工具。先按 README 完成基础部署，再按需启用对应服务；可选服务及其账号不会由 gymdl 自动创建。

## Telegram 与音乐发现

### Telegram 智能体

开启 `ai.enable` 后，Bot 有两种对话方式，按聊天分别记住模式：

- 普通模式：和原来一样，发送链接直接下载；想和智能体对话时用 `/ai <内容>`，可以一直带 `/ai` 连续追问。
- AI 模式：`/mode` 切换到 AI 后，直接发文字就会进入智能体；发链接仍然优先下载，不会打断上下文。
- `/mode ai`、`/mode normal` 可直接切换。`/clear` 取消自己正在执行和排队的 AI 对话请求、清空上下文，并退出未执行的 AI 歌单操作，保留当前模式。已开始的下载和歌单后台任务仍在各自卡片上处理。
- AI 模式没有固定工具优先级，由模型按意图选择内置工具、本地技能或 MCP 能力。需要具体歌曲时才回查真实平台，结果里带下载/试听按钮。
- 已入库状态以预热的曲库文件快照为准，下载登记不代表文件仍在曲库；曲库刷新后，翻页或点击下载会复核标记。候选按钮 30 分钟后失效，重新提问即可。同一轮生成过结果后，早先几条回答的按钮仍然可用，不会因为继续聊天而失效。
- 推荐结果是一张歌卡：歌名可试听，左右翻看，点「下载」或「剩下的都下载」才入库。每首仍然走同一套元数据预检与重复确认，不会绕过查重。
- 处理过程中占位消息会显示当前阶段（检索曲目、查曲库、调用外部服务等）；AI 引擎的单轮处理最多 3 分钟，超时会明确提示。`ai.max_tool_rounds` 是实际工具轮数上限，默认 4 轮；到达上限后另用一次不带工具的请求完成回答。
- 同一聊天内按进入队列的顺序处理，等待时显示排队状态；不同聊天互不阻塞。“换一批”会先响应点击，再等待上一轮处理。

历史回放最多 24 KiB，单条工具结果最多 8 KiB，整轮工具结果预算为 32 KiB。结果截断时会标明不完整；预算耗尽后使用已有结果回答。完整模型请求（含工具定义）超过 96 KiB 时明确提示，避免无限增长。MCP 服务首次加载失败后，会冷却 30 秒，在后续使用时重试发现；重试期间其他聊天仍可使用已加载的工具。

`ai.default_mode` 控制新聊天默认进入哪种模式。`ai.skills_dirs` 下每个子目录放一个 `SKILL.md`，并列入 `ai.enabled_skills` 后才成为可调用技能；省略白名单或设为 `null` 使用默认音乐技能，显式设置 `enabled_skills: []` 关闭全部技能。`ai.mcp_servers` 只有 `allowed_tools` 中列出的工具会暴露给模型。收听画像需要配置只读的 `ai.history_dsn`，不可用时自动跳过。

默认挂载 16 个音乐技能：`music-recommendation`（按场景/情绪推荐并回查真实单曲）、`music-discovery-by-artist`（按艺人/单曲找相似）、`music-library-query`（查是否已入库、曲库内容）、`music-library-analysis`（看曲库规模、艺人和已写入的曲风，不把下载登记当曲库）、`music-taste-profile`（只根据收听画像说近期和长期口味，没有流派就不编）、`music-download-failure`（判断失败环节）、`music-download-plan`（批量下载顺序与风险）、`music-playlist-curation`（主题歌单整理）、`music-lyrics-search`（查歌词/按歌词找歌）、`music-metadata-normalize`（标签规范化）、`music-tag-edit`（按检索依据起草标签差异，不直接改文件）、`music-favorite-status`（查看收藏同步和入库队列）、`music-rediscover`（找曲库缺少的听过或收藏歌曲）、`music-playlist-lookup`（查看歌单名称和说明）、`music-ai-playlist`（预览新建或更新 AI 歌单，确认后才写入）、`music-accompaniment`（从曲库选歌提取伴奏，确认后才上传）。`ai.enabled_skills` 为空时不会挂载任何技能；部署、运维类技能不要放进这个白名单。收藏同步、遗珠和歌单说明只读，下载仍要点按钮。

### 找回遗珠与 CarPlay 收藏入库

- **`/recommend` 个性化推荐**：每次从网易云和 QQ 音乐推荐一首，结合近期收听、收藏、曲库标签和 Last.fm 相似艺人寻找新歌。可点「场景」选通勤、放松、运动或睡前，也支持 `/recommend 粤语爵士`、`/recommend qq 放松 纯音乐`。歌名可打开平台试听，点「入库」才下载。需要确认时直接在原卡片处理。推荐与遗珠共用「不再推荐」和最近 30 天的展示去重记录。

- **`/rediscover` 找回遗珠**：每次从曲库缺少的已听或已收藏歌曲里挑一首。可在「更多设置」切换网易云、QQ 音乐或 YouTube。候选来自 Last.fm 历史和已绑定收藏，优先收藏、反复播放但很久没听的歌。歌名可打开平台试听，再决定入库或设为不再推荐。
- 遗珠和个性化推荐的「换一首」会在原卡继续找歌。「上一首」「下一首」可回看本次已经找到的歌及其入库状态。入库、待确认、重试和详情在原卡查看和处理。新歌曲卡片上的按钮有效期为 7 天，待办和异常可从 `/favorites` 查看。
- **`/favorites`**：在授权私聊中绑定网易云、QQ 和 YouTube 收藏。先用 CookieCloud 登录网易云／YouTube，QQ 使用 `/qq_login`；选择来源后先核对账号和完整收藏数量，确认才建立基线。也可使用 `/favorites bind netease`、`/favorites bind qq`、`/favorites bind youtube`。
- **首次接入不会批量下载已有收藏**。历史收藏通过“预览历史收藏”进入推荐后选择下载；设置 `favorites.enable: true` 并重启后，后台默认每 10 分钟检查新喜欢。手机菜单顺序为 `/ai` → `/mode` → `/clear` → `/assign_playlist` → `/playlist_desc` → `/ai_playlist` → `/rediscover` → `/recommend` → `/favorites` → `/audio_check` → `/music_tags` → `/accompaniment` → `/empty_trash` → `/status` → `/help`。`/qq_login` 仍可在私聊手动发送，不出现在菜单里。
- CarPlay 中在音乐 App 点“喜欢／收藏”即可触发后续同步，无需分享到 TG；车辆有收藏按钮不代表支持 Siri 语音收藏。YouTube 与 YouTube Music 合并相同视频 ID；普通视频点赞会过滤非音乐内容，身份不明确的歌曲留待确认。
- 优先原平台下载；跨平台仅接受明确的同歌手、同版本候选。现场、翻唱、混音不自动互换。不确定项可在 `/favorites` 核对原链接后确认或跳过。取消喜欢不删除曲库文件。
- 某一轮读不到完整收藏时保留原基线，只把原因写入日志，不暂停来源，也不推送告警；下一轮到点会再试。账号变化不会改写基线，需要重新预览绑定。手动暂停的来源保持停止，其未开始的自动任务也保持暂停，不会被自动打开。旧版自动暂停会在下一轮恢复；历史快照仍保留。收藏卡片分开显示“同步异常”和“入库异常”。
- 自动任务串行执行，并与 Bot／WebUI 共用音乐执行锁。状态与基线保存在 `data/gymdl.sqlite3`，重启可恢复。后台每轮有新增时发送一条静默批次卡，手动同步完成后可在原卡点「查看本批」。批次卡可逐首翻看，状态原位更新。下载后 NAS 离线的任务显示“待上传或曲库确认”，临时失败最多重试三次。
- 启用前先执行镜像内的只读检查：`docker exec gymdl ./discovery-check -c config.yaml -platform all`。它只读取历史、曲库和平台收藏，输出连接结果及数量，不建立基线、不下载、不改 SQLite。可将 `all` 改为 `history`、`library`、`netease`、`qq` 或 `youtube` 单独排查。镜像会预装 yt-dlp；本机运行需要先安装 requirements.txt 中的媒体工具。平台拒绝完整读取或未返回稳定账号标识时，该来源会明确报错，不能以空收藏建立基线。

## 歌单与曲库维护

> 📚 **歌单配置**：连接信息归属 `playlist_organizer`。歌单名称和描述只保存在 SQLite。启用定时任务并配置 Navidrome 后，每天 04:10 同步名称，已有描述保持不变；新歌单的第一句描述来自 Navidrome 备注。用 `/playlist_desc` 或控制台修改描述。

> 🎼 **歌单整理**：`/assign_playlist` 默认逐首手动确认。每首歌先展示歌曲卡片；开启 AI 建议后，WebSearch 和分类完成时才显示长期使用的 Nginx 歌单选择页面，确保 AI 匹配能作为默认勾选项。等待期间可跳过本首或结束整理；AI 不可用时仍可手动选择。整理过程中随时可点卡片底部的「⚡ 自动整理剩余歌曲」切到半自动：AI 选中歌单就直接归档并继续下一首，只有 AI 匹配不到歌单或调用失败时才停下等你选；点「✋ 改为手动确认」可切回。把 `playlist_organizer.auto_assign` 设为 `true` 则从第一首起就半自动。两种方式都需要开启 `playlist_organizer.playlist_assist` 和 `ai.enable`，会使用歌曲来源备注协助核验。MusicRAG 状态保存在本地 `data/gymdl.sqlite3`，归档后由内置索引任务更新向量。已有 n8n `music_rag` 数据可通过 `n8n_config` 一次性导入，远端表不会被修改；新部署无需配置 n8n。

- **`/accompaniment` 提取伴奏**：注册 [MVSep 免费账户](https://mvsep.com/en/plans)，取得 API token，关闭账户里的付费积分消费，然后配置 `telegram.accompaniment.enable` 和 `telegram.accompaniment.api_key`。在 [@BotFather](https://t.me/BotFather) 用 `/setinline` 启用机器人的 Inline Mode，再用 `/setinlinefeedback` 设为 100%，点选后即可自动弹出私聊确认。未开启反馈时，可点所选结果下方的「在机器人私聊确认」。授权私聊里发送 `/accompaniment`，点「搜索曲库」，按歌名、歌手或专辑筛选。也可在指令后用自然语言找歌，例如 `/accompaniment 周杰伦那首歌词有故事的小黄花的歌`。Gymdl 会用 AI 和现有找歌能力核对真实曲目，再按匹配度展示已入库的版本。AI 不可用时按曲库关键词筛选。选中歌曲后在机器人私聊确认上传，任务进入 SQLite 队列并逐首处理。MVSep 使用 BS RoFormer 124 bands，完成后在私聊通知并回传 320 kbps MP3。免费档最多 50 次/天，单文件上限 100 MB、10 分钟。

> 🤖 **AI 智能歌单**：`/ai_playlist` 在 gymdl 中直接调用 AI、Pinecone 和 Navidrome，可从已有的 `[AI]` 歌单中选择空歌单或已有曲目的歌单。文本模型复用 `ai.base_url`、`ai.api_key` 和 `ai.model`；Embedding 可单独设置 `embedding_base_url`、`embedding_api_key` 与服务返回的模型 ID。Embedding 模型、namespace 和 1536 维索引必须与 MusicRAG 入库配置一致；检索意图和歌单编排模型可通过 `query_model` / `playlist_model` 覆盖。

### 歌单与回收站流程

- **`/assign_playlist` 歌单整理**：gymdl 先读取第一首待整理歌曲并展示原有风格的歌曲卡片。启用 AI 归档建议后，WebSearch 和分类在后台运行；完成后再显示 Nginx 歌单选择页，并把建议设为默认勾选项，避免旧页面先打开时收不到建议。等待期间仍可跳过本首或结束整理；AI 不可用或没有可靠匹配时可手动选择。建议会使用歌曲名、艺人、专辑、来源备注和同歌手已有归档。用户逐首核对并确认后，gymdl 补加歌曲、同步 MusicRAG 状态，再展示下一首；失败时可安全重试，本地 MusicRAG 状态按歌曲 ID 去重。切到半自动（卡片上的「⚡ 自动整理剩余歌曲」或 `playlist_organizer.auto_assign: true`）后，AI 给出歌单就自动归档并继续，只有匹配不到歌单或 AI 调用失败时才停下来等手动选择。
- **`/ai_playlist` AI 智能歌单**：读取所有 `[AI]` 歌单，包括已有曲目的歌单。用户选择目标后发送生成要求或快捷主题，GymDL 将备注和要求改写为检索描述，再通过 Embedding 和 Pinecone 召回候选歌曲；检查歌曲仍在 Navidrome 曲库后由 AI 编排并展示预览，可调整要求或换一版。确认时会复核预览时的歌单曲目快照，再替换整份歌单；确认前不改动曲目。计划和原有曲目快照保存在 `data/gymdl.sqlite3`，部分替换或复核失败后可安全续跑。AI 编排失败时会使用规则排序兜底；失效 Pinecone 向量按批删除，避免逐首发起请求。
- **`/empty_trash` 清空回收站**：校验歌曲 ID 和相对文件路径，预检本地 MusicRAG 状态存储及 Pinecone 连通性，再展示待删数量供用户确认（5 分钟内有效）。确认时会重新读取回收站；若内容变化则停止并要求重新确认。清理顺序为 Pinecone 向量、MusicRAG 状态、歌曲文件。失败会报告阶段和文件进度；各删除操作可幂等重试，重新发送 `/empty_trash` 即可重试未完成的清理。
- **定时清空回收站**：开启 `additional_config.enable_cron` 并配置 OliveTin、Navidrome 和 Pinecone 后，每 30 分钟检查名为「回收站」的歌单。发现歌曲时复用上述清理流程自动删除。手动清空等待确认或其他歌单维护正在运行时，本轮跳过。
- **`/audio_check` 曲库体检**：在 Telegram 私聊检查低码率、明显损坏、疑似不完整和重复录音。发现一首就暂停，试听、跳过或处理后从原卡片继续。重复录音通过 Chromaprint 指纹比对，可试听两版、保留两版，或确认将其中一版加入 Navidrome「回收站」歌单。损坏检查忽略轻微的末尾解码误差，疑似不完整需要可靠的同版本时长。检查记录和指纹按文件版本缓存，暂时读不到的文件可以稍后重试。需要 `ffprobe`、`ffmpeg` 和 `fpcalc`，另选音源下载仍需确认。
- **`/music_tags` 音乐标签**：在授权私聊里直接发送会打开和伴奏提取一样的曲库搜索；也可以写成 `/music_tags 歌名`。一次只打开一首。AI 补全只采用联网检索摘录里能对上的字段，没有依据的标为待确认。确认后才改音频标签，并只更新这一首的 MusicRAG。文件流派和检索曲风分开填写。不改文件名、封面或路径。
