package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/store"
)

type sessionResponse struct {
	AccessToken string      `json:"access_token"`
	TokenType   string      `json:"token_type"`
	ExpiresIn   int         `json:"expires_in"`
	ExpiresAt   time.Time   `json:"expires_at"`
	User        *store.User `json:"user"`
	Scopes      []string    `json:"scopes"`
}

func (s *Server) writeSession(w http.ResponseWriter, status int, sess *auth.Session) {
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookie, Value: sess.RefreshToken, Path: "/api/v1/auth",
		Expires: sess.RefreshExpires, MaxAge: int(time.Until(sess.RefreshExpires).Seconds()),
		HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, status, sessionResponse{
		AccessToken: sess.AccessToken, TokenType: "Bearer",
		ExpiresIn: int(time.Until(sess.AccessExpires).Seconds()), ExpiresAt: sess.AccessExpires,
		User: sess.User, Scopes: auth.RoleScopes(sess.User.Role),
	})
}

func (s *Server) clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: refreshCookie, Value: "", Path: "/api/v1/auth", MaxAge: -1,
		HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteStrictMode})
}

func (s *Server) rateLimited(w http.ResponseWriter, r *http.Request, l *limiter) bool {
	ok, retry := l.allow(clientIP(r))
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		s.fail(w, r, http.StatusTooManyRequests, "too many attempts; try again later")
		return true
	}
	return false
}

// ── setup (first owner) ─────────────────────────────────────────────────────

func (s *Server) setupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.CountUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"needs_setup": n == 0})
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r, s.setupLimiter) {
		return
	}
	var req struct {
		SetupToken  string `json:"setup_token"`
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	n, err := s.Store.CountUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if n > 0 {
		s.fail(w, r, http.StatusConflict, "setup already completed")
		return
	}
	if !s.Setup.check(req.SetupToken) {
		s.fail(w, r, http.StatusForbidden, "invalid setup token (printed in the server log at startup)")
		return
	}
	u, msg := s.newUser(req.Email, req.Password, req.DisplayName, auth.RoleOwner)
	if msg != "" {
		s.fail(w, r, http.StatusUnprocessableEntity, msg)
		return
	}
	if err := s.Store.CreateUser(r.Context(), u); err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	s.Setup.clear()
	s.audit(r, "setup.complete", "user", u.ID, map[string]string{"email": u.Email})
	sess, err := s.Auth.Login(r.Context(), u.Email, req.Password, r.UserAgent(), clientIP(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.writeSession(w, http.StatusCreated, sess)
}

// newUser validates input and builds a user; msg is a client-facing validation error.
func (s *Server) newUser(email, password, displayName, role string) (*store.User, string) {
	email = auth.NormalizeEmail(email)
	if !validEmail(email) {
		return nil, "a valid email is required"
	}
	if err := auth.ValidatePassword(password); err != nil {
		return nil, err.Error()
	}
	if !auth.ValidRole(role) {
		return nil, "role must be one of owner, admin, operator, viewer"
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, "could not hash password"
	}
	now := store.NowMS()
	return &store.User{ID: ids.New(), Email: email, DisplayName: strings.TrimSpace(displayName), PasswordHash: hash,
		Role: role, CreatedAt: now, UpdatedAt: now}, ""
}

func validEmail(e string) bool {
	at := strings.LastIndex(e, "@")
	return len(e) <= 254 && at > 0 && at < len(e)-1 && !strings.ContainsAny(e, " \t\r\n")
}

// ── sessions ────────────────────────────────────────────────────────────────

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r, s.loginLimiter) {
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	sess, err := s.Auth.Login(r.Context(), req.Email, req.Password, r.UserAgent(), clientIP(r))
	if errors.Is(err, auth.ErrInvalidCredentials) {
		s.Log.Warn("login failed", "email", auth.NormalizeEmail(req.Email), "ip", clientIP(r))
		s.unauthorized(w, r, err.Error())
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.writeSession(w, http.StatusOK, sess)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "cross-origin request refused")
		return
	}
	c, err := r.Cookie(refreshCookie)
	if err != nil {
		s.unauthorized(w, r, "no session")
		return
	}
	sess, err := s.Auth.Refresh(r.Context(), c.Value, r.UserAgent(), clientIP(r))
	if errors.Is(err, auth.ErrInvalidToken) || errors.Is(err, auth.ErrTokenReuse) {
		s.clearRefreshCookie(w)
		s.unauthorized(w, r, err.Error())
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.writeSession(w, http.StatusOK, sess)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "cross-origin request refused")
		return
	}
	if c, err := r.Cookie(refreshCookie); err == nil {
		if err := s.Auth.Logout(r.Context(), c.Value); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	s.clearRefreshCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := auth.PrincipalFrom(r.Context())
	out := map[string]any{"kind": p.Kind, "id": p.ID, "name": p.Name, "scopes": p.ScopeList()}
	if p.Kind == "user" {
		u, err := s.Store.GetUser(r.Context(), p.ID)
		if err != nil {
			s.storeErr(w, r, err, "user")
			return
		}
		out["user"] = u
	} else {
		k, err := s.Store.GetAPIKey(r.Context(), p.ID)
		if err != nil {
			s.storeErr(w, r, err, "api key")
			return
		}
		out["api_key"] = k
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r, s.loginLimiter) {
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	p := auth.PrincipalFrom(r.Context())
	u, err := s.Store.GetUser(r.Context(), p.ID)
	if err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	if ok, _ := auth.VerifyPassword(req.CurrentPassword, u.PasswordHash); !ok {
		s.fail(w, r, http.StatusForbidden, "current password is incorrect")
		return
	}
	if err := auth.ValidatePassword(req.NewPassword); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if u.PasswordHash, err = auth.HashPassword(req.NewPassword); err != nil {
		s.internal(w, r, err)
		return
	}
	if err := s.Store.UpdateUser(r.Context(), u); err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	// Sign out every session, then hand this client a fresh one.
	if err := s.Store.RevokeUserRefreshTokens(r.Context(), u.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	s.audit(r, "user.password_change", "user", u.ID, nil)
	sess, err := s.Auth.Login(r.Context(), u.Email, req.NewPassword, r.UserAgent(), clientIP(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.writeSession(w, http.StatusOK, sess)
}

func (s *Server) wsTicket(w http.ResponseWriter, r *http.Request) {
	t, exp := s.Tickets.Issue(auth.PrincipalFrom(r.Context()))
	writeJSON(w, http.StatusCreated, map[string]any{"ticket": t, "expires_at": exp, "url": "/api/v1/ws?ticket=" + t})
}

func (s *Server) websocket(w http.ResponseWriter, r *http.Request) {
	p := auth.PrincipalFrom(r.Context())
	if p == nil {
		if t := r.URL.Query().Get("ticket"); t != "" {
			p, _ = s.Tickets.Redeem(t)
		}
	}
	if p == nil {
		s.unauthorized(w, r, "send a bearer token or a ticket from POST /api/v1/auth/ws-ticket")
		return
	}
	s.Hub.Serve(w, r, p)
}
