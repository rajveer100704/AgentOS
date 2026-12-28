package analytics

import (
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/authz"
)

var everything = authz.Caller{TenantID: "ops", Global: true}

func TestAdminAdapterRealtimeSummary(t *testing.T) {
	c := NewCollector(1)
	am := NewAlertManager(nil)
	adapter := NewAdminAdapter(c, am)

	c.Record(DataPoint{TenantID: "t1", Model: "m1", Provider: "p1", StatusCode: 200, LatencyMs: 100, Timestamp: time.Now()})

	summary := adapter.RealtimeSummary(everything)
	if len(summary) == 0 {
		t.Error("expected non-empty summary")
	}
	if _, ok := summary["global"]; !ok {
		t.Error("expected global dimension")
	}
}

func TestAdminAdapterRecentAlerts(t *testing.T) {
	c := NewCollector(1)
	am := NewAlertManager(nil)
	adapter := NewAdminAdapter(c, am)

	// Process an alert
	am.ProcessAlerts(DetectionResult{
		Alerts: []Alert{{
			ID: "a1", Severity: SeverityCritical, Type: "static_threshold",
			Dimension: "global", Metric: "error_rate", Value: 50, Threshold: 20,
			Message: "test", State: "active", CreatedAt: time.Now(),
		}},
	})

	result := adapter.RecentAlerts(everything, 10)
	alerts, ok := result.([]*Alert)
	if !ok {
		t.Fatal("expected []*Alert")
	}
	if len(alerts) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(alerts))
	}
}

func TestAdminAdapterAcknowledgeAlert(t *testing.T) {
	c := NewCollector(1)
	am := NewAlertManager(nil)
	adapter := NewAdminAdapter(c, am)

	am.ProcessAlerts(DetectionResult{
		Alerts: []Alert{{
			ID: "a1", Severity: SeverityCritical, Type: "static_threshold",
			Dimension: "global", Metric: "error_rate", Value: 50, Threshold: 20,
			Message: "test", State: "active", CreatedAt: time.Now(),
		}},
	})

	if !adapter.AcknowledgeAlert("a1") {
		t.Error("expected successful acknowledge")
	}
	if adapter.AcknowledgeAlert("nonexistent") {
		t.Error("expected false for nonexistent alert")
	}
}

func TestAdminAdapterDimensions(t *testing.T) {
	c := NewCollector(1)
	am := NewAlertManager(nil)
	adapter := NewAdminAdapter(c, am)

	c.Record(DataPoint{TenantID: "t1", Model: "m1", Provider: "p1", StatusCode: 200, LatencyMs: 100, Timestamp: time.Now()})

	dims := adapter.Dimensions(everything)
	if len(dims) != 4 {
		t.Errorf("expected 4 dimensions, got %d", len(dims))
	}
}

// Only the "tenant:<id>" dimension belongs to a tenant. The others add up everyone.
func TestAdminAdapterShowsATenantOnlyItsOwnDimension(t *testing.T) {
	c := NewCollector(1)
	am := NewAlertManager(nil)
	adapter := NewAdminAdapter(c, am)
	var alerts []Alert
	for _, tenant := range []string{"t1", "t1:x", "t2"} {
		c.Record(DataPoint{TenantID: tenant, Model: "m1", Provider: "p1", Timestamp: time.Now()})
		alerts = append(alerts, Alert{ID: tenant, Dimension: "tenant:" + tenant, Metric: "error_rate", State: "active"})
	}
	alerts = append(alerts, Alert{ID: "g", Dimension: "global", Metric: "error_rate", State: "active"})
	am.ProcessAlerts(DetectionResult{Alerts: alerts})

	admin := authz.Caller{TenantID: "t1", Role: "admin"}
	if dims := adapter.Dimensions(admin); len(dims) != 1 || dims[0] != "tenant:t1" {
		t.Errorf("dimensions: %v", dims)
	}
	if summary := adapter.RealtimeSummary(admin); len(summary) != 1 || summary["tenant:t1"] == nil {
		t.Errorf("summary: %v", summary)
	}
	if got := adapter.RecentAlerts(admin, 10).([]*Alert); len(got) != 1 || got[0].ID != "t1" {
		t.Errorf("alerts: %v", got)
	}
	if n := len(adapter.Dimensions(authz.Caller{})); n != 0 {
		t.Errorf("an anonymous caller sees %d dimensions", n)
	}
}
