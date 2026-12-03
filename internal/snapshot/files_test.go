package snapshot

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newFiles(t *testing.T) (*Files, string) {
	t.Helper()
	dir := t.TempDir()
	f, err := NewFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	return f, dir
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestStageCommitAndOpen(t *testing.T) {
	f, data := newFiles(t)
	id := NewID(time.Now())
	st, err := f.Stage(7, id, Content{HTML: []byte("<p>x</p>"), Screenshot: []byte("jpg"), Thumb: []byte("th")})
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(data, "snapshots", "7", id+".tmp", FilePage)) {
		t.Error("Stage 应写入 .tmp 目录")
	}
	if exists(filepath.Join(data, "snapshots", "7", id)) {
		t.Error("Commit 之前不应有正式目录")
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if st.Dir() != "snapshots/7/"+id {
		t.Errorf("Dir() = %q", st.Dir())
	}
	st.Discard() // Commit 之后无作用
	if !exists(filepath.Join(data, "snapshots", "7", id, FilePage)) {
		t.Fatal("Commit 之后正式目录应存在")
	}
	if exists(filepath.Join(data, "snapshots", "7", id, FileMHTML)) {
		t.Error("空内容不应生成文件")
	}

	fh, err := f.Open(st.Dir(), FilePage)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if b, _ := io.ReadAll(fh); string(b) != "<p>x</p>" {
		t.Errorf("读到 %q", b)
	}
	if info, _ := os.Stat(filepath.Join(data, "snapshots", "7", id, FilePage)); info.Mode().Perm() != 0o600 {
		t.Errorf("文件权限 = %v，期望 0600", info.Mode().Perm())
	}
}

func TestOpenRejectsUnknownNamesAndBadDirs(t *testing.T) {
	f, data := newFiles(t)
	if err := os.WriteFile(filepath.Join(data, "secret.txt"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../../secret.txt", "secret.txt", "page.html/../../x", ""} {
		if _, err := f.Open("snapshots/1/abc", name); err == nil {
			t.Errorf("Open(%q) 应失败", name)
		}
	}
	for _, dir := range []string{"../secret.txt", "snapshots/../secret.txt", "/etc", "snapshots", "snapshots/", "other/1/a", "snapshots/../../x"} {
		if _, err := f.Open(dir, FilePage); err == nil {
			t.Errorf("Open dir=%q 应失败", dir)
		}
		if err := f.Remove(dir); err == nil {
			t.Errorf("Remove(%q) 应失败", dir)
		}
	}
	if !exists(filepath.Join(data, "secret.txt")) {
		t.Error("data 目录里的其他文件不应被删除")
	}
}

func TestDiscardAndRemove(t *testing.T) {
	f, data := newFiles(t)
	st, _ := f.Stage(1, "a", Content{HTML: []byte("x")})
	st.Discard()
	if exists(filepath.Join(data, "snapshots", "1", "a.tmp")) {
		t.Error("Discard 应删除 .tmp 目录")
	}

	st, _ = f.Stage(1, "b", Content{HTML: []byte("x")})
	_ = st.Commit()
	if err := f.Remove(st.Dir()); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(data, "snapshots", "1", "b")) {
		t.Error("Remove 应删除快照目录")
	}

	st, _ = f.Stage(2, "c", Content{HTML: []byte("x")})
	_ = st.Commit()
	if err := f.RemoveBookmark(2); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(data, "snapshots", "2")) {
		t.Error("RemoveBookmark 应删除书签目录")
	}
	if err := f.RemoveBookmark(999); err != nil {
		t.Errorf("目录不存在时不应报错: %v", err)
	}
}

func TestCleanupOrphans(t *testing.T) {
	f, data := newFiles(t)
	mk := func(rel string) string {
		p := filepath.Join(data, "snapshots", filepath.FromSlash(rel))
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	kept := mk("1/keep")
	tmp := mk("1/inflight.tmp")
	orphan := mk("1/orphan")
	deletedBookmark := mk("5/whatever")
	stray := filepath.Join(data, "snapshots", "stray.txt")
	_ = os.WriteFile(stray, []byte("x"), 0o600)
	outside := filepath.Join(data, "bookmark.db")
	_ = os.WriteFile(outside, []byte("db"), 0o600)

	removed := f.CleanupOrphans([]string{"snapshots/1/keep"}, []int64{1})
	if removed != 4 {
		t.Errorf("removed = %d，期望 4", removed)
	}
	if !exists(kept) {
		t.Error("数据库里有记录的目录不应被清理")
	}
	for _, p := range []string{tmp, orphan, deletedBookmark, stray} {
		if exists(p) {
			t.Errorf("%s 应被清理", p)
		}
	}
	if !exists(outside) {
		t.Error("snapshots 之外的文件不应被碰")
	}
}

func TestNewIDSortsByTime(t *testing.T) {
	a := NewID(time.UnixMilli(1_700_000_000_000))
	b := NewID(time.UnixMilli(1_700_000_000_001))
	if !(a < b) || len(a) != len(b) {
		t.Errorf("ID 应定宽并按时间排序: %q %q", a, b)
	}
	if NewID(time.Now()) == NewID(time.Now()) {
		t.Error("同一毫秒内的 ID 也应不同")
	}
	if strings.ContainsAny(a, "/\\.") {
		t.Errorf("ID 不应含路径字符: %q", a)
	}
}
