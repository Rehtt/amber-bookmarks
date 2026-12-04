package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

const (
	defaultJobListLimit = 50
	maxJobListLimit     = 200
)

func (s *server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.JobFilter{Limit: defaultJobListLimit}
	if v := q.Get("status"); v != "" {
		switch v {
		case store.JobQueued, store.JobRunning, store.JobDone, store.JobFailed:
			f.Status = v
		default:
			writeError(w, http.StatusBadRequest, "invalid_request", "status 只能是 queued、running、done 或 failed")
			return
		}
	}
	if v := q.Get("bookmark_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "bookmark_id 必须是正整数")
			return
		}
		f.BookmarkID = id
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxJobListLimit {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 "+strconv.Itoa(maxJobListLimit)+" 之间")
			return
		}
		f.Limit = n
	}
	// 多取一条判断有没有被截断，页面据此提示“只显示最近 N 个”，恰好 N 个时不会误报。
	limit := f.Limit
	f.Limit = limit + 1
	items, err := s.store.ListJobs(r.Context(), f)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	truncated := len(items) > limit
	if truncated {
		items = items[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "truncated": truncated})
}

// handleRetryJob 为失败的任务新建同类任务。该书签已有活跃任务时返回它，不新建，也不修改失败任务。
func (s *server) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	j, err := s.store.RetryJob(r.Context(), id)
	if errors.Is(err, store.ErrJobNotFailed) {
		writeError(w, http.StatusConflict, "job_not_failed", "只有失败的任务可以重试")
		return
	}
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.runner.Wake()
	writeJSON(w, http.StatusAccepted, j)
}
