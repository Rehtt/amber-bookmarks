package store

import (
	"context"
	"database/sql"
	"errors"
)

// Session 是登录会话。库里只存 token 的 sha256。
type Session struct {
	TokenHash  string
	CreatedAt  int64
	LastSeenAt int64
	ExpiresAt  int64
	UserAgent  string
}

// CreateSession 保存一个新会话。
func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions(token_hash, created_at, last_seen_at, expires_at, user_agent) VALUES(?, ?, ?, ?, ?)`,
		sess.TokenHash, sess.CreatedAt, sess.LastSeenAt, sess.ExpiresAt, sess.UserAgent)
	return err
}

// GetSession 按 token 哈希查会话，不存在时返回 ErrNotFound。过期判断由调用方负责。
func (s *Store) GetSession(ctx context.Context, tokenHash string) (*Session, error) {
	var sess Session
	var ua sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT token_hash, created_at, last_seen_at, expires_at, user_agent FROM sessions WHERE token_hash = ?`,
		tokenHash).Scan(&sess.TokenHash, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &ua)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sess.UserAgent = ua.String
	return &sess, nil
}

// TouchSession 更新最近访问时间和过期时间（滑动续期）。
func (s *Store) TouchSession(ctx context.Context, tokenHash string, lastSeen, expires int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET last_seen_at = ?, expires_at = ? WHERE token_hash = ?`, lastSeen, expires, tokenHash)
	return err
}

// DeleteSession 删除一个会话，不存在时不报错。
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteExpiredSessions 删除已过期的会话，返回删除数量。
func (s *Store) DeleteExpiredSessions(ctx context.Context, now int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
