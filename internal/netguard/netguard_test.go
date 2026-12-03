package netguard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedAddr(t *testing.T) {
	tests := []struct {
		ip      string
		blocked bool
	}{
		// IPv4：每个拦截段取首尾和段外相邻的地址。
		{"0.0.0.0", true}, {"0.255.255.255", true}, {"1.0.0.0", false},
		{"127.0.0.1", true}, {"127.255.255.255", true},
		{"10.0.0.1", true}, {"10.255.255.255", true}, {"11.0.0.1", false},
		{"172.15.255.255", false}, {"172.16.0.1", true}, {"172.31.255.255", true}, {"172.32.0.1", false},
		{"192.168.0.1", true}, {"192.169.0.1", false},
		{"169.254.169.254", true}, {"169.254.0.1", true}, {"169.255.0.1", false},
		{"100.63.255.255", false}, {"100.64.0.1", true}, {"100.127.255.255", true}, {"100.128.0.1", false},
		{"191.255.255.255", false}, {"192.0.0.1", true}, {"192.0.0.255", true}, {"192.0.1.1", false},
		{"192.0.2.1", true}, {"192.0.2.255", true}, {"192.0.3.1", false},
		{"192.88.98.255", false}, {"192.88.99.1", true}, {"192.88.100.1", false},
		{"198.51.99.255", false}, {"198.51.100.1", true}, {"198.51.101.1", false},
		{"203.0.112.255", false}, {"203.0.113.1", true}, {"203.0.114.1", false},
		{"198.17.255.255", false}, {"198.18.0.1", true}, {"198.19.255.255", true}, {"198.20.0.1", false},
		{"223.255.255.255", false}, {"224.0.0.1", true}, {"239.255.255.255", true},
		{"240.0.0.1", true}, {"255.255.255.254", true}, {"255.255.255.255", true},
		{"8.8.8.8", false}, {"93.184.216.34", false},
		// IPv6
		{"::", true}, {"::1", true}, {"::2", false},
		{"fe80::1", true}, {"febf::1", true}, {"fec0::1", false},
		{"fc00::1", true}, {"fd12:3456::1", true}, {"fe00::1", false},
		{"ff02::1", true},
		{"64:ff9b::808:808", true}, {"64:ff9b:1::1", false},
		{"2001::1", true}, {"2001:0:ffff::1", true}, {"2001:1::1", false},
		{"2001:db8::1", true}, {"2001:db8:ffff::1", true}, {"2001:db9::1", false},
		{"2002::1", true}, {"2003::1", false},
		{"2606:4700:4700::1111", false},
		// IPv4 映射地址按 IPv4 表判断。
		{"::ffff:127.0.0.1", true}, {"::ffff:10.1.2.3", true}, {"::ffff:169.254.169.254", true},
		{"::ffff:8.8.8.8", false},
		// 带 zone 的地址不能绕过。
		{"fe80::1%eth0", true},
	}
	for _, tc := range tests {
		t.Run(tc.ip, func(t *testing.T) {
			ip, err := netip.ParseAddr(tc.ip)
			if err != nil {
				t.Fatal(err)
			}
			if got := IsBlockedAddr(ip); got != tc.blocked {
				t.Errorf("IsBlockedAddr(%s) = %v，期望 %v", tc.ip, got, tc.blocked)
			}
		})
	}
	if !IsBlockedAddr(netip.Addr{}) {
		t.Error("无效地址应被拦截")
	}
}

func TestPolicyAllowList(t *testing.T) {
	p, err := NewPolicy(false, " nas.lan , 192.168.1.0/24,10.0.0.5, ::ffff:172.16.0.0/108 ")
	if err != nil {
		t.Fatal(err)
	}
	ipTests := map[string]bool{
		"192.168.1.77":    true,  // CIDR 命中
		"192.168.2.1":     false, // 段外仍拦截
		"10.0.0.5":        true,  // 单个 IP
		"10.0.0.6":        false,
		"172.16.5.5":      true, // ::ffff:172.16.0.0/108 等价于 172.16.0.0/12
		"172.17.0.1":      true,
		"172.32.0.1":      true, // 不在拦截表里，本来就放行
		"172.15.0.1":      true,
		"127.0.0.1":       false,
		"8.8.8.8":         true,
		"::ffff:10.0.0.5": true,
	}
	for s, want := range ipTests {
		if got := p.IPAllowed(netip.MustParseAddr(s)); got != want {
			t.Errorf("IPAllowed(%s) = %v，期望 %v", s, got, want)
		}
	}
	if !p.HostAllowed("NAS.LAN") || !p.HostAllowed("nas.lan.") {
		t.Error("主机名应不区分大小写并忽略末尾的点")
	}
	if p.HostAllowed("other.lan") {
		t.Error("名单外的主机名不应放行")
	}

	open, _ := NewPolicy(true, "")
	if !open.IPAllowed(netip.MustParseAddr("127.0.0.1")) || !open.HostAllowed("anything") {
		t.Error("allowPrivate 应放行全部地址")
	}

	for _, bad := range []string{"1.2.3.0/99", "bad host", "a:b"} {
		if _, err := NewPolicy(false, bad); err == nil {
			t.Errorf("NewPolicy(%q) 应报错", bad)
		}
	}
}

func TestCheckURL(t *testing.T) {
	p, _ := NewPolicy(false, "nas.lan")
	ctx := context.Background()

	for _, u := range []string{"http://127.0.0.1:8080/", "https://[::1]/", "http://169.254.169.254/latest/meta-data/", "http://[::ffff:10.0.0.1]/"} {
		if err := p.CheckURL(ctx, u); !errors.Is(err, ErrBlocked) {
			t.Errorf("CheckURL(%q) = %v，期望 ErrBlocked", u, err)
		}
	}
	for _, u := range []string{"file:///etc/passwd", "ftp://example.com/", "javascript:alert(1)", "data:text/html,x"} {
		if err := p.CheckURL(ctx, u); !errors.Is(err, ErrUnsupportedScheme) {
			t.Errorf("CheckURL(%q) = %v，期望 ErrUnsupportedScheme", u, err)
		}
	}
	if err := p.CheckURL(ctx, "http://8.8.8.8/"); err != nil {
		t.Errorf("公网 IP 不应被拦截: %v", err)
	}
	if err := p.CheckURL(ctx, "http://nas.lan/"); err != nil {
		t.Errorf("名单内主机名不应被拦截: %v", err)
	}
	if err := p.CheckURL(ctx, "http:///x"); err == nil {
		t.Error("缺少主机名应报错")
	}
}

// startBackend 在 127.0.0.1 上起一个后端，返回它的 host:port。
func startBackend(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func newTestProxy(t *testing.T, allowPrivate bool, allowed string) *Proxy {
	t.Helper()
	pol, err := NewPolicy(allowPrivate, allowed)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewProxy(pol)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func proxyClient(p *Proxy) *http.Client {
	pu, _ := url.Parse(p.URL())
	return &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(pu), DisableKeepAlives: true},
	}
}

func TestProxyBlocksLoopback(t *testing.T) {
	hit := make(chan struct{}, 1)
	backend := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit <- struct{}{}
		fmt.Fprint(w, "secret")
	}))
	p := newTestProxy(t, false, "")
	c := proxyClient(p)

	// 普通 HTTP
	start := time.Now().Add(-time.Second)
	resp, err := c.Get("http://" + backend + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("状态码 = %d，期望 403", resp.StatusCode)
	}
	if strings.Contains(string(body), "secret") {
		t.Error("被拦截的响应不应包含后端内容")
	}
	select {
	case <-hit:
		t.Error("后端不应收到请求")
	default:
	}
	host, _, _ := net.SplitHostPort(backend)
	if !p.BlockedSince(host, start) {
		t.Error("应记录该主机被拦截")
	}
	if p.BlockedSince("example.com", start) {
		t.Error("其他主机不应被标为拦截")
	}

	// CONNECT
	conn, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", backend, backend)
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, " 403 ") {
		t.Errorf("CONNECT 应返回 403，实际: %q", line)
	}
}

func TestProxyAllowList(t *testing.T) {
	backend := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "X-Hop")
		w.Header().Set("X-Hop", "1")
		fmt.Fprint(w, "hello "+r.Header.Get("X-Test"))
	}))
	host, _, _ := net.SplitHostPort(backend)

	t.Run("CIDR 放行", func(t *testing.T) {
		p := newTestProxy(t, false, "127.0.0.0/8")
		req, _ := http.NewRequest("GET", "http://"+backend+"/", nil)
		req.Header.Set("X-Test", "ok")
		resp, err := proxyClient(p).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(body) != "hello ok" {
			t.Errorf("得到 %d %q", resp.StatusCode, body)
		}
		if resp.Header.Get("X-Hop") != "" {
			t.Error("Connection 头里列出的逐跳头应被移除")
		}
	})

	t.Run("主机名放行", func(t *testing.T) {
		// 名单里写 IP 字符串会被当成 CIDR；主机名放行要用名字。localhost 解析到 127.0.0.1 或 ::1。
		_, port, _ := net.SplitHostPort(backend)
		p := newTestProxy(t, false, "localhost")
		resp, err := proxyClient(p).Get("http://localhost:" + port + "/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("状态码 = %d，期望 200", resp.StatusCode)
		}
		_ = host
	})

	t.Run("allowPrivate 全放行", func(t *testing.T) {
		p := newTestProxy(t, true, "")
		resp, err := proxyClient(p).Get("http://" + backend + "/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("状态码 = %d，期望 200", resp.StatusCode)
		}
	})
}

func TestProxyConnectTunnel(t *testing.T) {
	// 后端是一个回显的 TCP 服务，验证 CONNECT 隧道双向转发。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()

	p := newTestProxy(t, false, "127.0.0.0/8")
	conn, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	target := ln.Addr().String()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, " 200 ") {
		t.Fatalf("CONNECT 状态行 = %q, err = %v", status, err)
	}
	if line, _ := br.ReadString('\n'); line != "\r\n" {
		t.Fatalf("状态行后应是空行，得到 %q", line)
	}
	fmt.Fprint(conn, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("回显 = %q, err = %v", buf, err)
	}
}

func TestProxyRejectsNonProxyRequests(t *testing.T) {
	p := newTestProxy(t, true, "")
	// 直接访问代理自己（相对路径）不是合法的代理请求。
	resp, err := http.Get(p.URL() + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("状态码 = %d，期望 400", resp.StatusCode)
	}
	// CONNECT 不带端口。
	conn, _ := net.Dial("tcp", p.Addr())
	defer conn.Close()
	fmt.Fprint(conn, "CONNECT example.com HTTP/1.1\r\nHost: example.com\r\n\r\n")
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(line, " 400 ") {
		t.Errorf("无端口的 CONNECT 应返回 400，实际 %q", line)
	}
}

func TestProxyListensOnLoopbackOnly(t *testing.T) {
	p := newTestProxy(t, false, "")
	host, _, _ := net.SplitHostPort(p.Addr())
	if host != "127.0.0.1" {
		t.Errorf("代理监听 %s，应只监听 127.0.0.1", host)
	}
}
