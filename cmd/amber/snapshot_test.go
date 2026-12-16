package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// Exercise the embedded UI, the production queue and the archive response headers together.
func TestSnapshotWorkflow(t *testing.T) {
	if os.Getenv("AMBER_TEST_CHROME") != "1" {
		t.Skip("run make test-chrome")
	}
	path := os.Getenv("AMBER_TEST_CHROME_PATH")
	if path == "" {
		for _, name := range []string{"chromium", "google-chrome", "chrome-headless-shell", "chromium-headless-shell", "headless_shell", "chromium-browser", "google-chrome-stable"} {
			if found, err := exec.LookPath(name); err == nil {
				path = found
				break
			}
		}
	}
	if path == "" {
		t.Skip("no browser available")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	bin := filepath.Join("..", "..", "bin", "amber")
	passwd := exec.CommandContext(ctx, bin, "passwd", "--data-dir", dir)
	passwd.Stdin = strings.NewReader("reader\nsnapshot-test-password\n")
	if out, err := passwd.CombinedOutput(); err != nil {
		t.Fatalf("initialize account: %v %s", err, out)
	}

	ready := make(chan struct{})
	interrupted := make(chan struct{}, 1)
	var visits atomic.Int32
	var revision atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		switch r.URL.Path {
		case "/article":
			select {
			case <-ready:
			case <-r.Context().Done():
				return
			}
		case "/restart":
			select {
			case interrupted <- struct{}{}:
			default:
			}
			if revision.Load() == 1 {
				<-r.Context().Done()
				return
			}
		case "/image.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12"/>`)
			return
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<title>Sample article</title><article><h1 style="background:rgb(18,138,161)">Local history</h1><p>Edition %d</p><img src="/image.svg"></article>
  <script>document.body.dataset.visits=String(Number(document.body.dataset.visits || 0)+1)</script>`, revision.Load())
	}))
	defer origin.Close()
	// Keep the same origin after restart so the UI retains its login cookie.
	start := func(listen string) (string, func()) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, "serve", "--data-dir", dir, "--listen", listen, "--chrome-path", path, "--allowed-hosts", "127.0.0.1")
		cmd.Env = append(os.Environ(), "TMPDIR="+dir)
		logs, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stopped := false
		stop := func() {
			if !stopped {
				stopped = true
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}
		t.Cleanup(stop)
		scanner := bufio.NewScanner(logs)
		for scanner.Scan() {
			for _, field := range strings.Fields(scanner.Text()) {
				if addr, ok := strings.CutPrefix(field, "listen="); ok {
					go io.Copy(io.Discard, logs)
					return addr, stop
				}
			}
		}
		t.Fatal("service exited before listening")
		return "", nil
	}
	addr, kill := start("127.0.0.1:0")
	defer kill()
	opts := append(slices.Clone(chromedp.DefaultExecAllocatorOptions[:]), chromedp.ExecPath(path), chromedp.Flag("no-sandbox", false))
	alloc, closeAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer closeAlloc()
	tab, closeTab := chromedp.NewContext(alloc)
	defer closeTab()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(tab, actions...); err != nil {
			t.Fatal(err)
		}
	}
	// 页面刷新节点后，CDP 可能在定位和操作之间丢失节点引用。
	staleNode := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "node with given id")
	}
	click := func(label string) {
		t.Helper()
		action := chromedp.Click(`//button[normalize-space(.)='` + label + `']`)
		if err := chromedp.Do(tab, action); staleNode(err) {
			run(action)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	check := func(expr string) {
		t.Helper()
		if _, err := chromedp.Run(tab, chromedp.Poll[bool](expr, chromedp.WithPollingTimeout(15*time.Second))); err != nil {
			state, _ := chromedp.Run(tab, chromedp.Evaluate[string](`JSON.stringify({patches:window.patches,text:document.body.innerText})`))
			t.Fatalf("%s: %v\n%s", expr, err, state)
		}
	}
	site := "http://" + addr
	run(chromedp.Navigate(site+"/login"), chromedp.SendKeys("#username", "reader"), chromedp.SendKeys("#password", "snapshot-test-password"), chromedp.Click("button[type=submit]"))
	check(`document.body.innerText.includes("新建书签")`)
	run(chromedp.Navigate(site + "/settings"))
	check(`document.body.innerText.includes("--chrome-path") && Array.from(document.querySelectorAll('label')).some(label=>label.textContent.includes("缺少浏览器内核时自动下载") && label.querySelector('input:disabled'))`)
	run(chromedp.Navigate(site + "/"))
	create := func(path string) {
		t.Helper()
		click("新建书签")
		run(chromedp.SendKeys("#bm-url", origin.URL+path))
		check(`document.querySelector('input[type=checkbox]')?.checked`)
		click("保存")
		check(`location.pathname.startsWith('/bookmarks/') && !!document.querySelector('#bm-title')`)
	}
	create("/article")
	// Record the actual request bodies before allowing the background fill.
	if _, err := chromedp.Run(tab, chromedp.Evaluate[bool](`(()=>{
  window.patches=[];
  const send=window.fetch;
  window.fetch=(url,options)=>{if(options?.method==='PATCH') window.patches.push(JSON.parse(options.body));return send(url,options)};
  return true;
 })()`)); err != nil {
		t.Fatal(err)
	}
	click("保存修改")
	check(`window.patches.length===0`)
	run(chromedp.SendKeys("#bm-desc", "unsaved draft"))
	close(ready)
	check(`document.body.innerText.includes('已保存新版本')`)
	check(`document.querySelector('#bm-desc').value==='unsaved draft' && document.querySelector('#bm-title').value==='Sample article'`)
	click("保存修改")
	check(`JSON.stringify(window.patches)==='[{"description":"unsaved draft"}]' && Array.from(document.querySelectorAll('[role=status]')).some(el=>el.textContent==='已保存')`)
	run(chromedp.SendKeys("#bm-tags", "Edited"), chromedp.Focus("#bm-title"))
	check(`!!document.querySelector('button[aria-label="移除标签 Edited"]')`)
	click("保存修改")
	check(`JSON.stringify(window.patches[1])==='{"tags":["Edited"]}' && Array.from(document.querySelectorAll('[role=status]')).some(el=>el.textContent==='已保存')`)
	click("立即快照")
	check(`document.body.innerText.includes('内容未变化') && document.querySelectorAll('a[href*="/snapshots/"]').length===1`)
	revision.Store(1)
	click("立即快照")
	check(`document.querySelectorAll('a[href*="/snapshots/"]').length===2`)
	baseline := visits.Load()
	run(chromedp.Click("a[href*='/snapshots/']"))
	check(`document.querySelector('iframe')?.getAttribute('sandbox')==='allow-popups allow-popups-to-escape-sandbox'`)
	// The archived heading must actually paint inside the sandboxed, authenticated frame.
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := chromedp.Run(tab, chromedp.Screenshot(chromedp.CSS("iframe")))
		if staleNode(err) && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		painted := false
		for y := 0; y < img.Bounds().Dy() && !painted; y += 4 {
			for x := 0; x < img.Bounds().Dx(); x += 4 {
				r, g, b, _ := img.At(x, y).RGBA()
				if r>>8 == 18 && g>>8 == 138 && b>>8 == 161 {
					painted = true
					break
				}
			}
		}
		if painted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("archive frame did not display the article")
		}
		time.Sleep(100 * time.Millisecond)
	}
	click("截图")
	check(`document.querySelector('img[alt="整页截图"]')?.naturalWidth===1280`)
	click("正文")
	check(`document.body.innerText.includes('Edition 1')`)
	click("摘要")
	// 测试里没有配置 LLM：空状态文案和“尚未配置”的提示都应出现。
	check(`document.body.innerText.includes('还没有摘要') && document.body.innerText.includes('尚未配置 LLM')`)
	run(chromedp.Click(`//a[normalize-space(.)='上一版']`))
	click("正文")
	check(`document.body.innerText.includes('Edition 0')`)
	run(chromedp.Click(`//a[normalize-space(.)='下一版']`))
	click("页面存档")
	frame, err := chromedp.Run(tab, chromedp.AttributeValue("iframe", "src"))
	if err != nil {
		t.Fatal(err)
	}
	run(chromedp.Navigate(site + frame.Value))
	check(`document.querySelector('article')?.innerText.includes('Edition 1') && document.images[0].naturalWidth===12`)
	if ok, err := chromedp.Run(tab, chromedp.Evaluate[bool](`document.body.dataset.visits==='1'`)); err != nil || !ok {
		t.Fatalf("archived script executed: %v", err)
	}
	if visits.Load() != baseline {
		t.Fatal("viewing the archive contacted the source")
	}
	run(chromedp.Navigate(site + "/bookmarks/1/snapshots/2"))
	click("删除此版本…")
	click("确认删除此版本")
	check(`location.pathname==='/bookmarks/1' && document.querySelectorAll('a[href*="/snapshots/"]').length===1`)
	run(chromedp.Navigate(site))
	create("/restart")
	select {
	case <-interrupted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	kill()
	revision.Store(2)
	_, stop := start(addr)
	defer stop()
	run(chromedp.Navigate(site + "/bookmarks/2"))
	check(`document.body.innerText.includes('已保存新版本') && document.querySelectorAll('a[href*="/snapshots/"]').length===1`)
}
