package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/saivedant169/AegisFlow/internal/config"
	"github.com/saivedant169/AegisFlow/pkg/types"
)

type contextKey string

const TenantContextKey contextKey = "tenant"
const RoleContextKey contextKey = "role"
const PrincipalContextKey contextKey = "principal"

func TenantFromContext(ctx context.Context) *config.TenantConfig {
	t, _ := ctx.Value(TenantContextKey).(*config.TenantConfig)
	return t
}

func RoleFromContext(ctx context.Context) string {
	role, _ := ctx.Value(RoleContextKey).(string)
	return role
}

// PrincipalFromContext returns the principal bound to the caller's API key, or ""
// if the caller is anonymous or its key names no principal.
func PrincipalFromContext(ctx context.Context) string {
	principal, _ := ctx.Value(PrincipalContextKey).(string)
	return principal
}

func withMatch(ctx context.Context, match *config.TenantMatch) context.Context {
	ctx = context.WithValue(ctx, TenantContextKey, match.Tenant)
	ctx = context.WithValue(ctx, RoleContextKey, match.Role)
	return context.WithValue(ctx, PrincipalContextKey, match.Principal)
}

func Auth(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip auth for health checks
			if r.URL.Path == "/health" {
				next.ServeHTTP(w, r)
				return
			}

			apiKey := extractAPIKey(r)
			if apiKey == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				json.NewEncoder(w).Encode(types.NewErrorResponse(401, "authentication_error", "missing API key — use X-API-Key header or Authorization: Bearer <key>"))
				return
			}

			match := cfg.FindTenantByAPIKey(apiKey)
			if match == nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				json.NewEncoder(w).Encode(types.NewErrorResponse(401, "authentication_error", "invalid API key"))
				return
			}

			next.ServeHTTP(w, r.WithContext(withMatch(r.Context(), match)))
		})
	}
}

// SoftAuth is like Auth but doesn't reject missing API keys.
// If a key is present and valid, it sets tenant+role in context.
// If no key is present, the request continues without context (RBAC will handle the 403).
func SoftAuth(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			apiKey := extractAPIKey(r)
			if apiKey == "" {
				next.ServeHTTP(w, r)
				return
			}

			match := cfg.FindTenantByAPIKey(apiKey)
			if match == nil {
				// Invalid key — still proceed but without context
				next.ServeHTTP(w, r)
				return
			}

			next.ServeHTTP(w, r.WithContext(withMatch(r.Context(), match)))
		})
	}
}

// OptionalAuth identifies callers that send an API key and lets callers without
// one continue anonymously. Unlike SoftAuth it rejects an invalid key, so a
// mistyped or revoked key never silently becomes an anonymous session.
func OptionalAuth(cfg *config.Config) func(http.Handler) http.Handler {
	auth := Auth(cfg)
	return func(next http.Handler) http.Handler {
		authenticated := auth(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if extractAPIKey(r) == "" {
				next.ServeHTTP(w, r)
				return
			}
			authenticated.ServeHTTP(w, r)
		})
	}
}

func extractAPIKey(r *http.Request) string {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return key
	}

	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimPrefix(auth, "Bearer ")
	}

	return ""
}
