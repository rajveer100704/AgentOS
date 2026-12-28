package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// ErrCapacity means the chain is full and has no archive to move records to. The
// record was NOT taken. Callers must not carry out the action it describes.
var ErrCapacity = errors.New("evidence store is full; configure evidence.archive_dir")

// Default limits for the records a chain keeps in memory.
const (
	DefaultMaxRecords = 50_000
	DefaultMaxBytes   = 32 << 20
)

// Record is a single hash-linked entry in the evidence chain.
type Record struct {
	Index        int                      `json:"index"`
	Timestamp    time.Time                `json:"timestamp"`
	Envelope     *envelope.ActionEnvelope `json:"envelope"`
	PreviousHash string                   `json:"previous_hash"`
	Hash         string                   `json:"hash"`
}

// Limits bounds the memory a chain uses and says what happens at the bound.
type Limits struct {
	MaxRecords int   // 0 means DefaultMaxRecords
	MaxBytes   int64 // total JSON size of the records in memory; 0 means DefaultMaxBytes
	// ArchiveDir, if set, receives every record before it is acknowledged. A full
	// chain then drops its oldest records from memory only. Without it, a full
	// chain refuses new records with ErrCapacity: evidence is never discarded.
	ArchiveDir string
}

// SessionChain is a hash-linked chain of action records for a single session. It
// keeps the newest records in memory, within its Limits.
type SessionChain struct {
	mu        sync.RWMutex
	sessionID string
	tenantID  string
	limits    Limits
	archive   *archive

	records  []Record // the newest records, contiguous
	sizes    []int64  // JSON size of each entry in records
	bytes    int64
	total    int    // records ever taken; also the next index
	anchor   string // hash of the record before records[0]
	first    string // hash of record 0
	started  time.Time
	lastHash string
	counts   map[envelope.Decision]int
	refused  int
}

// NewSessionChain creates an in-memory chain with the default limits.
func NewSessionChain(sessionID string) *SessionChain {
	c, _ := NewBoundedChain(sessionID, "", Limits{}) // cannot fail without an archive
	return c
}

// NewBoundedChain creates a chain that belongs to tenantID and has the given limits.
func NewBoundedChain(sessionID, tenantID string, limits Limits) (*SessionChain, error) {
	if limits.MaxRecords <= 0 {
		limits.MaxRecords = DefaultMaxRecords
	}
	if limits.MaxBytes <= 0 {
		limits.MaxBytes = DefaultMaxBytes
	}
	c := &SessionChain{
		sessionID: sessionID,
		tenantID:  tenantID,
		limits:    limits,
		counts:    make(map[envelope.Decision]int),
	}
	if limits.ArchiveDir != "" {
		a, err := openArchive(limits.ArchiveDir, sessionID)
		if err != nil {
			return nil, err
		}
		c.archive = a
	}
	return c, nil
}

func (c *SessionChain) SessionID() string {
	return c.sessionID
}

// TenantID returns the tenant that owns the chain, or "" if none does.
func (c *SessionChain) TenantID() string {
	return c.tenantID
}

// snapshot copies an envelope, without secrets, so that nothing the caller does
// later can change what was recorded. Going through JSON also gives the copy the
// form it has in an export, so the hash can be checked from there.
func snapshot(env *envelope.ActionEnvelope) (*envelope.ActionEnvelope, error) {
	data, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("evidence record: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var copied envelope.ActionEnvelope
	if err := dec.Decode(&copied); err != nil {
		return nil, fmt.Errorf("evidence record: %w", err)
	}
	copied.EvidenceHash = ""
	if copied.Parameters != nil {
		redact(copied.Parameters)
	}
	copied.Target, _ = redact(copied.Target).(string)
	return &copied, nil
}

// Record adds an ActionEnvelope to the chain. If it returns an error the record was
// not taken, and the action must not go ahead.
func (c *SessionChain) Record(env *envelope.ActionEnvelope) (*Record, error) {
	recorded, err := snapshot(env)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	rec := Record{
		Index:        c.total,
		Timestamp:    time.Now().UTC(),
		Envelope:     recorded,
		PreviousHash: c.lastHash,
	}
	rec.Hash = computeRecordHash(rec)
	line, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("evidence record: %w", err)
	}
	size := int64(len(line))

	full := len(c.records)+1 > c.limits.MaxRecords || c.bytes+size > c.limits.MaxBytes
	switch {
	case size > c.limits.MaxBytes, full && c.archive == nil:
		return nil, c.refuse(ErrCapacity)
	case c.archive != nil:
		if err := c.archive.append(line); err != nil {
			return nil, c.refuse(err)
		}
	}
	for len(c.records) > 0 && (len(c.records)+1 > c.limits.MaxRecords || c.bytes+size > c.limits.MaxBytes) {
		c.evictOldest()
	}

	if c.total == 0 {
		c.first, c.started = rec.Hash, rec.Timestamp
	}
	c.records = append(c.records, rec)
	c.sizes = append(c.sizes, size)
	c.bytes += size
	c.total++
	c.lastHash = rec.Hash
	c.counts[recorded.PolicyDecision]++
	recordsTotal.WithLabelValues("recorded").Inc()

	env.EvidenceHash = rec.Hash
	return &rec, nil
}

func (c *SessionChain) refuse(err error) error {
	if c.refused == 0 {
		log.Printf("[evidence] session %s refuses records: %v", c.sessionID, err)
	}
	c.refused++
	recordsTotal.WithLabelValues("refused").Inc()
	return err
}

// evictOldest drops one record from memory. It is only called once the archive has it.
func (c *SessionChain) evictOldest() {
	c.anchor = c.records[0].Hash
	c.bytes -= c.sizes[0]
	c.records[0] = Record{} // let the envelope be freed before the slice is reallocated
	c.records, c.sizes = c.records[1:], c.sizes[1:]
	recordsTotal.WithLabelValues("evicted").Inc()
}

// Ready reports whether the chain would currently take a small record. Use it
// before an action that can only be recorded once its result is known.
func (c *SessionChain) Ready() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.archive != nil {
		return c.archive.broken
	}
	if len(c.records) >= c.limits.MaxRecords || c.bytes >= c.limits.MaxBytes {
		return ErrCapacity
	}
	return nil
}

// Records returns the records held in memory, in order.
func (c *SessionChain) Records() []Record {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.copyRecords()
}

func (c *SessionChain) copyRecords() []Record {
	result := make([]Record, len(c.records))
	copy(result, c.records)
	return result
}

// Count returns the number of records ever taken, including archived ones.
func (c *SessionChain) Count() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.total
}

// Verify checks the records in memory and that they continue the archived part.
func (c *SessionChain) Verify() VerifyResult {
	c.mu.RLock()
	records, anchor, last, total := c.copyRecords(), c.anchor, c.lastHash, c.total
	c.mu.RUnlock()

	result := Verify(records)
	if !result.Valid || len(records) == 0 {
		return result
	}
	if records[0].PreviousHash != anchor || records[0].Index != total-len(records) || records[len(records)-1].Hash != last {
		return VerifyResult{TotalRecords: len(records), Message: "records in memory do not match the chain"}
	}
	return result
}

func computeRecordHash(r Record) string {
	data := fmt.Sprintf("%d|%s|%s|%s|%s|%s|%s|%s",
		r.Index,
		r.Timestamp.UTC().Format(time.RFC3339Nano),
		r.Envelope.ID,
		r.Envelope.Tool,
		r.Envelope.PolicyDecision,
		r.Envelope.Hash(),
		r.Envelope.RequestedCapability,
		r.PreviousHash,
	)
	hash := sha256.Sum256([]byte(data))
	return fmt.Sprintf("%x", hash)
}

// Export returns the records in memory as JSON bytes. archived_records says how many
// older ones are only in the archive; anchor_hash is the hash of the last of those,
// which the first exported record must name as its previous_hash.
func (c *SessionChain) Export() ([]byte, error) {
	c.mu.RLock()
	records := c.copyRecords()
	bundle := map[string]interface{}{
		"session_id":       c.sessionID,
		"tenant_id":        c.tenantID,
		"count":            len(records),
		"total_records":    c.total,
		"archived_records": c.total - len(records),
		"refused_records":  c.refused,
		"anchor_hash":      c.anchor,
		"last_hash":        c.lastHash,
		"exported_at":      time.Now().UTC(),
	}
	c.mu.RUnlock()

	bundle["records"] = records
	return json.MarshalIndent(bundle, "", "  ")
}
