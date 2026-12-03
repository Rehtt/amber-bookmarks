package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Summary 是某个快照版本的一条摘要。同一版本可以有多条，每次生成追加一条。
type Summary struct {
	ID         int64  `json:"id"`
	BookmarkID int64  `json:"bookmark_id"`
	SnapshotID int64  `json:"snapshot_id"`
	Model      string `json:"model"`
	Content    string `json:"content"`
	InputChars int    `json:"input_chars"`
	Truncated  bool   `json:"truncated"`
	CreatedAt  int64  `json:"created_at"`
}

// NewSummary 是保存摘要的输入。
type NewSummary struct {
	SnapshotID int64
	Model      string
	Content    string
	InputChars int
	Truncated  bool
}

const summaryCols = `id, bookmark_id, snapshot_id, model, content, input_chars, truncated, created_at`

func scanSummary(r rowScanner) (Summary, error) {
	var s Summary
	var truncated int
	err := r.Scan(&s.ID, &s.BookmarkID, &s.SnapshotID, &s.Model, &s.Content, &s.InputChars, &truncated, &s.CreatedAt)
	s.Truncated = truncated != 0
	return s, err
}

// ListSummaries 返回一个版本的全部摘要，新的在前。没有时返回空切片。
func (s *Store) ListSummaries(ctx context.Context, snapshotID int64) ([]Summary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+summaryCols+` FROM summaries
		WHERE snapshot_id = ? ORDER BY created_at DESC, id DESC`, snapshotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		sum, err := scanSummary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, rows.Err()
}

// LatestSummaryItem 是书签的最新摘要，附带它所属版本的抓取时间。
type LatestSummaryItem struct {
	Summary
	SnapshotCapturedAt int64 `json:"snapshot_captured_at"`
}

// latestSummaryOrder 先按版本新旧，再按摘要新旧：取“最新一个有摘要的快照”的最新摘要。
// 版本的新旧和 LatestSnapshot 一致（captured_at，再按 id）。
const latestSummaryOrder = `sn.captured_at DESC, sn.id DESC, su.created_at DESC, su.id DESC`

// LatestSummary 返回书签最新的一条摘要，没有时返回 ErrNotFound。
func (s *Store) LatestSummary(ctx context.Context, bookmarkID int64) (*LatestSummaryItem, error) {
	var it LatestSummaryItem
	var truncated int
	err := s.db.QueryRowContext(ctx, `
		SELECT su.id, su.bookmark_id, su.snapshot_id, su.model, su.content, su.input_chars, su.truncated, su.created_at, sn.captured_at
		FROM summaries su JOIN snapshots sn ON sn.id = su.snapshot_id
		WHERE su.bookmark_id = ? ORDER BY `+latestSummaryOrder+` LIMIT 1`, bookmarkID).
		Scan(&it.ID, &it.BookmarkID, &it.SnapshotID, &it.Model, &it.Content, &it.InputChars, &truncated, &it.CreatedAt, &it.SnapshotCapturedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	it.Truncated = truncated != 0
	return &it, nil
}

// LatestSummaryContents 返回一批书签各自最新摘要的正文，没有摘要的书签不在结果里。
// 列表页用它显示摘要片段，一条查询，不逐个书签查。
func (s *Store) LatestSummaryContents(ctx context.Context, bookmarkIDs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(bookmarkIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(bookmarkIDs))
	for i, id := range bookmarkIDs {
		args[i] = id
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(bookmarkIDs)), ",")
	rows, err := s.db.QueryContext(ctx, `
		SELECT bookmark_id, content FROM (
			SELECT su.bookmark_id AS bookmark_id, su.content AS content,
				ROW_NUMBER() OVER (PARTITION BY su.bookmark_id ORDER BY `+latestSummaryOrder+`) AS rn
			FROM summaries su JOIN snapshots sn ON sn.id = su.snapshot_id
			WHERE su.bookmark_id IN (`+ph+`)
		) WHERE rn = 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var content string
		if err := rows.Scan(&id, &content); err != nil {
			return nil, err
		}
		out[id] = content
	}
	return out, rows.Err()
}

// CompleteSummary 在一个事务里保存摘要并把运行中的 summarize 任务标为完成（result=created）。
// 任务已被删除（书签或快照被删，外键级联），或已经不是 running 时什么都不写，返回 saved=false，
// 这样不会留下没有任务的孤立摘要。快照不属于任务的书签、任务不是 summarize 时返回 ErrNotFound。
func (s *Store) CompleteSummary(ctx context.Context, jobID int64, in NewSummary) (saved bool, err error) {
	err = s.withRunningAttempt(ctx, jobID, func(tx *sql.Tx, job Job, now int64) error {
		if job.Kind != JobKindSummarize {
			return ErrNotFound
		}
		var sid sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT snapshot_id FROM jobs WHERE id = ?`, jobID).Scan(&sid); err != nil {
			return err
		}
		if !sid.Valid || sid.Int64 != in.SnapshotID {
			return ErrNotFound
		}
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM snapshots WHERE id = ? AND bookmark_id = ?`, in.SnapshotID, job.BookmarkID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		truncated := 0
		if in.Truncated {
			truncated = 1
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO summaries(bookmark_id, snapshot_id, model, content, input_chars, truncated, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?)`, job.BookmarkID, in.SnapshotID, in.Model, in.Content, in.InputChars, truncated, now); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET status='done', result=?, last_error=NULL, finished_at=? WHERE id=?`,
			ResultCreated, now, jobID); err != nil {
			return err
		}
		saved = true
		return nil
	})
	return saved && err == nil, err
}

// LatestJobForSnapshot 返回某个版本最近的一个同类任务（包括已结束的），没有时返回 ErrNotFound。
func (s *Store) LatestJobForSnapshot(ctx context.Context, kind string, snapshotID int64) (*Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs
		WHERE kind = ? AND snapshot_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, kind, snapshotID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}
