package httpapi

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

func resourceID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "资源不存在")
	}
	return id, ok
}

// hasBody 判断请求是否带了内容。长度未知（chunked）的请求要读一个字节才能确定，读到的字节仍会留给后面的解码。
func hasBody(r *http.Request) bool {
	switch {
	case r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody:
		return false
	case r.ContentLength > 0:
		return true
	}
	br := bufio.NewReader(r.Body)
	if _, err := br.Peek(1); errors.Is(err, io.EOF) {
		return false
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{br, r.Body}
	return true
}

func (s *server) handleCookieScope(w http.ResponseWriter, r *http.Request) {
	rawURL, _, err := store.NormalizeURL(r.URL.Query().Get("url"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	domain := snapshot.CookieScope(rawURL)
	if domain == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "URL 不合法：主机或端口无效")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"domain": domain})
}

func (s *server) handleCapture(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	var req snapshot.LoginState
	if hasBody(r) && !decodeJSONLimit(w, r, &req, 32<<20) {
		return
	}
	if !req.IsEmpty() {
		bookmark, err := s.store.GetBookmark(r.Context(), id)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		if err := snapshot.ValidateLoginState(bookmark.URL, req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		j, err := s.runner.EnqueueExtension(r.Context(), id, req)
		switch {
		case errors.Is(err, store.ErrCaptureRunning):
			writeError(w, http.StatusConflict, "capture_running", "快照任务正在运行，请稍后再试")
		case err != nil:
			s.writeStoreError(w, r, err)
		default:
			writeJSON(w, http.StatusAccepted, j)
		}
		return
	}
	j, err := s.store.EnqueueManual(r.Context(), store.JobKindSnapshot, id, nil)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.runner.Wake()
	writeJSON(w, http.StatusAccepted, j)
}

func (s *server) handleHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	if _, err := s.store.GetBookmark(r.Context(), id); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	items, err := s.store.ListSnapshots(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *server) snapshot(w http.ResponseWriter, r *http.Request) *store.Snapshot {
	id, ok := resourceID(w, r)
	if !ok {
		return nil
	}
	item, err := s.store.GetSnapshot(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return nil
	}
	return item
}

func (s *server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if item := s.snapshot(w, r); item != nil {
		sums, err := s.store.ListSummaries(r.Context(), item.ID)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		job, err := s.store.LatestJobForSnapshot(r.Context(), store.JobKindSummarize, item.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			*store.Snapshot
			Summaries  []store.Summary `json:"summaries"`
			SummaryJob *store.Job      `json:"summary_job"`
		}{item, sums, job})
	}
}

func (s *server) handleText(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	text, err := s.store.SnapshotText(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text})
}

func (s *server) handleDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	dir, err := s.store.DeleteSnapshot(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	// 数据库行已经删掉，文件清理失败不该让这次删除报错；残留目录由启动时的 CleanupOrphans 清理。
	if err = s.files.Remove(dir); err != nil {
		slog.Error("清理快照文件失败", "snapshot", id, "dir", dir, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

const archiveCSP = "sandbox allow-popups allow-popups-to-escape-sandbox; default-src 'none'; img-src data:; style-src 'unsafe-inline' data:; font-src data:; media-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

func (s *server) serveArchive(w http.ResponseWriter, r *http.Request, name string) {
	item := s.snapshot(w, r)
	if item == nil {
		return
	}
	f, err := s.files.Open(item.Dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer f.Close()
	h := w.Header()
	switch name {
	case snapshot.FilePage:
		h.Set("Content-Type", "text/html; charset=utf-8")
	case snapshot.FileMHTML:
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", `attachment; filename="page.mhtml"`)
	default:
		h.Set("Content-Type", "image/jpeg")
	}
	http.ServeContent(w, r, name, time.Unix(item.CapturedAt, 0), f)
}
