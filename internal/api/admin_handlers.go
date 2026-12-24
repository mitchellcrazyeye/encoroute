package api

import (
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/store"
)

// ── scopes, system ──────────────────────────────────────────────────────────

func (s *Server) listScopes(w http.ResponseWriter, r *http.Request) {
	roles := map[string][]string{}
	for _, role := range []string{auth.RoleOwner, auth.RoleAdmin, auth.RoleOperator, auth.RoleViewer} {
		roles[role] = auth.RoleScopes(role)
	}
	writeJSON(w, http.StatusOK, map[string]any{"scopes": auth.Scopes, "roles": roles})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DB.PingContext(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy", "database": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
}

func (s *Server) systemInfo(w http.ResponseWriter, r *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        s.Version,
		"go":             runtime.Version(),
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"cpus":           runtime.NumCPU(),
		"started_at":     s.StartedAt,
		"uptime_s":       int64(time.Since(s.StartedAt).Seconds()),
		"goroutines":     runtime.NumGoroutine(),
		"heap_bytes":     mem.HeapAlloc,
		"ws_clients":     s.Hub.Clients(),
		"events_dropped": s.Bus.Dropped(),
	})
}

func (s *Server) systemTLS(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.TLS.Status())
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ListAudit(r.Context(), page(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := List[*store.AuditEntry]{Data: items}
	if n := len(items); n > 0 && n == pageLimit(r) {
		out.NextCursor = items[n-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ListEvents(r.Context(), r.URL.Query().Get("type"), page(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := List[*store.Event]{Data: items}
	if n := len(items); n > 0 && n == pageLimit(r) {
		out.NextCursor = items[n-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

func pageLimit(r *http.Request) int {
	p := page(r)
	switch {
	case p.Limit <= 0:
		return 50
	case p.Limit > 200:
		return 200
	}
	return p.Limit
}

// ── users ───────────────────────────────────────────────────────────────────

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.Store.ListUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.User]{Data: users})
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
	u, err := s.Store.GetUser(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// canManageRole: only owners may create, change or remove owners and admins.
func canManageRole(p *auth.Principal, role string) bool {
	if role == auth.RoleOwner || role == auth.RoleAdmin {
		return p.Kind == "user" && p.Role == auth.RoleOwner
	}
	return true
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	if !canManageRole(auth.PrincipalFrom(r.Context()), req.Role) {
		s.fail(w, r, http.StatusForbidden, "only an owner can create owners or admins")
		return
	}
	u, msg := s.newUser(req.Email, req.Password, req.DisplayName, req.Role)
	if msg != "" {
		s.fail(w, r, http.StatusUnprocessableEntity, msg)
		return
	}
	if err := s.Store.CreateUser(r.Context(), u); err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	s.audit(r, "user.create", "user", u.ID, map[string]string{"email": u.Email, "role": u.Role})
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       *string `json:"email"`
		DisplayName *string `json:"display_name"`
		Role        *string `json:"role"`
		Disabled    *bool   `json:"disabled"`
		Password    *string `json:"password"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	ctx := r.Context()
	p := auth.PrincipalFrom(ctx)
	u, err := s.Store.GetUser(ctx, chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	if !canManageRole(p, u.Role) || (req.Role != nil && !canManageRole(p, *req.Role)) {
		s.fail(w, r, http.StatusForbidden, "only an owner can change owners or admins")
		return
	}
	wasActiveOwner := u.Role == auth.RoleOwner && !u.Disabled
	changes := map[string]any{}
	if req.Email != nil {
		e := auth.NormalizeEmail(*req.Email)
		if !validEmail(e) {
			s.fail(w, r, http.StatusUnprocessableEntity, "a valid email is required")
			return
		}
		u.Email, changes["email"] = e, e
	}
	if req.DisplayName != nil {
		u.DisplayName, changes["display_name"] = strings.TrimSpace(*req.DisplayName), *req.DisplayName
	}
	if req.Role != nil {
		if !auth.ValidRole(*req.Role) {
			s.fail(w, r, http.StatusUnprocessableEntity, "role must be one of owner, admin, operator, viewer")
			return
		}
		u.Role, changes["role"] = *req.Role, *req.Role
	}
	if req.Disabled != nil {
		if *req.Disabled && p.Kind == "user" && p.ID == u.ID {
			s.fail(w, r, http.StatusUnprocessableEntity, "you cannot disable your own account")
			return
		}
		u.Disabled, changes["disabled"] = *req.Disabled, *req.Disabled
	}
	if req.Password != nil {
		if err := auth.ValidatePassword(*req.Password); err != nil {
			s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if u.PasswordHash, err = auth.HashPassword(*req.Password); err != nil {
			s.internal(w, r, err)
			return
		}
		changes["password"] = "changed"
	}
	if wasActiveOwner && (u.Role != auth.RoleOwner || u.Disabled) {
		if n, err := s.Store.CountActiveOwners(ctx); err != nil || n <= 1 {
			s.fail(w, r, http.StatusConflict, "cannot demote or disable the last owner")
			return
		}
	}
	if err := s.Store.UpdateUser(ctx, u); err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	if u.Disabled || req.Password != nil || req.Role != nil {
		if err := s.Store.RevokeUserRefreshTokens(ctx, u.ID); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	s.audit(r, "user.update", "user", u.ID, changes)
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := auth.PrincipalFrom(ctx)
	u, err := s.Store.GetUser(ctx, chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	if p.Kind == "user" && p.ID == u.ID {
		s.fail(w, r, http.StatusUnprocessableEntity, "you cannot delete your own account")
		return
	}
	if !canManageRole(p, u.Role) {
		s.fail(w, r, http.StatusForbidden, "only an owner can delete owners or admins")
		return
	}
	if u.Role == auth.RoleOwner && !u.Disabled {
		if n, err := s.Store.CountActiveOwners(ctx); err != nil || n <= 1 {
			s.fail(w, r, http.StatusConflict, "cannot delete the last owner")
			return
		}
	}
	if err := s.Store.DeleteUser(ctx, u.ID); err != nil {
		s.storeErr(w, r, err, "user")
		return
	}
	s.audit(r, "user.delete", "user", u.ID, map[string]string{"email": u.Email})
	w.WriteHeader(http.StatusNoContent)
}

// ── API keys ────────────────────────────────────────────────────────────────

func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.Store.ListAPIKeys(r.Context(), r.URL.Query().Get("include_revoked") == "true")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.APIKey]{Data: keys})
}

func (s *Server) getAPIKey(w http.ResponseWriter, r *http.Request) {
	k, err := s.Store.GetAPIKey(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "api key")
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		Environment   string   `json:"environment"`
		ExpiresInDays int      `json:"expires_in_days"`
		AllowedCIDRs  []string `json:"allowed_cidrs"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	p := auth.PrincipalFrom(r.Context())
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		s.fail(w, r, http.StatusUnprocessableEntity, "name is required (max 100 characters)")
		return
	}
	if req.Environment == "" {
		req.Environment = "live"
	}
	if req.Environment != "live" && req.Environment != "test" {
		s.fail(w, r, http.StatusUnprocessableEntity, "environment must be live or test")
		return
	}
	if len(req.Scopes) == 0 {
		s.fail(w, r, http.StatusUnprocessableEntity, "at least one scope is required")
		return
	}
	scopes := []string{}
	for _, sc := range req.Scopes {
		if !auth.ValidScope(sc) {
			s.fail(w, r, http.StatusUnprocessableEntity, "unknown scope "+sc)
			return
		}
		if !p.Has(sc) {
			s.fail(w, r, http.StatusForbidden, "you cannot grant a scope you do not hold: "+sc)
			return
		}
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	for i, c := range req.AllowedCIDRs {
		pfx, err := netip.ParsePrefix(strings.TrimSpace(c))
		if err != nil {
			addr, aerr := netip.ParseAddr(strings.TrimSpace(c))
			if aerr != nil {
				s.fail(w, r, http.StatusUnprocessableEntity, "invalid CIDR "+c)
				return
			}
			pfx = netip.PrefixFrom(addr, addr.BitLen())
		}
		req.AllowedCIDRs[i] = pfx.Masked().String()
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		s.fail(w, r, http.StatusUnprocessableEntity, "expires_in_days must be between 0 (never) and 3650")
		return
	}

	full, prefix := auth.GenerateAPIKey(req.Environment)
	now := store.NowMS()
	k := &store.APIKey{ID: ids.New(), Name: req.Name, Environment: req.Environment, Prefix: prefix,
		KeyHash: auth.HashAPIKey(full), Scopes: scopes, AllowedCIDRs: req.AllowedCIDRs, CreatedAt: now}
	if k.AllowedCIDRs == nil {
		k.AllowedCIDRs = []string{}
	}
	if p.Kind == "user" {
		k.CreatedBy = &p.ID
	}
	if req.ExpiresInDays > 0 {
		exp := now + int64(req.ExpiresInDays)*24*3600*1000
		k.ExpiresAt = &exp
	}
	if err := s.Store.CreateAPIKey(r.Context(), k); err != nil {
		s.storeErr(w, r, err, "api key")
		return
	}
	s.audit(r, "api_key.create", "api_key", k.ID, map[string]any{"name": k.Name, "scopes": k.Scopes, "prefix": k.Prefix})
	writeJSON(w, http.StatusCreated, map[string]any{
		"api_key": k,
		"key":     full,
		"notice":  "Store this key now. It is shown only once and cannot be recovered.",
	})
}

func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.RevokeAPIKey(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "active api key")
		return
	}
	s.audit(r, "api_key.revoke", "api_key", id, nil)
	w.WriteHeader(http.StatusNoContent)
}
