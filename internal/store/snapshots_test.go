package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func newSnap(bid int64, hash, dir string) NewSnapshot {
	return NewSnapshot{
		BookmarkID: bid, FinalURL: "https://a.example/final", HTTPStatus: 200, PageTitle: "Page Title",
		Description: "Page description", ContentHash: hash, Dir: dir, HTMLSize: 123, HasMHTML: true,
		Text: "正文 text", Trigger: TriggerManual, DurationMS: 4500,
	}
}

func TestInsertSnapshotFillsBookmark(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	// 先制造一个错误，验证成功后会被清掉。
	if err := s.MarkFailed(ctx, b.ID, "上次失败"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)

	sn, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/aaa"))
	if err != nil {
		t.Fatal(err)
	}
	if sn.ID == 0 || sn.CapturedAt != clk.Now().Unix() || !sn.HasMHTML || sn.Dir != "snapshots/1/aaa" || sn.DurationMS != 4500 {
		t.Errorf("快照 = %+v", sn)
	}
	got, _ := s.GetBookmark(ctx, b.ID)
	if got.Title != "Page Title" || got.Description != "Page description" {
		t.Errorf("空的标题和描述应被补全: %q %q", got.Title, got.Description)
	}
	if got.LastError != nil || got.LastCheckedAt == nil || *got.LastCheckedAt != clk.Now().Unix() ||
		got.LastSnapshotAt == nil || *got.LastSnapshotAt != clk.Now().Unix() {
		t.Errorf("书签状态 = %+v", got)
	}
	if got.UpdatedAt != clk.Now().Unix() {
		t.Error("补全了字段，updated_at 应更新")
	}
	if text, err := s.SnapshotText(ctx, sn.ID); err != nil || text != "正文 text" {
		t.Errorf("SnapshotText = %q, %v", text, err)
	}
}

func TestInsertSnapshotKeepsUserFields(t *testing.T) {
	s, clk := newClockStore(t)
	b := mustCreate(t, s, NewBookmark{URL: "https://a.example/", Title: "我的标题", Description: "我的描述"})
	clk.Advance(time.Hour)
	if _, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/aaa")); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetBookmark(ctx, b.ID)
	if got.Title != "我的标题" || got.Description != "我的描述" {
		t.Errorf("已有内容不应被覆盖: %q %q", got.Title, got.Description)
	}
	if got.UpdatedAt != b.UpdatedAt {
		t.Error("没有补全任何字段时不应改 updated_at（前端用它判断表单是否需要重置）")
	}
}

func TestInsertSnapshotTruncatesLongPageFields(t *testing.T) {
	s, _ := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	in := newSnap(b.ID, "h", "snapshots/1/a")
	in.PageTitle = strings.Repeat("题", 800)
	in.Description = strings.Repeat("述", 9000)
	if _, err := s.InsertSnapshot(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetBookmark(ctx, b.ID)
	if n := len([]rune(got.Title)); n != maxBookmarkTitle {
		t.Errorf("标题应截断到 %d，实际 %d", maxBookmarkTitle, n)
	}
	if n := len([]rune(got.Description)); n != maxBookmarkDescription {
		t.Errorf("描述应截断到 %d，实际 %d", maxBookmarkDescription, n)
	}
}

func TestInsertSnapshotBookmarkGone(t *testing.T) {
	s, _ := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	if err := s.DeleteBookmark(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h", "snapshots/1/a")); !errors.Is(err, ErrNotFound) {
		t.Errorf("书签已删除时应返回 ErrNotFound，得到 %v", err)
	}
}

func TestSnapshotListLatestDelete(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	if _, err := s.LatestSnapshot(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Error("没有快照时 LatestSnapshot 应返回 ErrNotFound")
	}
	if list, err := s.ListSnapshots(ctx, b.ID); err != nil || list == nil || len(list) != 0 {
		t.Errorf("没有快照时应返回非 nil 的空切片: %v, %v", list, err)
	}

	var ids []int64
	for _, h := range []string{"h1", "h2", "h3"} {
		clk.Advance(time.Minute)
		sn, err := s.InsertSnapshot(ctx, newSnap(b.ID, h, "snapshots/1/"+h))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sn.ID)
	}
	list, _ := s.ListSnapshots(ctx, b.ID)
	if len(list) != 3 || list[0].ID != ids[2] || list[2].ID != ids[0] {
		t.Errorf("应按时间倒序: %+v", list)
	}
	latest, _ := s.LatestSnapshot(ctx, b.ID)
	if latest.ContentHash != "h3" {
		t.Errorf("最新 = %+v", latest)
	}
	m, err := s.LatestSnapshotIDs(ctx, []int64{b.ID, 777})
	if err != nil || len(m) != 1 || m[b.ID] != ids[2] {
		t.Errorf("LatestSnapshotIDs = %v, %v", m, err)
	}

	dir, err := s.DeleteSnapshot(ctx, ids[2])
	if err != nil || dir != "snapshots/1/h3" {
		t.Fatalf("DeleteSnapshot = %q, %v", dir, err)
	}
	if _, err := s.DeleteSnapshot(ctx, ids[2]); !errors.Is(err, ErrNotFound) {
		t.Error("重复删除应返回 ErrNotFound")
	}
	if latest, _ = s.LatestSnapshot(ctx, b.ID); latest.ContentHash != "h2" {
		t.Error("删除最新版本后，上一个版本成为最新")
	}

	// AUTOINCREMENT：删除最新版本后新快照不复用 id。
	clk.Advance(time.Minute)
	sn, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h4", "snapshots/1/h4"))
	if sn.ID <= ids[2] {
		t.Errorf("快照 id 不应被复用: %d <= %d", sn.ID, ids[2])
	}
}

func TestSnapshotsCascadeAndDirs(t *testing.T) {
	s, _ := newClockStore(t)
	a := newBookmark(t, s, "https://a.example/")
	b := newBookmark(t, s, "https://b.example/")
	_, _ = s.InsertSnapshot(ctx, newSnap(a.ID, "h1", "snapshots/1/x"))
	_, _ = s.InsertSnapshot(ctx, newSnap(b.ID, "h2", "snapshots/2/y"))

	dirs, err := s.SnapshotDirs(ctx)
	if err != nil || len(dirs) != 2 {
		t.Fatalf("SnapshotDirs = %v, %v", dirs, err)
	}
	ids, _ := s.BookmarkIDs(ctx)
	if len(ids) != 2 {
		t.Errorf("BookmarkIDs = %v", ids)
	}

	if err := s.DeleteBookmark(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	dirs, _ = s.SnapshotDirs(ctx)
	if len(dirs) != 1 || dirs[0] != "snapshots/2/y" {
		t.Errorf("删除书签应级联删除快照: %v", dirs)
	}
}

func TestSnapshotTextSearch(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	insert := func(hash, text string) *Snapshot {
		t.Helper()
		in := newSnap(b.ID, hash, "snapshots/1/"+hash)
		in.Text = text
		sn, err := s.InsertSnapshot(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return sn
	}
	old := insert("old", "一段中文正文。\n\tMixedCase old\nsharedword a\"b x:y")
	clk.Advance(time.Minute)
	latestMatch := insert("match", "new\n\tsharedword")
	clk.Advance(time.Minute)
	insert("current", "unrelated text")
	clk.Advance(-2 * time.Minute)
	insert("backdated", "sharedword backdated")

	for _, tt := range []struct {
		query string
		match *Snapshot
		text  string
	}{
		{"  中文正  ", old, "中文正"},
		{"mixedcase", old, "MixedCase"},
		{"sharedword", latestMatch, "new sharedword"},
		{`a"b`, old, `a"b`},
		{"x:y", old, "x:y"},
		{" 中文 ", nil, ""},
	} {
		t.Run(tt.query, func(t *testing.T) {
			res, err := s.ListBookmarks(ctx, ListParams{Q: tt.query})
			if err != nil {
				t.Fatal(err)
			}
			snippets, err := s.LatestSnapshotTextSnippets(ctx, []int64{b.ID}, tt.query)
			if err != nil {
				t.Fatal(err)
			}
			if tt.match == nil {
				if res.Total != 0 || len(res.Items) != 0 || len(snippets) != 0 {
					t.Fatalf("短查询结果 = %+v, 片段 = %+v", res, snippets)
				}
				return
			}
			if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != b.ID {
				t.Fatalf("搜索结果 = %+v", res)
			}
			sn := snippets[b.ID]
			if sn.SnapshotID != tt.match.ID || sn.CapturedAt != tt.match.CapturedAt || !strings.Contains(sn.Text, tt.text) || strings.ContainsAny(sn.Text, "\n\t") {
				t.Fatalf("片段 = %+v, 想要版本 %d、时间 %d、包含 %q 的单行文本", sn, tt.match.ID, tt.match.CapturedAt, tt.text)
			}
		})
	}
}

func TestSnapshotTextIndexSync(t *testing.T) {
	s := newTestStore(t)
	b := newBookmark(t, s, "https://a.example/")
	checkMatch := func(word string, want bool) {
		t.Helper()
		res, err := s.ListBookmarks(ctx, ListParams{Q: word})
		if err != nil || (res.Total > 0) != want || (len(res.Items) > 0) != want {
			t.Fatalf("搜索 %q = %+v, %v, 想要命中 %t", word, res, err, want)
		}
		// 直接查询索引，避免与 snapshots 的 JOIN 掩盖残留索引项。
		var count int
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM snapshots_fts WHERE snapshots_fts MATCH ?`, word).Scan(&count)
		if err != nil || (count > 0) != want {
			t.Fatalf("索引匹配 %q = %d, %v, 想要命中 %t", word, count, err, want)
		}
	}
	first := newSnap(b.ID, "first", "snapshots/1/first")
	first.Text = "firstonly"
	sn, err := s.InsertSnapshot(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	second := newSnap(b.ID, "second", "snapshots/1/second")
	second.Text = "secondonly"
	if _, err := s.InsertSnapshot(ctx, second); err != nil {
		t.Fatal(err)
	}
	checkMatch(first.Text, true)
	checkMatch(second.Text, true)

	if _, err := s.DeleteSnapshot(ctx, sn.ID); err != nil {
		t.Fatal(err)
	}
	checkMatch(first.Text, false)
	checkMatch(second.Text, true)

	if err := s.DeleteBookmark(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	checkMatch(second.Text, false)
}

func TestMarkCheckedAndFailed(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	clk.Advance(time.Minute)
	if err := s.MarkFailed(ctx, b.ID, "HTTP 404"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetBookmark(ctx, b.ID)
	if got.LastError == nil || *got.LastError != "HTTP 404" || *got.LastCheckedAt != clk.Now().Unix() || got.LastSnapshotAt != nil {
		t.Errorf("MarkFailed 后: %+v", got)
	}
	clk.Advance(time.Minute)
	if err := s.MarkChecked(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetBookmark(ctx, b.ID)
	if got.LastError != nil || *got.LastCheckedAt != clk.Now().Unix() {
		t.Errorf("MarkChecked 应清空错误并更新检查时间: %+v", got)
	}
}

// 系统时钟回拨后，id 更大的快照 captured_at 反而更早。列表页和详情页必须对"最新"达成一致。
func TestLatestSnapshotIDsFollowsCapturedAt(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	clk.Advance(time.Hour)
	later, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/h1"))
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(-30 * time.Minute)
	if _, err = s.InsertSnapshot(ctx, newSnap(b.ID, "h2", "snapshots/1/h2")); err != nil {
		t.Fatal(err)
	}
	latest, err := s.LatestSnapshot(ctx, b.ID)
	if err != nil || latest.ID != later.ID {
		t.Fatalf("LatestSnapshot = %+v, %v", latest, err)
	}
	m, err := s.LatestSnapshotIDs(ctx, []int64{b.ID})
	if err != nil || m[b.ID] != latest.ID {
		t.Errorf("LatestSnapshotIDs = %v, %v，想要 %d", m, err, latest.ID)
	}
}
