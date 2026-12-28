package evidence

import (
	"fmt"
	"sort"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// Recorder takes evidence. *SessionChain and *Ledger implement it.
type Recorder interface {
	Record(env *envelope.ActionEnvelope) (*Record, error)
}

// Ledger keeps a separate chain for each tenant, and one for actions that belong to
// no known tenant. A tenant can therefore be given its complete, verifiable chain
// without anyone else's records, and cannot use up another tenant's capacity.
type Ledger struct {
	chains map[string]*SessionChain // by tenant ID; not modified after NewLedger
}

// NewLedger creates a chain for each tenant. limits apply to each chain separately.
func NewLedger(sessionID string, tenantIDs []string, limits Limits) (*Ledger, error) {
	l := &Ledger{chains: make(map[string]*SessionChain, len(tenantIDs)+1)}
	for _, tenant := range append([]string{""}, tenantIDs...) {
		id := sessionID
		if tenant != "" {
			id += "." + tenant
		}
		chain, err := NewBoundedChain(id, tenant, limits)
		if err != nil {
			return nil, fmt.Errorf("tenant %q: %w", tenant, err)
		}
		l.chains[tenant] = chain
	}
	return l, nil
}

// Record adds the action to the chain of the tenant it belongs to.
func (l *Ledger) Record(env *envelope.ActionEnvelope) (*Record, error) {
	if chain, ok := l.chains[env.Actor.TenantID]; ok {
		return chain.Record(env)
	}
	return l.Unattributed().Record(env)
}

// Unattributed returns the chain for actions that belong to no known tenant.
func (l *Ledger) Unattributed() *SessionChain { return l.chains[""] }

func (l *Ledger) visible(caller authz.Caller) []*SessionChain {
	var chains []*SessionChain
	for tenant, chain := range l.chains {
		if caller.CanAccess(tenant) {
			chains = append(chains, chain)
		}
	}
	sort.Slice(chains, func(i, j int) bool { return chains[i].sessionID < chains[j].sessionID })
	return chains
}

// find returns a chain the caller may see. The error is the same for a chain that
// does not exist and for one that belongs to someone else.
func (l *Ledger) find(caller authz.Caller, sessionID string) (*SessionChain, error) {
	for _, chain := range l.visible(caller) {
		if chain.sessionID == sessionID {
			return chain, nil
		}
	}
	return nil, fmt.Errorf("session %q not found", sessionID)
}
