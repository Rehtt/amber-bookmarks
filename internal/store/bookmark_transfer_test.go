package store

import (
	"fmt"
	"slices"
	"testing"
)

func TestImportBookmarksRollsBack(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	existing := mustCreate(t, s, NewBookmark{URL: "https://existing.example/", Tags: []string{"original"}})
	_, err := s.db.ExecContext(ctx, `
		CREATE TRIGGER fail_import_job BEFORE INSERT ON jobs
		WHEN (SELECT url FROM bookmarks WHERE id = NEW.bookmark_id) = 'https://fail.example/'
		BEGIN SELECT RAISE(ABORT, 'test job failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ImportBookmarks(ctx, []NewBookmark{
		{URL: existing.URL, Tags: []string{"merged"}},
		{URL: "https://first.example/", Tags: []string{"new"}, SnapshotNow: true},
		{URL: "https://fail.example/", SnapshotNow: true},
	})
	if err == nil {
		t.Fatal("插入快照任务失败时导入应返回错误")
	}
	items, err := s.AllBookmarks(ctx)
	if err != nil || len(items) != 1 || items[0].ID != existing.ID || !slices.Equal(items[0].Tags, existing.Tags) {
		t.Fatalf("回滚后书签 = %+v, %v", items, err)
	}
	if got := tagNames(t, s); !slices.Equal(got, existing.Tags) {
		t.Errorf("回滚后标签 = %v", got)
	}
	var jobs int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Errorf("回滚后任务数 = %d, %v", jobs, err)
	}
}

func TestAllBookmarksLoadsTagsAcrossBatches(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const count = 1001
	input := make([]NewBookmark, count)
	for i := range input {
		input[i] = NewBookmark{URL: fmt.Sprintf("https://example.com/%d", i), Tags: []string{fmt.Sprintf("tag-%d", i)}}
	}
	if got, err := s.ImportBookmarks(ctx, input); err != nil || got.Created != count {
		t.Fatalf("导入结果 = %+v, %v", got, err)
	}
	items, err := s.AllBookmarks(ctx)
	if err != nil || len(items) != count {
		t.Fatalf("导出条目数 = %d, %v", len(items), err)
	}
	for i, item := range items {
		if item.URL != input[i].URL || !slices.Equal(item.Tags, input[i].Tags) {
			t.Fatalf("书签 %d = %+v，期望 URL %q 和标签 %v", i, item, input[i].URL, input[i].Tags)
		}
	}
}
