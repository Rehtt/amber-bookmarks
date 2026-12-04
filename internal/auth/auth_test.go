package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

var ctx = context.Background()

// 测试里用很小的 argon2 参数，避免每次哈希占 64MiB 和几十毫秒。
var fastParams = Params{Memory: 64, Time: 1, Threads: 1}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newService(t *testing.T, opts Options) (*Service, *store.Store, *fakeClock) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	st.SetClock(clk.Now)
	opts.Clock = clk.Now
	opts.Params = fastParams
	s, err := New(ctx, st, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s, st, clk
}

func setup(t *testing.T, s *Service) *Issued {
	t.Helper()
	iss, err := s.Setup(ctx, s.SetupToken(), "admin", "correct horse", "ua")
	if err != nil {
		t.Fatal(err)
	}
	return iss
}

func TestPasswordHashRoundTrip(t *testing.T) {
	h1, err := hashPassword(fastParams, "hunter2hunter2")
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := hashPassword(fastParams, "hunter2hunter2")
	if h1 == h2 {
		t.Error("相同密码应使用不同的盐")
	}
	if !strings.HasPrefix(h1, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Errorf("不是 PHC 格式: %s", h1)
	}
	if ok, err := verifyPassword(h1, "hunter2hunter2"); err != nil || !ok {
		t.Errorf("正确密码 = %v, %v", ok, err)
	}
	if ok, err := verifyPassword(h1, "hunter2hunter3"); err != nil || ok {
		t.Errorf("错误密码 = %v, %v", ok, err)
	}
	// 默认参数写进哈希里，参数以哈希中记录的为准。
	hd, err := HashPassword("pw-with-default-params")
	if err != nil || !strings.Contains(hd, "$m=65536,t=2,p=1$") {
		t.Fatalf("默认参数哈希 = %q, %v", hd, err)
	}
	if ok, _ := verifyPassword(hd, "pw-with-default-params"); !ok {
		t.Error("默认参数哈希应能验证")
	}
}

func TestVerifyRejectsMalformedHashes(t *testing.T) {
	good, _ := hashPassword(fastParams, "password1")
	parts := strings.Split(good, "$")
	with := func(i int, v string) string {
		p := append([]string{}, parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	bad := map[string]string{
		"空":          "",
		"明文":         "password1",
		"bcrypt":     "$2a$10$abcdefghijklmnopqrstuuabcdefghijklmnopqrstuvwxyz01234",
		"算法不对":       with(1, "argon2i"),
		"版本不对":       with(2, "v=16"),
		"缺少参数":       with(3, "m=64,t=1"),
		"参数顺序":       with(3, "t=1,m=64,p=1"),
		"参数非数字":      with(3, "m=x,t=1,p=1"),
		"内存超上限":      with(3, "m=4294967295,t=1,p=1"),
		"时间为 0":      with(3, "m=64,t=0,p=1"),
		"时间超上限":      with(3, "m=64,t=9999,p=1"),
		"线程为 0":      with(3, "m=64,t=1,p=0"),
		"内存小于 8p":    with(3, "m=4,t=1,p=1"),
		"盐不是 base64": with(4, "!!!"),
		"盐太短":        with(4, "AAAA"),
		"哈希太短":       with(5, "AAAA"),
		"多余字段":       good + "$x",
	}
	for name, h := range bad {
		if ok, err := verifyPassword(h, "password1"); err == nil || ok {
			t.Errorf("%s: verify = %v, %v, 期望格式错误", name, ok, err)
		}
	}
}

func TestValidation(t *testing.T) {
	for _, u := range []string{"admin", "管理员", strings.Repeat("长", 64)} {
		if err := ValidateUsername(u); err != nil {
			t.Errorf("用户名 %q 应通过: %v", u, err)
		}
	}
	for _, u := range []string{"", " admin", "admin ", "a\nb", strings.Repeat("长", 65)} {
		if err := ValidateUsername(u); err == nil {
			t.Errorf("用户名 %q 应被拒绝", u)
		}
	}
	for _, p := range []string{"12345678", strings.Repeat("x", 1024)} {
		if err := ValidatePassword(p); err != nil {
			t.Errorf("密码长度 %d 应通过: %v", len(p), err)
		}
	}
	for _, p := range []string{"", "1234567", strings.Repeat("x", 1025)} {
		if err := ValidatePassword(p); err == nil {
			t.Errorf("密码长度 %d 应被拒绝", len(p))
		}
	}
}

func TestSetupFlow(t *testing.T) {
	s, st, _ := newService(t, Options{})
	tok := s.SetupToken()
	if len(tok) < 40 {
		t.Fatalf("setup token 太短: %q", tok)
	}
	if req, err := s.SetupRequired(ctx); err != nil || !req {
		t.Fatalf("SetupRequired = %v, %v", req, err)
	}

	if _, err := s.Setup(ctx, "wrong", "admin", "correct horse", ""); !errors.Is(err, ErrInvalidSetupToken) {
		t.Errorf("错误 token err = %v", err)
	}
	var ve *ValidationError
	if _, err := s.Setup(ctx, tok, " admin", "correct horse", ""); !errors.As(err, &ve) {
		t.Errorf("非法用户名 err = %v", err)
	}
	if _, err := s.Setup(ctx, tok, "admin", "short", ""); !errors.As(err, &ve) {
		t.Errorf("非法密码 err = %v", err)
	}
	if s.SetupToken() == "" {
		t.Fatal("校验失败不应消耗 token")
	}

	iss, err := s.Setup(ctx, tok, "admin", "correct horse", "Mozilla/5.0")
	if err != nil {
		t.Fatal(err)
	}
	if iss.Token == "" || iss.TokenHash == iss.Token {
		t.Errorf("issued = %+v", iss)
	}
	if s.SetupToken() != "" {
		t.Error("成功后 token 应清空")
	}
	// 库里只存 token 的哈希，不存明文。
	if rec, err := st.GetSession(ctx, iss.TokenHash); err != nil || rec.UserAgent != "Mozilla/5.0" {
		t.Errorf("session = %+v, %v", rec, err)
	}
	if _, err := st.GetSession(ctx, iss.Token); !errors.Is(err, store.ErrNotFound) {
		t.Error("明文 token 不应出现在库里")
	}
	if _, err := s.Setup(ctx, tok, "other", "another pass", ""); !errors.Is(err, ErrAlreadySetup) {
		t.Errorf("重复 setup err = %v", err)
	}
	if name, err := s.Username(ctx); err != nil || name != "admin" {
		t.Errorf("Username = %q, %v", name, err)
	}
	if _, err := s.Authenticate(ctx, iss.Token); err != nil {
		t.Errorf("setup 后应已登录: %v", err)
	}
}

func TestNoSetupTokenWhenAlreadyConfigured(t *testing.T) {
	_, st, clk := newService(t, Options{})
	if err := st.SetupAdmin(ctx, "admin", "hash"); err != nil {
		t.Fatal(err)
	}
	s2, err := New(ctx, st, Options{Clock: clk.Now, Params: fastParams})
	if err != nil {
		t.Fatal(err)
	}
	if s2.SetupToken() != "" {
		t.Error("已有管理员时不应生成 setup token")
	}
	if _, err := s2.Setup(ctx, "", "a", "password1", ""); !errors.Is(err, ErrAlreadySetup) {
		t.Errorf("err = %v, want ErrAlreadySetup", err)
	}
}

func TestLogin(t *testing.T) {
	s, _, _ := newService(t, Options{})
	if _, err := s.Login(ctx, "admin", "correct horse", ""); !errors.Is(err, ErrSetupRequired) {
		t.Errorf("未 setup 时登录 err = %v", err)
	}
	setup(t, s)

	for _, tc := range [][2]string{{"admin", "wrong"}, {"nobody", "correct horse"}, {"", ""}, {"ADMIN", "correct horse"}} {
		if _, err := s.Login(ctx, tc[0], tc[1], ""); !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("Login(%q, %q) err = %v", tc[0], tc[1], err)
		}
	}
	iss, err := s.Login(ctx, "admin", "correct horse", "ua")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, iss.Token); err != nil {
		t.Errorf("Authenticate: %v", err)
	}
}

func TestLoginRateLimit(t *testing.T) {
	s, _, clk := newService(t, Options{})
	setup(t, s)

	for i := range 10 {
		if _, err := s.Login(ctx, "admin", "wrong", ""); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("第 %d 次 err = %v", i+1, err)
		}
	}
	// 锁定期间连正确密码也拒绝，并且不再计算哈希。
	var rl *RateLimitedError
	_, err := s.Login(ctx, "admin", "correct horse", "")
	if !errors.As(err, &rl) {
		t.Fatalf("锁定后 err = %v, want RateLimitedError", err)
	}
	if rl.RetryAfter <= 0 || rl.RetryAfter > time.Minute {
		t.Errorf("RetryAfter = %v", rl.RetryAfter)
	}
	if _, err := s.Setup(ctx, "x", "a", "password1", ""); !errors.As(err, &rl) {
		t.Errorf("setup 也受限速: %v", err)
	}

	clk.Advance(61 * time.Second)
	if _, err := s.Login(ctx, "admin", "correct horse", ""); err != nil {
		t.Errorf("锁定结束后应能登录: %v", err)
	}
}

func TestLoginFailuresOutsideWindowDontAccumulate(t *testing.T) {
	s, _, clk := newService(t, Options{})
	setup(t, s)
	for range 9 {
		s.Login(ctx, "admin", "wrong", "")
	}
	clk.Advance(61 * time.Second) // 前 9 次已滑出窗口
	for range 9 {
		s.Login(ctx, "admin", "wrong", "")
	}
	if _, err := s.Login(ctx, "admin", "correct horse", ""); err != nil {
		t.Errorf("窗口外的失败不应累计: %v", err)
	}
}

func TestLoginSuccessResetsFailures(t *testing.T) {
	s, _, _ := newService(t, Options{})
	setup(t, s)
	for range 9 {
		s.Login(ctx, "admin", "wrong", "")
	}
	if _, err := s.Login(ctx, "admin", "correct horse", ""); err != nil {
		t.Fatal(err)
	}
	for range 9 {
		s.Login(ctx, "admin", "wrong", "")
	}
	if _, err := s.Login(ctx, "admin", "correct horse", ""); err != nil {
		t.Errorf("成功登录应清零失败计数: %v", err)
	}
}

func TestSessionExpiryAndSlidingRenewal(t *testing.T) {
	s, st, clk := newService(t, Options{})
	iss := setup(t, s)

	// 1 天内不续期。
	clk.Advance(23 * time.Hour)
	sess, err := s.Authenticate(ctx, iss.Token)
	if err != nil || sess.Refreshed {
		t.Fatalf("1 天内 = %+v, %v", sess, err)
	}
	// 超过 1 天续期，有效期从现在起重新计 30 天。
	clk.Advance(2 * time.Hour)
	sess, err = s.Authenticate(ctx, iss.Token)
	if err != nil || !sess.Refreshed {
		t.Fatalf("超过 1 天 = %+v, %v", sess, err)
	}
	if want := clk.Now().Add(SessionTTL); !sess.ExpiresAt.Equal(want) {
		t.Errorf("续期后 ExpiresAt = %v, want %v", sess.ExpiresAt, want)
	}
	rec, _ := st.GetSession(ctx, iss.TokenHash)
	if rec.LastSeenAt != clk.Now().Unix() || rec.ExpiresAt != sess.ExpiresAt.Unix() {
		t.Errorf("库里的记录 = %+v", rec)
	}

	// 30 天无访问后过期，并且记录被删除。
	clk.Advance(SessionTTL + time.Second)
	if _, err := s.Authenticate(ctx, iss.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("过期后 err = %v", err)
	}
	if _, err := st.GetSession(ctx, iss.TokenHash); !errors.Is(err, store.ErrNotFound) {
		t.Error("过期会话应被删除")
	}
}

func TestAuthenticateRejectsGarbage(t *testing.T) {
	s, _, _ := newService(t, Options{})
	setup(t, s)
	for _, tok := range []string{"", "nope", strings.Repeat("a", 1000)} {
		if _, err := s.Authenticate(ctx, tok); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("token %.10q err = %v", tok, err)
		}
	}
}

func TestLogout(t *testing.T) {
	s, _, _ := newService(t, Options{})
	iss := setup(t, s)
	if err := s.Logout(ctx, iss.TokenHash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, iss.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("登出后 err = %v", err)
	}
}

func TestChangePassword(t *testing.T) {
	s, _, _ := newService(t, Options{})
	a := setup(t, s)
	b, err := s.Login(ctx, "admin", "correct horse", "other browser")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.ChangePassword(ctx, a.TokenHash, "wrong", "brand new pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("当前密码错误 err = %v", err)
	}
	var ve *ValidationError
	if err := s.ChangePassword(ctx, a.TokenHash, "correct horse", "short"); !errors.As(err, &ve) {
		t.Errorf("新密码太短 err = %v", err)
	}
	if err := s.ChangePassword(ctx, a.TokenHash, "correct horse", "brand new pass"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Authenticate(ctx, a.Token); err != nil {
		t.Errorf("当前会话应保留: %v", err)
	}
	if _, err := s.Authenticate(ctx, b.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("其他会话应失效: %v", err)
	}
	if _, err := s.Login(ctx, "admin", "correct horse", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("旧密码应失效: %v", err)
	}
	if _, err := s.Login(ctx, "admin", "brand new pass", ""); err != nil {
		t.Errorf("新密码应可用: %v", err)
	}
}

func TestChangePasswordWrongCurrentCountsTowardLimit(t *testing.T) {
	s, _, _ := newService(t, Options{})
	a := setup(t, s)
	for range 10 {
		s.ChangePassword(ctx, a.TokenHash, "wrong", "brand new pass")
	}
	var rl *RateLimitedError
	if _, err := s.Login(ctx, "admin", "correct horse", ""); !errors.As(err, &rl) {
		t.Errorf("改密码接口的失败也应计入限速: %v", err)
	}
}

func TestHashConcurrencyIsBounded(t *testing.T) {
	s, _, _ := newService(t, Options{})
	r1, err := s.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := s.acquire(ctx)

	c, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := s.acquire(c); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("第 3 个并发应阻塞到超时, err = %v", err)
	}
	r1()
	if r3, err := s.acquire(ctx); err != nil {
		t.Errorf("释放后应能获取: %v", err)
	} else {
		r3()
	}
	r2()
}

func TestCookieAttributes(t *testing.T) {
	s, _, _ := newService(t, Options{})
	r := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	s.SetSessionCookie(w, r, "tok", time.Now().Add(SessionTTL))
	c := w.Result().Cookies()[0]
	if c.Name != CookieName || c.Value != "tok" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode ||
		c.Path != "/" || c.Domain != "" || c.Secure {
		t.Errorf("cookie = %+v", c)
	}
	if c.MaxAge < 29*24*3600 {
		t.Errorf("MaxAge = %d", c.MaxAge)
	}

	w = httptest.NewRecorder()
	s.ClearSessionCookie(w, r)
	if c := w.Result().Cookies()[0]; c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("清除 cookie = %+v", c)
	}
}

func TestCookieSecureModes(t *testing.T) {
	tlsReq := httptest.NewRequest("GET", "https://x/", nil) // httptest 对 https URL 设置 r.TLS
	plain := httptest.NewRequest("GET", "/", nil)
	xfp := func(v string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Forwarded-Proto", v)
		return r
	}
	tests := []struct {
		name string
		opts Options
		req  *http.Request
		want bool
	}{
		{"auto 明文", Options{}, plain, false},
		{"auto TLS", Options{}, tlsReq, true},
		{"auto 不信任代理时忽略 XFP", Options{}, xfp("https"), false},
		{"auto 信任代理 https", Options{TrustProxy: true}, xfp("https"), true},
		{"auto 信任代理 HTTPS 大小写", Options{TrustProxy: true}, xfp("HTTPS"), true},
		{"auto 信任代理 链式取第一个", Options{TrustProxy: true}, xfp("https, http"), true},
		{"auto 信任代理 http", Options{TrustProxy: true}, xfp("http"), false},
		{"强制 true", Options{CookieSecure: "true"}, plain, true},
		{"强制 false 压过 TLS", Options{CookieSecure: "false"}, tlsReq, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, _ := newService(t, tt.opts)
			if got := s.secure(tt.req); got != tt.want {
				t.Errorf("secure = %v, want %v", got, tt.want)
			}
		})
	}
	st, _ := store.Open(filepath.Join(t.TempDir(), "d"))
	defer st.Close()
	if _, err := New(ctx, st, Options{CookieSecure: "maybe"}); err == nil {
		t.Error("非法 CookieSecure 应报错")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(func() time.Time { return now }, 3, time.Minute, 2*time.Minute)
	for range 2 {
		l.Fail()
	}
	if ok, _ := l.Allow(); !ok {
		t.Fatal("未达上限不应锁定")
	}
	l.Fail()
	if ok, retry := l.Allow(); ok || retry != 2*time.Minute {
		t.Fatalf("达到上限应锁定 2 分钟: ok = %v, retry = %v", ok, retry)
	}
	now = now.Add(119 * time.Second)
	if ok, _ := l.Allow(); ok {
		t.Error("锁定期内仍应拒绝")
	}
	now = now.Add(2 * time.Second)
	if ok, _ := l.Allow(); !ok {
		t.Error("锁定结束后应放行")
	}
	// 锁定结束后失败计数从零开始。
	l.Fail()
	l.Fail()
	if ok, _ := l.Allow(); !ok {
		t.Error("锁定后重新计数，2 次不应再锁定")
	}
}

// 并发突发：哈希要排队，如果“检查”和“记账”分开，所有请求都能先通过检查。
// 这里同时发 30 个错误密码，只能放行 10 个去验证，其余在排队前就被拒绝。
func TestLoginRateLimitHoldsUnderConcurrency(t *testing.T) {
	s, _, _ := newService(t, Options{})
	setup(t, s)

	const n = 30
	var wg sync.WaitGroup
	var mu sync.Mutex
	var invalid, limited, other int
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.Login(ctx, "admin", "wrong", "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, ErrInvalidCredentials):
				invalid++
			case isRateLimited(err):
				limited++
			default:
				other++
			}
		}()
	}
	close(start)
	wg.Wait()

	if invalid != failLimit || limited != n-failLimit || other != 0 {
		t.Errorf("invalid = %d, limited = %d, other = %d, want %d / %d / 0", invalid, limited, other, failLimit, n-failLimit)
	}
}

func TestChangePasswordRateLimitHoldsUnderConcurrency(t *testing.T) {
	s, _, _ := newService(t, Options{})
	a := setup(t, s)

	const n = 30
	var wg sync.WaitGroup
	var mu sync.Mutex
	var invalid, limited int
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.ChangePassword(ctx, a.TokenHash, "wrong", "brand new pass")
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, ErrInvalidCredentials) {
				invalid++
			} else if isRateLimited(err) {
				limited++
			}
		}()
	}
	wg.Wait()
	if invalid != failLimit || limited != n-failLimit {
		t.Errorf("invalid = %d, limited = %d, want %d / %d", invalid, limited, failLimit, n-failLimit)
	}
}

// 登录和改密码共用一个计数器：两边加起来的猜测次数才受限。
func TestLoginAndChangePasswordShareLimiter(t *testing.T) {
	s, _, _ := newService(t, Options{})
	a := setup(t, s)
	for range 5 {
		s.Login(ctx, "admin", "wrong", "")
		s.ChangePassword(ctx, a.TokenHash, "wrong", "brand new pass")
	}
	if _, err := s.Login(ctx, "admin", "correct horse", ""); !isRateLimited(err) {
		t.Errorf("两个入口合计 10 次失败后应被锁定: %v", err)
	}
}

// 不是因为密码错误而提前结束的请求（例如客户端断开）不能计入失败，否则别人断开连接就能耗光管理员的名额。
func TestCancelledLoginDoesNotConsumeAttempts(t *testing.T) {
	s, _, _ := newService(t, Options{})
	setup(t, s)

	// 占满哈希并发名额，让后面的请求只能排队等待。
	r1, _ := s.acquire(ctx)
	r2, _ := s.acquire(ctx)

	for range 20 {
		c, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
		_, err := s.Login(c, "admin", "wrong", "")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("排队超时应返回 DeadlineExceeded: %v", err)
		}
	}
	r1()
	r2()

	if _, err := s.Login(ctx, "admin", "correct horse", ""); err != nil {
		t.Errorf("被取消的请求不应计入失败: %v", err)
	}
}

func isRateLimited(err error) bool {
	_, ok := errors.AsType[*RateLimitedError](err)
	return ok
}

func TestLimiterReserve(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(func() time.Time { return now }, 3, time.Minute, 2*time.Minute)

	var ids []uint64
	for i := range 3 {
		id, ok, _ := l.Reserve()
		if !ok {
			t.Fatalf("第 %d 次预占应放行", i+1)
		}
		ids = append(ids, id)
	}
	// 第 3 次占满了名额，下一个被拒绝。
	if _, ok, retry := l.Reserve(); ok || retry != 2*time.Minute {
		t.Fatalf("第 4 次应被拒绝: ok = %v, retry = %v", ok, retry)
	}

	// 归还一个名额后，失败数降到上限以下，解除锁定。
	l.Undo(ids[2])
	if _, ok, _ := l.Reserve(); !ok {
		t.Error("归还后应能再次预占")
	}
	// 再次占满后又被锁定。
	if _, ok, _ := l.Reserve(); ok {
		t.Error("再次达到上限应锁定")
	}
}

// 回归：让第 max 次请求排队再取消，不能借此解除锁定并拿回一轮新的计数。
func TestLimiterUndoCannotResetCounterOfEarlierFailures(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(func() time.Time { return now }, 3, time.Minute, 2*time.Minute)
	l.Fail()
	l.Fail()
	id, ok, _ := l.Reserve() // 第 3 次，触发锁定
	if !ok {
		t.Fatal("第 3 次应放行")
	}
	l.Undo(id) // 取消后只回到 2 次失败，仍然不能多给名额
	for range 1 {
		if _, ok, _ := l.Reserve(); !ok {
			t.Fatal("归还一个名额后应还有 1 个名额")
		}
	}
	if _, ok, _ := l.Reserve(); ok {
		t.Error("名额总数不应超过上限")
	}
}

func TestLimiterLockoutExpiryStartsFresh(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(func() time.Time { return now }, 2, time.Minute, 2*time.Minute)
	l.Reserve()
	l.Reserve()
	now = now.Add(2*time.Minute + time.Second)
	for i := range 2 {
		if _, ok, _ := l.Reserve(); !ok {
			t.Fatalf("锁定到期后第 %d 次应放行", i+1)
		}
	}
	if _, ok, _ := l.Reserve(); ok {
		t.Error("到期后重新计数，达到上限应再次锁定")
	}
}

func TestLimiterResetClearsLockout(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(func() time.Time { return now }, 2, time.Minute, time.Hour)
	l.Reserve()
	l.Reserve()
	l.Reset()
	if _, ok, _ := l.Reserve(); !ok {
		t.Error("Reset 后应解除锁定")
	}
}
