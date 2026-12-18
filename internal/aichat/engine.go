package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/config"
	openai "github.com/sashabaranov/go-openai"
)

const (
	historyMessageLimit   = 40
	historyRowLimit       = 80
	candidateTTL          = 30 * time.Minute
	UnderstandingProgress = "正在理解你的需求…"
)

// Engine owns one configured conversation turn. Tools are injected by the bot
// layer so this package never reaches into Telegram, downloads, or config files.
type Engine struct {
	cfg     *config.AIConfig
	client  *openai.Client
	store   *Store
	history HistorySource
	skills  SkillLister
	tools   []Tool
	owned   OwnedFunc
}

func NewEngine(cfg *config.AIConfig, store *Store, history HistorySource, skills SkillLister, tools []Tool, owned OwnedFunc) (*Engine, error) {
	if cfg == nil || strings.TrimSpace(cfg.ApiKey) == "" || strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("AI 配置不完整")
	}
	clientCfg := openai.DefaultConfig(cfg.ApiKey)
	if cfg.BaseUrl != "" {
		clientCfg.BaseURL = strings.TrimRight(cfg.BaseUrl, "/")
	}
	return &Engine{
		cfg:     cfg,
		client:  openai.NewClientWithConfig(clientCfg),
		store:   store,
		history: history,
		skills:  skills,
		tools:   tools,
		owned:   owned,
	}, nil
}

// turnTimeout is the budget for one user turn including all tool rounds. The
// per-request timeout stays separate so a single slow call can fail without
// letting a turn run unbounded.
func (e *Engine) turnTimeout() time.Duration {
	request := time.Duration(e.cfg.RequestTimeoutSeconds) * time.Second
	if request <= 0 {
		request = 90 * time.Second
	}
	budget := time.Duration(e.effectiveRounds()+1) * request * 3 / 2
	if budget < 60*time.Second {
		budget = 60 * time.Second
	}
	if budget > 3*time.Minute {
		budget = 3 * time.Minute
	}
	return budget
}

// effectiveRounds respects explicit limits. Batched searches let several
// recommendations share a tool round; only an unset limit uses the default.
func (e *Engine) effectiveRounds() int {
	rounds := e.cfg.MaxToolRounds
	if rounds <= 0 {
		rounds = 4
	}
	return rounds
}

// TurnInput carries the scope and the user's message for one agent turn.
type TurnInput struct {
	UserID   int64
	ChatID   int64
	Text     string
	ForceNew bool
	// PreviousCandidates identifies the batch the user is replacing.
	PreviousCandidates []Candidate
}

// TurnOutput is what the Telegram layer renders.
type TurnOutput struct {
	Reply      string
	Candidates []Candidate
	ToolNote   string
	KeepReply  bool
}

// Respond runs the tool-calling loop and returns a grounded answer.
func (e *Engine) Respond(ctx context.Context, in TurnInput) (*TurnOutput, error) {
	if strings.TrimSpace(in.Text) == "" {
		return &TurnOutput{Reply: "想听点什么？直接告诉我心情、场景或歌手。"}, nil
	}
	if in.ForceNew {
		if err := e.store.Reset(in.UserID, in.ChatID); err != nil {
			return nil, err
		}
	}
	// Bound the whole turn, not just a single provider call: a tool-heavy turn
	// used to be able to hold the chat for several minutes on sequential
	// request timeouts.
	if deadline := e.turnTimeout(); deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deadline)
		defer cancel()
	}
	ctx = WithTurnScope(ctx, in.UserID, in.ChatID)
	ReportProgress(ctx, UnderstandingProgress)
	history, err := e.store.History(in.UserID, in.ChatID, historyMessageLimit)
	if err != nil {
		return nil, err
	}
	history = boundedHistory(history)
	profile, profileErr := e.history.Load(ctx)
	collector := CollectorFrom(ctx)
	if collector == nil {
		collector = NewCollector()
		ctx = WithCollector(ctx, collector)
	}
	prompt := e.systemPrompt(profile) + e.routedSkillInstructions(ctx, in.Text, history)
	if profileErr != nil {
		prompt += "\n\n收听记录暂时不可用。不要说用户没有收听记录。"
	} else if profile == nil {
		prompt += "\n\n未接入收听记录，无法判断用户口味。"
	} else if profile.Scrobbles == 0 && profile.LongScrobbles == 0 {
		prompt += "\n\n可用的收听时间窗口内没有记录。"
	}
	if len(in.PreviousCandidates) > 0 {
		prompt += "\n\n用户要换掉以下一批推荐。沿用这批对应的找歌方向和限制，不重复这些歌曲：" + songHistory(in.PreviousCandidates)
	}
	messages := []openai.ChatCompletionMessage{{
		Role:    openai.ChatMessageRoleSystem,
		Content: prompt,
	}}
	for _, m := range history {
		role := m.Role
		if role != openai.ChatMessageRoleUser && role != openai.ChatMessageRoleAssistant {
			continue
		}
		messages = append(messages, openai.ChatCompletionMessage{Role: role, Content: m.Content})
	}
	messages = append(messages, openai.ChatCompletionMessage{
		Role:    openai.ChatMessageRoleUser,
		Content: in.Text,
	})

	timeout := time.Duration(e.cfg.RequestTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	rounds := e.effectiveRounds()
	toolDefs := e.toolDefinitions()
	var usedTools []string
	var final string
	toolBytesLeft := maxToolOutputBytes
	for round := 0; round <= rounds; round++ {
		req := openai.ChatCompletionRequest{
			Model:       e.cfg.Model,
			Messages:    messages,
			Temperature: 0.4,
			MaxTokens:   1200,
		}
		if len(toolDefs) > 0 && round < rounds && toolBytesLeft > 0 {
			req.Tools = toolDefs
			req.ToolChoice = "auto"
		}
		// Count the complete request, including tool schemas and arguments.
		// History and tool result budgets handle normal growth; this final
		// guard also catches oversized configured prompts or remote schemas.
		encoded, err := json.Marshal(req)
		if err != nil {
			return nil, fmt.Errorf("encode AI request: %w", err)
		}
		if len(encoded) > maxContextBytes {
			return nil, fmt.Errorf("context budget exceeded")
		}
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		resp, err := e.client.CreateChatCompletion(reqCtx, req)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("这一轮处理超时了（%s），已经停止。可以说得更具体些，或直接发歌曲链接。",
					e.turnTimeout().Round(time.Second))
			}
			if profileErr != nil {
				return nil, fmt.Errorf("AI 请求失败: %v（收听历史也不可用: %v）", err, profileErr)
			}
			return nil, fmt.Errorf("AI 请求失败: %w", err)
		}
		if len(resp.Choices) == 0 {
			return nil, fmt.Errorf("AI 返回为空")
		}
		choice := resp.Choices[0].Message
		if len(choice.ToolCalls) == 0 || round == rounds || len(req.Tools) == 0 {
			final = strings.TrimSpace(choice.Content)
			break
		}
		messages = append(messages, openai.ChatCompletionMessage{
			Role:      openai.ChatMessageRoleAssistant,
			ToolCalls: choice.ToolCalls,
			Content:   choice.Content,
		})
		for _, call := range choice.ToolCalls {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			ReportProgress(ctx, progressLabel(call.Function.Name))
			result := `{"error":"本轮工具结果已达上限，请根据已有结果回答。"}`
			if toolBytesLeft > 0 {
				result = e.runTool(ctx, call.Function.Name, call.Function.Arguments, &usedTools)
				result = boundedToolResult(result, min(maxToolResultBytes, toolBytesLeft))
				toolBytesLeft -= len(result)
			}
			// Some gateways reject tool messages with blank content, and an
			// empty payload also gives the model nothing to reason about.
			if strings.TrimSpace(result) == "" {
				result = `{"result":"empty"}`
			}
			messages = append(messages, openai.ChatCompletionMessage{
				Role:       openai.ChatMessageRoleTool,
				ToolCallID: call.ID,
				Content:    result,
			})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reply, keepReply, numbers := parseSongCards(final)
	candidates := e.candidates(ctx, in, collector.Results(), numbers, reply, keepReply)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reply == "" && len(candidates) == 0 {
		reply = "这次没有可展示的结果。可以补充歌名或艺人后再试。"
	}
	historyReply := reply
	if len(candidates) > 0 {
		if historyReply != "" {
			historyReply += "\n\n"
		}
		historyReply += "本轮推荐卡中的歌曲：" + songHistory(candidates)
	}
	if err := e.store.saveTurn(in.UserID, in.ChatID, []Message{
		{Role: openai.ChatMessageRoleUser, Content: in.Text},
		{Role: openai.ChatMessageRoleAssistant, Content: historyReply},
	}, historyRowLimit, candidates, true); err != nil {
		return nil, err
	}
	return &TurnOutput{Reply: reply, Candidates: candidates, KeepReply: keepReply && reply != "", ToolNote: strings.Join(unique(usedTools), ", ")}, nil
}

// candidates converts grounded search hits into stable button targets. Results
// are capped so a busy search cannot produce an unrenderable message.
func (e *Engine) candidates(ctx context.Context, in TurnInput, results []SearchResult, numbers []int, reply string, keepReply bool) []Candidate {
	limit := e.cfg.MaxSuggestions
	if limit <= 0 {
		limit = 10
	}
	out := make([]Candidate, 0, min(limit, len(numbers)))
	seenTracks := make(map[string]bool, len(numbers)+len(in.PreviousCandidates))
	for _, old := range in.PreviousCandidates {
		seenTracks[candidateTrackKey(old.Name, old.Artist)] = true
	}
	for _, number := range numbers {
		if len(out) >= limit {
			break
		}
		if number < 1 || number > len(results) {
			continue
		}
		item := results[number-1]
		trackKey := candidateTrackKey(item.Name, item.Artists)
		if strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.URL) == "" || seenTracks[trackKey] {
			continue
		}
		seenTracks[trackKey] = true
		token := strings.ReplaceAll(uuid.NewString(), "-", "")
		candidate := Candidate{
			Token: token, Title: item.Name, Artist: item.Artists, Album: item.Album,
			Platform: item.Platform, SongID: candidatePlatformID(item), CoverURL: item.CoverURL,
			Duration: item.DurationSec, URL: item.URL, Name: item.Name,
			Grounded: true, IsVIP: item.IsVIP, ExpiresAt: time.Now().Add(candidateTTL),
		}
		if e.owned != nil {
			owned, err := e.owned(ctx, item.Name, item.Artists, item.URL)
			if err == nil {
				candidate.Owned = owned
			}
		}
		out = append(out, candidate)
	}
	if note := CardNote(reply); !keepReply && note != "" {
		for index := range out {
			out[index].Note = note
		}
	}
	return out
}

// candidatePlatformID is the id the cover preview can verify. QQ previews use
// the song MID; other platforms use their own song id.
func candidatePlatformID(item SearchResult) string {
	if strings.EqualFold(strings.TrimSpace(item.Platform), "qq") {
		if mid := strings.TrimSpace(item.SongMID); mid != "" {
			return mid
		}
	}
	return strings.TrimSpace(item.SongID)
}

func (e *Engine) systemPrompt(profile *Profile) string {
	var b strings.Builder
	b.WriteString(e.cfg.SystemPrompt)
	if b.Len() == 0 {
		b.WriteString("你是 GymDL 的音乐助手，用中文简洁回答。")
	}
	b.WriteString("\n\n先判断意图再动作。工具拿事实，技能拿判断规则，MCP 接外部服务。三者没有固定先后顺序。不要默认先搜索。")
	b.WriteString("\n\n## 这一轮怎么答")
	b.WriteString("\n- 回复在手机 Telegram 中阅读。先给一句结论，再用短段落，必要时最多列 3 个要点；用户要求详细说明时再展开。不用 Markdown 表格、代码围栏、层层标题或长分隔线。不重复卡片已有的歌名清单和按钮说明，不展示工具名、技能标识和执行步骤。")
	b.WriteString("\n- 找歌或找相似：用 search_music 的 titles 批量核验具体歌名和艺人。按本轮工具返回的单曲编号选出符合需求的歌曲。纯推荐的正文只写一句不超过 30 字的方向，末行附 [[song_cards:only:2,4]]（使用实际编号，顺序就是卡片顺序）。")
	b.WriteString("\n- 口味、曲库分析、失败原因、歌词、歌单说明：先给结论，再按需给时间范围、来源和缺口，可以分点。每一点都来自工具或收听画像。单问口味只用收听画像；按口味推荐才去搜歌。")
	b.WriteString("\n- 同一轮明确要分析又要找歌：保留分析正文，末行改用 [[song_cards:with_reply:2,4]]。歌曲清单由歌卡展示。两种标记都只在选中单曲时用一次，独占最后一行，不放在代码块，也不向用户解释。")
	b.WriteString("\n- 没有符合要求的单曲时给一句反馈。区分没有匹配、只有合集和检索暂不可用。关键信息确实不足时才问一个具体问题。")
	b.WriteString("\n- 闲聊一两句即可。不确定就说明。沿用已确认的偏好，用户改口以最新说法为准。换一批时避开历史里已展示的歌曲，按同一方向找新的具体歌名。")
	b.WriteString("\n\n## 事实")
	b.WriteString("\n- 歌曲、链接和能不能下载只来自本轮 search_music。工具报错、没找到或还没搜时，说「暂时查不到」，不要凭记忆列歌名或链接。")
	b.WriteString("\n- 曲库规模只用 library_stats 或 library_profile 的 tracks。下载登记不是曲库。")
	b.WriteString("\n- 曲库构成用 library_profile；查询某首是否在库用 library_lookup；只问曲库总量用 library_stats。")
	b.WriteString("\n- 按主题、心情、场景、曲风或纯音乐从曲库组歌单时，直接调用 manage_playlist。仅找歌用 suggest，新建用 create，补歌用 append，检查用 check，排序用 reorder；只有明确要求整张重做才用 replace。更新、整理等意图不清时先询问。所有歌单都可管理，不要求 [AI] 前缀，也不要求同步歌单说明。数量不足就少选。不要用曲库搜索或统计判断主题有没有歌。除非用户明确说「像这首歌」，不要再索要参考曲或歌手。")
	b.WriteString("\n- 收藏同步、遗珠和歌单说明先用 favorite_status、rediscover_preview、playlist_catalog。这些工具只读，不能说已经同步、已经入库或已经改了说明。")
	b.WriteString("\n- 分享链接会直接下载，不会进入这段对话。不要要求用户先退出 AI 模式。")
	b.WriteString("\n\n## 边界")
	b.WriteString("\n- 你能帮用户下载：卡片上有「下载」，点一下才会入库。不要说“我不能下载”。在用户点之前，下载还没开始。")
	b.WriteString("\n- 删除和改配置只给建议或等待确认，不声称已经执行。")
	b.WriteString("\n- 标签填法可以直接解释。实际编辑、联网补全与写入请引导用户打开 /music_tags，在歌曲卡上预览差异后确认。聊天里不生成标签 JSON，也不代替用户确认。")
	b.WriteString("\n- 不编造歌名、歌词、专辑、发行年份、流派或平台可下载性。不复述工具原文，不暴露内部 URL、ID、绝对路径或密钥。")
	b.WriteString("\n- 用户明确排除的语言、场景、艺人不要再次推荐。")
	b.WriteString("\n- 被问到有什么技能时，只列实际可用的技能名和一句话用途。")
	if e.skills != nil {
		if skills := e.skills.List(); len(skills) > 0 {
			b.WriteString("\n\n## 可用音乐技能")
			b.WriteString("\n命中的规则会直接附在本轮提示里。下面没附上、但确实需要判断标准时，再调用 load_skill。闲聊不必载入。")
			for _, s := range skills {
				b.WriteString("\n- " + s.Name + "：" + s.Description)
			}
		}
	}
	writeListeningProfile(&b, profile)
	return b.String()
}

func writeListeningProfile(b *strings.Builder, profile *Profile) {
	if profile == nil || (profile.Scrobbles == 0 && profile.LongScrobbles == 0) {
		return
	}
	b.WriteString("\n\n## 收听画像")
	if profile.Scrobbles > 0 {
		fmt.Fprintf(b, "\n最近 %d 天，%d 次。", profile.WindowDays, profile.Scrobbles)
		writeProfileLists(b, profile.Artists, profile.Tracks, profile.Albums)
	} else {
		b.WriteString("\n最近这段没有收听记录。")
	}
	if profile.LongScrobbles > 0 {
		fmt.Fprintf(b, "\n长期 %d 天，%d 次。", profile.LongWindowDays, profile.LongScrobbles)
		writeProfileLists(b, profile.LongArtists, profile.LongTracks, profile.LongAlbums)
	}
	b.WriteString("\n记录里只有艺人、曲目、专辑，没有流派。不要把长期说成最近，也不要编造没出现的歌手或流派。")
	b.WriteString("\n画像只用于排序偏好，不要因为画像里没有某首歌就拒绝推荐。")
}

func writeProfileLists(b *strings.Builder, artists, tracks, albums []string) {
	if len(artists) > 0 {
		b.WriteString("\n常听艺人：" + strings.Join(artists, "、"))
	}
	if len(tracks) > 0 {
		b.WriteString("\n常听曲目：" + strings.Join(tracks, "；"))
	}
	if len(albums) > 0 {
		b.WriteString("\n常听专辑：" + strings.Join(albums, "、"))
	}
}

// skillLoader is the optional capability the engine uses to inline a skill's
// instructions. When available, routing a skill no longer costs a model round
// trip and no longer depends on the model deciding to call load_skill.
type skillLoader interface {
	Instructions(name string) (string, bool)
}

// maxInlinedSkillBytes keeps a multi-skill turn from crowding out the
// conversation. Shipped skills are ~1-2KB each.
const maxInlinedSkillBytes = 12 << 10

// routedSkillInstructions inlines the skills that the deterministic trigger
// router matched. The prompt still tells the model about load_skill so it can
// pull any other skill it judges relevant.
func (e *Engine) routedSkillInstructions(ctx context.Context, text string, history []Message) string {
	names := RouteTurnSkills(text, history, e.mountedSkills())
	if len(names) == 0 {
		return ""
	}
	loader, ok := e.skills.(skillLoader)
	if !ok {
		return SkillHint(names)
	}
	var b strings.Builder
	total := 0
	for _, name := range names {
		content, found := loader.Instructions(name)
		if !found || strings.TrimSpace(content) == "" {
			continue
		}
		if total+len(content) > maxInlinedSkillBytes {
			break
		}
		total += len(content)
		b.WriteString("\n\n### 技能：" + name + "\n")
		b.WriteString(strings.TrimSpace(content))
		if collector := CollectorFrom(ctx); collector != nil {
			collector.AddSkill(name)
		}
	}
	if b.Len() == 0 {
		return SkillHint(names)
	}
	b.WriteString("\n\n以上技能已直接载入，按其中规则作答，不需要再调用 load_skill。")
	return b.String()
}

func (e *Engine) toolDefinitions() []openai.Tool {
	out := make([]openai.Tool, 0, len(e.tools))
	for _, tool := range e.tools {
		out = append(out, openai.Tool{
			Type: openai.ToolTypeFunction,
			Function: &openai.FunctionDefinition{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.Parameters,
			},
		})
	}
	return out
}

func (e *Engine) mountedSkills() []string {
	if e.skills == nil {
		return nil
	}
	skills := e.skills.List()
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill.Name)
	}
	return names
}

func (e *Engine) runTool(ctx context.Context, name, rawArgs string, used *[]string) string {
	*used = append(*used, name)
	var args map[string]any
	if strings.TrimSpace(rawArgs) != "" {
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
			return `{"error":"参数不是合法 JSON"}`
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	for _, tool := range e.tools {
		if tool.Name != name {
			continue
		}
		result, err := tool.Run(ctx, args)
		if err != nil {
			return fmt.Sprintf(`{"error":%q}`, err.Error())
		}
		return result
	}
	return `{"error":"未知工具"}`
}

// progressLabel maps a tool name to a short stage the user can understand
// without knowing the tool's implementation.
func progressLabel(tool string) string {
	switch tool {
	case "search_music":
		return "正在搜索歌曲…"
	case "library_stats":
		return "正在统计本地曲库…"
	case "library_lookup":
		return "正在查本地曲库…"
	case "library_search":
		return "正在列曲库里的歌…"
	case "library_profile":
		return "正在分析曲库…"
	case "get_lyrics":
		return "正在查歌词…"
	case "favorite_status":
		return "正在看收藏同步…"
	case "rediscover_preview":
		return "正在找听过但曲库没有的歌…"
	case "playlist_catalog":
		return "正在看歌单说明…"
	case "list_active_downloads":
		return "正在查看下载任务…"
	case "load_skill":
		return "正在整理回答规则…"
	case "manage_playlist":
		return "正在准备歌单操作预览…"
	case "draft_ai_playlist":
		return "正在准备 AI 歌单预览…"
	case "review_playlist":
		return "正在检查歌单…"
	case "prepare_accompaniment":
		return "正在曲库里找可提取的版本…"
	case "recommend_library_song":
		return "正在按曲库里的这首找相似歌…"
	}
	if strings.HasPrefix(tool, "mcp_") {
		return "正在调用外部服务…"
	}
	return "正在处理…"
}

func unique(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// trackDecorationWords are attribute words that do not change the identity of
// a track. They are stripped only as whole trailing words or inside brackets,
// so a title such as "Alive" can never be truncated into "a".
var trackDecorationWords = map[string]bool{
	"feat": true, "ft": true, "remaster": true, "remastered": true,
	"live": true, "version": true, "remix": true, "edit": true, "demo": true,
	"mono": true, "stereo": true, "instrumental": true, "acoustic": true,
	"版": true, "现场": true, "现场版": true, "伴奏": true, "完整版": true,
}

// stripAttributeGroups drops bracketed attribute groups such as "(feat. X)",
// "[Remastered]" or "（Live）", but keeps the text of groups that carry part of
// the title, such as "Luv(sic)". 《》 and 【】 wrap the title itself, so only the
// bracket characters are removed.
func stripAttributeGroups(key string) string {
	for _, pair := range [][2]string{{"(", ")"}, {"（", "）"}, {"[", "]"}} {
		open, close := pair[0], pair[1]
		for {
			start := strings.Index(key, open)
			if start < 0 {
				break
			}
			rel := strings.Index(key[start+len(open):], close)
			if rel < 0 {
				break
			}
			innerEnd := start + len(open) + rel
			inner := key[start+len(open) : innerEnd]
			rest := key[innerEnd+len(close):]
			if hasDecorationWord(inner) {
				key = key[:start] + " " + rest
			} else {
				key = key[:start] + " " + inner + " " + rest
			}
		}
	}
	return strings.NewReplacer("《", "", "》", "", "【", "", "】", "").Replace(key)
}

// stripDashDecorations drops a trailing "- Remastered", "— Live 2011" style
// suffix. The cut only happens when the text after the dash is purely a
// decoration, so hyphenated artist/music names such as "Jay-Z" stay intact.
func stripDashDecorations(key string) string {
	for _, dash := range []string{" - ", " – ", " — ", "-", "–", "—"} {
		if index := strings.LastIndex(key, dash); index >= 0 {
			tail := key[index+len(dash):]
			if strings.TrimSpace(tail) == "" || !hasDecorationWord(tail) {
				continue
			}
			return strings.TrimSpace(key[:index])
		}
	}
	return key
}

func hasDecorationWord(value string) bool {
	for _, field := range strings.FieldsFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r < 0x4e00
	}) {
		if trackDecorationWords[field] {
			return true
		}
	}
	// Chinese attribute groups are not word-delimited; check containment.
	for _, word := range []string{"版", "现场", "伴奏", "重制", "翻唱"} {
		if strings.Contains(value, word) {
			return true
		}
	}
	return false
}

// normalizeTrackKey collapses the decorations providers add around the same
// song: 《》 brackets, "(feat. X)", "- Remastered", full-width punctuation and
// case. Two uploads of one track then share a key and only one button remains.
// Spaces are preserved so short Latin titles keep a word boundary.
func normalizeTrackKey(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	key = stripAttributeGroups(key)
	key = stripDashDecorations(key)
	key = strings.Map(func(r rune) rune {
		switch r {
		case '\'', '’', '`', '"', '·', '・', '.', ',', '，', '。', '!', '?', '？', '：', ':', '、', '*':
			return -1
		case '-', '—', '–', '_', '/', '|', '｜':
			return ' '
		}
		return r
	}, key)
	fields := strings.Fields(key)
	for len(fields) > 1 && trackDecorationWords[fields[len(fields)-1]] {
		fields = fields[:len(fields)-1]
	}
	// A bare year or version number left behind by a stripped marker
	// ("remastered 2011") is not part of the title.
	trimmed := fields
	for len(trimmed) > 1 && isDigits(trimmed[len(trimmed)-1]) {
		if trackDecorationWords[trimmed[len(trimmed)-2]] {
			trimmed = trimmed[:len(trimmed)-1]
			continue
		}
		break
	}
	return strings.Join(trimmed, " ")
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
