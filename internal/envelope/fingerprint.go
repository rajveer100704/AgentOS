package envelope

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/saivedant169/AegisFlow/internal/resource"
)

// ErrNoIdentity is returned when an action cannot be attributed to an
// authenticated principal within a tenant.
var ErrNoIdentity = errors.New("action has no authenticated tenant and principal")

// Fingerprint returns a stable SHA-256 over the action's immutable intent. Two
// attempts at the same action by the same principal in the same session have
// the same fingerprint; changing any of the covered fields changes it.
//
// Unlike Hash, it leaves out everything that differs between attempts: the ID,
// timestamp, policy decision, evidence hash, justification, credential
// reference and result.
//
// Parameters are compared as JSON with sorted keys. Decode numbers as
// json.Number, because float64 maps distinct large integers to one value.
func (e *ActionEnvelope) Fingerprint() (string, error) {
	params := e.Parameters
	if params == nil {
		params = map[string]any{}
	}
	data, err := json.Marshal(struct {
		Version    string             `json:"v"`
		Actor      ActorInfo          `json:"actor"`
		Task       string             `json:"task"`
		Protocol   Protocol           `json:"protocol"`
		Tool       string             `json:"tool"`
		Target     string             `json:"target"`
		Capability Capability         `json:"capability"`
		Resource   *resource.Resource `json:"resource"`
		Parameters map[string]any     `json:"parameters"`
	}{"agentos.action.v1", e.Actor, e.Task, e.Protocol, e.Tool, e.Target, e.RequestedCapability, e.Resource, params})
	if err != nil {
		return "", fmt.Errorf("fingerprint action: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// HasIdentity reports whether the actor names both a tenant and a principal.
func (e *ActionEnvelope) HasIdentity() bool {
	return e.Actor.TenantID != "" && e.Actor.ID != ""
}
