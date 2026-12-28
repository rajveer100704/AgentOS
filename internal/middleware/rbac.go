package middleware

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/saivedant169/AegisFlow/pkg/types"
)

var roleHierarchy = map[string]int{
	"viewer":   1,
	"operator": 2,
	"admin":    3,
}

// HasRole reports whether the caller's role is at or above requiredRole.
func HasRole(ctx context.Context, requiredRole string) bool {
	required, known := roleHierarchy[requiredRole]
	return known && roleHierarchy[RoleFromContext(ctx)] >= required
}

// RBAC returns middleware that requires the caller's role to be at or above requiredRole.
// Role hierarchy: admin > operator > viewer.
func RBAC(requiredRole string) func(http.Handler) http.Handler {
	requiredLevel := roleHierarchy[requiredRole]
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role := RoleFromContext(r.Context())
			if role == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(types.NewErrorResponse(403, "forbidden", "authentication required"))
				return
			}

			userLevel := roleHierarchy[role]
			if userLevel < requiredLevel {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(types.NewErrorResponse(403, "forbidden", "insufficient permissions — requires "+requiredRole+" role"))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// GlobalScope returns middleware that admits only callers whose API key has scope
// "global". It guards data that cannot be attributed to a tenant. Combine it with RBAC,
// because a scope is not a role.
func GlobalScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if caller := CallerFromContext(r.Context()); !caller.Authenticated() || !caller.Global {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(types.NewErrorResponse(403, "forbidden", "this data covers all tenants and needs an API key with scope global"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
