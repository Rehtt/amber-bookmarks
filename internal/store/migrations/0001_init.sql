-- 一次建好全部表，后续阶段不必再加迁移。时间一律是 Unix 秒（UTC）。

CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL);
-- 键：admin_username, admin_password_hash, snapshot_interval_minutes(默认 10080=7天),
--     auto_summarize, llm_base_url, llm_model, llm_api_key, llm_max_input_chars, summary_language

CREATE TABLE sessions (
  token_hash TEXT PRIMARY KEY,           -- sha256(token)，库里不存明文
  created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  user_agent TEXT);
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

-- AUTOINCREMENT 避免删除最新行后 id 被复用：浏览器缓存、snapshots/{bookmark_id}/ 残留目录都会因 id 复用而串到新书签上。
CREATE TABLE bookmarks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  url TEXT NOT NULL,
  normalized_url TEXT NOT NULL UNIQUE,   -- 小写 scheme/host、去默认端口、去 fragment
  title TEXT NOT NULL DEFAULT '', description TEXT NOT NULL DEFAULT '',
  snapshot_interval_minutes INTEGER,     -- NULL=继承全局，0=关闭自动，>0=覆盖
  last_checked_at INTEGER,               -- 最近一次抓取结束时间（新版本/未变化/最终失败都更新）
  last_snapshot_at INTEGER,              -- 最近一次产生新版本的时间
  last_error TEXT,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX idx_bookmarks_created ON bookmarks(created_at DESC);

CREATE TABLE tags (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE);
CREATE TABLE bookmark_tags (
  bookmark_id INTEGER NOT NULL REFERENCES bookmarks(id) ON DELETE CASCADE,
  tag_id INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
  PRIMARY KEY (bookmark_id, tag_id));
CREATE INDEX idx_bookmark_tags_tag ON bookmark_tags(tag_id);

CREATE TABLE snapshots (               -- 只存成功且内容有变化的版本
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  bookmark_id INTEGER NOT NULL REFERENCES bookmarks(id) ON DELETE CASCADE,
  captured_at INTEGER NOT NULL,
  final_url TEXT NOT NULL, http_status INTEGER NOT NULL,
  page_title TEXT NOT NULL DEFAULT '',
  content_hash TEXT NOT NULL,
  dir TEXT NOT NULL,                     -- 相对 data 目录，例如 snapshots/12/01J...
  html_size INTEGER NOT NULL, has_mhtml INTEGER NOT NULL,
  text TEXT NOT NULL,                    -- 提取的正文，上限约 200k 字符
  trigger TEXT NOT NULL,                 -- create / manual / auto
  duration_ms INTEGER NOT NULL);
CREATE INDEX idx_snapshots_bm_time ON snapshots(bookmark_id, captured_at DESC);

CREATE TABLE summaries (
  id INTEGER PRIMARY KEY,
  bookmark_id INTEGER NOT NULL REFERENCES bookmarks(id) ON DELETE CASCADE,
  snapshot_id INTEGER NOT NULL REFERENCES snapshots(id) ON DELETE CASCADE,
  model TEXT NOT NULL, content TEXT NOT NULL,
  input_chars INTEGER NOT NULL, truncated INTEGER NOT NULL,
  created_at INTEGER NOT NULL);
CREATE INDEX idx_summaries_snap ON summaries(snapshot_id, created_at DESC);

CREATE TABLE jobs (
  id INTEGER PRIMARY KEY,
  kind TEXT NOT NULL,                    -- snapshot / summarize
  bookmark_id INTEGER NOT NULL REFERENCES bookmarks(id) ON DELETE CASCADE,
  snapshot_id INTEGER REFERENCES snapshots(id) ON DELETE CASCADE,                   -- summarize 用
  trigger TEXT NOT NULL,
  status TEXT NOT NULL,                  -- queued / running / done / failed
  result TEXT,                           -- created / unchanged / ...
  attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL DEFAULT 4,  -- attempts 计执行次数：1 次执行 + 3 次重试
  run_at INTEGER NOT NULL, started_at INTEGER, finished_at INTEGER,
  last_error TEXT, created_at INTEGER NOT NULL);
CREATE INDEX idx_jobs_claim ON jobs(status, kind, run_at);
CREATE UNIQUE INDEX uq_jobs_active ON jobs(kind, bookmark_id, IFNULL(snapshot_id, 0)) WHERE status IN ('queued','running');
