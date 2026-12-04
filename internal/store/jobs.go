package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// 任务类型和状态。
const (
	JobKindSnapshot  = "snapshot"
	JobKindSummarize = "summarize"

	JobQueued  = "queued"
	JobRunning = "running"
	JobDone    = "done"
	JobFailed  = "failed"
)

// 任务的执行结果（jobs.result）。
const (
	ResultCreated   = "created"
	ResultUnchanged = "unchanged"
)

// ErrJobNotFailed 表示只有失败的任务才能重试。
var ErrJobNotFailed = errors.New("store: 任务不是失败状态")

// ErrCaptureRunning 表示附带 Cookie 的请求遇到了运行中的快照任务。
var ErrCaptureRunning = errors.New("store: 快照任务正在运行")

// DefaultMaxAttempts 是 1 次执行加 3 次重试。
const DefaultMaxAttempts = 4

// Job 是队列里的一个任务。
type Job struct {
	CaptureURL  string  `json:"-"`
	ID          int64   `json:"id"`
	Kind        string  `json:"kind"`
	BookmarkID  int64   `json:"bookmark_id"`
	SnapshotID  *int64  `json:"snapshot_id"`
	Trigger     string  `json:"trigger"`
	Status      string  `json:"status"`
	Result      *string `json:"result"`
	Attempts    int     `json:"attempts"`
	MaxAttempts int     `json:"max_attempts"`
	RunAt       int64   `json:"run_at"`
	StartedAt   *int64  `json:"started_at"`
	FinishedAt  *int64  `json:"finished_at"`
	LastError   *string `json:"last_error"`
	CreatedAt   int64   `json:"created_at"`
}

const jobCols = `id, kind, bookmark_id, snapshot_id, trigger, status, result, attempts, max_attempts,
	run_at, started_at, finished_at, last_error, created_at, COALESCE(capture_url, '')`

func scanJob(r rowScanner) (Job, error) {
	var j Job
	var snap, started, finished sql.NullInt64
	var result, lastErr sql.NullString
	if err := r.Scan(&j.ID, &j.Kind, &j.BookmarkID, &snap, &j.Trigger, &j.Status, &result, &j.Attempts,
		&j.MaxAttempts, &j.RunAt, &started, &finished, &lastErr, &j.CreatedAt, &j.CaptureURL); err != nil {
		return Job{}, err
	}
	j.SnapshotID = nullInt(snap)
	j.StartedAt = nullInt(started)
	j.FinishedAt = nullInt(finished)
	if result.Valid {
		j.Result = &result.String
	}
	if lastErr.Valid {
		j.LastError = &lastErr.String
	}
	return j, nil
}

// EnqueueAuto 入队一个自动任务（定时器、新快照后的自动摘要）。同类活跃任务已存在时什么都不做，返回 queued=false。
// 书签不存在（例如调度器查到期之后、入队之前被删除）时返回 ErrNotFound。
func (s *Store) EnqueueAuto(ctx context.Context, kind string, bookmarkID int64, snapshotID *int64, trigger string) (queued bool, err error) {
	now := s.unix()
	// 用 INSERT ... SELECT：书签不存在时插入 0 行而不是触发外键错误。插入 0 行有两种可能（已有活跃任务，或书签没了），再查一次区分。
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO jobs(kind, bookmark_id, snapshot_id, trigger, status, max_attempts, run_at, created_at)
		SELECT ?, b.id, ?, ?, 'queued', ?, ?, ?  FROM bookmarks b WHERE b.id = ?`,
		kind, snapshotID, trigger, DefaultMaxAttempts, now, now, bookmarkID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	var one int
	switch err := s.db.QueryRowContext(ctx, `SELECT 1 FROM bookmarks WHERE id = ?`, bookmarkID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return false, ErrNotFound
	case err != nil:
		return false, err
	}
	return false, nil
}

// EnqueueManual 入队一个手动任务，总是返回一个活跃任务：
//   - 已有 queued 任务时，把它的 run_at 改为现在、trigger 改为 manual 并返回它，处于退避等待的任务因此会被提前执行；
//   - 已有 running 任务时直接返回它；
//   - 否则新建。
//
// 书签不存在时返回 ErrNotFound。
func (s *Store) EnqueueManual(ctx context.Context, kind string, bookmarkID int64, snapshotID *int64) (*Job, error) {
	return s.enqueueManual(ctx, kind, bookmarkID, snapshotID, TriggerManual)
}

// EnqueueExtension 提前执行已有排队任务，或新建插件触发的快照任务。
func (s *Store) EnqueueExtension(ctx context.Context, bookmarkID int64) (*Job, error) {
	return s.enqueueManual(ctx, JobKindSnapshot, bookmarkID, nil, TriggerExtension)
}

func (s *Store) enqueueManual(ctx context.Context, kind string, bookmarkID int64, snapshotID *int64, trigger string) (*Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM bookmarks WHERE id = ?`, bookmarkID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	now := s.unix()
	// 唯一索引对 snapshot_id 用 IFNULL(...,0)，这里的匹配条件与它保持一致。
	if _, err := tx.ExecContext(ctx, `
		UPDATE jobs SET run_at = ?, trigger = ?
		WHERE kind = ? AND bookmark_id = ? AND IFNULL(snapshot_id, 0) = IFNULL(?, 0) AND status = 'queued'`,
		now, trigger, kind, bookmarkID, snapshotID); err != nil {
		return nil, err
	}
	j, err := scanJob(tx.QueryRowContext(ctx, `
		SELECT `+jobCols+` FROM jobs
		WHERE kind = ? AND bookmark_id = ? AND IFNULL(snapshot_id, 0) = IFNULL(?, 0) AND status IN ('queued','running')`,
		kind, bookmarkID, snapshotID))
	if err == nil {
		if trigger == TriggerExtension && j.Status == JobRunning {
			return nil, ErrCaptureRunning
		}
		return &j, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO jobs(kind, bookmark_id, snapshot_id, trigger, status, max_attempts, run_at, created_at)
		VALUES(?, ?, ?, ?, 'queued', ?, ?, ?)`,
		kind, bookmarkID, snapshotID, trigger, DefaultMaxAttempts, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	j, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return &j, tx.Commit()
}

// ClaimJob 领取一个到期的 queued 任务，没有时返回 ErrNotFound。
// 领取是一条语句：状态改为 running，attempts 加 1。
func (s *Store) ClaimJob(ctx context.Context, kind string) (*Job, error) {
	now := s.unix()
	j, err := scanJob(s.db.QueryRowContext(ctx, `
		UPDATE jobs SET status = 'running', started_at = ?, attempts = attempts + 1,
        capture_url = CASE WHEN kind = 'snapshot' THEN (SELECT url FROM bookmarks WHERE bookmarks.id = jobs.bookmark_id) END
		WHERE id = (SELECT id FROM jobs WHERE status = 'queued' AND kind = ? AND run_at <= ? ORDER BY run_at, id LIMIT 1)
		RETURNING `+jobCols, now, kind, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// FinishJob 把任务标为 done，result 是 created、unchanged 之类的结果。
func (s *Store) FinishJob(ctx context.Context, id int64, result string) error {
	return s.withRunningAttempt(ctx, id, func(tx *sql.Tx, _ Job, now int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status='done', result=?, last_error=NULL, finished_at=? WHERE id=?`, result, now, id)
		return err
	})
}

// withRunningAttempt checks the running job and its URL under the same write lock
// as the outcome. An edit refunds all attempts and makes this job runnable again.
func (s *Store) withRunningAttempt(ctx context.Context, id int64, apply func(*sql.Tx, Job, int64) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var job Job
	var stale bool
	err = tx.QueryRowContext(ctx, `SELECT b.id, j.kind, j.kind='snapshot' AND j.capture_url IS NOT NULL AND j.capture_url != b.url
 FROM jobs j JOIN bookmarks b ON b.id=j.bookmark_id
 WHERE j.id=? AND j.status='running'`, id).Scan(&job.BookmarkID, &job.Kind, &stale)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // deleted or already finalized
	}
	if err != nil {
		return err
	}
	now := s.unix()
	if stale {
		_, err = tx.ExecContext(ctx, resetSnapshotAttempt+` WHERE id=?`, now, id)
	} else {
		err = apply(tx, job, now)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

const resetSnapshotAttempt = `UPDATE jobs SET status='queued', attempts=0, run_at=?, started_at=NULL,
 finished_at=NULL, result=NULL, last_error=NULL, capture_url=NULL`

func (s *Store) FailJob(ctx context.Context, id int64, msg string) error {
	return s.withRunningAttempt(ctx, id, func(tx *sql.Tx, job Job, now int64) error {
		if job.Kind == JobKindSnapshot {
			if _, err := tx.ExecContext(ctx, `UPDATE bookmarks SET last_checked_at=?, last_error=? WHERE id=?`, now, msg, job.BookmarkID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status='failed', result=NULL, last_error=?, finished_at=? WHERE id=?`, msg, now, id)
		return err
	})
}

func (s *Store) RetryJobAt(ctx context.Context, id int64, runAt int64, msg string) error {
	return s.withRunningAttempt(ctx, id, func(tx *sql.Tx, _ Job, now int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status='queued',run_at=?,last_error=?,started_at=NULL WHERE id=?`, runAt, msg, id)
		return err
	})
}

// RequeueJob 把运行中的任务放回队列并退还这次执行（attempts 减 1），用于优雅退出：
// 被中断的执行不是失败，不应消耗重试次数。立即可再执行。
func (s *Store) RequeueJob(ctx context.Context, id int64) error {
	return s.withRunningAttempt(ctx, id, func(tx *sql.Tx, _ Job, now int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status='queued', run_at=?, attempts=MAX(attempts-1,0), started_at=NULL WHERE id=?`, now, id)
		return err
	})
}

// RecoverRunningJobs 在启动时处理上次退出时遗留的 running 任务：
// 已用完次数的标为 failed，这样每次都把进程拖垮（例如 OOM）的页面不会被无限次恢复；其余放回队列。
// 插件快照任务立即交给 worker 检查内存里的 Cookie，包括尚未到期的排队任务。
func (s *Store) RecoverRunningJobs(ctx context.Context) (requeued, failed int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	now := s.unix()
	stale, err := tx.ExecContext(ctx, resetSnapshotAttempt+` WHERE kind='snapshot' AND status='running'
 AND capture_url != (SELECT url FROM bookmarks WHERE id=jobs.bookmark_id)`, now)
	if err != nil {
		return 0, 0, err
	}
	reset, err := stale.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	extension, err := tx.ExecContext(ctx, `UPDATE jobs SET status='queued', run_at=?, started_at=NULL,
		attempts=CASE WHEN status='running' THEN MAX(attempts-1,0) ELSE attempts END
		WHERE kind='snapshot' AND trigger=? AND (status='running' OR (status='queued' AND run_at>?))`, now, TriggerExtension, now)
	if err != nil {
		return 0, 0, err
	}
	extensionReady, err := extension.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	const interrupted = "服务中断时任务仍在执行，且已用完重试次数"
	if _, err = tx.ExecContext(ctx, `UPDATE bookmarks SET last_checked_at=?, last_error=?
    FROM jobs WHERE jobs.bookmark_id=bookmarks.id AND kind='snapshot' AND status='running' AND attempts>=max_attempts`, now, interrupted); err != nil {
		return 0, 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET status='failed', finished_at=?, last_error=?
    WHERE status='running' AND attempts>=max_attempts`, now, interrupted)
	if err != nil {
		return 0, 0, err
	}
	if failed, err = res.RowsAffected(); err != nil {
		return 0, 0, err
	}
	res, err = tx.ExecContext(ctx, `
		UPDATE jobs SET status = 'queued', run_at = ?, started_at = NULL WHERE status = 'running'`, now)
	if err != nil {
		return 0, 0, err
	}
	if requeued, err = res.RowsAffected(); err != nil {
		return 0, 0, err
	}
	return requeued + reset + extensionReady, failed, tx.Commit()
}

// PurgeFinishedJobs 删除 before（Unix 秒）之前结束的 done 和 failed 任务。
func (s *Store) PurgeFinishedJobs(ctx context.Context, before int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM jobs WHERE status IN ('done','failed') AND finished_at < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetJob 返回一个任务，不存在时返回 ErrNotFound。
func (s *Store) GetJob(ctx context.Context, id int64) (*Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// LatestJob 返回书签最近的一个同类任务（包括已结束的），没有时返回 ErrNotFound。
// 前端靠它显示进行中、"内容未变化"或最终失败的原因。
func (s *Store) LatestJob(ctx context.Context, kind string, bookmarkID int64) (*Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs
		WHERE kind = ? AND bookmark_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, kind, bookmarkID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// ActiveJob 是书签进行中的 snapshot 任务的状态和计划执行时间。
type ActiveJob struct {
	Status string
	RunAt  int64
}

// ActiveJobs 返回一批书签各自进行中的 snapshot 任务（queued 或 running）。没有活跃任务的书签不在结果里。
// 用一条 IN 查询，列表页不需要逐条查。
func (s *Store) ActiveJobs(ctx context.Context, bookmarkIDs []int64) (map[int64]ActiveJob, error) {
	return s.ActiveJobsOfKind(ctx, JobKindSnapshot, bookmarkIDs)
}

// ActiveJobsOfKind 返回一批书签各自进行中的 kind 类型任务。同一书签有多个时（summarize 按版本各有一个）
// 取运行中的，否则取计划执行最早的。
func (s *Store) ActiveJobsOfKind(ctx context.Context, kind string, bookmarkIDs []int64) (map[int64]ActiveJob, error) {
	out := map[int64]ActiveJob{}
	if len(bookmarkIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(bookmarkIDs)+1)
	args = append(args, kind)
	for _, id := range bookmarkIDs {
		args = append(args, id)
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(bookmarkIDs)), ",")
	rows, err := s.db.QueryContext(ctx, `
		SELECT bookmark_id, status, run_at FROM jobs
		WHERE kind = ? AND status IN ('queued','running') AND bookmark_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var j ActiveJob
		if err := rows.Scan(&id, &j.Status, &j.RunAt); err != nil {
			return nil, err
		}
		if prev, ok := out[id]; ok && (prev.Status == JobRunning || (j.Status != JobRunning && prev.RunAt <= j.RunAt)) {
			continue
		}
		out[id] = j
	}
	return out, rows.Err()
}

// LatestSnapshotIDs 返回一批书签各自最新快照的 id，没有快照的书签不在结果里。
func (s *Store) LatestSnapshotIDs(ctx context.Context, bookmarkIDs []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(bookmarkIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(bookmarkIDs))
	for i, id := range bookmarkIDs {
		args[i] = id
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(bookmarkIDs)), ",")
	rows, err := s.db.QueryContext(ctx, `
		SELECT bookmark_id, id FROM (
			SELECT bookmark_id, id,
				ROW_NUMBER() OVER (PARTITION BY bookmark_id ORDER BY captured_at DESC, id DESC) AS rn
			FROM snapshots WHERE bookmark_id IN (`+ph+`)
		) WHERE rn = 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bid, sid int64
		if err := rows.Scan(&bid, &sid); err != nil {
			return nil, err
		}
		out[bid] = sid
	}
	return out, rows.Err()
}

// DueBookmarks 返回已到自动更新时间的书签 id，最早到期的在前，最多 limit 个。
//
// 不存 next_snapshot_at：到期时间由 last_checked_at（没有时用 created_at）加上有效间隔算出，
// 修改全局间隔后不需要批量重算。书签自己的间隔为 NULL 时继承 global，有效间隔为 0 表示关闭。
// 有效间隔不会小于 minInterval：开发模式存下的 1 分钟间隔换到正式环境，按下限执行。
// 已有排队或运行中的 snapshot 任务的书签被排除，否则它们会占满 limit，其他到期书签永远轮不到。
func (s *Store) DueBookmarks(ctx context.Context, global, minInterval int64, limit int) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH eff AS (
			SELECT b.id AS id,
				COALESCE(b.last_checked_at, b.created_at) AS base,
				COALESCE(b.snapshot_interval_minutes, ?1) AS minutes
			FROM bookmarks b
		)
		SELECT id FROM eff
		WHERE minutes > 0
		  AND base + MAX(minutes, ?2) * 60 <= ?3
		  AND NOT EXISTS (SELECT 1 FROM jobs j
		                  WHERE j.bookmark_id = eff.id AND j.kind = ?4 AND j.status IN ('queued','running'))
		ORDER BY base + MAX(minutes, ?2) * 60, id
		LIMIT ?5`, global, minInterval, s.unix(), JobKindSnapshot, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// JobFilter 是 ListJobs 的筛选条件。零值表示不筛选。
type JobFilter struct {
	Status     string
	BookmarkID int64
	Limit      int
}

// JobListItem 是任务列表里的一项，附带书签的标题和 URL。
type JobListItem struct {
	Job
	BookmarkTitle string `json:"bookmark_title"`
	BookmarkURL   string `json:"bookmark_url"`
}

// ListJobs 返回最近的任务，新的在前。Limit 小于 1 时按 50 处理。
func (s *Store) ListJobs(ctx context.Context, f JobFilter) ([]JobListItem, error) {
	limit := f.Limit
	if limit < 1 {
		limit = 50
	}
	q := `SELECT ` + qualifiedJobCols + `, b.title, b.url
		FROM jobs j JOIN bookmarks b ON b.id = j.bookmark_id WHERE 1=1`
	var args []any
	if f.Status != "" {
		q += ` AND j.status = ?`
		args = append(args, f.Status)
	}
	if f.BookmarkID > 0 {
		q += ` AND j.bookmark_id = ?`
		args = append(args, f.BookmarkID)
	}
	q += ` ORDER BY j.created_at DESC, j.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []JobListItem{}
	for rows.Next() {
		var it JobListItem
		it.Job, err = scanJob(&jobWithBookmark{rows: rows, extra: []any{&it.BookmarkTitle, &it.BookmarkURL}})
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// qualifiedJobCols 是 jobCols 加上表别名 j，用于和 bookmarks 联表。
const qualifiedJobCols = `j.id, j.kind, j.bookmark_id, j.snapshot_id, j.trigger, j.status, j.result, j.attempts, j.max_attempts,
	j.run_at, j.started_at, j.finished_at, j.last_error, j.created_at, COALESCE(j.capture_url, '')`

// jobWithBookmark 让 scanJob 在任务列之后继续读取联表带出的额外列。
type jobWithBookmark struct {
	rows  *sql.Rows
	extra []any
}

func (j *jobWithBookmark) Scan(dest ...any) error {
	return j.rows.Scan(append(dest, j.extra...)...)
}

// RetryJob 为失败的任务新建一个同类任务，或在该书签已有活跃任务时返回它，失败任务本身不改动。
// 任务不存在返回 ErrNotFound，任务不是失败状态返回 ErrJobNotFailed。
func (s *Store) RetryJob(ctx context.Context, id int64) (*Job, error) {
	j, err := s.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if j.Status != JobFailed {
		return nil, ErrJobNotFailed
	}
	return s.EnqueueManual(ctx, j.Kind, j.BookmarkID, j.SnapshotID)
}
