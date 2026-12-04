package httpapi

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/rehtt/amber-bookmarks/internal/auth"
)

type statusResp struct {
	SetupRequired bool   `json:"setup_required"`
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username,omitempty"`
}

func (s *server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	setup, err := s.auth.SetupRequired(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := statusResp{SetupRequired: setup}
	if !setup {
		sess, err := s.auth.SessionFromRequest(r)
		switch {
		case err == nil:
			name, err := s.auth.Username(r.Context())
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			resp.Authenticated, resp.Username = true, name
			s.reissueCookie(w, r, sess)
		case errors.Is(err, auth.ErrUnauthenticated):
		default:
			s.internalError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token    string `json:"token"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	iss, err := s.auth.Setup(r.Context(), req.Token, req.Username, req.Password, r.UserAgent())
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	s.auth.SetSessionCookie(w, r, iss.Token, iss.ExpiresAt)
	writeJSON(w, http.StatusOK, statusResp{Authenticated: true, Username: req.Username})
}

func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	iss, err := s.auth.Login(r.Context(), req.Username, req.Password, r.UserAgent())
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	s.auth.SetSessionCookie(w, r, iss.Token, iss.ExpiresAt)
	writeJSON(w, http.StatusOK, statusResp{Authenticated: true, Username: req.Username})
}

func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.Logout(r.Context(), sessionFrom(r.Context()).TokenHash); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.auth.ClearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	err := s.auth.ChangePassword(r.Context(), sessionFrom(r.Context()).TokenHash, req.CurrentPassword, req.NewPassword)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		// 已登录，所以不是 401。
		writeError(w, http.StatusForbidden, "invalid_credentials", "当前密码不正确")
		return
	}
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) writeAuthError(w http.ResponseWriter, r *http.Request, err error) {
	if rl, ok := errors.AsType[*auth.RateLimitedError](err); ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(rl.RetryAfter.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "rate_limited", rl.Error())
		return
	}
	if ve, ok := errors.AsType[*auth.ValidationError](err); ok {
		writeError(w, http.StatusBadRequest, "invalid_request", ve.Msg)
		return
	}
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, "invalid_credentials", err.Error())
	case errors.Is(err, auth.ErrInvalidSetupToken):
		writeError(w, http.StatusForbidden, "invalid_setup_token", err.Error())
	case errors.Is(err, auth.ErrAlreadySetup):
		writeError(w, http.StatusConflict, "already_setup", "管理员已设置，不能重复设置")
	case errors.Is(err, auth.ErrSetupRequired):
		writeError(w, http.StatusConflict, "setup_required", err.Error())
	default:
		s.internalError(w, r, err)
	}
}
