package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxTagLength   = 64
	MaxTagsPerItem = 32
)

// ValidationError 表示输入不合法。Msg 可以直接展示给用户。
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// Tag 是一个标签及其关联的书签数。
type Tag struct {
	ID    int64
	Name  string
	Count int
}

// NormalizeTag 去掉首尾空白并校验长度和字符。
func NormalizeTag(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", &ValidationError{"标签不能为空"}
	}
	if utf8.RuneCountInString(name) > MaxTagLength {
		return "", &ValidationError{fmt.Sprintf("标签不能超过 %d 个字符", MaxTagLength)}
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", &ValidationError{"标签不能包含控制字符"}
		}
	}
	return name, nil
}

// NormalizeTags 规范化并按不区分大小写去重，保留首次出现的写法和顺序。
func NormalizeTags(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		name, err := NormalizeTag(raw)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	if len(out) > MaxTagsPerItem {
		return nil, &ValidationError{fmt.Sprintf("每个书签最多 %d 个标签", MaxTagsPerItem)}
	}
	return out, nil
}

// execer 让 setTags 等函数同时适用于 *sql.Tx 和 *sql.DB。
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// setTags 用 tags 替换书签的全部标签。已存在的标签沿用原来的大小写。
// 最后清理不再关联任何书签的标签，所以必须在写入之后执行，不能提前。
func setTags(ctx context.Context, tx execer, bookmarkID int64, tags []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM bookmark_tags WHERE bookmark_id = ?`, bookmarkID); err != nil {
		return err
	}
	if err := addTags(ctx, tx, bookmarkID, tags); err != nil {
		return err
	}
	return deleteOrphanTags(ctx, tx)
}

// addTags 追加标签，保留已有的关联和标签名写法。
func addTags(ctx context.Context, tx execer, bookmarkID int64, tags []string) error {
	for _, name := range tags {
		// tags.name 列是 NOCASE，已有同名标签时 IGNORE。
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO tags(name) VALUES(?)`, name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO bookmark_tags(bookmark_id, tag_id) SELECT ?, id FROM tags WHERE name = ?`,
			bookmarkID, name); err != nil {
			return err
		}
	}
	return nil
}

func deleteOrphanTags(ctx context.Context, tx execer) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE id NOT IN (SELECT tag_id FROM bookmark_tags)`)
	return err
}

// ListTags 返回全部标签及计数，按名字排序。
func (s *Store) ListTags(ctx context.Context) ([]Tag, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.name, COUNT(bt.bookmark_id)
		FROM tags t LEFT JOIN bookmark_tags bt ON bt.tag_id = t.id
		GROUP BY t.id ORDER BY t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []Tag{}
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.ID, &t.Name, &t.Count); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

// RenameTag 重命名标签。新名字与另一个标签同名（不区分大小写）时合并：
// 原标签下的书签并入已有标签，原标签被删除，merged 为 true，返回的是已有标签（保留它的大小写）。
// 只改自己的大小写（go 改成 Go）是普通重命名。
func (s *Store) RenameTag(ctx context.Context, id int64, newName string) (tag Tag, merged bool, err error) {
	newName, err = NormalizeTag(newName)
	if err != nil {
		return Tag{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Tag{}, false, err
	}
	defer tx.Rollback()

	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tags WHERE id = ?`, id).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Tag{}, false, ErrNotFound
		}
		return Tag{}, false, err
	}

	var targetID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM tags WHERE name = ? AND id != ?`, newName, id).Scan(&targetID)
	switch {
	case err == nil:
		merged = true
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO bookmark_tags(bookmark_id, tag_id) SELECT bookmark_id, ? FROM bookmark_tags WHERE tag_id = ?`,
			targetID, id); err != nil {
			return Tag{}, false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE id = ?`, id); err != nil { // 关联行级联删除
			return Tag{}, false, err
		}
	case errors.Is(err, sql.ErrNoRows):
		targetID = id
		if _, err := tx.ExecContext(ctx, `UPDATE tags SET name = ? WHERE id = ?`, newName, id); err != nil {
			return Tag{}, false, err
		}
	default:
		return Tag{}, false, err
	}

	err = tx.QueryRowContext(ctx, `
		SELECT t.id, t.name, (SELECT COUNT(*) FROM bookmark_tags WHERE tag_id = t.id)
		FROM tags t WHERE t.id = ?`, targetID).Scan(&tag.ID, &tag.Name, &tag.Count)
	if err != nil {
		return Tag{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Tag{}, false, err
	}
	return tag, merged, nil
}

// DeleteTag 删除标签，书签上的关联随之级联删除。
func (s *Store) DeleteTag(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM tags WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
