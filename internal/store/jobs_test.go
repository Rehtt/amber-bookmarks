package store

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *manualClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newClockStore 返回时间只在显式调用 Advance 时前进的 store。
func newClockStore(t *testing.T) (*Store, *manualClock) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	clk := &manualClock{t: time.Unix(1_700_000_000, 0)}
	s.SetClock(clk.Now)
	return s, clk
}

func newBookmark(t *testing.T, s *Store, url string) *Bookmark {
	t.Helper()
	return mustCreate(t, s, NewBookmark{URL: url})
}

func TestEnqueueAutoDedups(t *testing.T) {
	s, _ := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")

	if ok, err := s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto); err != nil || !ok {
		t.Fatalf("首次入队 = %v, %v", ok, err)
	}
	if ok, err := s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto); err != nil || ok {
		t.Fatalf("已有活跃任务时应忽略，得到 %v, %v", ok, err)
	}
	// 运行中同样算活跃。
	if _, err := s.ClaimJob(ctx, JobKindSnapshot); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto); ok {
		t.Error("running 的任务也应挡住自动入队")
	}
	// 结束后可以再入队。
	j, _ := s.LatestJob(ctx, JobKindSnapshot, b.ID)
	if err := s.FinishJob(ctx, j.ID, ResultUnchanged); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto); !ok {
		t.Error("任务结束后应可再次入队")
	}
}

func TestSummarizeJobsDedupPerSnapshot(t *testing.T) {
	s, _ := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	// jobs.snapshot_id 有外键，需要真实的快照。
	s1, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/a"))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h2", "snapshots/1/b"))
	if err != nil {
		t.Fatal(err)
	}
	one, two := s1.ID, s2.ID
	if ok, err := s.EnqueueAuto(ctx, JobKindSummarize, b.ID, &one, TriggerAuto); err != nil || !ok {
		t.Fatalf("版本 1 的摘要应入队: %v, %v", ok, err)
	}
	if ok, err := s.EnqueueAuto(ctx, JobKindSummarize, b.ID, &two, TriggerAuto); err != nil || !ok {
		t.Errorf("版本 2 的摘要不应被版本 1 的挡住: %v, %v", ok, err)
	}
	if ok, _ := s.EnqueueAuto(ctx, JobKindSummarize, b.ID, &one, TriggerAuto); ok {
		t.Error("同一版本的摘要应去重")
	}
}

func TestEnqueueManualUpsert(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")

	// 退避等待中的任务被提前。
	if _, err := s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto); err != nil {
		t.Fatal(err)
	}
	j, _ := s.ClaimJob(ctx, JobKindSnapshot)
	if err := s.RetryJobAt(ctx, j.ID, clk.Now().Add(time.Hour).Unix(), "boom"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimJob(ctx, JobKindSnapshot); !errors.Is(err, ErrNotFound) {
		t.Fatalf("退避期内不应被领取，得到 %v", err)
	}
	got, err := s.EnqueueManual(ctx, JobKindSnapshot, b.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != j.ID || got.Trigger != TriggerManual || got.RunAt != clk.Now().Unix() {
		t.Errorf("应复用已有任务并提前执行: %+v", got)
	}
	if c, err := s.ClaimJob(ctx, JobKindSnapshot); err != nil || c.ID != j.ID {
		t.Errorf("提前后应能立即领取: %+v, %v", c, err)
	}

	// running 中直接返回它，不新建。
	again, err := s.EnqueueManual(ctx, JobKindSnapshot, b.ID, nil)
	if err != nil || again.ID != j.ID || again.Status != JobRunning {
		t.Errorf("running 的任务应原样返回: %+v, %v", again, err)
	}

	// 没有活跃任务时新建。
	if err := s.FinishJob(ctx, j.ID, ResultCreated); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.EnqueueManual(ctx, JobKindSnapshot, b.ID, nil)
	if err != nil || fresh.ID == j.ID || fresh.Status != JobQueued || fresh.Trigger != TriggerManual {
		t.Errorf("应新建任务: %+v, %v", fresh, err)
	}

	if _, err := s.EnqueueManual(ctx, JobKindSnapshot, 9999, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("书签不存在时应返回 ErrNotFound，得到 %v", err)
	}
}

func TestClaimOrderAndAttempts(t *testing.T) {
	s, clk := newClockStore(t)
	a := newBookmark(t, s, "https://a.example/")
	b := newBookmark(t, s, "https://b.example/")
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, a.ID, nil, TriggerAuto)
	clk.Advance(time.Second)
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto)

	if _, err := s.ClaimJob(ctx, JobKindSummarize); !errors.Is(err, ErrNotFound) {
		t.Error("不同类型的任务不应被领取")
	}
	first, err := s.ClaimJob(ctx, JobKindSnapshot)
	if err != nil || first.BookmarkID != a.ID || first.Attempts != 1 || first.Status != JobRunning || first.StartedAt == nil {
		t.Fatalf("应先领取最早的任务: %+v, %v", first, err)
	}
	second, _ := s.ClaimJob(ctx, JobKindSnapshot)
	if second == nil || second.BookmarkID != b.ID {
		t.Errorf("第二个任务 = %+v", second)
	}
	if _, err := s.ClaimJob(ctx, JobKindSnapshot); !errors.Is(err, ErrNotFound) {
		t.Error("没有任务时应返回 ErrNotFound")
	}
}

func TestFinishFailRetryRequeue(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")

	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto)
	j, _ := s.ClaimJob(ctx, JobKindSnapshot)

	// RequeueJob 退还这次执行。
	if err := s.RequeueJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetJob(ctx, j.ID)
	if got.Status != JobQueued || got.Attempts != 0 || got.StartedAt != nil {
		t.Errorf("RequeueJob 后: %+v", got)
	}

	// RetryJobAt 保留 attempts，记录错误，设置下次执行时间。
	j, _ = s.ClaimJob(ctx, JobKindSnapshot)
	next := clk.Now().Add(time.Minute).Unix()
	if err := s.RetryJobAt(ctx, j.ID, next, "超时"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetJob(ctx, j.ID)
	if got.Status != JobQueued || got.Attempts != 1 || got.RunAt != next || got.LastError == nil || *got.LastError != "超时" {
		t.Errorf("RetryJobAt 后: %+v", got)
	}
	clk.Advance(time.Minute)
	j, err := s.ClaimJob(ctx, JobKindSnapshot)
	if err != nil || j.Attempts != 2 {
		t.Fatalf("到期后应能领取且 attempts=2: %+v, %v", j, err)
	}

	// Fail 之后状态不会被后续的 Retry 改回去（只作用于 running）。
	if err := s.FailJob(ctx, j.ID, "最终失败"); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryJobAt(ctx, j.ID, clk.Now().Unix(), "x"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetJob(ctx, j.ID)
	if got.Status != JobFailed || got.FinishedAt == nil || *got.LastError != "最终失败" {
		t.Errorf("failed 的任务不应被改动: %+v", got)
	}
}

func TestRecoverRunningJobs(t *testing.T) {
	s, _ := newClockStore(t)
	a := newBookmark(t, s, "https://a.example/")
	b := newBookmark(t, s, "https://b.example/")
	for _, id := range []int64{a.ID, b.ID} {
		if _, err := s.EnqueueAuto(ctx, JobKindSnapshot, id, nil, TriggerAuto); err != nil {
			t.Fatal(err)
		}
	}
	ja, _ := s.ClaimJob(ctx, JobKindSnapshot)
	jb, _ := s.ClaimJob(ctx, JobKindSnapshot)
	// b 的任务已经用完次数（例如每次都把进程拖垮）。
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET attempts = max_attempts WHERE id = ?`, jb.ID); err != nil {
		t.Fatal(err)
	}

	requeued, failed, err := s.RecoverRunningJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 1 || failed != 1 {
		t.Errorf("requeued=%d failed=%d，期望 1 和 1", requeued, failed)
	}
	if got, _ := s.GetJob(ctx, ja.ID); got.Status != JobQueued {
		t.Errorf("a 应回到队列: %+v", got)
	}
	if bm, err := s.GetBookmark(ctx, jb.BookmarkID); err != nil || bm.LastError == nil || bm.LastCheckedAt == nil {
		t.Fatalf("缺少中断原因：%+v %v", bm, err)
	}
	if got, _ := s.GetJob(ctx, jb.ID); got.Status != JobFailed || got.LastError == nil {
		t.Errorf("b 应标为 failed: %+v", got)
	}
}

func TestPurgeFinishedJobs(t *testing.T) {
	s, clk := newClockStore(t)
	a := newBookmark(t, s, "https://a.example/")
	b := newBookmark(t, s, "https://b.example/")
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, a.ID, nil, TriggerAuto)
	old, _ := s.ClaimJob(ctx, JobKindSnapshot)
	_ = s.FinishJob(ctx, old.ID, ResultCreated)
	clk.Advance(10 * 24 * time.Hour)
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto)
	recent, _ := s.ClaimJob(ctx, JobKindSnapshot)
	_ = s.FinishJob(ctx, recent.ID, ResultCreated)
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, a.ID, nil, TriggerAuto) // queued，不应被清理

	n, err := s.PurgeFinishedJobs(ctx, clk.Now().Add(-7*24*time.Hour).Unix())
	if err != nil || n != 1 {
		t.Fatalf("应只清理 1 个，得到 %d, %v", n, err)
	}
	if _, err := s.GetJob(ctx, old.ID); !errors.Is(err, ErrNotFound) {
		t.Error("旧任务应被清理")
	}
	if _, err := s.GetJob(ctx, recent.ID); err != nil {
		t.Error("近期任务应保留")
	}
}

func TestJobsCascadeOnBookmarkDelete(t *testing.T) {
	s, _ := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	j, _ := s.EnqueueManual(ctx, JobKindSnapshot, b.ID, nil)
	if err := s.DeleteBookmark(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetJob(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Error("删除书签应级联删除任务")
	}
}

func TestLatestJobAndActiveStatus(t *testing.T) {
	s, clk := newClockStore(t)
	a := newBookmark(t, s, "https://a.example/")
	b := newBookmark(t, s, "https://b.example/")
	if _, err := s.LatestJob(ctx, JobKindSnapshot, a.ID); !errors.Is(err, ErrNotFound) {
		t.Error("没有任务时应返回 ErrNotFound")
	}

	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, a.ID, nil, TriggerAuto)
	j1, _ := s.ClaimJob(ctx, JobKindSnapshot)
	_ = s.FinishJob(ctx, j1.ID, ResultUnchanged)
	clk.Advance(time.Second)
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, a.ID, nil, TriggerAuto)
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, b.ID, nil, TriggerAuto)
	_, _ = s.ClaimJob(ctx, JobKindSnapshot) // a 的第二个任务 → running

	latest, _ := s.LatestJob(ctx, JobKindSnapshot, a.ID)
	if latest.ID == j1.ID {
		t.Error("LatestJob 应返回最新的任务")
	}
	st, err := s.ActiveJobs(ctx, []int64{a.ID, b.ID, 999})
	if err != nil {
		t.Fatal(err)
	}
	if st[a.ID].Status != JobRunning || st[b.ID].Status != JobQueued || st[b.ID].RunAt == 0 || len(st) != 2 {
		t.Errorf("ActiveJobs = %v", st)
	}
	if m, err := s.ActiveJobs(ctx, nil); err != nil || len(m) != 0 {
		t.Errorf("空输入应返回空 map: %v, %v", m, err)
	}
}

func TestFirstSnapshotEnqueueFailureRollsBackBookmark(t *testing.T) {
	s, _ := newClockStore(t)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_first_job BEFORE INSERT ON jobs
    BEGIN SELECT RAISE(ABORT, 'cannot enqueue'); END`); err != nil {
		t.Fatal(err)
	}
	in := NewBookmark{URL: "https://example.com/article", Tags: []string{"reading"}, SnapshotNow: true}
	if _, err := s.CreateBookmark(t.Context(), in); err == nil {
		t.Fatal("expected enqueue failure")
	}
	ids, err := s.BookmarkIDs(t.Context())
	if err != nil || len(ids) != 0 {
		t.Fatalf("bookmark remained: %v %v", ids, err)
	}
	tags, err := s.ListTags(t.Context())
	if err != nil || len(tags) != 0 {
		t.Fatalf("tag remained: %v %v", tags, err)
	}
}

func TestRecoveryResetsLastAttemptAfterURLEdit(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://old.example/")
	j, err := s.EnqueueManual(t.Context(), JobKindSnapshot, b.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimJob(t.Context(), JobKindSnapshot); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE jobs SET attempts=max_attempts WHERE id=?", j.ID); err != nil {
		t.Fatal(err)
	}
	url := "https://new.example/"
	if _, err = s.UpdateBookmark(t.Context(), b.ID, BookmarkUpdate{URL: &url}); err != nil {
		t.Fatal(err)
	}
	q, f, err := s.RecoverRunningJobs(t.Context())
	if err != nil || q != 1 || f != 0 {
		t.Fatalf("recovery: %d %d %v", q, f, err)
	}
	next, err := s.GetJob(t.Context(), j.ID)
	if err != nil || next.Status != JobQueued || next.Attempts != 0 || next.RunAt != clk.Now().Unix() || next.LastError != nil {
		t.Fatalf("next attempt: %+v %v", next, err)
	}
}
