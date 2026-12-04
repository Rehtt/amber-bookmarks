package snapshot

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Cookie 是插件为一次快照任务提供的 Cookie。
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

// CookieScope 返回 HTTP(S) URL 的可注册域名。URL 无效时返回空字符串。
func CookieScope(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return cookieScope(httpURLHost(u))
}

func cookieScope(host string) string {
	if host == "" {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	scope, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return scope
}

func isPublicSuffix(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	suffix, icann := publicsuffix.PublicSuffix(host)
	// 未列入 PSL 的单标签主机（如 localhost）也会由 PublicSuffix 原样返回。
	return suffix == host && (icann || strings.Contains(host, "."))
}

func validateCookies(cookies []Cookie, sameSite func(string) bool) error {
	if len(cookies) > 1000 {
		return errors.New("Cookie 不能超过 1000 个")
	}
	total := 0
	for _, cookie := range cookies {
		size := len(cookie.Name) + len(cookie.Value)
		if size > 4096 {
			return errors.New("单个 Cookie 的名称和值合计不能超过 4096 字节")
		}
		total += size
		if total > 1<<20 {
			return errors.New("Cookie 的名称和值合计不能超过 1 MiB")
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
		if !sameSite(domain) || isPublicSuffix(domain) {
			return errors.New("Cookie 的域名与书签 URL 不匹配")
		}
		if !strings.HasPrefix(cookie.Path, "/") {
			return errors.New("Cookie 的路径必须以 / 开头")
		}
	}
	return nil
}

// httpURLHost 校验 HTTP(S) URL 的 authority，并返回规范化后的主机。
func httpURLHost(u *url.URL) string {
	if u.Scheme != "http" && u.Scheme != "https" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return ""
		}
	}
	host := cookieHost(u.Hostname())
	ip, _ := netip.ParseAddr(host)
	if strings.HasPrefix(u.Host, "[") != ip.Is6() || ip.Zone() != "" {
		return ""
	}
	return host
}

func cookieHost(host string) string {
	if ip, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); err == nil {
		return ip.String()
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return ""
	}
	name := strings.TrimSuffix(ascii, ".")
	if name == "" || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return ""
	}
	return ascii
}
