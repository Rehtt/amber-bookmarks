package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	DefaultPageSize = 20
	MaxPageSize     = 100

	SortNewest = "newest"
	SortOldest = "oldest"
	SortTitle  = "title"
)

// Bookmark 是一条书签。可空的时间和文本字段用指针表示。
type Bookmark struct {
	ID                      int64
	URL                     string
	Title                   string
	Description             string
	Tags                    []string
	SnapshotIntervalMinutes *int64 // nil=继承全局，0=关闭自动，>0=覆盖
	LastCheckedAt           *int64
	LastSnapshotAt          *int64
	LastError               *string
	CreatedAt               int64
	UpdatedAt               int64
}

// DuplicateError 表示规范化后的 URL 已有书签。
type DuplicateError struct{ ExistingID int64 }

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("URL 已存在 (书签 %d)", e.ExistingID)
}

// NewBookmark 是创建书签的输入。
type NewBookmark struct {
	SnapshotNow             bool
	URL                     string
	Title                   string
	Description             string
	Tags                    []string
	SnapshotIntervalMinutes *int64
}

// BookmarkUpdate 是部分更新。nil 表示不修改。
// 间隔有三种状态，所以用 SetInterval 区分“不改”和“改成 Interval（nil 表示继承全局）”。
type BookmarkUpdate struct {
	URL         *string
	Title       *string
	Description *string
	Tags        *[]string
	SetInterval bool
	Interval    *int64
}

// ListParams 是列表查询参数。
type ListParams struct {
	Q        string // 匹配标题、URL、描述、标签名，至少 3 个字符时也匹配历史快照正文
	Tag      string // 按标签名精确匹配（不区分大小写）
	Sort     string // newest（默认）/ oldest / title
	Page     int    // 从 1 开始
	PageSize int
}

// ListResult 是分页后的列表。Page 和 PageSize 是修正后实际使用的值。
type ListResult struct {
	Items    []Bookmark
	Total    int
	Page     int
	PageSize int
}

const bookmarkCols = `b.id, b.url, b.title, b.description, b.snapshot_interval_minutes,
	b.last_checked_at, b.last_snapshot_at, b.last_error, b.created_at, b.updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanBookmark(r rowScanner) (Bookmark, error) {
	var b Bookmark
	var interval, checked, snapped sql.NullInt64
	var lastErr sql.NullString
	if err := r.Scan(&b.ID, &b.URL, &b.Title, &b.Description, &interval,
		&checked, &snapped, &lastErr, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return Bookmark{}, err
	}
	b.Tags = []string{}
	b.SnapshotIntervalMinutes = nullInt(interval)
	b.LastCheckedAt = nullInt(checked)
	b.LastSnapshotAt = nullInt(snapped)
	if lastErr.Valid {
		b.LastError = &lastErr.String
	}
	return b, nil
}

func nullInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

// CreateBookmark 创建书签。URL 规范化后已存在时返回 *DuplicateError。
// “是否重复”的检查和插入在同一个事务里（_txlock=immediate 让写事务串行），不会被并发请求插队。
func (s *Store) CreateBookmark(ctx context.Context, in NewBookmark) (*Bookmark, error) {
	display, normalized, err := NormalizeURL(in.URL)
	if err != nil {
		return nil, err
	}
	tags, err := NormalizeTags(in.Tags)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if id, found, err := findByNormalizedURL(ctx, tx, normalized, 0); err != nil {
		return nil, err
	} else if found {
		return nil, &DuplicateError{ExistingID: id}
	}

	id, err := insertBookmark(ctx, tx, in, display, normalized, tags, s.unix())
	if err != nil {
		return nil, err
	}
	if err := deleteOrphanTags(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetBookmark(ctx, id)
}

func insertBookmark(ctx context.Context, tx *sql.Tx, in NewBookmark, display, normalized string, tags []string, now int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO bookmarks(url, normalized_url, title, description, snapshot_interval_minutes, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)`,
		display, normalized, in.Title, in.Description, in.SnapshotIntervalMinutes, now, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := addTags(ctx, tx, id, tags); err != nil {
		return 0, err
	}
	if in.SnapshotNow {
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs(kind, bookmark_id, trigger, status, max_attempts, run_at, created_at)
            VALUES(?, ?, ?, 'queued', ?, ?, ?)`, JobKindSnapshot, id, TriggerCreate, DefaultMaxAttempts, now, now); err != nil {
			return 0, err
		}
	}
	return id, nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// findByNormalizedURL 查找规范化 URL 对应的书签，excludeID 用来在更新时排除自己。
func findByNormalizedURL(ctx context.Context, q queryRower, normalized string, excludeID int64) (id int64, found bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT id FROM bookmarks WHERE normalized_url = ? AND id != ?`,
		normalized, excludeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// GetBookmark 返回一条书签，不存在时返回 ErrNotFound。
func (s *Store) GetBookmark(ctx context.Context, id int64) (*Bookmark, error) {
	return s.getBookmark(ctx, `b.id = ?`, id)
}

// GetBookmarkByNormalizedURL 按规范化后的 URL 返回书签，不存在时返回 ErrNotFound。
func (s *Store) GetBookmarkByNormalizedURL(ctx context.Context, normalized string) (*Bookmark, error) {
	return s.getBookmark(ctx, `b.normalized_url = ?`, normalized)
}

func (s *Store) getBookmark(ctx context.Context, condition string, arg any) (*Bookmark, error) {
	b, err := scanBookmark(s.db.QueryRowContext(ctx, `SELECT `+bookmarkCols+` FROM bookmarks b WHERE `+condition, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	items := []Bookmark{b}
	if err := loadTags(ctx, s.db, items); err != nil {
		return nil, err
	}
	return &items[0], nil
}

// UpdateBookmark 部分更新书签。书签不存在时返回 ErrNotFound，新 URL 与其他书签重复时返回 *DuplicateError。
func (s *Store) UpdateBookmark(ctx context.Context, id int64, u BookmarkUpdate) (*Bookmark, error) {
	sets := []string{"updated_at = ?"}
	args := []any{s.unix()}

	if u.URL != nil {
		display, normalized, err := NormalizeURL(*u.URL)
		if err != nil {
			return nil, err
		}
		sets = append(sets, "url = ?", "normalized_url = ?")
		args = append(args, display, normalized)
	}
	if u.Title != nil {
		sets = append(sets, "title = ?")
		args = append(args, *u.Title)
	}
	if u.Description != nil {
		sets = append(sets, "description = ?")
		args = append(args, *u.Description)
	}
	if u.SetInterval {
		sets = append(sets, "snapshot_interval_minutes = ?")
		args = append(args, u.Interval)
	}
	var tags []string
	if u.Tags != nil {
		var err error
		if tags, err = NormalizeTags(*u.Tags); err != nil {
			return nil, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM bookmarks WHERE id = ?`, id).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if u.URL != nil {
		_, normalized, _ := NormalizeURL(*u.URL) // 上面已经校验过
		if existing, found, err := findByNormalizedURL(ctx, tx, normalized, id); err != nil {
			return nil, err
		} else if found {
			return nil, &DuplicateError{ExistingID: existing}
		}
	}

	args = append(args, id)
	if _, err := tx.ExecContext(ctx, `UPDATE bookmarks SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
		return nil, err
	}
	if u.Tags != nil {
		if err := setTags(ctx, tx, id, tags); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetBookmark(ctx, id)
}

// DeleteBookmark 删除书签。关联的标签行、快照等随外键级联删除，不再被引用的标签一并清理。
func (s *Store) DeleteBookmark(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `DELETE FROM bookmarks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	if err := deleteOrphanTags(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// escapeLike 转义 LIKE 的通配符，配合 ESCAPE '\' 使用。
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ListBookmarks 按条件分页列出书签。
func (s *Store) ListBookmarks(ctx context.Context, p ListParams) (*ListResult, error) {
	if p.Page < 1 {
		p.Page = 1
	}
	if p.PageSize < 1 {
		p.PageSize = DefaultPageSize
	}
	if p.PageSize > MaxPageSize {
		p.PageSize = MaxPageSize
	}

	var conds []string
	var args []any
	if q := strings.TrimSpace(p.Q); q != "" {
		pat := "%" + escapeLike(q) + "%"
		cond := `b.title LIKE ? ESCAPE '\' OR b.url LIKE ? ESCAPE '\' OR b.description LIKE ? ESCAPE '\'
			OR EXISTS (SELECT 1 FROM bookmark_tags bt JOIN tags t ON t.id = bt.tag_id
				WHERE bt.bookmark_id = b.id AND t.name LIKE ? ESCAPE '\')`
		args = append(args, pat, pat, pat, pat)
		if phrase := snapshotSearchPhrase(q); phrase != "" {
			cond += ` OR b.id IN (SELECT s.bookmark_id FROM snapshots_fts JOIN snapshots s ON s.id = snapshots_fts.rowid
				WHERE snapshots_fts MATCH ?)`
			args = append(args, phrase)
		}
		conds = append(conds, "("+cond+")")
	}
	if tag := strings.TrimSpace(p.Tag); tag != "" {
		// tags.name 列是 NOCASE，等号比较不区分大小写。
		conds = append(conds, `EXISTS (SELECT 1 FROM bookmark_tags bt JOIN tags t ON t.id = bt.tag_id
			WHERE bt.bookmark_id = b.id AND t.name = ?)`)
		args = append(args, tag)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var order string
	switch p.Sort {
	case SortOldest:
		order = "b.created_at ASC, b.id ASC"
	case SortTitle:
		order = "COALESCE(NULLIF(b.title, ''), b.url) COLLATE NOCASE ASC, b.id ASC"
	default:
		order = "b.created_at DESC, b.id DESC"
	}

	res := &ListResult{Page: p.Page, PageSize: p.PageSize, Items: []Bookmark{}}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bookmarks b`+where, args...).Scan(&res.Total); err != nil {
		return nil, err
	}

	pageArgs := append(append([]any{}, args...), p.PageSize, (p.Page-1)*p.PageSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+bookmarkCols+` FROM bookmarks b`+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanBookmark(rows)
		if err != nil {
			return nil, err
		}
		res.Items = append(res.Items, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	if err := loadTags(ctx, s.db, res.Items); err != nil {
		return nil, err
	}
	return res, nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadTags 用一条 IN 查询给一批书签填上标签，避免逐条查询。
func loadTags(ctx context.Context, q queryer, items []Bookmark) error {
	if len(items) == 0 {
		return nil
	}
	idx := make(map[int64]int, len(items))
	args := make([]any, len(items))
	for i := range items {
		idx[items[i].ID] = i
		args[i] = items[i].ID
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(items)), ",")
	rows, err := q.QueryContext(ctx, `
		SELECT bt.bookmark_id, t.name FROM bookmark_tags bt JOIN tags t ON t.id = bt.tag_id
		WHERE bt.bookmark_id IN (`+ph+`) ORDER BY t.name`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bid int64
		var name string
		if err := rows.Scan(&bid, &name); err != nil {
			return err
		}
		i := idx[bid]
		items[i].Tags = append(items[i].Tags, name)
	}
	return rows.Err()
}
