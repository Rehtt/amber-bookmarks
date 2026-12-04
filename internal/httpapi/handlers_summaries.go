package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/rehtt/amber-bookmarks/internal/jobs"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

const snippetChars = 120

// summarySnippet 把摘要压成一行并按字符截到约 snippetChars 个，超出加省略号。
func summarySnippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= snippetChars {
		return s
	}
	return strings.TrimSpace(string(r[:snippetChars])) + "…"
}

// handleGenerateSummary 对书签的某个快照版本手动生成摘要，默认最新版本。
// 同一版本已有排队或运行中的摘要任务时返回该任务，不重复入队。
func (s *server) handleGenerateSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	var req struct {
		SnapshotID *int64 `json:"snapshot_id"`
	}
	if hasBody(r) && !decodeJSON(w, r, &req) {
		return
	}
	if _, err := s.store.GetBookmark(r.Context(), id); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	cfg, l, err := jobs.LLMConfig(r.Context(), s.store, s.llmAPIKey)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(l.Invalid) > 0 {
		writeError(w, http.StatusConflict, "llm_settings_invalid", "摘要设置已损坏，请先在设置页检查并保存")
		return
	}
	if !cfg.Configured() {
		writeError(w, http.StatusConflict, "llm_not_configured", "尚未配置 LLM，请先在设置页填写")
		return
	}
	var snapID int64
	if req.SnapshotID != nil {
		sn, err := s.store.GetSnapshot(r.Context(), *req.SnapshotID)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		if sn.BookmarkID != id {
			writeError(w, http.StatusNotFound, "not_found", "快照不存在")
			return
		}
		snapID = sn.ID
	} else {
		sn, err := s.store.LatestSnapshot(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusConflict, "no_snapshot", "该书签还没有快照")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		snapID = sn.ID
	}
	j, err := s.store.EnqueueManual(r.Context(), store.JobKindSummarize, id, &snapID)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.runner.Wake()
	writeJSON(w, http.StatusAccepted, j)
}
