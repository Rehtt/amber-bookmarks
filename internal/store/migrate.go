package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

type migration struct {
	Version int
	Name    string
	SQL     string
}

// loadMigrations 读取 migrations/NNNN_*.sql，要求版本号从 1 开始连续。
func loadMigrations() ([]migration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var migs []migration
	for _, e := range entries {
		name := e.Name()
		prefix, _, ok := strings.Cut(name, "_")
		if !ok {
			return nil, fmt.Errorf("迁移文件名需要 NNNN_ 前缀: %s", name)
		}
		v, err := strconv.Atoi(prefix)
		if err != nil || v < 1 {
			return nil, fmt.Errorf("迁移文件名需要 NNNN_ 前缀: %s", name)
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		migs = append(migs, migration{Version: v, Name: name, SQL: string(body)})
	}
	sort.Slice(migs, func(i, j int) bool { return migs[i].Version < migs[j].Version })
	for i, m := range migs {
		if m.Version != i+1 {
			return nil, fmt.Errorf("迁移版本不连续: 期望 %d，实际 %d (%s)", i+1, m.Version, m.Name)
		}
	}
	return migs, nil
}

// migrate 按序执行尚未应用的迁移，版本号记在 PRAGMA user_version。
// 库已有数据（user_version > 0）且有待执行迁移时，先 VACUUM INTO 备份。
// 不用“库文件是否存在”判断，因为打开连接时文件就已经被创建。
func migrate(ctx context.Context, db *sql.DB, dataDir string, migs []migration, now time.Time) error {
	var cur int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&cur); err != nil {
		return err
	}
	latest := 0
	if len(migs) > 0 {
		latest = migs[len(migs)-1].Version
	}
	if cur > latest {
		return fmt.Errorf("数据库版本 %d 高于程序支持的版本 %d，请使用更新的程序", cur, latest)
	}
	if cur == latest {
		return nil
	}

	if cur > 0 {
		if err := backup(ctx, db, dataDir, cur, now); err != nil {
			return fmt.Errorf("迁移前备份: %w", err)
		}
	}
	for _, m := range migs {
		if m.Version <= cur {
			continue
		}
		if err := apply(ctx, db, m); err != nil {
			return fmt.Errorf("执行 %s: %w", m.Name, err)
		}
	}
	return nil
}

func apply(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return err
	}
	// PRAGMA 不能用参数绑定，版本号是我们自己解析出的整数。
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.Version)); err != nil {
		return err
	}
	return tx.Commit()
}

func backup(ctx context.Context, db *sql.DB, dataDir string, version int, now time.Time) error {
	dir := filepath.Join(dataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("pre-v%d-%d.db", version, now.Unix()))
	quoted := strings.ReplaceAll(path, "'", "''")
	_, err := db.ExecContext(ctx, "VACUUM INTO '"+quoted+"'")
	return err
}
