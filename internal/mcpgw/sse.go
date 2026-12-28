package mcpgw

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

// SSEEvent represents a Server-Sent Event.
type SSEEvent struct {
	Event string // "endpoint", "message"
	Data  string // JSON-RPC response or endpoint URL
	ID    string // optional event ID
}

// SSESession tracks a single SSE client connection.
type SSESession struct {
	ID      string
	Events  chan SSEEvent
	Done    chan struct{}
	Created time.Time
	owner   identity // only this caller may post to the session
	// tokenHash is set if owner does not stand for one caller. Whoever posts must then
	// also know the token that was given only to the client that opened the session.
	tokenHash *[sha256.Size]byte
}

// sessionTokenHeader carries the token of a session whose owner has no principal.
// The gateway sends it in the response to GET /sse, and never in the session URL,
// which ends up in logs.
const sessionTokenHeader = "Mcp-Session-Token"

// Open sessions are limited. Callers without a principal get only a part of them, so
// that they cannot lock out the others.
const (
	maxSessions        = 1000
	maxUnnamedSessions = 500
)

var errTooManySessions = errors.New("too many open sessions")

// admits reports whether a caller may use the session.
func (s *SSESession) admits(caller identity, token string) bool {
	if s.owner != caller {
		return false
	}
	if s.tokenHash == nil {
		return true
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], s.tokenHash[:]) == 1
}

// SSEManager manages active SSE sessions.
type SSEManager struct {
	mu       sync.RWMutex
	sessions map[string]*SSESession
}

// NewSSEManager creates a new SSE session manager.
func NewSSEManager() *SSEManager {
	return &SSEManager{
		sessions: make(map[string]*SSESession),
	}
}

// CreateSession creates a new SSE session with a random ID. Nobody can post to it,
// because its token is not returned. It returns nil if too many sessions are open.
func (m *SSEManager) CreateSession() *SSESession {
	s, _, _ := m.open(identity{})
	return s
}

// open creates a session for owner. If owner does not stand for one caller, it also
// returns the token that the client must send with every post.
func (m *SSEManager) open(owner identity) (*SSESession, string, error) {
	id := generateSessionID()
	s := &SSESession{
		ID:      id,
		Events:  make(chan SSEEvent, 64),
		Done:    make(chan struct{}),
		Created: time.Now(),
		owner:   owner,
	}
	token := ""
	if !owner.named() {
		token = generateSessionID()
		hash := sha256.Sum256([]byte(token))
		s.tokenHash = &hash
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	unnamed := 0
	for _, other := range m.sessions {
		if other.tokenHash != nil {
			unnamed++
		}
	}
	if len(m.sessions) >= maxSessions || (token != "" && unnamed >= maxUnnamedSessions) {
		return nil, "", errTooManySessions
	}
	m.sessions[id] = s
	return s, token, nil
}

// GetSession retrieves a session by ID, or nil if not found.
func (m *SSEManager) GetSession(id string) *SSESession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[id]
}

// RemoveSession removes and closes a session.
func (m *SSEManager) RemoveSession(id string) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if ok {
		select {
		case <-s.Done:
		default:
			close(s.Done)
		}
	}
}

// CleanupStale removes sessions older than maxAge.
func (m *SSEManager) CleanupStale(maxAge time.Duration) {
	now := time.Now()
	m.mu.Lock()
	var stale []string
	for id, s := range m.sessions {
		if now.Sub(s.Created) > maxAge {
			stale = append(stale, id)
		}
	}
	for _, id := range stale {
		s := m.sessions[id]
		delete(m.sessions, id)
		select {
		case <-s.Done:
		default:
			close(s.Done)
		}
	}
	m.mu.Unlock()
}

// Format returns the SSE wire format for the event.
func (e SSEEvent) Format() string {
	var out string
	if e.ID != "" {
		out += fmt.Sprintf("id: %s\n", e.ID)
	}
	if e.Event != "" {
		out += fmt.Sprintf("event: %s\n", e.Event)
	}
	out += fmt.Sprintf("data: %s\n\n", e.Data)
	return out
}

func generateSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
