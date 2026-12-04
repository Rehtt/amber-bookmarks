package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

func issuePluginToken(t *testing.T, c *client) map[string]string {
	t.Helper()
	r := c.postJSON("/api/tokens", map[string]string{"name": "插件"})
	mustStatus(t, r, http.StatusCreated)
	var issued struct {
		Token string `json:"token"`
	}
	r.json(&issued)
	return map[string]string{"Authorization": "Bearer " + issued.Token, "Origin": "chrome-extension://plugin"}
}

func TestLookupBookmark(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://EXAMPLE.org:443/page#saved", "title": "书签", "tags": []string{"插件"}})
	detail := c.get(fmt.Sprintf("/api/bookmarks/%d", b.ID))
	mustStatus(t, detail, http.StatusOK)
	path := "/api/bookmarks/lookup?url=" + url.QueryEscape("HTTPS://example.org/page#current")
	mustStatus(t, e.newClient().get(path), http.StatusUnauthorized)
	for _, r := range []result{c.get(path), e.newClient().do(http.MethodGet, path, nil, issuePluginToken(t, c))} {
		mustStatus(t, r, http.StatusOK)
		if !bytes.Equal(r.body, detail.body) {
			t.Fatalf("查询结果 = %s，详情 = %s", r.body, detail.body)
		}
	}
	for _, raw := range []string{"", "ftp://example.org/", "https:///page"} {
		r := c.get("/api/bookmarks/lookup?url=" + url.QueryEscape(raw))
		mustStatus(t, r, http.StatusBadRequest)
		if r.errCode() != "invalid_request" {
			t.Fatalf("无效 URL 的响应 = %s", r.body)
		}
	}
	r := c.get("/api/bookmarks/lookup?url=" + url.QueryEscape("https://other.example/"))
	mustStatus(t, r, http.StatusNotFound)
	if r.errCode() != "not_found" {
		t.Fatalf("未命中的响应 = %s", r.body)
	}
}

const uploadFinalURL = "https://example.com/dir/page.html"

func uploadFields(bookmarkURL string) map[string]string {
	// 沿用 snapshot/convert_test.go 中的 Blink MHTML 样本格式和短主文档。
	return map[string]string{
		"bookmark_url": bookmarkURL, "final_url": uploadFinalURL,
		"title": " 页面标题 ", "description": " 页面描述 ", "inner_text": "  插件提供的\n正文  ",
		"mhtml": "From: <Saved by Blink>\r\nSubject: t\r\nMIME-Version: 1.0\r\n" +
			"Content-Type: multipart/related; type=\"text/html\"; boundary=\"----B\"\r\n\r\n" +
			"------B\r\nContent-Type: text/html; charset=utf-8\r\nContent-Location: " + uploadFinalURL +
			"\r\n\r\n<p>hi</p>\r\n------B--\r\n",
		"screenshot": "\xff\xd8\xffscreenshot", "thumb": "\xff\xd8\xffthumb",
	}
}

func uploadBody(t *testing.T, fields map[string]string, duplicate string) (body, contentType string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		switch name {
		case "mhtml", "screenshot", "thumb":
			part, err := mw.CreateFormFile(name, name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprint(part, fields[name]); err != nil {
				t.Fatal(err)
			}
		default:
			if err := mw.WriteField(name, fields[name]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if duplicate != "" {
		if err := mw.WriteField(duplicate, fields[duplicate]); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String(), mw.FormDataContentType()
}

func TestUploadSnapshot(t *testing.T) {
	e := newEnvWith(t, Deps{LLM: &llm.Client{}})
	c := e.loggedIn()
	configureLLM(t, c, "https://llm.example/v1")
	mustStatus(t, putSettings(t, c, map[string]any{"auto_summarize": true}), http.StatusOK)
	b := c.createBookmark(map[string]any{"url": uploadFinalURL, "snapshot_now": false})
	path := fmt.Sprintf("/api/bookmarks/%d/uploads", b.ID)
	fields := uploadFields(b.URL)
	body, ct := uploadBody(t, fields, "")
	headers := issuePluginToken(t, c)
	headers["Content-Type"] = ct
	r := e.newClient().do(http.MethodPost, path, body, headers)
	mustStatus(t, r, http.StatusOK)
	var saved struct {
		Result     string `json:"result"`
		SnapshotID int64  `json:"snapshot_id"`
	}
	r.json(&saved)
	if saved.Result != "created" || saved.SnapshotID <= 0 {
		t.Fatalf("创建响应 = %s", r.body)
	}
	ctx := context.Background()
	sn, err := e.store.GetSnapshot(ctx, saved.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if sn.BookmarkID != b.ID || sn.Trigger != store.TriggerExtension || sn.HTTPStatus != 0 || sn.FinalURL != uploadFinalURL || !sn.HasMHTML {
		t.Fatalf("保存的快照 = %+v", sn)
	}
	for name, want := range map[string]string{
		snapshot.FileMHTML: fields["mhtml"], snapshot.FileScreenshot: fields["screenshot"], snapshot.FileThumb: fields["thumb"],
	} {
		got, err := os.ReadFile(filepath.Join(e.filesDir, sn.Dir, name))
		if err != nil || string(got) != want {
			t.Fatalf("快照文件 %s 的内容或读取错误 = %q, %v", name, got, err)
		}
	}
	page, err := os.ReadFile(filepath.Join(e.filesDir, sn.Dir, snapshot.FilePage))
	if err != nil || !bytes.Contains(page, []byte("<p>hi</p>")) || int64(len(page)) != sn.HTMLSize {
		t.Fatalf("HTML 存档 = %q，错误 = %v", page, err)
	}
	if bodyText, err := e.store.SnapshotText(ctx, sn.ID); err != nil || bodyText != "插件提供的 正文" {
		t.Fatalf("兜底正文 = %q，错误 = %v", bodyText, err)
	}
	bookmark, err := e.store.GetBookmark(ctx, b.ID)
	if err != nil || bookmark.Title != "页面标题" || bookmark.Description != "页面描述" {
		t.Fatalf("补全后的书签 = %+v，错误 = %v", bookmark, err)
	}

	if err := e.store.MarkFailed(ctx, b.ID, "抓取失败"); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	r = c.do(http.MethodPost, path, body, map[string]string{"Content-Type": ct})
	mustStatus(t, r, http.StatusOK)
	if strings.TrimSpace(string(r.body)) != `{"result":"unchanged"}` {
		t.Fatalf("重复上传响应 = %s", r.body)
	}
	bookmark, err = e.store.GetBookmark(ctx, b.ID)
	if err != nil || bookmark.LastError != nil || bookmark.LastCheckedAt == nil || *bookmark.LastCheckedAt != e.clock.Now().Unix() ||
		bookmark.LastSnapshotAt == nil || *bookmark.LastSnapshotAt != sn.CapturedAt {
		t.Fatalf("重复上传后的书签 = %+v，错误 = %v", bookmark, err)
	}
	if jobs, err := e.store.ListJobs(ctx, store.JobFilter{BookmarkID: b.ID}); err != nil || len(jobs) != 1 ||
		jobs[0].Kind != store.JobKindSummarize || jobs[0].Status != store.JobQueued || jobs[0].Trigger != store.TriggerAuto ||
		jobs[0].SnapshotID == nil || *jobs[0].SnapshotID != sn.ID {
		t.Fatalf("上传后的任务 = %+v，错误 = %v", jobs, err)
	}

	fields["bookmark_url"] += "#不同"
	body, ct = uploadBody(t, fields, "")
	r = c.do(http.MethodPost, path, body, map[string]string{"Content-Type": ct})
	mustStatus(t, r, http.StatusConflict)
	if r.errCode() != "url_changed" {
		t.Fatalf("URL 不一致的响应 = %s", r.body)
	}
	if dirs, err := os.ReadDir(filepath.Join(e.filesDir, filepath.Dir(sn.Dir))); err != nil || len(dirs) != 1 || dirs[0].Name() != filepath.Base(sn.Dir) {
		t.Fatalf("重复和拒绝上传后的目录 = %v，错误 = %v", dirs, err)
	}
}

func TestUploadSnapshotMissingBookmark(t *testing.T) {
	e := newEnv(t)
	plugin := e.newClient()
	headers := issuePluginToken(t, e.loggedIn())
	const missingID = 999
	body, ct := uploadBody(t, uploadFields(uploadFinalURL), "")
	headers["Content-Type"] = ct
	r := plugin.do(http.MethodPost, fmt.Sprintf("/api/bookmarks/%d/uploads", missingID), body, headers)
	mustStatus(t, r, http.StatusNotFound)
	if r.errCode() != "not_found" {
		t.Fatalf("书签不存在的响应 = %s", r.body)
	}
	dir := filepath.Join(e.filesDir, "snapshots", fmt.Sprint(missingID))
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("缺失书签 %d 的快照目录应不存在，Lstat 错误 = %v", missingID, err)
	}
}

func TestUploadSnapshotValidation(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": uploadFinalURL, "snapshot_now": false})
	path := fmt.Sprintf("/api/bookmarks/%d/uploads", b.ID)
	for _, tc := range []struct {
		name, field, value, duplicate string
		status                        int
		code                          string
	}{
		{name: "截图格式", field: "screenshot", value: "PNG", status: 400, code: "invalid_request"},
		{name: "缩略图格式", field: "thumb", value: "\xff\xd8", status: 400, code: "invalid_request"},
		{name: "无 mhtml", field: "mhtml", status: 400, code: "invalid_request"},
		{name: "未知字段", field: "extra", value: "x", status: 400, code: "invalid_request"},
		{name: "重复字段", duplicate: "final_url", status: 400, code: "invalid_request"},
		{name: "无效 final_url", field: "final_url", value: "file:///index.html", status: 400, code: "invalid_request"},
		{name: "URL 过长", field: "final_url", value: uploadFinalURL + strings.Repeat("a", 8<<10), status: 400, code: "invalid_request"},
		{name: "无效存档", field: "mhtml", value: "invalid archive", status: 422, code: "invalid_archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := uploadFields(b.URL)
			if tc.field != "" {
				if tc.value == "" {
					delete(fields, tc.field)
				} else {
					fields[tc.field] = tc.value
				}
			}
			body, ct := uploadBody(t, fields, tc.duplicate)
			r := c.do(http.MethodPost, path, body, map[string]string{"Content-Type": ct})
			mustStatus(t, r, tc.status)
			if r.errCode() != tc.code {
				t.Fatalf("错误响应 = %s", r.body)
			}
		})
	}
	r := c.postJSON(path, map[string]string{"mhtml": "text"})
	mustStatus(t, r, http.StatusUnsupportedMediaType)
	if r.errCode() != "unsupported_media_type" {
		t.Fatalf("媒体类型错误响应 = %s", r.body)
	}

	fields := uploadFields(b.URL)
	fields["title"] = "  " + strings.Repeat("书", maxTitleChars+1)
	fields["description"] = strings.Repeat("签", maxDescriptionChars+1)
	article := "<html><body><article>" +
		strings.Repeat("<p>This is a sentence in the article body, long enough to be real content.</p>", 12) +
		"</article></body></html>"
	fields["mhtml"] = strings.Replace(fields["mhtml"], "<p>hi</p>", article, 1)
	body, ct := uploadBody(t, fields, "")
	r = c.do(http.MethodPost, path, body, map[string]string{"Content-Type": ct})
	mustStatus(t, r, http.StatusOK)
	bookmark, err := e.store.GetBookmark(context.Background(), b.ID)
	if err != nil || bookmark.Title != strings.Repeat("书", maxTitleChars) || bookmark.Description != strings.Repeat("签", maxDescriptionChars) {
		t.Fatalf("上传的标题或描述未按字符截断，错误 = %v", err)
	}
	var saved struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	r.json(&saved)
	if bodyText, err := e.store.SnapshotText(context.Background(), saved.SnapshotID); err != nil ||
		!strings.Contains(bodyText, "This is a sentence in the article body") || strings.Contains(bodyText, "插件提供的") {
		t.Fatalf("从 MHTML 主文档提取的正文 = %q，错误 = %v", bodyText, err)
	}
}

func TestUploadSnapshotRequestLimit(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	bookmark, err := st.CreateBookmark(context.Background(), store.NewBookmark{URL: uploadFinalURL})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(bookmark.ID)
	body, ct := uploadBody(t, uploadFields(uploadFinalURL), "")
	s := &server{store: st, uploadSlot: make(chan struct{}, 1), uploadLimit: int64(len(body) + 1)}
	for _, knownLength := range []bool{true, false} {
		r := httptest.NewRequest(http.MethodPost, "/api/bookmarks/"+id+"/uploads", strings.NewReader(body+"尾部数据"))
		r.SetPathValue("id", id)
		r.Header.Set("Content-Type", ct)
		if !knownLength {
			r.ContentLength = -1
		}
		w := httptest.NewRecorder()
		s.handleUploadSnapshot(w, r)
		if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), `"request_too_large"`) {
			t.Fatalf("已知请求长度 = %t，响应 = %d %s", knownLength, w.Code, w.Body.String())
		}
	}
}

func TestUploadSnapshotCancelledWhileWaiting(t *testing.T) {
	body, ct := uploadBody(t, uploadFields(uploadFinalURL), "")
	s := &server{uploadSlot: make(chan struct{}, 1), uploadLimit: maxUploadBytes}
	s.uploadSlot <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/bookmarks/1/uploads", strings.NewReader(body))
	r.SetPathValue("id", "1")
	r.Header.Set("Content-Type", ct)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleUploadSnapshot(httptest.NewRecorder(), r)
	}()
	cancel()
	select {
	case <-done:
		if len(s.uploadSlot) != 1 {
			t.Fatal("取消请求影响了已有的上传名额")
		}
	case <-time.After(time.Second):
		t.Fatal("取消后仍在等待上传名额")
	}
}
