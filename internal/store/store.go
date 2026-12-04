// Package store 封装 SQLite 的打开、迁移和全部查询。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 纯 Go 驱动，无 CGO
)

// ErrNotFound 表示按 id 或 key 查不到记录。
var ErrNotFound = errors.New("store: not found")

// 每个 pragma 单独写成一个 _pragma 参数。_txlock=immediate 让写事务一开始就拿写锁，
// 避免先读后写的事务在升级锁时撞上 SQLITE_BUSY。
const dsnQuery = "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)" +
	"&_pragma=synchronous(NORMAL)&_txlock=immediate"

// Store 持有唯一的 *sql.DB。
type Store struct {
	db  *sql.DB
	dir string
	now func() time.Time
}

// Open 在 dataDir 下打开（必要时创建）bookmark.db 并执行迁移。
// 目录权限 0700，数据库文件 0600。-wal 和 -shm 文件沿用主库的权限。
func Open(dataDir string) (*Store, error) {
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录: %w", err)
	}

	dbPath := filepath.Join(dir, "bookmark.db")
	// 先以 0600 创建空文件，否则 SQLite 会按 umask 创建成 0644。
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建数据库文件: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	u := url.URL{Scheme: "file", Path: dbPath, RawQuery: dsnQuery}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("打开数据库: %w", err)
	}

	migs, err := loadMigrations()
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(ctx, db, dir, migs, time.Now()); err != nil {
		db.Close()
		return nil, fmt.Errorf("数据库迁移: %w", err)
	}
	return &Store{db: db, dir: dir, now: time.Now}, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// SetClock 替换时钟，供测试使用。
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Now 返回存储和任务使用的当前时间。
func (s *Store) Now() time.Time { return s.now() }

func (s *Store) unix() int64 { return s.Now().Unix() }
