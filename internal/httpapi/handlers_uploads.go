package httpapi

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

const maxUploadBytes = 200 << 20

func (s *server) handleUploadSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "书签不存在")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type 必须是 multipart/form-data")
		return
	}
	if r.ContentLength > s.uploadLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "请求体过大")
		return
	}

	ctx := r.Context()
	select {
	case s.uploadSlot <- struct{}{}:
		defer func() { <-s.uploadSlot }()
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil {
		return
	}
	if _, err := s.store.GetBookmark(ctx, id); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	started := time.Now()

	r.Body = http.MaxBytesReader(w, r.Body, s.uploadLimit)
	fields, err := readUploadFields(r)
	// MultipartReader 读到结束分隔线就停止，继续检查尾部数据是否超过总上限。
	_, readErr := io.Copy(io.Discard, r.Body)
	err = errors.Join(err, readErr)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "请求体过大")
		} else if ve, ok := errors.AsType[*store.ValidationError](err); ok {
			writeError(w, http.StatusBadRequest, "invalid_request", ve.Msg)
		} else {
			writeError(w, http.StatusBadRequest, "invalid_request", "无法读取 multipart 请求体")
		}
		return
	}

	finalURL := string(fields["final_url"])
	u, err := url.Parse(finalURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		writeError(w, http.StatusBadRequest, "invalid_request", "final_url 必须是有效的 HTTP 或 HTTPS URL")
		return
	}
	for _, name := range []string{"screenshot", "thumb"} {
		if !bytes.HasPrefix(fields[name], []byte("\xff\xd8\xff")) {
			writeError(w, http.StatusBadRequest, "invalid_request", name+" 必须是 JPEG")
			return
		}
	}
	if ctx.Err() != nil {
		return
	}

	archive, err := snapshot.ParseMHTML(fields["mhtml"])
	if err != nil {
		message := "无法解析页面存档：" + err.Error()
		if errors.Is(err, snapshot.ErrTooLarge) {
			message = "主文档超过 HTML 大小上限"
		}
		writeError(w, http.StatusUnprocessableEntity, "invalid_archive", message)
		return
	}
	page, err := snapshot.Convert(archive, finalURL)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid_archive", "无法生成页面存档")
		return
	}
	bodyText := snapshot.ExtractText(string(archive.Main().Data), string(fields["inner_text"]), finalURL)
	hash := snapshot.ContentHash(bodyText, page)
	if ctx.Err() != nil {
		return
	}

	staged, err := s.files.Stage(id, snapshot.NewID(s.store.Now()), snapshot.Content{
		HTML: page, MHTML: fields["mhtml"], Screenshot: fields["screenshot"], Thumb: fields["thumb"],
	})
	if err == nil {
		err = staged.Commit()
		if err != nil {
			staged.Discard()
		}
	}
	if err != nil {
		// 删除书签也会删除刚写入的临时目录，导致落盘阶段先报错。
		if errors.Is(err, fs.ErrNotExist) {
			if _, lookupErr := s.store.GetBookmark(ctx, id); errors.Is(lookupErr, store.ErrNotFound) {
				s.writeStoreError(w, r, lookupErr)
				return
			}
		}
		s.internalError(w, r, err)
		return
	}

	enqueueSummary := s.runner.AutoSummaryEnabled(ctx)
	snapshotID, err := s.store.SaveUploadedSnapshot(ctx, string(fields["bookmark_url"]), store.NewSnapshot{
		BookmarkID: id, FinalURL: finalURL, PageTitle: string(fields["title"]), Description: string(fields["description"]),
		ContentHash: hash, Dir: staged.Dir(), HTMLSize: int64(len(page)), HasMHTML: true,
		Text: bodyText.Content, DurationMS: time.Since(started).Milliseconds(), EnqueueSummary: enqueueSummary,
	})
	if snapshotID == 0 {
		if rmErr := s.files.Remove(staged.Dir()); rmErr != nil {
			slog.Error("清理未入库的快照目录失败", "dir", staged.Dir(), "error", rmErr)
		}
	}
	if errors.Is(err, store.ErrBookmarkURLChanged) {
		writeError(w, http.StatusConflict, "url_changed", "书签 URL 已改变")
		return
	}
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if snapshotID == 0 {
		writeJSON(w, http.StatusOK, map[string]string{"result": store.ResultUnchanged})
		return
	}
	if enqueueSummary {
		s.runner.Wake()
	}
	writeJSON(w, http.StatusOK, struct {
		Result     string `json:"result"`
		SnapshotID int64  `json:"snapshot_id"`
	}{store.ResultCreated, snapshotID})
}

func readUploadFields(r *http.Request) (map[string][]byte, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	fields := make(map[string][]byte)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := part.FormName()
		if _, seen := fields[name]; seen {
			return nil, &store.ValidationError{Msg: "重复的上传字段：" + name}
		}

		var limit int64
		switch name {
		case "bookmark_url", "final_url":
			limit = 8 << 10
		case "inner_text":
			limit = 1 << 20
		case "mhtml":
			limit = 160 << 20
		case "screenshot":
			limit = 16 << 20
		case "thumb":
			limit = 2 << 20
		case "title":
			fields[name], err = readUploadMetadata(part, maxTitleChars)
		case "description":
			fields[name], err = readUploadMetadata(part, maxDescriptionChars)
		default:
			return nil, &store.ValidationError{Msg: "包含未知上传字段"}
		}
		if limit > 0 {
			fields[name], err = io.ReadAll(io.LimitReader(part, limit+1))
			if int64(len(fields[name])) > limit && err == nil {
				return nil, &store.ValidationError{Msg: "上传字段过大：" + name}
			}
		}
		if err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"bookmark_url", "final_url", "mhtml", "screenshot", "thumb"} {
		if _, present := fields[name]; !present {
			return nil, &store.ValidationError{Msg: "缺少必填上传字段：" + name}
		}
	}
	return fields, nil
}

// readUploadMetadata 按书签的字符上限截断，继续读取同一字段以检查请求体总大小。
func readUploadMetadata(part io.Reader, maxChars int) ([]byte, error) {
	r := bufio.NewReader(part)
	var text strings.Builder
	for chars := 0; chars < maxChars; {
		ch, _, err := r.ReadRune()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if chars == 0 && unicode.IsSpace(ch) {
			continue
		}
		text.WriteRune(ch)
		chars++
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSpace(text.String())), nil
}
