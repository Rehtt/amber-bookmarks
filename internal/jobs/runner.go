// Package jobs 实现持久化任务队列的 worker：领取任务、执行、退避重试、重启恢复和优雅退出。
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

const (
	pollInterval     = 5 * time.Second
	scheduleInterval = time.Minute
	scheduleBatch    = 20 // 每轮最多入队的到期书签数
	// DefaultMinIntervalMinutes 是自动更新间隔的下限。
	DefaultMinIntervalMinutes = 60
	purgeInterval             = 24 * time.Hour
	purgeAfter                = 7 * 24 * time.Hour
)

// retryBackoff 是第 N 次失败后的等待时间：1 分钟、5 分钟、30 分钟。
var retryBackoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

// 取消原因，用来区分"服务退出"和"书签被删除"。
var (
	errShutdown        = errors.New("服务正在关闭")
	errBookmarkDeleted = errors.New("书签已删除")
)

// Clock 抽象时间，便于测试。
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Options 是 Runner 的配置。
type Options struct {
	Store       *store.Store
	Capturer    snapshot.Capturer
	Files       *snapshot.Files
	Concurrency int   // snapshot worker 数量，默认 2
	Clock       Clock // 默认真实时钟
	// Poll 是兜底轮询间隔，默认 5 秒。测试里缩短。
	Poll time.Duration
	// Schedule 是检查到期书签的间隔，默认 1 分钟。开发模式和测试里缩短。
	Schedule time.Duration
	// MinIntervalMinutes 是自动更新间隔的下限（分钟），默认 60。
	MinIntervalMinutes int64
	// Summarizer 生成摘要。为 nil 时不启动摘要 worker，摘要任务留在队列里。
	Summarizer Summarizer
	// LLMAPIKey 是环境变量 AMBER_LLM_API_KEY 提供的 key，优先于库里保存的。
	LLMAPIKey string
}

// Summarizer 是摘要的生成方，生产里是 *llm.Client，测试里换成假的。
type Summarizer interface {
	Summarize(ctx context.Context, cfg llm.Config, in llm.Input) (*llm.Result, error)
}

// summaryWorkers 是摘要 worker 的数量。LLM 请求最长 120 秒，单独成池，不占抓取浏览器的名额。
const summaryWorkers = 1

// Runner 持有 worker 池。
type Runner struct {
	st       *store.Store
	capturer snapshot.Capturer
	files    *snapshot.Files
	clock    Clock
	workers  int
	poll     time.Duration
	schedule time.Duration
	minMins  int64

	wake        chan struct{}
	wakeSummary chan struct{}
	summarizer  Summarizer
	llmAPIKey   string

	claimMu sync.Mutex // serializes claim/registration with bookmark deletion
	mu      sync.Mutex
	running map[int64]*runningJob // job id → 运行中的任务
	started bool
	stopped bool

	loginMu     sync.Mutex
	loginStates map[int64]captureLoginState

	ctx    context.Context
	cancel context.CancelCauseFunc
	wg     sync.WaitGroup

	// settingBroken 记录全局间隔当前是否读取失败，只在 scheduleLoop 这一个 goroutine 里读写。
	// 用来只在状态变化时记日志，否则损坏期间每个 tick 都会刷一条错误。
	settingBroken bool
	// summarySettingBroken 记录摘要设置当前是否损坏或读取失败。自动摘要的判断发生在多个快照 worker 里，所以用原子量。
	summarySettingBroken atomic.Bool
}

type runningJob struct {
	done       chan struct{}
	bookmarkID int64
	cancel     context.CancelCauseFunc
}

type captureLoginState struct {
	bookmarkID int64
	state      snapshot.LoginState
}

// New 创建 Runner，不启动。
func New(o Options) *Runner {
	r := &Runner{
		st: o.Store, capturer: o.Capturer, files: o.Files,
		clock: o.Clock, workers: o.Concurrency, poll: o.Poll,
		schedule: o.Schedule, minMins: o.MinIntervalMinutes,
		wake:        make(chan struct{}, 1),
		wakeSummary: make(chan struct{}, 1),
		summarizer:  o.Summarizer,
		llmAPIKey:   o.LLMAPIKey,
		running:     map[int64]*runningJob{},
		loginStates: map[int64]captureLoginState{},
	}
	if r.clock == nil {
		r.clock = realClock{}
	}
	if r.workers < 1 {
		r.workers = 2
	}
	if r.poll <= 0 {
		r.poll = pollInterval
	}
	if r.schedule <= 0 {
		r.schedule = scheduleInterval
	}
	if r.minMins <= 0 {
		r.minMins = DefaultMinIntervalMinutes
	}
	return r
}

// Start 恢复上次遗留的任务并启动 worker。只能调用一次。
func (r *Runner) Start(ctx context.Context) error {
	// 整个 Start 持有 r.mu：并发的第二次调用会等到这次结束，再看到 started。
	// started 在所有可能失败的步骤之后才置位，Start 失败时 Runner 保持未启动，可以重试。
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return errors.New("jobs: Runner 已经启动")
	}

	dirs, err := r.st.SnapshotDirs(ctx)
	if err != nil {
		return err
	}
	ids, err := r.st.BookmarkIDs(ctx)
	if err != nil {
		return err
	}
	r.files.CleanupOrphans(dirs, ids)

	requeued, failed, err := r.st.RecoverRunningJobs(ctx)
	if err != nil {
		return fmt.Errorf("恢复任务: %w", err)
	}
	if requeued > 0 || failed > 0 {
		slog.Info("已恢复未完成的任务", "requeued", requeued, "failed", failed)
	}

	r.started = true
	r.ctx, r.cancel = context.WithCancelCause(context.Background())
	for range r.workers {
		r.wg.Add(1)
		go r.worker(store.JobKindSnapshot, r.wake)
	}
	if r.summarizer != nil {
		for range summaryWorkers {
			r.wg.Add(1)
			go r.worker(store.JobKindSummarize, r.wakeSummary)
		}
	}
	r.wg.Add(1)
	go r.purgeLoop()
	r.wg.Add(1)
	go r.scheduleLoop()
	return nil
}

// Wake 通知 worker 有新任务。入队之后调用。抓取和摘要各有一个通道，一起通知，没有任务的池领不到就回去睡。
func (r *Runner) Wake() {
	for _, c := range []chan struct{}{r.wake, r.wakeSummary} {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// EnqueueExtension 发布任务和登录状态。已经领取任务的 worker 会等到状态写入后再读取。
func (r *Runner) EnqueueExtension(ctx context.Context, bookmarkID int64, state snapshot.LoginState) (*store.Job, error) {
	r.loginMu.Lock()
	defer r.loginMu.Unlock()
	job, err := r.st.EnqueueExtension(ctx, bookmarkID)
	if err != nil {
		return nil, err
	}
	r.loginStates[job.ID] = captureLoginState{bookmarkID: bookmarkID, state: state}
	r.Wake()
	return job, nil
}

// Stop 停止领取新任务，取消运行中的任务（把它们放回队列且不消耗重试次数），等待 worker 退出。
func (r *Runner) Stop(ctx context.Context) error {
	r.mu.Lock()
	if !r.started || r.stopped {
		r.mu.Unlock()
		return nil
	}
	r.stopped = true
	r.mu.Unlock()

	r.cancel(errShutdown)
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DeleteBookmark drains any claimed job before removing its rows and files.
func (r *Runner) DeleteBookmark(ctx context.Context, id int64) error {
	r.claimMu.Lock()
	defer r.claimMu.Unlock()
	r.mu.Lock()
	var pending []chan struct{}
	for _, j := range r.running {
		if j.bookmarkID == id {
			j.cancel(errBookmarkDeleted)
			pending = append(pending, j.done)
		}
	}
	r.mu.Unlock()
	// 等任务退出时要听请求的 ctx：任务卡在不响应取消的步骤上时，客户端断开就该放弃，
	// 不能一直占着 claimMu 挡住其他 worker。放弃时任务已被取消，run 会把它放回队列，书签原样保留，重试删除即可。
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	r.loginMu.Lock()
	err := r.st.DeleteBookmark(ctx, id)
	if err == nil {
		for jobID, entry := range r.loginStates {
			if entry.bookmarkID == id {
				delete(r.loginStates, jobID)
			}
		}
	}
	r.loginMu.Unlock()
	if err != nil {
		return err
	}
	// 数据库行已经删掉，文件清理失败不该让这次删除报错；残留目录由启动时的 CleanupOrphans 清理。
	if err := r.files.RemoveBookmark(id); err != nil {
		slog.Error("清理书签文件失败", "bookmark", id, "error", err)
	}
	return nil
}

// worker 领取 kind 类型的任务并执行。wake 是这个池自己的唤醒通道，另有 poll 间隔兜底。
func (r *Runner) worker(kind string, wake <-chan struct{}) {
	defer r.wg.Done()
	t := time.NewTicker(r.poll)
	defer t.Stop()
	for {
		// 先把能领的任务领完，再睡。
		for r.ctx.Err() == nil {
			r.claimMu.Lock()
			job, err := r.st.ClaimJob(r.ctx, kind)
			if errors.Is(err, store.ErrNotFound) {
				r.claimMu.Unlock()
				break
			}
			if err != nil {
				r.claimMu.Unlock()
				if r.ctx.Err() == nil {
					slog.Error("领取任务失败", "error", err)
				}
				break
			}
			jobCtx, cancel := context.WithCancelCause(r.ctx)
			running := &runningJob{bookmarkID: job.BookmarkID, cancel: cancel, done: make(chan struct{})}
			r.mu.Lock()
			r.running[job.ID] = running
			r.mu.Unlock()
			r.claimMu.Unlock()
			wakeOthers(r, kind)
			r.run(jobCtx, job)
			r.mu.Lock()
			if r.running[job.ID] == running {
				delete(r.running, job.ID)
			}
			close(running.done)
			r.mu.Unlock()
			cancel(nil)
		}
		select {
		case <-r.ctx.Done():
			return
		case <-wake:
		case <-t.C:
		}
	}
}

// wakeOthers 领到任务后唤醒同一个池里的其他 worker，让它们接着领队列里剩下的任务。
func wakeOthers(r *Runner, kind string) {
	c := r.wake
	if kind == store.JobKindSummarize {
		c = r.wakeSummary
	}
	select {
	case c <- struct{}{}:
	default:
	}
}

func (r *Runner) purgeLoop() {
	defer r.wg.Done()
	purge := func() {
		before := r.clock.Now().Add(-purgeAfter).Unix()
		if n, err := r.st.PurgeFinishedJobs(r.ctx, before); err != nil {
			if r.ctx.Err() == nil {
				slog.Error("清理旧任务失败", "error", err)
			}
		} else if n > 0 {
			slog.Info("已清理旧任务", "count", n)
		}
	}
	purge()
	t := time.NewTicker(purgeInterval)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
			purge()
		}
	}
}

// scheduleLoop 定期把到期的书签入队。启动时先检查一次，补上停机期间错过的更新。
func (r *Runner) scheduleLoop() {
	defer r.wg.Done()
	r.scheduleOnce()
	t := time.NewTicker(r.schedule)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
			r.scheduleOnce()
		}
	}
}

// scheduleOnce 查询到期的书签并以 auto 触发入队。已有活跃任务的书签由查询排除，
// 入队本身也是 INSERT OR IGNORE，与手动触发并发时不会产生第二个任务。
func (r *Runner) scheduleOnce() {
	global, err := r.st.SnapshotIntervalMinutes(r.ctx)
	if err != nil {
		if r.ctx.Err() == nil && !r.settingBroken {
			slog.Error("读取全局快照间隔失败，自动更新暂停，直到它被修复", "error", err)
		}
		r.settingBroken = r.ctx.Err() == nil
		return
	}
	if r.settingBroken {
		r.settingBroken = false
		slog.Info("全局快照间隔已恢复，自动更新继续")
	}
	ids, err := r.st.DueBookmarks(r.ctx, global, r.minMins, scheduleBatch)
	if err != nil {
		if r.ctx.Err() == nil {
			slog.Error("查询到期书签失败", "error", err)
		}
		return
	}
	queued := 0
	for _, id := range ids {
		ok, err := r.st.EnqueueAuto(r.ctx, store.JobKindSnapshot, id, nil, store.TriggerAuto)
		if errors.Is(err, store.ErrNotFound) {
			// 查到期之后、入队之前书签被删了，没有什么要做的。
			slog.Debug("到期的书签已被删除，跳过", "bookmark", id)
			continue
		}
		if err != nil {
			if r.ctx.Err() == nil {
				slog.Error("自动入队失败", "bookmark", id, "error", err)
			}
			continue
		}
		if ok {
			queued++
		}
	}
	if queued > 0 {
		slog.Info("已安排自动更新", "count", queued)
		r.Wake()
	}
}

// run 执行一个已领取的任务，并按结果写回状态。
// safeRunSnapshot 把执行过程中的 panic 转成不可重试的错误。
// 解析和转换处理的是不可信页面，一个页面触发 panic 不能带走整个服务，
// 否则重启后任务被重新排队，会反复崩溃。
func (r *Runner) safeRunSnapshot(ctx context.Context, job *store.Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("快照任务 panic", "job", job.ID, "bookmark", job.BookmarkID, "panic", p, "stack", string(debug.Stack()))
			err = &snapshot.Error{Msg: "无法生成页面存档", Err: fmt.Errorf("panic: %v", p)}
		}
	}()
	return r.runSnapshot(ctx, job)
}

func (r *Runner) run(jobCtx context.Context, job *store.Job) {
	var err error
	switch job.Kind {
	case store.JobKindSummarize:
		err = r.safeRunSummarize(jobCtx, job)
	default:
		defer r.cleanCaptureLoginState(job.ID)
		err = r.safeRunSnapshot(jobCtx, job)
	}
	if err == nil {
		return
	}

	// 收尾的数据库写入不能用已取消的 ctx，否则退出时任务会卡在 running。
	fin, finCancel := context.WithTimeout(context.WithoutCancel(r.ctx), 10*time.Second)
	defer finCancel()

	switch cause := context.Cause(jobCtx); {
	case errors.Is(cause, errShutdown), errors.Is(cause, errBookmarkDeleted):
		// 被服务退出打断的执行不是失败：退还这次执行，下次启动继续。
		if e := r.st.RequeueJob(fin, job.ID); e != nil {
			slog.Error("任务放回队列失败", "job", job.ID, "error", e)
		}
	case errors.Is(err, errBookmarkDeleted):
		// 书签已经没了，任务行随外键级联删除，没有什么要写的。
		slog.Info("书签已删除，任务中止", "job", job.ID, "bookmark", job.BookmarkID)
	default:
		r.handleFailure(fin, job, err)
	}
}

// handleFailure 按错误分类决定退避重试还是最终失败。
func (r *Runner) handleFailure(ctx context.Context, job *store.Job, err error) {
	msg, retryable, what := snapshot.UserMessage(err), snapshot.Retryable(err), "快照任务失败"
	if job.Kind == store.JobKindSummarize {
		msg, retryable, what = llm.UserMessage(err), llm.Retryable(err), "摘要任务失败"
	}
	slog.Warn(what, "job", job.ID, "bookmark", job.BookmarkID, "attempt", job.Attempts,
		"retryable", retryable, "error", err)

	if retryable && job.Attempts < job.MaxAttempts {
		idx := min(job.Attempts-1, len(retryBackoff)-1)
		runAt := r.clock.Now().Add(retryBackoff[idx]).Unix()
		if e := r.st.RetryJobAt(ctx, job.ID, runAt, msg); e != nil {
			slog.Error("安排重试失败", "job", job.ID, "error", e)
		}
		return
	}
	// 最终失败。快照任务由 FailJob 写书签的 last_error 和 last_checked_at，防止定时器反复重抓失败的站点；
	// 摘要任务只记在任务上，不影响书签。
	if e := r.st.FailJob(ctx, job.ID, msg); e != nil {
		slog.Error("记录任务失败失败", "job", job.ID, "error", e)
	}
}
