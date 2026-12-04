package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

const (
	CookieName = "amber_session"

	SessionTTL    = 30 * 24 * time.Hour
	touchInterval = 24 * time.Hour // 超过一天才更新 last_seen_at 并续期

	MaxUsernameLen = 64
	MinPasswordLen = 8
	MaxPasswordLen = 1024

	maxUserAgentLen = 256
	maxTokenLen     = 256

	failLimit       = 10
	failWindow      = time.Minute
	lockoutDuration = time.Minute

	hashConcurrency = 2 // 每次 argon2id 约占 64MiB，并发不加限制会耗尽内存
)

var (
	ErrInvalidCredentials = errors.New("用户名或密码错误")
	ErrInvalidSetupToken  = errors.New("setup token 不正确")
	ErrSetupRequired      = errors.New("尚未完成首次设置")
	ErrAlreadySetup       = store.ErrAlreadySetup
	ErrUnauthenticated    = errors.New("未登录")
)

// RateLimitedError 表示失败次数过多，暂时拒绝请求。
type RateLimitedError struct{ RetryAfter time.Duration }

func (e *RateLimitedError) Error() string { return "尝试次数过多，请稍后再试" }

// ValidationError 表示输入不合法，Msg 可以直接展示给用户。
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// Options 配置 Service。零值可用。
type Options struct {
	Clock        func() time.Time // 默认 time.Now
	Params       Params           // argon2id 参数，默认 DefaultParams。测试里用小参数加速
	CookieSecure string           // auto（默认）/ true / false
	TrustProxy   bool             // 为真时认 X-Forwarded-Proto
}

// Service 提供 setup、登录、会话和改密码。
type Service struct {
	st           *store.Store
	now          func() time.Time
	params       Params
	cookieSecure string
	trustProxy   bool
	limiter      *Limiter
	sem          chan struct{}

	mu         sync.Mutex
	setupToken string
}

// New 创建 Service。库里还没有管理员时生成一次性 setup token（只保存在内存里）。
func New(ctx context.Context, st *store.Store, opts Options) (*Service, error) {
	s := &Service{
		st:           st,
		now:          opts.Clock,
		params:       opts.Params,
		cookieSecure: opts.CookieSecure,
		trustProxy:   opts.TrustProxy,
		sem:          make(chan struct{}, hashConcurrency),
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.params == (Params{}) {
		s.params = DefaultParams
	}
	switch s.cookieSecure {
	case "":
		s.cookieSecure = "auto"
	case "auto", "true", "false":
	default:
		return nil, fmt.Errorf("CookieSecure 取值无效: %q", s.cookieSecure)
	}
	s.limiter = NewLimiter(s.now, failLimit, failWindow, lockoutDuration)

	_, found, err := st.AdminCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if !found {
		tok, err := randomToken()
		if err != nil {
			return nil, err
		}
		s.setupToken = tok
	}
	return s, nil
}

// SetupToken 返回尚未使用的 setup token，已完成设置时为空串。供启动时打印到日志。
func (s *Service) SetupToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupToken
}

// SetupRequired 以数据库为准。passwd 子命令可能在服务运行期间写入了管理员。
func (s *Service) SetupRequired(ctx context.Context) (bool, error) {
	_, found, err := s.st.AdminCredentials(ctx)
	return !found, err
}

// Username 返回管理员用户名。
func (s *Service) Username(ctx context.Context) (string, error) {
	c, found, err := s.st.AdminCredentials(ctx)
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrSetupRequired
	}
	return c.Username, nil
}

// Issued 是新建会话的结果。Token 只在这里出现一次，库里只存它的哈希。
type Issued struct {
	Token     string
	TokenHash string
	ExpiresAt time.Time
}

// Setup 用 setup token 完成首次设置并直接登录。
// 先过限速，再比较 token；“没有密码哈希”的检查和写入在同一个事务里（store.SetupAdmin）。
func (s *Service) Setup(ctx context.Context, token, username, password, userAgent string) (*Issued, error) {
	if err := s.checkLimit(); err != nil {
		return nil, err
	}
	expected := s.SetupToken()
	if expected == "" {
		return nil, ErrAlreadySetup
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(expected)) != 1 {
		s.limiter.Fail()
		return nil, ErrInvalidSetupToken
	}
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}

	hash, err := s.hash(ctx, password)
	if err != nil {
		return nil, err
	}
	if err := s.st.SetupAdmin(ctx, username, hash); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.setupToken = ""
	s.mu.Unlock()
	s.limiter.Reset()
	return s.newSession(ctx, userAgent)
}

// Login 校验用户名和密码并创建会话。
// 用户名不匹配时也照常计算哈希，避免从响应时间区分“用户名不存在”和“密码错误”。
func (s *Service) Login(ctx context.Context, username, password, userAgent string) (*Issued, error) {
	// 在慢哈希之前占用名额：哈希要排队，并发突发里的请求不能都先通过检查再各自记账。
	undo, err := s.reserve()
	if err != nil {
		return nil, err
	}
	creds, found, err := s.st.AdminCredentials(ctx)
	if err != nil {
		undo()
		return nil, err
	}
	if !found {
		undo()
		return nil, ErrSetupRequired
	}

	userOK := subtle.ConstantTimeCompare([]byte(username), []byte(creds.Username)) == 1
	passOK, err := s.verify(ctx, creds.PasswordHash, password)
	if err != nil {
		undo() // 没有真正验证过这次猜测，不计入失败
		return nil, err
	}
	if !userOK || !passOK {
		return nil, ErrInvalidCredentials // 名额已在 reserve 时占用
	}
	s.limiter.Reset()
	return s.newSession(ctx, userAgent)
}

// ChangePassword 修改密码，并让除当前会话（keepTokenHash）之外的所有会话失效。
func (s *Service) ChangePassword(ctx context.Context, keepTokenHash, current, newPassword string) error {
	// 会话被盗的人也可能在猜当前密码，所以和登录共用同一个限速器，同样在哈希之前占用名额。
	undo, err := s.reserve()
	if err != nil {
		return err
	}
	creds, found, err := s.st.AdminCredentials(ctx)
	if err != nil {
		undo()
		return err
	}
	if !found {
		undo()
		return ErrSetupRequired
	}
	ok, err := s.verify(ctx, creds.PasswordHash, current)
	if err != nil {
		undo()
		return err
	}
	if !ok {
		return ErrInvalidCredentials
	}
	s.limiter.Reset() // 当前密码正确，新密码不合格不算猜密码
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	hash, err := s.hash(ctx, newPassword)
	if err != nil {
		return err
	}
	return s.st.SetAdminCredentials(ctx, creds.Username, hash, keepTokenHash)
}

// Logout 删除会话。
func (s *Service) Logout(ctx context.Context, tokenHash string) error {
	return s.st.DeleteSession(ctx, tokenHash)
}

// Session 是通过校验的当前会话。
type Session struct {
	TokenHash string
	ExpiresAt time.Time
	Refreshed bool // 本次请求触发了滑动续期，调用方应重发 cookie
}

// Authenticate 校验 cookie 里的 token。过期的会话会被顺手删除。
func (s *Service) Authenticate(ctx context.Context, token string) (*Session, error) {
	if token == "" || len(token) > maxTokenLen {
		return nil, ErrUnauthenticated
	}
	h := hashToken(token)
	rec, err := s.st.GetSession(ctx, h)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	if rec.ExpiresAt <= now.Unix() {
		_ = s.st.DeleteSession(ctx, h)
		return nil, ErrUnauthenticated
	}
	sess := &Session{TokenHash: h, ExpiresAt: time.Unix(rec.ExpiresAt, 0)}
	if now.Unix()-rec.LastSeenAt >= int64(touchInterval/time.Second) {
		exp := now.Add(SessionTTL)
		if err := s.st.TouchSession(ctx, h, now.Unix(), exp.Unix()); err != nil {
			return nil, err
		}
		sess.ExpiresAt, sess.Refreshed = exp, true
	}
	return sess, nil
}

// SessionFromRequest 读取请求里的 session cookie 并校验。
func (s *Service) SessionFromRequest(r *http.Request) (*Session, error) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	return s.Authenticate(r.Context(), c.Value)
}

// SetSessionCookie 写入 session cookie：HttpOnly、SameSite=Lax、Path=/，不设 Domain。
func (s *Service) SetSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   max(int(time.Until(expires).Seconds()), 1),
		HttpOnly: true,
		Secure:   s.secure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie 让浏览器删除 cookie。
func (s *Service) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// secure 决定 cookie 是否带 Secure。auto 时看 TLS，信任代理时也认 X-Forwarded-Proto。
func (s *Service) secure(r *http.Request) bool {
	switch s.cookieSecure {
	case "true":
		return true
	case "false":
		return false
	}
	if r.TLS != nil {
		return true
	}
	if s.trustProxy {
		first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
		return strings.EqualFold(strings.TrimSpace(first), "https")
	}
	return false
}

// RunCleanup 定期删除过期会话，直到 ctx 结束。
func (s *Service) RunCleanup(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = s.st.DeleteExpiredSessions(ctx, s.now().Unix())
		}
	}
}

func (s *Service) checkLimit() error {
	if ok, retry := s.limiter.Allow(); !ok {
		return &RateLimitedError{RetryAfter: retry}
	}
	return nil
}

// reserve 占用一个尝试名额，被锁定时返回 *RateLimitedError。
// 返回的 undo 用于因与密码无关的原因（ctx 取消、数据库错误）提前结束时归还名额。
func (s *Service) reserve() (undo func(), err error) {
	id, ok, retry := s.limiter.Reserve()
	if !ok {
		return nil, &RateLimitedError{RetryAfter: retry}
	}
	return func() { s.limiter.Undo(id) }, nil
}

func (s *Service) newSession(ctx context.Context, userAgent string) (*Issued, error) {
	tok, err := randomToken()
	if err != nil {
		return nil, err
	}
	now := s.now()
	exp := now.Add(SessionTTL)
	if len(userAgent) > maxUserAgentLen {
		userAgent = strings.ToValidUTF8(userAgent[:maxUserAgentLen], "")
	}
	h := hashToken(tok)
	err = s.st.CreateSession(ctx, store.Session{
		TokenHash: h, CreatedAt: now.Unix(), LastSeenAt: now.Unix(), ExpiresAt: exp.Unix(), UserAgent: userAgent,
	})
	if err != nil {
		return nil, err
	}
	return &Issued{Token: tok, TokenHash: h, ExpiresAt: exp}, nil
}

// acquire 占用一个哈希并发名额，等待期间响应 ctx 取消。
func (s *Service) acquire(ctx context.Context) (release func(), err error) {
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Service) hash(ctx context.Context, password string) (string, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return hashPassword(s.params, password)
}

func (s *Service) verify(ctx context.Context, encoded, password string) (bool, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	return verifyPassword(encoded, password)
}

// ValidateUsername 要求 1–64 个字符，无首尾空白，无控制字符。
func ValidateUsername(u string) error {
	switch {
	case u == "":
		return &ValidationError{"用户名不能为空"}
	case strings.TrimSpace(u) != u:
		return &ValidationError{"用户名不能有首尾空白"}
	case utf8.RuneCountInString(u) > MaxUsernameLen:
		return &ValidationError{fmt.Sprintf("用户名不能超过 %d 个字符", MaxUsernameLen)}
	}
	for _, r := range u {
		if unicode.IsControl(r) {
			return &ValidationError{"用户名不能包含控制字符"}
		}
	}
	return nil
}

// ValidatePassword 要求 8–1024 字节。
func ValidatePassword(p string) error {
	if len(p) < MinPasswordLen {
		return &ValidationError{fmt.Sprintf("密码至少 %d 个字符", MinPasswordLen)}
	}
	if len(p) > MaxPasswordLen {
		return &ValidationError{fmt.Sprintf("密码不能超过 %d 字节", MaxPasswordLen)}
	}
	return nil
}

// randomToken 返回 32 字节随机数的 base64url 编码。
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成随机 token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
