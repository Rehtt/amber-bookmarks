package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

// 快照的触发方式。
const (
	TriggerCreate    = "create"
	TriggerManual    = "manual"
	TriggerAuto      = "auto"
	TriggerExtension = "extension"
)

// ErrBookmarkURLChanged 表示插件抓取后书签的 URL 已改变。
var ErrBookmarkURLChanged = errors.New("store: bookmark URL changed")

// Snapshot 是一个已保存的版本，不含正文（正文用 SnapshotText 单独读取）。
type Snapshot struct {
	ID          int64  `json:"id"`
	BookmarkID  int64  `json:"bookmark_id"`
	CapturedAt  int64  `json:"captured_at"`
	FinalURL    string `json:"final_url"`
	HTTPStatus  int    `json:"http_status"`
	PageTitle   string `json:"page_title"`
	ContentHash string `json:"-"`
	Dir         string `json:"-"` // 相对数据目录，例如 snapshots/12/000...
	HTMLSize    int64  `json:"html_size"`
	HasMHTML    bool   `json:"has_mhtml"`
	Trigger     string `json:"trigger"`
	DurationMS  int64  `json:"duration_ms"`
}

// NewSnapshot 是保存快照的输入。
type NewSnapshot struct {
	BookmarkID  int64
	FinalURL    string
	HTTPStatus  int
	PageTitle   string
	Description string // 页面的 meta description，用来补全书签的空描述
	ContentHash string
	Dir         string
	HTMLSize    int64
	HasMHTML    bool
	Text        string
	Trigger     string
	DurationMS  int64
	// EnqueueSummary 为真时，在保存新版本的同一个事务里入队一个自动摘要任务。
	// 内容未变化（没有新版本）时不入队。调用方在调用前根据“LLM 已配置且自动摘要开启”决定。
	EnqueueSummary bool
}

const snapshotCols = `id, bookmark_id, captured_at, final_url, http_status, page_title, content_hash,
	dir, html_size, has_mhtml, trigger, duration_ms`

func scanSnapshot(r rowScanner) (Snapshot, error) {
	var s Snapshot
	var hasMHTML int
	err := r.Scan(&s.ID, &s.BookmarkID, &s.CapturedAt, &s.FinalURL, &s.HTTPStatus, &s.PageTitle, &s.ContentHash,
		&s.Dir, &s.HTMLSize, &hasMHTML, &s.Trigger, &s.DurationMS)
	s.HasMHTML = hasMHTML != 0
	return s, err
}

func truncateRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// 与 API 对标题、描述的长度限制一致。
const (
	maxBookmarkTitle       = 500
	maxBookmarkDescription = 5000
)

// InsertSnapshot 保存一个新版本，并在同一个事务里更新书签：
// 标题或描述为空时用页面的补全，记录检查时间和快照时间，清空 last_error。
// 书签已被删除时返回 ErrNotFound，调用方应删除已落盘的文件。
func (s *Store) InsertSnapshot(ctx context.Context, in NewSnapshot) (*Snapshot, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM bookmarks WHERE id = ?`, in.BookmarkID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	now := s.unix()
	id, err := insertVersion(ctx, tx, in, now)
	if err != nil {
		return nil, err
	}
	if err = updateAfterCapture(ctx, tx, in, now, true); err != nil {
		return nil, err
	}
	sn, err := scanSnapshot(tx.QueryRowContext(ctx, `SELECT `+snapshotCols+` FROM snapshots WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &sn, nil
}

func insertVersion(ctx context.Context, tx *sql.Tx, in NewSnapshot, now int64) (int64, error) {
	hasMHTML := 0
	if in.HasMHTML {
		hasMHTML = 1
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO snapshots(bookmark_id, captured_at, final_url, http_status, page_title, content_hash,
			dir, html_size, has_mhtml, text, trigger, duration_ms)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.BookmarkID, now, in.FinalURL, in.HTTPStatus, in.PageTitle, in.ContentHash,
		in.Dir, in.HTMLSize, hasMHTML, in.Text, in.Trigger, in.DurationMS)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func updateAfterCapture(ctx context.Context, tx *sql.Tx, in NewSnapshot, now int64, created bool) error {
	title := truncateRunes(in.PageTitle, maxBookmarkTitle)
	desc := truncateRunes(in.Description, maxBookmarkDescription)
	// 只有补全了书签字段时才更新书签的修改时间。
	_, err := tx.ExecContext(ctx, `
		UPDATE bookmarks SET
			updated_at = CASE WHEN (title = '' AND ? != '') OR (description = '' AND ? != '') THEN ? ELSE updated_at END,
			title = CASE WHEN title = '' THEN ? ELSE title END,
			description = CASE WHEN description = '' THEN ? ELSE description END,
			last_checked_at = ?, last_snapshot_at = CASE WHEN ? THEN ? ELSE last_snapshot_at END, last_error = NULL
		WHERE id = ?`,
		title, desc, now, title, desc, now, created, now, in.BookmarkID)
	return err
}

// CompleteSnapshot commits the version, bookmark metadata and job outcome together.
// created is true only after the transaction referencing the staged files commits.
func (s *Store) CompleteSnapshot(ctx context.Context, jobID int64, in NewSnapshot) (created bool, err error) {
	err = s.withRunningAttempt(ctx, jobID, func(tx *sql.Tx, job Job, now int64) error {
		if job.Kind != JobKindSnapshot || job.BookmarkID != in.BookmarkID {
			return ErrNotFound
		}
		versionID, err := saveCapture(ctx, tx, in, now)
		if err != nil {
			return err
		}
		created = versionID != 0
		result := ResultUnchanged
		if created {
			result = ResultCreated
		}
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET status='done', result=?, last_error=NULL, finished_at=? WHERE id=?`, result, now, jobID)
		return err
	})
	return created && err == nil, err
}

// SaveUploadedSnapshot 检查插件抓取时的书签 URL，再保存快照。内容未变化时返回 0。
func (s *Store) SaveUploadedSnapshot(ctx context.Context, bookmarkURL string, in NewSnapshot) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var currentURL string
	err = tx.QueryRowContext(ctx, `SELECT url FROM bookmarks WHERE id = ?`, in.BookmarkID).Scan(&currentURL)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if currentURL != bookmarkURL {
		return 0, ErrBookmarkURLChanged
	}

	in.Trigger = TriggerExtension
	in.HTTPStatus = 0
	id, err := saveCapture(ctx, tx, in, s.unix())
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// saveCapture 与最新版本比较，保存有变化的版本，并更新书签的检查状态。
func saveCapture(ctx context.Context, tx *sql.Tx, in NewSnapshot, now int64) (int64, error) {
	var hash string
	err := tx.QueryRowContext(ctx, `SELECT content_hash FROM snapshots WHERE bookmark_id=? ORDER BY captured_at DESC,id DESC LIMIT 1`, in.BookmarkID).Scan(&hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err == nil && hash == in.ContentHash {
		return 0, updateAfterCapture(ctx, tx, in, now, false)
	}

	id, err := insertVersion(ctx, tx, in, now)
	if err != nil {
		return 0, err
	}
	if in.EnqueueSummary {
		// 版本和自动摘要任务在同一个事务里保存。已有活跃任务时不重复入队。
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO jobs(kind, bookmark_id, snapshot_id, trigger, status, max_attempts, run_at, created_at)
			VALUES(?, ?, ?, ?, 'queued', ?, ?, ?)`,
			JobKindSummarize, in.BookmarkID, id, TriggerAuto, DefaultMaxAttempts, now, now); err != nil {
			return 0, err
		}
	}
	if err := updateAfterCapture(ctx, tx, in, now, true); err != nil {
		return 0, err
	}
	return id, nil
}

// MarkChecked 记录一次成功但内容未变化的检查：更新检查时间并清空 last_error。
func (s *Store) MarkChecked(ctx context.Context, bookmarkID int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE bookmarks SET last_checked_at = ?, last_error = NULL WHERE id = ?`, s.unix(), bookmarkID)
	return err
}

// MarkFailed 记录最终失败：写 last_error 并更新检查时间，防止定时器反复重抓失败的站点。
func (s *Store) MarkFailed(ctx context.Context, bookmarkID int64, msg string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE bookmarks SET last_checked_at = ?, last_error = ? WHERE id = ?`, s.unix(), msg, bookmarkID)
	return err
}

// GetSnapshot 返回一个版本，不存在时返回 ErrNotFound。
func (s *Store) GetSnapshot(ctx context.Context, id int64) (*Snapshot, error) {
	sn, err := scanSnapshot(s.db.QueryRowContext(ctx, `SELECT `+snapshotCols+` FROM snapshots WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sn, nil
}

// LatestSnapshot 返回书签最新的版本，没有时返回 ErrNotFound。
func (s *Store) LatestSnapshot(ctx context.Context, bookmarkID int64) (*Snapshot, error) {
	sn, err := scanSnapshot(s.db.QueryRowContext(ctx, `SELECT `+snapshotCols+` FROM snapshots
		WHERE bookmark_id = ? ORDER BY captured_at DESC, id DESC LIMIT 1`, bookmarkID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sn, nil
}

// ListSnapshots 返回书签的全部版本，最新的在前。书签没有快照时返回空切片。
func (s *Store) ListSnapshots(ctx context.Context, bookmarkID int64) ([]Snapshot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+snapshotCols+` FROM snapshots
		WHERE bookmark_id = ? ORDER BY captured_at DESC, id DESC`, bookmarkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Snapshot{}
	for rows.Next() {
		sn, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

// SnapshotText 返回快照的正文。
func (s *Store) SnapshotText(ctx context.Context, id int64) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT text FROM snapshots WHERE id = ?`, id).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return text, err
}

// snapshotSearchPhrase 将已去掉首尾空白的搜索词作为 FTS5 字面短语。
func snapshotSearchPhrase(q string) string {
	// trigram 至少需要 3 个字符，FTS5 的查询解析器会在 NUL 处截断短语。
	if utf8.RuneCountInString(q) < 3 || strings.ContainsRune(q, 0) {
		return ""
	}
	return `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
}

// SnapshotTextSnippet 是搜索命中的正文片段及其版本信息。
type SnapshotTextSnippet struct {
	Text       string
	SnapshotID int64
	CapturedAt int64
}

// LatestSnapshotTextSnippets 为当前页书签返回各自最新的正文命中片段。
func (s *Store) LatestSnapshotTextSnippets(ctx context.Context, bookmarkIDs []int64, q string) (map[int64]SnapshotTextSnippet, error) {
	phrase := snapshotSearchPhrase(strings.TrimSpace(q))
	if len(bookmarkIDs) == 0 || phrase == "" {
		return nil, nil
	}
	args := make([]any, 1, len(bookmarkIDs)+1)
	args[0] = phrase
	for _, id := range bookmarkIDs {
		args = append(args, id)
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(bookmarkIDs)), ",")
	// 先按抓取时间选中版本，再按 rowid 提取片段，避免加载其他命中版本的正文。
	rows, err := s.db.QueryContext(ctx, `
		WITH ranked AS (
			SELECT s.bookmark_id, s.id, s.captured_at,
				ROW_NUMBER() OVER (PARTITION BY s.bookmark_id ORDER BY s.captured_at DESC, s.id DESC) AS rn
			FROM snapshots_fts JOIN snapshots s ON s.id = snapshots_fts.rowid
			WHERE snapshots_fts MATCH ?1 AND s.bookmark_id IN (`+ph+`)
		)
		SELECT bookmark_id, id, captured_at, snippet(snapshots_fts, 0, '', '', '…', 16)
		FROM ranked CROSS JOIN snapshots_fts
		WHERE rn = 1 AND snapshots_fts.rowid = ranked.id AND snapshots_fts MATCH ?1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]SnapshotTextSnippet)
	for rows.Next() {
		var id int64
		var snippet SnapshotTextSnippet
		if err := rows.Scan(&id, &snippet.SnapshotID, &snippet.CapturedAt, &snippet.Text); err != nil {
			return nil, err
		}
		snippet.Text = strings.Join(strings.Fields(snippet.Text), " ")
		out[id] = snippet
	}
	return out, rows.Err()
}

// DeleteSnapshot 删除一个版本，返回它的目录（相对数据目录），由调用方删除文件。
func (s *Store) DeleteSnapshot(ctx context.Context, id int64) (dir string, err error) {
	err = s.db.QueryRowContext(ctx, `DELETE FROM snapshots WHERE id = ? RETURNING dir`, id).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return dir, err
}

// SnapshotDirs 返回全部快照的目录，启动时用来清理孤儿目录。
func (s *Store) SnapshotDirs(ctx context.Context) ([]string, error) {
	return queryColumn[string](ctx, s.db, `SELECT dir FROM snapshots`)
}

// BookmarkIDs 返回全部书签的 id。
func (s *Store) BookmarkIDs(ctx context.Context) ([]int64, error) {
	return queryColumn[int64](ctx, s.db, `SELECT id FROM bookmarks`)
}

func queryColumn[T any](ctx context.Context, db *sql.DB, query string) ([]T, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
