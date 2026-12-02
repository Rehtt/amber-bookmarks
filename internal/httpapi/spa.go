package httpapi

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// reservedPrefixes 下的路径永远不回退到 index.html。
var reservedPrefixes = []string{"/api", "/assets", "/archive"}

type spaHandler struct {
	ui fs.FS
}

func newSPAHandler(ui fs.FS) http.Handler {
	return &spaHandler{ui: ui}
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}

	urlPath := path.Clean("/" + r.URL.Path)

	if name := strings.TrimPrefix(urlPath, "/"); name != "" && h.serveFile(w, r, name, urlPath) {
		return
	}
	if isReserved(urlPath) || strings.Contains(path.Base(urlPath), ".") {
		// "/api%2fx" 这类编码路径不会匹配 mux 的 "/api/"，落到这里。API 路径仍然返回 JSON 404。
		if urlPath == "/api" || strings.HasPrefix(urlPath, "/api/") {
			writeAPINotFound(w)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !h.serveFile(w, r, "index.html", "/index.html") {
		http.NotFound(w, r)
	}
}

// serveFile 在 name 是普通文件时提供它并返回 true。目录视为不存在。
func (h *spaHandler) serveFile(w http.ResponseWriter, r *http.Request, name, urlPath string) bool {
	f, err := h.ui.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}

	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, "读取文件失败", http.StatusInternalServerError)
			return true
		}
		rs = bytes.NewReader(data)
	}

	if strings.HasPrefix(urlPath, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), rs)
	return true
}

func isReserved(p string) bool {
	for _, prefix := range reservedPrefixes {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}
