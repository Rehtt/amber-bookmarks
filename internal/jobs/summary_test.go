package jobs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

// fakeSummarizer 按脚本返回结果。block 非空时，Summarize 会等它被关闭或 ctx 取消。
type fakeSummarizer struct {
	mu      sync.Mutex
	results []func() (*llm.Result, error)
	calls   int
	cfgs    []llm.Config
	inputs  []llm.Input
	started chan struct{}
	block   chan struct{}
}

func (f *fakeSummarizer) Summarize(ctx context.Context, cfg llm.Config, in llm.Input) (*llm.Result, error) {
	f.mu.Lock()
	i := f.calls
	f.calls++
	f.cfgs = append(f.cfgs, cfg)
	f.inputs = append(f.inputs, in)
	fn := f.results[min(i, len(f.results)-1)]
	started, block := f.started, f.block
	f.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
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

func (f *fakeSummarizer) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func summary(text string) func() (*llm.Result, error) {
	return func() (*llm.Result, error) {
		return &llm.Result{Content: text, Model: "fake-model", InputChars: 7, Truncated: false}, nil
	}
}

func summaryFail(retryable bool, msg string) func() (*llm.Result, error) {
	return func() (*llm.Result, error) {
		return nil, &llm.Error{Retryable: retryable, Msg: msg, Err: errors.New("底层")}
	}
}

// withSummarizer 用假 Summarizer 重建 Runner，必须在 start 之前调用。
func (e *env) withSummarizer(s *fakeSummarizer, envKey string) {
	e.t.Helper()
	e.r = New(Options{
		Store: e.st, Capturer: e.cap, Files: e.files, Concurrency: 1, Clock: e.clk, Poll: 20 * time.Millisecond,
		Summarizer: s, LLMAPIKey: envKey,
	})
}

func (e *env) configureLLM(autoSummarize bool) {
	e.t.Helper()
	err := e.st.SetLLMSettings(context.Background(), store.LLMSettingsUpdate{
		AutoSummarize: &autoSummarize,
		BaseURL:       strPtr("https://llm.example/v1"), Model: strPtr("m"), APIKey: strPtr("db-key"),
		MaxInputChars: intPtr(5000), Language: strPtr("English"), Prompt: strPtr("三个词"),
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func strPtr(s string) *string { return &s }
func intPtr(n int) *int       { return &n }

// summaryJobs 返回书签的 summarize 任务，新的在前。
func (e *env) summaryJobs(bookmarkID int64) []store.JobListItem {
	e.t.Helper()
	all, err := e.st.ListJobs(context.Background(), store.JobFilter{BookmarkID: bookmarkID})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.JobListItem
	for _, j := range all {
		if j.Kind == store.JobKindSummarize {
			out = append(out, j)
		}
	}
	return out
}

func (e *env) waitSummaryJob(bookmarkID int64, status string) store.JobListItem {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if jobs := e.summaryJobs(bookmarkID); len(jobs) > 0 && jobs[0].Status == status {
			return jobs[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("书签 %d 的摘要任务没有进入 %s: %+v", bookmarkID, status, e.summaryJobs(bookmarkID))
	return store.JobListItem{}
}

// 新版本产生后自动生成摘要，摘要关联到该版本，任务的触发方式是 auto，设置里的值传给了 Summarizer。
func TestAutoSummaryAfterNewVersion(t *testing.T) {
	e := newEnv(t, page("hello world"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("这是摘要")}}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)

	job := e.waitSummaryJob(b.ID, store.JobDone)
	if job.Trigger != store.TriggerAuto || job.Result == nil || *job.Result != store.ResultCreated || job.SnapshotID == nil {
		t.Fatalf("摘要任务 = %+v", job)
	}
	list, _ := e.st.ListSnapshots(context.Background(), b.ID)
	if len(list) != 1 || *job.SnapshotID != list[0].ID {
		t.Fatalf("摘要任务应指向新版本: %+v / %+v", job, list)
	}
	sums, _ := e.st.ListSummaries(context.Background(), list[0].ID)
	if len(sums) != 1 || sums[0].Content != "这是摘要" || sums[0].Model != "fake-model" || sums[0].InputChars != 7 {
		t.Fatalf("摘要 = %+v", sums)
	}
	// 设置和页面内容传给了 Summarizer；key 取库里的值。
	cfg, in := fs.cfgs[0], fs.inputs[0]
	if cfg.BaseURL != "https://llm.example/v1" || cfg.Model != "m" || cfg.APIKey != "db-key" ||
		cfg.MaxInputChars != 5000 || cfg.Language != "English" || cfg.Prompt != "三个词" {
		t.Errorf("传给 Summarizer 的配置 = %+v", cfg)
	}
	if in.Title != "Fake Title" || in.URL != "https://a.example/" || !strings.Contains(in.Text, "hello world") {
		t.Errorf("传给 Summarizer 的输入 = %+v", in)
	}
	// 摘要任务不影响书签的 last_error。
	if bm, _ := e.st.GetBookmark(context.Background(), b.ID); bm.LastError != nil {
		t.Errorf("last_error = %q", *bm.LastError)
	}
}

// 内容未变化、开关关闭、LLM 未配置时都不自动入队。
func TestAutoSummaryNotTriggered(t *testing.T) {
	tests := []struct {
		name  string
		setup func(e *env)
		again bool // 再抓一次相同内容
	}{
		{"开关关闭", func(e *env) { e.configureLLM(false) }, false},
		{"没有配置 LLM", func(e *env) {
			_ = e.st.SetLLMSettings(context.Background(), store.LLMSettingsUpdate{AutoSummarize: boolPtr(true)})
		}, false},
		{"摘要设置已损坏", func(e *env) {
			e.configureLLM(true)
			_ = e.st.SetSetting(context.Background(), "llm_max_input_chars", "oops")
		}, false},
		{"缺少 key", func(e *env) {
			e.configureLLM(true)
			_ = e.st.SetLLMSettings(context.Background(), store.LLMSettingsUpdate{APIKey: strPtr("")})
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, page("stable"))
			fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("x")}}
			e.withSummarizer(fs, "")
			tt.setup(e)
			e.start()
			b := e.bookmark("https://a.example/")
			e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
			time.Sleep(100 * time.Millisecond)
			if jobs := e.summaryJobs(b.ID); len(jobs) != 0 {
				t.Errorf("不应入队摘要任务: %+v", jobs)
			}
			if fs.callCount() != 0 {
				t.Error("不应调用 Summarizer")
			}
		})
	}
}

func boolPtr(b bool) *bool { return &b }

// 内容未变化时不生成新版本，也就不会触发自动摘要。
func TestAutoSummaryNotTriggeredWhenUnchanged(t *testing.T) {
	e := newEnv(t, page("stable"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("x")}}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	e.waitSummaryJob(b.ID, store.JobDone)

	j := e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	if j.Result == nil || *j.Result != store.ResultUnchanged {
		t.Fatalf("第二次应为 unchanged: %+v", j)
	}
	time.Sleep(100 * time.Millisecond)
	if jobs := e.summaryJobs(b.ID); len(jobs) != 1 || fs.callCount() != 1 {
		t.Errorf("unchanged 不应再生成摘要: jobs=%d calls=%d", len(jobs), fs.callCount())
	}
}

// 环境变量的 key 优先于库里保存的。
func TestEnvAPIKeyOverridesStoredKey(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("x")}}
	e.withSummarizer(fs, "env-key")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	e.waitSummaryJob(b.ID, store.JobDone)
	if got := fs.cfgs[0].APIKey; got != "env-key" {
		t.Errorf("API key = %q，想要环境变量的 env-key", got)
	}
}

// 只有环境变量提供了 key（库里没有）也算已配置。
func TestEnvKeyAloneCountsAsConfigured(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("x")}}
	e.withSummarizer(fs, "env-key")
	e.configureLLM(true)
	_ = e.st.SetLLMSettings(context.Background(), store.LLMSettingsUpdate{APIKey: strPtr("")})
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	e.waitSummaryJob(b.ID, store.JobDone)
}

// 手动对历史版本生成：同一版本可以有多条摘要，手动任务不依赖自动摘要开关。
func TestManualSummaryForHistoricalVersion(t *testing.T) {
	e := newEnv(t, page("v1"), page("v2"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("第一条"), summary("第二条")}}
	e.withSummarizer(fs, "")
	e.configureLLM(false)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	list, _ := e.st.ListSnapshots(context.Background(), b.ID)
	if len(list) != 2 {
		t.Fatalf("应有两个版本: %+v", list)
	}
	old := list[1]

	for range 2 {
		j, err := e.st.EnqueueManual(context.Background(), store.JobKindSummarize, b.ID, &old.ID)
		if err != nil {
			t.Fatal(err)
		}
		e.r.Wake()
		e.waitJob(j.ID, store.JobDone)
	}
	sums, _ := e.st.ListSummaries(context.Background(), old.ID)
	if len(sums) != 2 || sums[0].Content != "第二条" || sums[1].Content != "第一条" {
		t.Fatalf("同一版本应有两条摘要，新的在前: %+v", sums)
	}
	if newer, _ := e.st.ListSummaries(context.Background(), list[0].ID); len(newer) != 0 {
		t.Errorf("另一个版本不应有摘要: %+v", newer)
	}
	if in := fs.inputs[0]; !strings.Contains(in.Text, "v1") {
		t.Errorf("应使用旧版本的正文: %+v", in)
	}
}

// 不可重试的失败（401）直接 failed，只记在任务上。
func TestSummaryNonRetryableFailure(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summaryFail(false, "LLM 拒绝了 API key（401）")}}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)

	job := e.waitSummaryJob(b.ID, store.JobFailed)
	if job.Attempts != 1 || job.LastError == nil || *job.LastError != "LLM 拒绝了 API key（401）" {
		t.Fatalf("任务 = %+v", job)
	}
	if fs.callCount() != 1 {
		t.Errorf("不可重试，应只调用 1 次: %d", fs.callCount())
	}
	bm, _ := e.st.GetBookmark(context.Background(), b.ID)
	if bm.LastError != nil {
		t.Errorf("摘要失败不应写书签的 last_error: %q", *bm.LastError)
	}
}

// 可重试的失败（429）按 1、5、30 分钟退避，之后成功。
func TestSummaryRetryableFailureBacksOffThenSucceeds(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){
		summaryFail(true, "LLM 请求过于频繁（429）"), summaryFail(true, "LLM 请求过于频繁（429）"), summary("终于"),
	}}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)

	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute} {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if jobs := e.summaryJobs(b.ID); len(jobs) == 1 && jobs[0].Status == store.JobQueued && jobs[0].Attempts == i+1 && jobs[0].LastError != nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		jobs := e.summaryJobs(b.ID)
		if len(jobs) != 1 || jobs[0].Status != store.JobQueued || jobs[0].Attempts != i+1 {
			t.Fatalf("第 %d 次失败后应排队等待: %+v", i+1, jobs)
		}
		if want := e.clk.Now().Add(wait).Unix(); jobs[0].RunAt != want {
			t.Errorf("第 %d 次退避 run_at = %d，想要 %d", i+1, jobs[0].RunAt, want)
		}
		e.clk.Advance(wait)
		e.r.Wake()
	}
	job := e.waitSummaryJob(b.ID, store.JobDone)
	if job.Attempts != 3 {
		t.Errorf("第 3 次应成功: %+v", job)
	}
}

// 摘要生成期间快照被删除：任务行被级联删除，不留孤立摘要，也不当作失败。
func TestSnapshotDeletedDuringSummary(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{
		results: []func() (*llm.Result, error){summary("不该保存")},
		started: make(chan struct{}, 1), block: make(chan struct{}),
	}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	<-fs.started

	list, _ := e.st.ListSnapshots(context.Background(), b.ID)
	if _, err := e.st.DeleteSnapshot(context.Background(), list[0].ID); err != nil {
		t.Fatal(err)
	}
	close(fs.block)

	// 等 worker 处理完：再入队一个任务并等它结束。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && fs.callCount() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if sums, _ := e.st.ListSummaries(context.Background(), list[0].ID); len(sums) != 0 {
		t.Errorf("不应留下孤立摘要: %+v", sums)
	}
	if jobs := e.summaryJobs(b.ID); len(jobs) != 0 {
		t.Errorf("任务行应随版本被级联删除: %+v", jobs)
	}
}

// 服务退出打断摘要：任务放回队列并退还这次执行，不记为失败。
func TestShutdownRequeuesSummary(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{
		results: []func() (*llm.Result, error){summary("x")},
		started: make(chan struct{}, 1), block: make(chan struct{}),
	}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	<-fs.started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.r.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	jobs := e.summaryJobs(b.ID)
	if len(jobs) != 1 || jobs[0].Status != store.JobQueued || jobs[0].Attempts != 0 {
		t.Fatalf("退出时应放回队列并退还这次执行: %+v", jobs)
	}
}

// 删除书签时，运行中的摘要任务被取消，不留摘要和文件。
func TestDeleteBookmarkDuringSummary(t *testing.T) {
	e := newEnv(t, page("x"))
	fs := &fakeSummarizer{
		results: []func() (*llm.Result, error){summary("不该保存")},
		started: make(chan struct{}, 1), block: make(chan struct{}),
	}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	<-fs.started

	if err := e.r.DeleteBookmark(t.Context(), b.ID); err != nil {
		t.Fatal(err)
	}
	if ids, _ := e.st.BookmarkIDs(context.Background()); len(ids) != 0 {
		t.Errorf("书签应已删除: %v", ids)
	}
	if jobs, _ := e.st.ListJobs(context.Background(), store.JobFilter{}); len(jobs) != 0 {
		t.Errorf("任务应随书签级联删除: %+v", jobs)
	}
}

// panic 不会带走服务：任务标为失败，worker 继续处理后面的任务。
func TestSummaryPanicFailsWithoutCrash(t *testing.T) {
	e := newEnv(t, page("a"), page("b"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){
		func() (*llm.Result, error) { panic("boom") },
		summary("之后正常"),
	}}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	first := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(first.ID).ID, store.JobDone)
	job := e.waitSummaryJob(first.ID, store.JobFailed)
	if job.Attempts != 1 {
		t.Errorf("panic 不可重试: %+v", job)
	}

	second := e.bookmark("https://b.example/")
	e.waitJob(e.enqueue(second.ID).ID, store.JobDone)
	e.waitSummaryJob(second.ID, store.JobDone)
}

// 没有 Summarizer 时：不启动摘要 worker，也不自动入队，摘要任务不会卡在队列里。
func TestNoSummarizerMeansNoAutoSummary(t *testing.T) {
	e := newEnv(t, page("x"))
	e.configureLLM(true)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	time.Sleep(100 * time.Millisecond)
	if jobs := e.summaryJobs(b.ID); len(jobs) != 0 {
		t.Errorf("没有 Summarizer 不应入队: %+v", jobs)
	}
}

// 摘要任务运行很慢时，抓取任务不受影响（独立 worker 池）。
func TestSummaryDoesNotBlockSnapshots(t *testing.T) {
	e := newEnv(t, page("a"), page("b"))
	fs := &fakeSummarizer{
		results: []func() (*llm.Result, error){summary("x")},
		started: make(chan struct{}, 1), block: make(chan struct{}),
	}
	e.withSummarizer(fs, "")
	e.configureLLM(true)
	e.start()
	first := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(first.ID).ID, store.JobDone)
	<-fs.started // 摘要卡住了

	second := e.bookmark("https://b.example/")
	e.waitJob(e.enqueue(second.ID).ID, store.JobDone) // 抓取仍然能完成
	close(fs.block)
	e.waitSummaryJob(first.ID, store.JobDone)
}

// LLMConfig：环境变量 key 优先，设置损坏时标出无效键。
func TestLLMConfig(t *testing.T) {
	e := newEnv(t, page("x"))
	e.configureLLM(true)
	cfg, s, err := LLMConfig(context.Background(), e.st, "")
	if err != nil || cfg.APIKey != "db-key" || !s.AutoSummarize || !cfg.Configured() {
		t.Fatalf("LLMConfig = %+v, %+v, %v", cfg, s, err)
	}
	if cfg, _, _ = LLMConfig(context.Background(), e.st, "env"); cfg.APIKey != "env" {
		t.Errorf("环境变量应优先: %q", cfg.APIKey)
	}
	_ = e.st.SetSetting(context.Background(), "llm_max_input_chars", "oops")
	if _, s, err = LLMConfig(context.Background(), e.st, ""); err != nil || len(s.Invalid) != 1 {
		t.Errorf("设置损坏应标出无效键而不是报错: %+v, %v", s, err)
	}
}

// 设置损坏时，已经排队的摘要任务不可重试地失败，不会悄悄按默认值调用 LLM。
func TestSummaryFailsWhenSettingsCorrupt(t *testing.T) {
	e := newEnv(t, page("hello"))
	fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("x")}}
	e.withSummarizer(fs, "")
	e.configureLLM(false)
	e.start()
	b := e.bookmark("https://a.example/")
	e.waitJob(e.enqueue(b.ID).ID, store.JobDone)
	list, _ := e.st.ListSnapshots(context.Background(), b.ID)
	_ = e.st.SetSetting(context.Background(), "llm_max_input_chars", "oops")
	if _, err := e.st.EnqueueManual(context.Background(), store.JobKindSummarize, b.ID, &list[0].ID); err != nil {
		t.Fatal(err)
	}
	e.r.Wake()
	job := e.waitSummaryJob(b.ID, store.JobFailed)
	if job.Attempts != 1 || job.LastError == nil || !strings.Contains(*job.LastError, "设置无效") {
		t.Errorf("job = %+v", job)
	}
	if fs.callCount() != 0 {
		t.Error("设置损坏时不应调用 Summarizer")
	}
}

// 设置一直损坏时，每个新版本都会判断一次，但日志只在状态变化时记：损坏记一次，恢复记一次。
func TestSummarySettingsBrokenLogsOnlyOnTransition(t *testing.T) {
	var buf syncBuffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := newEnv(t, page("x"))
	e.withSummarizer(&fakeSummarizer{}, "")
	e.configureLLM(true)
	_ = e.st.SetSetting(context.Background(), "llm_max_input_chars", "oops")
	ctx := context.Background()
	for range 3 {
		if e.r.AutoSummaryEnabled(ctx) {
			t.Fatal("设置损坏时不应自动摘要")
		}
	}
	if n := strings.Count(buf.String(), "摘要设置已损坏"); n != 1 {
		t.Fatalf("损坏日志应只记一次，实际 %d 次:\n%s", n, buf.String())
	}
	_ = e.st.SetLLMSettings(ctx, store.LLMSettingsUpdate{MaxInputChars: intPtr(5000)})
	for range 3 {
		if !e.r.AutoSummaryEnabled(ctx) {
			t.Fatal("恢复后应自动摘要")
		}
	}
	if n := strings.Count(buf.String(), "摘要设置已恢复"); n != 1 {
		t.Fatalf("恢复日志应只记一次，实际 %d 次:\n%s", n, buf.String())
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// 版本没有提取到正文（或只有空白）时，不调用 LLM，任务不可重试地失败，不产生编造的摘要。
func TestSummaryFailsWithoutExtractedText(t *testing.T) {
	for name, text := range map[string]string{"空": "", "只有空白": " \n\t "} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, page("x"))
			fs := &fakeSummarizer{results: []func() (*llm.Result, error){summary("编造的摘要")}}
			e.withSummarizer(fs, "")
			e.configureLLM(false)
			e.start()
			b := e.bookmark("https://a.example/")
			sn, err := e.st.InsertSnapshot(context.Background(), store.NewSnapshot{
				BookmarkID: b.ID, Dir: "snapshots/1/a", Text: text, FinalURL: b.URL, PageTitle: "只有标题",
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = e.st.EnqueueManual(context.Background(), store.JobKindSummarize, b.ID, &sn.ID); err != nil {
				t.Fatal(err)
			}
			e.r.Wake()
			job := e.waitSummaryJob(b.ID, store.JobFailed)
			if job.Attempts != 1 || job.LastError == nil || !strings.Contains(*job.LastError, "没有提取到正文") {
				t.Errorf("job = %+v", job)
			}
			if fs.callCount() != 0 {
				t.Error("没有正文时不应调用 Summarizer")
			}
			if sums, _ := e.st.ListSummaries(context.Background(), sn.ID); len(sums) != 0 {
				t.Errorf("不应产生摘要: %+v", sums)
			}
		})
	}
}
