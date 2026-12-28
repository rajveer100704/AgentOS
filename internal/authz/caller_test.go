package authz

import "testing"

func TestCanAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller Caller
		tenant string
		want   bool
	}{
		{"anonymous", Caller{}, "a", false},
		{"anonymous and unowned data", Caller{}, "", false},
		{"global flag without authentication", Caller{Global: true}, "a", false},
		{"own tenant", Caller{TenantID: "a"}, "a", true},
		{"admin role is not global", Caller{TenantID: "a", Role: "admin"}, "b", false},
		{"unowned data", Caller{TenantID: "a", Role: "admin"}, "", false},
		{"global", Caller{TenantID: "a", Global: true}, "b", true},
		{"global and unowned data", Caller{TenantID: "a", Global: true}, "", true},
	} {
		if got := tc.caller.CanAccess(tc.tenant); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
