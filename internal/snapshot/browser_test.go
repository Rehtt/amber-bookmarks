package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rehtt/amber-bookmarks/internal/netguard"
)

func TestBrowserSelection(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, name := range []string{"chromium", "chrome-headless-shell"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	path, err := browserPath("")
	if err != nil || filepath.Base(path) != "chrome-headless-shell" {
		t.Fatalf("automatic: %s %v", path, err)
	}
	path, err = browserPath("chromium")
	if err != nil || filepath.Base(path) != "chromium" {
		t.Fatalf("explicit: %s %v", path, err)
	}
	if _, err := browserPath("missing"); err == nil {
		t.Fatal("missing explicit browser must fail")
	}
}

func TestChromeCapture(t *testing.T) {
	if os.Getenv("AMBER_TEST_CHROME") != "1" {
		t.Skip("make test-chrome enables real browsers")
	}
	var paths []string
	if explicit := os.Getenv("AMBER_TEST_CHROME_PATH"); explicit != "" {
		path, err := exec.LookPath(explicit)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	} else {
		for _, group := range [][]string{{"chrome-headless-shell", "chromium-headless-shell", "headless_shell"}, {"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"}} {
			for _, name := range group {
				if path, e := exec.LookPath(name); e == nil {
					paths = append(paths, path)
					break
				}
			}
		}
	}
	if len(paths) == 0 {
		t.Skip("no Chrome or Headless Shell installed")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) { exerciseBrowser(t, path) })
	}
}

func exerciseBrowser(t *testing.T, path string) {
	const loginUA = "Amber-Chrome-Test/1.0"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/article", http.StatusFound)
		case "/private":
			http.Redirect(w, r, "http://"+strings.ReplaceAll(r.Host, "localhost", "127.0.0.1")+"/article", http.StatusFound)
		case "/article":
			http.SetCookie(w, &http.Cookie{Name: "article", Value: "seen"})
			fmt.Fprint(w, `<title>Article</title><article><h1>Static article</h1><p>Saved offline.</p></article>`)
		case "/dynamic":
			fmt.Fprint(w, `<article id="content"></article><script>setTimeout(()=>content.textContent=document.cookie || 'Dynamic article',100)</script>`)
		case "/login-required":
			host, hostErr := r.Cookie("host-session")
			domain, domainErr := r.Cookie("domain-session")
			_, apiErr := r.Cookie("api-session")
			if hostErr == nil && host.Value == "ok" && domainErr == nil && domain.Value == "ok" && apiErr == http.ErrNoCookie {
				fmt.Fprint(w, "<article>LOGGED-IN-MARKER</article>")
			} else {
				fmt.Fprint(w, "<article>Please log in</article>")
			}
			if r.UserAgent() == loginUA {
				fmt.Fprint(w, "<p>USER-AGENT-MARKER</p>")
			}
			fmt.Fprint(w, `<p id="local"></p><p id="session"></p><p id="api"></p><script>
   document.getElementById('local').textContent = localStorage.getItem('__proto__') ?? '';
   document.getElementById('session').textContent = sessionStorage.getItem('token') ?? '';
   fetch('/api/login-state').then(response => response.text()).then(text => {
     document.getElementById('api').textContent = text;
   });
   </script>`)
		case "/api/login-state":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, hostErr := r.Cookie("host-session")
			if api, err := r.Cookie("api-session"); err == nil && api.Value == "ok" && hostErr == http.ErrNoCookie {
				fmt.Fprint(w, "API-COOKIE-MARKER")
			} else {
				fmt.Fprint(w, "API login required")
			}
		case "/long":
			fmt.Fprint(w, `<main style="height:3300px">Long article</main><img id="lazy"><script>
   new IntersectionObserver(([e],observer)=>{if(e.isIntersecting){lazy.src='/image.svg';observer.disconnect()}}).observe(lazy)
   </script>`)
		case "/image.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20"><rect width="20" height="20"/></svg>`)
		case "/binary":
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprint(w, "binary")
		case "/attachment":
			w.Header().Set("Content-Disposition", `attachment; filename="article.html"`)
			fmt.Fprint(w, "<title>Download</title>")
		case "/large-archive":
			fmt.Fprint(w, "<p>"+strings.Repeat("A", 7000)+"</p>")
		case "/large-dom":
			fmt.Fprint(w, "<p>"+strings.Repeat("你", 4500)+"</p>")
		case "/503":
			w.WriteHeader(503)
		default:
			w.WriteHeader(404)
		}
	}))
	defer source.Close()
	policy, err := netguard.NewPolicy(false, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := netguard.NewProxy(policy)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	b := NewBrowser(path, "", policy, proxy)
	defer b.Close()
	allowed := strings.ReplaceAll(source.URL, "127.0.0.1", "localhost")
	for _, tc := range []struct{ path, text string }{{"/redirect", "Static article"}, {"/dynamic", "Dynamic article"}, {"/long", "Long article"}} {
		t.Run(tc.path[1:], func(t *testing.T) {
			c, err := b.Capture(t.Context(), allowed+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if c.HTTPStatus != 200 || !strings.Contains(c.InnerText, tc.text) {
				t.Fatalf("%s: %d, %q", c.FinalURL, c.HTTPStatus, c.InnerText)
			}
			if tc.path == "/redirect" && c.FinalURL != allowed+"/article" {
				t.Fatal(c.FinalURL)
			}
			a, err := ParseMHTML(c.MHTML)
			if err != nil {
				t.Fatal(err)
			}
			html, err := Convert(a, c.FinalURL)
			if err != nil || !bytes.Contains(html, []byte(tc.text)) {
				t.Fatalf("archive missing %q: %v", tc.text, err)
			}
			if tc.path == "/long" && !bytes.Contains(html, []byte("data:image/svg+xml")) {
				t.Fatal("lazy image missing from archive")
			}
			for _, img := range []struct {
				data  []byte
				width int
			}{{c.Thumb, 384}, {c.Screenshot, 1280}} {
				dims, err := jpeg.DecodeConfig(bytes.NewReader(img.data))
				if err != nil || dims.Width != img.width {
					t.Fatalf("jpeg: %v %v", dims, err)
				}
				if tc.path == "/long" && img.width == 1280 && dims.Height < 3300 {
					t.Fatal("screenshot cuts off article")
				}
			}
		})
	}
	t.Run("login state", func(t *testing.T) {
		const localMarker = `LOCAL-STORAGE-MARKER "</script>" 你`
		const sessionMarker = "SESSION-STORAGE-MARKER"
		login := &LoginState{
			Cookies: []Cookie{
				{Name: "host-session", Value: "ok", Domain: "localhost", Path: "/login-required", HostOnly: true, HTTPOnly: true, SameSite: "lax"},
				{Name: "domain-session", Value: "ok", Domain: ".localhost", Path: "/"},
				{Name: "api-session", Value: "ok", Domain: ".localhost", Path: "/api", HTTPOnly: true},
			},
			Storage: &PageStorage{
				Origin:  allowed,
				Local:   map[string]string{"__proto__": localMarker},
				Session: map[string]string{"token": sessionMarker},
			},
			UserAgent: loginUA,
		}
		// 测试代理按系统 DNS 解析，使用 localhost 上的域 Cookie 和不同路径模拟兄弟子域名的独立 Cookie。
		for _, tc := range []struct {
			name        string
			login       *LoginState
			wantMarkers bool
		}{
			{"with login", login, true},
			{"next capture without login", nil, false},
			{"storage for another port", &LoginState{Storage: &PageStorage{
				Origin: "http://localhost", Local: login.Storage.Local, Session: login.Storage.Session,
			}}, false},
		} {
			c, err := b.Capture(t.Context(), allowed+"/login-required", tc.login)
			if err != nil {
				t.Fatal(err)
			}
			if c.HTTPStatus != 200 {
				t.Fatalf("%s: status = %d", tc.name, c.HTTPStatus)
			}
			for _, marker := range []string{"LOGGED-IN-MARKER", "API-COOKIE-MARKER", localMarker, sessionMarker, "USER-AGENT-MARKER"} {
				if got := strings.Contains(c.InnerText, marker); got != tc.wantMarkers {
					t.Errorf("%s: marker %q present = %t, want %t, text = %q", tc.name, marker, got, tc.wantMarkers, c.InnerText)
				}
			}
		}
	})
	for _, tc := range []struct {
		path, msg string
		retry     bool
	}{{"/binary", "内容类型", false}, {"/attachment", "下载", false}, {"/private", "网络策略", false}, {"/404", "404", false}, {"/503", "503", true}} {
		t.Run(tc.path[1:], func(t *testing.T) {
			_, err := b.Capture(context.Background(), allowed+tc.path, nil)
			if err == nil || Retryable(err) != tc.retry || !strings.Contains(UserMessage(err), tc.msg) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	t.Run("parallel limits", func(t *testing.T) {
		limited := NewBrowser(path, "", policy, proxy)
		defer limited.Close()
		limited.mainLimit = 10 << 10
		limited.mhtmlLimit = 4096
		type outcome struct {
			path    string
			capture *Capture
			err     error
		}
		results := make(chan outcome, 3)
		for _, route := range []string{"/large-archive", "/large-dom", "/article"} {
			go func() { c, err := limited.Capture(t.Context(), allowed+route, nil); results <- outcome{route, c, err} }()
		}
		for range 3 {
			got := <-results
			if got.path == "/article" {
				if got.err != nil || got.capture == nil || len(got.capture.MHTML) == 0 {
					t.Errorf("concurrent capture: %v", got.err)
				}
			} else if got.err == nil || Retryable(got.err) || !strings.Contains(UserMessage(got.err), "上限") {
				t.Errorf("%s: %v", got.path, got.err)
			}
		}
	})

	if _, err := b.Capture(t.Context(), source.URL, nil); err == nil || Retryable(err) || !strings.Contains(UserMessage(err), "网络策略") {
		t.Fatalf("loopback: %v", err)
	}
}
