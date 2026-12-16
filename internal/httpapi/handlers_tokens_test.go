package httpapi

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

func TestAPITokenAuthentication(t *testing.T) {
	env := newEnv(t)
	session := env.loggedIn()
	plugin := env.newClient()
	resp := session.postJSON("/api/tokens", map[string]string{"name": "浏览器插件"})
	mustStatus(t, resp, 201)
	var issued struct {
		store.APIToken
		Token string `json:"token"`
	}
	resp.json(&issued)
	bearer := map[string]string{"Authorization": "Bearer " + issued.Token}

	mustStatus(t, plugin.do("GET", "/api/tags", nil, bearer), 200)
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/bookmarks"},
		{"GET", "/api/settings"},
		{"GET", "/api/settings/browser"},
		{"POST", "/api/settings/browser/download"},
		{"GET", "/api/tokens"},
		{"POST", "/api/tokens"},
		{"DELETE", fmt.Sprintf("/api/tokens/%d", issued.ID)},
		{"GET", "/api/auth/status"},
		{"POST", "/api/auth/logout"},
		{"POST", "/api/auth/password"},
		{"GET", "/api/unknown"},
		{"HEAD", "/api/tags"},
		{"GET", "/api//tags"},
		{"GET", "/archive/1/page.html"},
		{"GET", "/archive/1/unknown"},
	} {
		resp := session.do(route.method, route.path, nil, bearer)
		mustStatus(t, resp, 403)
		if route.method != "HEAD" && resp.errCode() != "token_not_allowed" {
			t.Errorf("%s %s = %s", route.method, route.path, resp.body)
		}
	}

	for _, header := range []string{"Bearer bmk_" + strings.Repeat("A", 43), "Basic " + issued.Token, " "} {
		for _, path := range []string{"/api/tags", "/api/settings", "/api/auth/status", "/archive/1/page.html"} {
			resp := session.do("GET", path, nil, map[string]string{"Authorization": header})
			mustStatus(t, resp, 401)
			if resp.errCode() != "unauthenticated" {
				t.Errorf("%s = %s", path, resp.body)
			}
		}
	}
	mustStatus(t, session.get("/api/settings"), 200)

	body := map[string]any{"url": "https://example.org/", "snapshot_now": false}
	crossSite := map[string]string{"Origin": "http://evil", "Sec-Fetch-Site": "cross-site"}
	resp = session.do("POST", "/api/bookmarks", body, crossSite)
	mustStatus(t, resp, 403)
	if resp.errCode() != "cross_origin" {
		t.Fatalf("跨站会话请求 = %s", resp.body)
	}
	crossSite["Authorization"] = bearer["Authorization"]
	resp = plugin.do("POST", "/api/bookmarks", body, crossSite)
	mustStatus(t, resp, 201)
	var bookmark bookmarkJSON
	resp.json(&bookmark)
	snapshots := fmt.Sprintf("/api/bookmarks/%d/snapshots", bookmark.ID)
	mustStatus(t, plugin.do("POST", snapshots, nil, bearer), 202)
	resp = plugin.do("GET", snapshots, nil, bearer)
	mustStatus(t, resp, 403)
	if resp.errCode() != "token_not_allowed" {
		t.Errorf("用令牌获取快照历史 = %s", resp.body)
	}

	mustStatus(t, session.postJSON("/api/auth/password", map[string]string{
		"current_password": testPass, "new_password": "brand new password",
	}), 204)
	mustStatus(t, plugin.do("GET", "/api/tags", nil, bearer), 200)

	path := fmt.Sprintf("/api/tokens/%d", issued.ID)
	mustStatus(t, session.del(path), 204)
	resp = session.del(path)
	mustStatus(t, resp, 404)
	if resp.errCode() != "not_found" {
		t.Errorf("重复吊销令牌 = %s", resp.body)
	}
	resp = plugin.do("GET", "/api/tags", nil, bearer)
	mustStatus(t, resp, 401)
	if resp.errCode() != "unauthenticated" {
		t.Errorf("使用已吊销令牌 = %s", resp.body)
	}
}

func TestAPITokenManagement(t *testing.T) {
	env := newEnv(t)
	session := env.loggedIn()
	anon := env.newClient()
	mustStatus(t, anon.get("/api/tokens"), 401)
	mustStatus(t, anon.postJSON("/api/tokens", map[string]string{"name": "插件"}), 401)
	mustStatus(t, anon.del("/api/tokens/1"), 401)
	resp := session.get("/api/tokens")
	mustStatus(t, resp, 200)
	if strings.TrimSpace(string(resp.body)) != `{"items":[]}` {
		t.Fatalf("空令牌列表 = %s", resp.body)
	}

	for _, tt := range []struct {
		name   string
		body   any
		header map[string]string
		status int
		code   string
	}{
		{"没有名称", `{}`, nil, 400, "invalid_request"},
		{"名称为空白", map[string]string{"name": " \t　"}, nil, 400, "invalid_request"},
		{"名称过长", map[string]string{"name": strings.Repeat("书", 65)}, nil, 400, "invalid_request"},
		{"未知字段", `{"name":"插件","unknown":true}`, nil, 400, "invalid_json"},
		{"多余的 JSON", `{"name":"插件"} {}`, nil, 400, "invalid_json"},
		{"媒体类型错误", `name=插件`, map[string]string{"Content-Type": "text/plain"}, 415, "unsupported_media_type"},
		{"请求体过大", map[string]string{"name": strings.Repeat("x", maxBodyBytes)}, nil, 413, "request_too_large"},
		{"尾部空白使请求体过大", `{"name":"插件"}` + strings.Repeat(" ", maxBodyBytes), nil, 413, "request_too_large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := session.do("POST", "/api/tokens", tt.body, tt.header)
			mustStatus(t, resp, tt.status)
			if resp.errCode() != tt.code {
				t.Errorf("错误响应 = %s, want %q", resp.body, tt.code)
			}
		})
	}

	longName := strings.Repeat("书", 64)
	for _, name := range []string{"插件", longName} {
		resp := session.postJSON("/api/tokens", map[string]string{"name": " " + name + "　"})
		mustStatus(t, resp, 201)
		var issued struct {
			store.APIToken
			Token string `json:"token"`
		}
		resp.json(&issued)
		if issued.ID <= 0 || issued.Name != name || issued.CreatedAt != env.clock.Now().Unix() ||
			!strings.Contains(string(resp.body), `"last_used_at":null`) || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("创建令牌的元数据响应不符合预期")
		}
		encoded, ok := strings.CutPrefix(issued.Token, "bmk_")
		random, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		if !ok || err != nil || len(random) != 32 {
			t.Fatal("令牌格式不符合预期")
		}
	}
	resp = session.get("/api/tokens")
	mustStatus(t, resp, 200)
	var list struct {
		Items []map[string]any `json:"items"`
	}
	resp.json(&list)
	if len(list.Items) != 2 || list.Items[0]["name"] != longName || list.Items[1]["name"] != "插件" {
		t.Fatalf("令牌列表顺序错误")
	}
	for _, item := range list.Items {
		for _, field := range []string{"id", "name", "created_at", "last_used_at"} {
			if _, ok := item[field]; !ok {
				t.Errorf("令牌元数据缺少 %s", field)
			}
		}
		if len(item) != 4 || item["last_used_at"] != nil {
			t.Error("令牌列表应仅包含元数据，且未使用的令牌应返回 null")
		}
	}
}
