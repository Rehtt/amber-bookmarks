package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/rehtt/amber-bookmarks/internal/store"
)

const apiTokenPrefix = "bmk_"

// CreateAPIToken 为当前会话签发插件令牌，明文只在签发时返回。
func (s *Service) CreateAPIToken(ctx context.Context, name, sessionHash string) (store.APIToken, string, error) {
	random, err := randomToken()
	if err != nil {
		return store.APIToken{}, "", err
	}
	token := apiTokenPrefix + random
	item, err := s.st.CreateAPIToken(ctx, name, hashToken(token), sessionHash)
	if errors.Is(err, store.ErrNotFound) {
		return store.APIToken{}, "", ErrUnauthenticated
	}
	if err != nil {
		return store.APIToken{}, "", err
	}
	return item, token, nil
}

// AuthenticateAPIToken 校验请求中的 Bearer 令牌并记录最近使用时间。
func (s *Service) AuthenticateAPIToken(r *http.Request) error {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ErrUnauthenticated
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ErrUnauthenticated
	}
	token = strings.TrimLeft(token, " ")
	encoded, ok := strings.CutPrefix(token, apiTokenPrefix)
	if !ok || len(encoded) != base64.RawURLEncoding.EncodedLen(32) {
		return ErrUnauthenticated
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(encoded); err != nil {
		return ErrUnauthenticated
	}
	err := s.st.UseAPIToken(r.Context(), hashToken(token), s.now().Unix())
	if errors.Is(err, store.ErrNotFound) {
		return ErrUnauthenticated
	}
	return err
}
