# 页面快照选型实测：Chromium Headless Shell 与 go-webengine

2026-12-03 · 网络书签项目 · Linux amd64

**建议用 Chromium Headless Shell 实现本项目的 `Capturer`。** 在同一组本地样页上，Shell 保存了中文静态文章、由 JavaScript 请求生成的正文，以及滚动后才出现的图片。三份原始 MHTML 均能由工作区现有代码转换成单文件 HTML。go-webengine v0.49.5 的热态静态截图只用 53 ms，也能提取动态正文，但其公开接口缺少原始 MHTML 导出，截图还漏掉了长页底图。它适合需要纯 Go 分发的正文或预览工具，直接替换当前抓取器会影响原件下载和离线查看。[项目功能要求](./PROJECT.md#快照) · [架构中的快照流水线](./ARCHITECTURE.md#3-快照流水线) · [go-webengine 固定版本源码](https://github.com/go-webengine/engine/tree/v0.49.5)

**部署决策与引擎决策应分别做。** 本次跑的是 Chrome for Testing 提供的独立 Shell，页面内容全部由本地样例站控制。Google 将这套测试发行物的使用范围限定在可信内容。面向任意书签 URL 的部署应选择有安全更新的 Chromium 发行渠道、启用浏览器沙箱，并在目标包上重复本文的存档和网络策略验证。Debian 提供独立的 `chromium-headless-shell` 安全更新包，含 amd64 与 arm64 构建。[Chrome for Testing 的使用范围](https://developer.chrome.com/docs/automation-and-testing/chrome-for-testing) · [Debian 软件包](https://packages.debian.org/trixie/chromium-headless-shell)

## 实际保存了什么

两套驱动都使用 1280×800 视口、JPEG 质量 80、384×240 视口缩略图，并对渲染后的 DOM 调用本项目的正文提取函数。长页图片按进入视口的事件加载。完整 Chromium 158.0.8127.36 另抓每页一次作为视觉参考。以下“图片”与“正文”分别检查像素和文本，能从 DOM 读到中文并不保证截图中文字可见。[项目正文提取](./internal/snapshot/extract.go)

| 受控样页 | 独立 Shell 158.0.8127.36 | go-webengine v0.49.5 |
|---|---|---|
| 中文静态文章，外链 CSS 和 SVG | 中文标题与正文可见，蓝色插图完整，尺寸 1280×800 | 正文文件保留中文，蓝块完整；默认字体配置下截图只显示英文标记和标题中的间隔点 |
| 异步 JSON 写入正文 | 正文和存档都包含初始 HTML 中没有的 `DYNAMIC-READY`；截图 1280×800 | 实际请求了 JSON，渲染后的 DOM 和提取正文都有该标记；截图 1280×800 |
| 进入视口才加载图片的长文 | 截图 1280×2102，与参考高度一致；滚动后收到并保存了底部青色 SVG | 截图 1280×1962，底图缺失；补测交互会话分步滚动和重新绘制，`scrollY` 仍为 0，图片地址为空，请求记录中也没有该 SVG |
| 原始 MHTML → 离线 HTML | 三页均成功；静态、动态、长页分别有 3、2、3 个 MIME 部分 | 固定版本源码和公开 API 未见 MHTML 导出。可序列化渲染后的 DOM，但其中保留了资源 URL 和脚本 |
| 整页图、缩略图和正文 | 三种产物全部生成 | 三种产物全部生成；通过 Go 对 RGBA 图像编码 JPEG、裁剪首屏并缩放得到缩略图 |

只比较两种引擎与参考图的**首屏**，避免拉伸长页掩盖布局差异。按 8 位 RGB 每通道平均绝对误差计，静态、动态、长页分别为 Shell **0.19 / 0.18 / 0.21**，go-webengine **3.13 / 1.92 / 1.36**（0 为相同，最大 255）。样页有大面积纯色背景，所以即便中文整段消失，整图均值仍很低。底图单独按请求、颜色和离线解码尺寸核验。

**断开源站后重开。** 在确认样例端口拒绝连接后，用全新 Chromium 配置通过本地文件打开六份页面。Shell 的三份转换产物均保留 860 px 文章宽度、灰色背景和预期正文，静态图和长页底图分别解码为 300×100、240×120，未观察到 HTTP(S) 请求。go-webengine 的三份 DOM 导出也能读到正文，但文章宽度都变为 1264 px，背景变透明，两张图片的自然宽度均为 0。相对资源地址在文件模式下也会失效。

**中文字体补验。** 宿主默认中文字体为文泉驿正黑，Shell 能直接使用。Go 引擎的字体解析器没有直接加载本机 TTC；从集合提取首个字型并另存为 TTF（11.1 MiB），经 `Engine.FontFaces` 注册为命名字体，并把样例正文的 CSS 字族显式指向它，截图中的中文标题和段落恢复。该补验改变了字体映射，未计入默认配置的性能表。部署要提供可用字体，并处理任意站点的字族和回退规则。[引擎字体接口](https://github.com/go-webengine/engine/blob/v0.49.5/engine.go)

| 页面 | Shell MHTML / 单文件 HTML（B） | Shell 整页图 / 缩略图（B） | go-webengine 整页图 / 缩略图（B） |
|---|---:|---:|---:|
| 静态 | 2492 / 1040 | 23917 / 4134 | 22134 / 3434 |
| 动态 | 2088 / 836 | 22182 / 3674 | 20248 / 2869 |
| 长页 | 2407 / 1036 | 33073 / 3364 | 46254 / 2794 |

## 耗时与内存

每页冷测 3 次，每次新建驱动进程；热测在一个进程中先预热一次，再连续测 5 次。Shell 复用浏览器、每次新建浏览上下文；Go 侧复用 Engine。表内耗时是中位数，三对值均按**冷 / 热**排列。峰值内存是每组最大观测值，每隔约 20 ms 汇总驱动及可读子进程的 Linux PSS，以 MiB 计；可能漏掉短时尖峰。样例服务和参照浏览器不计入。

| 页面 | 引擎 | 首张整页 JPEG（ms） | 五种快照产物就绪（ms） | 采样峰值 PSS（MiB） |
|---|---|---:|---:|---:|
| 静态 | Shell | 340 / 180 | 385 / 232 | 178 / 182 |
| 静态 | go-webengine | 138 / 53 | 缺 MHTML、内联 HTML | 60 / 95 |
| 动态 | Shell | 332 / 188 | 377 / 237 | 174 / 180 |
| 动态 | go-webengine | 158 / 57 | 缺 MHTML、内联 HTML | 60 / 90 |
| 长页 | Shell | 658 / 519 | 713 / 568 | 200 / 210 |
| 长页 | go-webengine | 174 / 86 | 缺 MHTML、内联 HTML | 68 / 115 |

计时覆盖抓取到内存中生成产物，排除编译和写盘。冷态 Shell 计入启动浏览器，Go 从新进程进入驱动开始计首图；两者都排除操作系统加载驱动之前的时间。Shell 在首图前提取正文，Go 在首图后提取；Shell 长页还包含滚动等待，Go 的定时样本走一次渲染，滚动补验另计。长页两端完成的工作量不同。这里测得的是单并发、小页面、定制就绪条件下的耗时；部署容量还要计入真实资源、任务并发和网页稳定等待。

## 失败行为、隔离与接入成本

| 检查 | Shell 实测 | go-webengine 实测 |
|---|---|---|
| 302 重定向 | 取得最终 `/static`、200 和 HTML 类型 | 默认通过 HTTP Client 的路径返回最终 `/static`；测试 Transport 可观察到 302 → 200 |
| 404 / 500 HTML | 主文档返回对应状态，驱动在生成产物前终止 | 两张错误页都正常生成图和正文；Transport 可读真实状态，Document 和 RenderInfo 没有对应字段 |
| 200，类型为二进制 | 禁止下载后，导航返回空响应和 `ERR_ABORTED`。同一次导航的 CDP 主文档响应事件有 200 及 `application/octet-stream`，随后下载被取消 | 样例的字节串被当成正文并生成截图；要在主文档响应层校验 MIME |
| 跨任务 Cookie | 在一个浏览上下文设置后，另一个新上下文读取为 `COOKIE-ABSENT` | 同一 CookieJar 能读回，新建 Engine 和 Jar 后读取为 `COOKIE-ABSENT` |
| 取消慢响应 | 服务端延迟 2 s，设置 100 ms 截止，约 100 ms 返回 | 同一条件下约 101 ms 返回截止超时；该样例只覆盖 HTTP 等待 |
| 受控网络策略 | 接入项目代理后，默认策略拦截本地页面并返回 403。单独放行样例回环地址后，导航和页面内的 fetch 成功，动态正文进入存档 | 注入受控 Transport 后可拦主文档，也能单独拦截本页 JSON 请求。后者仍成功生成了写着“加载中”的截图 |

**Shell 接入量较小。** 现有 worker 先解析 `Capture.MHTML`，再生成 HTML、提取正文、计算哈希和落盘。Shell 能提供该接口需要的原料。CDP 把 `Page.captureSnapshot` 标为实验接口，升级浏览器或 CDP 客户端时，应复测真实 MHTML 的转换与离线重开。实现时应在导航前订阅网络事件，用主框架和请求标识关联最终主文档响应，以便下载取消后仍能区分不支持的 MIME 与瞬时网络故障。按项目规则拒绝非 HTML，对 408、429 和 5xx 保留重试。网络策略沿用连接时检查目标 IP 的代理，存档查看沿用清洗、CSP 和 iframe 沙箱。上述业务样例并未覆盖所有协议或所有页面。[当前抓取接口](./internal/snapshot/capture.go) · [当前 worker](./internal/jobs/snapshot_job.go) · [项目安全设计](./ARCHITECTURE.md#8-ssrf) · [CDP 快照和截图定义](https://chromium.googlesource.com/chromium/src/+/cc610ab5f797526e71a0a787823e019cc15dea89/third_party/blink/public/devtools_protocol/domains/Page.pdl)

**go-webengine 需要承担存档器的工作。** 它可返回实时 DOM 和位图，`Document.HTML` 则是获取时的源码。要接现有流水线，需要关联同次渲染使用的资源响应和最终 URL，处理 CSS、图片、框架等引用，再生成可解析、可下载的 MHTML。简单拼装 MIME 也不能据此声称保留了页面的全部状态。抓取层还要捕获主文档状态和类型、为各任务配置独立会话，并统一所有网络出口。普通路径上的 Transport 测试仅说明本样例经过了它；源码中的其他网络客户端也需要纳入出站策略。引擎嵌进服务后，网页渲染与 API 共用进程和内存，要求故障隔离时可以复用同一可执行文件启动受限子进程。[引擎 API](https://github.com/go-webengine/engine/blob/v0.49.5/engine.go) · [交互与 DOM](https://github.com/go-webengine/engine/blob/v0.49.5/interactive.go) · [网络实现](https://github.com/go-webengine/engine/blob/v0.49.5/net_http.go)

**分发和升级。** 独立 Shell 以 Chromium 的 content 模块为基础；系统 Chromium 的 `--headless` 使用完整浏览器，本次仅用它生成参照图。Go 服务可通过可执行路径启动独立 Shell。此次 Linux 包下载约 126 MiB，解压约 282 MiB，另依赖系统动态库和字体。应用自身仍可按现有 Makefile 构建为一个嵌入前端的 Go 可执行文件，主机要另外提供浏览器。go-webengine 的 BSD-3-Clause 引擎可用 `CGO_ENABLED=0` 编入程序，本次含渲染、JS 和测量逻辑的裁剪版驱动约 36 MiB；这是驱动总大小，不能直接当作 bookmark 的增量。v0.49.5 的最低 Go 版本为 1.27.4，高于当前项目声明的 1.27.1。上游 CI 覆盖六种 64 位 Linux 架构的交叉构建。随应用链接意味着浏览器库更新须重新构建并发布应用。[Shell 的实现与分发](https://developer.chrome.com/docs/automation-and-testing/headless-chrome-shell) · [项目构建](./Makefile) · [Go 引擎依赖](https://github.com/go-webengine/engine/blob/v0.49.5/go.mod) · [构建矩阵](https://github.com/go-webengine/engine/blob/v0.49.5/.github/workflows/ci.yml) · [引擎许可](https://github.com/go-webengine/engine/blob/v0.49.5/LICENSE)

## 复现

宿主为 Arch Linux x86_64（Linux 7.3.4，Xeon Gold 6130H，16 个逻辑 CPU，约 32 GiB 内存）。Shell 使用 chromedp v0.24.2、Go 1.27.1；go-webengine 使用 Go 1.27.4。分别独立运行样页，端口固定为本机 18763。浏览器以普通用户启动并保留沙箱。测试使用工作区当时的快照转换、正文提取和代理代码；这些文件当时尚未提交到基线 `a7adcb7`。报告不涉及服务 HTTP API 或数据库迁移。

下列命令在仓库根目录的 Bash 中执行。需要 Python 3、Go、Node.js、`/usr/bin/chromium` 和独立 Shell。设置 `BOOKMARK_BENCH_SHELL` 为已解压的 **chrome-headless-shell** 可执行文件。参照构建与 Shell 均为 158.0.8127.36；本次 Shell linux64 压缩包的 SHA-256 为 `2d3a23017323c54fd457a678e4351f895c4076d8050e39d5aa6247f93448b73a`。[官方版本与下载索引](https://googlechromelabs.github.io/chrome-for-testing/known-good-versions-with-downloads.json)

```bash
set -eu
: "${BOOKMARK_BENCH_SHELL:?请先设置为独立 Shell 的绝对路径}"
export BOOKMARK_BENCH_SHELL
repo=$PWD
bench_dir=$(mktemp -d)
export bench_dir
python3 - <<'PYTHON'
import os, pathlib, re
doc = pathlib.Path("SNAPSHOT_ENGINES.md").read_text()
for name, source in re.findall(r"<!-- bench-file ([a-zA-Z0-9_./-]+) -->\n```\w*\n(.*?)\n```", doc, re.S):
    root = pathlib.Path(os.environ["bench_dir"])
    dest = (root / name).resolve()
    if not dest.is_relative_to(root.resolve()):
        raise ValueError(name)
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.write_text(source + "\n")
PYTHON
mkdir -p "$bench_dir"/{shell/snap,shell/guard,webengine/extractsnapshot}
cp "$repo"/internal/snapshot/{extract,inline,mhtml,sanitize}.go "$bench_dir/shell/snap/"
cp "$repo"/internal/netguard/{policy,proxy}.go "$bench_dir/shell/guard/"
cp "$repo/internal/snapshot/extract.go" "$bench_dir/webengine/extractsnapshot/"
(cd "$bench_dir/shell" && GOTOOLCHAIN=go1.27.1 go build -buildvcs=false -mod=mod -o bench .)
(cd "$bench_dir/webengine" && CGO_ENABLED=0 GOTOOLCHAIN=go1.27.4 go build -buildvcs=false -mod=mod -ldflags='-s -w' -o bench .)

cd "$bench_dir"
python3 server.py &
fixture_pid=$!
trap 'kill "$fixture_pid" 2>/dev/null || true' EXIT
python3 -c 'import time,urllib.request; time.sleep(0.5); urllib.request.urlopen("http://127.0.0.1:18763/static").close()'
(cd shell && python3 run.py && ./bench -guard block -path /static && ./bench -guard allow -path /dynamic)
(cd shell && GOTOOLCHAIN=go1.27.1 go run -buildvcs=false -mod=mod ./binaryprobe)
(cd webengine && python3 run.py)
# 可选字体补验，使用本机安装的文泉驿 TTC
if test -r /usr/share/fonts/wenquanyi/wqy-zenhei/wqy-zenhei.ttc; then
  (cd webengine && python3 unpack_font.py && ./bench -font-file wqy-zenhei-face0.ttf -out artifacts/font-named-ttf)
fi
kill "$fixture_pid"
wait "$fixture_pid" || true
trap - EXIT
python3 -c 'import socket; s=socket.socket(); assert s.connect_ex(("127.0.0.1",18763)) == 111'
node replay.mjs "$bench_dir"/shell/out/{static,dynamic,long}/page.html \
  "$bench_dir"/webengine/artifacts/{static,dynamic,long}/warm/page-dom.html
```

两个驱动各自生成 `results.json` 和图像文件。要核对像素指标，以 `shell/reference/<页名>/screenshot.jpg` 为基准，截取两图左上 1280×800，解码为 8 位 RGB，逐通道计算绝对差后取均值。复现实验应同时核对已知正文标记、图片自然尺寸和截图底部内容。

<details>
<summary>复现用样例、驱动和测量脚本（上面的命令可从本文件提取）</summary>

**`server.py`**

<!-- bench-file server.py -->
```python
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit
import time, json, sys

css = """*{box-sizing:border-box}body{margin:0;background:#eee;color:#213547;font:20px sans-serif}article{margin:32px auto;width:860px;padding:32px;background:white}h1{font-size:36px}p{line-height:1.6}.hero{width:300px;height:100px}.space{height:1700px}.lazy{width:240px;height:120px;background:#ddd}"""
def svg(color, w, h):
    return f'<svg xmlns="http://www.w3.org/2000/svg" width="{w}" height="{h}"><rect width="{w}" height="{h}" fill="{color}"/></svg>'
def html(body):
    return '<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>书签快照样例</title><meta name="description" content="受控的本地文章"><link rel="stylesheet" href="/style.css"><body><article><h1>网络书签 · 页面快照</h1>'+body+'</article></body></html>'
class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        p=urlsplit(self.path).path
        status=200
        mime="text/html; charset=utf-8"
        headers={}
        if p=="/style.css": mime,body="text/css",css
        elif p in ("/hero.svg","/lazy.svg"):
            mime="image/svg+xml"
            body=svg("#0088cc",300,100) if p=="/hero.svg" else svg("#00d4c8",240,120)
        elif p=="/api/article": mime,body="application/json",json.dumps({"text":"DYNAMIC-READY 动态正文来自本地 JSON，页面初始文档没有这段内容。"})
        elif p=="/static": body=html('<p>STATIC-READY 中文正文，用于检查字形、行距、外部样式和离线资源。</p><img class="hero" src="/hero.svg">')
        elif p=="/dynamic": body=html('<p id="story">加载中</p><script>fetch("/api/article").then(r=>r.json()).then(d=>document.getElementById("story").textContent=d.text)</script>')
        elif p=="/long": body=html('<p>LONG-READY 滚动到文章末尾查看插图。</p><div class="space"></div><img class="lazy" id="target"><script>const target=document.getElementById("target");const observer=new IntersectionObserver(entries=>{if(entries.some(x=>x.isIntersecting)){target.src="/lazy.svg";observer.disconnect()}});observer.observe(target)</script>')
        elif p=="/redirect": status,body,headers=302,"",{"Location":"/static"}
        elif p in ("/404","/500"): status,body=int(p[1:]),html("error")
        elif p=="/binary": mime,body="application/octet-stream",b"binary fixture"
        elif p=="/cookie-set": headers,body={"Set-Cookie":"bench=ok; Path=/"},html("SET")
        elif p=="/cookie-read": body=html("COOKIE-PRESENT" if "bench=ok" in self.headers.get("Cookie","") else "COOKIE-ABSENT")
        elif p=="/slow": time.sleep(2); body=html("SLOW")
        else: status,body=404,"missing"
        if isinstance(body,str): body=body.encode()
        self.send_response(status); self.send_header("Content-Type",mime); self.send_header("Content-Length",str(len(body)))
        self.send_header("Cache-Control","no-store")
        for k,v in headers.items(): self.send_header(k,v)
        self.end_headers()
        try: self.wfile.write(body)
        except (BrokenPipeError,ConnectionResetError): pass
    def log_message(self,*args): pass
if __name__=='__main__': ThreadingHTTPServer(('127.0.0.1',18763),Handler).serve_forever()
```

**`replay.mjs`**

<!-- bench-file replay.mjs -->
```js
import {spawn} from 'node:child_process';
import {mkdtemp,writeFile,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {pathToFileURL} from 'node:url';
const profile=await mkdtemp(join(tmpdir(),'bookmark-replay-'));
const child=spawn('/usr/bin/chromium',['--headless','--disable-background-networking','--no-first-run','--remote-debugging-pipe','--user-data-dir='+profile,'about:blank'],{stdio:['ignore','ignore','ignore','pipe','pipe']});
const timer=setTimeout(()=>{child.kill();process.exit(2)},45000);
let n=0, buf=Buffer.alloc(0), pending=new Map(), requests=[];
function call(method,params={},sessionId){return new Promise((ok,fail)=>{pending.set(++n,{ok,fail});child.stdio[3].write(JSON.stringify({id:n,method,params,sessionId})+'\0')})}
child.stdio[4].on('data',chunk=>{
  buf=Buffer.concat([buf,chunk]);let i;while((i=buf.indexOf(0))>=0){const msg=JSON.parse(buf.subarray(0,i));buf=buf.subarray(i+1);
    if(msg.id){const p=pending.get(msg.id);pending.delete(msg.id);if(msg.error)p.fail(msg.error);else p.ok(msg.result)}
    if(msg.method==='Network.requestWillBeSent'&&/^https?:/.test(msg.params.request.url))requests.push(msg.params.request.url)
  }
});
try {
  const {targetId}=await call('Target.createTarget',{url:'about:blank'});
  const {sessionId}=await call('Target.attachToTarget',{targetId,flatten:true});
  const send=(m,p)=>call(m,p,sessionId);
  await send('Network.enable');await send('Page.enable');
  await send('Emulation.setDeviceMetricsOverride',{width:1280,height:800,deviceScaleFactor:1,mobile:false});
  for(const path of process.argv.slice(2)){
    requests=[]; const page=pathToFileURL(path).href;
    await send('Page.navigate',{url:page});
    let result;
    for(let i=0;i<60;i++){
      result=(await send('Runtime.evaluate',{expression:`(()=>({url:location.href,state:document.readyState,txt:document.body?.innerText,images:[...document.images].map(i=>[i.complete,i.naturalWidth,i.naturalHeight]),background:getComputedStyle(document.body).backgroundColor,articleWidth:document.querySelector('article')?.getBoundingClientRect().width,scrollHeight:document.documentElement.scrollHeight}))()`,returnByValue:true})).result.value;
      if(result?.url===page&&result.state==='complete')break;
      await new Promise(r=>setTimeout(r,50))
    }
    console.log(JSON.stringify({path,result,requests}));
  }
}finally{clearTimeout(timer);await call('Browser.close').catch(()=>{});await new Promise(r=>child.exitCode!==null?r():child.once('exit',r));await rm(profile,{recursive:true,force:true});}
```

**`shell/go.mod`**

<!-- bench-file shell/go.mod -->
```text
module shellbench

go 1.27.1

require (
	codeberg.org/readeck/go-readability/v2 v2.1.3
	golang.org/x/crypto v0.59.0
	golang.org/x/net v0.63.0
	golang.org/x/term v0.48.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/andybalholm/cascadia v1.3.3 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/go-shiori/dom v0.0.0-20230515143342-73569d674e1c // indirect
	github.com/gogs/chardet v0.0.0-20211120154057-b7413eaefb8f // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/itlightning/dateparse v0.2.1 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

require (
	github.com/chromedp/cdproto v0.160.12
	github.com/chromedp/chromedp v0.24.2
	github.com/go-json-experiment/json v0.0.0-20260213210345-44df1a37e875
)
```

**`shell/main.go`**

<!-- bench-file shell/main.go -->
```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	guard "shellbench/guard"
	snap "shellbench/snap"
)

func ptr[T any](v T) *T { return &v }

type Result struct {
	Path       string  `json:"path"`
	Error      string  `json:"error,omitempty"`
	Status     int64   `json:"status"`
	MIME       string  `json:"mime"`
	URL        string  `json:"url"`
	Title      string  `json:"title"`
	Text       string  `json:"text"`
	Height     float64 `json:"height"`
	Ready      bool    `json:"ready"`
	Lazy       bool    `json:"lazy"`
	FirstMS    float64 `json:"first_ms"`
	CompleteMS float64 `json:"complete_ms"`
	ShotBytes  int     `json:"shot_bytes"`
	ThumbBytes int     `json:"thumb_bytes"`
	MHTMLBytes int     `json:"mhtml_bytes"`
	HTMLBytes  int     `json:"html_bytes"`
	Parts      int     `json:"parts"`
}

func ms(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }
func capture(root context.Context, base, path, out string) (r Result) {
	r.Path = path
	started := time.Now()
	ctx, cancel := chromedp.NewContext(root, chromedp.WithNewBrowserContext())
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 20*time.Second)
	defer timeout()
	fail := func(err error) bool {
		if err != nil {
			r.Error = err.Error()
			return true
		}
		return false
	}
	if fail(chromedp.Do(ctx)) {
		return
	}
	_, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1280, Height: 800, DeviceScaleFactor: 1, Mobile: false})
	if fail(err) {
		return
	}
	bc := chromedp.FromContext(ctx).BrowserContextID
	_, err = chromedp.CallBrowser(ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny, BrowserContextID: bc})
	if fail(err) {
		return
	}
	resp, err := chromedp.Run(ctx, chromedp.NavigateResponse(base+path))
	if resp != nil {
		r.Status = resp.Status
		r.MIME = resp.MimeType
		r.URL = resp.URL
	}
	if fail(err) {
		return
	}
	if r.Status >= 400 || r.MIME != "text/html" {
		r.CompleteMS = ms(started)
		return
	}
	if path == "/dynamic" {
		_, err = chromedp.Run(ctx, chromedp.Evaluate[bool](`(async()=>{const end=Date.now()+2000;while(!document.body.innerText.includes('DYNAMIC-READY')&&Date.now()<end)await new Promise(r=>setTimeout(r,20));return true})()`, chromedp.EvalAwaitPromise))
		if fail(err) {
			return
		}
	}
	if path == "/long" {
		_, err = chromedp.Run(ctx, chromedp.Evaluate[bool](`(async()=>{for(let y=0;y<document.documentElement.scrollHeight;y+=700){scrollTo(0,y);await new Promise(r=>setTimeout(r,50));}scrollTo(0,0);await new Promise(r=>setTimeout(r,100));return true})()`, chromedp.EvalAwaitPromise))
		if fail(err) {
			return
		}
	}
	type State struct {
		Title, HTML, Text, URL string
		Height                 float64
		Lazy                   bool
	}
	state, err := chromedp.Run(ctx, chromedp.Evaluate[State](`({Title:document.title,HTML:document.documentElement.outerHTML,Text:document.body.innerText,URL:location.href,Height:Math.max(document.documentElement.scrollHeight,document.body.scrollHeight),Lazy:Array.from(document.images).some(i=>i.src.includes('lazy.svg')&&i.complete&&i.naturalWidth>0)})`))
	if fail(err) {
		return
	}
	r.Title = state.Title
	r.URL = state.URL
	r.Height = state.Height
	r.Lazy = state.Lazy
	r.Ready = strings.Contains(state.Text, "READY")
	r.Text = snap.ExtractText(state.HTML, state.Text, state.URL).Content
	sh, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: ptr(int64(80)), CaptureBeyondViewport: ptr(true), Clip: &page.Viewport{Width: 1280, Height: min(state.Height, 10000), Scale: 1}})
	if fail(err) {
		return
	}
	r.FirstMS = ms(started)
	r.ShotBytes = len(sh.Data)
	th, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: ptr(int64(80)), Clip: &page.Viewport{Width: 1280, Height: 800, Scale: 0.3}})
	if fail(err) {
		return
	}
	r.ThumbBytes = len(th.Data)
	mh, err := chromedp.Call(ctx, page.CaptureSnapshot, page.CaptureSnapshotParams{})
	if fail(err) {
		return
	}
	r.MHTMLBytes = len(mh.Data)
	archive, err := snap.ParseMHTML([]byte(mh.Data))
	if fail(err) {
		return
	}
	r.Parts = len(archive.Parts)
	html, err := snap.Convert(archive, state.URL)
	if fail(err) {
		return
	}
	r.HTMLBytes = len(html)
	r.CompleteMS = ms(started)
	if out != "" {
		os.MkdirAll(out, 0755)
		os.WriteFile(filepath.Join(out, "screenshot.jpg"), sh.Data, 0644)
		os.WriteFile(filepath.Join(out, "thumb.jpg"), th.Data, 0644)
		os.WriteFile(filepath.Join(out, "page.mhtml"), []byte(mh.Data), 0644)
		os.WriteFile(filepath.Join(out, "page.html"), html, 0644)
		os.WriteFile(filepath.Join(out, "text.txt"), []byte(r.Text), 0644)
	}
	return
}
func main() {
	exe := flag.String("exe", os.Getenv("BOOKMARK_BENCH_SHELL"), "")
	base := flag.String("base", "http://127.0.0.1:18763", "")
	path := flag.String("path", "/static", "")
	out := flag.String("out", "", "")
	n := flag.Int("n", 1, "")
	warm := flag.Bool("warm", false, "")
	checks := flag.Bool("checks", false, "")
	guardMode := flag.String("guard", "", "")
	flag.Parse()
	var stderr bytes.Buffer
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.ExecPath(*exe), chromedp.WindowSize(1280, 800), chromedp.CombinedOutput(&stderr))
	if *guardMode != "" {
		allowed := ""
		if *guardMode == "allow" {
			allowed = "127.0.0.1/32"
		}
		policy, e := guard.NewPolicy(false, allowed)
		if e != nil {
			panic(e)
		}
		proxy, e := guard.NewProxy(policy)
		if e != nil {
			panic(e)
		}
		defer proxy.Close()
		opts = append(opts, chromedp.ProxyServer(proxy.URL()), chromedp.Flag("proxy-bypass-list", "<-loopback>"), chromedp.Flag("disable-quic", true), chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"))
	}
	alloc, acancel := chromedp.NewExecAllocator(context.Background(), opts...)
	defer acancel()
	root, rcancel := chromedp.NewContext(alloc)
	defer rcancel()
	start := time.Now()
	ver, err := chromedp.CallBrowser(root, browser.GetVersion, cdp.Empty{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err, stderr.String())
		os.Exit(1)
	}
	startup := ms(start)
	enc := json.NewEncoder(os.Stdout)
	enc.Encode(map[string]any{"version": ver.Product, "startup_ms": startup, "exe": *exe})
	if *warm {
		capture(root, *base, *path, "")
	}
	for i := 0; i < *n; i++ {
		r := capture(root, *base, *path, *out)
		if !*warm {
			r.FirstMS += startup
			r.CompleteMS += startup
		}
		enc.Encode(r)
	}
	if *checks {
		for _, p := range []string{"/redirect", "/404", "/500", "/binary", "/cookie-set", "/cookie-read"} {
			enc.Encode(capture(root, *base, p, ""))
		}
		c, cancel := chromedp.NewContext(root, chromedp.WithNewBrowserContext())
		defer cancel()
		chromedp.Do(c)
		c, timeout := context.WithTimeout(c, 100*time.Millisecond)
		t := time.Now()
		_, e := chromedp.Run(c, chromedp.NavigateResponse(*base+"/slow"))
		timeout()
		enc.Encode(map[string]any{"cancel_ms": ms(t), "cancel_error": fmt.Sprint(e)})
	}
}
```

**`shell/run.py`**

<!-- bench-file shell/run.py -->
```python
import subprocess, json, time, pathlib, statistics
root=pathlib.Path(__file__).resolve().parent
def pss_tree(pid):
    todo=[pid]; seen=set(); total=0
    while todo:
        p=todo.pop()
        if p in seen:continue
        seen.add(p)
        try:
            for task in pathlib.Path(f'/proc/{p}/task').iterdir():
                try:todo += [int(x) for x in (task/'children').read_text().split()]
                except OSError:pass
            lines=pathlib.Path(f'/proc/{p}/smaps_rollup').read_text().splitlines()
            total+=next(int(l.split()[1]) for l in lines if l.startswith('Pss:'))
        except (OSError,StopIteration):pass
    return total

def run(args):
    p=subprocess.Popen([str(root/'bench')]+args,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
    peak=0
    while p.poll() is None:
        peak=max(peak,pss_tree(p.pid));time.sleep(.02)
    out,err=p.communicate()
    if p.returncode:raise RuntimeError(out+err)
    return {'args':args,'peak_pss_kib':peak,'rows':[json.loads(l) for l in out.splitlines()],'stderr':err}

results=[]
for page in ('static','dynamic','long'):
    for i in range(3):
        r=run(['-path','/'+page,'-out',str(root/'out'/page)])
        r.update(mode='cold',page=page,repeat=i);results.append(r)
    r=run(['-path','/'+page,'-warm','-n','5','-out',str(root/'out'/page)])
    r.update(mode='warm',page=page);results.append(r)
    # Same-version full browser as reference.
    r=run(['-exe','/usr/bin/chromium','-path','/'+page,'-out',str(root/'reference'/page)])
    r.update(mode='reference',page=page);results.append(r)
results.append(dict(mode='checks',**run(['-checks'])))
(root/'results.json').write_text(json.dumps(results,ensure_ascii=False,indent=2))
for page in ('static','dynamic','long'):
    for mode in ('cold','warm'):
        runs=[r for r in results if r.get('mode')==mode and r.get('page')==page]
        rows=[v for r in runs for v in r['rows'] if 'first_ms' in v]
        print(page,mode,'first',statistics.median(v['first_ms'] for v in rows),'complete',statistics.median(v['complete_ms'] for v in rows),'PSS KiB',max(r['peak_pss_kib'] for r in runs),flush=True)
```

**`shell/binaryprobe/main.go`**

<!-- bench-file shell/binaryprobe/main.go -->
```go
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"os"
	"sync"
	"time"
)

func ptr[T any](x T) *T { return &x }
func main() {
	var mu sync.Mutex
	var events []any
	record := func(v any) { mu.Lock(); defer mu.Unlock(); events = append(events, v) }
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.ExecPath(os.Getenv("BOOKMARK_BENCH_SHELL")))
	a, ac := chromedp.NewExecAllocator(context.Background(), opts...)
	defer ac()
	b, bc := chromedp.NewContext(a)
	defer bc()
	chromedp.CallBrowser(b, browser.GetVersion, cdp.Empty{})
	c, cc := chromedp.NewContext(b, chromedp.WithNewBrowserContext(), chromedp.WithListener(func(e any) {
		switch v := e.(type) {
		case *network.EventResponseReceived:
			record(map[string]any{"event": "Network.responseReceived", "request": v.RequestID, "type": v.Type, "status": v.Response.Status, "mime": v.Response.MimeType, "url": v.Response.URL})
		case *network.EventResponseReceivedExtraInfo:
			record(map[string]any{"event": "Network.responseReceivedExtraInfo", "request": v.RequestID, "status": v.StatusCode, "headers": v.Headers})
		case *network.EventLoadingFailed:
			record(map[string]any{"event": "Network.loadingFailed", "request": v.RequestID, "error": v.ErrorText})
		}
	}))
	defer cc()
	chromedp.Do(c)
	chromedp.ListenBrowser(c, func(e any) {
		switch v := e.(type) {
		case *browser.EventDownloadWillBegin:
			record(map[string]any{"event": "Browser.downloadWillBegin", "url": v.URL, "filename": v.SuggestedFilename})
		case *browser.EventDownloadProgress:
			record(map[string]any{"event": "Browser.downloadProgress", "state": v.State})
		}
	})
	chromedp.CallBrowser(c, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny, BrowserContextID: chromedp.FromContext(c).BrowserContextID, EventsEnabled: ptr(true)})
	r, err := chromedp.Run(c, chromedp.NavigateResponse("http://127.0.0.1:18763/binary"))
	record(map[string]any{"navigate_response": r, "error": fmt.Sprint(err)})
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	json.NewEncoder(os.Stdout).Encode(events)
	mu.Unlock()
}
```

**`webengine/go.mod`**

<!-- bench-file webengine/go.mod -->
```text
module bookmark-webengine-bench

go 1.27.4

require (
	codeberg.org/readeck/go-readability/v2 v2.1.3
	github.com/go-webengine/engine v0.49.5
	golang.org/x/image v0.47.0
)

require (
	github.com/andybalholm/brotli v1.2.8 // indirect
	github.com/andybalholm/cascadia v1.3.3 // indirect
	github.com/breml/rootcerts v0.3.7 // indirect
	github.com/dlclark/regexp2/v2 v2.13.3 // indirect
	github.com/dop251/goja v0.0.0-20261121162556-79d6ad37b976 // indirect
	github.com/dsnet/compress v0.0.2-0.20230904184137-39efe44ab707 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/evanw/esbuild v0.28.2 // indirect
	github.com/go-browserhttp/browserhttp v0.2.0 // indirect
	github.com/go-gfx/gfx v0.37.0 // indirect
	github.com/go-gfx/oksvg v0.4.0 // indirect
	github.com/go-gfx/wgsl v0.4.0 // indirect
	github.com/go-images/gif v0.2.0 // indirect
	github.com/go-images/images v0.1.1-0.20261026203936-4ac989d310a1 // indirect
	github.com/go-images/jpeg v0.3.0 // indirect
	github.com/go-images/jpeg2000 v0.14.0 // indirect
	github.com/go-images/png v0.2.0 // indirect
	github.com/go-macos/metal v0.8.0 // indirect
	github.com/go-macos/objc v0.12.0 // indirect
	github.com/go-opentype/fonts v0.14.0 // indirect
	github.com/go-opentype/opentype v0.21.1 // indirect
	github.com/go-shiori/dom v0.0.0-20230515143342-73569d674e1c // indirect
	github.com/go-simd/highway v0.0.14 // indirect
	github.com/go-sourcemap/sourcemap v2.1.4+incompatible // indirect
	github.com/go-webengine/esbuildsandbox v0.1.0 // indirect
	github.com/go-widgets/painter v0.16.0 // indirect
	github.com/gogs/chardet v0.0.0-20211120154057-b7413eaefb8f // indirect
	github.com/google/pprof v0.0.0-20240727154555-813a5fbdbec8 // indirect
	github.com/itlightning/dateparse v0.2.1 // indirect
	github.com/klauspost/compress v1.20.2 // indirect
	github.com/refraction-networking/utls v1.8.2 // indirect
	github.com/srwiley/rasterx v0.0.0-20220730225603-2ab79fcdd4ef // indirect
	github.com/tannevaled/gobig2 v0.2.0 // indirect
	github.com/tetratelabs/wazero v1.12.0 // indirect
	golang.org/x/crypto v0.58.0 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)
```

**`webengine/main.go`**

<!-- bench-file webengine/main.go -->
```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	snapextract "bookmark-webengine-bench/extractsnapshot"
	"github.com/go-opentype/opentype"
	"github.com/go-webengine/engine"
	"github.com/go-webengine/engine/dom"
	"golang.org/x/image/draw"
)

var programStart = time.Now()
var viewport = image.Rect(0, 0, 1280, 800)

type requestRecord struct {
	URL    string `json:"url"`
	Status int    `json:"status,omitempty"`
	MIME   string `json:"mime,omitempty"`
	Error  string `json:"error,omitempty"`
}

type sampleTransport struct {
	base     *url.URL
	inner    *http.Transport
	mu       sync.Mutex
	requests []requestRecord
	denyPath string
}

func (t *sampleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	entry := requestRecord{URL: req.URL.String()}
	if req.URL.Host != t.base.Host || req.URL.Scheme != "http" || req.URL.Path == t.denyPath {
		entry.Error = "controlled sample policy rejected request"
		t.record(entry)
		return nil, errors.New(entry.Error)
	}
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		entry.Error = err.Error()
	} else {
		entry.Status = resp.StatusCode
		entry.MIME = resp.Header.Get("Content-Type")
	}
	t.record(entry)
	return resp, err
}

func (t *sampleTransport) record(entry requestRecord) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = append(t.requests, entry)
}

func (t *sampleTransport) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = nil
}

func (t *sampleTransport) records() []requestRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]requestRecord(nil), t.requests...)
}

func newEngine(base *url.URL) (*engine.Engine, *sampleTransport) {
	e := engine.New()
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	transport := &sampleTransport{
		base: base,
		inner: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != base.Host {
					return nil, errors.New("controlled dial policy rejected endpoint")
				}
				return dialer.DialContext(ctx, network, addr)
			},
		},
	}
	jar, _ := cookiejar.New(nil)
	e.Client = &http.Client{Transport: transport, Jar: jar, Timeout: 30 * time.Second}
	e.JSTimeout = 2 * time.Second
	e.MetaFallback = false
	return e, transport
}

type result struct {
	Path                     string          `json:"path"`
	Index                    int             `json:"index"`
	FetchMS                  float64         `json:"fetch_ms"`
	FirstScreenshotMS        float64         `json:"first_screenshot_ms"`
	ProgramFirstScreenshotMS float64         `json:"program_first_screenshot_ms"`
	CompleteMS               float64         `json:"complete_ms"`
	ImageWidth               int             `json:"image_width"`
	ImageHeight              int             `json:"image_height"`
	ContentHeight            int             `json:"content_height"`
	JPEGBytes                int             `json:"jpeg_bytes"`
	ThumbnailBytes           int             `json:"thumbnail_bytes"`
	Text                     string          `json:"text"`
	BodyText                 string          `json:"body_text"`
	FinalURL                 string          `json:"final_url"`
	Title                    string          `json:"title"`
	DOMHasDynamic            bool            `json:"dom_has_dynamic"`
	LazySrc                  string          `json:"lazy_src,omitempty"`
	HeroColorPixels          int             `json:"hero_color_pixels"`
	LazyColorPixels          int             `json:"lazy_color_pixels"`
	ResourceReferencesRemain bool            `json:"resource_references_remain"`
	Error                    string          `json:"error,omitempty"`
	JSLogs                   []string        `json:"js_logs,omitempty"`
	Requests                 []requestRecord `json:"requests"`
	ArtifactDir              string          `json:"artifact_dir,omitempty"`
}

func elapsed(start time.Time) float64 { return float64(time.Since(start).Microseconds()) / 1000 }

func runCapture(e *engine.Engine, transport *sampleTransport, base, path string, index int, out string) result {
	r := result{Path: path, Index: index}
	transport.reset()
	var logMu sync.Mutex
	var logs []string
	e.JSLog = func(line string) { logMu.Lock(); logs = append(logs, line); logMu.Unlock() }
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	doc, err := e.Fetch(ctx, base+path)
	r.FetchMS = elapsed(start)
	if err != nil {
		r.Error = err.Error()
		r.Requests = transport.records()
		r.CompleteMS = elapsed(start)
		return r
	}
	img, info, err := e.RenderDocument(ctx, doc, viewport)
	if err != nil {
		r.Error = err.Error()
		r.Requests = transport.records()
		r.CompleteMS = elapsed(start)
		return r
	}
	bounds := img.Bounds()
	if bounds.Dy() > 10000 {
		bounds.Max.Y = bounds.Min.Y + 10000
	}
	img = img.SubImage(bounds).(*image.RGBA)
	var screenshot bytes.Buffer
	if err = jpeg.Encode(&screenshot, img, &jpeg.Options{Quality: 80}); err != nil {
		r.Error = err.Error()
		return r
	}
	r.FirstScreenshotMS = elapsed(start)
	r.ProgramFirstScreenshotMS = elapsed(programStart)
	r.ImageWidth, r.ImageHeight = bounds.Dx(), bounds.Dy()
	r.ContentHeight = info.ContentHeight
	r.FinalURL, r.Title = info.URL, info.Title
	r.JPEGBytes = screenshot.Len()
	thumb := image.NewRGBA(image.Rect(0, 0, 384, 240))
	view := bounds
	if view.Dy() > 800 {
		view.Max.Y = view.Min.Y + 800
	}
	draw.CatmullRom.Scale(thumb, thumb.Bounds(), img, view, draw.Over, nil)
	var thumbnail bytes.Buffer
	_ = jpeg.Encode(&thumbnail, thumb, &jpeg.Options{Quality: 80})
	r.ThumbnailBytes = thumbnail.Len()
	rawDOM := "<!doctype html>" + dom.InnerHTML(doc.Root)
	r.BodyText = strings.Join(strings.Fields(bodyText(doc.Root)), " ")
	r.Text = snapextract.ExtractText(rawDOM, r.BodyText, info.URL).Content
	r.DOMHasDynamic = strings.Contains(r.BodyText, "DYNAMIC-READY")
	r.ResourceReferencesRemain = strings.Contains(rawDOM, `href="/style.css"`) || strings.Contains(rawDOM, `src="/hero.svg"`)
	findTarget(doc.Root, &r)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.R < 8 && c.G > 127 && c.G < 145 && c.B > 195 && c.B < 212 {
				r.HeroColorPixels++
			}
			if c.R < 8 && c.G > 204 && c.G < 221 && c.B > 192 && c.B < 207 {
				r.LazyColorPixels++
			}
		}
	}
	logMu.Lock()
	r.JSLogs = append([]string(nil), logs...)
	logMu.Unlock()
	r.Requests = transport.records()
	r.CompleteMS = elapsed(start)
	if out != "" {
		_ = os.MkdirAll(out, 0755)
		r.ArtifactDir = out
		_ = os.WriteFile(filepath.Join(out, "screenshot.jpg"), screenshot.Bytes(), 0644)
		_ = os.WriteFile(filepath.Join(out, "thumb.jpg"), thumbnail.Bytes(), 0644)
		_ = os.WriteFile(filepath.Join(out, "page-dom.html"), []byte(rawDOM), 0644)
		_ = os.WriteFile(filepath.Join(out, "raw-source.html"), []byte(doc.HTML), 0644)
		_ = os.WriteFile(filepath.Join(out, "text.txt"), []byte(r.Text), 0644)
	}
	return r
}

func bodyText(n *dom.Node) string {
	if n.Tag == "script" || n.Tag == "style" || n.Tag == "head" || n.Tag == "noscript" {
		return ""
	}
	if n.Type == dom.Text {
		return n.Text + " "
	}
	var out strings.Builder
	for _, c := range n.Children {
		out.WriteString(bodyText(c))
	}
	return out.String()
}

func findTarget(n *dom.Node, r *result) {
	if n.ID() == "target" {
		r.LazySrc, _ = n.Attribute("src")
	}
	for _, c := range n.Children {
		findTarget(c, r)
	}
}

func emit(v any) { _ = json.NewEncoder(os.Stdout).Encode(v) }

func checks(base *url.URL) {
	e, t := newEngine(base)
	defer t.inner.CloseIdleConnections()
	ctx := context.Background()
	_, setErr := e.Fetch(ctx, base.String()+"/cookie-set")
	sharedDoc, sharedErr := e.Fetch(ctx, base.String()+"/cookie-read")
	fresh, ft := newEngine(base)
	defer ft.inner.CloseIdleConnections()
	freshDoc, freshErr := fresh.Fetch(ctx, base.String()+"/cookie-read")
	cookies := map[string]any{"kind": "cookies", "set_error": setErr, "shared_error": sharedErr, "fresh_error": freshErr}
	if sharedDoc != nil {
		cookies["shared_text"] = bodyText(sharedDoc.Root)
	}
	if freshDoc != nil {
		cookies["fresh_text"] = bodyText(freshDoc.Root)
	}
	emit(cookies)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	start := time.Now()
	_, err := e.Fetch(ctx, base.String()+"/slow")
	cancel()
	emit(map[string]any{"kind": "cancel", "duration_ms": elapsed(start), "error": fmt.Sprint(err), "deadline_error": errors.Is(err, context.DeadlineExceeded)})
	t.denyPath = "/static"
	_, err = e.Fetch(context.Background(), base.String()+"/static")
	emit(map[string]any{"kind": "main_policy", "error": fmt.Sprint(err)})
	t.denyPath = "/api/article"
	r := runCapture(e, t, base.String(), "/dynamic", 0, "")
	emit(map[string]any{"kind": "subresource_policy", "capture": r})
	t.denyPath = ""
	for _, path := range []string{"/redirect", "/404", "/500", "/binary"} {
		r := runCapture(e, t, base.String(), path, 0, "")
		emit(map[string]any{"kind": "response_behavior", "capture": r})
	}
	scrollCheck(base)
}

func scrollCheck(base *url.URL) {
	e, t := newEngine(base)
	defer t.inner.CloseIdleConnections()
	var logs []string
	e.JSLog = func(line string) { logs = append(logs, line) }
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	live, err := e.Open(ctx, base.String()+"/long", viewport)
	if err != nil {
		emit(map[string]any{"kind": "live_scroll", "open_error": err.Error()})
		return
	}
	defer live.Close()
	stages := []map[string]any{}
	for step := 0; step < 4; step++ {
		var evalValue interface{}
		var evalErr error
		if step == 0 {
			evalValue, evalErr = live.Eval("JSON.stringify({scrollY:window.scrollY,src:document.getElementById('target').getAttribute('src')})")
		} else {
			evalValue, evalErr = live.Eval("window.scrollTo(0,document.body.scrollHeight);window.dispatchEvent(new Event('scroll'));JSON.stringify({scrollY:window.scrollY,src:document.getElementById('target').getAttribute('src')})")
		}
		time.Sleep(200 * time.Millisecond)
		img, _, frameErr := live.Interact(ctx, func() {})
		r := result{}
		findTarget(live.Document().Root, &r)
		stage := map[string]any{"step": step, "eval_value": evalValue, "eval_error": fmt.Sprint(evalErr), "frame_error": fmt.Sprint(frameErr), "lazy_src": r.LazySrc}
		if img != nil {
			pixels := 0
			for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
				for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
					c := img.RGBAAt(x, y)
					if c.R < 8 && c.G > 204 && c.G < 221 && c.B > 192 && c.B < 207 {
						pixels++
					}
				}
			}
			stage["lazy_color_pixels"] = pixels
			if step == 3 {
				f, _ := os.Create("live-scroll.jpg")
				if f != nil {
					_ = jpeg.Encode(f, img, &jpeg.Options{Quality: 80})
					_ = f.Close()
				}
			}
		}
		stages = append(stages, stage)
	}
	emit(map[string]any{"kind": "live_scroll", "stages": stages, "requests": t.records(), "js_logs": logs})
}

func main() {
	baseArg := flag.String("base", "http://127.0.0.1:18763", "controlled fixture origin")
	path := flag.String("path", "/static", "sample path")
	count := flag.Int("count", 1, "measured captures")
	warmup := flag.Int("warmup", 0, "unmeasured warmups in the same process")
	out := flag.String("out", "", "artifact directory for the first measured capture")
	mode := flag.String("mode", "capture", "capture or checks")
	fontFile := flag.String("font-file", "", "optional host SFNT font registered as a named family")
	flag.Parse()
	base, err := url.Parse(strings.TrimSuffix(*baseArg, "/"))
	if err != nil || base.Scheme != "http" || base.Host != "127.0.0.1:18763" {
		fmt.Fprintln(os.Stderr, "only controlled fixture origin http://127.0.0.1:18763 is allowed")
		os.Exit(2)
	}
	if *mode == "checks" {
		checks(base)
		return
	}
	e, t := newEngine(base)
	defer t.inner.CloseIdleConnections()
	if *fontFile != "" {
		data, readErr := os.ReadFile(*fontFile)
		_, parseErr := opentype.Parse(data)
		emit(map[string]any{"kind": "font_probe", "path": *fontFile, "bytes": len(data), "read_error": fmt.Sprint(readErr), "parse_error": fmt.Sprint(parseErr)})
		e.FontFaces = []engine.LoadedFontFace{{Family: "wqy-zenhei", Weight: 400, Data: data}}
		e.Adjust = func(ctx context.Context, root *dom.Node, g *engine.Geometry) {
			if body := dom.Find(root, "body"); body != nil {
				body.SetStyleProperty("font-family", "wqy-zenhei")
			}
		}
	}
	for i := 0; i < *warmup; i++ {
		_ = runCapture(e, t, base.String(), *path, -1, "")
	}
	for i := 0; i < *count; i++ {
		artifactOut := ""
		if i == 0 {
			artifactOut = *out
		}
		emit(runCapture(e, t, base.String(), *path, i+1, artifactOut))
	}
}
```

**`webengine/run.py`**

<!-- bench-file webengine/run.py -->
```python
"""Run against the controlled local fixture. No remote page is visited."""
import json
import pathlib
import statistics
import subprocess
import sys
import time

ROOT = pathlib.Path(__file__).resolve().parent
BASE = sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:18763"


def process_tree(pid):
    result = [pid]
    try:
        children = pathlib.Path(f"/proc/{pid}/task/{pid}/children").read_text().split()
    except (FileNotFoundError, PermissionError, ProcessLookupError):
        children = []
    for child in children:
        result.extend(process_tree(int(child)))
    return result


def memory(pid):
    pss = rss = 0
    for child in process_tree(pid):
        try:
            lines = pathlib.Path(f"/proc/{child}/smaps_rollup").read_text().splitlines()
        except (FileNotFoundError, PermissionError, ProcessLookupError):
            continue
        for line in lines:
            if line.startswith("Pss:"):
                pss += int(line.split()[1])
            elif line.startswith("Rss:"):
                rss += int(line.split()[1])
    return pss, rss


def run(label, args):
    command = [str(ROOT / "bench"), "-base", BASE, *args]
    start = time.perf_counter()
    proc = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    max_pss = max_rss = samples = 0
    while proc.poll() is None:
        pss, rss = memory(proc.pid)
        max_pss = max(pss, max_pss)
        max_rss = max(rss, max_rss)
        samples += 1
        if time.perf_counter() - start > 90:
            proc.kill()
            raise RuntimeError(f"measurement process exceeded 90s: {label}")
        time.sleep(0.020)
    stdout, stderr = proc.communicate()
    wall = (time.perf_counter() - start) * 1000
    raw = ROOT / "raw"
    raw.mkdir(exist_ok=True)
    (raw / f"{label}.jsonl").write_text(stdout)
    (raw / f"{label}.stderr").write_text(stderr)
    record = {
        "label": label,
        "command": command,
        "exit_code": proc.returncode,
        "process_wall_ms": round(wall, 3),
        "tree_peak_pss_kib": max_pss,
        "tree_peak_rss_kib": max_rss,
        "pss_sample_count": samples,
        "results": [json.loads(line) for line in stdout.splitlines() if line.strip()],
    }
    print(json.dumps({k: v for k, v in record.items() if k != "results"}), flush=True)
    if proc.returncode:
        raise RuntimeError(stderr)
    return record


records = []
for path in ("/static", "/dynamic", "/long"):
    name = path[1:]
    for index in range(1, 4):
        out = ROOT / "artifacts" / name / f"cold{index}"
        records.append(run(f"{name}-cold{index}", ["-path", path, "-count", "1", "-out", str(out)]))
    out = ROOT / "artifacts" / name / "warm"
    records.append(run(f"{name}-warm", ["-path", path, "-warmup", "1", "-count", "5", "-out", str(out)]))

records.append(run("checks", ["-mode", "checks"]))
aggregate = []
for path in ("/static", "/dynamic", "/long"):
    name = path[1:]
    cold = [r for r in records if r["label"].startswith(f"{name}-cold")]
    warm = next(r for r in records if r["label"] == f"{name}-warm")
    cold_times = [r["results"][0]["first_screenshot_ms"] for r in cold]
    warm_times = [r["first_screenshot_ms"] for r in warm["results"]]
    aggregate.append({
        "path": path,
        "cold_first_screenshot_ms": cold_times,
        "cold_median_ms": statistics.median(cold_times),
        "cold_tree_peak_pss_kib": [r["tree_peak_pss_kib"] for r in cold],
        "warm_first_screenshot_ms": warm_times,
        "warm_median_ms": statistics.median(warm_times),
        "warm_tree_peak_pss_kib": warm["tree_peak_pss_kib"],
    })

output = {
    "engine": "github.com/go-webengine/engine@v0.49.5",
    "go": "go1.27.4 linux/amd64 CGO_ENABLED=0",
    "viewport": [1280, 800],
    "jpeg_quality": 80,
    "js_timeout_seconds": 2,
    "base": BASE,
    "memory_sample_interval_ms": 20,
    "timing": "fetch start through first JPEG encoding, excluding artifact I/O, extraction and process startup; new process for cold trials; same Engine and process with one discarded warmup for warm trials",
    "client": "new per Engine net/http.Client with cookie jar, no proxy, only fixture origin allowed; Engine defaults otherwise, MetaFallback false",
    "records": records,
    "aggregate": aggregate,
}
(ROOT / "results.json").write_text(json.dumps(output, ensure_ascii=False, indent=2))
print(json.dumps(aggregate, ensure_ascii=False, indent=2))
```

**`webengine/unpack_font.py`**

<!-- bench-file webengine/unpack_font.py -->
```python
"""Extract the first SFNT face from the host's TTC with the Python standard library."""
from pathlib import Path
import struct

source = Path("/usr/share/fonts/wenquanyi/wqy-zenhei/wqy-zenhei.ttc")
target = Path(__file__).parent / "wqy-zenhei-face0.ttf"
data = source.read_bytes()
assert data[:4] == b"ttcf"
offset = struct.unpack_from(">I", data, 12)[0]
count = struct.unpack_from(">H", data, offset + 4)[0]
output = bytearray(data[offset:offset + 12]) + bytearray(16 * count)
head_offset = None


def checksum(raw):
    raw = bytes(raw) + b"\0" * ((-len(raw)) % 4)
    return sum(struct.unpack(f">{len(raw) // 4}I", raw)) & 0xffffffff


for index in range(count):
    tag, _, table_offset, length = struct.unpack_from(">4sIII", data, offset + 12 + index * 16)
    table = bytearray(data[table_offset:table_offset + length])
    if tag == b"head":
        table[8:12] = b"\0\0\0\0"
        head_offset = len(output)
    new_offset = len(output)
    struct.pack_into(">4sIII", output, 12 + index * 16, tag, checksum(table), new_offset, length)
    output.extend(table)
    output.extend(b"\0" * ((-len(output)) % 4))
assert head_offset is not None
struct.pack_into(">I", output, head_offset + 8, (0xb1b0afba - checksum(output)) & 0xffffffff)
target.write_bytes(output)
print(f"source={source} source_bytes={len(data)} extracted={target} extracted_bytes={len(output)}")
```

</details>
