package bot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
	tb "gopkg.in/telebot.v4"
)

type playlistManagementFixture struct {
	mu                       sync.Mutex
	meta                     navidromeAPIPlaylist
	tracks                   []string
	metadataReads            int
	mutateCommentOnTrackRead bool
	partial, lost, absent    bool
	posts, deletes, creates  int
	chat                     string
}

func managementFixture(t *testing.T, tracks []string) (*playlistManagementFixture, *aiPlaylistService, string) {
	t.Helper()
	f := &playlistManagementFixture{meta: navidromeAPIPlaylist{ID: "playlist", Name: "夜间", Comment: "安静的音乐", Public: true}, tracks: slices.Clone(tracks), chat: `{"positions":[3,1,2],"intro":"按艺人排序"}`}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		meta := f.meta
		meta.SongCount = len(f.tracks)
		switch r.URL.Path {
		case "/auth/login":
			writeJSON(t, w, map[string]string{"token": "test-token"})
		case "/api/playlist":
			if r.Method == http.MethodPost {
				var body struct {
					Name, Comment string
					Public        bool
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				f.meta.Name, f.meta.Comment, f.meta.Public = body.Name, body.Comment, body.Public
				f.absent = false
				f.creates++
				writeJSON(t, w, f.meta)
			} else if f.absent {
				writeJSON(t, w, []any{})
			} else {
				writeJSON(t, w, []navidromeAPIPlaylist{meta})
			}
		case "/api/playlist/playlist":
			if r.Method == http.MethodGet {
				f.metadataReads++
			}
			if r.Method == http.MethodPut {
				var body navidromeAPIPlaylist
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				f.meta.Comment, f.meta.Public = body.Comment, body.Public
			}
			meta = f.meta
			meta.SongCount = len(f.tracks)
			writeJSON(t, w, meta)
		case "/api/playlist/playlist/tracks":
			switch r.Method {
			case http.MethodPost:
				var body struct {
					IDs []string `json:"ids"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				f.posts++
				if f.partial {
					f.partial = false
					if len(body.IDs) > 0 {
						f.tracks = append(f.tracks, body.IDs[0])
					}
					http.Error(w, "partial", http.StatusServiceUnavailable)
					return
				}
				f.tracks = append(f.tracks, body.IDs...)
				if f.lost {
					f.lost = false
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				writeJSON(t, w, map[string]bool{"ok": true})
			case http.MethodDelete:
				f.deletes++
				n := len(r.URL.Query()["id"])
				if n > len(f.tracks) {
					t.Error("delete exceeds current playlist")
					n = len(f.tracks)
				}
				f.tracks = slices.Clone(f.tracks[n:])
				writeJSON(t, w, map[string]bool{"ok": true})
			default:
				start, _ := strconv.Atoi(r.URL.Query().Get("_start"))
				end, _ := strconv.Atoi(r.URL.Query().Get("_end"))
				rows := []map[string]any{}
				for i := start; i < min(end, len(f.tracks)); i++ {
					id := f.tracks[i]
					rows = append(rows, map[string]any{"id": strconv.Itoa(i + 1), "mediaFileId": id, "playlistId": "playlist", "title": id, "artist": id, "year": 2000 + i})
				}
				if f.mutateCommentOnTrackRead {
					f.meta.Comment = "外部修改"
					f.mutateCommentOnTrackRead = false
				}
				writeJSON(t, w, rows)
			}
		case "/api/StartActionAndWait":
			var action oliveTinActionRequest
			if err := json.NewDecoder(r.Body).Decode(&action); err != nil {
				t.Error(err)
			}
			if action.ActionID != "check_missing_tracks" {
				t.Errorf("management unexpectedly used OliveTin action %s", action.ActionID)
			}
			writeJSON(t, w, map[string]any{"logEntry": map[string]any{"exitCode": 0, "stdout": "[]"}})
		case "/v1/chat/completions":
			writeChatResponse(t, w, f.chat)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	organizer, err := newPlaylistOrganizerService(&config.PlaylistOrganizerConfig{OliveTinURL: server.URL, NavidromeURL: server.URL, NavidromeUsername: "test", NavidromePassword: "test"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := newAIPlaylistServiceWithClient(&config.AIConfig{BaseUrl: server.URL + "/v1", Model: "test", ApiKey: "test"}, &config.AIPlaylistConfig{PlaylistSize: 80}, organizer, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "gymdl.sqlite3")
	service.resumeStore, err = openAIPlaylistResumeStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.close() })
	return f, service, dbPath
}

func fixturePlan(t *testing.T, s *aiPlaylistService, op playlistOperation, ids []string) aiPlaylistResumePlan {
	t.Helper()
	snapshot, err := s.organizer.managementSnapshot(t.Context(), aiPlaylist{ID: "playlist", Name: "夜间"})
	if err != nil {
		t.Fatal(err)
	}
	draft := &aiPlaylistDraft{Management: &snapshot, ExistingSongIDs: snapshot.Tracks.trackIDs()}
	for _, id := range ids {
		draft.Plan.Playlist = append(draft.Plan.Playlist, aiPlaylistPlanItem{ID: id})
	}
	plan, err := managedResumePlan(pendingAIPlaylistSession{operation: op, draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.resumeStore.Create(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestManagedAppendResumesAfterRestartWithoutReplacingOrDuplicating(t *testing.T) {
	f, s, path := managementFixture(t, []string{"a", "a"})
	plan := fixturePlan(t, s, playlistAppend, []string{"b", "c"})
	f.mu.Lock()
	f.partial = true
	f.mu.Unlock()
	if _, err := s.applyManagedPlaylist(t.Context(), plan); err == nil {
		t.Fatal("partial write should preserve a recovery plan")
	}
	_ = s.resumeStore.Close()
	var err error
	s.resumeStore, err = openAIPlaylistResumeStore(path)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.resumeStore.Load(t.Context(), "playlist")
	if err != nil || saved == nil || !saved.Started || saved.Operation != playlistAppend {
		t.Fatalf("reopened plan=%+v err=%v", saved, err)
	}
	result, err := s.applyManagedPlaylist(t.Context(), *saved)
	if err != nil || result.Count != 2 || result.Preserved != 2 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := s.applyManagedPlaylist(t.Context(), *saved); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.tracks, []string{"a", "a", "b", "c"}) || f.deletes != 0 || f.posts != 2 || !f.meta.Public {
		t.Fatalf("tracks=%v posts=%d deletes=%d", f.tracks, f.posts, f.deletes)
	}
}

func TestManagedReorderPreservesDuplicatesAndResumesPartialReplacement(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"b", "a", "a"})
	snapshot, err := s.organizer.managementSnapshot(t.Context(), aiPlaylist{ID: "playlist", Name: "夜间"})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := s.previewPlaylistOrder(t.Context(), snapshot, "按艺人排序")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := managedResumePlan(pendingAIPlaylistSession{operation: playlistReorder, draft: &draft})
	if err != nil || !slices.Equal(plan.SongIDs, []string{"a", "a", "b"}) {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if err := s.resumeStore.Create(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.partial = true
	f.mu.Unlock()
	if _, err := s.applyManagedPlaylist(t.Context(), plan); err == nil {
		t.Fatal("partial reorder unexpectedly completed")
	}
	saved, err := s.resumeStore.Load(t.Context(), "playlist")
	if err != nil || saved == nil {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
	if _, err := s.applyManagedPlaylist(t.Context(), *saved); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.tracks, []string{"a", "a", "b"}) || !f.meta.Public || f.meta.Comment != "安静的音乐" {
		t.Fatalf("reorder changed content or metadata: %+v %v", f.meta, f.tracks)
	}
}

func TestManagedOperationsRejectExternalChanges(t *testing.T) {
	for _, kind := range []string{"tracks", "name", "comment", "public", "sync", "rules"} {
		t.Run(kind, func(t *testing.T) {
			f, s, _ := managementFixture(t, []string{"a"})
			plan := fixturePlan(t, s, playlistAppend, []string{"b"})
			f.mu.Lock()
			switch kind {
			case "tracks":
				f.tracks = append(f.tracks, "external")
			case "name":
				f.meta.Name = "改名"
			case "comment":
				f.meta.Comment = "新主题"
			case "public":
				f.meta.Public = false
			case "sync":
				f.meta.Sync = true
			case "rules":
				f.meta.Rules = json.RawMessage(`{"all":[]}`)
			}
			f.mu.Unlock()
			if _, err := s.applyManagedPlaylist(t.Context(), plan); err == nil {
				t.Fatal("external change was accepted")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.posts+f.deletes != 0 {
				t.Fatal("changed playlist was written")
			}
		})
	}
}

func TestManagedWriteReconcilesLostResponse(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"a"})
	plan := fixturePlan(t, s, playlistAppend, []string{"b"})
	f.mu.Lock()
	f.lost = true
	f.mu.Unlock()
	if _, err := s.applyManagedPlaylist(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.resumeStore.Load(t.Context(), "playlist"); err != nil || pending != nil {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.posts != 1 || !slices.Equal(f.tracks, []string{"a", "b"}) {
		t.Fatalf("lost response caused replay: posts=%d tracks=%v", f.posts, f.tracks)
	}
}

func TestManagedCreationUsesPlainNameAndPersistsMetadata(t *testing.T) {
	f, s, _ := managementFixture(t, nil)
	f.mu.Lock()
	f.absent = true
	f.mu.Unlock()
	intent := aiPlaylistCreateIntent{OperationID: "operation1", Name: "雨夜", Description: "雨夜安静", Marker: "gymdl-ai-playlist-create:operation1", SongIDs: []string{"a", "b"}}
	created, plan, err := s.finishAIPlaylistCreation(t.Context(), intent, true)
	if err != nil || created.Name != "雨夜" || plan.Metadata == nil || plan.Operation != playlistAppend {
		t.Fatalf("created=%+v plan=%+v err=%v", created, plan, err)
	}
	if _, err := s.processAIPlaylist(t.Context(), created, &plan, false); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creates != 1 || f.meta.Name != "雨夜" || f.meta.Comment != "雨夜安静" || !slices.Equal(f.tracks, intent.SongIDs) {
		t.Fatalf("created playlist=%+v tracks=%v", f.meta, f.tracks)
	}
}

func TestPlaylistOrderRejectsInvalidPermutations(t *testing.T) {
	for _, positions := range [][]int{{1, 2}, {1, 1, 3}, {0, 2, 3}, {1, 2, 4}} {
		if _, err := playlistPermutation([]string{"a", "a", "b"}, positions); err == nil {
			t.Fatalf("accepted positions %v", positions)
		}
	}
	ordered, err := playlistPermutation([]string{"a", "a", "b"}, []int{3, 1, 2})
	if err != nil || !slices.Equal(ordered, []string{"b", "a", "a"}) {
		t.Fatalf("ordered=%v err=%v", ordered, err)
	}
}

func TestManagedTargetIncludesLegacyNamesWithoutDescriptionSync(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"a"})
	for _, name := range []string{"夜间", "[AI] 夜间", "night's, jazz"} {
		f.mu.Lock()
		f.meta.Name = name
		f.mu.Unlock()
		rows, err := s.organizer.managementPlaylists(t.Context())
		if err != nil || len(rows) != 1 || rows[0].Name != name || rows[0].SongCount != 1 {
			t.Fatalf("rows=%+v err=%v", rows, err)
		}
		if _, err := s.organizer.managementSnapshot(t.Context(), rows[0]); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	f.meta.Sync = true
	f.mu.Unlock()
	snapshot, err := s.organizer.readPlaylistReviewSnapshot(t.Context(), playlistcatalog.Playlist{ID: "playlist", Name: f.meta.Name})
	if err != nil || !snapshot.readOnly() {
		t.Fatalf("managed snapshot=%+v err=%v", snapshot, err)
	}
}

func TestManagementSnapshotReadsMetadataOnceBeforeAndOnceAfterTracks(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"a", "b"})
	if _, err := s.organizer.managementSnapshot(t.Context(), aiPlaylist{ID: "playlist", Name: "夜间"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.metadataReads != 2 {
		t.Fatalf("metadata reads = %d, want initial and final verification only", f.metadataReads)
	}
}

func TestManagementSnapshotRejectsMetadataChangedWhileReading(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"a"})
	f.mu.Lock()
	f.mutateCommentOnTrackRead = true
	f.mu.Unlock()
	if _, err := s.organizer.managementSnapshot(t.Context(), aiPlaylist{ID: "playlist", Name: "夜间"}); err == nil {
		t.Fatal("metadata changed during the read was accepted")
	}
}

func TestPlaylistPreviewPagesAndOperationButtons(t *testing.T) {
	app := &BotApp{}
	draft := &aiPlaylistDraft{}
	for i := 1; i <= 23; i++ {
		id := fmt.Sprint(i)
		draft.Plan.Playlist = append(draft.Plan.Playlist, aiPlaylistPlanItem{ID: id})
		draft.Candidates = append(draft.Candidates, aiPlaylistCandidate{ID: id, Title: "Track " + id})
	}
	session := pendingAIPlaylistSession{token: strings.Repeat("a", 32), userID: 42, chatID: 42, message: &tb.Message{ID: 1, Chat: &tb.Chat{ID: 42}}, operation: playlistAppend, target: aiPlaylist{ID: "playlist", Name: "夜间"}, draft: draft, expiresAt: time.Now().Add(time.Minute)}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("register session")
	}
	ctx := &aiPlaylistInteractionTestContext{args: []string{"preview_page", session.token, "1"}, sender: &tb.User{ID: 42}, chat: session.message.Chat, callback: &tb.Callback{Message: session.message}}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	updated, _ := app.getAIPlaylistSession(session.token)
	text := formatAIPlaylistSession(updated)
	if !strings.Contains(text, "11. Track 11") || !strings.Contains(text, "20. Track 20") || strings.Contains(text, "21. Track 21") || !strings.Contains(text, "第 2 / 3 页") {
		t.Fatalf("page=%q", text)
	}
	if !slices.Equal(aiPlaylistDraftIDs(*draft), aiPlaylistDraftIDs(*updated.draft)) {
		t.Fatal("paging changed the plan")
	}
	for op, label := range map[playlistOperation]string{playlistSuggest: "保存为歌单", playlistAppend: "确认补入", playlistReorder: "应用排序", playlistReplace: "确认替换"} {
		updated.operation = op
		markup := aiPlaylistSessionMarkup(updated)
		labels := aiPlaylistButtonLabels(markup)
		if !slices.Contains(labels, label) {
			t.Fatalf("operation=%s labels=%v", op, labels)
		}
		if op == playlistReorder && slices.Contains(labels, "换一批") {
			t.Fatal("reorder offered a new selection")
		}
		assertTelegramButtons(t, markup)
	}
}

func TestExactPlaylistNamesWinOverLegacyFriendlyNames(t *testing.T) {
	names := []string{"[AI] 夜间", "夜间", "夜间散步"}
	for query, want := range map[string]int{"夜间": 1, "[AI] 夜间": 0, "夜间散步": 2} {
		if got, ok := matchVisibleName(query, names); !ok || got != want {
			t.Fatalf("query=%q got=%d ok=%v", query, got, ok)
		}
	}
	if _, ok := matchVisibleName("夜", names); ok {
		t.Fatal("ambiguous name was accepted")
	}
}

func TestSavingSuggestionsReusesThePreviewWithoutCreating(t *testing.T) {
	app := &BotApp{}
	draft := &aiPlaylistDraft{Description: "雨夜", Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a"}, {ID: "b"}}}}
	chat := &tb.Chat{ID: 42, Type: tb.ChatPrivate}
	session := pendingAIPlaylistSession{token: "suggestion", userID: 42, chatID: 42, operation: playlistSuggest, request: "雨夜", draft: draft, expiresAt: time.Now().Add(time.Minute)}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("register suggestion")
	}
	ctx := &aiPlaylistInteractionTestContext{sender: &tb.User{ID: 42}, chat: chat}
	output, err := app.managePlaylistTool(withAITelegram(t.Context(), ctx), map[string]any{"operation": "create", "name": "雨夜散步"})
	if err != nil || !strings.Contains(output, `"wrote":false`) {
		t.Fatalf("result=%s err=%v", output, err)
	}
	updated, ok := app.getAIPlaylistSession(session.token)
	if !ok || !updated.creating || updated.operation != playlistCreate || updated.newPlaylistName != "雨夜散步" || !slices.Equal(aiPlaylistDraftIDs(*draft), aiPlaylistDraftIDs(*updated.draft)) {
		t.Fatalf("saving discarded or replaced the preview: %+v", updated)
	}
}

func TestSavingSuggestionsWithNewRequirementsDoesNotReuseOldTracks(t *testing.T) {
	for _, extra := range []map[string]any{{"request": "改成轻快，不要苦情"}, {"count": 1}} {
		app := &BotApp{}
		session := pendingAIPlaylistSession{
			token: "suggestion", userID: 42, chatID: 42, operation: playlistSuggest, request: "雨夜",
			draft:     &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a"}, {ID: "b"}}}},
			expiresAt: time.Now().Add(time.Minute),
		}
		if !app.registerAIPlaylistSession(session) {
			t.Fatal("register suggestion")
		}
		args := map[string]any{"operation": "create", "name": "雨夜散步"}
		for k, v := range extra {
			args[k] = v
		}
		ctx := &aiPlaylistInteractionTestContext{sender: &tb.User{ID: 42}, chat: &tb.Chat{ID: 42, Type: tb.ChatPrivate}}
		output, err := app.managePlaylistTool(withAITelegram(t.Context(), ctx), args)
		// No AI is configured: regeneration must fail explicitly instead of
		// pretending the unchanged tracks satisfy the listener's refinement.
		if err != nil || !strings.Contains(output, `"opened":false`) || !strings.Contains(output, `"wrote":false`) {
			t.Fatalf("refinement was silently reused: %s err=%v", output, err)
		}
		kept, _ := app.getAIPlaylistSession(session.token)
		if kept.operation != playlistSuggest || kept.creating || len(kept.draft.Plan.Playlist) != 2 {
			t.Fatalf("failed regeneration destroyed original preview: %+v", kept)
		}
	}
}

func TestPlaylistCountRefinementPreservesThemeAndHasOneCanonicalQuantity(t *testing.T) {
	request := "雨夜，粤语，不要现场\n用户指定数量：12 首；不足时少选。\n补充要求：温柔一点"
	got := playlistRequestWithCount(request, 6)
	if strings.Contains(got, "12 首") || strings.Count(got, "用户指定数量：") != 1 ||
		!strings.Contains(got, "雨夜，粤语，不要现场") || !strings.Contains(got, "温柔一点") || !strings.Contains(got, "6 首") {
		t.Fatalf("quantity refinement = %q", got)
	}
	if playlistRequestWithCount(got, 6) != got {
		t.Fatal("quantity normalization is not idempotent")
	}
}

func TestPlaylistCountSupportsAppendAndRejectsReorderOrCheck(t *testing.T) {
	for _, op := range []playlistOperation{playlistSuggest, playlistCreate, playlistAppend, playlistReplace, playlistReorder, playlistCheck} {
		app := &BotApp{}
		ctx := &aiPlaylistInteractionTestContext{sender: &tb.User{ID: 42}, chat: &tb.Chat{ID: 42, Type: tb.ChatPrivate}}
		output, err := app.managePlaylistTool(withAITelegram(t.Context(), ctx), map[string]any{
			"operation": string(op), "name": "夜间", "request": "温柔的中文歌", "count": 5,
		})
		if err != nil {
			t.Fatal(err)
		}
		rejected := strings.Contains(output, "歌曲数量只适用于")
		if rejected != (op == playlistReorder || op == playlistCheck) {
			t.Fatalf("operation %s quantity validation = %s", op, output)
		}
	}
}

func TestStructuredPlaylistSeedKeepsSimilarityAndConstraints(t *testing.T) {
	for _, request := range []string{
		"以周杰伦的晴天为听感参考，6首，不要周杰伦，不要现场版",
		"像这首歌 七里香 - 周杰伦\n6首，不要周杰伦，不要现场版",
	} {
		got := playlistRequestWithSeed(request, "晴天", "周杰伦")
		seed, ok := splitPlaylistSeed(got)
		if !ok || seed.Title != "晴天" || seed.Artist != "周杰伦" ||
			!strings.Contains(seed.Theme, "不要周杰伦") || !strings.Contains(seed.Theme, "不要现场版") || !strings.Contains(seed.Theme, "6首") {
			t.Fatalf("structured reference became a plain theme: %+v request=%q", seed, got)
		}
		if strings.Contains(got, "七里香") {
			t.Fatal("old reference survived a new explicit seed")
		}
	}
	if got := playlistRequestWithSeed("", "晴天", "周杰伦"); got != "像这首歌 晴天 - 周杰伦" {
		t.Fatalf("seed-only request = %q", got)
	}
}

func TestPlaylistGenerationKeepsOriginalTurnInsteadOfLossyToolRewrite(t *testing.T) {
	raw := "创建一张歌单，像晴天一样，6首，不要周杰伦，不要现场版"
	ctx := withAIPlaylistUserRequest(t.Context(), raw)
	if got := playlistRequestFromTurn(ctx, "清新流行的歌曲", "晴天"); got != raw {
		t.Fatalf("listener constraints were discarded: %q", got)
	}
	if got := playlistRequestFromTurn(ctx, "", "晴天"); got != raw {
		t.Fatal("seed-only tool lost listener constraints")
	}
	if got := playlistRequestFromTurn(ctx, "", ""); got != "" {
		t.Fatal("saving a preview invented new generation requirements")
	}
}

func TestAIPlaylistChatStatusUsesActualGenerationStateAndCount(t *testing.T) {
	app := &BotApp{}
	collector := aichat.NewCollector()
	collector.AddFollowUp(aichat.FollowUp{Kind: "playlist_preview_status", Token: "session"})
	session := pendingAIPlaylistSession{token: "session", chatID: 42, userID: 42, processing: true, requestedCount: 6, expiresAt: time.Now().Add(time.Minute)}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("register session")
	}
	status, ok := app.aiPlaylistTurnStatus(collector)
	if !ok || !strings.Contains(status, "正在生成") || strings.Contains(status, "6 首") {
		t.Fatalf("pending status invented results: %q", status)
	}
	session.processing = false
	session.draft = &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a"}, {ID: "b"}}}}
	app.updateAIPlaylistSession(session)
	status, ok = app.aiPlaylistTurnStatus(collector)
	if !ok || !strings.Contains(status, "共 2 首") || strings.Contains(status, "6 首") {
		t.Fatalf("completed status ignored actual count: %q", status)
	}
	if text, markup := app.aiFollowUpCard(collector); text != "" || markup != nil {
		t.Fatal("status marker created an unrelated action card")
	}
}

func TestPlaylistSelectionCanStaySmallAndCanReturnNoMatches(t *testing.T) {
	f, s, _ := managementFixture(t, nil)
	candidates := []aiPlaylistCandidate{}
	selected := []aiPlaylistPlanItem{}
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("song%d", i)
		candidates = append(candidates, aiPlaylistCandidate{ID: id, Title: id, Artist: id})
		if i <= 7 {
			selected = append(selected, aiPlaylistPlanItem{ID: id})
		}
	}
	data, _ := json.Marshal(aiPlaylistPlan{Playlist: selected})
	f.mu.Lock()
	f.chat = string(data)
	f.mu.Unlock()
	plan, fallback, err := s.planPlaylistOrFallback(t.Context(), "适合雨夜", aiPlaylistSemanticQuery{}, candidates, aiPlaylistCandidate{}, false)
	if err != nil || fallback || len(plan.Playlist) != 7 {
		t.Fatalf("quality selection=%+v fallback=%v err=%v", plan, fallback, err)
	}
	f.mu.Lock()
	f.chat = `{"playlist":[],"intro":"没有足够贴题的歌"}`
	f.mu.Unlock()
	plan, fallback, err = s.planPlaylistOrFallback(t.Context(), "适合雨夜", aiPlaylistSemanticQuery{}, candidates, aiPlaylistCandidate{}, false)
	if err == nil || fallback || len(plan.Playlist) != 0 {
		t.Fatalf("empty model choice was replaced: %+v err=%v", plan, err)
	}
}

func TestWebPreviewMakesAllTracksAvailableForPaging(t *testing.T) {
	draft := aiPlaylistDraft{}
	for i := 0; i < 23; i++ {
		id := fmt.Sprint(i)
		draft.Plan.Playlist = append(draft.Plan.Playlist, aiPlaylistPlanItem{ID: id})
		draft.Candidates = append(draft.Candidates, aiPlaylistCandidate{ID: id, Title: id})
	}
	rows := webPreviewSongs(draft, true)
	if len(rows) != 23 || rows[22].Title != "22" {
		t.Fatalf("preview truncated songs needed by later pages: %+v", rows)
	}
}

func TestPlaylistOrderPresetDetection(t *testing.T) {
	cases := map[string]string{
		"按艺人排序":        "artist",
		"按歌手分组":        "artist",
		"按年份从早到晚排序":    "year",
		"按年代排序":        "year",
		"按听感由舒缓到有活力排序": "flow",
		"舒缓一点，最后放有活力的": "flow",
		"先放新歌，最后放老歌":   "",
		"把活力强的歌放最后":    "",
	}
	for request, want := range cases {
		if got := playlistOrderPreset(request); got != want {
			t.Fatalf("%q: got %q want %q", request, got, want)
		}
	}
}

func TestPlaylistOrderPresetSortsByArtist(t *testing.T) {
	tracks := []playlistReviewTrack{
		{ID: "1", Title: "B2", Artist: "Float", Year: 2019},
		{ID: "2", Title: "A1", Artist: "Alpha", Year: 2021},
		{ID: "3", Title: "B1", Artist: "Float", Year: 2017},
		{ID: "4", Title: "A2", Artist: "Alpha", Year: 2018},
		{ID: "5", Title: "C1", Artist: "Float", Year: 2017},
	}
	ordered, err := sortPlaylistPreset(tracks, "artist", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(ordered))
	for _, track := range ordered {
		got = append(got, track.ID)
	}
	if want := []string{"4", "2", "3", "5", "1"}; !slices.Equal(got, want) {
		t.Fatalf("ordered=%v want %v", got, want)
	}
}

func TestPlaylistOrderPresetSortsByYear(t *testing.T) {
	tracks := []playlistReviewTrack{
		{ID: "1", Title: "one", Year: 2020},
		{ID: "2", Title: "two", Year: 0},
	}
	if _, err := sortPlaylistPreset(tracks, "year", nil); err == nil {
		t.Fatal("expected missing year error")
	}
	tracks = []playlistReviewTrack{
		{ID: "1", Title: "one", Year: 2020},
		{ID: "2", Title: "two", Year: 1999},
		{ID: "3", Title: "three", Year: 2020},
	}
	ordered, err := sortPlaylistPreset(tracks, "year", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{ordered[0].ID, ordered[1].ID, ordered[2].ID}
	if want := []string{"2", "1", "3"}; !slices.Equal(got, want) {
		t.Fatalf("ordered=%v want %v", got, want)
	}
}

func TestPlaylistOrderPresetSortsFlowByStoredTags(t *testing.T) {
	tracks := []playlistReviewTrack{
		{ID: "rock", Title: "Loud"},
		{ID: "unknown", Title: "Mystery"},
		{ID: "calm", Title: "Quiet"},
		{ID: "mid", Title: "Coffee"},
	}
	features := playlistFeatureIndex([]aiPlaylistCandidate{
		{ID: "rock", Mood: "热血激昂", Genre: "摇滚"},
		{ID: "calm", Mood: "安静舒缓", Genre: "钢琴"},
		{ID: "mid", Mood: "温暖惬意", Genre: "爵士"},
	})
	ordered, err := sortPlaylistPreset(tracks, "flow", features)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(ordered))
	for _, track := range ordered {
		got = append(got, track.ID)
	}
	if want := []string{"calm", "mid", "unknown", "rock"}; !slices.Equal(got, want) {
		t.Fatalf("ordered=%v want %v", got, want)
	}
}

func TestPlaylistOrderPresetSortsChineseArtistsByPinyin(t *testing.T) {
	tracks := []playlistReviewTrack{
		{ID: "zhou", Title: "晴天", Artist: "周杰伦"},
		{ID: "chen", Title: "十年", Artist: "陈奕迅"},
		{ID: "alin", Title: "给我一个理由忘记", Artist: "A-Lin"},
	}
	ordered, err := sortPlaylistPreset(tracks, "artist", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{ordered[0].ID, ordered[1].ID, ordered[2].ID}
	if want := []string{"alin", "chen", "zhou"}; !slices.Equal(got, want) {
		t.Fatalf("ordered=%v want %v", got, want)
	}
}

func TestManagedReorderCanBeUndone(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"b", "a"})
	snapshot, err := s.organizer.managementSnapshot(t.Context(), aiPlaylist{ID: "playlist", Name: "夜间"})
	if err != nil {
		t.Fatal(err)
	}
	previous := snapshot.Tracks.trackIDs()
	draft, err := s.previewPlaylistOrder(t.Context(), snapshot, "按艺人排序")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := managedResumePlan(pendingAIPlaylistSession{operation: playlistReorder, draft: &draft})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.resumeStore.Create(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := s.applyManagedPlaylist(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	result, planCreated, err := s.undoPlaylistOrder(t.Context(), aiPlaylistOrderUndo{
		PlaylistID: "playlist", PlaylistName: "夜间", PreviousIDs: previous, AppliedIDs: plan.SongIDs,
	})
	if err != nil || planCreated || result.Count != 2 {
		t.Fatalf("undo result=%+v planCreated=%t err=%v", result, planCreated, err)
	}
	f.mu.Lock()
	if !slices.Equal(f.tracks, previous) || !f.meta.Public || f.meta.Comment != "安静的音乐" {
		t.Fatalf("undo did not restore the previous order: %v %+v", f.tracks, f.meta)
	}
	f.mu.Unlock()
	if saved, err := s.resumeStore.Load(t.Context(), "playlist"); err != nil || saved != nil {
		t.Fatalf("undo left a recovery plan: %+v err=%v", saved, err)
	}
}

func TestManagedReorderUndoRejectsLaterEdits(t *testing.T) {
	f, s, _ := managementFixture(t, []string{"b", "a"})
	snapshot, err := s.organizer.managementSnapshot(t.Context(), aiPlaylist{ID: "playlist", Name: "夜间"})
	if err != nil {
		t.Fatal(err)
	}
	previous := snapshot.Tracks.trackIDs()
	draft, err := s.previewPlaylistOrder(t.Context(), snapshot, "按艺人排序")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := managedResumePlan(pendingAIPlaylistSession{operation: playlistReorder, draft: &draft})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.resumeStore.Create(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := s.applyManagedPlaylist(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.tracks = slices.Clone(f.tracks)
	f.tracks[0], f.tracks[1] = f.tracks[1], f.tracks[0]
	f.mu.Unlock()
	if _, planCreated, err := s.undoPlaylistOrder(t.Context(), aiPlaylistOrderUndo{
		PlaylistID: "playlist", PlaylistName: "夜间", PreviousIDs: previous, AppliedIDs: plan.SongIDs,
	}); err == nil || planCreated {
		t.Fatalf("undo accepted a playlist edited after sorting: err=%v planCreated=%t", err, planCreated)
	}
	if saved, err := s.resumeStore.Load(t.Context(), "playlist"); err != nil || saved != nil {
		t.Fatalf("rejected undo wrote a recovery plan: %+v err=%v", saved, err)
	}
}
