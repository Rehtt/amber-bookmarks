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
func (s *Store) EnqueueAuto(ctx context.Context, kind string, bookmarkID int64, snapshotID *int64, trigger string) (queued bool, err error) {
	now := s.unix()
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO jobs(kind, bookmark_id, snapshot_id, trigger, status, max_attempts, run_at, created_at)
		VALUES(?, ?, ?, ?, 'queued', ?, ?, ?)`,
		kind, bookmarkID, snapshotID, trigger, DefaultMaxAttempts, now, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// EnqueueManual 入队一个手动任务，总是返回一个活跃任务：
//   - 已有 queued 任务时，把它的 run_at 改为现在、trigger 改为 manual 并返回它，处于退避等待的任务因此会被提前执行；
//   - 已有 running 任务时直接返回它；
//   - 否则新建。
//
// 书签不存在时返回 ErrNotFound。
func (s *Store) EnqueueManual(ctx context.Context, kind string, bookmarkID int64, snapshotID *int64) (*Job, error) {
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
		now, TriggerManual, kind, bookmarkID, snapshotID); err != nil {
		return nil, err
	}
	j, err := scanJob(tx.QueryRowContext(ctx, `
		SELECT `+jobCols+` FROM jobs
		WHERE kind = ? AND bookmark_id = ? AND IFNULL(snapshot_id, 0) = IFNULL(?, 0) AND status IN ('queued','running')`,
		kind, bookmarkID, snapshotID))
	if err == nil {
		return &j, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO jobs(kind, bookmark_id, snapshot_id, trigger, status, max_attempts, run_at, created_at)
		VALUES(?, ?, ?, ?, 'queued', ?, ?, ?)`,
		kind, bookmarkID, snapshotID, TriggerManual, DefaultMaxAttempts, now, now)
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
	return requeued + reset, failed, tx.Commit()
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
	out := map[int64]ActiveJob{}
	if len(bookmarkIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(bookmarkIDs)+1)
	args = append(args, JobKindSnapshot)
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
