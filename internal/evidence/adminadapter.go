package evidence

import (
	"encoding/json"

	"github.com/saivedant169/AegisFlow/internal/authz"
)

// AdminAdapter exposes a Ledger to the admin API. Every method takes the caller and
// returns only what that caller may see.
type AdminAdapter struct {
	ledger *Ledger
}

func NewAdminAdapter(ledger *Ledger) *AdminAdapter {
	return &AdminAdapter{ledger: ledger}
}

func (a *AdminAdapter) ExportSession(caller authz.Caller, sessionID string) (interface{}, error) {
	chain, err := a.ledger.find(caller, sessionID)
	if err != nil {
		return nil, err
	}
	data, err := chain.Export()
	if err != nil {
		return nil, err
	}
	// Not []byte: that would reach the client as a base64 string.
	return json.RawMessage(data), nil
}

func (a *AdminAdapter) VerifySession(caller authz.Caller, sessionID string) (interface{}, error) {
	chain, err := a.ledger.find(caller, sessionID)
	if err != nil {
		return nil, err
	}
	return chain.Verify(), nil
}

func (a *AdminAdapter) ListSessions(caller authz.Caller) interface{} {
	manifests := []SessionManifest{}
	for _, chain := range a.ledger.visible(caller) {
		manifests = append(manifests, chain.Manifest())
	}
	return manifests
}

func (a *AdminAdapter) RenderReport(caller authz.Caller, sessionID string) (string, error) {
	chain, err := a.ledger.find(caller, sessionID)
	if err != nil {
		return "", err
	}
	return RenderMarkdownReport(chain)
}

func (a *AdminAdapter) RenderHTMLReport(caller authz.Caller, sessionID string) (string, error) {
	chain, err := a.ledger.find(caller, sessionID)
	if err != nil {
		return "", err
	}
	return RenderHTMLReport(chain)
}
