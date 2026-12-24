package auth

import (
	"context"
	"slices"
	"strings"
)

// Roles, most to least privileged.
const (
	RoleOwner    = "owner"
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleViewer   = "viewer"
)

func ValidRole(r string) bool {
	return r == RoleOwner || r == RoleAdmin || r == RoleOperator || r == RoleViewer
}

// Scope describes one permission an API key or role can hold.
type Scope struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Scopes is the full list. Media scopes are defined now so keys made today keep working as Steps 3–5 land.
var Scopes = []Scope{
	{"inputs:read", "List and inspect inputs and test sources"},
	{"inputs:write", "Create, change, delete inputs; rotate stream keys"},
	{"routes:read", "List and inspect routes"},
	{"routes:write", "Create, change, delete routes and audio maps"},
	{"outputs:read", "List and inspect outputs and embed players"},
	{"outputs:write", "Create, change, delete outputs and embed players"},
	{"profiles:read", "List transcode profiles"},
	{"profiles:write", "Create, change, delete transcode profiles and slates"},
	{"dvr:read", "Read DVR windows"},
	{"dvr:write", "Change DVR settings"},
	{"clips:write", "Create clips from the DVR buffer"},
	{"recordings:read", "List and download recordings and clips"},
	{"recordings:write", "Start, stop, schedule and delete recordings"},
	{"alerts:read", "List alert rules and channels"},
	{"alerts:write", "Create, change, delete alert rules and channels"},
	{"stats:read", "Read live stream statistics"},
	{"events:read", "Read the event log and subscribe to events"},
	{"storage:read", "List storage targets"},
	{"storage:write", "Create, change, delete and test storage targets"},
	{"audit:read", "Read the audit log"},
	{"system:read", "Read system info, capabilities and TLS status"},
	{"system:write", "Change system settings"},
	{"keys:admin", "Create and revoke API keys"},
	{"users:admin", "Manage dashboard users"},
}

func ValidScope(s string) bool {
	return slices.ContainsFunc(Scopes, func(x Scope) bool { return x.Name == s })
}

var operatorDenied = map[string]bool{
	"keys:admin": true, "users:admin": true, "system:write": true, "storage:write": true, "audit:read": true,
}

// RoleScopes returns the scopes a dashboard role grants.
func RoleScopes(role string) []string {
	out := []string{}
	for _, s := range Scopes {
		switch role {
		case RoleOwner, RoleAdmin:
			out = append(out, s.Name)
		case RoleOperator:
			if !operatorDenied[s.Name] {
				out = append(out, s.Name)
			}
		case RoleViewer:
			if strings.HasSuffix(s.Name, ":read") && s.Name != "audit:read" {
				out = append(out, s.Name)
			}
		}
	}
	return out
}

// Principal is whoever is making a request: a dashboard user or an API key.
type Principal struct {
	Kind      string // "user" | "api_key"
	ID        string // user id or api key id
	Name      string // email or key name
	Role      string // users only
	SessionID string // users only: refresh-token family
	scopes    map[string]bool
}

func newPrincipal(kind, id, name, role, sid string, scopes []string) *Principal {
	m := make(map[string]bool, len(scopes))
	for _, s := range scopes {
		m[s] = true
	}
	return &Principal{Kind: kind, ID: id, Name: name, Role: role, SessionID: sid, scopes: m}
}

func (p *Principal) Has(scope string) bool { return p != nil && p.scopes[scope] }

// ScopeList returns the principal's scopes in canonical order.
func (p *Principal) ScopeList() []string {
	out := []string{}
	for _, s := range Scopes {
		if p.scopes[s.Name] {
			out = append(out, s.Name)
		}
	}
	return out
}

type ctxKey struct{}

func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}
