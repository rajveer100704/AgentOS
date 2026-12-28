package evidence

import (
	"path/filepath"
	"time"

	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// SessionManifest summarizes a session's evidence for export. The totals cover the
// whole session; ChainValid covers the records in memory.
type SessionManifest struct {
	SessionID       string    `json:"session_id"`
	TenantID        string    `json:"tenant_id,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	EndedAt         time.Time `json:"ended_at"`
	TotalActions    int       `json:"total_actions"`
	Allowed         int       `json:"allowed"`
	Reviewed        int       `json:"reviewed"`
	Blocked         int       `json:"blocked"`
	FirstHash       string    `json:"first_hash"`
	LastHash        string    `json:"last_hash"`
	ChainValid      bool      `json:"chain_valid"`
	ArchivedRecords int       `json:"archived_records"`          // no longer in memory
	RefusedRecords  int       `json:"refused_records,omitempty"` // refused because the store was full or failing
	ArchiveFile     string    `json:"archive_file,omitempty"`
}

// Manifest builds a SessionManifest from the chain.
func (c *SessionChain) Manifest() SessionManifest {
	valid := c.Verify().Valid

	c.mu.RLock()
	defer c.mu.RUnlock()
	m := SessionManifest{
		SessionID:       c.sessionID,
		TenantID:        c.tenantID,
		StartedAt:       c.started,
		TotalActions:    c.total,
		Allowed:         c.counts[envelope.DecisionAllow],
		Reviewed:        c.counts[envelope.DecisionReview],
		Blocked:         c.counts[envelope.DecisionBlock],
		FirstHash:       c.first,
		LastHash:        c.lastHash,
		ChainValid:      valid,
		ArchivedRecords: c.total - len(c.records),
		RefusedRecords:  c.refused,
	}
	if n := len(c.records); n > 0 {
		m.EndedAt = c.records[n-1].Timestamp
	}
	if c.archive != nil {
		m.ArchiveFile = filepath.Base(c.archive.path())
	}
	return m
}
