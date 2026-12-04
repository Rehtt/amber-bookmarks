package snapshot

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// LoginState 是插件为一个快照任务提供的临时登录状态。
type LoginState struct {
	Cookies   []Cookie     `json:"cookies"`
	Storage   *PageStorage `json:"storage"`
	UserAgent string       `json:"user_agent"`
}

type PageStorage struct {
	Origin  string            `json:"origin"`
	Local   map[string]string `json:"local"`
	Session map[string]string `json:"session"`
}

func (s LoginState) IsEmpty() bool {
	return len(s.Cookies) == 0 && s.Storage == nil && s.UserAgent == ""
}

// ValidateLoginState 检查格式、大小和站点范围。错误信息不包含请求字段的值。
func ValidateLoginState(rawURL string, state LoginState) error {
	if state.IsEmpty() {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("无法校验登录状态对应的书签 URL")
	}
	host := httpURLHost(u)
	if host == "" {
		return errors.New("无法校验登录状态对应的书签 URL")
	}
	scope := cookieScope(host)
	_, ipErr := netip.ParseAddr(host)
	exactHost := ipErr == nil || isPublicSuffix(scope)
	singleLabel := !strings.Contains(scope, ".")
	sameSite := func(domain string) bool {
		if domain == scope {
			return true
		}
		if exactHost || !strings.HasSuffix(domain, "."+scope) {
			return false
		}
		// 父域下也可能有私有公共后缀，例如 amazonaws.com 下的 s3.amazonaws.com。
		return singleLabel || cookieScope(domain) == scope
	}
	if err := validateCookies(state.Cookies, sameSite); err != nil {
		return err
	}
	if state.Storage != nil {
		if err := state.Storage.validate(sameSite); err != nil {
			return err
		}
	}
	if len(state.UserAgent) > 512 || strings.ContainsFunc(state.UserAgent, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
		return errors.New("User-Agent 必须为 1 到 512 字节的可打印 ASCII")
	}
	return nil
}

func (s *PageStorage) validate(sameSite func(string) bool) error {
	u, err := url.Parse(s.Origin)
	if err != nil || u.User != nil || u.Path != "" || strings.ContainsAny(s.Origin, "?#") {
		return errors.New("页面存储的 origin 必须是纯 HTTP 或 HTTPS origin")
	}
	host := httpURLHost(u)
	if host == "" {
		return errors.New("页面存储的 origin 必须是纯 HTTP 或 HTTPS origin")
	}
	if !sameSite(host) {
		return errors.New("页面存储的 origin 与书签 URL 不匹配")
	}
	if len(s.Local)+len(s.Session) > 10000 {
		return errors.New("页面存储不能超过 10000 条")
	}
	total := 0
	for _, items := range []map[string]string{s.Local, s.Session} {
		for key, value := range items {
			total += len(key) + len(value)
			if total > 10<<20 {
				return errors.New("页面存储的键和值合计不能超过 10 MiB")
			}
		}
	}
	return nil
}
