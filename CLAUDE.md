# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## 项目状态

网络书签项目。已完成阶段 0（骨架）、阶段 1（认证、书签和标签 CRUD、LIKE 搜索、列表和详情页）、阶段 2（手动快照、持久化队列、SSRF 代理和存档查看器）、阶段 3（定时自动更新、设置页和任务页）以及阶段 4（LLM 摘要）。后续阶段见 `ARCHITECTURE.md` 第 13 节。

技术栈：后端 Go，前端 React + Vite + Tailwind CSS，前端依赖和构建脚本由 pnpm 管理。

## 常用命令

| 命令 | 作用 |
|---|---|
| `make web-install` | 安装前端依赖（`pnpm install --frozen-lockfile`） |
| `make build` | 先构建前端，再编译出唯一产物 `bin/bookmark`（`CGO_ENABLED=0`） |
| `make test` | `go test ./...`，再跑前端 `typecheck` 和 `test`。`web/dist` 缺失时自动写占位页 |
| `make test-chrome` | 构建服务，运行真实浏览器抓取和查看器测试；通过 PATH 或 `BOOKMARK_TEST_CHROME_PATH` 提供浏览器 |
| `make lint` | `gofmt -l`、`go vet ./...`、`pnpm lint` |
| `make dev-api` | 运行后端，监听 `127.0.0.1:8080`，数据目录 `./data-dev`，带 `--dev`（自动更新间隔下限 1 分钟，调度每 10 秒检查一次） |
| `make dev-web` | 运行 Vite 开发服务器（5173），把 `/api`、`/archive`、`/healthz` 转发到 8080 |

- 全新 clone 先运行 `make web-install`，之后 `make build`、`make test`、`make lint` 才能跑通（它们都要用 `web/node_modules`）。
- 单个 Go 测试：`go test ./internal/httpapi -run TestSPA`
- 前端单项：`cd web && pnpm typecheck`、`pnpm lint`、`pnpm test`
- 运行二进制：`bin/bookmark [serve] [--listen ADDR] [--data-dir DIR] [--trust-proxy] [--cookie-secure auto|true|false]`，`bin/bookmark version` 输出版本。
- 快照浏览器按需启动。使用 `--chrome-path PATH` 指定，或在 PATH 中安装独立 Headless Shell 或系统 Chromium。默认 2 个并发任务，可用 `--snapshot-concurrency N` 调整。仅抓取指定内网站点时可用 `--allowed-hosts HOST,CIDR`。
- LLM 摘要在设置页配置。API key 也可以用环境变量 `BOOKMARK_LLM_API_KEY` 提供（没有命令行参数），设置后设置页只读。
- 首次启动时服务在日志里打印一次性 setup token，用它在 `/setup` 页设置用户名和密码。
- 重置密码：`bin/bookmark passwd --data-dir DIR`。终端里会无回显地读两次密码，管道输入则每行读一个值（库里还没有账号时，第一行是用户名）。重置后所有会话失效。
- 开发时在浏览器打开 `http://localhost:5173`，不要直接打开 8080，否则看到的是上次构建嵌入的前端。

## 注意事项

- `web/dist` 由构建生成且被 gitignore。`go build`、`go vet` 需要它存在，缺失时先运行 `make ensure-dist`。
- `typescript` 固定在 6.x：typescript-eslint 目前不支持 TypeScript 7，升级前先确认。
- `internal/httpapi` 用 `mux.Handle("/", spa)` 而不是 `"GET /"`，因为后者与 `"/api/"` 冲突，会让 `ServeMux` 在注册时 panic。方法限制在 SPA handler 内处理。

## 功能约束

- 开发或修改功能前，先阅读 `PROJECT.md`，按其中记录的功能范围和行为要求实现。
- 新增、调整或移除功能时，在同一次变更中同步更新 `PROJECT.md` 中对应的功能说明。

## 架构设计

- 技术方案见 `ARCHITECTURE.md`，包括目录结构、数据模型、快照流水线、任务调度、存档查看的安全措施、SSRF 防护、API 和分阶段实施顺序。
- `PROJECT.md` 只写功能和行为，不写技术实现。技术实现写在 `ARCHITECTURE.md`。
- 修改架构、数据模型或接口时，在同一次变更中同步更新 `ARCHITECTURE.md`。

## 架构约定

- 单一可执行文件部署：Go HTTP 服务同时提供前端页面、静态资源和 API。
- 发布流程：先用 pnpm 运行 Vite 生产构建，再编译 Go 后端。构建出的 HTML、JS、CSS 通过 `//go:embed` 嵌入可执行文件，部署时只分发该文件。
- 前端用同源相对路径调用 API，不写死主机名或端口。
- 若前端使用客户端路由，回退到 `index.html` 的逻辑必须保留 API 路径和静态资源路径各自的 404 响应，不能把这两类请求的 404 也回退成 `index.html`。
