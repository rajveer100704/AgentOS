package budget

import "github.com/saivedant169/AegisFlow/internal/authz"

// AdminAdapter wraps a *Manager so it satisfies the admin.BudgetProvider
// interface without creating an import cycle.
type AdminAdapter struct {
	manager *Manager
	scopes  []SpendScope
}

// NewAdminAdapter creates an AdminAdapter that bridges the budget Manager to the
// admin server's BudgetProvider interface.
func NewAdminAdapter(m *Manager, scopes []SpendScope) *AdminAdapter {
	return &AdminAdapter{manager: m, scopes: scopes}
}

// AllStatuses returns the current spend status for the scopes the caller may see.
func (a *AdminAdapter) AllStatuses(caller authz.Caller) interface{} {
	visible := make(map[string]bool)
	for _, s := range a.scopes {
		visible[s.Scope+" "+s.ScopeID] = caller.CanAccess(s.TenantID)
	}
	statuses := []SpendStatus{}
	for _, status := range a.manager.AllStatuses() {
		if visible[status.Scope+" "+status.ScopeID] {
			statuses = append(statuses, status)
		}
	}
	return statuses
}

// ForecastAll returns a forecast for the scopes the caller may see.
func (a *AdminAdapter) ForecastAll(caller authz.Caller) interface{} {
	forecasts := []Forecast{}
	for _, s := range a.scopes {
		if !caller.CanAccess(s.TenantID) {
			continue
		}
		forecasts = append(forecasts, a.manager.Forecast(s.ScopeID, s.Limit))
	}
	return forecasts
}
