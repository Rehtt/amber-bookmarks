// Package httpapi 提供路由、JSON API 和前端静态资源服务。
package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/rehtt/amber-bookmarks/internal/auth"
	"github.com/rehtt/amber-bookmarks/internal/jobs"
	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

// Deps 是 handler 依赖的组件。
type Deps struct {
	Browser *snapshot.Browser
	Files   *snapshot.Files
	Runner  *jobs.Runner
	Store   *store.Store
	Auth    *auth.Service
	// MinIntervalMinutes 是自动更新间隔的下限（分钟），0 表示默认的 60。开发模式下为 1。
	MinIntervalMinutes int64
	// LLM 用于“测试连接”。为 nil 时测试接口返回 503。
	LLM *llm.Client
	// LLMAPIKey 是环境变量提供的 key，优先于设置页保存的。
	LLMAPIKey string
	// ApplyProxy 在代理保存后应用新地址，nil 地址表示清除代理。
	ApplyProxy func(*url.URL)
}

const appCSP = "default-src 'self'; img-src 'self' data:; frame-src 'self'; " +
	"object-src 'none'; base-uri 'self'; frame-ancestors 'none'"

type server struct {
	browser *snapshot.Browser
	files   *snapshot.Files
	runner  *jobs.Runner
	store   *store.Store
	auth    *auth.Service

	minIntervalMinutes int64
	llm                *llm.Client
	llmAPIKey          string
	applyProxy         func(*url.URL)
	proxyMu            sync.Mutex // 让代理的应用顺序与提交顺序一致
	uploadSlot         chan struct{}
	uploadLimit        int64
}

// tokenRoute 标记注册时明确允许插件令牌访问的路由。
type tokenRoute struct{ http.Handler }

// New 返回完整的 HTTP handler。ui 是前端构建产物的根文件系统。
func New(deps Deps, ui fs.FS) http.Handler {
	s := &server{browser: deps.Browser, store: deps.Store, auth: deps.Auth, files: deps.Files, runner: deps.Runner,
		minIntervalMinutes: deps.MinIntervalMinutes, llm: deps.LLM, llmAPIKey: deps.LLMAPIKey, applyProxy: deps.ApplyProxy,
		uploadSlot: make(chan struct{}, 1), uploadLimit: maxUploadBytes}
	if s.minIntervalMinutes <= 0 {
		s.minIntervalMinutes = jobs.DefaultMinIntervalMinutes
	}

	// 安全头按路由挂载，不按请求路径的前缀豁免。
	// 按前缀判断不可靠：r.URL.Path 是解码后的路径，而 ServeMux 按转义路径路由，
	// "/archive/..%2fbookmarks/1" 会被中间件当成存档路径，却由 SPA handler 返回 index.html，
	// 结果是应用页没有 X-Frame-Options 和 CSP。
	// 存档文件单独注册，在鉴权后设置自己的响应头。
	api := func(h http.Handler) http.Handler { return withSecurityHeaders(noStore(h)) }
	authed := func(h http.HandlerFunc) http.Handler { return api(s.requireAuth(h)) }
	public := func(h http.HandlerFunc) http.Handler { return api(h) }
	tokenOK := func(h http.HandlerFunc) http.Handler {
		sessionOnly := authed(h)
		return tokenRoute{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 带 Authorization 的请求已由外层完成令牌鉴权。
			if _, hasAuthorization := r.Header["Authorization"]; hasAuthorization {
				h(w, r)
				return
			}
			sessionOnly.ServeHTTP(w, r)
		})}
	}

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})))

	mux.Handle("GET /api/auth/status", public(s.handleAuthStatus))
	mux.Handle("POST /api/auth/setup", public(s.handleSetup))
	mux.Handle("POST /api/auth/login", public(s.handleLogin))
	mux.Handle("POST /api/auth/logout", authed(s.handleLogout))
	mux.Handle("POST /api/auth/password", authed(s.handleChangePassword))

	mux.Handle("GET /api/bookmarks", authed(s.handleListBookmarks))
	mux.Handle("POST /api/bookmarks", tokenOK(s.handleCreateBookmark))
	mux.Handle("GET /api/bookmarks/lookup", tokenOK(s.handleLookupBookmark))
	mux.Handle("GET /api/cookie-scope", tokenOK(s.handleCookieScope))
	mux.Handle("GET /api/bookmarks/{id}", authed(s.handleGetBookmark))
	mux.Handle("PATCH /api/bookmarks/{id}", authed(s.handleUpdateBookmark))
	mux.Handle("DELETE /api/bookmarks/{id}", authed(s.handleDeleteBookmark))
	mux.Handle("GET /api/export", authed(s.handleExportBookmarks))
	mux.Handle("POST /api/import", authed(s.handleImportBookmarks))

	mux.Handle("POST /api/bookmarks/{id}/snapshots", tokenOK(s.handleCapture))
	mux.Handle("POST /api/bookmarks/{id}/uploads", tokenOK(s.handleUploadSnapshot))
	mux.Handle("GET /api/bookmarks/{id}/snapshots", authed(s.handleHistory))
	mux.Handle("GET /api/snapshots/{id}", authed(s.handleSnapshot))
	mux.Handle("DELETE /api/snapshots/{id}", authed(s.handleDeleteSnapshot))
	mux.Handle("GET /api/snapshots/{id}/text", authed(s.handleText))
	for _, name := range []string{snapshot.FilePage, snapshot.FileMHTML, snapshot.FileScreenshot, snapshot.FileThumb} {
		mux.Handle("GET /archive/{id}/"+name, archiveHeaders(noStore(s.requireAuth(func(w http.ResponseWriter, r *http.Request) { s.serveArchive(w, r, name) }))))
	}

	mux.Handle("GET /api/jobs", authed(s.handleListJobs))
	mux.Handle("POST /api/jobs/{id}/retry", authed(s.handleRetryJob))
	mux.Handle("GET /api/settings/browser", authed(s.handleBrowser))
	mux.Handle("POST /api/settings/browser/download", authed(s.handleBrowser))
	mux.Handle("GET /api/settings", authed(s.handleGetSettings))
	mux.Handle("PUT /api/settings", authed(s.handlePutSettings))
	mux.Handle("POST /api/settings/llm/test", authed(s.handleTestLLM))
	mux.Handle("POST /api/bookmarks/{id}/summaries", authed(s.handleGenerateSummary))

	mux.Handle("GET /api/tags", tokenOK(s.handleListTags))
	mux.Handle("PATCH /api/tags/{id}", authed(s.handleRenameTag))
	mux.Handle("DELETE /api/tags/{id}", authed(s.handleDeleteTag))

	mux.Handle("GET /api/tokens", authed(s.handleListAPITokens))
	mux.Handle("POST /api/tokens", authed(s.handleCreateAPIToken))
	mux.Handle("DELETE /api/tokens/{id}", authed(s.handleDeleteAPIToken))

	notFound := public(func(w http.ResponseWriter, r *http.Request) { writeAPINotFound(w) })
	mux.Handle("/api", notFound)
	mux.Handle("/api/", notFound)
	// 不能写成 "GET /"：它与 "/api/" 在方法和路径两个维度上互有宽窄，ServeMux 会判定冲突。
	// 方法限制由 SPA handler 自己处理。
	mux.Handle("/", withSecurityHeaders(newSPAHandler(ui)))

	// 会话和公开请求沿用跨源保护。带 Authorization 的请求只走令牌鉴权。
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusForbidden, "cross_origin", "跨源请求被拒绝")
	}))
	sessionRequests := cop.Handler(mux)
	tokenRequests := api(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.auth.AuthenticateAPIToken(r); err != nil {
			if errors.Is(err, auth.ErrUnauthenticated) {
				writeError(w, http.StatusUnauthorized, "unauthenticated", "插件令牌无效")
				return
			}
			s.internalError(w, r, err)
			return
		}
		h, pattern := mux.Handler(r)
		method, _, _ := strings.Cut(pattern, " ")
		// 只接受显式注册的方法。ServeMux 的隐式 HEAD 和路径重定向不属于白名单。
		if _, allowed := h.(tokenRoute); !allowed || method != r.Method {
			writeError(w, http.StatusForbidden, "token_not_allowed", "插件令牌不能访问此接口")
			return
		}
		mux.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, hasAuthorization := r.Header["Authorization"]; hasAuthorization {
			tokenRequests.ServeHTTP(w, r)
			return
		}
		sessionRequests.ServeHTTP(w, r)
	})
}

func writeAPINotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "接口不存在")
}

// withSecurityHeaders 给 SPA 和 API 响应加防点击劫持与 CSP 头。
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", appCSP)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// archiveHeaders 给 /archive/* 的所有响应加安全响应头，包括鉴权失败和找不到快照的错误响应。
func archiveHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", archiveCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// noStore 禁止缓存 API 响应，避免登录后的数据留在共享缓存里。
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type ctxKey int

const sessionKey ctxKey = iota

func sessionFrom(ctx context.Context) *auth.Session {
	s, _ := ctx.Value(sessionKey).(*auth.Session)
	return s
}

// requireAuth 要求有效会话，未登录返回 401。会话被滑动续期时重发 cookie。
func (s *server) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.auth.SessionFromRequest(r)
		if err != nil {
			if errors.Is(err, auth.ErrUnauthenticated) {
				writeError(w, http.StatusUnauthorized, "unauthenticated", "请先登录")
				return
			}
			s.internalError(w, r, err)
			return
		}
		s.reissueCookie(w, r, sess)
		next(w, r.WithContext(context.WithValue(r.Context(), sessionKey, sess)))
	})
}

func (s *server) reissueCookie(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !sess.Refreshed {
		return
	}
	if c, err := r.Cookie(auth.CookieName); err == nil {
		s.auth.SetSessionCookie(w, r, c.Value, sess.ExpiresAt)
	}
}

func (s *server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("请求处理失败", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
}

// writeStoreError 把 store 层的错误翻译成 HTTP 响应。
func (s *server) writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if ve, ok := errors.AsType[*store.ValidationError](err); ok {
		writeError(w, http.StatusBadRequest, "invalid_request", ve.Msg)
		return
	}
	if ue, ok := errors.AsType[*store.InvalidURLError](err); ok {
		writeError(w, http.StatusBadRequest, "invalid_url", ue.Reason)
		return
	}
	if de, ok := errors.AsType[*store.DuplicateError](err); ok {
		id := de.ExistingID
		writeJSON(w, http.StatusConflict, errorBody{Error: errorDetail{
			Code: "duplicate_url", Message: "该 URL 已有书签", ExistingID: &id,
		}})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "资源不存在")
		return
	}
	s.internalError(w, r, err)
}
