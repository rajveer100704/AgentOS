// Package authz holds the one rule that decides whose data a caller may see.
// Services take a Caller instead of a bare tenant string or role, so that a new
// endpoint cannot forget the tenant check.
package authz

// Caller is an authenticated principal and the data it may reach. The zero value
// is an anonymous caller, which may reach nothing.
type Caller struct {
	TenantID  string
	Principal string // empty if the API key is not bound to a principal
	Role      string
	// Global is granted only by an API key configured with scope "global". No
	// role implies it: an admin administers its own tenant.
	Global bool
}

// Authenticated reports whether the caller presented a valid API key.
func (c Caller) Authenticated() bool { return c.TenantID != "" }

// CanAccess reports whether the caller may see data owned by tenantID. Data that
// belongs to no tenant is visible only with global scope.
func (c Caller) CanAccess(tenantID string) bool {
	if !c.Authenticated() {
		return false
	}
	return c.Global || (tenantID != "" && tenantID == c.TenantID)
}
