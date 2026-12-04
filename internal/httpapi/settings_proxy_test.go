package httpapi

import (
	"net/url"
	"strings"
	"testing"
)

func TestProxySettingsAPI(t *testing.T) {
	applied := make(chan *url.URL, 4)
	e := newEnvWith(t, Deps{ApplyProxy: func(u *url.URL) { applied <- u }})
	c := e.loggedIn()
	checkApplied := func(want string) {
		t.Helper()
		select {
		case got := <-applied:
			if want == "" {
				if got != nil {
					t.Fatalf("清除时应用了代理 %s", got.Redacted())
				}
			} else if got == nil || got.String() != want {
				t.Fatalf("ApplyProxy 参数 = %v，想要 %s", got, want)
			}
		default:
			t.Fatal("未调用 ApplyProxy")
		}
	}
	checkURL := func(r result, want string) {
		t.Helper()
		mustStatus(t, r, 200)
		var got settingsJSON
		r.json(&got)
		if got.ProxyURL != want || strings.Contains(string(r.body), "proxy-secret") {
			t.Fatalf("响应里的 proxy_url = %q，想要 %q", got.ProxyURL, want)
		}
	}

	checkURL(c.get("/api/settings"), "")
	bad := putSettings(t, c, map[string]any{"proxy_url": "http://alice:proxy-secret@proxy.example:bad"})
	mustStatus(t, bad, 400)
	if strings.Contains(string(bad.body), "proxy-secret") {
		t.Fatal("代理校验错误暴露了密码")
	}
	if len(applied) != 0 {
		t.Fatal("非法代理触发了 ApplyProxy")
	}

	const address = "http://alice:proxy-secret@proxy.example:8080"
	const redacted = "http://alice:xxxxx@proxy.example:8080"
	checkURL(putSettings(t, c, map[string]any{"proxy_url": " " + address + " "}), redacted)
	checkApplied(address)
	checkURL(c.get("/api/settings"), redacted)

	checkURL(putSettings(t, c, map[string]any{"proxy_url": redacted}), redacted)
	checkApplied(address)
	stored, _, err := e.store.ProxySetting(t.Context())
	if err != nil || stored == nil || stored.String() != address {
		t.Fatalf("提交脱敏地址后库里的代理 = %v, %v", stored, err)
	}

	const newUser = "http://bob:xxxxx@proxy.example:8080"
	checkURL(putSettings(t, c, map[string]any{"proxy_url": newUser}), newUser)
	checkApplied(newUser)
	checkURL(putSettings(t, c, map[string]any{"proxy_url": ""}), "")
	checkApplied("")
	checkURL(c.get("/api/settings"), "")
}

func TestProxySettingsAPICorruptValue(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	for raw, want := range map[string]string{
		"ftp://alice:proxy-secret@proxy.example:21":   "ftp://alice:xxxxx@proxy.example:21",
		"http://alice:proxy-secret@proxy.example:bad": "",
	} {
		if err := e.store.SetSetting(t.Context(), "proxy_url", raw); err != nil {
			t.Fatal(err)
		}
		r := c.get("/api/settings")
		mustStatus(t, r, 200)
		var got settingsJSON
		r.json(&got)
		if got.ProxyURL != want || strings.Contains(string(r.body), "proxy-secret") {
			t.Fatalf("损坏的 proxy_url 返回 %q，想要 %q", got.ProxyURL, want)
		}
		if upstream, _, err := e.store.ProxySetting(t.Context()); err != nil || upstream != nil {
			t.Fatalf("损坏的代理设置应等同于未设置，实际 %v, %v", upstream, err)
		}
	}
}
