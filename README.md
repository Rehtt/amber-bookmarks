# Amber

> 像琥珀一样，把网页原样留住。

Amber 是一个自托管的书签管理与网页存档应用。收藏一个链接时，它用无头浏览器把页面完整保存下来：单文件 HTML 存档、原始 MHTML、整页截图和正文。之后还会定期重新抓取，留下页面的每一个历史版本。即使原网页改版或消失，你收藏的内容依然在。

整个服务是一个 Go 可执行文件，前端页面已嵌入其中，数据存放在 SQLite 和本地文件里，没有其他依赖（抓取时需要一个 Chromium）。

![书签列表](docs/screenshots/list.webp)

## 功能

- **完整存档**：由无头浏览器渲染后抓取，JavaScript 渲染的内容也能保存。每个版本包含资源内联的单文件 HTML、可下载的 MHTML、整页截图、缩略图和提取的正文。
- **历史版本**：可以按间隔自动重新抓取（全局默认 7 天，单个书签可以覆盖）。正文没有变化时不保存新版本，正文变化后保存新版本并保留全部历史。
- **全文搜索**：可以搜索标题、URL、描述、标签，以及所有历史快照的正文。命中正文时显示片段和对应版本。
- **LLM 摘要**：接入任意 OpenAI 兼容接口，新快照自动生成摘要，也可以对历史版本重新生成。摘要语言和提示词可以配置。
- **安全的存档查看器**：存档页面不能执行脚本、不能发起网络请求、不能访问本站会话。查看器提供页面存档、截图、正文、摘要四个标签页。
- **浏览器插件**：支持 Chromium 内核浏览器和 Firefox，一键收藏当前页面。需要登录才能看到的页面，可以用插件直接抓取已渲染的内容，也可以让服务器附带当前登录状态（Cookie、页面存储、User-Agent）去抓取。
- **导入导出**：支持 Netscape 书签 HTML，可以从各大浏览器导入，原来的文件夹转为标签。
- **安全默认值**：单管理员账号，首次设置需要日志里的一次性 token。默认禁止抓取内网地址（防 SSRF），需要时可以用允许名单放行。
- **一个文件部署**：单个静态链接的可执行文件，另有现成的容器镜像构建配置。

## 截图

| 全文搜索 | 书签详情：摘要与快照时间线 |
|---|---|
| ![全文搜索](docs/screenshots/search.webp) | ![书签详情](docs/screenshots/detail.webp) |

| 存档查看器 | 任务队列 |
|---|---|
| ![存档查看器](docs/screenshots/viewer.webp) | ![任务](docs/screenshots/jobs.webp) |

## 快速开始

### 下载预编译版本

按系统和架构下载压缩包，解压后运行 `./amber`（Windows 上运行 `.\amber.exe`）。[GitHub Releases](https://github.com/Rehtt/amber-bookmarks/releases)

服务器抓取可以使用系统 Chromium，也可以在[设置页下载浏览器内核](#浏览器内核)。

### 容器

```sh
docker run -d --name amber -p 8080:8080 -v amber-data:/data ghcr.io/rehtt/amber-bookmarks:latest
docker logs amber
```

也可以从源码构建镜像。

```sh
git clone https://github.com/Rehtt/amber-bookmarks.git
cd amber-bookmarks
make image                      # 或 make image CONTAINER=podman

docker run -d --name amber -p 8080:8080 -v amber-data:/data amber:latest
docker logs amber               # 找到一次性 setup token
```

镜像里自带 Chromium Headless Shell 和中文字体，以非 root 用户（UID 10001）运行。

### 从源码构建

需要 Go 1.27+、Node.js 和 pnpm。

```sh
make web-install    # 安装前端依赖
make build          # 产物为 bin/amber
bin/amber --listen 127.0.0.1:8080 --data-dir ./data
```

### 首次设置

1. 启动后，服务会在日志里打印一次性 setup token。
2. 打开 `http://localhost:8080/setup`，凭 token 设置管理员用户名和密码。
3. 在设置页按需配置出站代理、LLM 摘要，以及浏览器插件令牌。

忘记密码时运行 `amber passwd --data-dir DIR` 重置，同时会让所有会话失效、吊销所有插件令牌。

## 浏览器内核

在“设置 → 浏览器内核”查看服务器使用的浏览器。默认只在本地查找。可手动下载 Google 官方 [Chrome for Testing](https://googlechromelabs.github.io/chrome-for-testing/) 的 Chrome Headless Shell 稳定版，或开启“缺少浏览器内核时自动下载”，让首次缺少浏览器的服务器抓取下载后继续。下载使用设置页的网络代理，留空时沿用环境变量代理。

Amber 优先使用 `<data-dir>/browser/` 下已下载的版本，其次查找 PATH 中的 Headless Shell、Chromium 或 Chrome。使用 `--chrome-path` 时只用指定路径，网页下载和更新功能禁用。Docker 镜像已预装浏览器。

已下载的版本不会自动更新。点击“检查并更新”可安装最新稳定版。更新等待进行中的抓取结束，失败时保留原版本。Linux 需要支持 Chromium 沙箱，请以非 root 用户运行，并安装发行版所需的动态库（如 NSS、ATK、X11、ALSA）和字体。

## 配置

| 参数 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `--listen` | `AMBER_LISTEN` | `127.0.0.1:8080` | 监听地址 |
| `--data-dir` | `AMBER_DATA_DIR` | `./data` | 数据目录（数据库和快照文件） |
| `--chrome-path` | | 自动查找 | Chromium 可执行文件路径 |
| `--snapshot-concurrency` | | `2` | 并发抓取任务数 |
| `--allowed-hosts` | `AMBER_ALLOWED_HOSTS` | 空 | 允许抓取的内网主机名或 CIDR，逗号分隔 |
| `--allow-private-network` | `AMBER_ALLOW_PRIVATE_NETWORK` | `false` | 允许抓取全部私有网络地址 |
| `--user-agent` | | 浏览器自带（去掉 Headless 标识） | 抓取浏览器使用的 User-Agent |
| `--trust-proxy` | | `false` | 位于反向代理之后时信任 `X-Forwarded-Proto`，用于判断 Cookie 是否加 Secure |
| `--cookie-secure` | | `auto` | 会话 Cookie 的 Secure 属性：`auto`、`true`、`false` |
| | `AMBER_LLM_API_KEY` | 空 | LLM API key，设置后设置页只读（不提供命令行参数，避免泄露） |

出站代理、自动更新间隔、LLM 接口等运行时设置都在网页的设置页里修改。

## 浏览器插件

插件位于 [`extension/`](extension/)，纯 JavaScript，无需构建：

- **Chrome / Edge**：打开 `chrome://extensions`，开启开发者模式，选择“加载已解压的扩展程序”，选中 `extension/` 目录。
- **Firefox**：打开 `about:debugging`，选择“临时载入附加组件”，选中 `extension/manifest.json`。

然后在 Amber 设置页创建插件令牌，填进插件的选项页。详见 [extension/README.md](extension/README.md)。

## 开发

```sh
make dev-api     # 后端，监听 127.0.0.1:8080，数据目录 ./data-dev
make dev-web     # Vite 开发服务器，监听 5173，转发 API 请求
make test        # Go 测试 + 前端类型检查和单元测试
make lint        # gofmt、go vet、ESLint
```

开发时访问 `http://localhost:5173`。技术栈：Go（标准库 `net/http`、纯 Go SQLite、chromedp）、React、Vite、Tailwind CSS。

功能说明见 [PROJECT.md](PROJECT.md)，架构设计见 [ARCHITECTURE.md](ARCHITECTURE.md)。

## 许可证

[MIT](LICENSE)
