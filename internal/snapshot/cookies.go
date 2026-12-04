package snapshot

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// Cookie 是插件为一次快照任务提供的登录状态。
type Cookie struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Domain   string `json:"domain"`
	Path     string `json:"path"`
	Secure   bool   `json:"secure"`
	HTTPOnly bool   `json:"http_only"`
	SameSite string `json:"same_site"`
	Expires  *int64 `json:"expires"` // Unix 秒，nil 表示会话 Cookie
	HostOnly bool   `json:"host_only"`
}

// ValidateCookies 检查 Cookie 的格式及其作用域。错误信息不包含任何请求字段。
func ValidateCookies(rawURL string, cookies []Cookie) error {
	if len(cookies) > 300 {
		return errors.New("Cookie 不能超过 300 个")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("无法校验 Cookie 对应的书签 URL")
	}
	host := cookieHost(u.Hostname())
	_, ipErr := netip.ParseAddr(host)
	for _, cookie := range cookies {
		if len(cookie.Name)+len(cookie.Value) > 4096 {
			return errors.New("单个 Cookie 的名称和值合计不能超过 4096 字节")
		}
		for _, field := range []string{cookie.Name, cookie.Value} {
			if strings.ContainsFunc(field, func(r rune) bool { return r == ';' || unicode.IsControl(r) }) {
				return errors.New("Cookie 的名称和值不能包含分号或控制字符")
			}
		}
		switch cookie.SameSite {
		case "", "strict", "lax", "none":
		default:
			return errors.New("Cookie 的 same_site 无效")
		}
		domain := cookieHost(strings.TrimPrefix(cookie.Domain, "."))
		if domain == "" || (domain != host && (ipErr == nil || !strings.HasSuffix(host, "."+domain))) {
			return errors.New("Cookie 的域名与书签 URL 不匹配")
		}
	}
	return nil
}

func cookieHost(host string) string {
	if ip, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); err == nil {
		return ip.String()
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return ""
	}
	return ascii
}
