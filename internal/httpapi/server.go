// Package httpapi 提供路由、JSON 工具和前端静态资源服务。
package httpapi

import (
	"io/fs"
	"net/http"
)

// Deps 是 handler 依赖的组件，后续阶段在这里加入 store、auth 等。
type Deps struct{}

const appCSP = "default-src 'self'; img-src 'self' data:; frame-src 'self'; " +
	"object-src 'none'; base-uri 'self'; frame-ancestors 'none'"

// New 返回完整的 HTTP handler。ui 是前端构建产物的根文件系统。
func New(deps Deps, ui fs.FS) http.Handler {
	_ = deps

	// 安全头按路由挂载，不按请求路径的前缀豁免。
	// 按前缀判断不可靠：r.URL.Path 是解码后的路径，而 ServeMux 按转义路径路由，
	// "/archive/..%2fbookmarks/1" 会被中间件当成存档路径，却由 SPA handler 返回 index.html，
	// 结果是应用页没有 X-Frame-Options 和 CSP。
	// 阶段 2 的 /archive/ 路由单独注册，不经过 withSecurityHeaders，由它自己设置响应头。
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})))
	apiNotFound := withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAPINotFound(w)
	}))
	mux.Handle("/api", apiNotFound)
	mux.Handle("/api/", apiNotFound)
	// 不能写成 "GET /"：它与 "/api/" 在方法和路径两个维度上互有宽窄，ServeMux 会判定冲突。
	// 方法限制由 SPA handler 自己处理。
	mux.Handle("/", withSecurityHeaders(newSPAHandler(ui)))

	return mux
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
