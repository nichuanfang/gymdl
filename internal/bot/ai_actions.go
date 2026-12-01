package bot

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
	tb "gopkg.in/telebot.v4"
)

type aiTelegramKey struct{}

func withAITelegram(ctx context.Context, c tb.Context) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, aiTelegramKey{}, c)
}

func aiTelegramFrom(ctx context.Context) (tb.Context, bool) {
	c, ok := ctx.Value(aiTelegramKey{}).(tb.Context)
	return c, ok && c != nil && c.Sender() != nil && c.Chat() != nil
}

func (app *BotApp) aiActionTools() []aichat.Tool {
	return []aichat.Tool{
		{
			Name:        "draft_ai_playlist",
			Description: "按主题从已预热曲库里语义检索并打开 AI 歌单预览。心情、场景、曲风或纯音乐就够了，不要先搜索关键词，也不要看下载登记。create=true 时准备新建。确认前不会创建歌单，也不会写入曲目。",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"request"},
				"properties": map[string]any{
					"name":    map[string]any{"type": "string", "description": "歌单名称。更新时要能对应已有 [AI] 歌单；新建时不要自己加 [AI]"},
					"request": map[string]any{"type": "string", "description": "用户的主题原话，例如「酷酷的拽拽的 chill 纯音乐」。不要改成单个关键词。或写成「像这首歌 歌名 - 歌手」"},
					"create":  map[string]any{"type": "boolean", "description": "true 表示新建，false 表示更新已有歌单"},
				},
			},
			Run: app.draftAIPlaylistTool,
		},
		{
			Name:        "review_playlist",
			Description: "打开一张普通歌单检查卡。只按名称定位已同步、且不是 [AI] 歌单的歌单。不会移出或加入任何曲目，用户在卡片上逐首确认。",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "description": "普通歌单名称"},
				},
			},
			Run: app.reviewPlaylistTool,
		},
		{
			Name:        "prepare_accompaniment",
			Description: "在曲库里找出可以提取伴奏的版本，并给出确认按钮。不会上传，也不会加入提取队列。",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "歌名、歌手或专辑"},
				},
			},
			Run: app.prepareAccompanimentTool,
		},
		{
			Name:        "recommend_library_song",
			Description: "用曲库里的一首已经入库的歌，去外部平台找库里还没有的相似歌，并打开推荐卡。不会下载。匹配到多首时只列出版本，不开始推荐。",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"title":  map[string]any{"type": "string", "description": "曲库中的歌名"},
					"artist": map[string]any{"type": "string", "description": "艺人，有就传入"},
				},
			},
			Run: app.recommendLibrarySongTool,
		},
	}
}

func aiPrivateChat(ctx context.Context) (tb.Context, map[string]any) {
	c, ok := aiTelegramFrom(ctx)
	if !ok || c.Chat().Type != tb.ChatPrivate || c.Chat().ID != c.Sender().ID {
		return nil, map[string]any{"opened": false, "wrote": false, "error": "请在机器人私聊中操作"}
	}
	return c, nil
}

func (app *BotApp) draftAIPlaylistTool(ctx context.Context, args map[string]any) (string, error) {
	c, rejected := aiPrivateChat(ctx)
	if rejected != nil {
		return toolJSON(rejected), nil
	}
	request := stringArg(args, "request")
	if request == "" {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "需要主题或「像这首歌 歌名 - 歌手」"}), nil
	}
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "生成要求最多 500 个字符"}), nil
	}
	create := boolArg(args["create"])
	name := stringArg(args, "name")
	if app.hasAIPlaylistSessionForChat(c.Chat().ID) {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "已有歌单卡片，请先在那张卡片上确认或取消"}), nil
	}
	service, err := app.openAIPlaylistService()
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "AI 歌单服务尚未配置"}), nil
	}
	defer service.close()
	loadCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	playlists, err := service.organizer.aiPlaylists(loadCtx)
	cancel()
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "读取 AI 歌单失败"}), nil
	}
	session := pendingAIPlaylistSession{
		token:       strings.ReplaceAll(uuid.NewString(), "-", ""),
		userID:      c.Sender().ID,
		chatID:      c.Chat().ID,
		request:     request,
		processing:  true,
		resumePlans: map[string]aiPlaylistResumePlan{},
		expiresAt:   time.Now().Add(aiPlaylistSessionTTL),
	}
	if create {
		full, err := normalizeAIPlaylistName(name)
		if err != nil {
			return toolJSON(map[string]any{"opened": false, "wrote": false, "error": err.Error()}), nil
		}
		session.creating = true
		session.newPlaylistName = full
	} else {
		index, ok := matchVisibleName(name, playlistNames(playlists))
		if !ok {
			return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "没有唯一匹配的 AI 歌单", "candidates": visiblePlaylistNames(playlists)}), nil
		}
		session.target = playlists[index]
	}
	if hold, blocked := app.beginMaintenanceCommand(c, "i"); blocked {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": hold.busyText}), nil
	}
	message, err := c.Bot().Send(c.Chat(), "🤖 正在检索曲库并编排候选…")
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "暂时无法打开发歌单卡片"}), nil
	}
	session.message = message
	if !app.registerAIPlaylistSession(session) {
		_, _ = c.Bot().Edit(message, "已有歌单卡片，请先确认或取消。", &tb.ReplyMarkup{})
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "已有歌单卡片，请先确认或取消"}), nil
	}
	if !app.beginAIPlaylistRun(session.chatID) {
		_, _ = app.takeAIPlaylistSession(session.token)
		_, _ = c.Bot().Edit(message, "另一项歌单维护正在运行，请稍后再试。", &tb.ReplyMarkup{})
		return toolJSON(map[string]any{"opened": false, "wrote": false, "error": "另一项歌单维护正在运行"}), nil
	}
	go app.generateAIPlaylistPreview(session.token)
	target := session.newPlaylistName
	if !create {
		target = session.target.Name
	}
	return toolJSON(map[string]any{"opened": true, "wrote": false, "create": create, "name": target, "confirm": "用户必须在卡片上确认后才会写入"}), nil
}

func (app *BotApp) reviewPlaylistTool(ctx context.Context, args map[string]any) (string, error) {
	c, rejected := aiPrivateChat(ctx)
	if rejected != nil {
		return toolJSON(rejected), nil
	}
	name := stringArg(args, "name")
	if name == "" {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "需要普通歌单名称"}), nil
	}
	if app.hasAIPlaylistSessionForChat(c.Chat().ID) {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "已有歌单卡片，请先确认或取消"}), nil
	}
	if app.playlistCatalog == nil {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "歌单库暂不可用"}), nil
	}
	loadCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	synced, err := app.playlistCatalog.Synced(loadCtx)
	var rows []playlistcatalog.Playlist
	if err == nil && synced {
		rows, err = app.playlistCatalog.Active(loadCtx)
	}
	cancel()
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "读取普通歌单失败"}), nil
	}
	if !synced {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "请先用 /playlist_desc 同步歌单"}), nil
	}
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = row.Name
	}
	index, ok := matchVisibleName(name, names)
	if !ok {
		shown := names
		if len(shown) > 8 {
			shown = shown[:8]
		}
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "没有唯一匹配的普通歌单", "candidates": shown}), nil
	}
	if hold, blocked := app.beginMaintenanceCommand(c, "i"); blocked {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": hold.busyText}), nil
	}
	message, err := c.Bot().Send(c.Chat(), "正在读取歌单主题和曲目…")
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "暂时无法打开检查卡片"}), nil
	}
	review := &playlistReviewSession{stage: playlistReviewTheme, target: rows[index]}
	session := pendingAIPlaylistSession{
		token:       strings.ReplaceAll(uuid.NewString(), "-", ""),
		userID:      c.Sender().ID,
		chatID:      c.Chat().ID,
		message:     message,
		review:      review,
		processing:  true,
		resumePlans: map[string]aiPlaylistResumePlan{},
		expiresAt:   time.Now().Add(aiPlaylistSessionTTL),
	}
	if !app.registerAIPlaylistSession(session) {
		_, _ = c.Bot().Edit(message, "已有歌单卡片，请先确认或取消。", &tb.ReplyMarkup{})
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "已有歌单卡片，请先确认或取消"}), nil
	}
	if !app.beginAIPlaylistRun(session.chatID) {
		_, _ = app.takeAIPlaylistSession(session.token)
		_, _ = c.Bot().Edit(message, "另一项歌单维护正在运行，请稍后再试。", &tb.ReplyMarkup{})
		return toolJSON(map[string]any{"opened": false, "changed": false, "error": "另一项歌单维护正在运行"}), nil
	}
	go app.finishNamedPlaylistReview(session, review)
	return toolJSON(map[string]any{"opened": true, "changed": false, "name": rows[index].Name, "confirm": "卡片上逐首确认后才会改歌单"}), nil
}

func (app *BotApp) finishNamedPlaylistReview(session pendingAIPlaylistSession, review *playlistReviewSession) {
	defer app.finishAIPlaylistRun(session.chatID)
	ctx, cancel := context.WithTimeout(context.Background(), aiPlaylistRunTimeout)
	app.loadPlaylistReviewTarget(ctx, review)
	cancel()
	updated, ok := app.updatePlaylistReview(session, review, false)
	if ok && !app.editAIPlaylistSessionCard(updated) {
		app.notifyAIPlaylistEditFailed(updated, "卡片暂时无法更新，重新发送 /ai_playlist 可继续。")
	}
}

func (app *BotApp) prepareAccompanimentTool(ctx context.Context, args map[string]any) (string, error) {
	c, rejected := aiPrivateChat(ctx)
	if rejected != nil {
		rejected["queued"] = false
		return toolJSON(rejected), nil
	}
	if !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return toolJSON(map[string]any{"queued": false, "error": "伴奏提取尚未启用"}), nil
	}
	query := stringArg(args, "query")
	if query == "" || len([]rune(query)) > 500 {
		return toolJSON(map[string]any{"queued": false, "error": "需要 500 字以内的歌名、歌手或专辑"}), nil
	}
	files, _, err := app.searchLibraryFiles(query, 0, 5, 8*time.Second, libraryPickAccompaniment)
	if err != nil {
		return toolJSON(map[string]any{"queued": false, "error": "读取曲库失败"}), nil
	}
	items := make([]map[string]string, 0, len(files))
	if collector := aichat.CollectorFrom(ctx); collector != nil {
		collector.AddFollowUp(aichat.FollowUp{Kind: "accompaniment_search", Query: query})
	}
	for _, file := range files {
		token := app.newLibrarySelection(c.Sender().ID, file, false, libraryPickAccompaniment)
		label := accompanimentTitle(file)
		if artist := strings.TrimSpace(file.Artist); artist != "" {
			label += " · " + artist
		}
		items = append(items, map[string]string{"title": accompanimentTitle(file), "artist": file.Artist, "album": file.Album})
		if collector := aichat.CollectorFrom(ctx); collector != nil {
			collector.AddFollowUp(aichat.FollowUp{Kind: "accompaniment", Token: token, Label: clipButton(label)})
		}
	}
	return toolJSON(map[string]any{"queued": false, "count": len(items), "items": items, "confirm": "用户点按钮后才会上传并加入队列"}), nil
}

func (app *BotApp) recommendLibrarySongTool(ctx context.Context, args map[string]any) (string, error) {
	c, rejected := aiPrivateChat(ctx)
	if rejected != nil {
		rejected["downloaded"] = false
		return toolJSON(rejected), nil
	}
	title := stringArg(args, "title")
	artist := stringArg(args, "artist")
	if title == "" {
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": "需要曲库中的歌名"}), nil
	}
	query := title
	if artist != "" {
		query += " " + artist
	}
	files, _, err := app.searchLibraryFiles(query, 0, 5, 8*time.Second, libraryPickAssign)
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": "读取曲库失败"}), nil
	}
	if artist != "" {
		matched := make([]web.FileEntry, 0, len(files))
		for _, file := range files {
			if strings.Contains(strings.ToLower(file.Artist), strings.ToLower(artist)) {
				matched = append(matched, file)
			}
		}
		if len(matched) > 0 {
			files = matched
		}
	}
	if len(files) == 0 {
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": "曲库没有匹配的歌曲"}), nil
	}
	if len(files) > 1 {
		items := make([]map[string]string, 0, len(files))
		for _, file := range files {
			items = append(items, map[string]string{"title": accompanimentTitle(file), "artist": file.Artist, "album": file.Album})
		}
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": "有多个曲库版本，请让用户指定艺人或专辑", "items": items}), nil
	}
	if strings.TrimSpace(files[0].Artist) == "" {
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": "这首没有艺人信息，不能当作推荐种子"}), nil
	}
	if err := app.discoveryAvailable(c); err != nil {
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": err.Error()}), nil
	}
	err = app.startTasteRecommendation(c, discoveryTasteSeed(files[0]), nil)
	if err != nil {
		return toolJSON(map[string]any{"opened": false, "downloaded": false, "error": "暂时无法打开推荐"}), nil
	}
	return toolJSON(map[string]any{"opened": true, "downloaded": false, "title": accompanimentTitle(files[0]), "artist": files[0].Artist, "confirm": "推荐卡上确认后才会下载"}), nil
}

func discoveryTasteSeed(file web.FileEntry) discovery.TasteRequest {
	return discovery.TasteRequest{
		Platform:   discovery.TasteBoth,
		SeedTitle:  accompanimentTitle(file),
		SeedArtist: strings.TrimSpace(file.Artist),
	}
}

func (app *BotApp) aiFollowUpCard(collector *aichat.Collector) (string, *tb.ReplyMarkup) {
	items := collector.FollowUps()
	if len(items) == 0 {
		return "", nil
	}
	markup := &tb.ReplyMarkup{}
	var rows []tb.Row
	var query string
	for _, item := range items {
		switch item.Kind {
		case "accompaniment":
			if item.Token != "" {
				rows = append(rows, markup.Row(markup.Data("提取 "+item.Label, accompanimentEndpoint.Unique, "pick", item.Token)))
			}
		case "accompaniment_search":
			query = strings.TrimSpace(item.Query)
			if runes := []rune(query); len(runes) > 80 {
				query = string(runes[:80])
			}
		}
	}
	if query != "" {
		rows = append(rows, markup.Row(markup.QueryChat("搜索曲库", accompanimentPrefix+query)))
	}
	if len(rows) == 0 {
		return "", nil
	}
	markup.Inline(rows...)
	return "选一首提取伴奏。点按钮后才会上传。", markup
}

func playlistNames(playlists []aiPlaylist) []string {
	names := make([]string, len(playlists))
	for i, playlist := range playlists {
		names[i] = playlist.Name
	}
	return names
}

func visiblePlaylistNames(playlists []aiPlaylist) []string {
	names := playlistNames(playlists)
	if len(names) > 8 {
		names = names[:8]
	}
	for i, name := range names {
		names[i] = aiPlaylistVisibleName(name)
	}
	return names
}

func matchVisibleName(query string, names []string) (int, bool) {
	query = strings.ToLower(strings.TrimSpace(aiPlaylistVisibleName(query)))
	if query == "" {
		return -1, false
	}
	exact := make([]int, 0, 1)
	partial := make([]int, 0, 1)
	for index, name := range names {
		visible := strings.ToLower(aiPlaylistVisibleName(name))
		full := strings.ToLower(strings.TrimSpace(name))
		if query == visible || query == full {
			exact = append(exact, index)
			continue
		}
		if strings.Contains(visible, query) {
			partial = append(partial, index)
		}
	}
	if len(exact) == 1 {
		return exact[0], true
	}
	if len(exact) == 0 && len(partial) == 1 {
		return partial[0], true
	}
	return -1, false
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

func boolArg(value any) bool {
	typed, _ := value.(bool)
	return typed
}

func clipButton(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) > 28 {
		return string(runes[:27]) + "…"
	}
	return value
}
