package netguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	dialTimeout = 30 * time.Second
	// maxConnBytes 是单条连接单方向的传输上限。多个任务共用一个代理，分不清连接属于哪个任务，
	// 所以只限制单条连接，总量靠任务总超时兜住。
	maxConnBytes = 100 << 20

	blockedTTL     = 5 * time.Minute
	blockedMaxKeep = 1024
)

type ctxKey int

const hostAllowedKey ctxKey = iota

// Proxy 是只监听 127.0.0.1 的 HTTP/CONNECT 转发代理。
// 直连时在建立连接前检查目标 IP，走上游时先检查本地解析结果。
type Proxy struct {
	policy   *Policy
	ln       net.Listener
	srv      *http.Server
	tr       *http.Transport
	dialer   *net.Dialer
	lookup   func(context.Context, string) ([]netip.Addr, error)
	upstream atomic.Pointer[url.URL]
	now      func() time.Time

	mu      sync.Mutex
	blocked map[string]time.Time // 主机名 → 最近一次被拦截的时间
	tunnels map[net.Conn]struct{}
	closed  bool
}

// NewProxy 在 127.0.0.1 的随机端口上启动代理。
func NewProxy(policy *Policy) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("启动本地代理: %w", err)
	}
	p := &Proxy{
		policy:  policy,
		ln:      ln,
		now:     time.Now,
		blocked: map[string]time.Time{},
		tunnels: map[net.Conn]struct{}{},
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
	}
	p.dialer = &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second, ControlContext: p.control}
	p.tr = &http.Transport{
		Proxy: nil, // 不经过环境变量里的代理，否则检查会被绕开
		// 经过 p.dial，才能按主机名放行允许名单并记录拦截。
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) { return p.dial(ctx, addr) },
		// 不解压：响应原样交还给浏览器，由浏览器按 Content-Encoding 处理。
		DisableCompression:    true,
		MaxIdleConns:          32,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   dialTimeout,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := p.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("本地代理退出", "error", err)
		}
	}()
	return p, nil
}

// Addr 返回代理的监听地址，形如 127.0.0.1:41234。
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// URL 返回传给 Chrome --proxy-server 的值。
func (p *Proxy) URL() string { return "http://" + p.Addr() }

// SetUpstream 切换后续拨号使用的上游。u 由 ParseUpstream 校验，nil 表示直连。
func (p *Proxy) SetUpstream(u *url.URL) {
	if u != nil {
		copyURL := *u
		u = &copyURL
	}
	p.upstream.Store(u)
	p.tr.CloseIdleConnections()
}

// Close 关闭代理和所有已建立的隧道。
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.closed = true
	for c := range p.tunnels {
		c.Close()
	}
	p.mu.Unlock()
	p.tr.CloseIdleConnections()
	return p.srv.Close()
}

// BlockedSince 报告 host 在 since 之后是否被拦截过。抓取端用它把"浏览器报连接失败"归类为被策略拦截。
func (p *Proxy) BlockedSince(host string, since time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.blocked[canonicalHost(host)]
	return ok && !t.Before(since)
}

func (p *Proxy) recordBlocked(host string) {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.blocked) >= blockedMaxKeep {
		for h, t := range p.blocked {
			if now.Sub(t) > blockedTTL {
				delete(p.blocked, h)
			}
		}
		if len(p.blocked) >= blockedMaxKeep {
			clear(p.blocked)
		}
	}
	p.blocked[canonicalHost(host)] = now
}

// control 在 socket 创建后、connect 之前被调用，address 是已经解析好的 ip:port。
func (p *Proxy) control(ctx context.Context, network, address string, _ syscall.RawConn) error {
	if allowed, _ := ctx.Value(hostAllowedKey).(bool); allowed {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return &BlockedError{}
	}
	if !p.policy.IPAllowed(ap.Addr()) {
		return &BlockedError{Addr: normalize(ap.Addr())}
	}
	return nil
}

// dial 建立到 hostport 的连接。允许名单里的目标可以绕过上游直连。
func (p *Proxy) dial(ctx context.Context, hostport string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, err
	}
	if upstream := p.upstream.Load(); upstream != nil {
		ctx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()

		direct, err := p.checkUpstreamTarget(ctx, host)
		if err != nil {
			p.recordBlocked(host)
			return nil, err
		}
		if !direct {
			// 保留原始主机名，上游的解析结果可能与本地不同，仍存在 DNS rebinding 风险。
			return dialUpstream(ctx, upstream, hostport)
		}
	}
	ctx = context.WithValue(ctx, hostAllowedKey, p.policy.HostAllowed(host))
	conn, err := p.dialer.DialContext(ctx, "tcp", hostport)
	if err != nil {
		if errors.Is(err, ErrBlocked) {
			p.recordBlocked(host)
		}
		return nil, err
	}
	return conn, nil
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleForward(w, r)
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		http.Error(w, "CONNECT 目标必须带端口", http.StatusBadRequest)
		return
	}
	upstream, err := p.dial(r.Context(), target)
	if err != nil {
		p.writeDialError(w, err)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "不支持连接劫持", http.StatusInternalServerError)
		return
	}
	client, bufrw, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if !p.track(client, upstream) {
		client.Close()
		upstream.Close()
		return
	}
	defer p.untrack(client, upstream)

	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(dst net.Conn, src io.Reader) {
		_, _ = io.Copy(dst, io.LimitReader(src, maxConnBytes))
		// 一个方向结束就关掉两端，让另一个方向的 Copy 也退出。
		client.Close()
		upstream.Close()
		done <- struct{}{}
	}
	// 从 bufrw 读：Hijack 前 http.Server 可能已经缓冲了客户端的数据。
	go pipe(upstream, bufrw)
	go pipe(client, upstream)
	<-done
	<-done
}

func (p *Proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	for _, c := range conns {
		p.tunnels[c] = struct{}{}
	}
	return true
}

func (p *Proxy) untrack(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range conns {
		delete(p.tunnels, c)
	}
}

// hopByHop 是不能转发的逐跳头。Proxy-Connection 是旧式代理头，浏览器仍可能发送。
var hopByHop = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func removeHopByHop(h http.Header) {
	// Connection 头里列出的头名也是逐跳的。
	for _, v := range h.Values("Connection") {
		for name := range strings.SplitSeq(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopByHop {
		h.Del(name)
	}
}

func (p *Proxy) handleForward(w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "只代理绝对地址的 http 请求和 CONNECT", http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	// 客户端到代理的连接是否保持，与代理到上游无关。不清掉的话 Transport 会向上游发 Connection: close，
	// 并在返回前删掉响应里的 Connection 头，导致其中列出的逐跳头无从识别。
	out.Close = false
	removeHopByHop(out.Header)
	// Transport 按 URL.Host 拨号。没有端口时它会补默认端口，所以这里不需要处理。

	resp, err := p.tr.RoundTrip(out)
	if err != nil {
		p.writeDialError(w, err)
		return
	}
	defer resp.Body.Close()

	removeHopByHop(resp.Header)
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxConnBytes+1))
	if err == nil && n > maxConnBytes {
		// 超过上限：中止响应，让浏览器看到传输错误而不是被截断的内容。
		panic(http.ErrAbortHandler)
	}
}

// writeDialError 把拨号或转发错误变成给浏览器的响应。被策略拦截时返回 403，其余返回 502。
func (p *Proxy) writeDialError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrBlocked) {
		http.Error(w, "目标地址被网络策略拦截", http.StatusForbidden)
		return
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		http.Error(w, "连接目标超时", http.StatusGatewayTimeout)
		return
	}
	http.Error(w, "无法连接目标", http.StatusBadGateway)
}

// Upstream 返回当前出站代理的只读地址。
func (p *Proxy) Upstream() *url.URL { return p.upstream.Load() }
