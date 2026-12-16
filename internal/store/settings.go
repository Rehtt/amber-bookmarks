package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"

	"github.com/rehtt/amber-bookmarks/internal/netguard"
)

const (
	keyAdminUsername     = "admin_username"
	keyAdminPasswordHash = "admin_password_hash"

	keySnapshotInterval    = "snapshot_interval_minutes"
	keyBrowserAutoDownload = "browser_auto_download"
	keyProxyURL            = "proxy_url"
)

func (s *Store) BrowserAutoDownload(ctx context.Context) (bool, error) {
	v, _, err := s.GetSetting(ctx, keyBrowserAutoDownload)
	return v == "true", err
}

// DefaultSnapshotIntervalMinutes 是全局默认快照间隔：7 天。
const DefaultSnapshotIntervalMinutes int64 = 10080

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

// ProxySetting 返回可应用的上游代理和供设置页显示的脱敏地址。损坏的值只用于显示。
func (s *Store) ProxySetting(ctx context.Context) (upstream *url.URL, redacted string, err error) {
	raw, _, err := s.GetSetting(ctx, keyProxyURL)
	if err != nil {
		return nil, "", err
	}
	u, err := netguard.ParseUpstream(raw)
	if err != nil {
		slog.Warn("已保存的出站代理无效，忽略该设置", "error", err)
		// 仍可展示能解析出主机的 URL，例如协议不受支持或端口缺失的旧值。
		if parsed, err := url.Parse(strings.TrimSpace(raw)); err == nil && parsed.Host != "" {
			return nil, parsed.Redacted(), nil
		}
		return nil, "", nil
	}
	if u == nil {
		return nil, "", nil
	}
	return u, u.Redacted(), nil
}

// proxyUpdate 校验提交的地址，并在有匹配的用户名时用已保存的密码替换脱敏占位符。
func proxyUpdate(ctx context.Context, tx *sql.Tx, raw string) (*url.URL, error) {
	u, err := netguard.ParseUpstream(raw)
	if err != nil {
		return nil, &ValidationError{Msg: err.Error()}
	}
	if u == nil {
		return nil, nil
	}
	if submitted, _ := u.User.Password(); submitted != "xxxxx" {
		return u, nil
	}
	var saved string
	err = tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, keyProxyURL).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return u, nil
	}
	if err != nil {
		return nil, err
	}
	if previous, err := url.Parse(strings.TrimSpace(saved)); err == nil && previous.User.Username() == u.User.Username() {
		if secret, ok := previous.User.Password(); ok {
			u.User = url.UserPassword(u.User.Username(), secret)
		}
	}
	return u, nil
}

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
// keepSession 为空时删除所有会话和插件令牌，供 passwd 重置密码使用。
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
	if keepSession == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM api_tokens`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SnapshotIntervalMinutes 返回全局默认快照间隔（分钟），0 表示关闭自动更新。没有设置过时返回默认的 7 天。
// 库里的值无法解析时返回错误，不静默回退到默认值，否则损坏的设置会被悄悄掩盖。
func (s *Store) SnapshotIntervalMinutes(ctx context.Context) (int64, error) {
	n, parseErr, err := s.readSnapshotInterval(ctx)
	if err != nil {
		return 0, err
	}
	if parseErr != nil {
		return 0, parseErr
	}
	return n, nil
}

// readSnapshotInterval 只读一次库，把“读库失败”和“值损坏”分开返回：
// err 是读库本身的错误；parseErr 是值无法解析（此时 n 为默认值）。没设置过时 n 为默认值，两个错误都为 nil。
// 只读一次，避免两次读之间状态变化，把有效的值误报成损坏。
func (s *Store) readSnapshotInterval(ctx context.Context) (n int64, parseErr, err error) {
	v, ok, err := s.GetSetting(ctx, keySnapshotInterval)
	if err != nil {
		return 0, nil, err
	}
	if !ok {
		return DefaultSnapshotIntervalMinutes, nil, nil
	}
	n, perr := strconv.ParseInt(v, 10, 64)
	if perr != nil || n < 0 {
		return DefaultSnapshotIntervalMinutes, fmt.Errorf("store: 设置 %s 的值 %q 无效", keySnapshotInterval, v), nil
	}
	return n, nil, nil
}

// SnapshotIntervalSetting 与 SnapshotIntervalMinutes 读同一个设置，区别是库里的值损坏时不报错：
// 返回默认值和 invalid=true，让设置页能展示并覆盖它。调度器不用这个方法，损坏时它仍然报错并暂停。
func (s *Store) SnapshotIntervalSetting(ctx context.Context) (minutes int64, invalid bool, err error) {
	n, parseErr, err := s.readSnapshotInterval(ctx)
	if err != nil {
		return 0, false, err // 读库本身失败，不是值损坏
	}
	return n, parseErr != nil, nil
}

// SetSnapshotIntervalMinutes 保存全局默认快照间隔。取值范围由调用方校验。
func (s *Store) SetSnapshotIntervalMinutes(ctx context.Context, minutes int64) error {
	return s.SetSetting(ctx, keySnapshotInterval, strconv.FormatInt(minutes, 10))
}
