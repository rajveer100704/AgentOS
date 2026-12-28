package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/config"
)

// Invariant: the Bearer scheme is recognized in any case, and credentials that are
// present but unusable are refused, never treated as absent.

func TestAuthorizationHeader(t *testing.T) {
	cfg := testConfig()
	cfg.Tenants[0].APIKeys = append(cfg.Tenants[0].APIKeys, config.APIKeyEntry{Key: "Valid-Key", Role: "viewer"})
	for _, tc := range []struct {
		name    string
		headers [][2]string
		ok      bool
	}{
		{"Bearer", [][2]string{{"Authorization", "Bearer valid-key"}}, true},
		{"bearer", [][2]string{{"Authorization", "bearer valid-key"}}, true},
		{"BEARER", [][2]string{{"Authorization", "BEARER valid-key"}}, true},
		{"mixed case", [][2]string{{"Authorization", "bEaReR valid-key"}}, true},
		{"several spaces", [][2]string{{"Authorization", "Bearer   valid-key"}}, true},
		{"same key twice", [][2]string{{"Authorization", "bearer valid-key"}, {"X-API-Key", "valid-key"}}, true},
		{"API key behind a proxy with Basic", [][2]string{{"Authorization", "Basic dTpw"}, {"X-API-Key", "valid-key"}}, true},

		{"the token keeps its case", [][2]string{{"Authorization", "Bearer VALID-KEY"}}, false},
		{"wrong token", [][2]string{{"Authorization", "bearer wrong-key"}}, false},
		{"no token", [][2]string{{"Authorization", "Bearer"}}, false},
		{"empty token", [][2]string{{"Authorization", "Bearer "}}, false},
		{"empty header", [][2]string{{"Authorization", ""}}, false},
		{"two tokens", [][2]string{{"Authorization", "Bearer valid-key valid-key"}}, false},
		{"list", [][2]string{{"Authorization", "Bearer valid-key, Bearer other"}}, false},
		{"tab as separator", [][2]string{{"Authorization", "Bearer\tvalid-key"}}, false},
		{"no separator", [][2]string{{"Authorization", "Bearervalid-key"}}, false},
		{"colon", [][2]string{{"Authorization", "Bearer: valid-key"}}, false},
		{"bare token", [][2]string{{"Authorization", "valid-key"}}, false},
		{"Basic", [][2]string{{"Authorization", "Basic dmFsaWQta2V5"}}, false},
		{"Token scheme", [][2]string{{"Authorization", "Token valid-key"}}, false},
		{"two Authorization headers", [][2]string{{"Authorization", "Bearer valid-key"}, {"Authorization", "Bearer wrong"}}, false},
		{"two X-API-Key headers", [][2]string{{"X-API-Key", "valid-key"}, {"X-API-Key", "wrong"}}, false},
		{"different keys", [][2]string{{"Authorization", "Bearer Valid-Key"}, {"X-API-Key", "valid-key"}}, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		for _, h := range tc.headers {
			req.Header.Add(h[0], h[1])
		}
		// Auth and OptionalAuth must agree: whoever presents something is either
		// authenticated or refused.
		for name, mw := range map[string]func(http.Handler) http.Handler{"Auth": Auth(cfg), "OptionalAuth": OptionalAuth(cfg)} {
			var caller authz.Caller
			w := httptest.NewRecorder()
			mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { caller = CallerFromContext(r.Context()) })).ServeHTTP(w, req)
			if tc.ok && (w.Code != http.StatusOK || caller.TenantID != "t1") {
				t.Errorf("%s, %s: got %d as %+v", name, tc.name, w.Code, caller)
			}
			if !tc.ok && w.Code != http.StatusUnauthorized {
				t.Errorf("%s, %s: want 401, got %d as %+v", name, tc.name, w.Code, caller)
			}
			for _, secret := range []string{"valid-key", "wrong", "dTpw", "dmFsaWQta2V5"} {
				if strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(secret)) {
					t.Errorf("%s, %s: the response repeats the credentials: %s", name, tc.name, w.Body)
				}
			}
		}
		// SoftAuth lets the request through, but only as nobody.
		var caller authz.Caller
		SoftAuth(cfg)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { caller = CallerFromContext(r.Context()) })).ServeHTTP(httptest.NewRecorder(), req)
		if caller.Authenticated() != tc.ok {
			t.Errorf("SoftAuth, %s: caller %+v", tc.name, caller)
		}
	}
}

func TestGlobalScopeIsNotImpliedByARole(t *testing.T) {
	cfg := &config.Config{Tenants: []config.TenantConfig{{ID: "t", APIKeys: []config.APIKeyEntry{
		{Key: "admin", Role: "admin"}, {Key: "global", Role: "viewer", Scope: config.ScopeGlobal}, {Key: "odd", Role: "admin", Scope: "GLOBAL"}}}}}
	for key, want := range map[string]int{"": 403, "admin": 403, "odd": 403, "global": 200} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-API-Key", key)
		w := httptest.NewRecorder()
		SoftAuth(cfg)(GlobalScope(okHandler())).ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("key %q: want %d, got %d", key, want, w.Code)
		}
	}
}
