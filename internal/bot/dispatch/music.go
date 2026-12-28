package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nichuanfang/gymdl/internal/audiodupe"
	"github.com/nichuanfang/gymdl/internal/musicdedupe"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

// HandleMusic
// ---------------------------
// 🎵 音乐处理逻辑
// ---------------------------
func (s *Session) HandleMusic(p music.Processor) error {
	bot := s.Bot
	msg := s.Msg

	_, _ = bot.Edit(msg, fmt.Sprintf("✅ 已识别【<b>%s</b>】链接\n\n🎵 下载中，请稍候…", p.Name()), tb.ModeHTML)

	preflightStopped := false
	_, err := music.RunWorkflowWithHooks(context.Background(), p, s.Link, func(progress string) {
		_, _ = bot.Edit(msg, fmt.Sprintf("🎵 %s", utils.EscapeHTML(progress)), tb.ModeHTML)
	}, music.WorkflowHooks{Before: func() error {
		if s.BeforeDownload != nil {
			err := s.BeforeDownload()
			preflightStopped = err != nil
			return err
		}
		return nil
	}, BeforeStore: func() error {
		for _, song := range nonNilMusicSongs(p.Songs()) {
			// Provider-reported sizes can predate tag and cover writes.
			if file, err := os.Stat(song.MusicPath); err == nil && file.Mode().IsRegular() {
				song.MusicSize = file.Size()
			}
		}
		err := reviewSessionAudio(s, p)
		if err == nil {
			return nil
		}
		var match *audiodupe.LibraryMatch
		if errors.As(err, &match) && match.Decision == audiodupe.DecisionConfirm && s.AskSimilar != nil {
			preflightStopped = true
			return s.AskSimilar(err)
		}
		return err
	}, After: func(songs []*music.SongInfo) error {
		s.setStoredMusicPaths(songs)
		if s.OnMusicDownloaded != nil {
			s.OnMusicDownloaded(songs)
		}
		return nil
	}})
	if err != nil {
		if preflightStopped {
			return err
		}
		_, _ = bot.Edit(msg, fmt.Sprintf("❌ %s", utils.EscapeHTML(utils.TruncateString(err.Error(), 400))), tb.ModeHTML)
		return err
	}

	// 成功反馈
	s.sendMusicFeedback(p)
	utils.InfoWithFormat("[Telegram] 入库成功!")
	return nil
}

func (s *Session) sendMusicFeedback(p music.Processor) {
	songs := nonNilMusicSongs(p.Songs())
	if len(songs) == 0 {
		_, _ = s.Bot.Edit(s.Msg, "⚠️ 没有检测到有效歌曲", tb.ModeHTML)
		return
	}
	var sourceURL string
	if len(songs) == 1 && musicdedupe.IsSingleTrackLink(p.Name(), s.Link) {
		sourceURL = s.Link
	}
	s.editMusicSuccess(formatMusicFeedback(songs), songs, sourceURL)
}

func formatMusicFeedback(songs []*music.SongInfo) string {
	songs = nonNilMusicSongs(songs)
	if len(songs) == 0 {
		return "⚠️ 没有检测到有效歌曲"
	}
	blocks := []string{"🎉 <b>入库成功！</b>"}
	if len(songs) > 1 {
		blocks = append(blocks, fmt.Sprintf("已成功添加 <b>%d</b> 首歌曲至曲库：", len(songs)))
	}
	for _, song := range songs {
		title := strings.TrimSpace(song.SongName)
		if title == "" {
			title = "未命名"
		}
		lines := []string{"歌曲: " + utils.EscapeHTML(utils.TruncateString(title, 80))}
		if artist := strings.TrimSpace(song.SongArtists); artist != "" {
			lines = append(lines, "艺人: "+utils.EscapeHTML(utils.TruncateString(artist, 80)))
		}
		if album := strings.TrimSpace(song.SongAlbum); album != "" {
			lines = append(lines, "专辑: "+utils.EscapeHTML(utils.TruncateString(album, 80)))
		}
		if quality := musicQualityLine(song); quality != "" {
			lines = append(lines, quality)
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	blocks = append(blocks, "入库状态: "+utils.EscapeHTML(tidyStorageLabel(songs[0].Tidy)))
	return strings.Join(blocks, "\n\n")
}

func musicQualityLine(song *music.SongInfo) string {
	if song == nil {
		return ""
	}
	return utils.AudioQualityLine(song.FileExt, song.Bitrate, song.MusicSize)
}

func reviewSessionAudio(s *Session, p music.Processor) error {
	songs := nonNilMusicSongs(p.Songs())
	if len(songs) != 1 || strings.TrimSpace(songs[0].MusicPath) == "" {
		return nil
	}
	return audiodupe.ReviewFileWithLyric(context.Background(), songs[0].MusicPath, float64(songs[0].Duration), songs[0].LyricEvidence, s.AcceptSimilarAudio)
}

func nonNilMusicSongs(songs []*music.SongInfo) []*music.SongInfo {
	valid := make([]*music.SongInfo, 0, len(songs))
	for _, song := range songs {
		if song != nil {
			valid = append(valid, song)
		}
	}
	return valid
}

func tidyStorageLabel(tidy string) string {
	if strings.EqualFold(strings.TrimSpace(tidy), "WEBDAV_PENDING") {
		return "待上传（NAS 恢复后自动补传）"
	}
	return strings.ToUpper(tidy)
}

func (s *Session) editMusicSuccess(text string, songs []*music.SongInfo, sourceURL string) {
	options := []interface{}{tb.ModeHTML}
	var actionTokens []string
	var actionMarkup *tb.ReplyMarkup
	if s.CreateMusicActionMarkup != nil {
		for _, song := range songs {
			token, markup := s.CreateMusicActionMarkup(song, sourceURL)
			if token == "" || markup == nil {
				continue
			}
			actionTokens = append(actionTokens, token)
			if actionMarkup == nil {
				actionMarkup = &tb.ReplyMarkup{}
			}
			actionMarkup.InlineKeyboard = append(actionMarkup.InlineKeyboard, markup.InlineKeyboard...)
		}
	}
	if actionMarkup != nil {
		options = append(options, actionMarkup)
	}

	updated, err := s.Bot.Edit(s.Msg, text, options...)
	if err != nil {
		utils.WarnWithFormat("[Telegram] 更新入库成功消息失败: %v", err)
		return
	}
	if len(actionTokens) > 0 && s.SetMusicActionMessages != nil {
		if updated == nil {
			updated = s.Msg
		}
		var userID, chatID int64
		if s.User != nil {
			userID = s.User.ID
		}
		if s.Context != nil && s.Context.Chat() != nil {
			chatID = s.Context.Chat().ID
		}
		s.SetMusicActionMessages(actionTokens, updated, actionMarkup, userID, chatID)
	}
}

func (s *Session) setStoredMusicPaths(songs []*music.SongInfo) {
	if s.Cfg == nil || s.Cfg.Tidy == nil {
		return
	}
	for _, song := range songs {
		if song == nil || song.MusicPath == "" {
			continue
		}
		if strings.EqualFold(song.Tidy, "WEBDAV_PENDING") {
			song.MusicPath = ""
			continue
		}
		if stored := music.StoredFilePath(song, s.Cfg.Tidy); stored != "" {
			song.MusicPath = stored
		}
	}
}
