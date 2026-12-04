package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestMigrateAPITokensFromV3(t *testing.T) {
	dir := t.TempDir()
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "bookmark.db"), RawQuery: dsnQuery}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, dir, migs[:3], time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 4 {
		t.Fatalf("user_version = %d, err = %v, want 4", version, err)
	}
	if items, err := s.ListAPITokens(t.Context()); err != nil || len(items) != 0 {
		t.Fatalf("迁移后的令牌列表 = %+v, %v", items, err)
	}
}

func TestAPITokenStore(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	now := time.Unix(1_700_000_000, 0)
	s.SetClock(func() time.Time { return now })
	const sessionHash = "current-session"
	if err := s.CreateSession(ctx, Session{TokenHash: sessionHash, ExpiresAt: now.Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}

	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("first-token")))
	first, err := s.CreateAPIToken(ctx, "旧令牌", hash, sessionHash)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID <= 0 || first.CreatedAt != now.Unix() || first.LastUsedAt != nil {
		t.Fatalf("新建令牌 = %+v", first)
	}
	secondHash := fmt.Sprintf("%x", sha256.Sum256([]byte("second-token")))
	second, err := s.CreateAPIToken(ctx, "新令牌", secondHash, sessionHash)
	if err != nil {
		t.Fatal(err)
	}
	var storedHash string
	if err := s.db.QueryRow(`SELECT token_hash FROM api_tokens WHERE id = ?`, first.ID).Scan(&storedHash); err != nil || storedHash != hash {
		t.Fatalf("令牌哈希 = %q, err = %v, want %q", storedHash, err, hash)
	}
	items, err := s.ListAPITokens(ctx)
	if err != nil || len(items) != 2 || items[0].ID != second.ID || items[1].ID != first.ID {
		t.Fatalf("令牌列表 = %+v, %v", items, err)
	}

	for _, check := range []struct{ elapsed, recorded int64 }{{0, 0}, {30, 0}, {60, 0}, {61, 61}, {62, 61}} {
		if err := s.UseAPIToken(ctx, hash, now.Unix()+check.elapsed); err != nil {
			t.Fatal(err)
		}
		items, err := s.ListAPITokens(ctx)
		if err != nil || len(items) != 2 {
			t.Fatalf("令牌列表 = %+v, %v", items, err)
		}
		lastUsed := items[1].LastUsedAt
		if lastUsed == nil || *lastUsed != now.Unix()+check.recorded || items[0].LastUsedAt != nil {
			t.Fatalf("第 %d 秒使用后的最近使用时间错误: %+v", check.elapsed, items)
		}
	}

	if err := s.DeleteAPIToken(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAPIToken(ctx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("重复吊销 = %v, want ErrNotFound", err)
	}
	if err := s.UseAPIToken(ctx, hash, now.Unix()); !errors.Is(err, ErrNotFound) {
		t.Errorf("使用已吊销令牌 = %v, want ErrNotFound", err)
	}
	if err := s.SetAdminCredentials(ctx, "admin", "new-hash", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAPIToken(ctx, "令牌", hash, sessionHash); !errors.Is(err, ErrNotFound) {
		t.Errorf("用已吊销会话创建令牌 = %v, want ErrNotFound", err)
	}
	if items, err := s.ListAPITokens(ctx); err != nil || len(items) != 0 {
		t.Fatalf("重置后的令牌列表 = %+v, %v", items, err)
	}
}
