package httpapi

import (
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

func bookmarkUpload(t *testing.T, file io.Reader, snapshotNow string) (string, map[string]string) {
	t.Helper()
	var body strings.Builder
	form := multipart.NewWriter(&body)
	if file != nil {
		part, err := form.CreateFormFile("file", "bookmarks.html")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(part, file); err != nil {
			t.Fatal(err)
		}
	}
	if snapshotNow != "" {
		if err := form.WriteField("snapshot_now", snapshotNow); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return body.String(), map[string]string{"Content-Type": form.FormDataContentType()}
}

func TestParseBookmarkHTML(t *testing.T) {
	items, err := parseBookmarkHTML(strings.NewReader(`<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
  <DT><H3>Out &amp; About</H3>
  <DL><p>
    <DT><H3><b>Inner</b></H3></DT>
    <DL><p>
      <DT><A HREF="https://nested.example/?a=1&amp;b=2" TAGS="First, Second">Nested &lt;title&gt;</A>
      <DD>Nested <b>description</b>
      <DT><A HREF="https://sibling.example/">Sibling</A>
    </DL><p>
    <DT><A HREF="https://outer.example/">Outer only</A>
  </DL><p>
  <DT><A HREF="https://root.example/">Root</A>
  <DT><A NAME="ignored">No href</A>
</DL>`))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 {
		t.Fatalf("条目 = %+v", items)
	}
	if nested := items[0]; nested.URL != "https://nested.example/?a=1&b=2" ||
		nested.Title != "Nested <title>" || strings.TrimSpace(nested.Description) != "Nested description" {
		t.Errorf("嵌套书签 = %+v", nested)
	}
	wantTags := [][]string{{"First", " Second", "Out & About", "Inner"}, {"", "Out & About", "Inner"}, {"", "Out & About"}, {""}}
	for i, want := range wantTags {
		if !slices.Equal(items[i].Tags, want) || (i > 0 && items[i].Description != "") {
			t.Errorf("条目 %d = %+v，期望标签 %v", i, items[i], want)
		}
	}
}

func TestImportBookmarks(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	var existingTags []string
	for i := range 31 {
		existingTags = append(existingTags, fmt.Sprintf("existing%02d", i))
	}
	existing := c.createBookmark(map[string]any{
		"url": "https://existing.example", "title": "原名", "description": "原描述",
		"tags": existingTags, "snapshot_now": false,
	})
	env.clock.Advance(time.Hour)

	var manyTags []string
	for i := range 33 {
		manyTags = append(manyTags, fmt.Sprintf("tag%02d", i))
	}
	longTitle := strings.Repeat("标", maxTitleChars)
	longDescription := strings.Repeat("描", maxDescriptionChars)
	longURL := "https://too-long.example/" + strings.Repeat("字", 2100)
	page := fmt.Sprintf(`<DL><p>
<DT><A HREF="https://EXISTING.example:443/#fragment" TAGS="EXISTING00,new-tag,discarded">改写标题</A>
<DD>改写描述
<DT><H3>Folder</H3>
<DL><p>
<DT><A HREF="https://new.example/" ADD_DATE="1" TAGS="First,%s">  %s尾  </A>
<DD>  %s尾
<DT><A HREF="https://NEW.example:443#fragment" TAGS="fIrSt,Second">重复标题</A>
<DD>重复描述
</DL><p>
<DT><A HREF="https://many.example/" TAGS="%s">标签上限</A>
<DT><A HREF="%s">链接过长</A>
<DT><A HREF="javascript:void(0)">JS</A>
<DT><A HREF="place:sort=8">浏览器链接</A>
<DT><A HREF="file:///bookmarks.html">本地链接</A>
%s
</DL>`, strings.Repeat("a", store.MaxTagLength+1), longTitle, longDescription,
		strings.Join(manyTags, ","), longURL, strings.Repeat(`<DT><A HREF="">空链接</A>`, 20))
	body, headers := bookmarkUpload(t, strings.NewReader(page), "true")
	r := c.do("POST", "/api/import", body, headers)
	mustStatus(t, r, http.StatusOK)
	var result store.ImportResult
	r.json(&result)
	if result.Created != 2 || result.Merged != 2 || result.Skipped != 24 || len(result.Errors) != 20 {
		t.Fatalf("导入结果 = %+v", result)
	}
	if entry := result.Errors[0]; utf8.RuneCountInString(entry.URL) != 200 ||
		!strings.HasPrefix(longURL, entry.URL) || entry.Reason == "" {
		t.Errorf("超长 URL 错误 = %+v", entry)
	}
	for i, url := range []string{"javascript:void(0)", "place:sort=8", "file:///bookmarks.html"} {
		if entry := result.Errors[i+1]; entry.URL != url || !strings.Contains(entry.Reason, "http") {
			t.Errorf("非 http 链接错误 = %+v", entry)
		}
	}

	ctx := t.Context()
	items, err := env.store.AllBookmarks(ctx)
	if err != nil || len(items) != 3 {
		t.Fatalf("库内书签 = %+v, %v", items, err)
	}
	merged, created, many := items[0], items[1], items[2]
	if merged.ID != existing.ID || merged.URL != existing.URL || merged.Title != existing.Title ||
		merged.Description != existing.Description || !slices.Equal(merged.Tags, append(existingTags, "new-tag")) {
		t.Errorf("合并后书签 = %+v", merged)
	}
	now := env.clock.Now().Unix()
	if created.URL != "https://new.example/" || created.Title != longTitle || created.Description != longDescription ||
		created.CreatedAt != now || created.UpdatedAt != now || created.SnapshotIntervalMinutes != nil ||
		!slices.Equal(created.Tags, []string{"First", "Folder", "Second"}) {
		t.Errorf("新建书签字段不符，URL %q，标题 %d 字，描述 %d 字，时间 %d/%d，标签 %v",
			created.URL, utf8.RuneCountInString(created.Title), utf8.RuneCountInString(created.Description),
			created.CreatedAt, created.UpdatedAt, created.Tags)
	}
	if !slices.Equal(many.Tags, manyTags[:store.MaxTagsPerItem]) {
		t.Errorf("标签截断后 = %v", many.Tags)
	}
	for _, b := range []store.Bookmark{created, many} {
		job, err := env.store.LatestJob(ctx, store.JobKindSnapshot, b.ID)
		if err != nil || job.Trigger != store.TriggerCreate || job.Status != store.JobQueued || job.RunAt != now {
			t.Errorf("书签 %d 的快照任务 = %+v, %v", b.ID, job, err)
		}
	}
	if _, err := env.store.LatestJob(ctx, store.JobKindSnapshot, merged.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("合并的书签应无快照任务，查询错误 = %v", err)
	}
}

func TestImportBookmarkRequestValidation(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	body, headers := bookmarkUpload(t, strings.NewReader(`<A HREF="https://example.com/">Example</A>`), "")
	check := func(r result, status int, code string) {
		t.Helper()
		mustStatus(t, r, status)
		if r.errCode() != code {
			t.Errorf("错误响应 = %s，期望 %q", r.body, code)
		}
	}
	check(env.newClient().do("POST", "/api/import", body, headers), http.StatusUnauthorized, "unauthenticated")
	check(env.newClient().get("/api/export"), http.StatusUnauthorized, "unauthenticated")
	headers["Origin"] = "http://evil.example"
	check(c.do("POST", "/api/import", body, headers), http.StatusForbidden, "cross_origin")
	delete(headers, "Origin")
	check(c.postJSON("/api/import", map[string]string{"file": "bookmarks.html"}), http.StatusUnsupportedMediaType, "unsupported_media_type")
	missing, missingHeaders := bookmarkUpload(t, nil, "true")
	check(c.do("POST", "/api/import", missing, missingHeaders), http.StatusBadRequest, "invalid_request")

	t.Run("文件超过请求体上限", func(t *testing.T) {
		large, largeHeaders := bookmarkUpload(t, strings.NewReader(strings.Repeat("x", maxImportBodyBytes)), "")
		check(c.do("POST", "/api/import", large, largeHeaders), http.StatusRequestEntityTooLarge, "request_too_large")
	})
	t.Run("边界后的字节计入上限", func(t *testing.T) {
		large := body + strings.Repeat("x", maxImportBodyBytes-len(body)+1)
		check(c.do("POST", "/api/import", large, headers), http.StatusRequestEntityTooLarge, "request_too_large")
	})
	t.Run("条目上限包含无效 URL", func(t *testing.T) {
		page := `<A HREF="https://valid.example/">有效</A>` +
			strings.Repeat(`<A HREF="place:sort=8">无效</A>`, maxImportBookmarks)
		tooMany, tooManyHeaders := bookmarkUpload(t, strings.NewReader(page), "")
		r := c.do("POST", "/api/import", tooMany, tooManyHeaders)
		check(r, http.StatusBadRequest, "invalid_request")
		if !strings.Contains(string(r.body), "20000") {
			t.Errorf("错误响应应说明上限，得到 %s", r.body)
		}
	})
	empty, emptyHeaders := bookmarkUpload(t, strings.NewReader(`<A NAME="anchor">没有 URL</A>`), "")
	r := c.do("POST", "/api/import", empty, emptyHeaders)
	mustStatus(t, r, http.StatusOK)
	var got store.ImportResult
	r.json(&got)
	if got.Created != 0 || got.Merged != 0 || got.Skipped != 0 || got.Errors == nil || len(got.Errors) != 0 {
		t.Errorf("空导入结果 = %+v", got)
	}
	items, err := env.store.AllBookmarks(t.Context())
	if err != nil || len(items) != 0 {
		t.Errorf("库内应无书签，得到 %+v, %v", items, err)
	}
}

func TestBookmarkExportRoundTrip(t *testing.T) {
	source := newEnv(t)
	c := source.loggedIn()
	first := c.createBookmark(map[string]any{
		"url": `https://a.example/?q="x"&more=1`, "title": `<script>alert("x")</script> &`,
		"description": "第一行 <b> &\n第二行", "tags": []string{"a,b", `tag"&<`}, "snapshot_now": false,
	})
	second := c.createBookmark(map[string]any{
		"url": "https://b.example/", "title": "Second", "tags": []string{"One", "Two"}, "snapshot_now": false,
	})
	source.clock.Advance(-time.Hour)
	older := c.createBookmark(map[string]any{"url": "https://older.example/", "snapshot_now": false})
	source.clock.Advance(2 * time.Hour)
	r := c.patchJSON(fmt.Sprintf("/api/bookmarks/%d", first.ID), map[string]any{"description": first.Description})
	mustStatus(t, r, http.StatusOK)
	r.json(&first)

	export := c.get("/api/export")
	mustStatus(t, export, http.StatusOK)
	if got := export.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	wantFile := `attachment; filename="bookmarks-` + source.clock.Now().Local().Format("20060102") + `.html"`
	if got := export.Header.Get("Content-Disposition"); got != wantFile {
		t.Errorf("Content-Disposition = %q，期望 %q", got, wantFile)
	}
	page := string(export.body)
	prefix := "<!DOCTYPE NETSCAPE-Bookmark-file-1>\n" +
		"<META HTTP-EQUIV=\"Content-Type\" CONTENT=\"text/html; charset=UTF-8\">\n" +
		"<TITLE>Bookmarks</TITLE>\n<H1>Bookmarks</H1>\n<DL><p>\n"
	if !strings.HasPrefix(page, prefix) {
		t.Errorf("导出开头格式错误")
	}
	olderLine := fmt.Sprintf(`<DT><A HREF="%s" ADD_DATE="%d" LAST_MODIFIED="%d" TAGS="">%s</A>`,
		older.URL, older.CreatedAt, older.UpdatedAt, older.URL)
	firstLine := fmt.Sprintf(`<DT><A HREF="https://a.example/?q=&#34;x&#34;&amp;more=1" ADD_DATE="%d" LAST_MODIFIED="%d" TAGS="a b,tag&#34;&amp;&lt;">&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; &amp;</A>`,
		first.CreatedAt, first.UpdatedAt)
	firstAt := strings.Index(page, firstLine+"\n<DD>第一行 &lt;b&gt; &amp;\n第二行\n")
	if olderAt, secondAt := strings.Index(page, olderLine), strings.Index(page, second.URL); olderAt < 0 || firstAt <= olderAt || secondAt <= firstAt {
		t.Fatalf("导出顺序或转义错误\n%s", page)
	}
	if strings.Contains(page, "<script>") || strings.Contains(page, `TAGS="a,b`) {
		t.Errorf("导出含原样脚本或标签内逗号\n%s", page)
	}

	target := newEnv(t)
	dest := target.loggedIn()
	body, headers := bookmarkUpload(t, strings.NewReader(page), "false")
	r = dest.do("POST", "/api/import", body, headers)
	mustStatus(t, r, http.StatusOK)
	var summary store.ImportResult
	r.json(&summary)
	if summary.Created != 3 || summary.Merged != 0 || summary.Skipped != 0 || len(summary.Errors) != 0 {
		t.Fatalf("往返导入结果 = %+v", summary)
	}
	items, err := target.store.AllBookmarks(t.Context())
	if err != nil || len(items) != 3 {
		t.Fatalf("往返导入书签 = %+v, %v", items, err)
	}
	older.Title = older.URL
	first.Tags[0] = "a b"
	for i, want := range []bookmarkJSON{older, first, second} {
		b := items[i]
		if b.URL != want.URL || b.Title != want.Title || b.Description != want.Description || !slices.Equal(b.Tags, want.Tags) {
			t.Errorf("往返导入书签 = %+v，期望 %+v", b, want)
		}
		if _, err := target.store.LatestJob(t.Context(), store.JobKindSnapshot, b.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("snapshot_now=false 时书签 %d 应无快照任务，查询错误 = %v", b.ID, err)
		}
	}
}
