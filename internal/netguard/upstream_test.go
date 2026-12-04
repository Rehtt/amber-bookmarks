package netguard

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const upstreamTestTimeout = 5 * time.Second

func TestParseUpstream(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"  \t\n", ""},
		{" HTTP://127.0.0.1:7890 ", "http://127.0.0.1:7890"},
		{"hTTps://user:p%40ss@[::1]:443/", "https://user:p%40ss@[::1]:443/"},
		{"SOCKS5://proxy.example:1080", "socks5://proxy.example:1080"},
		{"Socks5H://username:password@proxy.example:1080", "socks5h://username:password@proxy.example:1080"},
	} {
		u, err := ParseUpstream(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if u != nil {
				t.Error("空输入应返回 nil")
			}
		} else if u == nil || u.String() != tc.want {
			t.Errorf("代理 URL = %v，期望 %s", u, tc.want)
		}
	}

	for _, raw := range []string{
		"ftp://user:secret@proxy.example:7890",
		"http:user:secret@proxy.example:7890",
		"http://user:secret@:7890",
		"http://user:secret@proxy.example",
		"http://user:secret@proxy.example:",
		"http://user:secret@proxy.example:bad",
		"http://user:secret@proxy.example:0",
		"http://user:secret@proxy.example:65536",
		"http://user:secret%zz@proxy.example:7890",
		"http://user:secret@proxy.example:7890/path",
		"http://user:secret@proxy.example:7890?param=1",
		"http://user:secret@proxy.example:7890?",
		"http://user:secret@proxy.example:7890#fragment",
		"http://user:secret@proxy.example:7890#",
	} {
		u, err := ParseUpstream(raw)
		if u != nil || err == nil {
			t.Errorf("ParseUpstream(%q) 应拒绝输入", raw)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("解析错误泄漏了密码: %v", err)
		}
	}
}

func startFakeUpstream(t *testing.T, handle func(net.Conn) error) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int32
	var handlers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			handlers.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(upstreamTestTimeout))
				if err := handle(conn); err != nil {
					t.Error(err)
				}
			})
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		<-done
		handlers.Wait()
	})
	return ln.Addr().String(), &accepted
}

type upstreamConnectRequest struct {
	target string
	host   string
	auth   string
}

func startHTTPUpstream(t *testing.T, backend, response string) (string, <-chan upstreamConnectRequest, *atomic.Int32) {
	t.Helper()
	requests := make(chan upstreamConnectRequest, 8)
	addr, accepted := startFakeUpstream(t, func(conn net.Conn) error {
		reader := bufio.NewReader(conn)
		wire := textproto.NewReader(reader)
		line, err := wire.ReadLine()
		if err != nil {
			return err
		}
		target, ok := strings.CutPrefix(line, "CONNECT ")
		target, validVersion := strings.CutSuffix(target, " HTTP/1.1")
		if !ok || !validVersion {
			return fmt.Errorf("上游收到 %q，期望 CONNECT 请求行", line)
		}
		headers, err := wire.ReadMIMEHeader()
		if err != nil {
			return err
		}
		requests <- upstreamConnectRequest{target, headers.Get("Host"), headers.Get("Proxy-Authorization")}
		if backend == "" {
			_, err := io.WriteString(conn, response)
			return err
		}
		return relayUpstream(conn, reader, backend, []byte(response))
	})
	return addr, requests, accepted
}

func relayUpstream(conn net.Conn, reader io.Reader, backend string, response []byte) error {
	target, err := net.DialTimeout("tcp", backend, upstreamTestTimeout)
	if err != nil {
		return err
	}
	defer target.Close()
	if _, err := conn.Write(response); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(target, reader)
		target.Close()
	}()
	io.Copy(conn, target)
	conn.Close()
	<-done
	return nil
}

func setTestUpstream(t *testing.T, p *Proxy, raw string) {
	t.Helper()
	u, err := ParseUpstream(raw)
	if err != nil {
		t.Fatal(err)
	}
	p.SetUpstream(u)
}

func publicUpstreamLookup(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

func readProxyResponse(t *testing.T, resp *http.Response, status int) string {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status {
		t.Fatalf("状态码 = %d，期望 %d，响应 %q", resp.StatusCode, status, body)
	}
	return string(body)
}

func forwardThroughProxy(t *testing.T, p *Proxy, targetURL string, status int) string {
	t.Helper()
	resp, err := proxyClient(p).Get(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	return readProxyResponse(t, resp, status)
}

func connectThroughProxy(t *testing.T, p *Proxy, target string, status int) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", p.Addr(), upstreamTestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(upstreamTestTimeout))
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Host: target}}
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || resp.StatusCode != status {
		readProxyResponse(t, resp, status)
	}
	return conn, reader
}

const connectOK = "HTTP/1.1 200 Connection Established\r\n\r\n"

func TestProxyHTTPUpstream(t *testing.T) {
	backend := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("后端收到了上游代理的认证头")
		}
		fmt.Fprint(w, r.URL.Path)
	}))
	addr, requests, _ := startHTTPUpstream(t, backend, connectOK)
	p := newTestProxy(t, false, "")
	p.lookup = publicUpstreamLookup
	setTestUpstream(t, p, "http://alice:p%40ss@"+addr)
	const target = "proxy-target.example:8080"

	if body := forwardThroughProxy(t, p, "http://"+target+"/forward", http.StatusOK); body != "/forward" {
		t.Errorf("普通 HTTP 响应 = %q", body)
	}
	conn, reader := connectThroughProxy(t, p, target, http.StatusOK)
	if _, err := fmt.Fprintf(conn, "GET /tunnel HTTP/1.1\r\nHost: %s\r\n\r\n", target); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if body := readProxyResponse(t, resp, http.StatusOK); body != "/tunnel" {
		t.Errorf("CONNECT 隧道响应 = %q", body)
	}
	for range 2 {
		select {
		case req := <-requests:
			if req.target != target || req.host != target {
				t.Errorf("上游目标 = %q，Host = %q，期望 %q", req.target, req.host, target)
			}
			if req.auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("alice:p@ss")) {
				t.Error("上游未收到正确的 Basic 认证头")
			}
		default:
			t.Fatal("上游未收到 CONNECT 请求")
		}
	}
}

func TestProxySOCKSUpstream(t *testing.T) {
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			backend := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "socks tunnel")
			}))
			targets := make(chan string, 1)
			addr, _ := startFakeUpstream(t, func(conn net.Conn) error {
				reader := bufio.NewReader(conn)
				target, err := readSOCKSUpstreamRequest(conn, reader)
				if err != nil {
					return err
				}
				targets <- target
				return relayUpstream(conn, reader, backend, []byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
			})
			p := newTestProxy(t, false, "")
			p.lookup = publicUpstreamLookup
			setTestUpstream(t, p, scheme+"://alice:pass@"+addr)
			const target = "socks-target.example:8080"
			if body := forwardThroughProxy(t, p, "http://"+target+"/", http.StatusOK); body != "socks tunnel" {
				t.Errorf("SOCKS 隧道响应 = %q", body)
			}
			select {
			case got := <-targets:
				if got != target {
					t.Errorf("SOCKS 上游目标 = %q，期望 %q", got, target)
				}
			default:
				t.Fatal("上游未收到 SOCKS CONNECT 请求")
			}
		})
	}
}

func readSOCKSUpstreamRequest(conn net.Conn, reader *bufio.Reader) (string, error) {
	var greeting [4]byte
	if _, err := io.ReadFull(reader, greeting[:]); err != nil {
		return "", err
	}
	if greeting != [4]byte{5, 2, 0, 2} {
		return "", fmt.Errorf("SOCKS greeting = %v", greeting)
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return "", err
	}
	var auth [12]byte
	if _, err := io.ReadFull(reader, auth[:]); err != nil {
		return "", err
	}
	if string(auth[:]) != "\x01\x05alice\x04pass" {
		return "", errors.New("SOCKS 上游未收到正确的用户名和密码")
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return "", err
	}
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return "", err
	}
	if [4]byte(header[:4]) != [4]byte{5, 1, 0, 3} {
		return "", fmt.Errorf("SOCKS CONNECT 应使用域名地址，头部 = %v", header)
	}
	nameLen := int(header[4])
	address := make([]byte, nameLen+2)
	if _, err := io.ReadFull(reader, address); err != nil {
		return "", err
	}
	port := binary.BigEndian.Uint16(address[nameLen:])
	return net.JoinHostPort(string(address[:nameLen]), strconv.Itoa(int(port))), nil
}

func TestProxyUpstreamBlocksTargets(t *testing.T) {
	public := netip.MustParseAddr("8.8.8.8")
	private := netip.MustParseAddr("10.0.0.1")
	allowed := netip.MustParseAddr("127.0.0.1")
	for _, tc := range []struct {
		name      string
		host      string
		addrs     []netip.Addr
		lookupErr error
		denied    netip.Addr
	}{
		{name: "混合解析结果", host: "blocked.example", addrs: []netip.Addr{public, allowed, private, netip.IPv6Loopback()}, denied: private},
		{name: "解析失败", host: "failed.example", addrs: []netip.Addr{public}, lookupErr: errors.New("解析失败")},
		{name: "没有解析结果", host: "empty.example"},
		{name: "私有 IP 字面量", host: private.String(), denied: private},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, _, accepted := startHTTPUpstream(t, "", connectOK)
			p := newTestProxy(t, false, "127.0.0.0/8")
			p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != tc.host || host == private.String() {
					t.Errorf("意外的 DNS 查询 %q", host)
				}
				return tc.addrs, tc.lookupErr
			}
			setTestUpstream(t, p, "http://"+addr)
			target := net.JoinHostPort(tc.host, "8080")
			start := time.Now()
			forwardThroughProxy(t, p, "http://"+target+"/", http.StatusForbidden)
			if !p.BlockedSince(tc.host, start) {
				t.Error("应记录目标主机被拦截")
			}
			_, err := p.dial(t.Context(), target)
			var blocked *BlockedError
			if !errors.Is(err, ErrBlocked) || !errors.As(err, &blocked) || blocked.Host != tc.host || blocked.Addr != tc.denied {
				t.Errorf("拨号错误 = %v，期望拦截主机 %s，地址 %v", err, tc.host, tc.denied)
			}
			if n := accepted.Load(); n != 0 {
				t.Errorf("上游收到 %d 条连接，期望 0", n)
			}
		})
	}
}

func TestProxyUpstreamAllowListDialsDirect(t *testing.T) {
	backend := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "direct")
	}))
	_, port, _ := net.SplitHostPort(backend)
	for _, tc := range []struct {
		name   string
		allow  string
		target string
		lookup bool
	}{
		{name: "主机名", allow: "localhost", target: "localhost:" + port},
		{name: "CIDR 命中的字面量", allow: "127.0.0.0/8", target: backend},
		{name: "CIDR 命中的域名", allow: "127.0.0.0/8", target: "localhost:" + port, lookup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, _, accepted := startHTTPUpstream(t, "", connectOK)
			p := newTestProxy(t, false, tc.allow)
			var lookupCalled atomic.Bool
			p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
				lookupCalled.Store(true)
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
			setTestUpstream(t, p, "http://"+addr)
			if body := forwardThroughProxy(t, p, "http://"+tc.target+"/", http.StatusOK); body != "direct" {
				t.Errorf("直连响应 = %q", body)
			}
			if lookupCalled.Load() != tc.lookup {
				t.Errorf("是否调用上游预检的 DNS 解析 = %v，期望 %v", lookupCalled.Load(), tc.lookup)
			}
			if n := accepted.Load(); n != 0 {
				t.Errorf("上游收到 %d 条连接，期望 0", n)
			}
		})
	}
}

func TestProxyUpstreamRejectsNon2xx(t *testing.T) {
	const password = "fake-pass"
	addr, _, _ := startHTTPUpstream(t, "", "HTTP/1.1 407 "+password+"\r\nContent-Length: 0\r\n\r\n")
	p := newTestProxy(t, false, "")
	p.lookup = publicUpstreamLookup
	setTestUpstream(t, p, "http://alice:"+password+"@"+addr)
	const target = "proxy-target.example:8080"
	connectThroughProxy(t, p, target, http.StatusBadGateway)
	forwardThroughProxy(t, p, "http://"+target+"/", http.StatusBadGateway)
	_, err := p.dial(t.Context(), target)
	if err == nil || !strings.Contains(err.Error(), "407") || !strings.Contains(err.Error(), "alice:xxxxx@") || strings.Contains(err.Error(), password) {
		t.Errorf("期望带有状态码和脱敏地址的拨号错误，实际 %v", err)
	}
}

func TestProxyUpstreamPreservesBufferedData(t *testing.T) {
	const payload = "data coalesced with CONNECT response"
	addr, _, _ := startHTTPUpstream(t, "", connectOK+payload)
	p := newTestProxy(t, false, "")
	setTestUpstream(t, p, "http://"+addr)
	_, reader := connectThroughProxy(t, p, "8.8.8.8:443", http.StatusOK)
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(reader, buf); err != nil || string(buf) != payload {
		t.Errorf("隧道数据 = %q，err = %v", buf, err)
	}
}

func TestProxyUpstreamSwitchClosesIdleConnections(t *testing.T) {
	direct := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "direct")
	}))
	proxied := startBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "proxied")
	}))
	addr, _, accepted := startHTTPUpstream(t, proxied, connectOK)
	p := newTestProxy(t, true, "")
	targetURL := "http://" + direct + "/"
	if body := forwardThroughProxy(t, p, targetURL, http.StatusOK); body != "direct" {
		t.Fatalf("直连响应 = %q", body)
	}
	setTestUpstream(t, p, "http://"+addr)
	for range 2 {
		if body := forwardThroughProxy(t, p, targetURL, http.StatusOK); body != "proxied" {
			t.Fatalf("启用上游后的响应 = %q", body)
		}
	}
	p.SetUpstream(nil)
	if body := forwardThroughProxy(t, p, targetURL, http.StatusOK); body != "direct" {
		t.Fatalf("清除上游后的响应 = %q", body)
	}
	if n := accepted.Load(); n != 1 {
		t.Errorf("上游收到 %d 条连接，期望两次请求复用一条连接", n)
	}
}

func TestProxyUpstreamHandshakeCancellation(t *testing.T) {
	requested := make(chan struct{})
	addr, _ := startFakeUpstream(t, func(conn net.Conn) error {
		reader := bufio.NewReader(conn)
		if _, err := http.ReadRequest(reader); err != nil {
			return err
		}
		close(requested)
		_, err := io.Copy(io.Discard, reader)
		return err
	})
	p := newTestProxy(t, true, "")
	setTestUpstream(t, p, "http://"+addr)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		conn, err := p.dial(ctx, "8.8.8.8:443")
		if conn != nil {
			conn.Close()
		}
		result <- err
	}()
	select {
	case <-requested:
	case <-time.After(upstreamTestTimeout):
		t.Fatal("上游未收到 CONNECT 请求")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("拨号错误 = %v，期望 context.Canceled", err)
		}
	case <-time.After(upstreamTestTimeout):
		t.Fatal("取消后 CONNECT 握手未退出")
	}
}
