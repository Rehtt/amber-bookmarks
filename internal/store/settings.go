package store

import (
	"context"
	"database/sql"
	"errors"
)

const (
	keyAdminUsername     = "admin_username"
	keyAdminPasswordHash = "admin_password_hash"
)

// ErrAlreadySetup 表示管理员已经设置过，不能再通过 setup 流程覆盖。
var ErrAlreadySetup = errors.New("store: 管理员已设置")

// AdminCredentials 是管理员的用户名和密码哈希。
type AdminCredentials struct {
	Username     string
	PasswordHash string
}

// GetSetting 读取一个设置项。
func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// SetSetting 写入一个设置项。
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, upsertSetting, key, value, s.unix())
	return err
}

const upsertSetting = `INSERT INTO settings(key, value, updated_at) VALUES(?, ?, ?)
	ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`

// AdminCredentials 返回管理员凭据。还没有设置过密码时 found 为 false。
func (s *Store) AdminCredentials(ctx context.Context) (creds AdminCredentials, found bool, err error) {
	hash, ok, err := s.GetSetting(ctx, keyAdminPasswordHash)
	if err != nil || !ok {
		return AdminCredentials{}, false, err
	}
	username, _, err := s.GetSetting(ctx, keyAdminUsername)
	if err != nil {
		return AdminCredentials{}, false, err
	}
	return AdminCredentials{Username: username, PasswordHash: hash}, true, nil
}

// SetupAdmin 完成首次设置。“还没有密码哈希”的检查和写入在同一个事务里，
// 并发提交时只有一个能成功，其余返回 ErrAlreadySetup。
func (s *Store) SetupAdmin(ctx context.Context, username, passwordHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM settings WHERE key = ?`, keyAdminPasswordHash).Scan(&one)
	if err == nil {
		return ErrAlreadySetup
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	now := s.unix()
	if _, err := tx.ExecContext(ctx, upsertSetting, keyAdminUsername, username, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, upsertSetting, keyAdminPasswordHash, passwordHash, now); err != nil {
		return err
	}
	return tx.Commit()
}

// SetAdminCredentials 写入用户名和密码哈希，并删除除 keepSession 之外的全部会话。
// keepSession 为空时删除所有会话。
func (s *Store) SetAdminCredentials(ctx context.Context, username, passwordHash, keepSession string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := s.unix()
	if _, err := tx.ExecContext(ctx, upsertSetting, keyAdminUsername, username, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, upsertSetting, keyAdminPasswordHash, passwordHash, now); err != nil {
		return err
	}
	// 会话 token_hash 恒为 64 位十六进制，不会等于空串。
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash != ?`, keepSession); err != nil {
		return err
	}
	return tx.Commit()
}
