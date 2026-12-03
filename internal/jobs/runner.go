// Package jobs 实现持久化任务队列的 worker：领取任务、执行、退避重试、重启恢复和优雅退出。
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"bookmark/internal/snapshot"
	"bookmark/internal/store"
)

const (
	pollInterval  = 5 * time.Second
	purgeInterval = 24 * time.Hour
	purgeAfter    = 7 * 24 * time.Hour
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
}

// Runner 持有 worker 池。
type Runner struct {
	st       *store.Store
	capturer snapshot.Capturer
	files    *snapshot.Files
	clock    Clock
	workers  int
	poll     time.Duration

	wake chan struct{}

	claimMu sync.Mutex // serializes claim/registration with bookmark deletion
	mu      sync.Mutex
	running map[int64]*runningJob // job id → 运行中的任务
	started bool
	stopped bool

	ctx    context.Context
	cancel context.CancelCauseFunc
	wg     sync.WaitGroup
}

type runningJob struct {
	done       chan struct{}
	bookmarkID int64
	cancel     context.CancelCauseFunc
}

// New 创建 Runner，不启动。
func New(o Options) *Runner {
	r := &Runner{
		st: o.Store, capturer: o.Capturer, files: o.Files,
		clock: o.Clock, workers: o.Concurrency, poll: o.Poll,
		wake:    make(chan struct{}, 1),
		running: map[int64]*runningJob{},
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
	return r
}

// Start 恢复上次遗留的任务并启动 worker。只能调用一次。
func (r *Runner) Start(ctx context.Context) error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return errors.New("jobs: Runner 已经启动")
	}
	r.started = true
	r.mu.Unlock()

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

	r.ctx, r.cancel = context.WithCancelCause(context.Background())
	for range r.workers {
		r.wg.Add(1)
		go r.worker()
	}
	r.wg.Add(1)
	go r.purgeLoop()
	return nil
}

// Wake 通知 worker 有新任务。入队之后调用。
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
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
	if err := r.st.DeleteBookmark(ctx, id); err != nil {
		return err
	}
	// 数据库行已经删掉，文件清理失败不该让这次删除报错；残留目录由启动时的 CleanupOrphans 清理。
	if err := r.files.RemoveBookmark(id); err != nil {
		slog.Error("清理书签文件失败", "bookmark", id, "error", err)
	}
	return nil
}

func (r *Runner) worker() {
	defer r.wg.Done()
	t := time.NewTicker(r.poll)
	defer t.Stop()
	for {
		// 先把能领的任务领完，再睡。
		for r.ctx.Err() == nil {
			r.claimMu.Lock()
			job, err := r.st.ClaimJob(r.ctx, store.JobKindSnapshot)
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
			r.Wake()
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
		case <-r.wake:
		case <-t.C:
		}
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
	err := r.safeRunSnapshot(jobCtx, job)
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
	msg := snapshot.UserMessage(err)
	slog.Warn("快照任务失败", "job", job.ID, "bookmark", job.BookmarkID, "attempt", job.Attempts,
		"retryable", snapshot.Retryable(err), "error", err)

	if snapshot.Retryable(err) && job.Attempts < job.MaxAttempts {
		idx := min(job.Attempts-1, len(retryBackoff)-1)
		runAt := r.clock.Now().Add(retryBackoff[idx]).Unix()
		if e := r.st.RetryJobAt(ctx, job.ID, runAt, msg); e != nil {
			slog.Error("安排重试失败", "job", job.ID, "error", e)
		}
		return
	}
	// 最终失败：写书签的 last_error 和 last_checked_at，防止定时器反复重抓失败的站点。
	if e := r.st.FailJob(ctx, job.ID, msg); e != nil {
		slog.Error("记录任务失败失败", "job", job.ID, "error", e)
	}
}
