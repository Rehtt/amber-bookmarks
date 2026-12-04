package netguard

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// ParseUpstream 校验上游代理地址。空字符串表示直连。
func ParseUpstream(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		// url.Parse 的错误包含原始输入，可能带有代理密码。
		return nil, errors.New("上游代理 URL 无效")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New("上游代理仅支持 http、https、socks5 和 socks5h")
	}
	host, port, err := net.SplitHostPort(u.Host)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || portNumber == 0 {
		return nil, errors.New("上游代理必须包含主机和有效的显式端口")
	}
	if path := u.EscapedPath(); path != "" && path != "/" {
		return nil, errors.New("上游代理 URL 不允许包含路径")
	}
	if u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return nil, errors.New("上游代理 URL 不允许包含查询参数或片段")
	}
	return u, nil
}

// checkUpstreamTarget 检查上游的目标，并报告是否应直连。
func (p *Proxy) checkUpstreamTarget(ctx context.Context, host string) (bool, error) {
	if p.policy.AllowPrivate() {
		return false, nil
	}
	if p.policy.HostAllowed(host) {
		return true, nil
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, err = p.lookup(ctx, host)
		if err != nil || len(addrs) == 0 {
			return false, &BlockedError{Host: host}
		}
	}
	direct := false
	for _, ip := range addrs {
		if !p.policy.IPAllowed(ip) {
			return false, &BlockedError{Host: host, Addr: normalize(ip)}
		}
		direct = direct || p.policy.cidrAllowed(ip)
	}
	return direct, nil
}

// 上游代理本身可以监听回环或内网地址。
var upstreamDialer = net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}

func dialUpstream(ctx context.Context, u *url.URL, target string) (net.Conn, error) {
	var conn net.Conn
	var err error
	switch u.Scheme {
	case "http", "https":
		conn, err = dialHTTPUpstream(ctx, u, target)
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if u.User != nil {
			password, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: password}
		}
		var dialer proxy.Dialer
		dialer, err = proxy.SOCKS5("tcp", u.Host, auth, &upstreamDialer)
		if err == nil {
			conn, err = dialer.(proxy.ContextDialer).DialContext(ctx, "tcp", target)
		}
	default:
		err = errors.New("不支持的上游代理协议")
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("连接上游代理 %s: %w", u.Redacted(), err)
	}
	return conn, nil
}

func dialHTTPUpstream(ctx context.Context, u *url.URL, target string) (net.Conn, error) {
	rawConn, err := upstreamDialer.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, err
	}
	established := false
	defer func() {
		if !established {
			rawConn.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { rawConn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := rawConn.SetDeadline(deadline); err != nil {
		return nil, err
	}

	conn := rawConn
	if u.Scheme == "https" {
		tlsConn := tls.Client(rawConn, &tls.Config{ServerName: u.Hostname()})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = tlsConn
	}
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Host: target},
		Host:   target,
		Header: make(http.Header),
	}
	if u.User != nil {
		password, _ := u.User.Password()
		credentials := u.User.Username() + ":" + password
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}
	if err := req.WriteProxy(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, err
		}
		// 响应解析错误可能带有上游回显的请求内容。
		return nil, errors.New("无法读取上游代理的 CONNECT 响应")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("CONNECT 返回 HTTP %d", resp.StatusCode)
	}
	if !stop() || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err := rawConn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	established = true
	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }
