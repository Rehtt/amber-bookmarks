package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// APIToken 是插件令牌的元数据。
type APIToken struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt *int64 `json:"last_used_at"`
}

// CreateAPIToken 保存令牌的 SHA-256。创建时再次确认会话存在，避免已吊销的会话在重置密码后创建令牌。
func (s *Store) CreateAPIToken(ctx context.Context, name, tokenHash, sessionHash string) (APIToken, error) {
	item := APIToken{Name: name, CreatedAt: s.unix()}
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO api_tokens(name, token_hash, created_at)
		SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM sessions WHERE token_hash = ?)
		RETURNING id`, name, tokenHash, item.CreatedAt, sessionHash).Scan(&item.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	return item, err
}

// ListAPITokens 按创建时间倒序列出令牌。
func (s *Store) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, created_at, last_used_at FROM api_tokens ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []APIToken{}
	for rows.Next() {
		var item APIToken
		if err := rows.Scan(&item.ID, &item.Name, &item.CreatedAt, &item.LastUsedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// DeleteAPIToken 按 ID 吊销令牌，不存在时返回 ErrNotFound。
func (s *Store) DeleteAPIToken(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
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

// UseAPIToken 按哈希查找令牌，只在首次使用或距上次记录超过一分钟时写入。
func (s *Store) UseAPIToken(ctx context.Context, tokenHash string, now int64) error {
	var lastUsed sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT last_used_at FROM api_tokens WHERE token_hash = ?`, tokenHash).Scan(&lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	cutoff := now - int64(time.Minute/time.Second)
	if lastUsed.Valid && lastUsed.Int64 >= cutoff {
		return nil
	}
	// 写入时再检查时间，避免并发请求重复更新或覆盖较新的时间。
	_, err = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ?
		WHERE token_hash = ? AND (last_used_at IS NULL OR last_used_at < ?)`, now, tokenHash, cutoff)
	return err
}
