package httpapi

import (
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"strings"
)

const maxImportBodyBytes = 16 << 20

func (s *server) handleExportBookmarks(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.AllBookmarks(r.Context())
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="bookmarks-%s.html"`, s.store.Now().Local().Format("20060102")))
	io.WriteString(w, `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Bookmarks</TITLE>
<H1>Bookmarks</H1>
<DL><p>
`)
	for _, item := range items {
		title := item.Title
		if title == "" {
			title = item.URL
		}
		tags := make([]string, len(item.Tags))
		for i, tag := range item.Tags {
			tags[i] = strings.ReplaceAll(tag, ",", " ")
		}
		fmt.Fprintf(w, "<DT><A HREF=\"%s\" ADD_DATE=\"%d\" LAST_MODIFIED=\"%d\" TAGS=\"%s\">%s</A>\n",
			html.EscapeString(item.URL), item.CreatedAt, item.UpdatedAt,
			html.EscapeString(strings.Join(tags, ",")), html.EscapeString(title))
		if item.Description != "" {
			fmt.Fprintf(w, "<DD>%s\n", html.EscapeString(item.Description))
		}
	}
	io.WriteString(w, "</DL><p>\n")
}

func (s *server) handleImportBookmarks(w http.ResponseWriter, r *http.Request) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type 必须是 multipart/form-data")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxImportBodyBytes)
	err = r.ParseMultipartForm(1 << 20)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	// multipart 解析器在结束边界停止。继续读完请求体，让上限也覆盖边界后的字节。
	_, readErr := io.Copy(io.Discard, r.Body)
	if err = errors.Join(err, readErr); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "请求体过大")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "请求体不是合法的 multipart 表单")
		return
	}

	file, _, err := r.FormFile("file")
	if errors.Is(err, http.ErrMissingFile) {
		writeError(w, http.StatusBadRequest, "invalid_request", "缺少 file 文件字段")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer file.Close()

	items, err := parseBookmarkHTML(file)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	snapshotNow := r.PostFormValue("snapshot_now") == "true"
	for i := range items {
		items[i].SnapshotNow = snapshotNow
	}
	result, err := s.store.ImportBookmarks(r.Context(), items)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if snapshotNow && result.Created > 0 {
		s.runner.Wake()
	}
	writeJSON(w, http.StatusOK, result)
}
