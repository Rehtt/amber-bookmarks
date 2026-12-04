package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeCapturer 按脚本返回结果。block 非空时，Capture 会等它被关闭或 ctx 取消。
type fakeCapturer struct {
	mu          sync.Mutex
	calls       int
	urls        []string
	loginStates []*snapshot.LoginState
	results     []func() (*snapshot.Capture, error) // 第 N 次调用用第 N 个，用完后重复最后一个
	started     chan struct{}
	block       chan struct{}
	// stubborn 非空时，Capture 只等它被关闭，不响应 ctx 取消，模拟卡在不可中断步骤上的任务。
	stubborn chan struct{}
}

func (f *fakeCapturer) Capture(ctx context.Context, rawURL string, login *snapshot.LoginState) (*snapshot.Capture, error) {
	f.mu.Lock()
	i := f.calls
	f.calls++
	f.urls = append(f.urls, rawURL)
	f.loginStates = append(f.loginStates, login)
	fn := f.results[min(i, len(f.results)-1)]
	started, block, stubborn := f.started, f.block, f.stubborn
	f.mu.Unlock()

	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if stubborn != nil {
		<-stubborn
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	return fn()
}

func (f *fakeCapturer) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

// page 构造一次成功的抓取。body 变化会改变正文哈希。
func page(body string) func() (*snapshot.Capture, error) {
	return func() (*snapshot.Capture, error) {
		html := "<html><head><title>Fake Title</title></head><body><p>" + body + "</p></body></html>"
		mhtml := "From: x\r\nMIME-Version: 1.0\r\nContent-Type: multipart/related; type=\"text/html\"; boundary=\"B\"\r\n\r\n" +
			"--B\r\nContent-Type: text/html; charset=utf-8\r\nContent-Location: https://a.example/\r\n\r\n" + html + "\r\n--B--\r\n"
		return &snapshot.Capture{
			FinalURL: "https://a.example/", HTTPStatus: 200, Title: "Fake Title", Description: "Fake description",
			OuterHTML: html, InnerText: body, MHTML: []byte(mhtml),
			Screenshot: []byte("jpg"), Thumb: []byte("thumb"), Duration: 1500 * time.Millisecond,
		}, nil
	}
}

func fail(retryable bool, msg string) func() (*snapshot.Capture, error) {
	return func() (*snapshot.Capture, error) {
		return nil, &snapshot.Error{Retryable: retryable, Msg: msg, Err: errors.New("底层错误")}
	}
}

type env struct {
	t     *testing.T
	st    *store.Store
	files *snapshot.Files
	dir   string
	clk   *testClock
	cap   *fakeCapturer
	r     *Runner
}

func newEnv(t *testing.T, results ...func() (*snapshot.Capture, error)) *env {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &testClock{t: time.Unix(1_700_000_000, 0)}
	st.SetClock(clk.Now)
	files, err := snapshot.NewFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeCapturer{results: results}
	e := &env{t: t, st: st, files: files, dir: dir, clk: clk, cap: fc}
	e.r = New(Options{Store: st, Capturer: fc, Files: files, Concurrency: 1, Clock: clk, Poll: 20 * time.Millisecond})
	return e
}

func (e *env) start() {
	e.t.Helper()
	if err := e.r.Start(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.r.Stop(ctx)
	})
}

func (e *env) bookmark(url string) *store.Bookmark {
	e.t.Helper()
	b, err := e.st.CreateBookmark(context.Background(), store.NewBookmark{URL: url})
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) enqueue(bid int64) *store.Job {
	e.t.Helper()
	j, err := e.st.EnqueueManual(context.Background(), store.JobKindSnapshot, bid, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.r.Wake()
	return j
}

// waitJob 等任务进入指定状态之一。
func (e *env) waitJob(id int64, statuses ...string) *store.Job {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := e.st.GetJob(context.Background(), id)
		if err == nil {
			for _, s := range statuses {
				if j.Status == s {
					return j
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	j, _ := e.st.GetJob(context.Background(), id)
	e.t.Fatalf("任务 %d 没有进入 %v，当前 %+v", id, statuses, j)
	return nil
}

func (e *env) snapshotDirs() []string {
	e.t.Helper()
	entries, _ := os.ReadDir(filepath.Join(e.dir, "snapshots"))
	var out []string
	for _, b := range entries {
		subs, _ := os.ReadDir(filepath.Join(e.dir, "snapshots", b.Name()))
		for _, s := range subs {
			out = append(out, b.Name()+"/"+s.Name())
		}
	}
	return out
}

func TestSnapshotCreatedThenUnchanged(t *testing.T) {
	e := newEnv(t, page("hello world"))
	e.start()
	b := e.bookmark("https://a.example/")

	j := e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	if j.Result == nil || *j.Result != store.ResultCreated {
		t.Fatalf("首次应为 created: %+v", j)
	}
	list, _ := e.st.ListSnapshots(context.Background(), b.ID)
	if len(list) != 1 {
		t.Fatalf("应有 1 个快照: %+v", list)
	}
	sn := list[0]
	if sn.Trigger != store.TriggerManual || sn.HTTPStatus != 200 || sn.DurationMS != 1500 || !sn.HasMHTML {
		t.Errorf("快照 = %+v", sn)
	}
	// 文件已落盘，目录对应数据库记录，没有 .tmp 残留。
	for _, name := range []string{snapshot.FilePage, snapshot.FileMHTML, snapshot.FileScreenshot, snapshot.FileThumb} {
		f, err := e.files.Open(sn.Dir, name)
		if err != nil {
			t.Errorf("缺少文件 %s: %v", name, err)
			continue
		}
		f.Close()
	}
	for _, d := range e.snapshotDirs() {
		if strings.HasSuffix(d, ".tmp") {
			t.Errorf("不应残留 .tmp: %s", d)
		}
	}
	got, _ := e.st.GetBookmark(context.Background(), b.ID)
	if got.Title != "Fake Title" || got.Description != "Fake description" || got.LastError != nil || got.LastSnapshotAt == nil {
		t.Errorf("书签应被补全: %+v", got)
	}
	if text, _ := e.st.SnapshotText(context.Background(), sn.ID); !strings.Contains(text, "hello world") {
		t.Errorf("正文 = %q", text)
	}

	// 内容相同：不保存新版本，记 unchanged，只更新检查时间。
	e.clk.Advance(time.Hour)
	j = e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	if j.Result == nil || *j.Result != store.ResultUnchanged {
		t.Fatalf("第二次应为 unchanged: %+v", j)
	}
	if list, _ = e.st.ListSnapshots(context.Background(), b.ID); len(list) != 1 {
		t.Errorf("不应新增版本: %d", len(list))
	}
	if dirs := e.snapshotDirs(); len(dirs) != 1 {
		t.Errorf("不应新增目录: %v", dirs)
	}
	got, _ = e.st.GetBookmark(context.Background(), b.ID)
	if got.LastCheckedAt == nil || *got.LastCheckedAt != e.clk.Now().Unix() {
		t.Errorf("unchanged 也应更新 last_checked_at: %+v", got)
	}
}

func TestSnapshotChangedCreatesNewVersion(t *testing.T) {
	e := newEnv(t, page("first version"), page("second version"))
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	e.clk.Advance(time.Hour)
	j := e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	if *j.Result != store.ResultCreated {
		t.Errorf("内容变化应为 created: %+v", j)
	}
	if list, _ := e.st.ListSnapshots(context.Background(), b.ID); len(list) != 2 {
		t.Errorf("应有 2 个版本: %d", len(list))
	}
}

func TestRetryableFailureBacksOff(t *testing.T) {
	e := newEnv(t, fail(true, "请求超时"), fail(true, "请求超时"), fail(true, "请求超时"), page("finally"))
	e.start()
	b := e.bookmark("https://a.example/")
	id := e.enqueue(b.ID).ID

	// 前三次失败，按 1、5、30 分钟退避。
	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute} {
		deadline := time.Now().Add(5 * time.Second)
		var j *store.Job
		for time.Now().Before(deadline) {
			j, _ = e.st.GetJob(context.Background(), id)
			if j.Status == store.JobQueued && j.Attempts == i+1 && j.LastError != nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if j.Status != store.JobQueued || j.Attempts != i+1 {
			t.Fatalf("第 %d 次失败后应排队等待: %+v", i+1, j)
		}
		if want := e.clk.Now().Add(wait).Unix(); j.RunAt != want {
			t.Errorf("第 %d 次退避 run_at = %d，期望 %d", i+1, j.RunAt, want)
		}
		if *j.LastError != "请求超时" {
			t.Errorf("last_error = %q", *j.LastError)
		}
		// 重试期间不写书签的 last_error。
		if bm, _ := e.st.GetBookmark(context.Background(), b.ID); bm.LastError != nil {
			t.Errorf("重试期间不应写 last_error: %q", *bm.LastError)
		}
		calls := e.cap.callCount()
		time.Sleep(60 * time.Millisecond) // 轮询几次，确认退避期内不会被执行
		if e.cap.callCount() != calls {
			t.Fatal("退避期内不应再次执行")
		}
		e.clk.Advance(wait)
		e.r.Wake()
	}
	j := e.waitJob(id, store.JobDone)
	if j.Attempts != 4 || *j.Result != store.ResultCreated {
		t.Errorf("第 4 次应成功: %+v", j)
	}
}

func TestRetriesExhaustedMarksBookmarkFailed(t *testing.T) {
	e := newEnv(t, fail(true, "服务器错误 503"))
	e.start()
	b := e.bookmark("https://a.example/")
	id := e.enqueue(b.ID).ID
	for _, wait := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute} {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if j, _ := e.st.GetJob(context.Background(), id); j.Status == store.JobQueued && j.RunAt > e.clk.Now().Unix() {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		e.clk.Advance(wait)
		e.r.Wake()
	}
	j := e.waitJob(id, store.JobFailed)
	if j.Attempts != 4 || j.LastError == nil || *j.LastError != "服务器错误 503" {
		t.Errorf("用完次数后应 failed: %+v", j)
	}
	if e.cap.callCount() != 4 {
		t.Errorf("应执行 4 次（1 次执行加 3 次重试），实际 %d", e.cap.callCount())
	}
	bm, _ := e.st.GetBookmark(context.Background(), b.ID)
	if bm.LastError == nil || *bm.LastError != "服务器错误 503" || bm.LastCheckedAt == nil {
		t.Errorf("最终失败应写 last_error 和 last_checked_at: %+v", bm)
	}
}

func TestNonRetryableFailsImmediately(t *testing.T) {
	e := newEnv(t, fail(false, "页面不存在（HTTP 404）"))
	e.start()
	b := e.bookmark("https://a.example/")
	j := e.waitJob(e.enqueue(b.ID).ID, store.JobFailed)
	if j.Attempts != 1 || e.cap.callCount() != 1 {
		t.Errorf("不可重试的错误只执行一次: %+v, calls=%d", j, e.cap.callCount())
	}
	bm, _ := e.st.GetBookmark(context.Background(), b.ID)
	if bm.LastError == nil || *bm.LastError != "页面不存在（HTTP 404）" {
		t.Errorf("last_error = %v", bm.LastError)
	}
	if list, _ := e.st.ListSnapshots(context.Background(), b.ID); len(list) != 0 {
		t.Error("错误页不应保存为快照")
	}
}

func TestSuccessAfterFailureClearsLastError(t *testing.T) {
	e := newEnv(t, fail(false, "boom"), page("ok now"))
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobFailed)
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	if bm, _ := e.st.GetBookmark(context.Background(), b.ID); bm.LastError != nil {
		t.Errorf("成功后应清空 last_error: %q", *bm.LastError)
	}
}

func TestUnparseableMHTMLIsNonRetryable(t *testing.T) {
	e := newEnv(t, func() (*snapshot.Capture, error) {
		return &snapshot.Capture{FinalURL: "https://a.example/", HTTPStatus: 200, MHTML: []byte("garbage")}, nil
	})
	e.start()
	b := e.bookmark("https://a.example/")
	j := e.waitJob(e.enqueue(b.ID).ID, store.JobFailed)
	if j.Attempts != 1 {
		t.Errorf("无法解析的页面不应重试: %+v", j)
	}
}

func TestShutdownRequeuesWithoutConsumingAttempt(t *testing.T) {
	e := newEnv(t, page("x"))
	e.cap.started = make(chan struct{}, 1)
	e.cap.block = make(chan struct{}) // 永不关闭：只能靠取消结束
	e.start()
	b := e.bookmark("https://a.example/")
	id := e.enqueue(b.ID).ID
	<-e.cap.started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.r.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	j, _ := e.st.GetJob(context.Background(), id)
	if j.Status != store.JobQueued || j.Attempts != 0 {
		t.Errorf("退出时应放回队列并退还这次执行: %+v", j)
	}
	if bm, _ := e.st.GetBookmark(context.Background(), b.ID); bm.LastError != nil {
		t.Error("被退出打断不是失败，不应写 last_error")
	}
	if dirs := e.snapshotDirs(); len(dirs) != 0 {
		t.Errorf("不应有快照文件: %v", dirs)
	}
}

func TestRestartRecoversRunningJob(t *testing.T) {
	e := newEnv(t, page("recovered"))
	b := e.bookmark("https://a.example/")
	j := e.enqueue(b.ID)
	// 模拟进程在抓取中途被 kill：任务停在 running。
	if _, err := e.st.ClaimJob(context.Background(), store.JobKindSnapshot); err != nil {
		t.Fatal(err)
	}
	e.start() // Start 先恢复，再执行
	got := e.waitJob(j.ID, store.JobDone)
	if *got.Result != store.ResultCreated || got.Attempts != 2 {
		t.Errorf("恢复后应重新执行: %+v", got)
	}
}

func TestDeleteBookmarkDuringCaptureLeavesNoFiles(t *testing.T) {
	e := newEnv(t, page("x"))
	e.cap.started = make(chan struct{}, 1)
	e.cap.block = make(chan struct{})
	e.start()
	b := e.bookmark("https://a.example/")
	e.enqueue(b.ID)
	<-e.cap.started

	if err := e.r.DeleteBookmark(t.Context(), b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "snapshots", "1")); !os.IsNotExist(err) {
		t.Fatalf("书签目录仍然存在：%v", err)
	}
	// 等 worker 空闲：再入队一个任务并等它结束，说明前一个任务已经收尾。
	b2 := e.bookmark("https://b.example/")
	close(e.cap.block)
	e.waitJob(e.enqueue(b2.ID).ID, store.JobDone)

	for _, d := range e.snapshotDirs() {
		if strings.HasPrefix(d, "1/") || d == "1" {
			t.Errorf("已删除书签的目录被重建: %s", d)
		}
	}
	if list, _ := e.st.ListSnapshots(context.Background(), b.ID); len(list) != 0 {
		t.Error("已删除书签不应有快照")
	}
}

// 抓取完成后、入库前书签被删除：已提交的目录要被清理。
func TestBookmarkDeletedBeforeInsertCleansDir(t *testing.T) {
	e := newEnv(t)
	b := e.bookmark("https://a.example/")
	e.cap.results = []func() (*snapshot.Capture, error){func() (*snapshot.Capture, error) {
		// 在 Capture 返回前删除书签，模拟抓取期间被删除且没有被取消到的竞态。
		if err := e.st.DeleteBookmark(context.Background(), b.ID); err != nil {
			t.Error(err)
		}
		return page("x")()
	}}
	e.start()
	j := e.enqueue(b.ID)
	// 任务行随书签级联删除，等 worker 处理完。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && e.cap.callCount() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := e.st.GetJob(context.Background(), j.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("任务应随书签删除: %v", err)
	}
	if dirs := e.snapshotDirs(); len(dirs) != 0 {
		t.Errorf("不应留下快照目录: %v", dirs)
	}
}

func TestConcurrentWorkersRespectLimit(t *testing.T) {
	e := newEnv(t, page("x"))
	e.r = New(Options{Store: e.st, Capturer: e.cap, Files: e.files, Concurrency: 2, Clock: e.clk, Poll: 20 * time.Millisecond})
	var mu sync.Mutex
	cur, peak := 0, 0
	e.cap.results = []func() (*snapshot.Capture, error){func() (*snapshot.Capture, error) {
		mu.Lock()
		cur++
		peak = max(peak, cur)
		mu.Unlock()
		time.Sleep(80 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
		return page("same")()
	}}
	e.start()
	var ids []int64
	for _, u := range []string{"https://1.example/", "https://2.example/", "https://3.example/", "https://4.example/"} {
		ids = append(ids, e.enqueue(e.bookmark(u).ID).ID)
	}
	for _, id := range ids {
		e.waitJob(id, store.JobDone)
	}
	if peak != 2 {
		t.Errorf("并发峰值 = %d，期望 2", peak)
	}
}

func TestStartTwiceFails(t *testing.T) {
	e := newEnv(t, page("x"))
	e.start()
	if err := e.r.Start(context.Background()); err == nil {
		t.Error("重复 Start 应报错")
	}
}

func TestURLEditedDuringCapture(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  func() (*snapshot.Capture, error)
	}{
		{"created", page("stale")}, {"failure", fail(false, "old failure")}, {"backoff", fail(true, "old retry")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.old, page("new page"))
			e.cap.started = make(chan struct{}, 1)
			e.cap.block = make(chan struct{})
			e.start()
			b := e.bookmark("https://old.example/")
			j := e.enqueue(b.ID)
			<-e.cap.started
			newURL := "https://new.example/"
			if _, err := e.st.UpdateBookmark(t.Context(), b.ID, store.BookmarkUpdate{URL: &newURL}); err != nil {
				t.Fatal(err)
			}
			close(e.cap.block)
			got := e.waitJob(j.ID, store.JobDone)
			if got.Attempts != 1 || got.Result == nil || *got.Result != store.ResultCreated || got.LastError != nil {
				t.Fatalf("job=%+v", got)
			}
			list, err := e.st.ListSnapshots(t.Context(), b.ID)
			if err != nil || len(list) != 1 || len(e.snapshotDirs()) != 1 {
				t.Fatalf("versions=%+v files=%v err=%v", list, e.snapshotDirs(), err)
			}
			if txt, err := e.st.SnapshotText(t.Context(), list[0].ID); err != nil || txt != "new page" {
				t.Fatalf("saved %q: %v", txt, err)
			}
			e.cap.mu.Lock()
			defer e.cap.mu.Unlock()
			if len(e.cap.urls) != 2 || e.cap.urls[0] != b.URL || e.cap.urls[1] != newURL {
				t.Fatal(e.cap.urls)
			}
		})
	}
}

func TestUnchangedFillsNewDescription(t *testing.T) {
	e := newEnv(t, func() (*snapshot.Capture, error) {
		c, err := page("same")()
		c.Description = ""
		return c, err
	}, page("same"))
	e.start()
	b := e.bookmark("https://example.org/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	first := e.clk.Now().Unix()
	e.clk.Advance(time.Hour)
	job := e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	b, err := e.st.GetBookmark(t.Context(), b.ID)
	if err != nil || *job.Result != store.ResultUnchanged || b.Description != "Fake description" || *b.LastSnapshotAt != first || *b.LastCheckedAt != e.clk.Now().Unix() {
		t.Fatalf("%+v %+v %v", job, b, err)
	}
}

// 抓取、解析或转换阶段 panic 时，任务标记为失败，worker 继续处理后面的任务，进程不退出。
func TestPanicInJobFailsWithoutCrash(t *testing.T) {
	e := newEnv(t,
		func() (*snapshot.Capture, error) { panic("boom") },
		page("after panic"),
	)
	e.start()
	b := e.bookmark("https://a.example/")

	j := e.waitJob(e.enqueue(b.ID).ID, store.JobFailed)
	if j.Attempts != 1 {
		t.Errorf("panic 不可重试，attempts = %d", j.Attempts)
	}
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
}

// 任务不响应取消时，请求的 ctx 结束就该放弃等待，而且不能一直占着 claimMu。
func TestDeleteBookmarkGivesUpWhenContextEnds(t *testing.T) {
	e := newEnv(t, page("x"))
	e.cap.started = make(chan struct{}, 1)
	e.cap.stubborn = make(chan struct{})
	e.start()
	b := e.bookmark("https://a.example/")
	e.enqueue(b.ID)
	<-e.cap.started

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := e.r.DeleteBookmark(ctx, b.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v，期望 DeadlineExceeded", err)
	}
	if _, err := e.st.GetBookmark(context.Background(), b.ID); err != nil {
		t.Errorf("放弃删除后书签应保留: %v", err)
	}
	// claimMu 已释放：第二次删除不会卡住。
	ctx2, cancel2 := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel2()
	done := make(chan error, 1)
	go func() { done <- e.r.DeleteBookmark(ctx2, b.ID) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("第二次删除卡住，claimMu 没有释放")
	}
	close(e.cap.stubborn)
}

// withSchedule 缩短调度检查间隔，必须在 start 之前调用。
func (e *env) withSchedule(d time.Duration) {
	e.t.Helper()
	e.r = New(Options{Store: e.st, Capturer: e.cap, Files: e.files, Concurrency: 1, Clock: e.clk, Poll: 20 * time.Millisecond, Schedule: d})
}

// waitJobCount 等书签的任务数量达到 n，且全部已结束。
func (e *env) waitJobCount(bookmarkID int64, n int) []store.JobListItem {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: bookmarkID})
		if err != nil {
			e.t.Fatal(err)
		}
		finished := 0
		for _, j := range jobs {
			if j.Status == store.JobDone || j.Status == store.JobFailed {
				finished++
			}
		}
		if len(jobs) == n && finished == n {
			return jobs
		}
		time.Sleep(5 * time.Millisecond)
	}
	jobs, _ := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: bookmarkID})
	e.t.Fatalf("书签 %d 的任务没有达到 %d 个并全部结束: %+v", bookmarkID, n, jobs)
	return nil
}

func intervalOf(v int64) *int64 { return &v }

// 到期的书签被自动抓取；内容没变时不产生新版本，结果是 unchanged。
func TestSchedulerCapturesDueBookmarkAndDedups(t *testing.T) {
	e := newEnv(t, page("stable"))
	e.withSchedule(20 * time.Millisecond)
	e.start()
	b, err := e.st.CreateBookmark(context.Background(), store.NewBookmark{URL: "https://a.example/", SnapshotIntervalMinutes: intervalOf(120)})
	if err != nil {
		t.Fatal(err)
	}

	time.Sleep(100 * time.Millisecond)
	if jobs, _ := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: b.ID}); len(jobs) != 0 {
		t.Fatalf("没到期不应入队: %+v", jobs)
	}

	e.clk.Advance(2*time.Hour + time.Minute)
	jobs := e.waitJobCount(b.ID, 1)
	if jobs[0].Trigger != store.TriggerAuto || jobs[0].Result == nil || *jobs[0].Result != store.ResultCreated {
		t.Fatalf("第一次自动抓取 = %+v", jobs[0])
	}

	// last_checked_at 已更新，间隔内不会再抓；再过一个间隔后抓第二次，正文相同。
	time.Sleep(100 * time.Millisecond)
	if got, _ := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: b.ID}); len(got) != 1 {
		t.Fatalf("间隔内不应再次入队: %+v", got)
	}
	e.clk.Advance(2*time.Hour + time.Minute)
	jobs = e.waitJobCount(b.ID, 2)
	if jobs[0].Result == nil || *jobs[0].Result != store.ResultUnchanged || jobs[0].Trigger != store.TriggerAuto {
		t.Fatalf("第二次应为 unchanged: %+v", jobs[0])
	}
	if list, _ := e.st.ListSnapshots(context.Background(), b.ID); len(list) != 1 {
		t.Errorf("内容未变化不应产生新版本: %d 个", len(list))
	}
}

// 书签间隔为 0 或全局关闭（且书签继承）时不抓取；书签自己的覆盖不受全局关闭影响。
func TestSchedulerRespectsOffAndInherit(t *testing.T) {
	e := newEnv(t, page("x"))
	e.withSchedule(20 * time.Millisecond)
	if err := e.st.SetSnapshotIntervalMinutes(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	e.start()
	inherit := e.bookmark("https://inherit.example/")
	off, _ := e.st.CreateBookmark(context.Background(), store.NewBookmark{URL: "https://off.example/", SnapshotIntervalMinutes: intervalOf(0)})
	override, _ := e.st.CreateBookmark(context.Background(), store.NewBookmark{URL: "https://override.example/", SnapshotIntervalMinutes: intervalOf(60)})

	e.clk.Advance(30 * 24 * time.Hour)
	e.waitJobCount(override.ID, 1)
	time.Sleep(100 * time.Millisecond)
	for _, b := range []*store.Bookmark{inherit, off} {
		if jobs, _ := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: b.ID}); len(jobs) != 0 {
			t.Errorf("书签 %s 不应被自动抓取: %+v", b.URL, jobs)
		}
	}
}

// Start 失败（这里用已关闭的 store）时，Runner 保持未启动，换一个可用的 store 后能再次 Start，
// 不会得到“已经启动”。
func TestStartFailureAllowsRetry(t *testing.T) {
	e := newEnv(t, page("x"))
	e.st.Close()
	err := e.r.Start(context.Background())
	if err == nil {
		t.Fatal("store 已关闭，Start 应该失败")
	}
	if strings.Contains(err.Error(), "已经启动") {
		t.Fatalf("第一次 Start 不该报已经启动: %v", err)
	}
	if err = e.r.Start(context.Background()); err == nil || strings.Contains(err.Error(), "已经启动") {
		t.Fatalf("失败后再次 Start 应该重新尝试而不是报已经启动: %v", err)
	}
	// Stop 在未启动时是空操作，不会因为 r.cancel 为 nil 而 panic。
	if err := e.r.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// 全局间隔损坏时调度暂停、不入队；修好后到期的书签恢复入队。
func TestSchedulerPausesWhileGlobalIntervalCorruptThenResumes(t *testing.T) {
	e := newEnv(t, page("x"))
	e.withSchedule(20 * time.Millisecond)
	b := e.bookmark("https://a.example/")
	// 先写入损坏值再启动：否则某个 tick 可能在写入前读到合法间隔，又在测试推进时钟后才查到期书签，把它入队。
	if err := e.st.SetSetting(context.Background(), "snapshot_interval_minutes", "oops"); err != nil {
		t.Fatal(err)
	}
	e.start()

	e.clk.Advance(30 * 24 * time.Hour)
	time.Sleep(150 * time.Millisecond) // 多个 tick
	if jobs, _ := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: b.ID}); len(jobs) != 0 {
		t.Fatalf("设置损坏时不应入队: %+v", jobs)
	}

	if err := e.st.SetSnapshotIntervalMinutes(context.Background(), 1440); err != nil {
		t.Fatal(err)
	}
	jobs := e.waitJobCount(b.ID, 1)
	if jobs[0].Trigger != store.TriggerAuto {
		t.Errorf("修好后应恢复自动抓取: %+v", jobs[0])
	}
}
