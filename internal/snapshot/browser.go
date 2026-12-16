package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/netguard"

	"github.com/chromedp/cdproto"
	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func browserPath(explicit string) (string, error) {
	if explicit != "" {
		return exec.LookPath(explicit)
	}
	for _, name := range []string{"chrome-headless-shell", "chromium-headless-shell", "headless_shell", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", exec.ErrNotFound
}

// Browser shares a process, while each Capture owns an isolated browser context.
type Browser struct {
	path, userAgent       string
	defaultUA             bool
	mainLimit, mhtmlLimit int
	policy                *netguard.Policy
	proxy                 *netguard.Proxy

	kernels kernelManager
	usage   sync.RWMutex
	mu      sync.Mutex
	root    context.Context
	stop    context.CancelFunc
	active  int
	idle    *time.Timer
}

func NewBrowser(path, userAgent string, policy *netguard.Policy, proxy *netguard.Proxy) *Browser {
	return &Browser{
		mainLimit: maxMainPartBytes, mhtmlLimit: maxMHTMLBytes,
		path: path, userAgent: userAgent, defaultUA: userAgent == "",
		policy: policy, proxy: proxy,
	}
}

func (b *Browser) acquire(ctx context.Context) (context.Context, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.root != nil && b.root.Err() != nil {
		b.closeLocked()
	}
	if b.root == nil {
		path, _, err := b.resolve()
		if err != nil {
			return nil, &Error{Msg: "找不到抓取浏览器，请安装 Headless Shell 或 Chromium，或检查 --chrome-path", Err: err}
		}
		lifetime, kill := context.WithCancel(context.Background())
		allocator := &pipeAllocator{path: path, proxy: b.proxy.URL(), mhtmlLimit: b.mhtmlLimit}
		alloc, closeAlloc := chromedp.NewAllocatorContext(lifetime, allocator)
		root, closeRoot := chromedp.NewContext(alloc)
		stopStartup := context.AfterFunc(ctx, kill)
		version, err := chromedp.CallBrowser(root, browser.GetVersion, cdp.Empty{})
		stopStartup()
		stop := func() {
			kill()
			closeRoot()
			closeAlloc()
			allocator.Wait()
		}
		if err != nil {
			stop()
			if os.Geteuid() == 0 {
				return nil, &Error{Msg: "无法启动浏览器，请使用非 root 用户运行，或检查 --chrome-path", Err: err}
			}
			return nil, &Error{Retryable: true, Msg: "无法启动抓取浏览器", Err: err}
		}
		if b.defaultUA {
			b.userAgent = strings.ReplaceAll(version.UserAgent, "HeadlessChrome/", "Chrome/")
		}
		b.root, b.stop = root, stop
	}
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
	b.active++
	return b.root, nil
}

func (b *Browser) release(root context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if root != b.root {
		return
	}
	b.active--
	if b.active == 0 {
		b.idle = time.AfterFunc(10*time.Minute, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.active == 0 && b.root == root {
				b.closeLocked()
			}
		})
	}
}

func (b *Browser) closeLocked() {
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
	if b.stop != nil {
		b.stop()
	}
	b.root, b.stop, b.active = nil, nil, 0
}

func (b *Browser) Close() {
	b.kernels.shutdown()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeLocked()
}

// Navigation errors (especially downloads) may discard NavigateResponse's return value.
// Track the corresponding main-frame request, including its final redirect destination.
type mainDocument struct {
	sync.Mutex
	frame    cdp.FrameID
	request  network.RequestID
	loader   cdp.LoaderID
	url      string
	response *network.Response
	idle     chan struct{}
}

func (d *mainDocument) listen(event any) {
	d.Lock()
	defer d.Unlock()
	if d.frame == "" {
		return
	}
	switch e := event.(type) {
	case *network.EventRequestWillBeSent:
		if e.Type == network.ResourceTypeDocument && e.FrameID == d.frame {
			d.request, d.loader, d.url, d.response = e.RequestID, e.LoaderID, e.Request.URL, nil
		}
	case *network.EventResponseReceived:
		if e.Type == network.ResourceTypeDocument && e.FrameID == d.frame && e.RequestID == d.request {
			d.response = e.Response
		}
	case *page.EventLifecycleEvent:
		if e.Name == "networkIdle" && e.FrameID == d.frame && e.LoaderID == d.loader {
			select {
			case d.idle <- struct{}{}:
			default:
			}
		}
	}
}

func (b *Browser) checkDocument(d *mainDocument, since time.Time, navErr error) (*network.Response, error) {
	d.Lock()
	defer d.Unlock()
	u, _ := url.Parse(d.url)
	if u != nil && b.proxy.BlockedSince(u.Hostname(), since) && (navErr != nil || d.response != nil && d.response.Status == 403) {
		return nil, &Error{Msg: netguard.ErrBlocked.Error()}
	}
	if r := d.response; r != nil {
		if r.Status >= 400 {
			return nil, &Error{Msg: fmt.Sprintf("页面返回 HTTP %d", r.Status), Retryable: r.Status == 408 || r.Status == 429 || r.Status >= 500}
		}
		if r.MimeType != "text/html" {
			return nil, &Error{Msg: "暂不支持该内容类型：" + r.MimeType}
		}
		if u == nil || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, &Error{Msg: "只支持 HTTP 和 HTTPS 页面"}
		}
	}
	if navErr != nil {
		if d.response != nil && strings.Contains(navErr.Error(), "ERR_ABORTED") {
			for k, v := range d.response.Headers {
				if strings.EqualFold(k, "Content-Disposition") && strings.HasPrefix(strings.ToLower(fmt.Sprint(v)), "attachment") {
					return nil, &Error{Msg: "页面要求下载附件，无法存档"}
				}
			}
		}
		return nil, navErr
	}
	if d.response == nil {
		return nil, errors.New("没有收到主文档响应")
	}
	return d.response, nil
}

func (b *Browser) Capture(parent context.Context, rawURL string, login *LoginState) (_ *Capture, captureErr error) {
	defer func() {
		if e, ok := errors.AsType[*cdproto.Error](captureErr); ok && e.Code == oversizedResponse {
			captureErr = &Error{Msg: e.Message, Err: e}
		}
	}()
	if err := b.ensureBrowser(parent); err != nil {
		return nil, err
	}
	b.usage.RLock()
	defer b.usage.RUnlock()
	start := time.Now()
	deadline, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	if err := b.policy.CheckURL(deadline, rawURL); err != nil {
		return nil, &Error{Msg: err.Error(), Err: err}
	}
	root, err := b.acquire(deadline)
	if err != nil {
		return nil, err
	}
	defer b.release(root)
	doc := &mainDocument{idle: make(chan struct{}, 1)}
	tab, closeTab := chromedp.NewContext(root, chromedp.WithNewBrowserContext(), chromedp.WithListener(doc.listen))
	defer closeTab()
	ctx, stop := context.WithCancel(tab)
	defer stop()
	unlink := context.AfterFunc(deadline, stop)
	defer unlink()
	tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, err
	}
	doc.Lock()
	doc.frame = tree.FrameTree.Frame.ID
	doc.Unlock()
	if _, err = chromedp.CallBrowser(ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
		Behavior: browser.SetDownloadBehaviorBehaviorDeny, BrowserContextID: chromedp.FromContext(ctx).BrowserContextID,
	}); err != nil {
		return nil, err
	}
	b.mu.Lock()
	userAgent := b.userAgent
	b.mu.Unlock()
	if login != nil && login.UserAgent != "" {
		userAgent = login.UserAgent
	}
	if _, err = chromedp.Call(ctx, emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{UserAgent: userAgent, AcceptLanguage: "zh-CN,zh;q=0.9,en;q=0.8"}); err != nil {
		return nil, &Error{Msg: "无法设置抓取 User-Agent", Retryable: true}
	}
	if _, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1280, Height: 800, DeviceScaleFactor: 1}); err != nil {
		return nil, err
	}
	if login != nil && len(login.Cookies) > 0 {
		if err := setCaptureCookies(ctx, login.Cookies); err != nil {
			e, ok := errors.AsType[*cdproto.Error](err)
			return nil, &Error{Msg: "无法写入抓取 Cookie", Retryable: !ok || e.Code != -32602}
		}
	}
	var storageScript page.ScriptIdentifier
	if login != nil && login.Storage != nil {
		added, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source: pageStorageScript(login.Storage),
		})
		if err != nil {
			return nil, &Error{Msg: "无法注入抓取页面存储", Retryable: true}
		}
		storageScript = added.Identifier
	}
	nav, stopNav := context.WithTimeout(ctx, 30*time.Second)
	_, err = chromedp.Run(nav, chromedp.NavigateResponse(rawURL))
	stopNav()
	var removeErr error
	if storageScript != "" {
		_, removeErr = chromedp.Call(ctx, page.RemoveScriptToEvaluateOnNewDocument, page.RemoveScriptToEvaluateOnNewDocumentParams{
			Identifier: storageScript,
		})
	}
	if _, err = b.checkDocument(doc, start, err); err != nil {
		return nil, err
	}
	if removeErr != nil {
		return nil, &Error{Msg: "无法移除抓取页面存储脚本", Retryable: true}
	}
	select {
	case <-doc.idle:
	case <-time.After(10 * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	_, err = chromedp.Run(ctx, chromedp.Evaluate[bool](scrollPage, chromedp.EvalAwaitPromise))
	if err != nil {
		return nil, err
	}
	response, err := b.checkDocument(doc, start, nil)
	if err != nil {
		return nil, err
	}
	world, err := chromedp.Call(ctx, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{FrameID: tree.FrameTree.Frame.ID})
	if err != nil {
		return nil, err
	}
	state, err := chromedp.Run(ctx, chromedp.Evaluate[struct {
		Title, Description, HTML, Text string
		TooLarge                       bool
		Height                         float64
	}](fmt.Sprintf(`(()=>{
 const html=document.documentElement.outerHTML;
 if (html.length>%d || new Blob([html]).size>%d) return {TooLarge:true};
 const value=document.body?.innerText ?? '';
 let end=0;
 for (let n=0;n<%d && end<value.length;n++) end+=value.codePointAt(end)>0xffff ? 2 : 1;
 return {Title:document.title, Description:document.querySelector('meta[name="description" i]')?.content ?? '',
 HTML:html, Text:value.slice(0,end), Height:document.documentElement.scrollHeight};
})()`, b.mainLimit, b.mainLimit, maxTextChars), func(p *runtime.EvaluateParams) { p.ContextID = world.ExecutionContextID }))
	if err != nil {
		return nil, err
	}
	if state.TooLarge {
		return nil, &Error{Msg: "主文档超过 HTML 大小上限", Err: ErrTooLarge}
	}
	shot, err := screenshot(ctx, min(max(state.Height, 800), 10000), 1)
	if err != nil {
		return nil, err
	}
	thumb, err := screenshot(ctx, 800, 0.3)
	if err != nil {
		return nil, err
	}
	pipe := chromedp.FromContext(root).Allocator.(*pipeAllocator).pipe
	mhtml, err := pipe.captureSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	tree, err = chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, err
	}
	frame := tree.FrameTree.Frame
	doc.Lock()
	sameLoader := doc.loader == frame.LoaderID
	doc.Unlock()
	final, err := b.checkDocument(doc, start, nil)
	if err != nil {
		return nil, err
	}
	if final != response || !sameLoader || frame.UnreachableURL != "" {
		return nil, errors.New("生成快照期间主文档已改变")
	}
	return &Capture{FinalURL: frame.URL + frame.URLFragment, HTTPStatus: int(response.Status), Title: state.Title, Description: state.Description,
		OuterHTML: state.HTML, InnerText: state.Text, Screenshot: shot, Thumb: thumb, MHTML: mhtml, Duration: time.Since(start)}, nil
}

func pageStorageScript(storage *PageStorage) string {
	var entries [2][][2]string
	for i, items := range []map[string]string{storage.Local, storage.Session} {
		entries[i] = make([][2]string, 0, len(items))
		for key, value := range items {
			entries[i] = append(entries[i], [2]string{key, value})
		}
	}
	// 字符串和字符串数组始终可以编码为 JSON。
	origin, _ := json.Marshal(storage.Origin)
	data, _ := json.Marshal(entries)
	return fmt.Sprintf(`(()=>{
 if (location.origin !== %s) return;
 try {
   const [local, session] = %s;
   for (const [key, value] of local) localStorage.setItem(key, value);
   for (const [key, value] of session) sessionStorage.setItem(key, value);
 } catch {}
})()`, origin, data)
}

// setCaptureCookies 在任务的 target 上执行，写入该 target 所属的独立浏览器上下文。
func setCaptureCookies(ctx context.Context, cookies []Cookie) error {
	params := make([]*network.CookieParam, 0, len(cookies))
	for _, cookie := range cookies {
		param := &network.CookieParam{
			Name: cookie.Name, Value: cookie.Value, Path: cookie.Path,
			Secure: cookie.Secure, HTTPOnly: cookie.HTTPOnly,
		}
		domain := cookieHost(strings.TrimPrefix(cookie.Domain, "."))
		if cookie.HostOnly {
			scheme := "http"
			if cookie.Secure {
				scheme = "https"
			}
			if strings.Contains(domain, ":") {
				domain = "[" + domain + "]"
			}
			param.URL = (&url.URL{Scheme: scheme, Host: domain, Path: cookie.Path}).String()
		} else {
			param.Domain = "." + domain
		}
		switch cookie.SameSite {
		case "strict":
			param.SameSite = network.CookieSameSiteStrict
		case "lax":
			param.SameSite = network.CookieSameSiteLax
		case "none":
			param.SameSite = network.CookieSameSiteNone
		}
		if cookie.Expires != nil {
			// CDP 会省略零值，负数也会被视为会话 Cookie。这些时间已经过期。
			if *cookie.Expires <= 0 {
				continue
			}
			param.Expires = cdp.TimeSinceEpoch(*cookie.Expires)
		}
		params = append(params, param)
	}
	if len(params) == 0 {
		return nil
	}
	_, err := chromedp.Call(ctx, network.SetCookies, network.SetCookiesParams{Cookies: params})
	return err
}

const scrollPage = `(async()=>{
 const pause=ms=>new Promise(resolve=>setTimeout(resolve,ms));
 const end=Date.now()+10000;
 for(let step=0;step<20 && Date.now()<end;step++){
   if(scrollY+innerHeight>=document.documentElement.scrollHeight) break;
   scrollBy({top:innerHeight*0.9,behavior:'instant'});
   await pause(160);
 }
 scrollTo({top:0,behavior:'instant'});
 await pause(500);
 return true;
})()`

func screenshot(ctx context.Context, height, scale float64) ([]byte, error) {
	shot, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
		Format: page.CaptureScreenshotFormatJpeg, Quality: new(int64(80)), CaptureBeyondViewport: new(true),
		Clip: &page.Viewport{Width: 1280, Height: height, Scale: scale},
	})
	return shot.Data, err
}
