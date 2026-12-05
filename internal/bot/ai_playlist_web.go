package bot

import (
	"context"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/utils"
)

// lookupPlaylistTheme supplies bounded, optional evidence without turning web
// results into library candidates or changing the user's original request.
func (s *aiPlaylistService) lookupPlaylistTheme(ctx context.Context, description string) string {
	if s == nil || s.mcpTools == nil || strings.TrimSpace(description) == "" {
		return ""
	}
	tools := s.mcpTools()
	if _, _, ok := playlistWebSearchTool(tools); !ok {
		return ""
	}
	searchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	query := truncateAIPreviewValue(strings.Join(strings.Fields(description), " "), 600)
	query += " 歌单 音乐推荐 代表歌曲 流派 听感"
	query += " 当前日期 " + time.Now().Format("2006-01-02")
	evidence, err := runWebSearchQuery(searchCtx, tools, query)
	if err != nil {
		// Tool errors may include provider URLs or credentials.
		utils.WarnWithFormat("[AI] 主题联网资料暂不可用，继续按曲库资料生成歌单")
		return ""
	}
	return truncatePlaylistWebEvidence(evidence)
}
