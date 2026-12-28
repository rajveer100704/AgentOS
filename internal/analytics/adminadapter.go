package analytics

import (
	"strings"

	"github.com/saivedant169/AegisFlow/internal/authz"
)

// AdminAdapter wraps a Collector and AlertManager to satisfy the
// admin.AnalyticsProvider interface without creating an import cycle.
type AdminAdapter struct {
	collector    *Collector
	alertManager *AlertManager
}

func NewAdminAdapter(c *Collector, am *AlertManager) *AdminAdapter {
	return &AdminAdapter{collector: c, alertManager: am}
}

// canSee applies the caller's scope to a dimension. Only "tenant:<id>" belongs to a
// tenant. The other dimensions add up all tenants and need global scope.
func canSee(caller authz.Caller, dimension string) bool {
	tenant, ok := strings.CutPrefix(dimension, "tenant:")
	if !ok {
		tenant = ""
	}
	return caller.CanAccess(tenant)
}

func (a *AdminAdapter) RealtimeSummary(caller authz.Caller) map[string]interface{} {
	raw := a.collector.RealtimeSummary()
	result := make(map[string]interface{})
	for k, v := range raw {
		if canSee(caller, k) {
			result[k] = v
		}
	}
	return result
}

func (a *AdminAdapter) RecentAlerts(caller authz.Caller, limit int) interface{} {
	result := []*Alert{}
	for _, alert := range a.alertManager.RecentAlerts(0) {
		if len(result) == limit {
			break
		}
		if canSee(caller, alert.Dimension) {
			result = append(result, alert)
		}
	}
	return result
}

func (a *AdminAdapter) AcknowledgeAlert(id string) bool {
	return a.alertManager.Acknowledge(id)
}

func (a *AdminAdapter) Dimensions(caller authz.Caller) []string {
	result := []string{}
	for _, dimension := range a.collector.Dimensions() {
		if canSee(caller, dimension) {
			result = append(result, dimension)
		}
	}
	return result
}
