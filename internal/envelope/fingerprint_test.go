package envelope

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/resource"
)

func fingerprintEnv(args string) *ActionEnvelope {
	env := NewEnvelope(
		ActorInfo{Type: "agent", ID: "alice", SessionID: "s1", TenantID: "t1"},
		"task", ProtocolMCP, "github.merge", "repo-a", CapExecute)
	dec := json.NewDecoder(strings.NewReader(args))
	dec.UseNumber()
	if err := dec.Decode(&env.Parameters); err != nil {
		panic(err)
	}
	return env
}

func mustFingerprint(t *testing.T, env *ActionEnvelope) string {
	t.Helper()
	fp, err := env.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestFingerprintIsStableAcrossRetries(t *testing.T) {
	first := fingerprintEnv(`{"a":1,"b":{"x":[1,2],"y":null}}`)
	retry := fingerprintEnv(`{"b":{"y":null,"x":[1,2]},"a":1}`)
	retry.Timestamp = first.Timestamp.Add(time.Hour)
	retry.PolicyDecision = DecisionReview
	retry.EvidenceHash = "changed"
	retry.Justification = "changed"
	retry.CredentialRef = "changed"
	retry.Result = &ActionResult{Success: true}
	if mustFingerprint(t, first) != mustFingerprint(t, retry) {
		t.Fatal("the same intent must have the same fingerprint")
	}
	first.Parameters, retry.Parameters = nil, map[string]any{}
	if mustFingerprint(t, first) != mustFingerprint(t, retry) {
		t.Fatal("absent and empty parameters are the same intent")
	}
}

func TestFingerprintCoversEveryIntentField(t *testing.T) {
	base := mustFingerprint(t, fingerprintEnv(`{"id":9007199254740992}`))
	changes := map[string]func(*ActionEnvelope){
		"tenant":     func(e *ActionEnvelope) { e.Actor.TenantID = "t2" },
		"principal":  func(e *ActionEnvelope) { e.Actor.ID = "bob" },
		"actor type": func(e *ActionEnvelope) { e.Actor.Type = "user" },
		"session":    func(e *ActionEnvelope) { e.Actor.SessionID = "s2" },
		"task":       func(e *ActionEnvelope) { e.Task = "other" },
		"protocol":   func(e *ActionEnvelope) { e.Protocol = ProtocolHTTP },
		"tool":       func(e *ActionEnvelope) { e.Tool = "github.close" },
		"target":     func(e *ActionEnvelope) { e.Target = "repo-b" },
		"capability": func(e *ActionEnvelope) { e.RequestedCapability = CapDelete },
		"resource":   func(e *ActionEnvelope) { e.Resource = &resource.Resource{Path: []string{"v2"}} },
		"large integer argument": func(e *ActionEnvelope) {
			e.Parameters = fingerprintEnv(`{"id":9007199254740993}`).Parameters
		},
		"argument type":  func(e *ActionEnvelope) { e.Parameters = map[string]any{"id": "9007199254740992"} },
		"extra argument": func(e *ActionEnvelope) { e.Parameters["force"] = true },
	}
	for name, change := range changes {
		env := fingerprintEnv(`{"id":9007199254740992}`)
		change(env)
		if mustFingerprint(t, env) == base {
			t.Errorf("changing the %s must change the fingerprint", name)
		}
	}
}
