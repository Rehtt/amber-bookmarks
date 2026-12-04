# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## 项目状态

Amber（自托管网络书签与网页存档，仓库 `github.com/Rehtt/amber-bookmarks`，Go 模块路径 `github.com/rehtt/amber-bookmarks`）。已完成阶段 0（骨架）、阶段 1（认证、书签和标签 CRUD、LIKE 搜索、列表和详情页）、阶段 2（手动快照、持久化队列、SSRF 代理和存档查看器）、阶段 3（定时自动更新、设置页和任务页）、阶段 4（LLM 摘要）、阶段 5（Netscape 书签 HTML 导入导出、快照正文全文搜索）、阶段 6（容器镜像）阶段 7（浏览器插件：插件令牌、插件抓取上传，插件在 `extension/`）阶段 8（服务器抓取附带 Cookie、插件支持 Firefox）以及阶段 9（服务器抓取附带完整登录状态：整站 Cookie、页面存储、User-Agent）。"每个书签只保留最近 N 个版本"暂缓。各阶段说明见 `ARCHITECTURE.md` 第 13 节。

技术栈：后端 Go，前端 React + Vite + Tailwind CSS，前端依赖和构建脚本由 pnpm 管理。

## 常用命令

| 命令 | 作用 |
|---|---|
| `make web-install` | 安装前端依赖（`pnpm install --frozen-lockfile`） |
| `make build` | 先构建前端，再编译出唯一产物 `bin/amber`（`CGO_ENABLED=0`） |
| `make test` | `go test ./...`，再跑前端 `typecheck` 和 `test`。`web/dist` 缺失时自动写占位页 |
| `make test-chrome` | 构建服务，运行真实浏览器抓取和查看器测试；通过 PATH 或 `AMBER_TEST_CHROME_PATH` 提供浏览器 |
| `make image` | 构建容器镜像，`CONTAINER=podman` 可换用 podman |
| `make lint` | `gofmt -l`、`go vet ./...`、`pnpm lint` |
| `make dev-api` | 运行后端，监听 `127.0.0.1:8080`，数据目录 `./data-dev`，带 `--dev`（自动更新间隔下限 1 分钟，调度每 10 秒检查一次） |
| `make dev-web` | 运行 Vite 开发服务器（5173），把 `/api`、`/archive`、`/healthz` 转发到 8080 |

- 全新 clone 先运行 `make web-install`，之后 `make build`、`make test`、`make lint` 才能跑通（它们都要用 `web/node_modules`）。
- 单个 Go 测试：`go test ./internal/httpapi -run TestSPA`
- 前端单项：`cd web && pnpm typecheck`、`pnpm lint`、`pnpm test`
- 运行二进制：`bin/amber [serve] [--listen ADDR] [--data-dir DIR] [--trust-proxy] [--cookie-secure auto|true|false]`，`bin/amber version` 输出版本。
- 快照浏览器按需启动。使用 `--chrome-path PATH` 指定，或在 PATH 中安装独立 Headless Shell 或系统 Chromium。默认 2 个并发任务，可用 `--snapshot-concurrency N` 调整。仅抓取指定内网站点时可用 `--allowed-hosts HOST,CIDR`。
- 出站代理在设置页配置。
- 浏览器插件在 `extension/`，纯 JS 无构建步骤，在 Chromium 中“加载已解压的扩展程序”，在 Firefox 的 `about:debugging` 中临时载入 `manifest.json`。令牌在设置页创建。
- LLM 摘要在设置页配置。API key 也可以用环境变量 `AMBER_LLM_API_KEY` 提供（没有命令行参数），设置后设置页只读。
- 首次启动时服务在日志里打印一次性 setup token，用它在 `/setup` 页设置用户名和密码。
- 重置密码：`bin/amber passwd --data-dir DIR`。终端里会无回显地读两次密码，管道输入则每行读一个值（库里还没有账号时，第一行是用户名）。重置后所有会话失效，插件令牌全部吊销。
- 开发时在浏览器打开 `http://localhost:5173`，不要直接打开 8080，否则看到的是上次构建嵌入的前端。
- 发版：推送 `v*` tag 触发 `.github/workflows/release.yml`（测试、5 平台二进制、插件 zip、GHCR 多架构镜像）。Release 正文由 `.github/scripts/release-notes.sh` 按约定式提交前缀生成，发版前可用 `bash .github/scripts/release-notes.sh vX.Y.Z` 预览，所以提交信息要保持 `feat(scope): ...`、`fix: ...` 格式。

## 注意事项

- `web/dist` 由构建生成且被 gitignore。`go build`、`go vet` 需要它存在，缺失时先运行 `make ensure-dist`。
- `typescript` 固定在 6.x：typescript-eslint 目前不支持 TypeScript 7，升级前先确认。
- `internal/httpapi` 用 `mux.Handle("/", spa)` 而不是 `"GET /"`，因为后者与 `"/api/"` 冲突，会让 `ServeMux` 在注册时 panic。方法限制在 SPA handler 内处理。

## 分工：Claude 规划编排，Codex 实施

Claude（Opus）负责规划和编排，Codex（`gpt-6.2-sol`，推理强度 high）负责按计划写代码。

- Claude 负责：阅读 `PROJECT.md`、`ARCHITECTURE.md` 和相关代码，拆分任务，写出实施计划，把每一步交给 Codex，审查 Codex 的改动，运行验证，决定返工或进入下一步。
- Claude 不直接改业务代码和测试。文档（`CLAUDE.md`、`PROJECT.md`、`ARCHITECTURE.md`）的同步更新可以由 Claude 完成，也可以写进计划交给 Codex。
- 调用方式，在仓库根目录执行：

  ```sh
  codex exec -m gpt-6.2-sol -c model_reasoning_effort="high" \
    --sandbox workspace-write -C . -o /tmp/bookmark-codex-last.md - < /tmp/bookmark-codex-task.md
  ```

  任务较长时用 Bash 的 `run_in_background` 运行，结束后读 `-o` 指定的文件拿到 Codex 的最终答复。需要接着上一轮继续时用 `codex exec resume --last`。
- 交给 Codex 的任务说明要自包含，因为 Codex 看不到本次对话：写明目标、涉及的文件、需要遵守的约束（引用本文件和 `AGENTS.md` 的相关条目）、验收标准和要运行的验证命令（如 `make test`、`make lint`）。一次只交一个范围清楚的步骤。
- Codex 完成后，Claude 用 `git diff` 审查改动，自己跑 `make test` 和 `make lint`，不只依赖 Codex 的汇报。发现问题时把具体问题和期望的修改写成新的任务交回 Codex。
- 提交由 Claude 在审查和验证通过后完成，Codex 不提交。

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
