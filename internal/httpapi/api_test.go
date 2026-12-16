package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/auth"
	"github.com/rehtt/amber-bookmarks/internal/jobs"
	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

const (
	testUser = "admin"
	testPass = "correct horse"
)

type testEnv struct {
	files    *snapshot.Files
	filesDir string
	t        *testing.T
	srv      *httptest.Server
	auth     *auth.Service
	store    *store.Store
	runner   *jobs.Runner
	clock    *testClock
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newEnv(t *testing.T) *testEnv { return newEnvWith(t, Deps{}) }

// newEnvWith 用 extra 里的字段补充默认依赖（Store、Auth、Files、Runner 由它自己创建）。
func newEnvWith(t *testing.T, extra Deps) *testEnv {
	return newEnvWithCapturer(t, extra, nil)
}

func newEnvWithCapturer(t *testing.T, extra Deps, capturer snapshot.Capturer) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &testClock{t: time.Unix(1_700_000_000, 0)}
	st.SetClock(clk.Now)
	a, err := auth.New(context.Background(), st, auth.Options{
		Clock: clk.Now, Params: auth.Params{Memory: 64, Time: 1, Threads: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	ui := fstest.MapFS{"index.html": {Data: []byte(indexHTML)}}
	filesDir := t.TempDir()
	files, err := snapshot.NewFiles(filesDir)
	if err != nil {
		t.Fatal(err)
	}
	runnerOptions := jobs.Options{Store: st, Files: files, LLMAPIKey: extra.LLMAPIKey, Clock: clk, Capturer: capturer}
	if extra.LLM != nil {
		runnerOptions.Summarizer = extra.LLM
	}
	runner := jobs.New(runnerOptions)
	srv := httptest.NewServer(New(Deps{Browser: extra.Browser, Store: st, Auth: a, Files: files, Runner: runner, MinIntervalMinutes: extra.MinIntervalMinutes,
		LLM: extra.LLM, LLMAPIKey: extra.LLMAPIKey, ApplyProxy: extra.ApplyProxy}, ui))
	t.Cleanup(srv.Close)
	return &testEnv{t: t, srv: srv, auth: a, store: st, runner: runner, clock: clk, files: files, filesDir: filesDir}
}

// client 是带 cookie jar 的客户端，模拟一个浏览器。
type client struct {
	t   *testing.T
	env *testEnv
	c   *http.Client
}

func (e *testEnv) newClient() *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: e.t, env: e, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
}

// setup 完成首次设置并登录，返回已登录的客户端。
func (e *testEnv) loggedIn() *client {
	e.t.Helper()
	c := e.newClient()
	if e.auth.SetupToken() != "" {
		resp := c.postJSON("/api/auth/setup", map[string]any{
			"token": e.auth.SetupToken(), "username": testUser, "password": testPass,
		})
		mustStatus(e.t, resp, 200)
		return c
	}
	mustStatus(e.t, c.postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass}), 200)
	return c
}

type result struct {
	*http.Response
	body []byte
}

func (c *client) do(method, path string, body any, hdr map[string]string) result {
	c.t.Helper()
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.env.srv.URL+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return result{resp, b}
}

func (c *client) get(path string) result          { return c.do("GET", path, nil, nil) }
func (c *client) del(path string) result          { return c.do("DELETE", path, nil, nil) }
func (c *client) postJSON(p string, b any) result { return c.do("POST", p, b, nil) }
func (c *client) patchJSON(p string, b any) result {
	return c.do("PATCH", p, b, nil)
}

func mustStatus(t *testing.T, r result, want int) {
	t.Helper()
	if r.StatusCode != want {
		t.Fatalf("%s %s: status = %d, want %d, body = %s", r.Request.Method, r.Request.URL.Path, r.StatusCode, want, r.body)
	}
}

func (r result) json(v any) {
	if err := json.Unmarshal(r.body, v); err != nil {
		panic(fmt.Sprintf("body 不是预期的 JSON: %v\n%s", err, r.body))
	}
}

func (r result) errCode() string {
	var e errorBody
	r.json(&e)
	return e.Error.Code
}

func (c *client) createBookmark(body map[string]any) bookmarkJSON {
	c.t.Helper()
	r := c.postJSON("/api/bookmarks", body)
	mustStatus(c.t, r, 201)
	var b bookmarkJSON
	r.json(&b)
	return b
}

func TestAuthRequired(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	anon := env.newClient()

	protected := []struct{ method, path string }{
		{"GET", "/api/bookmarks"}, {"POST", "/api/bookmarks"},
		{"GET", "/api/bookmarks/1"}, {"PATCH", "/api/bookmarks/1"}, {"DELETE", "/api/bookmarks/1"},
		{"GET", "/api/tags"}, {"PATCH", "/api/tags/1"}, {"DELETE", "/api/tags/1"},
		{"POST", "/api/auth/logout"}, {"POST", "/api/auth/password"},
	}
	for _, p := range protected {
		r := anon.do(p.method, p.path, map[string]any{}, nil)
		if r.StatusCode != 401 || r.errCode() != "unauthenticated" {
			t.Errorf("%s %s 未登录 = %d %s", p.method, p.path, r.StatusCode, r.body)
		}
	}
	mustStatus(t, c.get("/api/bookmarks"), 200)

	// 公开路径和未知 API 路径不要求登录；未知路径返回 404 而不是 401，不泄露什么存在。
	mustStatus(t, anon.get("/api/auth/status"), 200)
	mustStatus(t, anon.get("/healthz"), 200)
	mustStatus(t, anon.get("/"), 200)
	if r := anon.get("/api/nope"); r.StatusCode != 404 || r.errCode() != "not_found" {
		t.Errorf("/api/nope = %d %s", r.StatusCode, r.body)
	}
}

func TestSetupFlow(t *testing.T) {
	env := newEnv(t)
	c := env.newClient()

	var st statusResp
	r := c.get("/api/auth/status")
	mustStatus(t, r, 200)
	r.json(&st)
	if !st.SetupRequired || st.Authenticated {
		t.Fatalf("初始状态 = %+v", st)
	}
	if r := c.get("/api/bookmarks"); r.StatusCode != 401 {
		t.Errorf("未 setup 时访问书签 = %d", r.StatusCode)
	}
	if r := c.postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass}); r.StatusCode != 409 || r.errCode() != "setup_required" {
		t.Errorf("未 setup 时登录 = %d %s", r.StatusCode, r.body)
	}

	// token 错误 403，参数不合法 400（不消耗 token）。
	r = c.postJSON("/api/auth/setup", map[string]any{"token": "wrong", "username": testUser, "password": testPass})
	if r.StatusCode != 403 || r.errCode() != "invalid_setup_token" {
		t.Errorf("错误 token = %d %s", r.StatusCode, r.body)
	}
	tok := env.auth.SetupToken()
	r = c.postJSON("/api/auth/setup", map[string]any{"token": tok, "username": testUser, "password": "short"})
	if r.StatusCode != 400 {
		t.Errorf("弱密码 = %d %s", r.StatusCode, r.body)
	}

	r = c.postJSON("/api/auth/setup", map[string]any{"token": tok, "username": testUser, "password": testPass})
	mustStatus(t, r, 200)
	var setCookie *http.Cookie
	for _, ck := range r.Cookies() {
		if ck.Name == auth.CookieName {
			setCookie = ck
		}
	}
	if setCookie == nil || !setCookie.HttpOnly || setCookie.SameSite != http.SameSiteLaxMode || setCookie.Path != "/" {
		t.Errorf("setup 应下发会话 cookie: %+v", setCookie)
	}
	mustStatus(t, c.get("/api/bookmarks"), 200) // setup 后直接登录

	r = c.get("/api/auth/status")
	r.json(&st)
	if st.SetupRequired || !st.Authenticated || st.Username != testUser {
		t.Errorf("setup 后状态 = %+v", st)
	}

	// 重复 setup 被拒绝，即使 token 对。
	r = env.newClient().postJSON("/api/auth/setup", map[string]any{"token": tok, "username": "x", "password": "another pass"})
	if r.StatusCode != 409 || r.errCode() != "already_setup" {
		t.Errorf("重复 setup = %d %s", r.StatusCode, r.body)
	}
}

func TestLoginLogout(t *testing.T) {
	env := newEnv(t)
	env.loggedIn()
	c := env.newClient()

	for _, body := range []map[string]any{
		{"username": testUser, "password": "wrong"},
		{"username": "nobody", "password": testPass},
	} {
		if r := c.postJSON("/api/auth/login", body); r.StatusCode != 401 || r.errCode() != "invalid_credentials" {
			t.Errorf("登录失败 = %d %s", r.StatusCode, r.body)
		}
	}
	mustStatus(t, c.get("/api/bookmarks"), 401)

	mustStatus(t, c.postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass}), 200)
	mustStatus(t, c.get("/api/bookmarks"), 200)
	mustStatus(t, c.postJSON("/api/auth/logout", map[string]any{}), 204)
	mustStatus(t, c.get("/api/bookmarks"), 401)
}

func TestLoginRateLimit(t *testing.T) {
	env := newEnv(t)
	env.loggedIn()
	c := env.newClient()
	bad := map[string]any{"username": testUser, "password": "wrong"}
	for i := range 10 {
		if r := c.postJSON("/api/auth/login", bad); r.StatusCode != 401 {
			t.Fatalf("第 %d 次 = %d", i+1, r.StatusCode)
		}
	}
	r := c.postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass})
	if r.StatusCode != 429 || r.errCode() != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("锁定后 = %d %s retry-after=%q", r.StatusCode, r.body, r.Header.Get("Retry-After"))
	}
	env.clock.Advance(61 * time.Second)
	mustStatus(t, c.postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass}), 200)
}

func TestCrossOriginWritesRejected(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	host := strings.TrimPrefix(env.srv.URL, "http://")

	loginBody := map[string]any{"username": testUser, "password": testPass}
	tests := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"跨源 Origin", map[string]string{"Origin": "http://evil.example"}, 403},
		{"不透明源 Origin: null（来自 sandbox 的存档页）", map[string]string{"Origin": "null"}, 403},
		{"Sec-Fetch-Site: cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"Sec-Fetch-Site: same-site", map[string]string{"Sec-Fetch-Site": "same-site"}, 403},
		{"同源 Origin", map[string]string{"Origin": "http://" + host}, 200},
		{"Sec-Fetch-Site: same-origin", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200},
		{"没有这两个头（curl 等非浏览器客户端）", nil, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := c.do("POST", "/api/auth/login", loginBody, tt.hdr)
			if r.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d, body = %s", r.StatusCode, tt.want, r.body)
			}
			if tt.want == 403 && r.errCode() != "cross_origin" {
				t.Errorf("拒绝响应应是 JSON 错误: %s", r.body)
			}
		})
	}

	// 写接口一律拒绝跨源，不只是登录。书签不能被跨源创建。
	r := c.do("POST", "/api/bookmarks", map[string]any{"url": "https://evil.example/"}, map[string]string{"Origin": "http://evil.example"})
	if r.StatusCode != 403 {
		t.Errorf("跨源创建书签 = %d", r.StatusCode)
	}
	if res, _ := env.store.ListBookmarks(context.Background(), store.ListParams{}); res.Total != 0 {
		t.Errorf("被拒绝的请求不应产生书签: total = %d", res.Total)
	}
	// 读请求不受影响。
	mustStatus(t, c.do("GET", "/api/bookmarks", nil, map[string]string{"Origin": "http://evil.example"}), 200)
}

func TestRequestBodyValidation(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()

	tests := []struct {
		name   string
		body   any
		hdr    map[string]string
		status int
		code   string
	}{
		{"Content-Type 缺失", `{"url":"https://a.example/"}`, map[string]string{"Content-Type": ""}, 415, "unsupported_media_type"},
		{"Content-Type 是表单", `url=https://a.example/`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, 415, "unsupported_media_type"},
		{"Content-Type 是 text/plain", `{"url":"https://a.example/"}`, map[string]string{"Content-Type": "text/plain"}, 415, "unsupported_media_type"},
		{"带 charset 的 JSON 可接受", `{"url":"https://charset.example/"}`, map[string]string{"Content-Type": "application/json; charset=utf-8"}, 201, ""},
		{"不是 JSON", `not json`, nil, 400, "invalid_json"},
		{"未知字段", `{"url":"https://a.example/","unknown_option":true}`, nil, 400, "invalid_json"},
		{"JSON 后有多余内容", `{"url":"https://a.example/"}{"x":1}`, nil, 400, "invalid_json"},
		{"类型不对", `{"url":123}`, nil, 400, "invalid_json"},
		{"body 过大", `{"url":"https://a.example/","description":"` + strings.Repeat("x", 1<<20) + `"}`, nil, 413, "request_too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := c.do("POST", "/api/bookmarks", tt.body, tt.hdr)
			if r.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d, body = %.200s", r.StatusCode, tt.status, r.body)
			}
			if tt.code != "" && r.errCode() != tt.code {
				t.Errorf("code = %q, want %q", r.errCode(), tt.code)
			}
		})
	}
}

func TestBookmarkCRUD(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()

	b := c.createBookmark(map[string]any{
		"url": "https://Example.com/a#frag", "title": "  示例  ", "description": "描述",
		"tags": []string{"Go", "web"},
	})
	if b.ID == 0 || b.URL != "https://Example.com/a#frag" || b.Title != "示例" || b.Description != "描述" {
		t.Errorf("创建结果 = %+v", b)
	}
	if fmt.Sprint(b.Tags) != "[Go web]" || b.SnapshotIntervalMinutes != nil || b.CreatedAt == 0 || b.LastError != nil {
		t.Errorf("创建结果 = %+v", b)
	}
	path := fmt.Sprintf("/api/bookmarks/%d", b.ID)

	var got bookmarkJSON
	r := c.get(path)
	mustStatus(t, r, 200)
	r.json(&got)
	if got.ID != b.ID || got.Title != "示例" {
		t.Errorf("GET = %+v", got)
	}

	// 只传 title：其他字段保持不变。
	r = c.patchJSON(path, map[string]any{"title": "新标题"})
	mustStatus(t, r, 200)
	r.json(&got)
	if got.Title != "新标题" || got.Description != "描述" || fmt.Sprint(got.Tags) != "[Go web]" {
		t.Errorf("部分更新 = %+v", got)
	}
	// 清空描述：空串是合法值，与“不传”不同。
	r = c.patchJSON(path, map[string]any{"description": ""})
	r.json(&got)
	if got.Description != "" || got.Title != "新标题" {
		t.Errorf("清空描述 = %+v", got)
	}
	r = c.patchJSON(path, map[string]any{"tags": []string{}})
	r.json(&got)
	if len(got.Tags) != 0 || got.Tags == nil {
		t.Errorf("清空标签应得到空数组而不是 null: %+v", got.Tags)
	}
	r = c.patchJSON(path, map[string]any{"url": "https://other.example/"})
	mustStatus(t, r, 200)

	mustStatus(t, c.del(path), 204)
	mustStatus(t, c.get(path), 404)
	mustStatus(t, c.del(path), 404)
	mustStatus(t, c.patchJSON(path, map[string]any{"title": "x"}), 404)
	for _, bad := range []string{"/api/bookmarks/abc", "/api/bookmarks/0", "/api/bookmarks/-1", "/api/bookmarks/99999999999999999999"} {
		if r := c.get(bad); r.StatusCode != 404 {
			t.Errorf("GET %s = %d, want 404", bad, r.StatusCode)
		}
	}
}

func TestCreateValidationAndDuplicates(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	first := c.createBookmark(map[string]any{"url": "https://example.com/a"})

	for _, dup := range []string{"https://example.com/a", "HTTPS://EXAMPLE.COM:443/a#x"} {
		r := c.postJSON("/api/bookmarks", map[string]any{"url": dup})
		var e errorBody
		r.json(&e)
		if r.StatusCode != 409 || e.Error.Code != "duplicate_url" || e.Error.ExistingID == nil || *e.Error.ExistingID != first.ID {
			t.Errorf("重复 %q = %d %s", dup, r.StatusCode, r.body)
		}
	}

	// 改成别人的 URL 也是 409，带上冲突的书签 id。
	second := c.createBookmark(map[string]any{"url": "https://example.com/b"})
	r := c.patchJSON(fmt.Sprintf("/api/bookmarks/%d", second.ID), map[string]any{"url": "https://example.com/a"})
	var e errorBody
	r.json(&e)
	if r.StatusCode != 409 || e.Error.ExistingID == nil || *e.Error.ExistingID != first.ID {
		t.Errorf("PATCH 为重复 URL = %d %s", r.StatusCode, r.body)
	}

	tooManyTags := make([]string, 33)
	for i := range tooManyTags {
		tooManyTags[i] = fmt.Sprintf("t%d", i)
	}
	bad := []struct {
		name string
		body map[string]any
		code string
	}{
		{"空 URL", map[string]any{"url": ""}, "invalid_url"},
		{"缺少 URL", map[string]any{"title": "x"}, "invalid_url"},
		{"ftp", map[string]any{"url": "ftp://example.com/"}, "invalid_url"},
		{"javascript", map[string]any{"url": "javascript:alert(1)"}, "invalid_url"},
		{"file", map[string]any{"url": "file:///etc/passwd"}, "invalid_url"},
		{"标题过长", map[string]any{"url": "https://a.example/", "title": strings.Repeat("长", 501)}, "invalid_request"},
		{"描述过长", map[string]any{"url": "https://a.example/", "description": strings.Repeat("x", 5001)}, "invalid_request"},
		{"空标签", map[string]any{"url": "https://a.example/", "tags": []string{" "}}, "invalid_request"},
		{"标签过长", map[string]any{"url": "https://a.example/", "tags": []string{strings.Repeat("x", 65)}}, "invalid_request"},
		{"标签太多", map[string]any{"url": "https://a.example/", "tags": tooManyTags}, "invalid_request"},
		{"间隔太小", map[string]any{"url": "https://a.example/", "snapshot_interval_minutes": 59}, "invalid_request"},
		{"间隔为负", map[string]any{"url": "https://a.example/", "snapshot_interval_minutes": -1}, "invalid_request"},
		{"间隔超过一年", map[string]any{"url": "https://a.example/", "snapshot_interval_minutes": 525601}, "invalid_request"},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			r := c.postJSON("/api/bookmarks", tt.body)
			if r.StatusCode != 400 || r.errCode() != tt.code {
				t.Errorf("= %d %s, want 400 %s", r.StatusCode, r.body, tt.code)
			}
		})
	}
	for _, ok := range []int{0, 60, 525600} {
		c.createBookmark(map[string]any{"url": fmt.Sprintf("https://interval.example/%d", ok), "snapshot_interval_minutes": ok})
	}
}

// PATCH 的 snapshot_interval_minutes 有三种状态：不出现（不改）、null（继承全局）、数字。
func TestPatchIntervalThreeStates(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://a.example/", "snapshot_interval_minutes": 1440})
	path := fmt.Sprintf("/api/bookmarks/%d", b.ID)

	patch := func(body string) bookmarkJSON {
		t.Helper()
		r := c.do("PATCH", path, body, nil)
		mustStatus(t, r, 200)
		var out bookmarkJSON
		r.json(&out)
		return out
	}
	val := func(b bookmarkJSON) string {
		if b.SnapshotIntervalMinutes == nil {
			return "null"
		}
		return fmt.Sprint(*b.SnapshotIntervalMinutes)
	}

	if got := val(patch(`{"title":"x"}`)); got != "1440" {
		t.Errorf("字段不出现应保持不变: %s", got)
	}
	if got := val(patch(`{"snapshot_interval_minutes":0}`)); got != "0" {
		t.Errorf("0 = 关闭自动更新: %s", got)
	}
	if got := val(patch(`{"snapshot_interval_minutes":10080}`)); got != "10080" {
		t.Errorf("数字应覆盖: %s", got)
	}
	if got := val(patch(`{"snapshot_interval_minutes":null}`)); got != "null" {
		t.Errorf("null 应改为继承全局: %s", got)
	}
	if got := val(patch(`{"title":"y"}`)); got != "null" {
		t.Errorf("继承全局后不出现字段应保持 null: %s", got)
	}

	if r := c.do("PATCH", path, `{"snapshot_interval_minutes":30}`, nil); r.StatusCode != 400 {
		t.Errorf("间隔 30 = %d", r.StatusCode)
	}
	if r := c.do("PATCH", path, `{}`, nil); r.StatusCode != 400 || r.errCode() != "invalid_request" {
		t.Errorf("空 PATCH = %d %s", r.StatusCode, r.body)
	}
}

func TestListSearchFilterPaging(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	for i := range 5 {
		c.createBookmark(map[string]any{
			"url": fmt.Sprintf("https://site%d.example/", i), "title": fmt.Sprintf("站点 %d", i),
			"tags": []string{"all", fmt.Sprintf("n%d", i%2)},
		})
	}
	c.createBookmark(map[string]any{"url": "https://rust-lang.org/", "title": "Rust", "description": "系统编程语言", "tags": []string{"lang"}})

	type list struct {
		Items    []bookmarkJSON `json:"items"`
		Total    int            `json:"total"`
		Page     int            `json:"page"`
		PageSize int            `json:"page_size"`
	}
	fetch := func(q string) list {
		t.Helper()
		r := c.get("/api/bookmarks" + q)
		mustStatus(t, r, 200)
		var l list
		r.json(&l)
		return l
	}

	if l := fetch(""); l.Total != 6 || len(l.Items) != 6 || l.Page != 1 || l.PageSize != 20 || l.Items[0].Title != "Rust" {
		t.Errorf("默认列表 = total %d items %d page %d size %d first %q", l.Total, len(l.Items), l.Page, l.PageSize, l.Items[0].Title)
	}
	if l := fetch("?page=2&page_size=4"); l.Total != 6 || len(l.Items) != 2 || l.Page != 2 || l.PageSize != 4 {
		t.Errorf("第 2 页 = %+v", l)
	}
	if l := fetch("?page_size=1000"); l.PageSize != 100 {
		t.Errorf("page_size 应封顶 100: %d", l.PageSize)
	}
	if l := fetch("?q=" + "编程"); l.Total != 1 || l.Items[0].Title != "Rust" {
		t.Errorf("搜描述 = %+v", l)
	}
	if l := fetch("?tag=N0"); l.Total != 3 {
		t.Errorf("标签筛选(不区分大小写) total = %d, want 3", l.Total)
	}
	if l := fetch("?tag=all&q=" + "站点+3"); l.Total != 1 || l.Items[0].Title != "站点 3" {
		t.Errorf("标签加搜索 = %+v", l)
	}
	if l := fetch("?sort=oldest"); l.Items[0].Title != "站点 0" {
		t.Errorf("oldest 第一条 = %q", l.Items[0].Title)
	}
	if l := fetch("?q=%25"); l.Total != 0 || l.Items == nil {
		t.Errorf("通配符按字面匹配，空结果应是 [] 而不是 null: %+v", l)
	}

	for _, q := range []string{"?page=x", "?page_size=1.5", "?sort=random", "?q=" + strings.Repeat("a", 201)} {
		if r := c.get("/api/bookmarks" + q); r.StatusCode != 400 || r.errCode() != "invalid_request" {
			t.Errorf("GET %.40s = %d %s", q, r.StatusCode, r.body)
		}
	}
}

func TestListBookmarkSnapshotTextSearch(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	article := c.createBookmark(map[string]any{"url": "https://article.example/", "title": "Article", "snapshot_now": false})
	metadata := c.createBookmark(map[string]any{"url": "https://metadata.example/", "title": "needle", "snapshot_now": false})
	sn, err := e.store.InsertSnapshot(t.Context(), store.NewSnapshot{BookmarkID: article.ID, Text: "up\n\tneedle down"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.InsertSnapshot(t.Context(), store.NewSnapshot{BookmarkID: metadata.ID, Text: "unrelated text"}); err != nil {
		t.Fatal(err)
	}

	fetchPage := func(page int) map[string]json.RawMessage {
		t.Helper()
		r := c.get(fmt.Sprintf("/api/bookmarks?q=needle&sort=oldest&page_size=1&page=%d", page))
		mustStatus(t, r, http.StatusOK)
		var l struct {
			Items []map[string]json.RawMessage `json:"items"`
			Total int                          `json:"total"`
		}
		r.json(&l)
		if l.Total != 2 || len(l.Items) != 1 {
			t.Fatalf("page %d: %s", page, r.body)
		}
		return l.Items[0]
	}
	item := fetchPage(1)
	for field, want := range map[string]string{
		"id":                       strconv.FormatInt(article.ID, 10),
		"text_snippet":             `"up needle down"`,
		"text_snippet_snapshot_id": strconv.FormatInt(sn.ID, 10),
		"text_snippet_captured_at": strconv.FormatInt(sn.CapturedAt, 10),
	} {
		if got := string(item[field]); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	metadataItem := fetchPage(2)
	if string(metadataItem["id"]) != strconv.FormatInt(metadata.ID, 10) {
		t.Errorf("metadata match = %v", metadataItem)
	}
	r := c.get(fmt.Sprintf("/api/bookmarks/%d", article.ID))
	mustStatus(t, r, http.StatusOK)
	var detail map[string]json.RawMessage
	r.json(&detail)
	for _, field := range []string{"text_snippet", "text_snippet_snapshot_id", "text_snippet_captured_at"} {
		if _, ok := metadataItem[field]; ok {
			t.Errorf("只命中标题的列表项包含 %s", field)
		}
		if _, ok := detail[field]; ok {
			t.Errorf("详情包含 %s", field)
		}
	}

	for _, q := range []string{`a"b`, "OR", "NOT", "*", "(", "x:y", "needle OR other", `"needle`, "(needle", "needle*", "ne\x00edle"} {
		t.Run(q, func(t *testing.T) {
			mustStatus(t, c.get("/api/bookmarks?q="+url.QueryEscape(q)), http.StatusOK)
		})
	}
}

func TestListBookmarkSnapshotTextSearchSpecialQueries(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	article := c.createBookmark(map[string]any{"url": "https://article.example/", "snapshot_now": false})
	other := c.createBookmark(map[string]any{"url": "https://other.example/", "snapshot_now": false})
	const phrase = "foo AND bar"
	if _, err := e.store.InsertSnapshot(t.Context(), store.NewSnapshot{BookmarkID: article.ID, Text: phrase}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.InsertSnapshot(t.Context(), store.NewSnapshot{BookmarkID: other.ID, Text: "foo then bar"}); err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{`"`, `"""`, "AND", "a OR b", "NOT x", "abc*", "(((", "NEAR(a b)", "^abc", "a\x00bc"} {
		t.Run(q, func(t *testing.T) {
			mustStatus(t, c.get("/api/bookmarks?q="+url.QueryEscape(q)), http.StatusOK)
		})
	}

	t.Run(phrase, func(t *testing.T) {
		r := c.get("/api/bookmarks?q=" + url.QueryEscape(phrase))
		mustStatus(t, r, http.StatusOK)
		var list struct {
			Items []bookmarkJSON `json:"items"`
			Total int            `json:"total"`
		}
		r.json(&list)
		if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != article.ID {
			t.Errorf("搜索 %q 应只命中书签 %d: %s", phrase, article.ID, r.body)
		}
	})
}

func TestTagsAPI(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	a := c.createBookmark(map[string]any{"url": "https://a.example/", "tags": []string{"golang", "x"}})
	b := c.createBookmark(map[string]any{"url": "https://b.example/", "tags": []string{"Go"}})

	type tagList struct {
		Items []tagJSON `json:"items"`
	}
	listTags := func() []tagJSON {
		var l tagList
		r := c.get("/api/tags")
		mustStatus(t, r, 200)
		r.json(&l)
		return l.Items
	}
	find := func(name string) tagJSON {
		for _, tg := range listTags() {
			if tg.Name == name {
				return tg
			}
		}
		t.Fatalf("找不到标签 %q: %+v", name, listTags())
		return tagJSON{}
	}

	if tg := find("golang"); tg.Count != 1 {
		t.Errorf("golang = %+v", tg)
	}

	// 重命名为已有标签（大小写不同）：合并，返回已有标签。
	type renameResp struct {
		tagJSON
		Merged bool `json:"merged"`
	}
	golang := find("golang")
	r := c.patchJSON(fmt.Sprintf("/api/tags/%d", golang.ID), map[string]any{"name": "GO"})
	mustStatus(t, r, 200)
	var rr renameResp
	r.json(&rr)
	if !rr.Merged || rr.Name != "Go" || rr.Count != 2 || rr.ID == golang.ID {
		t.Errorf("合并 = %+v", rr)
	}
	var got bookmarkJSON
	c.get(fmt.Sprintf("/api/bookmarks/%d", a.ID)).json(&got)
	if fmt.Sprint(got.Tags) != "[Go x]" {
		t.Errorf("书签 a 的标签 = %v", got.Tags)
	}

	// 普通重命名（含只改大小写）。
	x := find("x")
	r = c.patchJSON(fmt.Sprintf("/api/tags/%d", x.ID), map[string]any{"name": "X"})
	r.json(&rr)
	if r.StatusCode != 200 || rr.Merged || rr.Name != "X" || rr.ID != x.ID {
		t.Errorf("改大小写 = %d %+v", r.StatusCode, rr)
	}

	if r := c.patchJSON(fmt.Sprintf("/api/tags/%d", x.ID), map[string]any{"name": "  "}); r.StatusCode != 400 {
		t.Errorf("空名字 = %d", r.StatusCode)
	}
	if r := c.patchJSON("/api/tags/99999", map[string]any{"name": "z"}); r.StatusCode != 404 {
		t.Errorf("不存在 = %d", r.StatusCode)
	}

	// 删除标签：书签上的关联消失；从书签移除最后一个引用时，标签自动消失。
	xPath := fmt.Sprintf("/api/tags/%d", find("X").ID)
	mustStatus(t, c.del(xPath), 204)
	mustStatus(t, c.del(xPath), 404)
	mustStatus(t, c.del(fmt.Sprintf("/api/bookmarks/%d", a.ID)), 204)
	if tg := find("Go"); tg.Count != 1 {
		t.Errorf("删除书签 a 后 Go 计数 = %d", tg.Count)
	}
	mustStatus(t, c.patchJSON(fmt.Sprintf("/api/bookmarks/%d", b.ID), map[string]any{"tags": []string{}}), 200)
	if tags := listTags(); len(tags) != 0 {
		t.Errorf("无书签引用的标签应被清理: %+v", tags)
	}
}

func TestChangePasswordInvalidatesOtherSessions(t *testing.T) {
	env := newEnv(t)
	a := env.loggedIn()
	b := env.newClient()
	mustStatus(t, b.postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass}), 200)

	if r := a.postJSON("/api/auth/password", map[string]any{"current_password": "wrong", "new_password": "brand new pass"}); r.StatusCode != 403 || r.errCode() != "invalid_credentials" {
		t.Errorf("当前密码错误 = %d %s", r.StatusCode, r.body)
	}
	if r := a.postJSON("/api/auth/password", map[string]any{"current_password": testPass, "new_password": "short"}); r.StatusCode != 400 {
		t.Errorf("新密码太短 = %d", r.StatusCode)
	}
	mustStatus(t, a.postJSON("/api/auth/password", map[string]any{"current_password": testPass, "new_password": "brand new pass"}), 204)

	mustStatus(t, a.get("/api/bookmarks"), 200) // 当前会话保留
	mustStatus(t, b.get("/api/bookmarks"), 401) // 其他会话失效
	if r := env.newClient().postJSON("/api/auth/login", map[string]any{"username": testUser, "password": testPass}); r.StatusCode != 401 {
		t.Errorf("旧密码应失效: %d", r.StatusCode)
	}
	mustStatus(t, env.newClient().postJSON("/api/auth/login", map[string]any{"username": testUser, "password": "brand new pass"}), 200)
}

func TestSessionCookieRenewal(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()

	hasSetCookie := func(r result) bool {
		for _, ck := range r.Cookies() {
			if ck.Name == auth.CookieName && ck.Value != "" {
				return true
			}
		}
		return false
	}
	env.clock.Advance(2 * time.Hour)
	if r := c.get("/api/bookmarks"); r.StatusCode != 200 || hasSetCookie(r) {
		t.Errorf("1 天内不应重发 cookie: %d", r.StatusCode)
	}
	env.clock.Advance(25 * time.Hour)
	if r := c.get("/api/bookmarks"); r.StatusCode != 200 || !hasSetCookie(r) {
		t.Errorf("超过 1 天应重发 cookie 续期: %d", r.StatusCode)
	}
	env.clock.Advance(31 * 24 * time.Hour)
	mustStatus(t, c.get("/api/bookmarks"), 401)
}

func TestAPIResponsesAreNotCachedAndCarrySecurityHeaders(t *testing.T) {
	env := newEnv(t)
	c := env.loggedIn()
	for _, p := range []string{"/api/bookmarks", "/api/tags", "/api/auth/status", "/api/nope"} {
		r := c.get(p)
		if got := r.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q", p, got)
		}
		if r.Header.Get("X-Frame-Options") != "DENY" || r.Header.Get("Content-Security-Policy") != appCSP {
			t.Errorf("%s 缺少安全头", p)
		}
	}
	// 401 响应也不缓存、也带头。
	r := env.newClient().get("/api/bookmarks")
	if r.StatusCode != 401 || r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("401 响应头 = %v", r.Header)
	}
}

func TestSnapshotAPI(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://article.example/"})
	detail := fmt.Sprintf("/api/bookmarks/%d", b.ID)
	latest, err := e.store.LatestJob(t.Context(), store.JobKindSnapshot, b.ID)
	if err != nil || latest.Trigger != store.TriggerCreate {
		t.Fatalf("initial job: %+v, %v", latest, err)
	}
	r := c.postJSON(detail+"/snapshots", nil)
	mustStatus(t, r, 202)
	var manual store.Job
	r.json(&manual)
	if manual.ID != latest.ID || manual.Trigger != store.TriggerManual {
		t.Fatal(manual)
	}
	skipped := c.createBookmark(map[string]any{"url": "https://skip.example/", "snapshot_now": false})
	if _, err = e.store.LatestJob(t.Context(), store.JobKindSnapshot, skipped.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("unexpected first job", err)
	}

	staged, err := e.files.Stage(b.ID, "version", snapshot.Content{HTML: []byte("<p>Saved</p>"), MHTML: []byte("MHTML"), Screenshot: []byte("image"), Thumb: []byte("thumb")})
	if err != nil {
		t.Fatal(err)
	}
	if err := staged.Commit(); err != nil {
		t.Fatal(err)
	}
	sn, err := e.store.InsertSnapshot(t.Context(), store.NewSnapshot{BookmarkID: b.ID, Dir: staged.Dir(), Text: "Saved", FinalURL: b.URL, HasMHTML: true})
	if err != nil {
		t.Fatal(err)
	}
	api := fmt.Sprintf("/api/snapshots/%d", sn.ID)
	archive := fmt.Sprintf("/archive/%d/", sn.ID)
	anon := e.newClient()
	for _, p := range []string{api, api + "/text", detail + "/snapshots", archive + "page.html", archive + "page.mhtml", archive + "screenshot.jpg", archive + "thumb.jpg"} {
		mustStatus(t, anon.get(p), 401)
	}
	for _, tc := range []struct{ path, contains string }{{detail + "/snapshots", `"id":`}, {detail, `"latest_snapshot":{`}, {"/api/bookmarks", `"latest_snapshot_id":`}, {api, `"summaries":[]`}, {api + "/text", `"text":"Saved"`}} {
		r := c.get(tc.path)
		mustStatus(t, r, 200)
		if !bytes.Contains(r.body, []byte(tc.contains)) {
			t.Fatalf("%s: %s", tc.path, r.body)
		}
	}
	for _, name := range []string{"page.html", "page.mhtml", "screenshot.jpg", "thumb.jpg"} {
		r := c.get(archive + name)
		mustStatus(t, r, 200)
		if r.Header.Get("X-Frame-Options") == "DENY" || r.Header.Get("Content-Security-Policy") != archiveCSP || r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("archive headers: %v", r.Header)
		}
		if name == "page.mhtml" && (r.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment")) {
			t.Fatal(r.Header)
		}
	}
	mustStatus(t, c.del(api), 204)
	mustStatus(t, c.get(archive+"page.html"), 404)
	if _, err := e.files.Open(staged.Dir(), "page.html"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("file remained: %v", err)
	}
}

// 无请求体的触发请求不管用 Content-Length: 0 还是 chunked，都应该返回 202。
func TestCaptureAcceptsEmptyChunkedBody(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://article.example/"})
	path := fmt.Sprintf("/api/bookmarks/%d/snapshots", b.ID)

	req, err := http.NewRequest("POST", e.srv.URL+path, io.NopCloser(strings.NewReader("")))
	if err != nil {
		t.Fatal(err)
	}
	if req.ContentLength != -1 && req.ContentLength != 0 {
		t.Fatalf("ContentLength = %d", req.ContentLength)
	}
	req.ContentLength = -1
	resp, err := c.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 202 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
}

// 鉴权失败和找不到快照的错误响应也要带存档的安全响应头。
func TestArchiveErrorResponsesHaveSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	check := func(name string, r result, status int) {
		t.Helper()
		if r.StatusCode != status {
			t.Fatalf("%s: status = %d", name, r.StatusCode)
		}
		if r.Header.Get("Content-Security-Policy") != archiveCSP || r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: 缺少安全响应头: %v", name, r.Header)
		}
	}
	check("未登录", e.newClient().get("/archive/999/page.html"), 401)
	check("快照不存在", e.loggedIn().get("/archive/999/page.html"), 404)
}

func TestSettingsAPI(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()

	mustStatus(t, e.newClient().get("/api/settings"), 401)
	mustStatus(t, e.newClient().do("PUT", "/api/settings", map[string]any{"snapshot_interval_minutes": 60}, nil), 401)

	var got settingsJSON
	r := c.get("/api/settings")
	mustStatus(t, r, 200)
	r.json(&got)
	if got.SnapshotIntervalMinutes != 10080 || got.MinIntervalMinutes != 60 || got.MaxIntervalMinutes != 525600 {
		t.Fatalf("默认设置 = %+v", got)
	}

	for _, v := range []int64{0, 60, 1440, 525600} {
		r = c.do("PUT", "/api/settings", map[string]any{"snapshot_interval_minutes": v}, nil)
		mustStatus(t, r, 200)
		r.json(&got)
		if got.SnapshotIntervalMinutes != v {
			t.Errorf("PUT %d 后返回 %d", v, got.SnapshotIntervalMinutes)
		}
	}
	mustStatus(t, c.get("/api/settings"), 200)

	for name, body := range map[string]any{
		"低于下限": map[string]any{"snapshot_interval_minutes": 59},
		"负数":   map[string]any{"snapshot_interval_minutes": -1},
		"超过一年": map[string]any{"snapshot_interval_minutes": 525601},
		"null": map[string]any{"snapshot_interval_minutes": nil},
		"缺字段":  map[string]any{},
		"未知字段": map[string]any{"snapshot_interval_minutes": 60, "nope": 1},
		"类型错误": map[string]any{"snapshot_interval_minutes": "60"},
	} {
		if r := c.do("PUT", "/api/settings", body, nil); r.StatusCode != 400 {
			t.Errorf("%s: status = %d, body = %s", name, r.StatusCode, r.body)
		}
	}
	// 被拒绝的请求不改变已保存的值。
	r = c.get("/api/settings")
	r.json(&got)
	if got.SnapshotIntervalMinutes != 525600 {
		t.Errorf("非法请求不应修改设置: %+v", got)
	}
}

// 库里的全局间隔损坏时，GET 仍然返回 200 和默认值，并带 invalid_stored_value，保存一次后恢复。
func TestSettingsAPIInvalidStoredValue(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	if err := e.store.SetSetting(t.Context(), "snapshot_interval_minutes", "oops"); err != nil {
		t.Fatal(err)
	}
	var got settingsJSON
	r := c.get("/api/settings")
	mustStatus(t, r, 200)
	r.json(&got)
	if !got.InvalidStoredValue || got.SnapshotIntervalMinutes != 10080 {
		t.Fatalf("损坏时 = %+v", got)
	}
	r = c.do("PUT", "/api/settings", map[string]any{"snapshot_interval_minutes": 1440}, nil)
	mustStatus(t, r, 200)
	got = settingsJSON{}
	r.json(&got)
	if got.InvalidStoredValue || got.SnapshotIntervalMinutes != 1440 {
		t.Fatalf("保存后 = %+v", got)
	}
	if r = c.get("/api/settings"); bytes.Contains(r.body, []byte("invalid_stored_value")) {
		t.Errorf("恢复后不应再带该字段: %s", r.body)
	}
}

func TestJobsAPI(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	a := c.createBookmark(map[string]any{"url": "https://a.example/"})
	b := c.createBookmark(map[string]any{"url": "https://b.example/", "snapshot_now": false})
	ctx := t.Context()

	mustStatus(t, e.newClient().get("/api/jobs"), 401)
	mustStatus(t, e.newClient().postJSON("/api/jobs/1/retry", nil), 401)

	type jobsResp struct {
		Items []struct {
			store.Job
			BookmarkTitle string `json:"bookmark_title"`
			BookmarkURL   string `json:"bookmark_url"`
		} `json:"items"`
	}
	list := func(query string) jobsResp {
		t.Helper()
		r := c.get("/api/jobs" + query)
		mustStatus(t, r, 200)
		var out jobsResp
		r.json(&out)
		return out
	}

	all := list("")
	if len(all.Items) != 1 || all.Items[0].BookmarkID != a.ID || all.Items[0].BookmarkURL != "https://a.example/" || all.Items[0].Trigger != store.TriggerCreate {
		t.Fatalf("全部任务 = %+v", all)
	}
	if got := list("?bookmark_id=" + strconv.FormatInt(b.ID, 10)); len(got.Items) != 0 {
		t.Errorf("没有任务的书签应返回空列表: %+v", got)
	}
	if r := c.get("/api/jobs?status=done"); !bytes.Contains(r.body, []byte(`"items":[]`)) {
		t.Errorf("空列表应序列化为 []: %s", r.body)
	}
	for _, q := range []string{"?status=bogus", "?bookmark_id=abc", "?bookmark_id=0", "?limit=0", "?limit=201", "?limit=x"} {
		if r := c.get("/api/jobs" + q); r.StatusCode != 400 {
			t.Errorf("%s: status = %d", q, r.StatusCode)
		}
	}

	// retry：404、409（queued 的任务不能重试）、202（失败的任务）、再次重试返回同一个活跃任务。
	mustStatus(t, c.postJSON("/api/jobs/9999/retry", nil), 404)
	mustStatus(t, c.postJSON("/api/jobs/abc/retry", nil), 404)
	r := c.postJSON(fmt.Sprintf("/api/jobs/%d/retry", all.Items[0].ID), nil)
	mustStatus(t, r, 409)
	if r.errCode() != "job_not_failed" {
		t.Errorf("错误码 = %s", r.errCode())
	}

	j, err := e.store.ClaimJob(ctx, store.JobKindSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.FailJob(ctx, j.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if got := list("?status=failed"); len(got.Items) != 1 || got.Items[0].ID != j.ID {
		t.Fatalf("failed = %+v", got)
	}
	r = c.postJSON(fmt.Sprintf("/api/jobs/%d/retry", j.ID), nil)
	mustStatus(t, r, 202)
	var first store.Job
	r.json(&first)
	if first.ID == j.ID || first.Status != store.JobQueued || first.BookmarkID != a.ID {
		t.Fatalf("重试 = %+v", first)
	}
	r = c.postJSON(fmt.Sprintf("/api/jobs/%d/retry", j.ID), nil)
	mustStatus(t, r, 202)
	var second store.Job
	r.json(&second)
	if second.ID != first.ID {
		t.Errorf("已有活跃任务时应返回它: %d != %d", second.ID, first.ID)
	}
}

// 间隔下限由部署参数决定：开发模式放宽到 1 分钟。
func TestMinIntervalFollowsDeps(t *testing.T) {
	e := newEnvWith(t, Deps{MinIntervalMinutes: 1})
	c := e.loggedIn()
	var got settingsJSON
	r := c.get("/api/settings")
	r.json(&got)
	if got.MinIntervalMinutes != 1 {
		t.Fatalf("settings = %+v", got)
	}
	mustStatus(t, c.do("PUT", "/api/settings", map[string]any{"snapshot_interval_minutes": 1}, nil), 200)
	c.createBookmark(map[string]any{"url": "https://dev.example/", "snapshot_interval_minutes": 1})
	mustStatus(t, c.postJSON("/api/bookmarks", map[string]any{"url": "https://dev2.example/", "snapshot_interval_minutes": 0}), 201)
}

// truncated：恰好等于 limit 时为 false，多于 limit 时为 true 且只返回 limit 条。
func TestJobsAPITruncated(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	c.createBookmark(map[string]any{"url": "https://a.example/"})
	c.createBookmark(map[string]any{"url": "https://b.example/"})

	get := func(query string) (items int, truncated bool) {
		t.Helper()
		r := c.get("/api/jobs" + query)
		mustStatus(t, r, 200)
		var out struct {
			Items     []store.Job `json:"items"`
			Truncated bool        `json:"truncated"`
		}
		r.json(&out)
		return len(out.Items), out.Truncated
	}
	for _, tc := range []struct {
		query     string
		items     int
		truncated bool
	}{
		{"?limit=2", 2, false},
		{"?limit=1", 1, true},
		{"?limit=3", 2, false},
		{"", 2, false},
	} {
		if items, truncated := get(tc.query); items != tc.items || truncated != tc.truncated {
			t.Errorf("%q: items=%d truncated=%v，期望 %d %v", tc.query, items, truncated, tc.items, tc.truncated)
		}
	}
}

func TestBrowserSettings(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	var settings settingsJSON
	c.get("/api/settings").json(&settings)
	if settings.BrowserAutoDownload {
		t.Fatal("automatic download must default to off")
	}
	mustStatus(t, putSettings(t, c, map[string]any{"browser_auto_download": true}), 200)
	mustStatus(t, putSettings(t, c, map[string]any{"llm_model": "test"}), 200)
	c.get("/api/settings").json(&settings)
	if !settings.BrowserAutoDownload {
		t.Fatal("unrelated update reset auto download")
	}
	b := snapshot.NewBrowser(filepath.Join(t.TempDir(), "missing"), "", nil, nil)
	fixed := newEnvWith(t, Deps{Browser: b})
	for _, route := range []struct{ method, path string }{{"GET", "/api/settings/browser"}, {"POST", "/api/settings/browser/download"}} {
		mustStatus(t, fixed.newClient().do(route.method, route.path, nil, nil), 401)
	}
	admin := fixed.loggedIn()
	var status snapshot.BrowserStatus
	admin.get("/api/settings/browser").json(&status)
	if status.Source != "explicit" || status.DetectionError == "" {
		t.Fatal(status)
	}
	mustStatus(t, admin.postJSON("/api/settings/browser/download", nil), 409)
	mustStatus(t, putSettings(t, admin, map[string]any{"browser_auto_download": true}), 409)
}
