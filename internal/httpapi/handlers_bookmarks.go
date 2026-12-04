package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

const (
	maxTitleChars       = 500
	maxDescriptionChars = 5000
	maxQueryChars       = 200

	maxIntervalMinutes = 525600 // 365 天
)

type bookmarkJSON struct {
	LatestSnapshotID        int64    `json:"latest_snapshot_id,omitempty"`
	ActiveJobStatus         string   `json:"active_job_status,omitempty"`
	ActiveJobRunAt          int64    `json:"active_job_run_at,omitempty"`
	ActiveSummaryStatus     string   `json:"active_summary_status,omitempty"`
	ActiveSummaryRunAt      int64    `json:"active_summary_run_at,omitempty"`
	SummarySnippet          string   `json:"summary_snippet,omitempty"`
	TextSnippet             string   `json:"text_snippet,omitempty"`
	TextSnippetSnapshotID   int64    `json:"text_snippet_snapshot_id,omitempty"`
	TextSnippetCapturedAt   *int64   `json:"text_snippet_captured_at,omitempty"`
	ID                      int64    `json:"id"`
	URL                     string   `json:"url"`
	Title                   string   `json:"title"`
	Description             string   `json:"description"`
	Tags                    []string `json:"tags"`
	SnapshotIntervalMinutes *int64   `json:"snapshot_interval_minutes"` // null=继承全局，0=关闭
	LastCheckedAt           *int64   `json:"last_checked_at"`
	LastSnapshotAt          *int64   `json:"last_snapshot_at"`
	LastError               *string  `json:"last_error"`
	CreatedAt               int64    `json:"created_at"`
	UpdatedAt               int64    `json:"updated_at"`
}

func toBookmarkJSON(b store.Bookmark) bookmarkJSON {
	return bookmarkJSON{
		ID: b.ID, URL: b.URL, Title: b.Title, Description: b.Description, Tags: b.Tags,
		SnapshotIntervalMinutes: b.SnapshotIntervalMinutes,
		LastCheckedAt:           b.LastCheckedAt, LastSnapshotAt: b.LastSnapshotAt, LastError: b.LastError,
		CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
	}
}

// validateInterval 检查自动快照间隔：nil（继承全局）和 0（关闭）合法，其他值必须在下限和 365 天之间。
func (s *server) validateInterval(v *int64) error {
	if v == nil || *v == 0 {
		return nil
	}
	if *v < s.minIntervalMinutes || *v > maxIntervalMinutes {
		return &store.ValidationError{Msg: fmt.Sprintf("自动快照间隔必须为 0（关闭）或 %d 到 %d 分钟", s.minIntervalMinutes, maxIntervalMinutes)}
	}
	return nil
}

// cleanText 去掉首尾空白并检查长度（按字符计）。
func cleanText(s, label string, maxChars int) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxChars {
		return "", &store.ValidationError{Msg: label + "不能超过 " + strconv.Itoa(maxChars) + " 个字符"}
	}
	return s, nil
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *server) handleCreateBookmark(w http.ResponseWriter, r *http.Request) {

	var req struct {
		SnapshotNow             *bool    `json:"snapshot_now"`
		URL                     string   `json:"url"`
		Title                   string   `json:"title"`
		Description             string   `json:"description"`
		Tags                    []string `json:"tags"`
		SnapshotIntervalMinutes *int64   `json:"snapshot_interval_minutes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	title, err := cleanText(req.Title, "标题", maxTitleChars)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	desc, err := cleanText(req.Description, "描述", maxDescriptionChars)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if err := s.validateInterval(req.SnapshotIntervalMinutes); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	b, err := s.store.CreateBookmark(r.Context(), store.NewBookmark{
		URL: req.URL, Title: title, Description: desc, Tags: req.Tags,
		SnapshotIntervalMinutes: req.SnapshotIntervalMinutes, SnapshotNow: req.SnapshotNow == nil || *req.SnapshotNow,
	})
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.runner.Wake()
	writeJSON(w, http.StatusCreated, toBookmarkJSON(*b))
}

func (s *server) handleGetBookmark(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "书签不存在")
		return
	}
	b, err := s.store.GetBookmark(r.Context(), id)
	s.writeBookmarkDetail(w, r, b, err)
}

func (s *server) handleLookupBookmark(w http.ResponseWriter, r *http.Request) {
	_, normalized, err := store.NormalizeURL(r.URL.Query().Get("url"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	b, err := s.store.GetBookmarkByNormalizedURL(r.Context(), normalized)
	s.writeBookmarkDetail(w, r, b, err)
}

func (s *server) writeBookmarkDetail(w http.ResponseWriter, r *http.Request, b *store.Bookmark, err error) {
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	id := b.ID
	job, err := s.store.LatestJob(r.Context(), store.JobKindSnapshot, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.writeStoreError(w, r, err)
		return
	}
	latest, err := s.store.LatestSnapshot(r.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.writeStoreError(w, r, err)
		return
	}
	sum, err := s.store.LatestSummary(r.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.writeStoreError(w, r, err)
		return
	}
	// 摘要任务跟着最新版本走：版本还没有摘要时，这里能看到它的生成中或失败状态。
	var sumJob *store.Job
	if latest != nil {
		sumJob, err = s.store.LatestJobForSnapshot(r.Context(), store.JobKindSummarize, latest.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.writeStoreError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, struct {
		bookmarkJSON
		LatestJob        *store.Job               `json:"latest_job"`
		LatestSnapshot   *store.Snapshot          `json:"latest_snapshot"`
		LatestSummary    *store.LatestSummaryItem `json:"latest_summary"`
		LatestSummaryJob *store.Job               `json:"latest_summary_job"`
	}{toBookmarkJSON(*b), job, latest, sum, sumJob})
}

func (s *server) handleUpdateBookmark(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "书签不存在")
		return
	}
	// 间隔有三种状态：不出现（不改）、null（继承全局）、数字，所以用 optional。
	var req struct {
		URL                     *string          `json:"url"`
		Title                   *string          `json:"title"`
		Description             *string          `json:"description"`
		Tags                    *[]string        `json:"tags"`
		SnapshotIntervalMinutes optional[*int64] `json:"snapshot_interval_minutes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.URL == nil && req.Title == nil && req.Description == nil && req.Tags == nil && !req.SnapshotIntervalMinutes.Set {
		writeError(w, http.StatusBadRequest, "invalid_request", "没有要修改的字段")
		return
	}

	u := store.BookmarkUpdate{
		URL: req.URL, Tags: req.Tags,
		SetInterval: req.SnapshotIntervalMinutes.Set, Interval: req.SnapshotIntervalMinutes.Value,
	}
	if req.Title != nil {
		t, err := cleanText(*req.Title, "标题", maxTitleChars)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		u.Title = &t
	}
	if req.Description != nil {
		d, err := cleanText(*req.Description, "描述", maxDescriptionChars)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		u.Description = &d
	}
	if err := s.validateInterval(u.Interval); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	b, err := s.store.UpdateBookmark(r.Context(), id, u)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toBookmarkJSON(*b))
}

func (s *server) handleDeleteBookmark(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "书签不存在")
		return
	}
	if err := s.runner.DeleteBookmark(r.Context(), id); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleListBookmarks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := store.ListParams{Q: q.Get("q"), Tag: q.Get("tag"), Sort: q.Get("sort")}
	if utf8.RuneCountInString(p.Q) > maxQueryChars {
		writeError(w, http.StatusBadRequest, "invalid_request", "搜索词过长")
		return
	}
	switch p.Sort {
	case "", store.SortNewest, store.SortOldest, store.SortTitle:
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "sort 只能是 newest、oldest 或 title")
		return
	}
	var ok bool
	if p.Page, ok = intParam(w, q, "page"); !ok {
		return
	}
	if p.PageSize, ok = intParam(w, q, "page_size"); !ok {
		return
	}

	res, err := s.store.ListBookmarks(r.Context(), p)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ids := make([]int64, len(res.Items))
	for i, b := range res.Items {
		ids[i] = b.ID
	}
	active, err := s.store.ActiveJobs(r.Context(), ids)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	activeSummary, err := s.store.ActiveJobsOfKind(r.Context(), store.JobKindSummarize, ids)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	latest, err := s.store.LatestSnapshotIDs(r.Context(), ids)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	summarySnippets, err := s.store.LatestSummaryContents(r.Context(), ids)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	textSnippets, err := s.store.LatestSnapshotTextSnippets(r.Context(), ids, p.Q)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]bookmarkJSON, len(res.Items))
	for i, b := range res.Items {
		items[i] = toBookmarkJSON(b)
		items[i].LatestSnapshotID = latest[b.ID]
		items[i].SummarySnippet = summarySnippet(summarySnippets[b.ID])
		if snippet, ok := textSnippets[b.ID]; ok {
			items[i].TextSnippet = snippet.Text
			items[i].TextSnippetSnapshotID = snippet.SnapshotID
			items[i].TextSnippetCapturedAt = &snippet.CapturedAt
		}
		items[i].ActiveSummaryStatus = activeSummary[b.ID].Status
		items[i].ActiveSummaryRunAt = activeSummary[b.ID].RunAt
		items[i].ActiveJobStatus = active[b.ID].Status
		items[i].ActiveJobRunAt = active[b.ID].RunAt
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": res.Total, "page": res.Page, "page_size": res.PageSize,
	})
}

// intParam 读取可选的整数查询参数，缺省为 0（由 store 换成默认值）。非整数时写 400 并返回 false。
func intParam(w http.ResponseWriter, q url.Values, name string) (int, bool) {
	raw := q.Get(name)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", name+" 必须是整数")
		return 0, false
	}
	return n, true
}
