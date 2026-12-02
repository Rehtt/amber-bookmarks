package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const indexHTML = "<!doctype html><title>bookmark</title>"

func testUI() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        {Data: []byte(indexHTML)},
		"assets/app-abc.js": {Data: []byte("console.log(1)")},
		"favicon.svg":       {Data: []byte("<svg/>")},
	}
}

func do(t *testing.T, h http.Handler, method, target string) *http.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec.Result()
}

func TestSPA(t *testing.T) {
	h := New(Deps{}, testUI())

	tests := []struct {
		name         string
		method, path string
		status       int
		body         string // 非空时要求 body 完全相等
		cache        string // 非空时要求 Cache-Control 完全相等
		json404      bool
	}{
		{"根路径", "GET", "/", 200, indexHTML, "no-cache", false},
		{"客户端路由", "GET", "/bookmarks/1", 200, indexHTML, "no-cache", false},
		{"设置页", "GET", "/settings", 200, indexHTML, "no-cache", false},
		{"HEAD 客户端路由", "HEAD", "/bookmarks/1", 200, "", "no-cache", false},
		{"带哈希的资源", "GET", "/assets/app-abc.js", 200, "console.log(1)", "public, max-age=31536000, immutable", false},
		{"根目录静态文件", "GET", "/favicon.svg", 200, "<svg/>", "no-cache", false},
		{"缺失的资源", "GET", "/assets/missing.js", 404, "", "", false},
		{"assets 目录本身", "GET", "/assets", 404, "", "", false},
		{"assets 目录带斜杠", "GET", "/assets/", 404, "", "", false},
		{"缺失的 favicon", "GET", "/favicon.ico", 404, "", "", false},
		{"存档路径不回退", "GET", "/archive/1/page.html", 404, "", "", false},
		// 不带点的路径只靠保留前缀判断，删掉 /archive 前缀时这条会失败。
		{"存档路径不带点也不回退", "GET", "/archive/1", 404, "", "", false},
		{"存档根路径", "GET", "/archive", 404, "", "", false},
		{"编码斜杠的 API 路径", "GET", "/api%2fx", 404, "", "", true},
		{"/index.html 不重定向", "GET", "/index.html", 200, indexHTML, "no-cache", false},
		{"/api", "GET", "/api", 404, "", "", true},
		{"/api/x", "GET", "/api/x", 404, "", "", true},
		{"POST /api/x", "POST", "/api/x", 404, "", "", true},
		{"POST 客户端路由", "POST", "/bookmarks/1", 405, "", "", false},
		{"healthz", "GET", "/healthz", 200, "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := do(t, h, tt.method, tt.path)
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			if tt.body != "" && string(body) != tt.body {
				t.Fatalf("body = %q, want %q", body, tt.body)
			}
			if tt.method == "HEAD" && len(body) != 0 {
				t.Fatalf("HEAD 响应不应有 body: %q", body)
			}
			if tt.cache != "" {
				if got := resp.Header.Get("Cache-Control"); got != tt.cache {
					t.Fatalf("Cache-Control = %q, want %q", got, tt.cache)
				}
			}
			if tt.status == 404 && strings.Contains(string(body), "<title>bookmark</title>") {
				t.Fatalf("404 响应不应回退到 index.html")
			}
			if tt.json404 {
				var e errorBody
				if err := json.Unmarshal(body, &e); err != nil {
					t.Fatalf("body 不是 JSON: %v (%q)", err, body)
				}
				if e.Error.Code != "not_found" {
					t.Fatalf("error.code = %q", e.Error.Code)
				}
				if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
					t.Fatalf("Content-Type = %q", ct)
				}
			}
		})
	}
}

func TestHealthz(t *testing.T) {
	resp := do(t, New(Deps{}, testUI()), "GET", "/healthz")
	var got map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "ok" {
		t.Fatalf("got %v", got)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := New(Deps{}, testUI())
	paths := []string{
		"/", "/bookmarks/1", "/api/x", "/healthz", "/assets/app-abc.js",
		"/archive/1", "/archive/1/page.html",
		// 解码后以 /archive/ 开头，但 mux 按转义路径路由，实际由 SPA handler 响应 index.html。
		"/archive/..%2fbookmarks/1", "/archive/x/..%2f..%2f", "/archive%2f..%2fsettings",
		"/api%2fx",
	}
	for _, p := range paths {
		resp := do(t, h, "GET", p)
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", p, got)
		}
		if got := resp.Header.Get("Content-Security-Policy"); got != appCSP {
			t.Errorf("%s: CSP = %q", p, got)
		}
	}
}

// 阶段 2 加存档 handler 时，补一条测试：存档响应不能带 X-Frame-Options: DENY 和 frame-ancestors 'none'，
// 否则应用页的 iframe 无法显示存档。存档路由必须注册在 withSecurityHeaders 之外。
