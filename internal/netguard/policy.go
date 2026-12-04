// Package netguard 实现 SSRF 防护：IP 拦截策略，以及在连接建立时执行该策略的本地转发代理。
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// ErrBlocked 表示目标地址被网络策略拦截。用 errors.Is 判断。
var ErrBlocked = errors.New("目标地址被网络策略拦截")

// ErrUnsupportedScheme 表示 URL 不是 http 或 https。
var ErrUnsupportedScheme = errors.New("只支持 http 和 https")

// BlockedError 描述一次拦截。Host 是请求里的主机名，Addr 是被拒绝的实际 IP。
type BlockedError struct {
	Host string
	Addr netip.Addr
}

func (e *BlockedError) Error() string {
	switch {
	case e.Host != "" && e.Addr.IsValid():
		return fmt.Sprintf("%s: %s (%s)", ErrBlocked, e.Host, e.Addr)
	case e.Host != "":
		return fmt.Sprintf("%s: %s", ErrBlocked, e.Host)
	case e.Addr.IsValid():
		return fmt.Sprintf("%s: %s", ErrBlocked, e.Addr)
	}
	return ErrBlocked.Error()
}

func (e *BlockedError) Unwrap() error { return ErrBlocked }

// blockedPrefixes 是默认拦截的地址段。IPv4 映射地址先 Unmap 成 IPv4 再按这张表判断。
var blockedPrefixes = mustPrefixes(
	// IPv4
	"0.0.0.0/8",
	"127.0.0.0/8",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"169.254.0.0/16", // 链路本地，含云厂商元数据地址 169.254.169.254
	"100.64.0.0/10",  // CGNAT
	"192.0.0.0/24",   // IETF 协议保留段
	"192.0.2.0/24",   // TEST-NET-1
	"192.88.99.0/24", // 6to4 中继（已弃用）
	"198.18.0.0/15",
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"224.0.0.0/4",     // 组播
	"240.0.0.0/4",
	"255.255.255.255/32",
	// IPv6
	"::/128",
	"::1/128",
	"fe80::/10",     // link-local
	"fc00::/7",      // ULA
	"ff00::/8",      // 组播
	"64:ff9b::/96",  // NAT64
	"2001::/32",     // Teredo
	"2001:db8::/32", // 文档示例
	"2002::/16",     // 6to4
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// IsBlockedAddr 报告 ip 是否在默认拦截表里。无效地址按拦截处理。
func IsBlockedAddr(ip netip.Addr) bool {
	ip = normalize(ip)
	if !ip.IsValid() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// normalize 把 IPv4 映射地址还原成 IPv4，并去掉 IPv6 的 zone。
// netip.Prefix.Contains 对带 zone 的地址恒为 false，不去掉的话 fe80::1%eth0 会绕过拦截表。
func normalize(ip netip.Addr) netip.Addr {
	return ip.Unmap().WithZone("")
}

// Policy 是 SSRF 策略：默认拦截私有地址，允许名单可以放行主机名或 CIDR。
type Policy struct {
	allowPrivate bool
	hosts        map[string]struct{}
	cidrs        []netip.Prefix
}

// NewPolicy 创建策略。allowed 是逗号分隔的主机名、IP 或 CIDR，例如 "nas.lan,192.168.1.0/24"。
// allowPrivate 为真时不拦截任何地址。
func NewPolicy(allowPrivate bool, allowed string) (*Policy, error) {
	p := &Policy{allowPrivate: allowPrivate, hosts: map[string]struct{}{}}
	for item := range strings.SplitSeq(allowed, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		switch {
		case strings.Contains(item, "/"):
			pfx, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("允许名单里的 CIDR 无效 %q: %w", item, err)
			}
			p.cidrs = append(p.cidrs, normalizePrefix(pfx))
		default:
			if ip, err := netip.ParseAddr(item); err == nil {
				ip = normalize(ip)
				p.cidrs = append(p.cidrs, netip.PrefixFrom(ip, ip.BitLen()))
				continue
			}
			host := canonicalHost(item)
			if host == "" || strings.ContainsAny(host, " \t:@[]") {
				return nil, fmt.Errorf("允许名单里的主机名无效 %q", item)
			}
			p.hosts[host] = struct{}{}
		}
	}
	return p, nil
}

// normalizePrefix 让 ::ffff:10.0.0.0/104 这样的写法等价于 10.0.0.0/8，并清掉主机位。
func normalizePrefix(p netip.Prefix) netip.Prefix {
	p = p.Masked()
	if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(a.Unmap(), p.Bits()-96).Masked()
	}
	return p
}

func canonicalHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// AllowPrivate 报告是否放行全部私有地址。
func (p *Policy) AllowPrivate() bool { return p.allowPrivate }

// HostAllowed 报告主机名是否在允许名单里。命中时，该主机名解析出的任何地址都放行。
func (p *Policy) HostAllowed(host string) bool {
	if p.allowPrivate {
		return true
	}
	_, ok := p.hosts[canonicalHost(host)]
	return ok
}

// IPAllowed 报告 ip 是否可以连接：全放行、命中允许的 CIDR，或不在拦截表里。
func (p *Policy) IPAllowed(ip netip.Addr) bool {
	return p.allowPrivate || p.cidrAllowed(ip) || !IsBlockedAddr(ip)
}

// cidrAllowed 报告 ip 是否命中显式配置的 IP 或 CIDR。
func (p *Policy) cidrAllowed(ip netip.Addr) bool {
	ip = normalize(ip)
	for _, c := range p.cidrs {
		if c.Contains(ip) {
			return true
		}
	}
	return false
}

// CheckURL 在导航前做一次预检，让用户在大多数情况下拿到明确的错误信息。
// 代理的拨号环节会独立检查目标地址。
// 只拦截"解析出的地址全部不允许"的情况。DNS 解析失败时不报错，交给浏览器自己处理。
func (p *Policy) CheckURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("URL 无效: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrUnsupportedScheme
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("URL 缺少主机名")
	}
	if p.HostAllowed(host) {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !p.IPAllowed(ip) {
			return &BlockedError{Host: host, Addr: normalize(ip)}
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return nil
	}
	if slices.ContainsFunc(addrs, p.IPAllowed) {
		return nil
	}
	return &BlockedError{Host: host, Addr: normalize(addrs[0])}
}
