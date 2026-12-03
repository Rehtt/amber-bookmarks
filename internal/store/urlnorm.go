package store

import (
	"fmt"
	"net/url"
	"strings"
)

const maxURLLength = 2048

// InvalidURLError 表示 URL 不合法。Reason 可以直接展示给用户。
type InvalidURLError struct{ Reason string }

func (e *InvalidURLError) Error() string { return "URL 不合法: " + e.Reason }

// NormalizeURL 校验 URL 并返回展示用的原样（去首尾空白）和用于去重的规范形式。
// 只允许 http 和 https。规范化：scheme 和 host 转小写，去默认端口和 fragment，空 path 补成 "/"。
func NormalizeURL(raw string) (display, normalized string, err error) {
	display = strings.TrimSpace(raw)
	if display == "" {
		return "", "", &InvalidURLError{"URL 不能为空"}
	}
	if len(display) > maxURLLength {
		return "", "", &InvalidURLError{fmt.Sprintf("URL 不能超过 %d 个字符", maxURLLength)}
	}
	u, err := url.Parse(display)
	if err != nil {
		return "", "", &InvalidURLError{"格式错误"}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", &InvalidURLError{"只支持 http 和 https"}
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", &InvalidURLError{"缺少主机名"}
	}

	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") { // IPv6 字面量
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}

	n := *u
	n.Scheme = scheme
	n.Host = host
	n.Fragment, n.RawFragment = "", ""
	n.ForceQuery = false
	if n.Path == "" && n.Opaque == "" {
		n.Path = "/"
	}
	return display, n.String(), nil
}
