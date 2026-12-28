package middleware

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/config"
	"github.com/saivedant169/AegisFlow/pkg/types"
)

type contextKey string

const TenantContextKey contextKey = "tenant"
const RoleContextKey contextKey = "role"
const PrincipalContextKey contextKey = "principal"

// GlobalScopeContextKey holds true if the caller's API key has scope "global".
const GlobalScopeContextKey contextKey = "global_scope"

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

// CallerFromContext returns the authenticated caller, or the zero Caller, which may
// access nothing, if there is none.
func CallerFromContext(ctx context.Context) authz.Caller {
	tenant := TenantFromContext(ctx)
	if tenant == nil {
		return authz.Caller{}
	}
	global, _ := ctx.Value(GlobalScopeContextKey).(bool)
	return authz.Caller{
		TenantID:  tenant.ID,
		Principal: PrincipalFromContext(ctx),
		Role:      RoleFromContext(ctx),
		Global:    global,
	}
}

func withMatch(ctx context.Context, match *config.TenantMatch) context.Context {
	ctx = context.WithValue(ctx, TenantContextKey, match.Tenant)
	ctx = context.WithValue(ctx, RoleContextKey, match.Role)
	ctx = context.WithValue(ctx, GlobalScopeContextKey, match.Global)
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

			apiKey, err := extractAPIKey(r)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				json.NewEncoder(w).Encode(types.NewErrorResponse(401, "authentication_error", err.Error()))
				return
			}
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
// If the credentials are missing, malformed or wrong, the request continues without
// context, that is as an anonymous caller. Use it only where every handler that needs
// a caller checks for one (RBAC and GlobalScope answer 403).
func SoftAuth(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			apiKey, err := extractAPIKey(r)
			if err != nil || apiKey == "" {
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
// one continue anonymously. Unlike SoftAuth it rejects invalid and malformed
// credentials, so a mistyped or revoked key never silently becomes an anonymous session.
func OptionalAuth(cfg *config.Config) func(http.Handler) http.Handler {
	auth := Auth(cfg)
	return func(next http.Handler) http.Handler {
		authenticated := auth(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if key, err := extractAPIKey(r); err == nil && key == "" {
				next.ServeHTTP(w, r)
				return
			}
			authenticated.ServeHTTP(w, r)
		})
	}
}

// Errors about credentials never contain any part of them.
var (
	errAuthorizationMalformed = errors.New("malformed Authorization header: expected Bearer <key>")
	errAuthorizationScheme    = errors.New("unsupported Authorization scheme: use Bearer <key> or the X-API-Key header")
	errCredentialsAmbiguous   = errors.New("the request carries more than one credential")
)

// bearerHeader matches RFC 9110 credentials: a scheme and, after spaces, one token
// without whitespace or control characters.
var bearerHeader = regexp.MustCompile(`^([!#$%&'*+.^_\x60|~0-9A-Za-z-]+)(?: +([\x21-\x7e]+))?$`)

// ParseBearer returns the token of an Authorization header value. The scheme is
// compared without regard to case, as RFC 9110 section 11.1 requires.
func ParseBearer(header string) (string, error) {
	m := bearerHeader.FindStringSubmatch(strings.Trim(header, " \t"))
	switch {
	case m == nil:
		return "", errAuthorizationMalformed
	case !strings.EqualFold(m[1], "Bearer"):
		return "", errAuthorizationScheme
	case m[2] == "":
		return "", errAuthorizationMalformed
	default:
		return m[2], nil
	}
}

// extractAPIKey returns the presented key, or "" if there is none. Credentials that
// are present but unusable are an error, so that they are not mistaken for absent ones.
//
// An X-API-Key may come with an Authorization header of another scheme, which is then
// meant for a proxy in between. Two different keys are ambiguous and refused.
func extractAPIKey(r *http.Request) (string, error) {
	keys, auths := r.Header.Values("X-API-Key"), r.Header.Values("Authorization")
	if len(keys) > 1 || len(auths) > 1 {
		return "", errCredentialsAmbiguous
	}
	key := r.Header.Get("X-API-Key")
	if len(auths) == 0 {
		return key, nil
	}
	token, err := ParseBearer(auths[0])
	switch {
	case key != "" && errors.Is(err, errAuthorizationScheme):
		return key, nil
	case err != nil:
		return "", err
	case key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(token)) != 1:
		return "", errCredentialsAmbiguous
	default:
		return token, nil
	}
}
