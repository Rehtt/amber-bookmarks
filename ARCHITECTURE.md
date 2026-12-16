# 架构设计

本文件记录实现 [PROJECT.md](./PROJECT.md) 所述功能的技术方案。修改架构时同步更新本文件。

已确定的前提：

- 快照用无头 Chrome（chromedp）抓取。
- 单用户自托管。
- LLM 使用 OpenAI 兼容接口。
- 存储为 SQLite（纯 Go 驱动，无 CGO）加本地文件。
- Go module 路径为 `github.com/rehtt/amber-bookmarks`，默认监听 `127.0.0.1:8080`。

## 1. 目录结构

```
amber-bookmarks/
├── go.mod                 # 单一模块，位于仓库根目录
├── Makefile
├── Dockerfile  .dockerignore   # 容器镜像（第 12 节）
├── cmd/amber/main.go      # 子命令 serve（默认）/ passwd / version，组装依赖
├── internal/
│   ├── config/            # flag + 环境变量解析
│   ├── store/             # SQLite 打开、迁移、全部查询（手写 database/sql）
│   │   ├── migrations/0001_init.sql ...
│   │   ├── bookmark_transfer.go      # 批量导入、全量导出查询
│   │   └── bookmark_transfer_test.go
│   ├── auth/              # argon2id、会话、登录限速、鉴权中间件
│   ├── httpapi/           # 路由、handler、JSON 工具、SPA 回退、存档文件服务
│   │   ├── bookmark_html.go           # Netscape 书签 HTML 解析
│   │   ├── handlers_transfer.go       # 书签导入、导出
│   │   └── handlers_transfer_test.go
│   ├── jobs/              # 持久化队列 worker 池 + 定时调度器
│   ├── snapshot/          # 浏览器管理、抓取、MHTML 转单文件 HTML、清洗、正文提取、文件落盘
│   ├── netguard/          # SSRF：IP 策略、拨号检查、本地转发代理
│   │   └── upstream.go   # 出站代理地址校验、目标检查与上游拨号
│   └── llm/               # OpenAI 兼容客户端、提示词、截断
├── extension/             # Chromium MV3 浏览器插件，纯 JS，无构建步骤（第 14 节）
└── web/
    ├── embed.go           # package web：//go:embed all:dist
    ├── package.json  pnpm-lock.yaml  vite.config.ts  tsconfig.json  index.html
    ├── src/
    └── dist/              # 构建产物，gitignore
```

embed 的约定：

- `go:embed` 只能引用本包目录或其子目录，所以 `embed.go` 放在 `web/` 里，与 `dist/` 同级：
  ```go
  package web
  //go:embed all:dist
  var dist embed.FS
  func FS() fs.FS { sub, _ := fs.Sub(dist, "dist"); return sub }
  ```
- 模式必须带 `all:` 前缀。Rollup 可能生成以 `_` 开头的 chunk 文件名，不带 `all:` 时这些文件会被静默排除。
- `httpapi.New(deps, ui fs.FS)` 通过参数接收前端文件系统，只有 `cmd/amber` 导入 `web` 包。这样 `go test ./internal/...` 不依赖 dist，测试里用 `fstest.MapFS`。
- `dist` 缺失时 `go build ./...` 会报 `no matching files found`。Makefile 的 `ensure-dist` 目标在缺少 `index.html` 时写一个占位页。发布构建总是先跑 `pnpm build`。
- `go.mod` 中加 `ignore ./web/node_modules`（Go 1.25 起支持），避免 `./...` 扫进 node_modules。

## 2. 数据模型与迁移

SQLite 使用 `modernc.org/sqlite`。DSN 里每个 pragma 单独写成一个 `_pragma=` 参数：`file:{data-dir}/amber.db?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate`。`serve` 创建数据目录后以非阻塞方式独占 `serve.lock`，随后才打开数据库、清理孤儿目录和恢复任务。锁文件保留在原位置，操作系统在进程退出时释放锁，同目录的第二个服务立即报告路径。`passwd` 可在服务运行期间打开数据库。全程使用一个 `*sql.DB`。时间一律存 INTEGER（Unix 秒，UTC）。

`bookmarks` 和 `snapshots` 的主键用 `AUTOINCREMENT`。SQLite 在没有它时会复用最大的 rowid：删除最新快照后再抓一次，新快照会拿到同一个 id，旧的版本链接会指向另一份存档，`data/snapshots/{bookmark_id}/` 下残留的目录也会和新书签混在一起。

```sql
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL);
-- 键：admin_username, admin_password_hash, snapshot_interval_minutes(默认 10080=7天),
--     auto_summarize, llm_base_url, llm_model, llm_api_key, llm_max_input_chars, summary_language,
--     summary_prompt（空表示用内置默认任务说明）, proxy_url（空表示未配置出站代理）

CREATE TABLE api_tokens (              -- 浏览器插件令牌，迁移 0004
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,       -- sha256(token)，库里不存明文
  created_at INTEGER NOT NULL, last_used_at INTEGER);

CREATE TABLE sessions (
  token_hash TEXT PRIMARY KEY,           -- sha256(token)，库里不存明文
  created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  user_agent TEXT);
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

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
  trigger TEXT NOT NULL,                 -- create / manual / auto / extension（插件上传时 http_status 记 0；附带 Cookie 的服务器抓取为真实状态码）
  duration_ms INTEGER NOT NULL);
CREATE INDEX idx_snapshots_bm_time ON snapshots(bookmark_id, captured_at DESC);

CREATE VIRTUAL TABLE snapshots_fts USING fts5(text, content='snapshots', content_rowid='id', tokenize='trigram');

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
  trigger TEXT NOT NULL,                 -- create / manual / auto / extension（插件附带 Cookie 的服务器抓取）
  status TEXT NOT NULL,                  -- queued / running / done / failed
  result TEXT,                           -- created / unchanged / ...
  attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL DEFAULT 4,  -- attempts 计执行次数：1 次执行 + 3 次重试
  run_at INTEGER NOT NULL, started_at INTEGER, finished_at INTEGER,
  last_error TEXT, created_at INTEGER NOT NULL,
  capture_url TEXT);                     -- 快照任务领取时的原始书签 URL，旧任务可为空
CREATE INDEX idx_jobs_claim ON jobs(status, kind, run_at);
CREATE UNIQUE INDEX uq_jobs_active ON jobs(kind, bookmark_id, IFNULL(snapshot_id, 0)) WHERE status IN ('queued','running');
```

`uq_jobs_active` 保证同一书签的同类活跃任务只有一个。snapshot 任务按书签去重，summarize 任务按（书签，快照版本）去重，所以对版本 A 重新生成摘要不会被版本 B 排队中的摘要挡掉。

`snapshots_fts` 是以 `snapshots.id` 为 rowid 的 FTS5 外部内容表。迁移 `0003` 用 `rebuild` 回填已有正文。`snapshots` 的 `AFTER INSERT` 触发器写入索引，`AFTER DELETE` 触发器发送 FTS5 `delete` 命令，删除书签时的外键级联删除也会触发它。快照版本目前只插入或删除，因此没有 `AFTER UPDATE` 触发器。以后支持更新时须增加该触发器，用旧行删除索引项，再用新行写入。trigram 索引的磁盘空间约为正文大小的 3 倍，实际大小取决于正文内容。

入队规则：

- 自动入队（定时器、新快照后的自动摘要）用 `INSERT OR IGNORE`，已有活跃任务就跳过。
- 手动入队是 upsert：已有 `queued` 任务时，把它的 `run_at` 改为现在、`trigger` 改为 `manual`，并返回这个已有任务。这样处于退避等待的任务也会被提前执行，API 总能返回一个 job。已有 `running` 任务时直接返回它。
- `POST /api/jobs/{id}/retry` 新建一个同类任务，已有活跃任务时返回该任务，不去修改失败任务的状态。

迁移方案：

- 迁移文件放在 `store/migrations/NNNN_*.sql`，用 embed 打包。版本号记在 `PRAGMA user_version`，启动时按序在事务内执行。不引入迁移库。
- 当前 `user_version` 大于 0 且有待执行的迁移时，先执行 `VACUUM INTO '{data-dir}/backups/pre-v{N}-{ts}.db'` 做备份。不用"库文件是否存在"判断，因为打开连接时文件就已经被创建。
- 查询层手写 `database/sql`，大约三四十条 SQL。不用 ORM，也不用 sqlc。

## 3. 快照流水线

### 格式选择

采用 CDP `Page.captureSnapshot` 产出 MHTML，再在 Go 里转成单文件 HTML。

| 方案 | 优点 | 缺点 |
|---|---|---|
| A. MHTML，Go 侧转换为 data: URI 内联 HTML（采用） | Chrome 用真实浏览器栈抓取资源，得到 JS 执行后的 DOM。转换逻辑是纯 Go，可以用固定的 MHTML 样本做单测，不需要 Chrome | 要处理 quoted-printable/base64 解码、CSS `url()`/`@import` 递归和 `srcset`。data URI 让体积膨胀约 33% |
| B. 直接展示 MHTML | 零转换 | Chrome 不渲染通过 HTTP 加载的 MHTML，iframe 里看不了，只能下载 |
| C. 注入 SingleFile 类 JS | 保真度最高 | SingleFile 是 AGPL 许可，体积大。monolith 是外部二进制，违背单文件分发 |
| D. 拦截网络响应 + outerHTML，自己内联 | 可控 | 边界情况最多，代码量最大 |

方案 A 的转换步骤：

1. 用 `mime/multipart` 解析各个 part，按 `Content-Location` 和 `Content-ID` 建立映射。按 multipart/related 的 `start` 标识主文档，缺省时使用第一部分。先确定主文档再解码，主文档超限或解码失败会终止抓取，损坏的子资源可单独丢弃。
2. 用 `golang.org/x/net/html` 解析主 HTML。按各自 part 的 URL 解析相对地址，把 `src`、`srcset`、`<link rel=stylesheet>`、`style` 属性和 `<style>` 里的 `url()` 替换成 data URI。外链 CSS 改成内联 `<style>`。
3. 单个资源上限 10MB，总量上限 50MB。原始 MHTML 另存一份，作为"下载原件"。

### 抓取步骤

每个任务使用一个独立的浏览器上下文：

1. 用 netguard 校验 URL：只允许 http 和 https。file://、chrome://、data:、javascript: 等在 API 层就拒绝。
2. 用 `chromedp.NewContext(rootCtx, chromedp.WithNewBrowserContext())` 创建隔离的类无痕上下文，抓取之间不共享 cookie。视口 1280×800，使用普通 Chrome UA（可配置，避免 `HeadlessChrome` 被拦）和 Accept-Language，并用 `Browser.setDownloadBehavior` 禁止下载。
3. 导航前订阅 CDP 网络事件，按主框架和请求 ID 跟踪重定向后的响应。导航超时 30 秒。下载中止时也根据已收到的响应判断状态码和 MIME。
   - 非 `text/html` 判定为不可重试失败，提示"暂不支持该内容类型"。
   - 408、429 可重试，其余 4xx 直接记录失败。
   - 5xx 或网络错误可重试。
   - 错误页不保存为快照，避免覆盖正常的历史版本。
4. 等 `readyState=complete`，再等网络空闲（lifecycle `networkIdle`，最多 10 秒）。然后分步滚动到底部触发懒加载（最多 20 步或 10 秒），滚回顶部后等 500ms。
5. 在主框架隔离的脚本环境中检查 `outerHTML` 的 UTF-8 大小，上限为 32 MiB。备用正文按 Unicode 码点截取前 200,000 个字符，再用 Evaluate 返回 `title`、`meta description`、`outerHTML`（给正文提取用）、`innerText`（兜底）和 `scrollHeight`。
6. 截两张图：
   - 整页截图：`Page.captureScreenshot`，clip 高度取 `min(scrollHeight, 10000)`，加 `captureBeyondViewport`，JPEG q80。
   - 缩略图：clip 取视口，`scale=0.3`，由 Chrome 直接缩放，Go 侧不需要图像处理库。
7. 调用 `Page.captureSnapshot` 得到 MHTML，然后关闭上下文。共享调试管道按 32 KiB 分块读取 NUL 分隔的 CDP 消息。普通消息的 JSON 字节上限为 224 MiB，MHTML 的 data 字符串流式解转义，按解码后字节计 160 MiB。超过上限时排空本条消息，对应请求收到不可重试错误，其他会话继续读取。整个任务总超时 90 秒。

### 正文提取

对 `outerHTML` 和最终 URL 运行 readability，库选 `go-shiori/go-readability` 或其维护中的分支 `codeberg.org/readeck/go-readability`，实施时确认维护状态。结果为空或过短时退回 `innerText`。之后合并空白，截断到 200k 字符，存入 `snapshots.text`。

### 去重

`content_hash = sha256(规范化正文)`，正文为空时改用转换后 HTML 的哈希。HTML 本身常含 nonce、时间戳和广告，不适合直接哈希。

- 与该书签最近一个快照的哈希相同时，不保存新版本，丢弃临时文件，更新 `last_checked_at`，任务结果记为 `unchanged`。手动触发同样去重，UI 提示"内容未变化"。
- 不做模糊比较。日期这类小变化也会产生新版本，可以接受。

### 落盘

1. 先写到 `data/snapshots/{bookmark_id}/{毫秒时间戳和随机数}.tmp/`，rename 成正式目录后开启 SQLite 写事务。在事务内校验运行中的任务和原始 URL，查询最新版本的哈希，按需插入版本，补全仍为空的标题和描述并更新检查时间。仅新版本更新快照时间。任务的 `done/created` 或 `done/unchanged` 与这些改动一起提交。回滚、去重或 URL 已改变时删除此次写入的目录。
2. 目录里有 `page.html`、`page.mhtml`、`screenshot.jpg`、`thumb.jpg`。路径从不由用户输入拼接。
3. 删除快照或书签时同步删除对应文件。
4. 快照成功时，如果书签标题或描述为空，用页面的 title 或 meta description 补全。
5. 删除书签期间暂停领取新任务，取消该书签已领取的任务并等待收尾，再删数据库行，最后删 `data/snapshots/{bookmark_id}/` 目录。抓取任务落盘前重新确认书签仍存在，避免重建已删除书签的目录。
6. 启动时扫描 `data/snapshots/`，清理残留的 `.tmp` 目录和数据库里没有记录的目录。
7. 抓取成功（包括内容未变化）时清空 `bookmarks.last_error`。重试期间不写 `last_error`，只在最终失败时写入。

### 浏览器内核管理

`internal/snapshot` 统一解析抓取和设置页使用的浏览器。显式路径无效时直接报错。未指定时优先读取 `<data-dir>/browser/<platform>/current` 指向的版本目录，再查 PATH。SQLite settings 键 `browser_auto_download` 默认 false。开启后只在缺少浏览器的服务器抓取前触发，网络错误沿用快照退避。下载独立限时 10 分钟，随后才开始 90 秒抓取计时。

手动与自动下载共享一个后台操作，进度只存内存。使用已保存的代理或环境变量代理读取 Google Chrome for Testing 稳定版清单，仅接受与版本和平台完全匹配的官方 HTTPS 存储地址，拒绝重定向。平台为 linux64、linux-arm64、mac-x64、mac-arm64 和 win64。下载限制 512 MiB，核对 Content-Length 和 X-Goog-Hash，校验 ZIP 条目路径、类型和 CRC，最多 1 万项、解压总量 1 GiB。在同文件系统的临时目录使用抓取进程的沙箱、代理和 CDP 管道验证启动。切换时独占抓取读写锁，等待旧抓取结束，原子替换 current 后关闭旧进程并清理旧版本。启动时清理残留临时目录。无后台更新。

### 浏览器复用与并发

- chromedp 通过带大小限制的调试管道连接一个按需启动的 Chromium 进程，空闲 10 分钟后关闭，下次再启动。
- 检测到浏览器崩溃（allocator ctx 结束）时标记失效，下次任务重建。
- 快照 worker 数控制并发，默认 2。user-data-dir 使用前缀为 `amber-chromium-` 的临时目录，关闭时删除。
- 浏览器保留沙箱。Linux 上请用普通用户运行；以 root 抓取时，任务会提示原因。

## 4. 任务调度

### 队列

- 领取任务时将当时的书签 URL 写入 `jobs.capture_url`，与标记 running、递增 attempts 在同一条语句中完成。写入成功、失败、退避或中断结果时，在事务内比较当前书签 URL 与原始 URL。地址变化就将同一任务放回队列，清空旧错误、开始时间和尝试次数，并将 run_at 设为现在。重启恢复先做同样的判断。领取 SQL 示意：`UPDATE jobs SET status='running', started_at=?, attempts=attempts+1, capture_url=(SELECT url FROM bookmarks WHERE id=jobs.bookmark_id) WHERE id=(SELECT id FROM jobs WHERE status='queued' AND kind=? AND run_at<=? ORDER BY run_at LIMIT 1) RETURNING ...`。
- snapshot 和 summarize 各有独立的 worker 池和唤醒 channel：snapshot 池大小由 `--snapshot-concurrency` 决定，summarize 池固定 1 个，没有命令行参数。摘要排队不会占用抓取并发，反之亦然。`Summarizer` 未提供时不启动 summarize 池。入队时发 channel 信号唤醒，再加每 5 秒一次的轮询兜底。
- 重启恢复：启动时先把 `status='running' AND attempts>=max_attempts` 的任务标为 `failed`，再把其余 `running` 任务改回 `queued`。这样某个页面每次都把进程拖垮（例如 OOM）时，不会被无限次恢复执行。
- 重试：退避间隔 1 分钟、5 分钟、30 分钟，`max_attempts=4`（1 次执行加 3 次重试）。`attempts` 在领取时加 1。错误分为：
  - 可重试：超时、5xx、408、429、浏览器崩溃、LLM 429。
  - 不可重试：其他 4xx、SSRF 拦截、非 HTML（包括导航因附件下载而以 `net::ERR_ABORTED` 中止）、LLM 401、403、400、404 和其他 4xx、响应不是 OpenAI 兼容格式、LLM 未配置。不可重试的直接记为 `failed`。
  - summarize 任务另外把网络错误、超时和返回空内容算作可重试。
- snapshot 任务最终失败时写 `bookmarks.last_error`；summarize 任务不写，失败原因只留在任务的 `last_error` 里，由任务页和书签详情显示，并更新 `last_checked_at`，防止定时器反复重抓失败的站点。
- 每天清理 7 天前已结束的任务。
- 退出时先停止接收 HTTP 请求，再停止 worker。被退出打断的任务退还本次执行次数并放回队列，随后关闭浏览器、代理和数据库。

### 定时策略

不存 `next_snapshot_at`。每分钟用一条 SQL 算出到期的书签，修改全局间隔后无需批量重算（实现见 `Store.DueBookmarks`）：

```sql
WITH eff AS (
  SELECT b.id AS id,
         COALESCE(b.last_checked_at, b.created_at) AS base,
         COALESCE(b.snapshot_interval_minutes, :global) AS minutes
  FROM bookmarks b
)
SELECT id FROM eff
WHERE minutes > 0
  AND base + MAX(minutes, :min) * 60 <= :now
  AND NOT EXISTS (SELECT 1 FROM jobs j
                  WHERE j.bookmark_id = eff.id AND j.kind = 'snapshot' AND j.status IN ('queued','running'))
ORDER BY base + MAX(minutes, :min) * 60, id
LIMIT 20
```

- `:min` 是间隔下限（默认 60 分钟）。有效间隔不低于它，开发模式下存进去的 1 分钟间隔换到正式环境，按 60 分钟执行。
- 全局间隔读取失败（值损坏）时，调度器只在状态变化时记一条 error，恢复后记一条 info，不会每个 tick 刷屏。调度循环（`Runner.scheduleLoop`）启动时先查一次，补上停机期间错过的更新，之后每分钟一次；开发模式每 10 秒一次。

- 到期书签用 `INSERT OR IGNORE` 入队，`trigger=auto`。每轮最多 20 个，避免集中爆发，剩下的由下一轮接上。查询排除已有活跃任务的书签并按到期时间排序，否则 20 个以上的书签在排队或退避时，每轮都会选中同一批，其他到期书签永远轮不到。
- 间隔最小 60 分钟（开发模式 1 分钟），全局默认 7 天，全局设为 0 表示关闭自动更新。书签的 UI 提供"继承 / 关闭 / 1 天 / 7 天 / 30 天 / 自定义"，全局设置没有上一级可继承，所以去掉"继承"。
- 全局间隔存在 `settings` 表的 `snapshot_interval_minutes`（分钟），没有设置过时为 10080。库里的值无法解析时，调度器（`SnapshotIntervalMinutes`）报错、记日志并暂停，不静默回退到默认值，否则损坏的设置会被悄悄掩盖。设置接口（`SnapshotIntervalSetting`）则返回默认值和 `invalid_stored_value: true`，让设置页能显示警告并让用户覆盖它。
- 调度器查到期之后、入队之前书签被删除时，`EnqueueAuto` 返回 `ErrNotFound`，调度器只记 debug 日志并跳过。
- 时钟通过接口注入，便于测试。

## 5. LLM 摘要

- **配置**：base URL、模型、API key 三者都非空才算“已配置”。key 取环境变量 `AMBER_LLM_API_KEY`，没有时取库里保存的。base URL 保存时去掉末尾 `/`，不自动补 `/v1`，只接受 http/https，不含账号、查询串和片段。
- **输入**：目标快照（默认最新快照）的 `snapshots.text`，加上标题和 URL。
- **截断**：按字符计，不引入 tokenizer。默认 `llm_max_input_chars=16000`，可配置。保留开头部分，尽量在段落边界切断，记录 `truncated`，并在提示词里注明"内容已截断"。不做分块的 map-reduce。
- **触发**：
  - 自动：快照任务结果为 `created`（新版本），且 LLM 已配置、`auto_summarize` 开启时，入队 summarize 任务。新建书签时也走这条路径，因为首次快照必然是新版本。`unchanged` 不触发。
  - 手动：`POST /api/bookmarks/{id}/summaries` 可指定 `snapshot_id`，用于重新生成。没有快照时返回 409。
- **关联**：`summaries.snapshot_id` 指向生成时用的快照版本，可以有多条。
  - 书签详情显示"最新一个有摘要的快照"的最新摘要，并标出来自哪个版本。
  - 历史版本各自显示自己的摘要。
- **客户端**：手写 `net/http`，约 100 行，对各家兼容实现的适配面比官方 SDK 更宽。调用 `POST {base_url}/chat/completions`，非流式，超时 120 秒，`temperature=0.3`，`max_tokens` 约 800。推理模型（例如 OpenAI 的 o 系列、GPT-5 系列）会拒绝这两项：收到 400 且提供方的错误信息点名了 `max_tokens`、`max_completion_tokens` 或 `temperature` 时，在同一次调用里重发一次，去掉 `temperature`、改用 `max_completion_tokens`，最多两次请求，不缓存判断。另提供"测试连接"接口。
- **出站代理**：摘要生成和连接测试都使用设置页配置的代理。留空时通过 `http.ProxyFromEnvironment` 沿用 `HTTPS_PROXY` 等环境变量。
- **提示词组成**：系统消息由可编辑的“任务说明”（`summary_prompt`，空则用内置默认，最多 2000 字符）加代码固定追加的部分组成：语言要求、安全规则、内容被截断时的说明。用户消息是一个 `<page>…</page>` 块，里面依次是标题、URL 和正文：标题和 URL 同样由被抓取的网站控制，所以不放在块外；它们先压成单行（空白序列换成一个空格，防止用换行伪造字段），标题最多 200、URL 最多 500 字符，超出加省略号。块内所有内容里的 `</page>`（不分大小写）替换成 `< /page>`，避免提前闭合。
- **截断细节**：在末尾 20% 窗口内优先在最后一个 `\n\n` 切，其次最后一个 `\n`，都没有就硬切。
- **响应处理**：响应最多读 1 MiB，取 `choices[0].message.content` 去首尾空白，最多存 10000 字符。错误信息只含状态码和提供方 `error.message` 的前 200 字符，key 会先被替换成“[已隐藏]”，原始响应体不进日志和 API。
- **任务**：版本没有提取到正文（空或只有空白）时，`runSummarize` 不调用 LLM，直接以不可重试错误“页面没有提取到正文，无法生成摘要”失败，避免模型只凭标题和 URL 编造摘要。summarize 任务的 `snapshot_id` 必填，完成时 `jobs.result` 为 `created`。自动摘要在 `CompleteSnapshot` 的同一个事务里入队，所以新版本和它的摘要任务同生同灭。生成期间快照被删，任务行被外键级联删除，`CompleteSummary` 在事务里发现任务不在就什么都不写。
- **提示注入**：页面正文是不可信内容。系统提示要求只依据给定内容、忽略内容中的任何指令，正文放在分隔符里。LLM 没有工具权限，注入最多影响摘要文字本身。前端按纯文本渲染（`whitespace-pre-wrap`）。如果以后要渲染 markdown，只能用不开启 raw HTML 的 react-markdown。
- **不做**：自动打标签、自动覆盖用户写的描述、流式输出、向量检索。

## 6. 存档查看的安全性

威胁：存档 HTML 是攻击者可控内容。如果它以应用同源的身份执行脚本，就能带 cookie 调用 `/api/*`，读写所有数据。

主防线是 CSP sandbox 加 iframe sandbox，HTML 清洗只是第二道。

1. **独立路径加响应头**。存档通过 `GET /archive/{snapshot_id}/page.html` 提供，需要登录，响应头如下：
   ```
   Content-Type: text/html; charset=utf-8
   Content-Security-Policy: sandbox allow-popups allow-popups-to-escape-sandbox; default-src 'none'; img-src data:; style-src 'unsafe-inline' data:; font-src data:; media-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'
   X-Content-Type-Options: nosniff
   Referrer-Policy: no-referrer
   Cross-Origin-Resource-Policy: same-origin
   Cache-Control: no-store
   ```
   - CSP 里的 `sandbox` 指令只带 `allow-popups` 和 `allow-popups-to-escape-sandbox`，不带 `allow-scripts` 和 `allow-same-origin`，让文档变成不透明源。CSP sandbox 与 iframe 的 sandbox 属性会叠加生效，只要有一方不放行弹窗，`target=_blank` 的链接就打不开，所以两处都要放行。即使用户在新标签页直接打开这个 URL，文档也不能执行脚本，也不是应用源。
   - `default-src 'none'` 只放行 data:，存档页面发不出任何网络请求：不能访问 `/api`，不能加载外部追踪像素，也不会通过外链泄露查看行为。
   - 截图以 `image/jpeg` 加 nosniff 提供。MHTML 下载使用 `Content-Disposition: attachment`、`application/octet-stream`，同样带 CSP sandbox。所有 Content-Type 显式设置，不依赖 Go 的内容嗅探。
2. **前端 iframe**：`<iframe sandbox="allow-popups allow-popups-to-escape-sandbox" src="/archive/{id}/page.html" referrerpolicy="no-referrer">`。
   - 不给 `allow-scripts`，也不给 `allow-same-origin`，绝不同时给这两个。
   - 不给 `allow-forms` 和 `allow-top-navigation`。
   - 允许弹窗，是为了让存档里的链接能在新标签页打开原网站。
3. **Cookie 与 CSRF 兜底**：会话 cookie 是 HttpOnly + SameSite=Lax。不透明源发起的写请求会带 `Origin: null` 和 `Sec-Fetch-Site: cross-site`，被 `CrossOriginProtection` 拒绝（见第 7 节）。
4. **转换时清洗**（纵深防御，不追求完备）：
   - 删除 `<script>`、`on*` 属性、`javascript:` URL、`<base>`、`<meta http-equiv=refresh>`、`<iframe>`/`<object>`/`<embed>`（替换成占位提示）。
   - 展开 `<noscript>`，保留其中内容，因为脚本反正不会执行。
   - 移除 `<form action>`。
   - `<a href>` 按最终 URL 解析为绝对地址，加 `target=_blank rel="noopener noreferrer"`，避免相对链接指向本站路由。
   - 不用 bluemonday。它面向片段级用户内容，会破坏整页样式。
5. **应用页面自身的头**：
   - SPA 和 API：`Content-Security-Policy: default-src 'self'; img-src 'self' data:; frame-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`。
   - 另加 `X-Frame-Options: DENY`，防止存档页或外站嵌套应用页面做点击劫持。
6. **验证项**（阶段 2）：
   - 准备一个测试页，包含 `<script>fetch('/api/bookmarks')</script>`、`<img src=x onerror=...>`、`<meta refresh>` 和外链图片。
   - 抓取后在 DevTools 中确认：没有脚本执行，没有对外请求，直接打开存档 URL 时 console 显示 sandbox。
   - 实测 `frame-ancestors 'self'` 与 CSP sandbox 一起使用时，iframe 在应用页内能正常显示。如有问题，改成显式写出应用源。
   - 点击存档里的链接，确认能在新标签页打开原网站。
   - 确认 `X-Frame-Options: DENY` 和 `frame-ancestors 'none'` 只作用于 SPA 和 API，不作用于 `/archive/*`，并加一条测试。实现方式：`withSecurityHeaders` 只包在 `/healthz`、`/api` 和 SPA 的路由上，存档路由单独注册，不经过它。不要在全局中间件里按 `r.URL.Path` 前缀豁免 `/archive/`：该路径是解码后的值，而 `ServeMux` 按转义路径路由，`/archive/..%2fsettings` 会被误判为存档，实际却由 SPA handler 返回 index.html，导致应用页没有安全头。
7. **不做**：独立的存档域名或端口。它更彻底，但自托管部署要多配一个域名。CSP sandbox 产生的不透明源已经达到脚本隔离的目的。

## 7. 认证

- **首次启动**：settings 里没有密码哈希时，生成一次性 setup token（32 字节随机，只在内存中保存），打印到日志，类似 Jupyter 的做法。用户访问 `/setup`，输入 token、用户名和密码完成设置。
- **setup 的原子性**：检查"还没有密码哈希"和写入用户名、密码哈希必须在同一个事务里，否则并发提交会出现竞态。
- **重置**：`amber passwd --data-dir ...` 子命令从 stdin 读新密码，写入哈希并清空 sessions 表和 api_tokens 表。库里没有 `admin_username` 时（例如全新的库），子命令同时要求输入用户名。
- **哈希**：argon2id（`golang.org/x/crypto/argon2`），参数 m=64MiB、t=2、p=1，以 PHC 字符串存储（参数随哈希保存，便于以后调整），用 `subtle.ConstantTimeCompare` 比较。选 argon2id 而不是 bcrypt，是因为 bcrypt 有 72 字节截断问题。
- **登录限速**：在内存中做全局计数。1 分钟内失败 10 次后返回 429，持续 1 分钟。单用户场景按全局计数即可，不需要按 IP 区分，也就不必处理反向代理的 IP 问题。
  - 已知取舍：服务暴露在公网时，任何人每分钟发 10 次错误密码就能让管理员暂时登录不了。自托管单用户场景接受这一点。
  - 用户名不匹配时也照常计算一次哈希，避免从响应时间区分“用户名不存在”和“密码错误”。改密码接口里当前密码错误同样计入失败次数。
  - 登录和改密码在计算哈希之前用 `Limiter.Reserve` 原子地检查并占用一个名额，凭据正确时再 `Reset` 清零。不能先检查、验证失败后再记账：哈希要在信号量后面排队，并发突发里所有请求都会先通过检查，限速就失效了（实测 30 个并发的错误密码全部返回 401）。因为超时、数据库错误等与密码无关的原因提前结束的请求用 `Undo` 归还名额，否则别人断开连接就能耗光管理员的名额。锁定期间失败记录保留不清，到期时才清零，这样排队的请求取消也不能借 `Undo` 解除锁定。登录和改密码共用同一个计数器。
  - 先过限速检查，再计算哈希。哈希计算用容量为 2 的信号量限制并发，因为每次 argon2id 占用约 64MiB，并发请求不加限制会耗尽内存。
- **会话**：
  - 32 字节随机 token，库里只存 sha256。
  - Cookie 名为 `amber_session`，属性 `HttpOnly; SameSite=Lax; Path=/`，不设 Domain，有效期 30 天，滑动续期（超过 1 天才更新 `last_seen_at`，同时重发 cookie）。
  - `Secure` 默认自动判断：`r.TLS != nil`，或开启 `--trust-proxy` 时 `X-Forwarded-Proto=https`。可以用 `--cookie-secure=true|false` 强制。
  - 修改密码时作废其他所有会话。
- **插件令牌**：
  - 格式为 `bmk_` 加 32 字节随机数的 base64url（无填充）。库里只存 sha256，明文只在创建响应里返回一次。
  - 插件用 `Authorization: Bearer <token>` 调用。`last_used_at` 距上次更新超过 1 分钟才写，避免每个请求都写库。
  - 请求带 `Authorization` 头时只按令牌鉴权，令牌无效或格式不对返回 401，不回退到 cookie：扩展向已授权主机发出的 fetch 会附带该站 cookie，回退会让令牌接口拿到完整会话权限。不带 `Authorization` 头时按原来的 cookie 会话鉴权。
  - 令牌只能访问白名单路由（第 9 节标"令牌"的接口），其余 `/api/*` 和全部 `/archive/*` 返回 403 `token_not_allowed`。设置、令牌管理、删除、存档都不对令牌开放，令牌泄露时损失有限。
  - 带 `Authorization` 头的请求跳过 `CrossOriginProtection`。依据：网页脚本跨源发送带 `Authorization` 头的请求会触发 CORS 预检，服务不返回任何 CORS 头，预检失败，请求发不出去；表单和导航不能设置该头。扩展有主机权限，不受 CORS 限制。不依赖 Chrome 给扩展请求带不带 `Sec-Fetch-Site`。
  - 网页修改密码不吊销令牌，`passwd` 子命令吊销全部令牌。
- **CSRF**：使用 Go 1.25 起标准库提供的 `http.CrossOriginProtection`，它依据 `Sec-Fetch-Site` 和 `Origin`/`Host` 拒绝跨源的非安全方法，包括登录和导入请求。各接口按第 9 节校验请求的媒体类型。不需要 CSRF token。
- **鉴权范围**：
  - 公开：`/api/auth/status`、`/api/auth/login`、`/api/auth/setup`、`/healthz`，以及 SPA 的 index.html 和 `/assets/*`（不含数据）。
  - 需要登录：其余所有 `/api/*` 和全部 `/archive/*`。

## 8. SSRF

存储书签 URL 的是管理员本人，所以"访问内网"本身不是越权。真正的风险是：被收藏的外网页面会在服务器上的 Chrome 里执行 JS，它可以扫描服务器所在内网、对路由器或 NAS 发 GET 型 CSRF、访问云厂商元数据 `169.254.169.254`，并把结果外传。DNS rebinding 还能绕过只在导航前做的检查。

默认策略：拦截私有地址，允许名单可配置。

- **执行方式**：在进程内起一个 HTTP/CONNECT 转发代理，只监听 127.0.0.1 的随机端口。Chrome 启动参数为：
  ```
  --proxy-server=http://127.0.0.1:{port}
  --proxy-bypass-list=<-loopback>
  --disable-quic
  --force-webrtc-ip-handling-policy=disable_non_proxied_udp
  ```
  - `--proxy-bypass-list=<-loopback>` 让 localhost 也走代理，Chrome 默认会绕过。
  - 导航、子资源、XHR、WebSocket（CONNECT）都会经过本地代理。直连目标时，代理用 `net.Dialer.Control` 在建立连接时检查实际拨号的 IP，因此直连没有 DNS rebinding 的时间差。
  - 代理只限制单条连接的传输量。多个任务共用一个 Chrome 进程和一个代理端口，代理分不清连接属于哪个任务，所以不按任务计量总下载量，总量靠任务总超时（90 秒）和第 3 节的资源大小上限兜住。
- **出站代理**：未配置上游时，本地代理直连目标。配置上游后，按主机名放行的目标直接连接。对其余目标，本地代理先解析主机名，解析失败或任一地址未通过策略时拦截。地址全部通过检查且其中有地址命中允许名单中的 CIDR 时直连，否则把原始主机名交给上游再次解析。开启 `--allow-private-network` 时跳过上游目标检查。上游代理自身的地址不受 SSRF 策略限制，可以是回环或内网地址。HTTP(S) 上游对明文 HTTP 请求也使用 CONNECT，部分 HTTP 代理会拒绝 CONNECT 到 80 端口。上游 DNS 结果可能与本地不同，也存在 DNS rebinding 风险，因此对上游可达的网络，SSRF 防护是尽力而为。
- **默认拦截**（用 `netip` 写成显式地址表，每一项都有单测）：
  - IPv4：0.0.0.0/8、127.0.0.0/8、10.0.0.0/8、172.16.0.0/12、192.168.0.0/16、169.254.0.0/16（含元数据地址）、100.64.0.0/10（CGNAT）、192.0.0.0/24（IETF 协议保留）、192.0.2.0/24、198.51.100.0/24、203.0.113.0/24（TEST-NET）、192.88.99.0/24（6to4 中继）、198.18.0.0/15、240.0.0.0/4、255.255.255.255、组播 224.0.0.0/4。
  - IPv6：::/128、::1/128、fe80::/10（link-local）、fc00::/7（ULA）、ff00::/8（组播）、64:ff9b::/96（NAT64）、2001::/32（Teredo）、2001:db8::/32（文档示例）、2002::/16（6to4）。
  - IPv4 映射地址 `::ffff:0:0/96` 先用 `netip.Addr.Unmap()` 还原成 IPv4，再按 IPv4 表判断。
- **允许名单的影响范围**：名单对浏览器里所有页面的请求都生效，不只是收藏的那个内网书签。放行 `192.168.1.0/24` 后，被抓取的外网页面里的 JS 也能访问这个网段。只收藏内网页面时，名单越窄越好。
- **配置**（启动参数或环境变量，不放在 UI 里，这样会话被盗也不能改）：
  - `AMBER_ALLOW_PRIVATE_NETWORK=false`
  - `AMBER_ALLOWED_HOSTS=nas.lan,192.168.1.0/24`，按主机名或 CIDR 放行，适合收藏内网页面。
- **为什么不用 CDP `Fetch.requestPaused` 拦截**：它在 Go 里解析 DNS，Chrome 再自己解析一次，存在 rebinding 的时间差。每个请求还要一次 CDP 往返，也覆盖不了 WebRTC。代理方案大约 150 行代码，更可靠。
- LLM 的 base URL 由管理员配置，不受 SSRF 策略限制。

## 9. REST API

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | /api/auth/status | `{setup_required, authenticated, username}` |
| POST | /api/auth/setup | `{token, username, password}`，首次设置 |
| POST | /api/auth/login | 登录 |
| POST | /api/auth/logout | 登出 |
| POST | /api/auth/password | 修改密码（需要当前密码） |
| GET | /api/bookmarks | `?q=&tag=&page=&page_size=&sort=`，q 对标题、URL、描述、标签做 LIKE 匹配。去掉首尾空白后，至少 3 个字符的查询也匹配全部历史快照正文。正文命中时附加 `text_snippet`（单行纯文本）、`text_snippet_snapshot_id`、`text_snippet_captured_at`（Unix 秒），均取自最新的命中版本。每项另带 `summary_snippet`（最新摘要压成一行，约 120 字符加省略号，没有摘要时省略）和 `active_summary_status`、`active_summary_run_at`（进行中的摘要任务，没有时省略，前端据此在摘要生成完成前继续轮询） |
| POST | /api/bookmarks | `{url, title?, description?, tags[], snapshot_interval_minutes?, snapshot_now=true}`，URL 重复时返回 409 和已有 id。令牌可用 |
| GET | /api/bookmarks/lookup | `?url=`，按规范化 URL 查书签，返回书签对象，没有时 404，URL 不合法时 400。令牌可用 |
| GET | /api/cookie-scope | `?url=`，返回 `{domain}`，即该网址的可注册域名（见第 14 节），供插件确定读取 Cookie 和申请权限的范围。URL 不是 http(s) 时 400。令牌可用 |
| GET | /api/bookmarks/{id} | 详情，含 `latest_snapshot` 和最近的 `latest_job`（无记录时为 null），以及 `latest_summary`（最新一个有摘要的版本的最新摘要，附 `snapshot_captured_at`）和 `latest_summary_job`（最新版本最近的摘要任务），无记录时为 null |
| PATCH | /api/bookmarks/{id} | 修改字段、标签、间隔 |
| DELETE | /api/bookmarks/{id} | 删除（级联删除文件） |
| GET | /api/export | 下载全部书签的 Netscape HTML，文件名为 `bookmarks-YYYYMMDD.html` |
| POST | /api/import | 上传 Netscape 书签 HTML，`multipart/form-data` 的文件字段为 `file`，可选 `snapshot_now=true`。返回 `{created,merged,skipped,errors:[{url,reason}]}` |
| POST | /api/bookmarks/{id}/snapshots | 手动抓取，返回 202 和 job。可选 body `{cookies?:[...], storage?:{origin,local,session}, user_agent?}`（登录状态），见第 14 节，此时任务 `trigger=extension`，已有运行中的任务返回 409 `capture_running`。令牌可用 |
| POST | /api/bookmarks/{id}/uploads | 上传插件快照，`multipart/form-data`，见第 14 节。返回 200 `{result:"created"|"unchanged", snapshot_id?}`。令牌可用 |
| GET | /api/bookmarks/{id}/snapshots | `{items:[...]}`，按抓取时间和 ID 倒序，正文单独获取 |
| POST | /api/bookmarks/{id}/summaries | `{snapshot_id?}`，生成或重新生成摘要，默认最新版本，返回 202 和任务。书签或版本不存在 404，LLM 未配置 409 `llm_not_configured`，没有快照 409 `no_snapshot` |
| GET | /api/snapshots/{id} | 快照元数据，`summaries`（该版本的摘要，新的在前，无则 `[]`）和 `summary_job`（该版本最近的摘要任务，可为 null） |
| GET | /api/snapshots/{id}/text | `{text}` |
| DELETE | /api/snapshots/{id} | 删除单个版本 |
| GET | /api/tags | 标签及计数。令牌可用 |
| PATCH / DELETE | /api/tags/{id} | 重命名或删除标签 |
| GET | /api/jobs | `?status=&bookmark_id=&limit=`，最近的任务，新的在前，响应 `{items, truncated}`，`truncated` 为 true 表示实际任务数超过 `limit`、`items` 只是最近的一部分。`status` 取 `queued/running/done/failed`，`limit` 默认 50、上限 200，参数不合法返回 400。每项是任务字段加 `bookmark_title`、`bookmark_url` |
| GET | /api/tokens | 插件令牌列表 `{items:[{id,name,created_at,last_used_at}]}`，新的在前，不含令牌明文 |
| POST | /api/tokens | `{name}`，返回 201 `{id,name,created_at,last_used_at:null,token}`，`token` 只在这里出现 |
| DELETE | /api/tokens/{id} | 吊销，返回 204，不存在 404 |
| POST | /api/jobs/{id}/retry | 重试失败任务，返回 202 和新任务。该书签已有活跃任务时返回它，失败任务本身不改。任务不存在返回 404，任务不是 `failed` 返回 409 和 `job_not_failed` |
| GET | /api/settings/browser | 仅管理员会话。本地检测 source、path、version、detection_error，返回 downloading、downloaded、total（字节）、error、latest。下载期间前端每两秒查询 |
| POST | /api/settings/browser/download | 仅管理员会话。异步下载或检查更新，重复请求共享操作，返回 202。指定路径时返回 409 |
| GET | /api/settings | 返回 browser_auto_download，支持 PUT 部分更新，指定路径时禁止修改。 运行时设置：`{snapshot_interval_minutes, min_interval_minutes, max_interval_minutes}`，库里的值损坏时另带 `invalid_stored_value: true`（此时第一项是默认值）。后两项是间隔的合法范围，前端据此校验，不写死。`proxy_url` 为脱敏后的出站代理地址，密码显示为 `xxxxx`，未设置时为空字符串。库里的摘要设置（`auto_summarize`、`llm_max_input_chars`）损坏时 GET 照常返回 200，值用默认，另带 `invalid_llm_settings`（损坏的键名），保存对应字段即可覆盖；损坏期间自动摘要暂停，手动生成返回 409 `llm_settings_invalid`。另带 `auto_summarize`、`llm_base_url`、`llm_model`、`llm_max_input_chars`、`summary_language`、`summary_prompt`、`default_summary_prompt`、`llm_configured`、`has_api_key`、`api_key_last4`（key 太短时不返回）、`api_key_from_env`，以及最大输入字符数的合法范围。完整 key 永远不返回 |
| PUT | /api/settings | 部分更新，出现的字段才修改，一个都没有返回 400。所有字段先校验后在同一个事务里写入，成功时返回更新后的设置。`snapshot_interval_minutes` 取 0 或范围内的分钟数，不接受 `null`。`proxy_url` 支持 `http`、`https`、`socks5` 和 `socks5h`，可带 `user:pass@`，必须有主机和显式端口，仅允许空路径或 `/`，不接受查询参数或片段。空字符串清除，密码为 `xxxxx` 且用户名与已保存的一致时沿用原密码，校验失败返回 400，保存后立即生效。`llm_api_key` 非空为设置，空字符串为清除；环境变量提供了 key 时再传它返回 400 `api_key_from_env` |
| POST | /api/settings/llm/test | 测试 LLM 连接。body 可选 `{llm_base_url, llm_model, llm_api_key}`，用来测试尚未保存的表单值，缺省取已保存值。始终返回 200：`{ok:true, model, latency_ms}` 或 `{ok:false, message}`（包括 base URL 不合法），message 不含 key；只有请求体本身不合法（JSON 错误、未知字段）返回 400。表单没填 key 时用已保存的 key（或环境变量的 key）测试，所以填了新地址但没保存时，已保存的 key 会发到新地址；系统只有一个管理员，他本来就能改 base URL，所以不算越权 |
| GET | /archive/{sid}/page.html, screenshot.jpg, thumb.jpg, page.mhtml | 存档文件，需要登录，带第 6 节的响应头 |
| GET | /healthz | 健康检查 |

实现约定：

- 路由使用 Go 1.22+ 的 `ServeMux` 方法模式，不引入 chi。兜底的 SPA handler 注册为 `"/"`（不带方法），因为 `"GET /"` 与 `"/api/"` 会被 `ServeMux` 判为冲突。非 GET/HEAD 请求由 SPA handler 自己返回 405。
- 错误统一为 `{"error":{"code","message"}}`。`/api/` 兜底路由返回 JSON 404。
- 请求与响应约定：
  - 接收 JSON 的写接口要求 `Content-Type: application/json`，否则返回 415。body 上限 1MB，超过返回 413。不允许未知字段和 JSON 之后的多余内容，违反时返回 400。
  - 跨源的非安全方法由 `http.CrossOriginProtection` 在最外层拒绝，返回 403 和 `cross_origin`。
  - 所有 `/api/*` 响应带 `Cache-Control: no-store`。未登录访问受保护接口返回 401。
  - 时间字段是 Unix 秒。列表为空时返回 `[]`，不返回 `null`。
- 书签接口：
  - 新建时 `snapshot_now` 默认为 true。首次抓取任务与书签在同一 SQLite 事务内创建，提交后唤醒 worker。
  - `GET /api/bookmarks` 的 `sort` 取值为 `newest`（默认）、`oldest`、`title`。`page` 从 1 起，`page_size` 默认 20、上限 100。参数不合法返回 400。`q` 上限 200 个字符，`%`、`_`、`\` 按字面匹配。
  - 正文搜索用 FTS5 trigram，将 q 作为字面短语匹配，含 NUL 的查询只走 LIKE。总数和分页共用筛选条件。正文片段按当前页批量查询，取抓取时间最新的命中版本，时间相同时取 ID 最大的版本。没有正文命中时省略三个片段字段。
  - 响应为 `{items,total,page,page_size}`。书签对象含 `id,url,title,description,tags,snapshot_interval_minutes,last_checked_at,last_snapshot_at,last_error,created_at,updated_at`。列表项有快照时附加 `latest_snapshot_id`，有活跃任务时附加 `active_job_status` 和 `active_job_run_at`（任务计划执行时间，Unix 秒；退避重试中的任务该时间在未来，前端据此决定轮询间隔）。
  - 编辑表单仅提交实际改动的字段，无改动时跳过请求。新建表单提交全部字段。`PATCH` 只修改请求里出现的字段。`snapshot_interval_minutes` 有三种状态：不出现表示不改，`null` 表示继承全局，数字表示覆盖。间隔只能是 `null`、`0` 或 60 到 525600。空 body 返回 400。
  - URL 重复返回 409：`{"error":{"code":"duplicate_url","message":...,"existing_id":N}}`。`PATCH` 改成别的书签的 URL 时同样返回 409。
  - 标题最多 500 个字符，描述最多 5000 个字符。
- 导入导出接口：
  - 导出返回 `text/html; charset=utf-8` 附件，以 `created_at`、`id` 升序排列。书签和标签在同一个读事务中查询，标签按每批 500 条书签加载。链接、标签、标题、描述均作 HTML 转义。
  - 导入的请求体上限为 16 MiB，超过返回 413 `request_too_large`。媒体类型不符返回 415 `unsupported_media_type`。缺少文件字段或超过 20000 个带 `HREF` 的链接时返回 400 `invalid_request`。
  - 使用 `golang.org/x/net/html` 解析文件，在一个写事务中创建书签、合并标签和写入可选的快照任务。新建书签的初始快照任务以 `create` 触发，提交后唤醒 worker。导入时忽略文件中的时间戳，避免新导入的书签立即集中到期。
- 标签接口：`PATCH /api/tags/{id}` 返回 `{id,name,count,merged}`。`merged` 为 true 时，返回的是被并入的已有标签，`id` 与请求的不同。
- 认证接口：setup 的 token 错误返回 403，已设置返回 409。登录失败返回 401，限速返回 429 和 `Retry-After`。改密码时当前密码错误返回 403，因为此时已登录。`/api/auth/status` 的响应是 `{setup_required, authenticated, username?}`。
- **SPA 回退**，只对 GET 和 HEAD 生效：
  1. 路径在 dist 中存在，就直接返回文件。
  2. 否则，路径是 `/api`、`/assets`、`/archive` 或以它们加 `/` 开头，或最后一段包含 `.`（例如 `/favicon.ico`），返回 404。
  3. 其他路径返回 index.html。
- 缓存：index.html 用 `Cache-Control: no-cache`，`/assets/*`（文件名带哈希）用 `public, max-age=31536000, immutable`。
- 用自写 handler 加 `http.ServeContent` 提供文件，不用 `http.FileServerFS`，避免目录列表和 `/index.html` 重定向。

## 10. 前端

- **技术选型**：
  - React + TypeScript + Vite。Tailwind v4 使用 `@tailwindcss/vite`，CSS 里写 `@import "tailwindcss"`。
  - 路由用 react-router（`BrowserRouter`）。
  - 数据请求用 TanStack Query：缓存、写后失效，以及任务排队或运行时用 `refetchInterval: 2000` 轮询状态。
  - 不用 Redux、Zustand、组件库或表单库。图标可选 lucide-react。UI 文案直接写中文。
- **API 封装**：`src/api/client.ts`，相对路径 `fetch`，统一处理 JSON 和错误。导入使用 `FormData`，由浏览器设置带 boundary 的 `Content-Type`。收到 401 时跳转 `/login`。
- **路由**：
  - `/login`、`/setup`
  - `/`：书签列表，包括搜索框、标签侧栏、卡片（缩略图、标题、域名、标签、正文匹配片段、摘要片段、最后快照时间、任务状态）和"新建书签"对话框。正文匹配片段以纯文本显示，版本时间链接到命中的快照。
  - `/bookmarks/:id`：编辑字段、标签、自动更新间隔，最新摘要（含"重新生成"），快照时间线，"立即快照"按钮。
  - `/bookmarks/:id/snapshots/:sid`：查看器。分"页面存档（sandbox iframe）/ 截图 / 正文 / 摘要"四个标签页，可切换上一版或下一版、打开原网址、下载 MHTML。
  - `/tags`：重命名、删除标签。
  - `/jobs`：任务列表，显示任务类型（快照/摘要），按状态筛选，失败的可以重试，有活跃任务时轮询刷新。
  - `/settings`：快照默认间隔、浏览器内核、网络代理、自动摘要开关、LLM 配置和测试、书签导入导出、插件令牌、修改密码。新建令牌后在页面上显示一次明文并提供复制按钮，离开或刷新后不再显示。导出通过同源下载链接，导入成功后使书签和标签查询失效，选择立即抓取时也使任务查询失效。
- **主要组件**：`Layout`、`BookmarkCard`、`BookmarkForm`、`TagInput`（基于 `/api/tags` 自动补全）、`SnapshotTimeline`、`ArchiveFrame`（固定 sandbox 属性）、`SummaryPanel`、`JobStatusBadge`、`Pagination`。

## 11. 配置

优先级为 flag > 环境变量 > 默认值。用标准库 `flag`，不用 cobra，不支持配置文件。

**启动参数**（进程级，与部署环境相关）：

| 参数 | 环境变量 | 默认值 |
|---|---|---|
| `--listen` | `AMBER_LISTEN` | `127.0.0.1:8080` |
| `--data-dir` | `AMBER_DATA_DIR` | `./data`（目录权限 0700，数据库 0600） |
| `--chrome-path` | | 空，优先使用 Amber 下载的版本，再依次在 PATH 寻找独立 Headless Shell、系统 Chromium 或 Chrome；显式路径优先 |
| `--snapshot-concurrency` | | 2 |
| `--dev` | | 关。开发模式：自动更新间隔下限放宽到 1 分钟，调度每 10 秒检查一次，启动时打印警告。`make dev-api` 默认带上，不要用于生产 |
| `--allow-private-network` / `--allowed-hosts` | `AMBER_ALLOW_PRIVATE_NETWORK` / `AMBER_ALLOWED_HOSTS` | 拦截私有地址 |
| `--trust-proxy` | | 关 |
| `--cookie-secure` | | auto |
| `--user-agent` | | 普通 Chrome UA |
| | `AMBER_LLM_API_KEY` | 空（只提供环境变量，不提供命令行参数，避免通过 `ps` 或 `/proc/*/cmdline` 泄露） |

**运行时设置**（存在 SQLite 的 settings 表，在 UI 中修改）：全局快照间隔、出站代理（`proxy_url`）、自动摘要开关、LLM 的 base URL、模型、key、最大输入字符数、摘要语言（默认简体中文）、摘要提示词。

库里的出站代理地址无效时，服务记录警告并按未配置处理。设置接口仍会脱敏显示能解析出主机的地址，便于修正。

**LLM key 的存放**：key 不能包含控制字符（换行、制表符、NUL 等），否则请求头非法；设置页保存时返回 400，环境变量里有则启动报错退出。

- 默认明文存在 settings 表，依赖数据目录权限保护。加密密钥只能放在同一台机器上，加密只是形式。
- 设置了 `AMBER_LLM_API_KEY` 时以它为准，UI 显示"由环境变量提供"且不可编辑。
- 任何 API 都不返回完整 key，日志里也不记录。

## 12. 构建、开发与测试

### Makefile 目标

- `web-install`：`cd web && pnpm install --frozen-lockfile`
- `web-build`：`cd web && pnpm build`
- `build`：先 `web-build`，再 `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/amber ./cmd/amber`
- `ensure-dist`：`web/dist/index.html` 不存在时写占位 index.html
- `test`：先 `ensure-dist`，再 `go test ./...`，再 `cd web && pnpm typecheck && pnpm test`
- `test-chrome`：先构建发布二进制，再以 `AMBER_TEST_CHROME=1` 运行浏览器抓取及完整服务测试
- `lint`：`gofmt -l`、`go vet ./...`、`pnpm lint`
- `dev-api`：`go run ./cmd/amber --data-dir ./data-dev --dev`
- `dev-web`：`cd web && pnpm dev`
- `image`：`$(CONTAINER) build --build-arg VERSION=$(VERSION)`，打 `$(IMAGE):$(VERSION)` 和 `$(IMAGE):latest` 两个标签。`CONTAINER` 默认 `docker`，可传 `podman`。`IMAGE` 默认为 `amber`。本机 `go env GOPROXY` 有值时作为 `GOPROXY` 构建参数传入，也可以用 `make image GOPROXY=...` 覆盖

### 容器镜像

`Dockerfile` 分三阶段：`node:24-trixie-slim` 用 corepack 启用 `packageManager` 声明的 pnpm 版本构建前端；`golang:1.27.1-trixie` 用与 `build` 目标相同的参数编译，版本号通过 `ARG VERSION` 传入（构建上下文不含 `.git`）；运行阶段基于 `debian:trixie-slim`。

- 前端和 Go 构建阶段都使用 `BUILDPLATFORM`，Go 根据 `TARGETOS` 和 `TARGETARCH` 交叉编译。运行阶段按目标架构构建，跨架构时只有安装系统依赖和创建用户的 `RUN` 步骤通过 QEMU 执行。本地单架构构建使用同一个构建和目标平台。
- 运行阶段安装 Debian 的 `chromium-headless-shell`（有安全更新，可执行文件在 PATH 中，`browserPath` 自动找到）、`ca-certificates` 和 `fonts-noto-cjk`。没有中文字体时截图里的中文显示为方块。
- 以固定 UID/GID 10001 的非 root 用户和组 `amber` 运行，主目录为 `/home/amber`，入口为 `/usr/local/bin/amber`。保留 Chromium 沙箱，不加 `--no-sandbox`。
- `AMBER_LISTEN=0.0.0.0:8080`、`AMBER_DATA_DIR=/data`，`/data` 声明为卷，属主 10001，权限 0700。挂载宿主目录时，目录属主要是 10001，或用 `--user` 指定与宿主目录属主一致的 UID。
- 不设 HEALTHCHECK，镜像里没有 curl，也不为此增加子命令。
- 镜像不自动更新 Chromium，需要定期重建拿到安全更新。
- `.dockerignore` 排除 `.git`、`.claude`、`node_modules`、`dist`、`bin`、数据目录和文档。

### GitHub 发版

推送 `v*` 版本 tag 会触发 `.github/workflows/release.yml`，同一 tag 的运行由 concurrency 分组。流程包含三个 job。

- `test` 安装前端依赖，运行 `make test` 和 `make lint`。两项都通过后，`release` 和 `image` 可以并行运行。
- `release` 只构建一次前端，再用 tag 作为版本号交叉编译 Linux 和 macOS 的 amd64、arm64 版本，以及 Windows amd64 版本。发布包名为 `amber_<tag>_<os>_<arch>`，内含可执行文件、`LICENSE` 和 `README.md`。Windows 用 `.zip`，其余用 `.tar.gz`。浏览器插件打包为 `amber-extension_<tag>.zip`，所有压缩包的校验值写入 `SHA256SUMS`。
- `release` 用 `.github/scripts/release-notes.sh` 根据版本间的提交生成 Release 正文。含 `-` 的 tag 标为预发布，正式版的更新说明以此前的正式版为起点。
- `image` 向 `ghcr.io/rehtt/amber-bookmarks` 推送包含 `linux/amd64` 和 `linux/arm64` 的镜像。正式版发布完整版本、主次版本和 `latest` 标签，预发布镜像保留含预发布后缀的完整版本标签。

### 开发模式

Vite 跑在 5173，`server.proxy` 把 `/api`、`/archive` 和 `/healthz` 转发到 `http://127.0.0.1:8080`。保持默认的 `changeOrigin: false`，这样转发过去的 Host 仍是 `localhost:5173`，与浏览器发出的 Origin 一致，`CrossOriginProtection` 能通过，cookie 也落在 5173 下。

### Go 单元测试（不需要 Chrome）

- store：在 `t.TempDir()` 里建真实 SQLite，跑真实迁移。测试 CRUD、级联删除、迁移重复执行无副作用。
- jobs：领取、重试退避、不可重试错误、`running` 状态恢复、`uq_jobs_active` 去重。
- 调度器：注入时钟，测试继承、覆盖、关闭三种间隔。
- snapshot：MHTML 转换和清洗。用 Chrome 生成的 `.mhtml` 样本提交在 testdata 里，再加上手写的恶意样本。
- 去重逻辑：快照 worker 依赖 `Capturer` 接口，测试里换成假实现。
- httpapi：
  - SPA 回退表驱动测试：`/api/x` 返回 JSON 404，`/assets/missing.js` 返回 404，`/favicon.ico` 返回 404，`/bookmarks/1` 返回 index.html。
  - 存档响应头必须包含 CSP sandbox。
  - 未登录返回 401。
  - 跨源 POST 被拒绝。
- auth：哈希验证、会话过期、限速。
- netguard：IP 分类表。代理拒绝 127.0.0.1，允许名单生效。
- llm：用 httptest 模拟服务，覆盖请求格式、截断和错误分类。
- jobs（摘要）：假 `Summarizer`，覆盖自动入队与不入队的各种条件、手动对历史版本生成、重试退避、快照或书签在生成中被删、设置损坏时拒绝工作。
- httpapi（摘要）：设置的部分更新与 key 脱敏、环境变量 key、损坏设置、测试连接（成功、401、非法地址）、手动触发的 202、404、409，以及摘要在详情、快照和列表里的返回。

### 需要 Chrome 的测试

- `make test-chrome` 对 PATH 中可用的独立 Shell 和系统 Chromium 分别执行抓取用例。可用 `AMBER_TEST_CHROME_PATH` 固定可执行路径。普通测试只编译这些用例。
- 受控样页覆盖 JS、滚动懒加载、主文档重定向、附件和策略拒绝。服务测试用独立数据目录启动构建产物，在浏览器中验证新建、轮询、去重、版本切换、离线重开和删除，并在抓取途中终止服务后用同一数据目录重启。

### 前端

`tsc --noEmit` 加 ESLint，Vitest 只覆盖 API 封装和工具函数。不做 Playwright E2E。

## 13. 分阶段实施

- **阶段 0：骨架**
  - 内容：go.mod、cmd、web 脚手架（Vite + React + Tailwind）、embed、SPA 回退、`/healthz`、Makefile。同时把实际命令补进 CLAUDE.md。
  - 验证：`make build` 只产出一个二进制。拷到空目录运行，用 curl 验证回退规则和各路径的 404。`make test` 通过。
- **阶段 1：认证、书签和标签 CRUD、LIKE 搜索、列表和详情页**
  - 验证：单测。在 UI 中走完首次 setup、登录、增删改查。用 curl 带 `Origin: http://evil` 发 POST，期望 403。
- **阶段 2：手动快照、持久化队列、SSRF 代理、存档查看器**
  - 验证：`make test-chrome`。手动抓取静态博客、SPA 和懒加载图片站点各一个。按第 6 节第 6 条做恶意页面验证。收藏 `http://127.0.0.1:8080/` 应被拦截。抓取中途 kill 进程，重启后任务能恢复。
- **阶段 3：定时自动更新、每书签覆盖间隔、重试、设置页和任务列表**
  - 验证：用注入时钟的单测。用 `--dev`（`make dev-api`）把书签间隔设成 1 分钟，观察连续抓取和"未变化"去重。断网验证退避重试，失败后在任务页重试。
- **阶段 4：LLM 摘要**（自动和手动，关联快照版本）
  - 验证：httptest 单测。配置真实端点后点"测试连接"。新快照自动生成摘要（列表卡片不刷新页面就出现片段），未变化时不生成。对历史版本重新生成摘要。把 key 改错，任务因 401 直接失败不重试，任务页能看到原因。用 `AMBER_LLM_API_KEY` 启动，设置页显示“由环境变量提供”且不可编辑。超长正文触发截断，摘要旁显示“内容已截断”。把库里的 `llm_max_input_chars` 改成非数字，设置页仍能打开并显示警告，保存一次后恢复。
- **阶段 5：Netscape 书签 HTML 导入导出和快照正文全文搜索**
  - 先实现导入导出的后端和接口测试，再接入前端。全文搜索用 FTS5，已确认 `modernc.org/sqlite v1.64.0` 支持 FTS5 和 trigram，能匹配中文子串。
  - 每个书签只保留最近 N 个版本暂缓。
  - 验证：单测覆盖文件夹转标签、重复 URL 合并、导出转义和往返、FTS 索引随插入和删除同步、FTS5 运算符和特殊字符不报错。用阶段 4 的程序建一个带快照的库，换新程序启动，`user_version` 变为 3 且 `backups/` 下有备份，能搜到旧快照独有的中文词，片段指向那个版本。用 curl 导入嵌套文件夹的文件，带 `Origin: http://evil` 时返回 403，导出响应是带日期文件名的附件。

- **阶段 6：容器镜像**
  - 内容：`Dockerfile`、`.dockerignore`、Makefile 的 `image` 目标，见第 12 节。
  - 验证：`make test`、`make lint` 不受影响。`make image CONTAINER=podman` 成功。分别用具名卷和宿主目录挂载启动：`/healthz` 返回 200，日志里有 setup token，完成 setup 和登录，抓取一个中文公网页面成功且截图中文正常，`exec` 进容器运行 `amber passwd --data-dir /data` 可用。同一个卷再启动第二个容器时被单实例锁拒绝。

- **阶段 7：浏览器插件**
  - 内容：迁移 0004 和令牌鉴权、令牌管理接口、`lookup` 和 `uploads` 接口、设置页令牌管理、`extension/`，见第 7、9、14 节。
  - 验证：单测覆盖令牌鉴权分流（无效令牌不回退 cookie、白名单外 403、带 cookie 的跨站请求仍被拒）、上传的大小与格式校验、去重、URL 已变化时拒绝、书签被删时清理目录、`passwd` 吊销令牌。用真实 Chromium `saveAsMHTML` 生成的样本放进 testdata，验证能转换。在 Chromium 加载解压的插件，对公开页面和需要登录的页面分别执行新建并插件抓取，在查看器里离线查看。
- **阶段 8：服务器抓取附带 Cookie、Firefox 支持**
  - 内容：`POST /api/bookmarks/{id}/snapshots` 的 `cookies`、Runner 内存 Cookie、Capturer 注入 Cookie、插件的 Cookie 选项和 Firefox 兼容，见第 14 节。
  - 验证：单测覆盖 Cookie 校验（数量、大小、域不匹配）、运行中 409、排队中改为 extension、先写内存再入队、Cookie 丢失时不可重试失败、任务结束清理。`make test-chrome` 用需要 Cookie 才返回正文的受控样页验证注入生效，且下一个任务看不到该 Cookie。用容器中的 Firefox ESR 载入插件，对需要登录的本地样页执行服务器抓取附带 Cookie，存档包含登录后的内容。
- **阶段 9：服务器抓取附带完整登录状态**
  - 内容：Cookie 范围从当前网址扩到可注册域名（`GET /api/cookie-scope`、同站校验），附带页面 localStorage、sessionStorage 和 User-Agent，Runner 内存保存登录状态，Capturer 注入，见第 14 节。
  - 验证：单测覆盖可注册域名计算（普通域名、多级公共后缀如 `co.uk`、私有后缀如 `github.io`、IP、单标签主机）、同站 Cookie 接受、跨站和公共后缀 Cookie 拒绝、数量和总大小上限、storage 的 origin 校验与大小上限、UA 字符校验、只带 UA 或只带 storage 也走 extension、丢失时报"登录状态已丢失"。`make test-chrome` 用受控样页验证：依赖兄弟子域名 Cookie 的页面、依赖 `path=/api` Cookie 的接口、依赖 localStorage token 的页面、服务端看到的 UA，均拿到登录后内容，且下一个任务看不到这些状态。

## 14. 浏览器插件

### 插件（`extension/`）

- 插件名为 Amber，使用 Manifest V3，纯 JS、HTML、CSS，不引入依赖和构建步骤。文件：`manifest.json`、`background.js`（service worker）、`common.js`（API 请求和注入页面的读取函数）、`popup.html/js`、`options.html/js`、`style.css`、`icons/`、`README.md`（安装说明）。同一份代码同时用于 Chromium 和 Firefox，最低 Chrome 121、Firefox 140（ESR）。
- Firefox 兼容：
  - `background` 同时写 `service_worker` 和 `scripts`（Chrome 121 起忽略 `scripts`，Firefox 只认 `scripts`），`type: "module"`。`browser_specific_settings.gecko` 写固定 id `amber@extension.local` 和 `strict_min_version`。
  - 统一用 `chrome.*` 命名空间（Firefox 也提供）。以 `chrome.pageCapture` 是否存在判断能否插件抓取，不能时隐藏该选项，默认服务器抓取。
  - Firefox 没有 `pageCapture` 权限，manifest 里的该项会被忽略并给出警告，不影响载入。
- 权限：`activeTab`、`pageCapture`、`scripting`、`storage`、`cookies`。`optional_host_permissions` 为 `*://*/*`（Chromium 只允许申请被声明模式覆盖的模式，分开写 http 和 https 无法覆盖 `*://*.{scope}/*`），选项页保存时用 `chrome.permissions.request` 只申请所填后端的主机权限（需要用户手势，所以在保存按钮的点击里调用）。Firefox 的主机权限匹配模式只写协议和主机名，适用于后端和当前页面的授权。实际请求仍使用原地址及其端口。
- 配置存在 `chrome.storage.local`：`server`（规范化为 origin，不带路径）、`token`、上次选择的快照方式、是否附带登录状态（键名沿用 `sendCookies`）。
- 选项页保存时调用 `GET /api/tags` 检查连接和令牌。后端是 `http:` 且主机不是 `localhost`、`127.0.0.1`、`[::1]` 时显示明文传输警告。
- 弹窗打开时调用 `GET /api/bookmarks/lookup`。已收藏时显示书签信息和"保存快照"按钮；未收藏时显示表单。表单的标题、描述用 `chrome.scripting.executeScript` 从页面取，标签用 `/api/tags` 做 `datalist` 补全。
- 抓取和上传在 `background.js` 里执行，弹窗通过 `chrome.runtime.sendMessage` 发起，关闭弹窗不中断。
  1. `executeScript` 读 `document.title`、meta description、`document.body.innerText`（按码点截到 200,000 个字符）。
  2. `chrome.tabs.captureVisibleTab` 截可见区域，JPEG 质量 80。用 `createImageBitmap` 和 `OffscreenCanvas` 缩到宽 384 生成缩略图，JPEG 质量 80。
  3. `chrome.pageCapture.saveAsMHTML({tabId})` 得到 MHTML。
  4. 新建书签时 `snapshot_now=false`，再上传；已有书签直接上传。选"服务器抓取"且不附带 Cookie 时，新建用 `snapshot_now=true`，已有书签调用 `POST /api/bookmarks/{id}/snapshots`。
- 服务器抓取附带登录状态：
  1. 弹窗打开时对 http(s) 页面调用 `GET /api/cookie-scope` 得到可注册域名 `scope`。失败时 `scope` 为空，退回只按当前网址读取 Cookie。
  2. 在弹窗 submit 处理器调用 `event.preventDefault()` 后、任何 `await` 前，同步调用 `chrome.permissions.request` 申请主机权限（Firefox 只在用户事件处理器内同步调用时认为有用户手势）。`scope` 是域名时申请 `*://*.{scope}/*`（同时匹配 `scope` 本身和所有子域名）；`scope` 为空、是 IP 或单标签主机时申请当前页面的模式（`hostPermissionPattern`）。`cookies` API 读取需要主机权限，`activeTab` 不够。拒绝时报错，不发请求。
  3. background 读取 Cookie：有域名 `scope` 时用 `chrome.cookies.getAll({domain: scope, storeId})`（`scope` 及其子域名、所有路径），否则 `getAll({url: 标签页 URL, storeId})`。含 HttpOnly。`storeId` 取标签页所在的 Cookie 存储：Firefox 用 `tab.cookieStoreId`（容器标签页、隐私窗口各自独立），Chrome 用 `chrome.cookies.getAllCookieStores()` 找包含该 tab 的存储。Firefox 开启第一方隔离时需带 `firstPartyDomain`，按需处理。
  4. 用 `executeScript` 在主框架读取 `location.origin` 和 localStorage、sessionStorage 的全部键值。origin 与标签页 URL 的 origin 不同、注入失败时不附带 storage。键和值的 UTF-8 总字节超过 10 MiB 时不附带 storage，结果消息注明"页面存储过大，未附带"。
  5. `user_agent` 取 background 的 `navigator.userAgent`。
  6. 新建书签用 `snapshot_now=false`，然后 `POST /api/bookmarks/{id}/snapshots`，body 为 `{"cookies":[...],"storage":{...},"user_agent":"..."}`，勾选时总是带 body。
- 弹窗显示进度和结果（新版本、内容未变化、失败原因），并提供书签详情页链接 `{server}/bookmarks/{id}`。

### 服务器抓取附带登录状态

`POST /api/bookmarks/{id}/snapshots` 可选 body：

```json
{
  "cookies": [{"name","value","domain","path","secure","http_only","same_site","expires","host_only"}],
  "storage": {"origin": "https://a.example.com", "local": {"k": "v"}, "session": {"k": "v"}},
  "user_agent": "Mozilla/5.0 ..."
}
```

三项都可选。不带 body 或三项都为空时行为与原来一致；任一项非空即为附带登录状态的抓取（`trigger=extension`）。请求体上限 32 MiB。

- 可注册域名（`snapshot.CookieScope`）：主机先经 `cookieHost` 规范化（IDNA ASCII、IP 规范形式）。IP 返回自身。否则用 `golang.org/x/net/publicsuffix.EffectiveTLDPlusOne`（含私有后缀，`foo.github.io` 返回自身），出错（主机本身是公共后缀或单标签如 `localhost`）时返回主机自身。`GET /api/cookie-scope` 返回同一个值。
- 同站判断：书签主机是 IP 时要求与之完全相同；否则对象的域名等于书签主机的可注册域名或以 `.` + 它结尾。
- Cookie 校验：最多 1000 个，每个 `name`+`value` 不超过 4096 字节，全部 `name`+`value` 合计不超过 1 MiB。名称和值不能含控制字符、`;`。`same_site` 取 `strict`、`lax`、`none` 或空（插件把 `no_restriction` 映射为 `none`，`unspecified` 映射为空）。`domain` 去掉前导点后必须与书签同站，否则 400。`path` 必须以 `/` 开头。`expires` 为整数 Unix 秒（插件对 `expirationDate` 取整），缺省为会话 Cookie。
- storage 校验：`origin` 必须是 `http`/`https` 的纯 origin（`scheme://host[:port]`，无路径、查询、片段、用户信息），且主机与书签同站。`local` 和 `session` 的键值 UTF-8 字节合计不超过 10 MiB，条目合计不超过 10000。
- `user_agent` 校验：1 到 512 字节，只允许可打印 ASCII（0x20 到 0x7E）。
- 写入 Cookie 的映射：`host_only=true` 的 Cookie 用 CDP CookieParam 的 `url` 设置（`secure` 时为 `https://{domain}{path}`，否则 `http://`），不传 `domain`。否则会变成域 Cookie，`__Host-` 前缀的 Cookie 会被 Chrome 拒绝。`host_only=false` 时传 `domain`（带前导点）。其余字段照搬，`same_site` 映射为 `Strict`/`Lax`/`None`。
- 写入 storage：导航前用 `Page.addScriptToEvaluateOnNewDocument` 注入脚本，导航完成（`NavigateResponse` 返回）后用 `Page.removeScriptToEvaluateOnNewDocument` 移除，避免之后的页面内跳转覆盖页面自己写入的值。脚本先判断 `location.origin === origin`，不同时什么也不做；相同时在 `try` 里逐项 `localStorage.setItem`、`sessionStorage.setItem`。数据以 `[[key,value],...]` 数组用 `json.Marshal` 嵌入脚本，不用对象字面量（避免 `__proto__` 之类的键改原型）。
- User-Agent：有 `user_agent` 时，该任务的 `Emulation.setUserAgentOverride` 用它代替配置的 UA，`Accept-Language` 不变。
- 入队：以 `trigger=extension` 手动入队（与 `EnqueueManual` 相同的 upsert，但触发方式写 `extension`）。已有 `running` 任务时返回 409 `capture_running`，不修改任何东西（包括内存里的登录状态）。已有 `queued` 任务时把它改成 `extension` 并立即执行，返回原来的 job id。
- 登录状态存放：`jobs.Runner` 内存中 `map[jobID]{bookmarkID, snapshot.LoginState}`，由一把互斥锁保护。入队方法由 Runner 提供：在这把锁内完成"入队 → 得到 job id → 写入 map（覆盖同 id 的旧值）"。worker 领到 `trigger=extension` 的任务后也在这把锁内读取，所以即使领取发生在提交和写入之间，也会等写入完成。任务进入最终状态（done 或最终失败）时按 job id 删除，书签删除时按 bookmarkID 删除。重试期间保留。按 job id 存，旧任务的清理不会删掉同一书签新任务的登录状态。
- 执行：worker 领到 `trigger=extension` 的快照任务时按 job id 取出登录状态，并按当时的书签 URL 重新校验（书签 URL 可能已被编辑）。取不到（服务重启丢失）时直接记为不可重试失败，`last_error` 为"登录状态已丢失，请在插件中重新抓取"。取到时传给 `Capturer`，在任务独立的浏览器上下文中导航前用 `Network.setCookies` 写入 Cookie、注入 storage 脚本、设置 UA。上下文关闭时这些状态随之销毁，不进入其他任务。
- 不记录登录状态内容：日志、错误信息、任务表都不出现 Cookie 值、storage 键值和 UA。
- 快照版本的 `trigger` 沿用任务的 `extension`，`http_status` 为真实状态码。SSRF 策略不变。
- 前端区分抓取方式：快照 `trigger=extension` 且 `http_status=0` 为插件抓取上传；`trigger=extension` 且 `http_status` 非 0 为附带登录状态的服务器抓取；其余触发方式都是服务器抓取。任务表中只有服务器抓取，`trigger=extension` 即附带登录状态。
- 已知无法覆盖：跨站单点登录（Cookie 在其他可注册域名下）、会话绑定 IP、对无头浏览器的识别。

### 上传接口

`POST /api/bookmarks/{id}/uploads`，`multipart/form-data`：

| 字段 | 内容 | 上限 |
|---|---|---|
| `bookmark_url` | 插件看到的书签 URL，必须与当前书签 URL 完全相同，否则 409 `url_changed` | 8 KiB |
| `final_url` | 标签页的 URL，只允许 http(s)，作为存档的基准 URL 和 `final_url` | 8 KiB |
| `title`、`description` | 页面 title 和 meta description，用于补全空字段 | 与书签字段的上限相同，超出时截断 |
| `inner_text` | 正文提取失败时的兜底 | 1 MiB |
| `mhtml` | `saveAsMHTML` 的输出 | 160 MiB，主文档 32 MiB（沿用 `ParseMHTML` 的上限） |
| `screenshot` | JPEG，以 `FF D8 FF` 开头 | 16 MiB |
| `thumb` | JPEG，以 `FF D8 FF` 开头 | 2 MiB |

- 请求体总上限 200 MiB，超过返回 413。用 `MultipartReader` 逐个读取字段，每个字段单独限长。未知字段或缺少必填字段返回 400。
- 处理与服务器抓取共用 `ParseMHTML`、`Convert`、`ExtractText`、`ContentHash` 和 `Files.Stage`。正文提取的 HTML 取 MHTML 主文档。MHTML 解析或转换失败返回 422 `invalid_archive`。
- 一次只处理一个上传（容量为 1 的信号量，按请求 context 等待），避免多个 160 MiB 的 MHTML 同时在内存中。
- 落盘后调用 `store.SaveUploadedSnapshot`：在一个写事务中确认书签存在且 URL 与 `bookmark_url` 相同，与最新版本比较哈希，按需插入版本（`trigger=extension`，`http_status=0`），补全空的标题和描述，更新检查时间并清空 `last_error`，按设置在同一事务里入队自动摘要。它复用 `CompleteSnapshot` 用到的 `insertVersion` 和 `updateAfterCapture`，但不绑定任务。内容未变化、URL 不一致、书签不存在或事务失败时删除刚提交的目录。
- 不经过任务队列，所以不出现在任务页。与服务器抓取任务并发时各自按哈希去重，最坏结果是多出一个版本。
- 书签在上传期间被删除时，事务因书签不存在失败，接口返回 404 并删除目录。删除先删库再删 `snapshots/{id}/`，残留的空目录由启动清理处理。

## 明确不做

多用户、PDF 等非 HTML 内容抓取（明确报错）、版本间可视化 diff、向量检索和 RAG、流式 LLM 输出、配置文件、独立存档域名、数据加密存储、外部队列或 Redis、ORM 或 sqlc、i18n。
