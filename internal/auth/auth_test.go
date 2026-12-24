package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPasswordHashVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected PHC string %q", h)
	}
	if ok, err := VerifyPassword("correct horse battery", h); err != nil || !ok {
		t.Fatalf("verify correct: ok=%v err=%v", ok, err)
	}
	if ok, _ := VerifyPassword("wrong password!!", h); ok {
		t.Fatal("wrong password verified")
	}
	if _, err := VerifyPassword("x", "$bcrypt$nope"); err == nil {
		t.Fatal("expected error for foreign hash")
	}
}

func TestValidatePassword(t *testing.T) {
	if ValidatePassword("short") == nil {
		t.Fatal("short password accepted")
	}
	if ValidatePassword(strings.Repeat("a", 257)) == nil {
		t.Fatal("overlong password accepted")
	}
	if err := ValidatePassword("long enough pw"); err != nil {
		t.Fatal(err)
	}
}

func TestAPIKeyFormat(t *testing.T) {
	full, prefix := GenerateAPIKey("live")
	if !strings.HasPrefix(full, "enc_live_"+prefix+"_") {
		t.Fatalf("bad key %q", full)
	}
	env, p, ok := ParseAPIKey(full)
	if !ok || env != "live" || p != prefix {
		t.Fatalf("parse: %v %q %q", ok, env, p)
	}
	for _, bad := range []string{"", "enc_live_x_y", "enc_prod_" + prefix + "_" + strings.Repeat("a", 43),
		full + "x", strings.Replace(full, "enc_", "abc_", 1), full[:len(full)-1] + "!"} {
		if _, _, ok := ParseAPIKey(bad); ok {
			t.Errorf("accepted malformed key %q", bad)
		}
	}
	other, _ := GenerateAPIKey("live")
	if string(HashAPIKey(full)) == string(HashAPIKey(other)) {
		t.Fatal("hash collision")
	}
}

func TestRandomBase62Distribution(t *testing.T) {
	seen := map[byte]bool{}
	for _, c := range []byte(RandomBase62(5000)) {
		seen[c] = true
	}
	if len(seen) != 62 {
		t.Fatalf("expected all 62 symbols, saw %d", len(seen))
	}
}

func TestJWT(t *testing.T) {
	seed := make([]byte, 32)
	iss := NewIssuer(seed, time.Minute)
	tok, exp, err := iss.Issue("user1", RoleAdmin, "fam1")
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) <= 0 {
		t.Fatal("expiry in the past")
	}
	c, err := iss.Parse(tok)
	if err != nil || c.Subject != "user1" || c.SID != "fam1" || c.Role != RoleAdmin {
		t.Fatalf("parse: %+v %v", c, err)
	}
	other := make([]byte, 32)
	other[0] = 1
	if _, err := NewIssuer(other, time.Minute).Parse(tok); err == nil {
		t.Fatal("token verified with the wrong key")
	}
	expired := NewIssuer(seed, -time.Minute)
	old, _, _ := expired.Issue("user1", RoleAdmin, "fam1")
	if _, err := iss.Parse(old); err == nil {
		t.Fatal("expired token accepted")
	}
	// alg=none must be rejected
	parts := strings.Split(tok, ".")
	if _, err := iss.Parse("eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0." + parts[1] + "."); err == nil {
		t.Fatal("alg=none accepted")
	}
}

func TestRoleScopes(t *testing.T) {
	has := func(role, scope string) bool {
		for _, s := range RoleScopes(role) {
			if s == scope {
				return true
			}
		}
		return false
	}
	if len(RoleScopes(RoleOwner)) != len(Scopes) {
		t.Fatal("owner should hold every scope")
	}
	if has(RoleOperator, "keys:admin") || has(RoleOperator, "users:admin") || !has(RoleOperator, "inputs:write") {
		t.Fatal("operator scopes wrong")
	}
	if has(RoleViewer, "inputs:write") || has(RoleViewer, "audit:read") || !has(RoleViewer, "stats:read") {
		t.Fatal("viewer scopes wrong")
	}
	if len(RoleScopes("nobody")) != 0 {
		t.Fatal("unknown role has scopes")
	}
}

func TestTickets(t *testing.T) {
	ts := NewTickets()
	p := newPrincipal("user", "u1", "a@b.c", RoleViewer, "f", RoleScopes(RoleViewer))
	tk, _ := ts.Issue(p)
	if got, ok := ts.Redeem(tk); !ok || got != p {
		t.Fatal("redeem failed")
	}
	if _, ok := ts.Redeem(tk); ok {
		t.Fatal("ticket redeemed twice")
	}
}
