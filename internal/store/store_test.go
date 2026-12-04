package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	clock := time.Unix(1_700_000_000, 0)
	s.SetClock(func() time.Time { clock = clock.Add(time.Second); return clock })
	return s
}

func mustCreate(t *testing.T, s *Store, in NewBookmark) *Bookmark {
	t.Helper()
	b, err := s.CreateBookmark(ctx, in)
	if err != nil {
		t.Fatalf("CreateBookmark(%+v): %v", in, err)
	}
	return b
}

func tagNames(t *testing.T, s *Store) []string {
	t.Helper()
	tags, err := s.ListTags(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tg := range tags {
		names = append(names, tg.Name)
	}
	return names
}

func TestOpenPermissionsAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("数据目录权限 = %v, err = %v, want 0700", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "bookmark.db")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("数据库权限 = %v, err = %v, want 0600", fi.Mode().Perm(), err)
	}

	// 重复打开：迁移无副作用，数据还在，没有待执行迁移时不产生备份。
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if v, ok, _ := s2.GetSetting(ctx, "k"); !ok || v != "v" {
		t.Errorf("重新打开后 k = %q, %v", v, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(err) {
		t.Errorf("没有待执行迁移时不应创建 backups 目录, err = %v", err)
	}
}

func TestMigrateBackupBeforePending(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetSetting(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}

	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	migs = append(migs, migration{Version: len(migs) + 1, Name: "0002_test.sql", SQL: `CREATE TABLE extra(x INTEGER)`})
	if err := migrate(ctx, s.db, dir, migs, time.Unix(42, 0)); err != nil {
		t.Fatal(err)
	}

	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != len(migs) {
		t.Fatalf("user_version = %d, err = %v, want %d", v, err, len(migs))
	}
	if _, err := s.db.Exec(`INSERT INTO extra VALUES(1)`); err != nil {
		t.Errorf("迁移后的表不可用: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups", fmt.Sprintf("pre-v%d-42.db", len(migs)-1))); err != nil {
		t.Errorf("缺少迁移前备份: %v", err)
	}

	// 版本高于程序支持时拒绝启动。
	if err := migrate(ctx, s.db, dir, migs[:1], time.Now()); err == nil {
		t.Error("数据库版本高于程序时应报错")
	}
}

func TestMigrateFailureRollsBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	migs, _ := loadMigrations()
	bad := append(migs, migration{Version: len(migs) + 1, Name: "test_bad.sql", SQL: `CREATE TABLE ok_table(x); THIS IS NOT SQL`})
	if err := migrate(ctx, s.db, dir, bad, time.Now()); err == nil {
		t.Fatal("期望迁移失败")
	}
	var v int
	s.db.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != len(migs) {
		t.Errorf("失败后 user_version = %d, want %d", v, len(migs))
	}
	if _, err := s.db.Exec(`SELECT * FROM ok_table`); err == nil {
		t.Error("失败的迁移不应留下部分结果")
	}
}

func TestMigrateSnapshotFTS(t *testing.T) {
	dir := t.TempDir()
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "bookmark.db"), RawQuery: dsnQuery}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, dir, migs[:2], time.Now()); err != nil {
		t.Fatal(err)
	}
	oldStore := &Store{db: db, dir: dir, now: time.Now}
	b := newBookmark(t, oldStore, "https://old.example/")
	in := newSnap(b.ID, "old", "snapshots/1/old")
	in.Text = "迁移前保存的快照正文"
	sn, err := oldStore.InsertSnapshot(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res, err := s.ListBookmarks(ctx, ListParams{Q: "快照正文"})
	if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != b.ID {
		t.Fatalf("迁移后搜索旧正文 = %+v, %v", res, err)
	}
	snippets, err := s.LatestSnapshotTextSnippets(ctx, []int64{b.ID}, "快照正文")
	if err != nil || snippets[b.ID].SnapshotID != sn.ID || !strings.Contains(snippets[b.ID].Text, "快照正文") {
		t.Fatalf("迁移后旧快照片段 = %+v, %v", snippets, err)
	}
}

func TestNormalizeURL(t *testing.T) {
	tests := []struct {
		in, display, norm string
		wantErr           bool
	}{
		{"https://Example.COM/Path?q=1#frag", "https://Example.COM/Path?q=1#frag", "https://example.com/Path?q=1", false},
		{"  http://example.com  ", "http://example.com", "http://example.com/", false},
		{"http://example.com:80/a", "http://example.com:80/a", "http://example.com/a", false},
		{"https://example.com:443/a", "https://example.com:443/a", "https://example.com/a", false},
		{"https://example.com:8443/a", "https://example.com:8443/a", "https://example.com:8443/a", false},
		{"http://example.com:443/", "http://example.com:443/", "http://example.com:443/", false},
		{"HTTP://example.com/", "HTTP://example.com/", "http://example.com/", false},
		{"http://[::1]:80/x", "http://[::1]:80/x", "http://[::1]/x", false},
		{"http://user:pw@example.com/", "http://user:pw@example.com/", "http://user:pw@example.com/", false},
		{"", "", "", true},
		{"   ", "", "", true},
		{"ftp://example.com/", "", "", true},
		{"file:///etc/passwd", "", "", true},
		{"javascript:alert(1)", "", "", true},
		{"data:text/html,hi", "", "", true},
		{"example.com", "", "", true},
		{"http://", "", "", true},
		{"http:///path", "", "", true},
		{"http://exa mple.com/", "", "", true},
		{"https://example.com/" + strings.Repeat("a", 2048), "", "", true},
	}
	for _, tt := range tests {
		display, norm, err := NormalizeURL(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("NormalizeURL(%q) err = %v, wantErr = %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && (display != tt.display || norm != tt.norm) {
			t.Errorf("NormalizeURL(%q) = (%q, %q), want (%q, %q)", tt.in, display, norm, tt.display, tt.norm)
		}
		if err != nil {
			if _, ok := errors.AsType[*InvalidURLError](err); !ok {
				t.Errorf("NormalizeURL(%q) 错误类型 = %T", tt.in, err)
			}
		}
	}
}

func TestNormalizeTags(t *testing.T) {
	got, err := NormalizeTags([]string{" Go ", "go", "GO", "Rust", "web"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Go", "Rust", "web"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, bad := range [][]string{{""}, {"   "}, {strings.Repeat("长", MaxTagLength+1)}, {"a\nb"}} {
		if _, err := NormalizeTags(bad); err == nil {
			t.Errorf("NormalizeTags(%q) 应报错", bad)
		}
	}
	if _, err := NormalizeTags([]string{strings.Repeat("长", MaxTagLength)}); err != nil {
		t.Errorf("恰好 %d 个字符应通过: %v", MaxTagLength, err)
	}
	many := make([]string, MaxTagsPerItem+1)
	for i := range many {
		many[i] = string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if _, err := NormalizeTags(many); err == nil {
		t.Error("超过标签数上限应报错")
	}
}

func TestSetupAdminOnce(t *testing.T) {
	s := newTestStore(t)
	if _, found, err := s.AdminCredentials(ctx); err != nil || found {
		t.Fatalf("初始 found = %v, err = %v", found, err)
	}
	if err := s.SetupAdmin(ctx, "admin", "hash1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetupAdmin(ctx, "other", "hash2"); !errors.Is(err, ErrAlreadySetup) {
		t.Fatalf("重复 setup err = %v, want ErrAlreadySetup", err)
	}
	c, found, err := s.AdminCredentials(ctx)
	if err != nil || !found || c.Username != "admin" || c.PasswordHash != "hash1" {
		t.Errorf("creds = %+v, found = %v, err = %v", c, found, err)
	}
}

func TestSetupAdminConcurrent(t *testing.T) {
	s := newTestStore(t)
	const n = 8
	errs := make(chan error, n)
	for range n {
		go func() { errs <- s.SetupAdmin(ctx, "u", "h") }()
	}
	ok := 0
	for range n {
		err := <-errs
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrAlreadySetup):
		default:
			t.Errorf("意外错误: %v", err)
		}
	}
	if ok != 1 {
		t.Errorf("成功 %d 次, want 1", ok)
	}
}

func TestSessions(t *testing.T) {
	s := newTestStore(t)
	for _, h := range []string{"a", "b", "c"} {
		if err := s.CreateSession(ctx, Session{TokenHash: h, CreatedAt: 1, LastSeenAt: 1, ExpiresAt: 100, UserAgent: "ua"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetSession(ctx, "a")
	if err != nil || got.UserAgent != "ua" || got.ExpiresAt != 100 {
		t.Fatalf("GetSession = %+v, %v", got, err)
	}
	if _, err := s.GetSession(ctx, "zzz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	if err := s.TouchSession(ctx, "a", 50, 500); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSession(ctx, "a")
	if got.LastSeenAt != 50 || got.ExpiresAt != 500 {
		t.Errorf("续期后 = %+v", got)
	}

	// 改密码：保留当前会话，删除其他会话。
	if err := s.SetAdminCredentials(ctx, "admin", "newhash", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Error("会话 a 应已失效")
	}
	if _, err := s.GetSession(ctx, "b"); err != nil {
		t.Errorf("会话 b 应保留: %v", err)
	}

	// passwd 子命令：keepSession 为空，删除全部。
	if err := s.SetAdminCredentials(ctx, "admin", "h3", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(ctx, "b"); !errors.Is(err, ErrNotFound) {
		t.Error("所有会话应已失效")
	}

	s.CreateSession(ctx, Session{TokenHash: "old", ExpiresAt: 10})
	s.CreateSession(ctx, Session{TokenHash: "new", ExpiresAt: 1000})
	if n, err := s.DeleteExpiredSessions(ctx, 100); err != nil || n != 1 {
		t.Errorf("DeleteExpiredSessions = %d, %v, want 1", n, err)
	}
}

func TestBookmarkCRUD(t *testing.T) {
	s := newTestStore(t)
	interval := int64(1440)
	b := mustCreate(t, s, NewBookmark{
		URL: "https://Example.com/a#x", Title: "示例", Description: "描述",
		Tags: []string{"Go", "web"}, SnapshotIntervalMinutes: &interval,
	})
	if b.URL != "https://Example.com/a#x" || b.Title != "示例" || !reflect.DeepEqual(b.Tags, []string{"Go", "web"}) {
		t.Errorf("创建结果 = %+v", b)
	}
	if b.SnapshotIntervalMinutes == nil || *b.SnapshotIntervalMinutes != 1440 {
		t.Errorf("间隔 = %v", b.SnapshotIntervalMinutes)
	}
	if b.LastCheckedAt != nil || b.LastError != nil {
		t.Errorf("新书签不应有抓取记录: %+v", b)
	}

	// 重复：大小写、fragment、默认端口不同都算重复。
	for _, dup := range []string{"https://example.com/a", "HTTPS://EXAMPLE.COM:443/a#y"} {
		_, err := s.CreateBookmark(ctx, NewBookmark{URL: dup})
		var de *DuplicateError
		if !errors.As(err, &de) || de.ExistingID != b.ID {
			t.Errorf("CreateBookmark(%q) err = %v, want DuplicateError{%d}", dup, err, b.ID)
		}
	}
	if _, err := s.CreateBookmark(ctx, NewBookmark{URL: "ftp://x/"}); err == nil {
		t.Error("非 http(s) 应报错")
	}

	// 更新：标题、标签；间隔改为继承（nil）。
	title := "新标题"
	tags := []string{"go", "Rust"} // go 已存在，沿用原来的 Go
	b2, err := s.UpdateBookmark(ctx, b.ID, BookmarkUpdate{Title: &title, Tags: &tags, SetInterval: true, Interval: nil})
	if err != nil {
		t.Fatal(err)
	}
	if b2.Title != "新标题" || b2.Description != "描述" {
		t.Errorf("部分更新 = %+v", b2)
	}
	if !reflect.DeepEqual(b2.Tags, []string{"Go", "Rust"}) {
		t.Errorf("标签 = %v, want [Go Rust]", b2.Tags)
	}
	if b2.SnapshotIntervalMinutes != nil {
		t.Errorf("间隔应为继承(nil): %v", *b2.SnapshotIntervalMinutes)
	}
	if b2.UpdatedAt <= b.UpdatedAt {
		t.Errorf("updated_at 应前进: %d -> %d", b.UpdatedAt, b2.UpdatedAt)
	}
	// 不带 SetInterval 时间隔保持不变。
	zero := int64(0)
	b3, _ := s.UpdateBookmark(ctx, b.ID, BookmarkUpdate{SetInterval: true, Interval: &zero})
	b4, _ := s.UpdateBookmark(ctx, b.ID, BookmarkUpdate{Title: &title})
	if b3.SnapshotIntervalMinutes == nil || *b3.SnapshotIntervalMinutes != 0 ||
		b4.SnapshotIntervalMinutes == nil || *b4.SnapshotIntervalMinutes != 0 {
		t.Errorf("间隔 0 应被保留: %v / %v", b3.SnapshotIntervalMinutes, b4.SnapshotIntervalMinutes)
	}

	// 更新 URL：改成别的书签的 URL 时报重复，改成自己的规范形式不报错。
	other := mustCreate(t, s, NewBookmark{URL: "https://other.example/"})
	dupURL := "https://example.com/a"
	_, err = s.UpdateBookmark(ctx, other.ID, BookmarkUpdate{URL: &dupURL})
	var de *DuplicateError
	if !errors.As(err, &de) || de.ExistingID != b.ID {
		t.Errorf("更新为重复 URL err = %v", err)
	}
	same := "https://EXAMPLE.com/a#frag"
	if _, err := s.UpdateBookmark(ctx, b.ID, BookmarkUpdate{URL: &same}); err != nil {
		t.Errorf("改成自己的规范形式不应报错: %v", err)
	}

	if _, err := s.UpdateBookmark(ctx, 9999, BookmarkUpdate{Title: &title}); !errors.Is(err, ErrNotFound) {
		t.Errorf("更新不存在的书签 err = %v", err)
	}
	if _, err := s.GetBookmark(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetBookmark err = %v", err)
	}

	if err := s.DeleteBookmark(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBookmark(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("重复删除 err = %v", err)
	}
	if _, err := s.GetBookmark(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Error("删除后应查不到")
	}
}

// 失败的更新不能留下半成品：标签校验失败时书签保持原样。
func TestUpdateFailureIsAtomic(t *testing.T) {
	s := newTestStore(t)
	b := mustCreate(t, s, NewBookmark{URL: "https://a.example/", Title: "旧", Tags: []string{"x"}})
	title := "新"
	badTags := []string{""}
	if _, err := s.UpdateBookmark(ctx, b.ID, BookmarkUpdate{Title: &title, Tags: &badTags}); err == nil {
		t.Fatal("期望校验失败")
	}
	got, _ := s.GetBookmark(ctx, b.ID)
	if got.Title != "旧" || !reflect.DeepEqual(got.Tags, []string{"x"}) {
		t.Errorf("失败后应保持原样: %+v", got)
	}
}

func TestIDsAreNotReused(t *testing.T) {
	s := newTestStore(t)
	a := mustCreate(t, s, NewBookmark{URL: "https://a.example/"})
	if err := s.DeleteBookmark(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	b := mustCreate(t, s, NewBookmark{URL: "https://b.example/"})
	if b.ID <= a.ID {
		t.Errorf("删除最新书签后 id 被复用: %d -> %d", a.ID, b.ID)
	}
}

func TestOrphanTagsAreRemoved(t *testing.T) {
	s := newTestStore(t)
	a := mustCreate(t, s, NewBookmark{URL: "https://a.example/", Tags: []string{"shared", "only-a"}})
	b := mustCreate(t, s, NewBookmark{URL: "https://b.example/", Tags: []string{"shared"}})
	if got := tagNames(t, s); !reflect.DeepEqual(got, []string{"only-a", "shared"}) {
		t.Fatalf("tags = %v", got)
	}

	// 移除标签后，不再被引用的标签消失，仍被引用的保留。
	none := []string{"shared"}
	if _, err := s.UpdateBookmark(ctx, a.ID, BookmarkUpdate{Tags: &none}); err != nil {
		t.Fatal(err)
	}
	if got := tagNames(t, s); !reflect.DeepEqual(got, []string{"shared"}) {
		t.Errorf("移除标签后 tags = %v, want [shared]", got)
	}

	// 删除书签：最后一个引用者被删时标签消失。
	if err := s.DeleteBookmark(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := tagNames(t, s); !reflect.DeepEqual(got, []string{"shared"}) {
		t.Errorf("tags = %v", got)
	}
	if err := s.DeleteBookmark(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if got := tagNames(t, s); len(got) != 0 {
		t.Errorf("书签全部删除后 tags = %v, want 空", got)
	}
}

func TestListBookmarks(t *testing.T) {
	s := newTestStore(t)
	mustCreate(t, s, NewBookmark{URL: "https://go.dev/", Title: "Go 官网", Description: "编程语言", Tags: []string{"Go", "lang"}})
	mustCreate(t, s, NewBookmark{URL: "https://react.dev/", Title: "React", Description: "UI 库", Tags: []string{"web"}})
	mustCreate(t, s, NewBookmark{URL: "https://example.com/50%25off", Title: "折扣", Description: "100% 纯文本 sale%_off", Tags: []string{"lang"}})
	mustCreate(t, s, NewBookmark{URL: "https://example.com/other", Title: "banana", Description: "x"})

	ids := func(p ListParams) []string {
		t.Helper()
		r, err := s.ListBookmarks(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, b := range r.Items {
			out = append(out, b.Title)
		}
		return out
	}

	tests := []struct {
		name string
		p    ListParams
		want []string
	}{
		{"默认按新到旧", ListParams{}, []string{"banana", "折扣", "React", "Go 官网"}},
		{"最旧优先", ListParams{Sort: SortOldest}, []string{"Go 官网", "React", "折扣", "banana"}},
		{"按标题排序不区分大小写", ListParams{Sort: SortTitle}, []string{"banana", "Go 官网", "React", "折扣"}},
		{"匹配标题", ListParams{Q: "react"}, []string{"React"}},
		{"匹配 URL", ListParams{Q: "go.dev"}, []string{"Go 官网"}},
		{"匹配描述", ListParams{Q: "UI"}, []string{"React"}},
		{"匹配标签名", ListParams{Q: "web"}, []string{"React"}},
		{"标签名不区分大小写", ListParams{Q: "GO"}, []string{"Go 官网"}},
		{"百分号按字面匹配", ListParams{Q: "50%"}, []string{"折扣"}},
		{"百分号加下划线按字面匹配", ListParams{Q: "%_o"}, []string{"折扣"}},
		{"单独的下划线不是通配符", ListParams{Q: "_"}, []string{"折扣"}},
		{"单独的百分号只匹配含它的", ListParams{Q: "%"}, []string{"折扣"}},
		{"反斜杠按字面匹配", ListParams{Q: `\`}, nil},
		{"无匹配", ListParams{Q: "不存在"}, nil},
		{"标签筛选", ListParams{Tag: "lang"}, []string{"折扣", "Go 官网"}},
		{"标签筛选不区分大小写", ListParams{Tag: "GO"}, []string{"Go 官网"}},
		{"标签精确匹配而非子串", ListParams{Tag: "la"}, nil},
		{"搜索加标签", ListParams{Q: "编程", Tag: "lang"}, []string{"Go 官网"}},
		{"空白搜索词等于不搜索", ListParams{Q: "   "}, []string{"banana", "折扣", "React", "Go 官网"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ids(tt.p); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListPaginationAndTags(t *testing.T) {
	s := newTestStore(t)
	for i := range 5 {
		mustCreate(t, s, NewBookmark{URL: "https://example.com/" + string(rune('a'+i)), Tags: []string{"t", "u"}})
	}
	r, err := s.ListBookmarks(ctx, ListParams{Page: 2, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 5 || len(r.Items) != 2 || r.Page != 2 || r.PageSize != 2 {
		t.Errorf("result = total %d, items %d, page %d, size %d", r.Total, len(r.Items), r.Page, r.PageSize)
	}
	for _, b := range r.Items {
		if !reflect.DeepEqual(b.Tags, []string{"t", "u"}) {
			t.Errorf("列表项应带标签: %+v", b)
		}
	}
	// 超出范围的页返回空列表，total 不变。
	r, _ = s.ListBookmarks(ctx, ListParams{Page: 99, PageSize: 2})
	if r.Total != 5 || len(r.Items) != 0 || r.Items == nil {
		t.Errorf("越界页 = total %d, items %v", r.Total, r.Items)
	}
	// 非法的页码和页大小被修正。
	r, _ = s.ListBookmarks(ctx, ListParams{Page: -3, PageSize: 100000})
	if r.Page != 1 || r.PageSize != MaxPageSize {
		t.Errorf("修正后 page = %d, size = %d", r.Page, r.PageSize)
	}
	r, _ = s.ListBookmarks(ctx, ListParams{})
	if r.PageSize != DefaultPageSize {
		t.Errorf("默认 page size = %d", r.PageSize)
	}
	// 无书签的标签不会重复计入：分页 total 按书签数算，而不是按 JOIN 行数。
	r, _ = s.ListBookmarks(ctx, ListParams{Tag: "t"})
	if r.Total != 5 {
		t.Errorf("按标签筛选 total = %d, want 5", r.Total)
	}
}

func TestRenameTag(t *testing.T) {
	s := newTestStore(t)
	a := mustCreate(t, s, NewBookmark{URL: "https://a.example/", Tags: []string{"golang", "x"}})
	b := mustCreate(t, s, NewBookmark{URL: "https://b.example/", Tags: []string{"Go"}})
	c := mustCreate(t, s, NewBookmark{URL: "https://c.example/", Tags: []string{"golang", "Go"}})

	tags, _ := s.ListTags(ctx)
	byName := map[string]Tag{}
	for _, tg := range tags {
		byName[tg.Name] = tg
	}
	if byName["golang"].Count != 2 || byName["Go"].Count != 2 {
		t.Fatalf("初始计数 = %+v", byName)
	}

	// 只改大小写：普通重命名，不算合并。
	tg, merged, err := s.RenameTag(ctx, byName["x"].ID, "X")
	if err != nil || merged || tg.Name != "X" || tg.ID != byName["x"].ID {
		t.Fatalf("改大小写 = %+v, merged = %v, err = %v", tg, merged, err)
	}

	// 改成已有名字（大小写不同）：合并，保留已有标签的写法，书签 c 同时有两个标签时不产生重复关联。
	tg, merged, err = s.RenameTag(ctx, byName["golang"].ID, "GO")
	if err != nil || !merged || tg.ID != byName["Go"].ID || tg.Name != "Go" || tg.Count != 3 {
		t.Fatalf("合并 = %+v, merged = %v, err = %v", tg, merged, err)
	}
	if got := tagNames(t, s); !reflect.DeepEqual(got, []string{"Go", "X"}) {
		t.Errorf("合并后 tags = %v", got)
	}
	for _, id := range []int64{a.ID, b.ID, c.ID} {
		got, _ := s.GetBookmark(ctx, id)
		hasGo := false
		for _, n := range got.Tags {
			if n == "Go" {
				hasGo = true
			}
			if n == "golang" {
				t.Errorf("书签 %d 仍带已合并的标签: %v", id, got.Tags)
			}
		}
		if !hasGo {
			t.Errorf("书签 %d 丢了 Go 标签: %v", id, got.Tags)
		}
	}

	// 普通重命名。
	tg, merged, err = s.RenameTag(ctx, byName["Go"].ID, "编程语言")
	if err != nil || merged || tg.Name != "编程语言" || tg.Count != 3 {
		t.Errorf("重命名 = %+v, merged = %v, err = %v", tg, merged, err)
	}

	if _, _, err := s.RenameTag(ctx, 9999, "z"); !errors.Is(err, ErrNotFound) {
		t.Errorf("不存在的标签 err = %v", err)
	}
	var ve *ValidationError
	if _, _, err := s.RenameTag(ctx, byName["x"].ID, "  "); !errors.As(err, &ve) {
		t.Errorf("空名字 err = %v", err)
	}
}

func TestDeleteTag(t *testing.T) {
	s := newTestStore(t)
	b := mustCreate(t, s, NewBookmark{URL: "https://a.example/", Tags: []string{"a", "b"}})
	tags, _ := s.ListTags(ctx)
	if err := s.DeleteTag(ctx, tags[0].ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetBookmark(ctx, b.ID)
	if !reflect.DeepEqual(got.Tags, []string{"b"}) {
		t.Errorf("删除标签后书签标签 = %v", got.Tags)
	}
	if err := s.DeleteTag(ctx, tags[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("重复删除 err = %v", err)
	}
}
