# 网络书签项目

后端使用 Go，前端使用 React、Vite 和 Tailwind CSS，前端依赖和构建脚本由 pnpm 管理。

## 功能约束

开发或修改功能前，先查阅 [PROJECT.md](./PROJECT.md)，按其中记录的功能范围和行为要求实现。新增、调整或移除功能时，在同一次变更中同步更新对应的功能说明。

## 架构设计

技术方案记录在 [ARCHITECTURE.md](./ARCHITECTURE.md)，包括目录结构、数据模型、快照流水线、任务调度、存档查看的安全措施、SSRF 防护、API 和分阶段实施顺序。实现前先查阅。修改架构、数据模型或接口时，在同一次变更中同步更新该文件。[PROJECT.md](./PROJECT.md) 只写功能和行为，不写技术实现。

## 构建与运行

- 发布时先用 pnpm 运行 Vite 的生产构建，再编译 Go 后端。使用 Go 的 `//go:embed` 将构建出的 HTML、JavaScript、CSS 等静态资源嵌入可执行文件。
- 运行时由同一个 Go HTTP 服务提供前端页面、静态资源和 API。部署时只需分发 Go 可执行文件。
- 常用命令（`make build`、`make test`、`make lint`、`make dev-api`、`make dev-web`）见 [CLAUDE.md](./CLAUDE.md)。
- 前端使用同源相对路径调用 API。若前端采用客户端路由，页面回退到 `index.html` 的逻辑应保留 API 和静态资源各自的 404 响应。

## 本地配置

- `.claude/` 是 Claude Code 的本地配置目录，例如 `settings.local.json`，可能含个人偏好或凭据，不提交到仓库。项目级的指引写在 [CLAUDE.md](./CLAUDE.md)，不要放进 `.claude/`。
