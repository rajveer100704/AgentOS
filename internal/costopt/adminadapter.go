package costopt

import "github.com/saivedant169/AegisFlow/internal/authz"

// AdminAdapter bridges costopt to the admin API.
type AdminAdapter struct {
	engine  *Engine
	usageFn func() []UsageSnapshot
}

func NewAdminAdapter(engine *Engine, usageFn func() []UsageSnapshot) *AdminAdapter {
	return &AdminAdapter{engine: engine, usageFn: usageFn}
}

// Recommendations analyzes only the usage that the caller may see.
func (a *AdminAdapter) Recommendations(caller authz.Caller) interface{} {
	var snapshots []UsageSnapshot
	for _, s := range a.usageFn() {
		if caller.CanAccess(s.TenantID) {
			snapshots = append(snapshots, s)
		}
	}
	return a.engine.Analyze(snapshots)
}
