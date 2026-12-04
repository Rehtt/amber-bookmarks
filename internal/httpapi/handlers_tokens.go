package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/rehtt/amber-bookmarks/internal/auth"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

func (s *server) handleListAPITokens(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAPITokens(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *server) handleCreateAPIToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		writeError(w, http.StatusBadRequest, "invalid_request", "令牌名称须为 1 到 64 个字符")
		return
	}
	item, token, err := s.auth.CreateAPIToken(r.Context(), name, sessionFrom(r.Context()).TokenHash)
	if errors.Is(err, auth.ErrUnauthenticated) {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "请先登录")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		store.APIToken
		Token string `json:"token"`
	}{APIToken: item, Token: token})
}

func (s *server) handleDeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	id, ok := resourceID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteAPIToken(r.Context(), id); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
