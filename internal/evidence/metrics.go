package evidence

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// recordsTotal makes the capacity limits observable. "refused" records were not
// taken and their actions did not run; "evicted" ones are in the archive.
var recordsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "aegisflow_evidence_records_total",
	Help: "Evidence records by outcome: recorded, refused, or evicted from memory after archiving.",
}, []string{"outcome"})
