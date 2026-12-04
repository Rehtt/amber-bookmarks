package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// AllBookmarks 返回完整的书签和标签，按创建时间和 ID 升序排列。
func (s *Store) AllBookmarks(ctx context.Context) ([]Bookmark, error) {
	// 在同一个读事务中读取书签和标签，避免导出途中读到不同版本的数据。
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT `+bookmarkCols+` FROM bookmarks b ORDER BY b.created_at, b.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []Bookmark{}
	for rows.Next() {
		item, err := scanBookmark(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for batch := range slices.Chunk(items, 500) {
		if err := loadTags(ctx, tx, batch); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

type ImportError struct {
	URL    string `json:"url"`
	Reason string `json:"reason"`
}

type ImportResult struct {
	Created int           `json:"created"`
	Merged  int           `json:"merged"`
	Skipped int           `json:"skipped"`
	Errors  []ImportError `json:"errors"`
}

// ImportBookmarks 批量新建书签，重复条目只追加标签。每项的 SnapshotNow 决定是否为新书签入队。
func (s *Store) ImportBookmarks(ctx context.Context, items []NewBookmark) (ImportResult, error) {
	result := ImportResult{Errors: []ImportError{}}
	if len(items) == 0 {
		return result, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ImportResult{}, err
	}
	defer tx.Rollback()

	now := s.unix()
	for _, item := range items {
		display, normalized, err := NormalizeURL(item.URL)
		if err != nil {
			result.Skipped++
			if len(result.Errors) < 20 {
				result.Errors = append(result.Errors, ImportError{URL: truncateRunes(item.URL, 200), Reason: err.Error()})
			}
			continue
		}

		id, found, err := findByNormalizedURL(ctx, tx, normalized, 0)
		if err != nil {
			return ImportResult{}, err
		}
		if found {
			if len(item.Tags) > 0 {
				existing := []Bookmark{{ID: id}}
				if err := loadTags(ctx, tx, existing); err != nil {
					return ImportResult{}, err
				}
				if err := addTags(ctx, tx, id, importTags(existing[0].Tags, item.Tags)); err != nil {
					return ImportResult{}, err
				}
			}
			result.Merged++
			continue
		}

		item.Title = truncateRunes(item.Title, maxBookmarkTitle)
		item.Description = truncateRunes(item.Description, maxBookmarkDescription)
		if _, err := insertBookmark(ctx, tx, item, display, normalized, importTags(nil, item.Tags), now); err != nil {
			return ImportResult{}, err
		}
		result.Created++
	}
	if err := tx.Commit(); err != nil {
		return ImportResult{}, err
	}
	return result, nil
}

// importTags 返回能追加的标签，保留输入顺序，并给已有标签留出位置。
func importTags(existing, incoming []string) []string {
	seen := make(map[string]struct{}, MaxTagsPerItem)
	for _, name := range existing {
		seen[strings.ToLower(name)] = struct{}{}
	}
	var added []string
	for _, raw := range incoming {
		if len(existing)+len(added) >= MaxTagsPerItem {
			break
		}
		name, err := NormalizeTag(raw)
		if err != nil {
			continue
		}
		key := strings.ToLower(name)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		added = append(added, name)
	}
	return added
}
